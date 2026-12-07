//go:build linux || darwin

package archive

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"path"
	"strings"
	"time"
	"unicode"

	"github.com/halvo/halvo/internal/daemon/fs"
)

// The trailer members of the entry stream (SPEC-0014 D14, D47, D62). They
// follow every selected entry; a selection whose base name is one of them
// is ErrInvalid.
const (
	// SkippedMember lists the entries the stream left out and why.
	SkippedMember = "HALVO-SKIPPED.txt"
	// TruncatedMember ends a stream that reached its entry or byte bound.
	TruncatedMember = "HALVO-TRUNCATED.txt"
)

// maxSkippedLines bounds the names SkippedMember lists; the count is exact.
const maxSkippedLines = 1000

// EntriesResult is the outcome of StreamEntries. Entries and Bytes count the
// selected tree's members (directories and files) and their payload, not
// the trailer members.
type EntriesResult struct {
	Entries   int
	Bytes     int64
	Skipped   int
	Truncated bool
}

// Reasons an entry is left out of the stream (one line per entry in
// SkippedMember).
const (
	skipSpecial         = "special file"
	skipSymlink         = "symbolic link (not followed)"
	skipHardlink        = "multiply linked file"
	skipDenied          = "denied by the file denylist"
	skipUnrepresentable = "name not representable"
	skipChanged         = "changed while it was read"
)

// StreamEntries writes a gzip-compressed POSIX tar of the selected entries to
// w (SPEC-0014 D14, D47, D62): the multi-file download. paths are 1–100
// in-root paths with pairwise different base names that do not overlap;
// each contributes its base name as a top-level member and, for a
// directory, its tree. Nothing is staged: members are walked and written as
// they are read. No link is followed (symlinks are left out), and special
// files, multiply linked files and names the path policy refuses are left
// out too; every left-out entry is counted and listed (bounded) in a final
// SkippedMember. A file that shrinks while it is read is padded to its
// header size and listed as changed; one that grows is read up to its size
// at open.
//
// The denylist (D15, D16) is checked for every entry with the root's list
// at that entry: a denied selected path is ErrDenied before any byte is
// written (the caller answers file_denied), a denied entry below a selected
// directory is left out and listed. lim bounds the stream: MaxEntries the
// visited entries, MaxTotalBytes the uncompressed payload (reaching either
// ends the tar with a TruncatedMember, D47), MaxDuration and IdleTimeout
// the time (an error: the stream is then incomplete). w must enforce its
// own transport deadline; a blocked Write cannot be interrupted.
func StreamEntries(ctx context.Context, root *fs.Root, w io.Writer, paths []string, lim Limits) (EntriesResult, error) {
	if root == nil || w == nil {
		return EntriesResult{}, fs.ErrInvalidArgument
	}
	if err := checkSelection(paths); err != nil {
		return EntriesResult{}, err
	}
	for _, p := range paths {
		if b := path.Base(p); b == SkippedMember || b == TruncatedMember {
			return EntriesResult{}, errorf(ErrInvalid, "a selected name is reserved for the stream")
		}
	}
	lim = lim.normalized()
	g, stop := newGuard(ctx, lim)
	defer stop()
	tops := make([]fs.Entry, len(paths))
	for i, p := range paths {
		e, err := root.Lstat(g.ctx, p)
		if err != nil {
			return EntriesResult{}, err
		}
		if err = root.CheckDenied(g.ctx, p, e.IsDir()); err != nil {
			return EntriesResult{}, err
		}
		tops[i] = e
	}
	gz, err := gzip.NewWriterLevel(&guardWriter{g: g, w: w}, gzip.BestSpeed)
	if err != nil {
		return EntriesResult{}, err
	}
	s := &entryStream{g: g, root: root, lim: lim, tw: tar.NewWriter(gz), buf: make([]byte, 256<<10)}
	for i, p := range paths {
		if err = s.visit(p, path.Base(p), tops[i]); err != nil || s.res.Truncated {
			break
		}
	}
	if err == nil {
		err = s.trailer()
	}
	if err == nil {
		err = streamWriteError(s.tw.Close())
	}
	if err == nil {
		err = gz.Close()
	}
	if gerr := g.err(); gerr != nil && err != nil {
		err = gerr
	}
	return s.res, err
}

