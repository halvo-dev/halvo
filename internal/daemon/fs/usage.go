//go:build linux || darwin

package fs

import (
	"errors"
	iofs "io/fs"
	"time"

	"golang.org/x/sys/unix"
)

// ErrUsageUnknown matches every allocation refused because the root's usage is
// not reconciled (a failed initial scan, an uncertain metadata update or a
// failed DiskUsage; SPEC-0003 D5, S5). Reads, listings and deletes are not
// affected. The returned error also matches ErrBusy (existing callers) and the
// sanitized cause of the failed reconciliation.
var ErrUsageUnknown = errors.New("disk usage unknown")

// degradedError is an allocation refused on an unreconciled root.
type degradedError struct{ cause error }

func degraded(cause error) error { return &degradedError{cause: cause} }

func (e *degradedError) Error() string {
	if e.cause == nil {
		return ErrUsageUnknown.Error()
	}
	return ErrUsageUnknown.Error() + ": " + e.cause.Error()
}

func (e *degradedError) Is(target error) bool { return target == ErrUsageUnknown || target == ErrBusy }
func (e *degradedError) Unwrap() error        { return e.cause }

// UsageState reports whether the root's usage is reconciled, the committed
// usage and the time of the last successful reconciliation (zero if none).
// While known is false, allocations fail with ErrUsageUnknown.
func (r *Root) UsageState() (known bool, used int64, reconciledAt time.Time) {
	fs, s := r.accounting, r.usageState
	fs.Lock()
	defer fs.Unlock()
	return s.scanErr == nil, s.usage, s.reconciledAt
}

// ValidatePath checks name against the public tenant path rules with the
// default structural limits (relative, canonical, ≤ 4096 bytes, ≤ 64
// components of ≤ 255 bytes, no NUL or backslash, not inside the recovery
// area). "." (the root) is invalid here. It lets archive and SFTP reject a
// name before any file access; every operation checks it again.
func ValidatePath(name string) error {
	if err := validate(name, false, DefaultLimits()); err != nil {
		return failure("validate", name, err)
	}
	return nil
}

// Modes returns the root's FileMode and DirMode (SPEC-0002 Options).
func (r *Root) Modes() (file, dir iofs.FileMode) {
	return r.cfg.Options.FileMode, r.cfg.Options.DirMode
}

// QuotaBytes returns the root's quota.
func (r *Root) QuotaBytes() int64 { q, _ := r.policy(); return q }

// IsDir, IsRegular and IsSymlink classify an Entry by its file type bits
// without another system call.
func (e Entry) IsDir() bool     { return e.Mode&unix.S_IFMT == unix.S_IFDIR }
func (e Entry) IsRegular() bool { return e.Mode&unix.S_IFMT == unix.S_IFREG }
func (e Entry) IsSymlink() bool { return e.Mode&unix.S_IFMT == unix.S_IFLNK }

// Perm returns the permission bits of an Entry (no setuid, setgid, sticky).
func (e Entry) Perm() iofs.FileMode { return iofs.FileMode(e.Mode & 0777) }
