//go:build linux || darwin

package archive

import (
	"archive/tar"
	"archive/zip"
	"bufio"
	"context"
	"encoding/binary"
	"errors"
	"io"
	iofs "io/fs"
	"path"
	"sort"
	"strings"
	"sync/atomic"

	"github.com/halvo/halvo/internal/daemon/fs"
)

// Extract unpacks src into the staging directory staging (a recovery-area
// record the caller created with fs.CreateStaging) and publishes it at dest
// with one no-replace rename (D10). dest must not exist (ErrDestination).
// Directories get the root's DirMode; files get its FileMode plus execute
// bits if the entry had any; setuid, setgid and sticky never survive. Link,
// device, FIFO, socket and unknown entries are skipped and counted. A gzip,
// bzip2, xz or zstd stream without a tar inside becomes one file in dest
// (D59). On any error nothing is published; the caller then runs Cleanup
// until done.
func Extract(ctx context.Context, root *fs.Root, src, dest string, staging fs.TempRecord, lim Limits, report func(Progress)) (Result, error) {
	if !root.RecoveryActive() {
		return Result{}, fs.ErrNoRecovery
	}
	lim = lim.normalized()
	g, stop := newGuard(ctx, lim)
	defer stop()
	if err := fs.ValidatePath(dest); err != nil {
		return Result{}, errorf(ErrDestination, "invalid destination")
	}
	if _, err := root.Lstat(g.ctx, dest); err == nil {
		return Result{}, errorf(ErrDestination, "destination exists")
	} else if !errors.Is(err, fs.ErrNotFound) {
		return Result{}, err
	}
	// SPEC-0014 D15: the destination and every extract target (below).
	if err := root.CheckDenied(g.ctx, dest, true); err != nil {
		return Result{}, err
	}
	x := newExtractor(g, root, dest, staging, lim, report)
	if err := x.unpack(src); err != nil {
		return x.result(), err
	}
	if err := root.PublishStaging(g.ctx, staging, dest); err != nil {
		if errors.Is(err, fs.ErrExists) {
			return x.result(), errorf(ErrDestination, "destination exists")
		}
		return x.result(), err
	}
	x.progress()
	return x.result(), nil
}

// Merge unpacks src like Extract, under the same rules and limits, and then
// publishes the entries one by one into the existing directory dest ("." is
// the root), as fs.MergeStaging describes (D58). Conflicts, denied targets
// and an entry that would replace src itself are left out and counted.
//
// publishing runs once, when the whole archive is staged and nothing is
// published yet; an error of it ends the merge there. A merge that stops
// later (its context, a limit of time, an error) keeps what it published:
// Result.Published counts it, also next to an error. The staging directory
// remains in every case; the caller runs Cleanup until done.
func Merge(ctx context.Context, root *fs.Root, src, dest string, staging fs.TempRecord, lim Limits, publishing func() error, report func(Progress)) (Result, error) {
	if !root.RecoveryActive() {
		return Result{}, fs.ErrNoRecovery
	}
	lim = lim.normalized()
	g, stop := newGuard(ctx, lim)
	defer stop()
	if err := MergeDestination(g.ctx, root, dest); err != nil {
		return Result{}, err
	}
	x := newExtractor(g, root, dest, staging, lim, report)
	x.merge = true
	if err := x.unpack(src); err != nil {
		return x.result(), err
	}
	if err := publishing(); err != nil {
		return x.result(), err
	}
	self := func(rel string) bool { return path.Join(dest, rel) == src }
	published := func(p fs.MergeProgress) {
		g.touch()
		x.merged(p)
		x.progress()
	}
	done, err := root.MergeStaging(g.ctx, staging, dest, self, published)
	x.merged(done)
	if err != nil {
		return x.result(), x.cause(err)
	}
	x.progress()
	return x.result(), nil
}

