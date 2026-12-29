//go:build linux || darwin

package archive

import (
	"archive/tar"
	"archive/zip"
	"bufio"
	"compress/flate"
	"compress/gzip"
	"context"
	"errors"
	"io"
	iofs "io/fs"
	"math"
	"path"
	"strings"
	"time"

	"github.com/dsnet/compress/bzip2"
	"github.com/ulikunitz/xz"

	"github.com/halvo/halvo/internal/daemon/fs"
)

// errConsumerStopped unblocks the producer when fs.Create ended first.
var errConsumerStopped = errors.New("archive: consumer stopped")

// member is one entry of an archive being created.
type member struct {
	src   string // root path
	name  string // member name; directories end with exactly one '/'
	dir   bool
	size  int64
	perm  iofs.FileMode
	mtime time.Time
}

// xzDictionary is the dictionary of xz preset 6 (D59).
const xzDictionary = 8 << 20

// Compress writes the inputs as an archive of format f (zip, tar.gz, tar.bz2
// or tar.xz) to dest through fs.Create (no-replace). Each input contributes its base name
// as a top-level member; inputs must have pairwise different base names and
// must not overlap, and dest must not exist and not lie inside an input
// (ErrInvalid, ErrDestination). Symlinks and special files are skipped and
// counted. For zip and tar.gz the reservation passed to fs.Create is the
// exact worst-case size of the archive (S2), computed with overflow-checked
// arithmetic (overflow → ErrLimit); tar.bz2 and tar.xz reserve in windows
// while they are written (D59). A file that grows beyond its accounted size
// during the walk stops Compress with ErrInvalid. A failure publishes
// nothing: fs removes its own temporary file by identity (D48) and never
// touches dest.
func Compress(ctx context.Context, root *fs.Root, inputs []string, dest string, f Format, lim Limits, report func(Progress)) (Result, error) {
	if !root.RecoveryActive() {
		return Result{}, fs.ErrNoRecovery // D48 needs identity-proven temps
	}
	lim = lim.normalized()
	g, stop := newGuard(ctx, lim)
	defer stop()
	switch f {
	case FormatZip, FormatTarGzip, FormatTarBzip2, FormatTarXz:
	default:
		return Result{}, errorf(ErrInvalid, "unsupported output format")
	}
	if err := checkInputs(inputs, dest); err != nil {
		return Result{}, err
	}
	if _, err := root.Lstat(g.ctx, dest); err == nil {
		return Result{}, errorf(ErrDestination, "destination exists")
	} else if !errors.Is(err, fs.ErrNotFound) {
		return Result{}, err
	}
	// SPEC-0014 D15: the destination and every source member (visit).
	if err := root.CheckDenied(g.ctx, dest, false); err != nil {
		return Result{}, err
	}
	c := &compressor{g: g, root: root, lim: lim, report: report}
	for _, in := range inputs {
		if err := c.collect(in); err != nil {
			return c.result(), err
		}
	}
	bound, err := c.bound(f)
	if err != nil {
		return c.result(), err
	}
	pr, pw := io.Pipe()
	produced := make(chan error, 1)
	go func() {
		var err error
		if f == FormatZip {
			err = c.writeZip(pw)
		} else {
			err = c.writeTar(pw, f)
		}
		_ = pw.CloseWithError(err)
		produced <- err
	}()
	err = root.Create(g.ctx, dest, pr, bound, 0)
	_ = pr.CloseWithError(errConsumerStopped)
	perr := <-produced
	if gerr := g.err(); gerr != nil && (err != nil || perr != nil) {
		return c.result(), gerr
	}
	// fs renders a source error as a sanitized ErrIO: the producer's own
	// error is the cause.
	if perr != nil && !errors.Is(perr, errConsumerStopped) {
		return c.result(), perr
	}
	if err != nil {
		if errors.Is(err, fs.ErrExists) {
			return c.result(), errorf(ErrDestination, "destination exists")
		}
		return c.result(), err
	}
	c.progress()
	return c.result(), nil
}

