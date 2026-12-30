//go:build linux || darwin

// Package decoder decodes 7z and rar archives into a tar stream (SPEC-0003
// D60). It is the only importer of the two modules that parse them, and Main
// runs it only as the archive helper: a process without network, files and
// rights, which the daemon starts for one archive and then trusts with
// nothing. The daemon's own process never decodes these formats: Main refuses
// outside the sandbox, and only cmd/halvod imports this package.
//
// The limits here keep an honest archive inside the memory of the helper and
// name the reason for a refusal. A decoder that breaks them is stopped by the
// cgroup, by the daemon's limits on the tar stream and by its time limits.
package decoder

import (
	"archive/tar"
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	iofs "io/fs"
	"os"

	"github.com/halvo/halvo/internal/daemon/archive"
	"github.com/halvo/halvo/internal/daemon/backup"
)

// Limits of § Limits (S-07).
const (
	maxHeader  = 64 << 20
	maxEntries = 100_000
)

// maxDictionary is one of them, too. The fuzz targets lower it, because each
// of their workers would fill it again and again.
var maxDictionary uint64 = 256 << 20

// The reasons for a refusal; each has its exit code (exitCode).
var (
	errInvalid     = errors.New("decoder: invalid archive")
	errEncrypted   = errors.New("decoder: encrypted archive")
	errMultiVolume = errors.New("decoder: truncated or multi-volume archive")
	errTooLarge    = errors.New("decoder: dictionary or header too large")
	errEntries     = errors.New("decoder: too many entries")
	errUnsupported = errors.New("decoder: unsupported method or property")
)

func exitCode(err error) int {
	switch {
	case err == nil:
		return 0
	case errors.Is(err, errEncrypted):
		return archive.HelperEncrypted
	case errors.Is(err, errMultiVolume):
		return archive.HelperMultiVolume
	case errors.Is(err, errTooLarge):
		return archive.HelperTooLarge
	case errors.Is(err, errEntries):
		return archive.HelperEntries
	case errors.Is(err, errUnsupported):
		return archive.HelperUnsupported
	}
	return archive.HelperInvalid
}

// Main is the archive helper: it reads the archive from descriptor 3, writes
// the tar stream to standard output and returns the exit code. It never
// writes a message, because all it could say comes from the archive.
func Main() int {
	if failure := backup.ConfineArchiveHelper(); failure != 0 {
		return int(failure)
	}
	f := os.NewFile(3, "archive")
	info, err := f.Stat()
	if err != nil {
		return archive.HelperInvalid
	}
	return Run(f, info.Size(), os.Stdout)
}

// Run decodes the archive r of size bytes to w and returns the exit code of
// the helper.
func Run(r io.ReaderAt, size int64, w io.Writer) int { return exitCode(Decode(r, size, w)) }

// Decode writes the entries of the 7z or rar archive r of size bytes to w as a
// tar stream: files with their content and permission bits, directories, and
// every link or special entry as one that the daemon counts and leaves out.
// The names are those of the archive; the daemon checks them. The end of the
// tar is written only after the whole archive decoded without an error.
func Decode(r io.ReaderAt, size int64, w io.Writer) (err error) {
	defer func() {
		// The modules index by values of the archive.
		if p := recover(); p != nil {
			err = fmt.Errorf("%w: panic", errInvalid)
		}
	}()
	var head [8]byte
	if n, e := r.ReadAt(head[:min(int64(len(head)), size)], 0); e != nil && !errors.Is(e, io.EOF) {
		return errInvalid
	} else if n < 7 {
		return errMultiVolume
	}
	buffered := bufio.NewWriterSize(w, 64<<10)
	out := &output{tw: tar.NewWriter(buffered), buf: make([]byte, 64<<10)}
	switch {
	case bytes.HasPrefix(head[:], archive.Magic7z):
		err = sevenZip(r, size, out)
	case bytes.HasPrefix(head[:], archive.MagicRar):
		err = rar(io.NewSectionReader(r, 0, size), out)
	default:
		err = errInvalid
	}
	if err != nil {
		return err
	}
	if err = out.tw.Close(); err != nil {
		return fmt.Errorf("%w: %w", errInvalid, err)
	}
	return buffered.Flush()
}

// output is the tar stream.
type output struct {
	tw  *tar.Writer
	buf []byte
}

// entry writes one entry of the archive. body must end after size bytes; it is
// read to its end in any case, because the entries behind it may need that.
func (o *output) entry(name string, mode iofs.FileMode, size int64, body io.Reader) error {
	hdr := &tar.Header{Name: name, Mode: int64(mode.Perm())}
	switch {
	case mode.IsDir():
		if size != 0 {
			return errInvalid
		}
		hdr.Typeflag = tar.TypeDir
		if name == "" || name[len(name)-1] != '/' {
			hdr.Name += "/"
		}
	case mode.IsRegular():
		hdr.Typeflag, hdr.Size = tar.TypeReg, size
	case mode&iofs.ModeSymlink != 0:
		hdr.Typeflag = tar.TypeSymlink
	default:
		hdr.Typeflag = tar.TypeFifo
	}
	if size < 0 {
		return errInvalid
	}
	if err := o.tw.WriteHeader(hdr); err != nil {
		return fmt.Errorf("%w: %w", errInvalid, err)
	}
	if body == nil {
		return nil
	}
	var to io.Writer = o.tw
	if hdr.Typeflag != tar.TypeReg {
		to = io.Discard
	}
	n, err := io.CopyBuffer(struct{ io.Writer }{to}, struct{ io.Reader }{body}, o.buf)
	switch {
	case err != nil:
		return err
	case n != size:
		return errInvalid
	}
	return nil
}