// MergeDestination checks that dest is a directory Merge may publish into:
// fs.ErrNotFound when it is missing, fs.ErrNotRegular or
// fs.ErrSymlinkRefused when it is something else, fs.ErrDenied when the
// denylist denies it.
func MergeDestination(ctx context.Context, root *fs.Root, dest string) error {
	if err := root.CheckDenied(ctx, dest, true); err != nil {
		return err
	}
	if dest == "." {
		return nil
	}
	info, err := root.Lstat(ctx, dest)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return fs.ErrNotRegular
	}
	return nil
}

func newExtractor(g *guard, root *fs.Root, dest string, staging fs.TempRecord, lim Limits, report func(Progress)) *extractor {
	fileMode, _ := root.Modes()
	return &extractor{
		g: g, root: root, staging: staging, dest: dest, lim: lim, report: report,
		names: newNames(lim.MaxEntries), fileMode: fileMode,
	}
}

// unpack extracts src into the staging directory.
func (x *extractor) unpack(src string) error {
	info, err := x.root.Lstat(x.g.ctx, src)
	if err != nil {
		return err
	}
	if info.Size <= 0 {
		return errorf(ErrInvalid, "empty archive")
	}
	f, err := x.root.Open(x.g.ctx, src, info.Size)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	format, err := detect(f)
	if err != nil {
		return err
	}
	stream := &countingReader{g: x.g, r: io.NewSectionReader(f, 0, info.Size), n: &x.consumed}
	switch format {
	case FormatZip:
		err = x.zip(f, info.Size)
	case FormatTar:
		err = x.tar(&tarWork{x: x, r: stream})
	case Format7z, FormatRar:
		err = x.helped(f, info.Size)
	default:
		err = x.compressed(format, src, stream)
	}
	if err != nil {
		return x.cause(err)
	}
	return x.g.err()
}

type extractor struct {
	g        *guard
	root     *fs.Root
	staging  fs.TempRecord
	dest     string // the published name; targets are dest/<entry>
	lim      Limits
	report   func(Progress)
	names    *names
	fileMode iofs.FileMode
	merge    bool // dest exists; fs.MergeStaging checks each target

	entries   int
	skipped   Skips
	published int64 // publications of a merge
	bytes     int64
	consumed  atomic.Int64 // compressed bytes read from the archive

	// tar parser work (DAEMON-02): every decompressed byte tar.Reader
	// consumed, the non-payload part of it when the current entry's header
	// was read, and the first refusal of tarWork.
	decoded     int64
	windowStart int64
	workErr     error
}

func (x *extractor) result() Result {
	return Result{Entries: x.entries, Skipped: x.skipped.total(), SkippedBy: x.skipped, Published: x.published, Bytes: x.bytes}
}

// merged takes over the counts of a merge.
func (x *extractor) merged(p fs.MergeProgress) {
	x.published = p.Published
	x.skipped.Conflicts, x.skipped.Denied = int(p.Conflicts), int(p.Denied)
}

func (x *extractor) progress() {
	if x.report != nil {
		x.report(Progress{Entries: x.entries, ProcessedBytes: x.bytes, TotalBytes: -1, SkippedBy: x.skipped, Published: x.published})
	}
}

// cause prefers the guard's timeout over the error it produced.
func (x *extractor) cause(err error) error {
	if gerr := x.g.err(); gerr != nil {
		return gerr
	}
	return err
}

// header counts one archive entry against the entry limit.
func (x *extractor) header() error {
	if err := x.g.err(); err != nil {
		return err
	}
	x.entries++
	x.windowStart = x.decoded - x.bytes
	if x.entries > x.lim.MaxEntries {
		return errorf(ErrLimit, "more than %d entries", x.lim.MaxEntries)
	}
	return nil
}

// skip counts an entry that is never created: a link or a special file (D3).
func (x *extractor) skip(link bool) {
	if link {
		x.skipped.Links++
	} else {
		x.skipped.Specials++
	}
	x.g.touch()
}