// bound is the reservation for format f over the collected members; an
// overflow or a value beyond MaxInt64 is ErrLimit. bzip2 and xz have no
// stable worst case: fs then reserves in windows (S-06, D59).
func (c *compressor) bound(f Format) (int64, error) {
	var bound uint64
	var ok bool
	switch f {
	case FormatZip:
		bound, ok = zipBound(c.members)
	case FormatTarGzip:
		bound, ok = tarGzipBound(c.members)
	default:
		return fs.SizeUnknown, nil
	}
	if !ok || bound > math.MaxInt64 {
		return 0, errorf(ErrLimit, "archive size bound overflows")
	}
	return int64(bound), nil
}

// checkInputs enforces the input rules of § 3.9 as a second line.
func checkInputs(inputs []string, dest string) error {
	if len(inputs) == 0 {
		return errorf(ErrInvalid, "no inputs")
	}
	if len(inputs) > maxInputs {
		return errorf(ErrLimit, "more than %d inputs", maxInputs)
	}
	if err := fs.ValidatePath(dest); err != nil {
		return errorf(ErrDestination, "invalid destination")
	}
	if err := checkSelection(inputs); err != nil {
		return err
	}
	for _, in := range inputs {
		if dest == in || strings.HasPrefix(dest, in+"/") {
			return errorf(ErrInvalid, "destination inside an input")
		}
	}
	return nil
}

type compressor struct {
	g         *guard
	root      *fs.Root
	lim       Limits
	report    func(Progress)
	members   []member
	nameBytes int
	skipped   int
	total     int64 // accounted file bytes
	processed int64
	written   int // members written
}

func (c *compressor) result() Result {
	return Result{Entries: c.written, Skipped: c.skipped, Bytes: c.processed}
}

func (c *compressor) progress() {
	if c.report != nil {
		c.report(Progress{Entries: c.written, ProcessedBytes: c.processed, TotalBytes: c.total})
	}
}

func (c *compressor) add(m member) error {
	if len(c.members) >= c.lim.MaxEntries {
		return errorf(ErrLimit, "more than %d members", c.lim.MaxEntries)
	}
	c.nameBytes += len(m.name) + len(m.src)
	if c.nameBytes > maxMemberNameBytes {
		return errorf(ErrLimit, "member names exceed %d bytes", maxMemberNameBytes)
	}
	c.members = append(c.members, m)
	c.total += m.size
	c.g.touch()
	return nil
}

// collect walks one input with bounded directory pages; links and special
// files are skipped and counted, never followed.
func (c *compressor) collect(input string) error {
	e, err := c.root.Lstat(c.g.ctx, input)
	if err != nil {
		return err
	}
	return c.visit(input, path.Base(input), e)
}

func (c *compressor) visit(src, name string, e fs.Entry) error {
	if err := c.g.err(); err != nil {
		return err
	}
	// A denied member refuses the whole archive (D15): never a partial
	// archive that silently omits it. fs.Open re-checks every member with
	// the then current list while it is written (D16).
	if e.IsRegular() || e.IsDir() {
		if err := c.root.CheckDenied(c.g.ctx, src, e.IsDir()); err != nil {
			return err
		}
	}
	switch {
	case e.IsRegular() && e.Links > 1:
		c.skipped++ // fs never reads a multiply linked file; skipped like specials
		return nil
	case e.IsRegular():
		return c.add(member{src: src, name: name, size: e.Size, perm: e.Perm(), mtime: e.ModTime})
	case e.IsDir():
	default:
		c.skipped++
		return nil
	}
	if err := c.add(member{src: src, name: name + "/", dir: true, perm: e.Perm(), mtime: e.ModTime}); err != nil {
		return err
	}
	d, err := c.root.OpenDir(c.g.ctx, src)
	if err != nil {
		return err
	}
	defer func() { _ = d.Close() }()
	for {
		page, err := d.Next(c.g.ctx, 256)
		for _, child := range page {
			if !child.Addressable {
				c.skipped++
				continue
			}
			if err := c.visit(src+"/"+child.Name, name+"/"+child.Name, child); err != nil {
				return err
			}
		}
		if errors.Is(err, io.EOF) || (err == nil && len(page) == 0) {
			return nil
		}
		if err != nil {
			return err
		}
	}
}

