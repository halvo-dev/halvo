package fileops

import (
	"context"
	"errors"
	"os"

	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/internal/daemon/fs"
)

// FileCode maps an fs error to a catalog code (§ Error cases); no fs detail
// or host path ever reaches the response.
func FileCode(err error) (apierrors.Code, string) {
	switch {
	// SPEC-0014 D15: a denied path (or a list not loaded yet, which fails
	// closed) is 403 file_denied.
	case errors.Is(err, fs.ErrDenied):
		return apierrors.FileDenied, ""
	case errors.Is(err, fs.ErrNameExhausted):
		return apierrors.NameExhausted, ""
	case errors.Is(err, fs.ErrUsageUnknown):
		return apierrors.DiskUsageUnknown, "30"
	case errors.Is(err, fs.ErrNotFound), errors.Is(err, fs.ErrOutsideRoot):
		return apierrors.NotFound, ""
	case errors.Is(err, fs.ErrInvalidPath), errors.Is(err, fs.ErrInvalidArgument):
		return apierrors.ValidationFailed, ""
	case errors.Is(err, fs.ErrSymlinkRefused), errors.Is(err, fs.ErrHardlinkRefused), errors.Is(err, fs.ErrNotRegular), errors.Is(err, fs.ErrNotEmpty):
		return apierrors.FileTypeUnsupported, ""
	case errors.Is(err, fs.ErrExists):
		return apierrors.FileExists, ""
	case errors.Is(err, fs.ErrQuotaExceeded):
		return apierrors.QuotaExceeded, ""
	case errors.Is(err, fs.ErrNoSpace):
		return apierrors.DiskReserveExceeded, ""
	case errors.Is(err, fs.ErrLimitExceeded):
		return apierrors.FileLimitExceeded, ""
	case errors.Is(err, context.DeadlineExceeded), errors.Is(err, os.ErrDeadlineExceeded):
		return apierrors.FileOperationTimeout, ""
	case errors.Is(err, fs.ErrBusy):
		// A write waited 10 s for a quota repair's gate (SPEC-0004 D61,
		// D89: the seven File API writers declare server_busy).
		return apierrors.ServerBusy, "10"
	}
	return apierrors.Internal, ""
}