// payload charges n extracted bytes: progress, the total size and
// extracted ≤ MaxRatio × consumed + grace, checked while streaming.
func (x *extractor) payload(n int) error {
	x.bytes += int64(n)
	if n > 0 {
		x.g.touch()
	}
	if x.bytes > x.lim.MaxTotalBytes {
		return errorf(ErrLimit, "more than %d extracted bytes", x.lim.MaxTotalBytes)
	}
	if c := x.consumed.Load(); x.bytes > x.lim.RatioGraceBytes && (x.bytes-x.lim.RatioGraceBytes)/x.lim.MaxRatio > c {
		return errorf(ErrLimit, "compression ratio above %d", x.lim.MaxRatio)
	}
	return nil
}

// dir creates a directory entry (and its parents) in the staging tree.
func (x *extractor) dir(raw string, zipName bool) error {
	name, err := entryName(raw, true, zipName)
	if err != nil {
		return err
	}
	parents, err := x.names.parents(name)
	if err != nil {
		return err
	}
	exists, err := x.names.add(name, true)
	if err != nil || exists {
		return err
	}
	if err := x.denied(name, true); err != nil {
		return err
	}
	_ = parents // MkdirAll creates them
	if err := x.root.StagingMkdirAll(x.g.ctx, x.staging, name, 0); err != nil {
		return x.fsError(err)
	}
	x.g.touch()
	return nil
}

// file streams one regular entry of exactly size bytes into the staging tree.
func (x *extractor) file(raw string, zipName bool, perm iofs.FileMode, size int64, body io.Reader) error {
	name, err := entryName(raw, false, zipName)
	if err != nil {
		return err
	}
	if size < 0 {
		return errorf(ErrInvalid, "negative entry size")
	}
	parents, err := x.names.parents(name)
	if err != nil {
		return err
	}
	if _, err := x.names.add(name, false); err != nil {
		return err
	}
	if err := x.denied(name, false); err != nil {
		return err
	}
	if len(parents) > 0 {
		if err := x.root.StagingMkdirAll(x.g.ctx, x.staging, parents[len(parents)-1], 0); err != nil {
			return x.fsError(err)
		}
	}
	mode := x.fileMode
	if perm&0111 != 0 {
		mode |= (x.fileMode & 0444) >> 2
	}
	src := &exactReader{x: x, r: body, remaining: size}
	err = x.root.StagingCreate(x.g.ctx, x.staging, name, src, size, mode)
	if src.err != nil {
		return src.err
	}
	if err != nil {
		return x.fsError(err)
	}
	x.progress()
	return nil
}

// denied refuses an entry whose extract target dest/name the denylist
// denies (SPEC-0014 D15). Each entry reads the root's current list, so a
// live swap applies from the next entry on (D16); a denied parent denies
// the entries below it. A merge leaves denied targets out instead, when it
// publishes them.
func (x *extractor) denied(name string, dir bool) error {
	if x.merge {
		return nil
	}
	err := x.root.CheckDenied(x.g.ctx, x.dest+"/"+name, dir)
	if err != nil && !errors.Is(err, fs.ErrDenied) {
		return x.fsError(err)
	}
	return err
}

// fsError maps fs refusals of an entry to archive errors; quota, reserve,
// degraded-root and context errors keep their identity.
func (x *extractor) fsError(err error) error {
	switch {
	case errors.Is(err, fs.ErrQuotaExceeded), errors.Is(err, fs.ErrNoSpace), errors.Is(err, fs.ErrUsageUnknown),
		errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		return err
	case errors.Is(err, fs.ErrExists), errors.Is(err, fs.ErrNotRegular), errors.Is(err, fs.ErrSymlinkRefused):
		return errorf(ErrInvalid, "entry collides with another entry")
	case errors.Is(err, fs.ErrInvalidPath), errors.Is(err, fs.ErrOutsideRoot):
		return errorf(ErrUnsafeEntry, "name violates the path rules")
	case errors.Is(err, fs.ErrLimitExceeded):
		return errorf(ErrLimit, "name or tree exceeds a limit")
	}
	return err
}