// checkSelection enforces the selection rules shared with Compress: 1–100
// valid paths, pairwise different base names, no overlap.
func checkSelection(inputs []string) error {
	if len(inputs) == 0 {
		return errorf(ErrInvalid, "no inputs")
	}
	if len(inputs) > maxInputs {
		return errorf(ErrLimit, "more than %d inputs", maxInputs)
	}
	bases := make(map[string]bool, len(inputs))
	for i, in := range inputs {
		if err := fs.ValidatePath(in); err != nil {
			return errorf(ErrInvalid, "invalid input path")
		}
		b := path.Base(in)
		if bases[b] {
			return errorf(ErrInvalid, "two inputs share the base name")
		}
		bases[b] = true
		for _, other := range inputs[:i] {
			if in == other || strings.HasPrefix(in, other+"/") || strings.HasPrefix(other, in+"/") {
				return errorf(ErrInvalid, "overlapping inputs")
			}
		}
	}
	return nil
}

type entryStream struct {
	g       *guard
	root    *fs.Root
	lim     Limits
	tw      *tar.Writer
	buf     []byte
	visited int
	res     EntriesResult
	lines   []string
}

func (s *entryStream) skip(reason, name string) {
	s.res.Skipped++
	if len(s.lines) < maxSkippedLines {
		s.lines = append(s.lines, reason+"\t"+printable(name))
	}
	s.g.touch()
}

// visit streams the entry src (member name name, metadata e) and its tree.
func (s *entryStream) visit(src, name string, e fs.Entry) error {
	if err := s.g.err(); err != nil {
		return err
	}
	s.visited++
	if s.visited > s.lim.MaxEntries {
		s.res.Truncated = true
		return nil
	}
	switch {
	case !e.Addressable:
		s.skip(skipUnrepresentable, name)
		return nil
	case e.IsSymlink():
		s.skip(skipSymlink, name)
		return nil
	case e.IsRegular() && e.Links > 1:
		s.skip(skipHardlink, name)
		return nil
	case !e.IsRegular() && !e.IsDir():
		s.skip(skipSpecial, name)
		return nil
	}
	if err := s.root.CheckDenied(s.g.ctx, src, e.IsDir()); err != nil {
		if errors.Is(err, fs.ErrDenied) {
			s.skip(skipDenied, name)
			return nil
		}
		return err
	}
	if e.IsRegular() {
		return s.file(src, name, e)
	}
	return s.dir(src, name, e)
}

func (s *entryStream) dir(src, name string, e fs.Entry) error {
	d, err := s.root.OpenDir(s.g.ctx, src)
	switch {
	case errors.Is(err, fs.ErrDenied):
		s.skip(skipDenied, name)
		return nil
	case changed(err):
		s.skip(skipChanged, name)
		return nil
	case err != nil:
		return err
	}
	defer func() { _ = d.Close() }()
	hdr := &tar.Header{Typeflag: tar.TypeDir, Name: name + "/", Mode: int64(e.Perm()), ModTime: e.ModTime.Truncate(time.Second), Format: tar.FormatPAX}
	if err = s.tw.WriteHeader(hdr); err != nil {
		return streamWriteError(err)
	}
	s.res.Entries++
	for {
		page, err := d.Next(s.g.ctx, 256)
		for _, child := range page {
			if err := s.visit(src+"/"+child.Name, name+"/"+child.Name, child); err != nil {
				return err
			}
			if s.res.Truncated {
				return nil
			}
		}
		switch {
		case errors.Is(err, io.EOF), err == nil && len(page) == 0:
			return nil
		case changed(err):
			// An entry vanished between the page and its metadata; the
			// rest of that page is lost, the directory is listed.
			s.skip(skipChanged, name+"/")
		case err != nil:
			return err
		}
	}
}