// deflateBound is D(n) = n + 5 × ⌈n / 16 384⌉ + 5, the stored-block worst
// case with 16 KiB granularity (conservative for compress/flate).
func deflateBound(n uint64) (uint64, bool) {
	blocks := n/16384 + boolInt(n%16384 != 0)
	extra, ok := checkedMul(blocks, 5)
	if !ok {
		return 0, false
	}
	s, ok := checkedAdd(n, extra)
	if !ok {
		return 0, false
	}
	return checkedAdd(s, 5)
}

func boolInt(b bool) uint64 {
	if b {
		return 1
	}
	return 0
}

// zipBound: per member local header 30 + name + ZIP64 extra 20 + data
// descriptor 24 + central entry 46 + name + ZIP64 extra 28 + D(size); trailer
// end record 22 + ZIP64 end record 56 + locator 20.
func zipBound(members []member) (uint64, bool) {
	total := uint64(22 + 56 + 20)
	for _, m := range members {
		d, ok := deflateBound(uint64(m.size)) //nolint:gosec // sizes are non-negative
		if !ok {
			return 0, false
		}
		n := uint64(len(m.name))
		per, ok := checkedAdd(30+20+24+46+28, 2*n)
		if !ok {
			return 0, false
		}
		if per, ok = checkedAdd(per, d); !ok {
			return 0, false
		}
		if total, ok = checkedAdd(total, per); !ok {
			return 0, false
		}
	}
	return total, true
}

// paxRecordBytes bounds the PAX records Compress may need per member: path
// (≤ name + 32), size (≤ 32) and mtime (≤ 48).
func paxRecordBytes(name int) uint64 { return uint64(name) + 32 + 32 + 48 } //nolint:gosec // name lengths are small

func roundBlock(n uint64) (uint64, bool) {
	q := n/512 + boolInt(n%512 != 0)
	return checkedMul(q, 512)
}

// tarGzipBound: per member 512 header + PAX header (512 + ⌈records / 512⌉ ×
// 512) + ⌈size / 512⌉ × 512; tar trailer 1 024; gzip header 10 + trailer 8 +
// D(tar bytes).
func tarGzipBound(members []member) (uint64, bool) {
	tarBytes := uint64(1024)
	for _, m := range members {
		pax, ok := roundBlock(paxRecordBytes(len(m.name)))
		if !ok {
			return 0, false
		}
		data, ok := roundBlock(uint64(m.size)) //nolint:gosec // sizes are non-negative
		if !ok {
			return 0, false
		}
		per, ok := checkedAdd(512+512, pax)
		if !ok {
			return 0, false
		}
		if per, ok = checkedAdd(per, data); !ok {
			return 0, false
		}
		if tarBytes, ok = checkedAdd(tarBytes, per); !ok {
			return 0, false
		}
	}
	d, ok := deflateBound(tarBytes)
	if !ok {
		return 0, false
	}
	return checkedAdd(d, 10+8)
}

// copyMember streams exactly m.size bytes of m.src to w and refuses a file
// that grew or shrank since the walk.
func (c *compressor) copyMember(w io.Writer, m member) error {
	f, err := c.root.Open(c.g.ctx, m.src, max(m.size, 1))
	switch {
	case errors.Is(err, fs.ErrLimitExceeded):
		return errorf(ErrInvalid, "a file grew during compression")
	case errors.Is(err, fs.ErrHardlinkRefused):
		return errorf(ErrInvalid, "a file was hard-linked during compression")
	case errors.Is(err, fs.ErrSymlinkRefused), errors.Is(err, fs.ErrNotRegular):
		return errorf(ErrInvalid, "a file changed type during compression")
	case err != nil:
		return err
	}
	defer func() { _ = f.Close() }()
	buf := make([]byte, 32<<10)
	var off int64
	for off < m.size {
		if err := c.g.err(); err != nil {
			return err
		}
		n, rerr := f.ReadAt(buf[:min(int64(len(buf)), m.size-off)], off)
		if n > 0 {
			if _, werr := w.Write(buf[:n]); werr != nil {
				return werr
			}
			off += int64(n)
			c.processed += int64(n)
			c.g.touch()
		}
		if rerr != nil && (!errors.Is(rerr, io.EOF) || off != m.size) {
			if errors.Is(rerr, io.EOF) {
				return errorf(ErrInvalid, "a file shrank during compression")
			}
			return rerr
		}
	}
	var probe [1]byte
	if n, _ := f.ReadAt(probe[:], m.size); n > 0 {
		return errorf(ErrInvalid, "a file grew during compression")
	}
	return nil
}