// exactReader delivers exactly remaining bytes of an entry, then verifies that
// the entry ends there (size lies are ErrInvalid; a zip reader also checks its
// CRC on that read). It enforces the total-size and ratio limits per read.
type exactReader struct {
	x         *extractor
	r         io.Reader
	remaining int64
	err       error
}

func (e *exactReader) fail(err error) (int, error) {
	if e.err == nil {
		e.err = err
	}
	return 0, e.err
}

func (e *exactReader) Read(p []byte) (int, error) {
	if e.err != nil {
		return 0, e.err
	}
	if e.x.workErr != nil {
		return e.fail(e.x.workErr)
	}
	if err := e.x.g.err(); err != nil {
		return e.fail(err)
	}
	if e.remaining == 0 {
		var probe [1]byte
		n, err := e.r.Read(probe[:])
		switch {
		case n > 0:
			return e.fail(errorf(ErrInvalid, "entry longer than its declared size"))
		case errors.Is(err, io.EOF):
			return 0, io.EOF
		case err == nil:
			return 0, nil
		default:
			return e.fail(errorf(ErrInvalid, "corrupt or truncated entry"))
		}
	}
	if int64(len(p)) > e.remaining {
		p = p[:e.remaining]
	}
	n, err := e.r.Read(p)
	if e.x.workErr != nil {
		return e.fail(e.x.workErr)
	}
	e.remaining -= int64(n)
	if lerr := e.x.payload(n); lerr != nil {
		return e.fail(lerr)
	}
	if err != nil {
		if errors.Is(err, io.EOF) {
			if e.remaining > 0 {
				return e.fail(errorf(ErrInvalid, "entry shorter than its declared size"))
			}
			return n, nil
		}
		if errors.Is(err, errIdle) || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
			return e.fail(err)
		}
		return e.fail(errorf(ErrInvalid, "corrupt or truncated entry"))
	}
	return n, nil
}

// tarHeaderWindow bounds the decompressed tar bytes that are not file
// payload between two entries (DAEMON-02): the header block, local PAX and
// GNU long-name/long-link headers (each ≤ 1 MiB, § Limits), the previous
// entry's padding and the body of a skipped entry. A run of metadata-only
// headers, which archive/tar consumes inside one Next without producing an
// entry, or a large skipped body ends with ErrLimit after one window.
const tarHeaderWindow = 4 << 20

// tarWork sits between the decompressor and tar.Reader and charges every
// byte the tar parser consumes (DAEMON-02), so metadata, padding and the
// discarded bodies of skipped entries cannot bypass the work accounting:
//   - non-payload bytes since the current entry's header ≤ tarHeaderWindow;
//   - all non-payload bytes ≤ MaxTotalBytes;
//   - all decoded bytes ≤ MaxRatio × compressed bytes consumed + grace.
//
// Each check runs before the next read, so one read overshoots by at most
// its buffer; payload bytes are counted by exactReader before that read.
type tarWork struct {
	x *extractor
	r io.Reader
}

func (w *tarWork) Read(p []byte) (int, error) {
	x := w.x
	if x.workErr == nil {
		x.workErr = x.workLimit()
	}
	if x.workErr != nil {
		return 0, x.workErr
	}
	n, err := w.r.Read(p)
	x.decoded += int64(n)
	if errors.Is(err, ErrInvalid) || errors.Is(err, ErrLimit) || errors.Is(err, ErrUnavailable) {
		x.workErr = err // tar.Reader and exactReader would call it a corrupt archive
	}
	return n, err
}

// workLimit reports the first exceeded tar parser work bound.
func (x *extractor) workLimit() error {
	meta := x.decoded - x.bytes
	if meta-x.windowStart > tarHeaderWindow {
		return errorf(ErrLimit, "more than %d bytes of tar metadata or skipped data for one entry", tarHeaderWindow)
	}
	if meta > x.lim.MaxTotalBytes {
		return errorf(ErrLimit, "more than %d bytes of tar metadata or skipped data", x.lim.MaxTotalBytes)
	}
	if c := x.consumed.Load(); x.decoded > x.lim.RatioGraceBytes && (x.decoded-x.lim.RatioGraceBytes)/x.lim.MaxRatio > c {
		return errorf(ErrLimit, "compression ratio above %d", x.lim.MaxRatio)
	}
	return nil
}

