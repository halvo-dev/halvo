//go:build linux || darwin

package archive

import (
	"context"
	"errors"
	"io"

	"github.com/halvo/halvo/internal/daemon/fs"
)

// Helper decodes the formats whose decoders allocate by sizes the archive
// declares, 7z and rar, in a process of its own (SPEC-0003 D60). This package
// never decodes them itself and treats the helper as untrusted: what it
// answers is one more tar archive, under every rule of Extract and Merge.
type Helper interface {
	// Decode starts to decode src and returns its entries as a tar stream.
	// The stream ends with io.EOF only when the helper ended well, otherwise
	// with an error that matches ErrInvalid, ErrLimit, ErrUnavailable or the
	// cause of ctx. Close ends the helper and waits for it.
	Decode(ctx context.Context, src *fs.Reader) (io.ReadCloser, error)
}

// MaxHelpers is the number of helpers of a node at the same time (§ Limits).
const MaxHelpers = 2

// ErrUnavailable: the node cannot run the helper, so the archive was not read
// (host_requirement_failed).
var ErrUnavailable = errors.New("archive helper unavailable")

// Exit codes of the helper. Every other one but 0 is a crash.
const (
	HelperInvalid     = 3 // corrupt, truncated or inconsistent
	HelperEncrypted   = 4
	HelperMultiVolume = 5 // or truncated: both miss data that the header names
	HelperTooLarge    = 6 // a dictionary, a window or the header
	HelperEntries     = 7
	HelperUnsupported = 8 // a method or a property nobody decodes here
)

// HelperError is the meaning of the exit code of a helper that failed.
func HelperError(code int) error {
	switch code {
	case HelperInvalid:
		return errorf(ErrInvalid, "corrupt or truncated archive")
	case HelperEncrypted:
		return errorf(ErrInvalid, "encrypted archives are not supported")
	case HelperMultiVolume:
		return errorf(ErrInvalid, "a truncated archive or one volume of several")
	case HelperTooLarge:
		return errorf(ErrInvalid, "a dictionary or the header is larger than the decoder allows")
	case HelperEntries:
		return errorf(ErrLimit, "too many entries")
	case HelperUnsupported:
		return errorf(ErrInvalid, "unsupported compression method or property")
	}
	return errorf(ErrInvalid, "the decoder did not finish")
}

// NeedsHelper reports whether f is a format that only a Helper decodes.
func NeedsHelper(f Format) bool { return f == Format7z || f == FormatRar }

// helped extracts an archive that the helper decodes.
func (x *extractor) helped(f *fs.Reader, size int64) error {
	if x.lim.Helper == nil {
		return errorf(ErrInvalid, "unsupported archive format")
	}
	// Nobody here sees how far the helper has read, so the ratio rule takes
	// the whole archive as consumed.
	x.consumed.Store(size)
	stream, err := x.lim.Helper.Decode(x.g.ctx, f)
	if err != nil {
		return err
	}
	defer func() { _ = stream.Close() }()
	work := &tarWork{x: x, r: stream}
	if err = x.tar(work); err != nil {
		return err
	}
	return x.drain(work)
}