// tarCompressor is the compressor around the tar of format f.
func tarCompressor(w io.Writer, f Format) (io.WriteCloser, error) {
	switch f {
	case FormatTarBzip2:
		return bzip2.NewWriter(w, &bzip2.WriterConfig{Level: bzip2.BestCompression})
	case FormatTarXz:
		// The xz package writes many small pieces; the pipe passes each one on.
		buf := bufio.NewWriterSize(w, 64<<10)
		z, err := xz.WriterConfig{DictCap: xzDictionary}.NewWriter(buf)
		return &bufferedCompressor{WriteCloser: z, buf: buf}, err
	}
	return gzip.NewWriterLevel(w, flate.DefaultCompression)
}

// bufferedCompressor flushes the buffer behind a compressor when it closes.
type bufferedCompressor struct {
	io.WriteCloser
	buf *bufio.Writer
}

func (b *bufferedCompressor) Close() error {
	if err := b.WriteCloser.Close(); err != nil {
		return err
	}
	return b.buf.Flush()
}

func (c *compressor) writeTar(w io.Writer, f Format) error {
	z, err := tarCompressor(w, f)
	if err != nil {
		return err
	}
	tw := tar.NewWriter(z)
	for _, m := range c.members {
		hdr := &tar.Header{
			Name:    m.name,
			Mode:    int64(m.perm),
			ModTime: m.mtime.Truncate(time.Second),
			Format:  tar.FormatPAX,
		}
		if m.dir {
			hdr.Typeflag = tar.TypeDir
		} else {
			hdr.Typeflag, hdr.Size = tar.TypeReg, m.size
		}
		if err := tw.WriteHeader(hdr); err != nil {
			return errorf(ErrInvalid, "member header not writable")
		}
		if !m.dir {
			if err := c.copyMember(tw, m); err != nil {
				return err
			}
		}
		c.written++
		c.progress()
	}
	if err := tw.Close(); err != nil {
		return err
	}
	return z.Close()
}

func (c *compressor) writeZip(w io.Writer) error {
	zw := zip.NewWriter(w)
	for _, m := range c.members {
		// Modified stays zero: archive/zip would add an extended-timestamp
		// extra field that the bound does not include. The MS-DOS time
		// fields carry the modification time instead.
		fh := &zip.FileHeader{Name: m.name, Method: zip.Deflate}
		fh.ModifiedDate, fh.ModifiedTime = msDosTime(m.mtime) //nolint:staticcheck // see above
		if m.dir {
			fh.Method = zip.Store
			fh.SetMode(iofs.ModeDir | m.perm)
		} else {
			fh.SetMode(m.perm)
		}
		fw, err := zw.CreateHeader(fh)
		if err != nil {
			return errorf(ErrInvalid, "member header not writable")
		}
		if !m.dir {
			if err := c.copyMember(fw, m); err != nil {
				return err
			}
		}
		c.written++
		c.progress()
	}
	return zw.Close()
}

// msDosTime encodes t (local time zone) as MS-DOS date and time.
func msDosTime(t time.Time) (date, clock uint16) {
	if t.Year() < 1980 {
		t = time.Date(1980, 1, 1, 0, 0, 0, 0, time.UTC)
	}
	if t.Year() > 2107 {
		t = time.Date(2107, 12, 31, 23, 59, 58, 0, time.UTC)
	}
	date = uint16(t.Day() + int(t.Month())<<5 + (t.Year()-1980)<<9) //nolint:gosec // bounded above
	clock = uint16(t.Second()/2 + t.Minute()<<5 + t.Hour()<<11)     //nolint:gosec // bounded above
	return date, clock
}
