package backup

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/halvo/halvo/internal/daemon/archive"
	"github.com/halvo/halvo/internal/daemon/fs"
	"github.com/halvo/halvo/internal/daemon/runtime"
	"github.com/halvo/halvo/internal/daemon/store"
)

type restoreSource struct {
	io.Reader
	err error
}

func (r *restoreSource) Read(p []byte) (int, error) {
	n, err := r.Reader.Read(p)
	if err != nil && !errors.Is(err, io.EOF) {
		r.err = err
	}
	return n, err
}

type restoreCheckpointError struct{ error }

func (e restoreCheckpointError) Unwrap() error { return e.error }

func restoreEffectCompleted(err error) bool {
	var checkpoint *fs.RestoreCheckpointError
	return errors.As(err, &checkpoint) && checkpoint.OperationCompleted
}

func restoreExtractionError(err error) error {
	var checkpoint restoreCheckpointError
	var fsCheckpoint *fs.RestoreCheckpointError
	switch {
	case errors.As(err, &checkpoint), errors.As(err, &fsCheckpoint):
		return runtime.Failure("backup_failed")
	case errors.Is(err, fs.ErrNoSpace), errors.Is(err, fs.ErrQuotaExceeded):
		return runtime.Failure("restore_space_insufficient")
	case errors.Is(err, context.DeadlineExceeded), errors.Is(err, context.Canceled):
		return err
	case errors.Is(err, fs.ErrPublishStarted):
		return runtime.Failure("restore_incomplete")
	case errors.Is(err, fs.ErrRestoreSealed), errors.Is(err, fs.ErrRestoreUnverified):
		return runtime.Failure("restore_verification_failed")
	case errors.Is(err, fs.ErrLimitExceeded), errors.Is(err, archive.ErrLimit), errors.Is(err, archive.ErrInvalid), errors.Is(err, archive.ErrUnsafeEntry), errors.Is(err, fs.ErrInvalidArgument), errors.Is(err, fs.ErrNotRegular), errors.Is(err, fs.ErrPermission), errors.Is(err, fs.ErrIdentityUnproven):
		return runtime.Failure("restore_verification_failed")
	default:
		return runtime.Failure("backup_failed")
	}
}

// restoreFailure maps a restore storage error to its catalog code and logs
// the cause with the code: the panel only sees the code, and fs errors carry
// no host path, so the operator can tell a seal, an ownership or a foreign
// publication refusal apart.
func restoreFailure(serverID, step string, err error) error {
	mapped := restoreExtractionError(err)
	var failure runtime.Failure
	if errors.As(mapped, &failure) {
		logRestoreFailure(serverID, step, string(failure), err)
	}
	return mapped
}

// restoreVerificationFailure is restore_verification_failed with its logged cause.
func restoreVerificationFailure(serverID, step string, cause error) error {
	logRestoreFailure(serverID, step, "restore_verification_failed", cause)
	return runtime.Failure("restore_verification_failed")
}

func logRestoreFailure(serverID, step, code string, cause error) {
	slog.Warn("restore step failed", "server_id", serverID, "step", step, "error_code", code, "error", cause.Error())
}

// D112 samples are relative, bounded and safe for structured logs and the wire.
func (s *Service) recordRestoreSkips(j *store.RestoreJournal, count uint32, names []string) {
	j.SkippedAbsoluteSymlinks = count
	j.SkippedSample = nil
	remaining := min(count, uint32(16))
	for _, name := range names {
		if remaining == 0 {
			break
		}
		if len(name) > 4096 || !utf8.ValidString(name) || fs.ValidatePath(name) != nil {
			continue
		}
		name = strings.Map(func(r rune) rune {
			if unicode.IsControl(r) || unicode.In(r, unicode.Cf) {
				return -1
			}
			return r
		}, name)
		if len(name) > 256 {
			name = name[:256]
			for !utf8.ValidString(name) {
				name = name[:len(name)-1]
			}
		}
		if fs.ValidatePath(name) == nil {
			j.SkippedSample = append(j.SkippedSample, name)
			remaining--
		}
	}
	if count > 0 {
		slog.Warn("restore skipped absolute symlinks", "server_id", j.ServerID, "skipped_absolute_symlinks", count, "skipped_sample", j.SkippedSample)
	}
}