// countingReader counts the compressed bytes read from the archive. It ends
// with the guard, so a decoder that reads on without any output (empty
// members, frames or blocks) ends too.
type countingReader struct {
	g *guard
	r io.Reader
	n *atomic.Int64
}

func (c *countingReader) Read(p []byte) (int, error) {
	if err := c.g.err(); err != nil {
		return 0, err
	}
	n, err := c.r.Read(p)
	c.n.Add(int64(n))
	return n, err
}

// countingReaderAt counts the bytes read from the archive by the zip reader.
type countingReaderAt struct {
	r io.ReaderAt
	n *atomic.Int64
}

func (c *countingReaderAt) ReadAt(p []byte, off int64) (int, error) {
	n, err := c.r.ReadAt(p, off)
	c.n.Add(int64(n))
	return n, err
}

// tar extracts a tar stream. PAX and GNU long-name headers are bounded to
// 1 MiB each by archive/tar itself; sparse entries are ErrInvalid.
func (x *extractor) tar(stream io.Reader) error {
	tr := tar.NewReader(stream)
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			if gerr := x.g.err(); gerr != nil {
				return gerr
			}
			if x.workErr != nil {
				return x.workErr
			}
			if errors.Is(err, tar.ErrInsecurePath) {
				return errorf(ErrUnsafeEntry, "insecure name")
			}
			return errorf(ErrInvalid, "corrupt, truncated or oversized tar header")
		}
		if err := x.header(); err != nil {
			return err
		}
		if sparse(hdr) {
			return errorf(ErrInvalid, "sparse tar entries are not supported")
		}
		switch hdr.Typeflag {
		case tar.TypeDir:
			err = x.dir(hdr.Name, false)
		case tar.TypeReg, tar.TypeRegA: //nolint:staticcheck // TypeRegA is the pre-POSIX regular file flag that old archives still carry
			err = x.file(hdr.Name, false, iofs.FileMode(hdr.Mode&0777), hdr.Size, tr)
		default:
			// Links, devices, FIFOs and unknown types (D3).
			x.skip(hdr.Typeflag == tar.TypeSymlink || hdr.Typeflag == tar.TypeLink)
		}
		if err != nil {
			return err
		}
	}
}

// sparse reports GNU (old and PAX) sparse entries.
func sparse(hdr *tar.Header) bool {
	if hdr.Typeflag == tar.TypeGNUSparse {
		return true
	}
	for k := range hdr.PAXRecords {
		if strings.HasPrefix(k, "GNU.sparse.") {
			return true
		}
	}
	return false
}