func (s *entryStream) file(src, name string, e fs.Entry) error {
	f, err := s.root.Open(s.g.ctx, src, max(e.Size, s.root.QuotaBytes(), 1))
	switch {
	case errors.Is(err, fs.ErrDenied):
		s.skip(skipDenied, name)
		return nil
	case errors.Is(err, fs.ErrHardlinkRefused):
		s.skip(skipHardlink, name)
		return nil
	case changed(err):
		s.skip(skipChanged, name)
		return nil
	case err != nil:
		return err
	}
	defer func() { _ = f.Close() }()
	st := f.Stat()
	if st.Size > s.lim.MaxTotalBytes-s.res.Bytes {
		s.res.Truncated = true
		return nil
	}
	hdr := &tar.Header{Typeflag: tar.TypeReg, Name: name, Size: st.Size, Mode: int64(st.Perm()), ModTime: st.ModTime.Truncate(time.Second), Format: tar.FormatPAX}
	if err = s.tw.WriteHeader(hdr); err != nil {
		return streamWriteError(err)
	}
	n, err := copyContent(s.g, s.tw, io.NewSectionReader(f, 0, st.Size), s.buf, &s.res.Bytes)
	if err != nil {
		return err
	}
	if n < st.Size {
		// The file shrank: pad to the header size and list it.
		if err = s.pad(st.Size - n); err != nil {
			return err
		}
		s.skip(skipChanged, name)
	}
	s.res.Entries++
	s.g.touch()
	return nil
}

func (s *entryStream) pad(n int64) error {
	zero := make([]byte, min(n, int64(len(s.buf))))
	for n > 0 {
		k := min(n, int64(len(zero)))
		if _, err := s.tw.Write(zero[:k]); err != nil {
			return streamWriteError(err)
		}
		n -= k
	}
	return nil
}

// changed matches the fs errors of an entry that was removed, replaced by a
// link or another type, or grew beyond its bound since it was listed.
func changed(err error) bool {
	return errors.Is(err, fs.ErrNotFound) || errors.Is(err, fs.ErrSymlinkRefused) || errors.Is(err, fs.ErrNotRegular) ||
		errors.Is(err, fs.ErrLimitExceeded) || errors.Is(err, fs.ErrBusy)
}

// trailer writes SkippedMember and TruncatedMember when they apply.
func (s *entryStream) trailer() error {
	now := time.Now().Truncate(time.Second)
	if s.res.Skipped > 0 {
		var b strings.Builder
		fmt.Fprintf(&b, "Halvo left %d entries out of this archive.\n", s.res.Skipped)
		for _, l := range s.lines {
			b.WriteString(l)
			b.WriteByte('\n')
		}
		if s.res.Skipped > len(s.lines) {
			fmt.Fprintf(&b, "... and %d more.\n", s.res.Skipped-len(s.lines))
		}
		if err := s.member(SkippedMember, b.String(), now); err != nil {
			return err
		}
	}
	if s.res.Truncated {
		text := fmt.Sprintf("Halvo truncated this archive: it reached its bound of %d entries or %d bytes. Download fewer entries at once.\n", s.lim.MaxEntries, s.lim.MaxTotalBytes)
		if err := s.member(TruncatedMember, text, now); err != nil {
			return err
		}
	}
	return nil
}

func (s *entryStream) member(name, text string, mtime time.Time) error {
	if err := s.tw.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: name, Size: int64(len(text)), Mode: 0o644, ModTime: mtime, Format: tar.FormatPAX}); err != nil {
		return streamWriteError(err)
	}
	_, err := io.WriteString(s.tw, text)
	return streamWriteError(err)
}

// printable renders a name for SkippedMember: control and format characters
// become '?', at most 512 bytes.
func printable(name string) string {
	var b strings.Builder
	for _, r := range strings.ToValidUTF8(name, "�") {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			r = '?'
		}
		if b.Len()+len(string(r)) > 512 {
			break
		}
		b.WriteRune(r)
	}
	return b.String()
}
