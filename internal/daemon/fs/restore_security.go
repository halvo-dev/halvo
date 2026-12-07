//go:build linux || darwin

package fs

import (
	"context"
	"errors"
	"os"
	"path"
	"strings"
	"time"

	"golang.org/x/sys/unix"
)

// Conservative per-key charges include map slack, identity strings and values.
const restoreEntryMemory int64 = 128
const restoreLinkMemory int64 = 128

// MaxRestorableEntries is the upper ceiling from the 256-MiB retained-index
// budget (SPEC-0006 D111). Owned name bytes reduce the practical maximum.
const MaxRestorableEntries int64 = restoreNameBudget / restoreEntryMemory

// RestoreMemoryError is a retained-index refusal, also matching ErrLimitExceeded.
// LimitBytes is an operator budget, never tenant data or a host path.
type RestoreMemoryError struct{ LimitBytes int64 }

func (*RestoreMemoryError) Error() string { return "restore index memory budget exceeded" }
func (*RestoreMemoryError) Unwrap() error { return ErrLimitExceeded }

// RestoreCheckpointError distinguishes a journal callback failure from a failed
// filesystem operation. OperationCompleted means the requested operation finished;
// its returned staging handle/cursor remains valid and must not be blindly retried.
// Otherwise partial effects may exist and the normal restore cleanup rules apply.
type RestoreCheckpointError struct {
	OperationCompleted bool
	cause              error
}

func (*RestoreCheckpointError) Error() string   { return "restore progress checkpoint failed" }
func (e *RestoreCheckpointError) Unwrap() error { return e.cause }

// restoreOperation pins the owner through the callback while releasing the
// metadata gate first. Materialization records only counters inside the gate.
func (r *Root) restoreOperation(ctx context.Context, owner *FenceOwner) (context.Context, func(*error), error) {
	return r.restoreOperationDuration(ctx, owner, r.cfg.Limits.Duration)
}

func (r *Root) restoreOperationDuration(ctx context.Context, owner *FenceOwner, duration time.Duration) (context.Context, func(*error), error) {
	checkpointCtx := ctx
	leave, err := r.holdOwner(owner)
	if err != nil {
		return ctx, func(*error) {}, err
	}
	ctx, done, err := r.enterDuration(ctx, duration)
	if err == nil {
		var st unix.Stat_t
		err = unix.Fstat(int(r.dir.Fd()), &st)
		if err == nil && identity(st) != owner.rootKey {
			err = ErrFenceMismatch
		}
	}
	if err != nil {
		done()
		leave()
		return ctx, func(*error) {}, err
	}
	return ctx, func(result *error) {
		done()
		defer leave()
		owner.finishCheckpoint(checkpointCtx, result)
	}, nil
}

func (o *FenceOwner) finishCheckpoint(ctx context.Context, result *error) {
	if err := o.restoreCheckpoint(ctx); err != nil {
		var checkpoint *RestoreCheckpointError
		if errors.As(err, &checkpoint) {
			checkpoint.OperationCompleted = *result == nil
		}
		*result = errors.Join(*result, err)
	}
}

// restoreResolve expands links one hop at a time, with no kernel-followed
// symlink. roots is staging first, then the already-published live tree during
// publication. Dangling targets are permitted but rechecked before publication,
// so forward links cannot conceal an eventual escape. Expansion is bounded.
func restoreResolve(ctx context.Context, roots []*os.File, target, name string, lim RestoreLimits) error {
	if err := restoreLinkSyntax(target, name, lim); err != nil {
		return err
	}
	var resolved []string
	if parent := path.Dir(name); parent != "." {
		resolved = strings.Split(parent, "/")
	}
	pending := strings.Split(target, "/")
	hops := 0
	for len(pending) > 0 {
		if err := ctx.Err(); err != nil {
			return err
		}
		component := pending[0]
		pending = pending[1:]
		switch component {
		case "", ".":
			continue
		case "..":
			if len(resolved) == 0 {
				return ErrOutsideRoot
			}
			resolved = resolved[:len(resolved)-1]
			continue
		}
		rel := strings.Join(append(append([]string{}, resolved...), component), "/")
		if err := restorePath(rel, lim); err != nil {
			return err
		}
		link, found, err := restoreLookup(roots, rel, lim, len(pending) > 0)
		if err != nil {
			if errors.Is(err, unix.ELOOP) || errors.Is(err, unix.ENOTDIR) || errors.Is(err, unix.ENOENT) {
				return restoreSuffixContained(pending, len(resolved)+1)
			}
			return err
		}
		if found {
			hops++
			if hops > 40 {
				return restoreSuffixContained(pending, len(resolved)+1)
			}
			if err = restoreLinkSyntax(link, rel, lim); err != nil {
				return err
			}
			pending = append(strings.Split(link, "/"), pending...)
			if len(pending) > 2*lim.MaxPathBytes {
				return ErrLimitExceeded
			}
			continue
		}
		resolved = append(resolved, component)
	}
	return nil
}

// restoreLookup reads only no-follow metadata and literal link bytes. A missing
// staged name falls back to its live counterpart for merge/crash replay.
func restoreLookup(roots []*os.File, rel string, lim RestoreLimits, needsDirectory bool) (string, bool, error) {
	for index, root := range roots {
		parent, err := openAt(int(root.Fd()), path.Dir(rel), unix.O_RDONLY|unix.O_DIRECTORY, 0)
		if errors.Is(err, unix.ENOENT) {
			continue
		}
		if err != nil {
			return "", false, err
		}
		var st unix.Stat_t
		err = unix.Fstatat(int(parent.Fd()), path.Base(rel), &st, unix.AT_SYMLINK_NOFOLLOW)
		if errors.Is(err, unix.ENOENT) {
			_ = parent.Close()
			continue
		}
		if err != nil {
			_ = parent.Close()
			return "", false, err
		}
		if st.Mode&unix.S_IFMT != unix.S_IFLNK {
			_ = parent.Close()
			if needsDirectory && st.Mode&unix.S_IFMT != unix.S_IFDIR {
				return "", false, unix.ENOTDIR
			}
			return "", false, nil
		}
		if index > 0 {
			_ = parent.Close()
			return "", false, unix.ELOOP
		} // live tenant links are opaque
		buf := make([]byte, lim.MaxLinkBytes+1)
		n, err := unix.Readlinkat(int(parent.Fd()), path.Base(rel), buf)
		_ = parent.Close()
		if err != nil {
			return "", false, err
		}
		if n > lim.MaxLinkBytes {
			return "", false, ErrLimitExceeded
		}
		return string(buf[:n]), true, nil
	}
	return "", false, unix.ENOENT
}

func restoreLinkSyntax(target, name string, lim RestoreLimits) error {
	return restoreTarget(target, name, lim)
}

// An unresolvable component cannot hide a lexical escape in the remaining
// suffix, including after earlier symlink expansions changed its depth.
func restoreSuffixContained(parts []string, depth int) error {
	for _, part := range parts {
		switch part {
		case "", ".":
		case "..":
			depth--
		default:
			depth++
		}
		if depth < 0 {
			return ErrOutsideRoot
		}
	}
	return nil
}