// zip extracts a zip archive. The central directory is bounded before
// archive/zip reads it; overlapping entry data, encryption and size lies are
// ErrInvalid. The sizes of the entries come from the directory alone, and
// their sum is at most the size of the archive (zipOverlaps). So the ratio
// holds whatever a local header says when an entry is opened.
func (x *extractor) zip(f io.ReaderAt, size int64) error {
	ra := &countingReaderAt{r: f, n: &x.consumed}
	src, dir, err := readZipEnd(ra, size, x.lim.MaxEntries)
	if err != nil {
		return err
	}
	zr, err := zip.NewReader(src, size)
	if err != nil {
		if errors.Is(err, zip.ErrInsecurePath) {
			return errorf(ErrUnsafeEntry, "insecure name")
		}
		return errorf(ErrInvalid, "corrupt zip archive")
	}
	if uint64(len(zr.File)) != dir.entries {
		return errorf(ErrInvalid, "central directory does not match its end record")
	}
	src.opened(ra)
	if err := zipOverlaps(zr.File, size); err != nil {
		return err
	}
	for _, zf := range zr.File {
		if err := x.header(); err != nil {
			return err
		}
		if zf.Flags&0x1 != 0 {
			return errorf(ErrInvalid, "encrypted zip entry")
		}
		mode := zf.Mode()
		isDir := strings.HasSuffix(zf.Name, "/") || mode.IsDir()
		switch {
		case isDir:
			if zf.UncompressedSize64 != 0 {
				return errorf(ErrInvalid, "directory entry with data")
			}
			err = x.dir(zf.Name, true)
		case mode.IsRegular():
			if zf.Method != zip.Store && zf.Method != zip.Deflate {
				return errorf(ErrInvalid, "unsupported zip compression method")
			}
			if zf.UncompressedSize64 > 1<<62 {
				return errorf(ErrLimit, "entry too large")
			}
			var rc io.ReadCloser
			rc, err = zf.Open()
			if err != nil {
				return errorf(ErrInvalid, "corrupt zip entry")
			}
			err = x.file(zf.Name, true, mode.Perm(), int64(zf.UncompressedSize64), rc)
			_ = rc.Close()
		default:
			x.skip(mode&iofs.ModeSymlink != 0)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// zipDir is the central directory archive/zip will read.
type zipDir struct {
	entries, offset, size uint64
	end                   int64 // offset of the record that follows the directory
}

// limits bounds what the end record declares.
func (d zipDir) limits(maxEntries int) error {
	if d.size > maxCentralDir {
		return errorf(ErrLimit, "central directory larger than %d bytes", maxCentralDir)
	}
	if d.entries > uint64(maxEntries) { //nolint:gosec // maxEntries is positive
		return errorf(ErrLimit, "more than %d entries", maxEntries)
	}
	return nil
}

// zipDirectory locates the end of central directory record exactly as
// archive/zip does (last 1 KiB, then the last 65 KiB; the ZIP64 trigger and
// locator rules of readDirectoryEnd), so the directory checked here is the
// one archive/zip parses.
func zipDirectory(ra io.ReaderAt, size int64) (zipDir, error) {
	var buf []byte
	var endOffset int64
	found := false
	for i, n := range []int64{1024, zipEndSearch} {
		n = min(n, size)
		buf = make([]byte, n)
		if _, err := ra.ReadAt(buf, size-n); err != nil && !errors.Is(err, io.EOF) {
			return zipDir{}, errorf(ErrInvalid, "unreadable zip archive")
		}
		if p := zipEndSignature(buf); p >= 0 {
			buf, endOffset, found = buf[p:], size-n+int64(p), true
			break
		}
		if i == 1 || n == size {
			break
		}
	}
	if !found {
		return zipDir{}, errorf(ErrInvalid, "no end of central directory")
	}
	d := zipDir{
		entries: uint64(binary.LittleEndian.Uint16(buf[10:])),
		size:    uint64(binary.LittleEndian.Uint32(buf[12:])),
		offset:  uint64(binary.LittleEndian.Uint32(buf[16:])),
		end:     endOffset,
	}
	if d.entries == 0xffff || d.size == 0xffffffff || d.offset == 0xffffffff {
		if loc := endOffset - zip64LocLen; loc >= 0 {
			var l [zip64LocLen]byte
			if _, err := ra.ReadAt(l[:], loc); err != nil {
				return zipDir{}, errorf(ErrInvalid, "unreadable ZIP64 locator")
			}
			if binary.LittleEndian.Uint32(l[:]) == 0x07064b50 && binary.LittleEndian.Uint32(l[4:]) == 0 && binary.LittleEndian.Uint32(l[16:]) == 1 {
				p := binary.LittleEndian.Uint64(l[8:])
				if p > uint64(size)-zip64EndLen || size < zip64EndLen { //nolint:gosec // size > 0
					return zipDir{}, errorf(ErrInvalid, "ZIP64 record outside the archive")
				}
				var z [zip64EndLen]byte
				if _, err := ra.ReadAt(z[:], int64(p)); err != nil || binary.LittleEndian.Uint32(z[:]) != 0x06064b50 { //nolint:gosec // bounded above
					return zipDir{}, errorf(ErrInvalid, "corrupt ZIP64 record")
				}
				d.entries = binary.LittleEndian.Uint64(z[32:])
				d.size = binary.LittleEndian.Uint64(z[40:])
				d.offset = binary.LittleEndian.Uint64(z[48:])
				d.end = int64(p) //nolint:gosec // bounded above
			}
		}
	}
	return d, nil
}

// zipEndSignature mirrors archive/zip's findSignatureInBlock.
func zipEndSignature(b []byte) int {
	for i := len(b) - zipEndLen; i >= 0; i-- {
		if b[i] == 'P' && b[i+1] == 'K' && b[i+2] == 0x05 && b[i+3] == 0x06 {
			n := int(b[i+zipEndLen-2]) | int(b[i+zipEndLen-1])<<8
			if n+zipEndLen+i > len(b) {
				return -1
			}
			return i
		}
	}
	return -1
}

// checkZipDirectory scans the real central directory bytes with its own
// bounded reader before archive/zip sees them (S-07): the directory must end
// exactly where the end record says (no prefix data, which would let
// archive/zip read headers beyond the declared size), be at most
// maxCentralDir bytes, consist of exactly the declared number of headers
// (full width, not modulo 65 536), and hold at most maxEntries of them.
func checkZipDirectory(ra io.ReaderAt, d zipDir, maxEntries int) error {
	if err := d.limits(maxEntries); err != nil {
		return err
	}
	if d.offset > uint64(d.end) || uint64(d.end)-d.offset != d.size { //nolint:gosec // end ≥ 0
		return errorf(ErrInvalid, "central directory size or offset does not match its end record")
	}
	r := bufio.NewReaderSize(io.NewSectionReader(ra, int64(d.offset), int64(d.size)), 64<<10) //nolint:gosec // bounded above
	var hdr [46]byte
	var count, read uint64
	for read < d.size {
		if _, err := io.ReadFull(r, hdr[:]); err != nil {
			return errorf(ErrInvalid, "truncated central directory header")
		}
		if binary.LittleEndian.Uint32(hdr[:]) != 0x02014b50 {
			return errorf(ErrInvalid, "central directory holds something else than headers")
		}
		count++
		if count > uint64(maxEntries) { //nolint:gosec // maxEntries is positive
			return errorf(ErrLimit, "more than %d entries", maxEntries)
		}
		if count > d.entries {
			return errorf(ErrInvalid, "central directory holds more headers than declared")
		}
		rest := int64(binary.LittleEndian.Uint16(hdr[28:])) + int64(binary.LittleEndian.Uint16(hdr[30:])) + int64(binary.LittleEndian.Uint16(hdr[32:]))
		if n, err := io.CopyN(io.Discard, r, rest); err != nil || n != rest {
			return errorf(ErrInvalid, "truncated central directory header")
		}
		read += 46 + uint64(rest) //nolint:gosec // non-negative
	}
	if read != d.size || count != d.entries {
		return errorf(ErrInvalid, "central directory does not match its end record")
	}
	return nil
}

// zipOverlaps refuses entries whose data ranges overlap each other or lie
// outside the archive (overlapping-entry bombs).
func zipOverlaps(files []*zip.File, size int64) error {
	type span struct{ start, end uint64 }
	spans := make([]span, 0, len(files))
	for _, zf := range files {
		start, err := zf.DataOffset()
		if err != nil || start < 0 {
			return errorf(ErrInvalid, "corrupt zip local header")
		}
		end, ok := checkedAdd(uint64(start), zf.CompressedSize64)
		if !ok || end > uint64(size) { //nolint:gosec // size > 0
			return errorf(ErrInvalid, "zip entry data outside the archive")
		}
		spans = append(spans, span{uint64(start), end})
	}
	sort.Slice(spans, func(i, j int) bool { return spans[i].start < spans[j].start })
	for i := 1; i < len(spans); i++ {
		if spans[i].start < spans[i-1].end {
			return errorf(ErrInvalid, "overlapping zip entries")
		}
	}
	return nil
}
