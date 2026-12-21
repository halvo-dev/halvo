//go:build linux || darwin

package fs

import (
	"context"
	"errors"
	"io"
	"os"
	"time"

	"golang.org/x/sys/unix"
)

// OwnershipLimits bounds one RepairOwnership pass (S-07). A zero field
// selects the root's configured scan budget (Config.ScanBudget, else
// Limits.WalkEntries and Limits.Duration); larger values are capped like
// ScanBudget (10,000,000 entries, 24 hours). Negative values are
// ErrInvalidArgument.
type OwnershipLimits struct {
	MaxEntries  int64
	MaxDuration time.Duration
}

// OwnershipReport counts one RepairOwnership pass. It is filled in on every
// return, partially when the pass stopped early. Apart from Entries and
// Changed every counter names entries the pass deliberately left as they
// were.
type OwnershipReport struct {
	// Entries counts the directory entries examined below the root.
	Entries int64
	// Changed counts the inodes, the root directory included, whose owner
	// was set.
	Changed int64
	// Symlinks are never followed and never changed.
	Symlinks int64
	// Hardlinks counts multiply linked non-directories: the kernel records
	// no provenance, so another name may lie outside the root.
	Hardlinks int64
	// Mounts counts mount points below the root, bind mounts on the same
	// filesystem included: never entered and never changed.
	Mounts int64
	// Special counts FIFOs, sockets and devices: never opened, never changed.
	Special int64
	// Raced counts entries replaced between their stat and the checked open
	// (for example a symlink swapped in): the replacement is never followed.
	Raced int64
	// Deep counts directories at the depth bound: their own owner is
	// repaired, their contents are not visited.
	Deep int64
	// Failed counts entries whose stat, open, listing or chown failed.
	Failed int64
}

// Untouched is the number of examined entries left unrepaired for a reason
// other than an already correct owner.
func (o OwnershipReport) Untouched() int64 {
	return o.Symlinks + o.Hardlinks + o.Mounts + o.Special + o.Raced + o.Deep + o.Failed
}

// openOwned opens an entry for RepairOwnership. Tests replace this seam only
// to replace an entry between its stat and its open.
var openOwned = openTreeFile

// Ownership-walk bounds that equal the ScanBudget caps.
const (
	maxOwnershipEntries  = 10000000
	maxOwnershipDuration = 24 * time.Hour
)

// RepairOwnership sets the root's Owner (the effective host IDs of the
// container user, resolved by internal/daemon/idmap; SPEC-0002 D36, D37) on
// the root directory and on every directory and singly linked regular file
// below it whose owner or group differs: the daemon's chown on start
// (F2-ER-12). It is a trusted, owner-bound operation: the caller never
// chooses the IDs, and it is never tenant-accessible. Linux clears setuid and
// setgid on every regular file whose owner it changes; no mode is set.
//
// Never follow a link, never leave the root: directories are listed through
// pinned descriptors, and an entry is changed only through its own
// identity-checked descriptor (openTreeFile, which resolves one component
// with RESOLVE_BENEATH|RESOLVE_NO_SYMLINKS|RESOLVE_NO_MAGICLINKS|
// RESOLVE_NO_XDEV on Linux), never by name. Symlinks, multiply linked files,
// special files and mount points are skipped and counted; an entry replaced
// between its stat and its open is skipped and counted. A failure on one
// entry is counted and the pass continues with the next one.
//
// The pass stops with ErrLimitExceeded after lim.MaxEntries entries, with
// context.DeadlineExceeded after lim.MaxDuration or the caller's deadline,
// with ErrNoSpace when the filesystem is at its free reserve (the metadata
// admission of Chmod, taken once), with ErrFenced during a restore fence,
// with ErrBusy when an exclusive repair keeps the RepairGate for 10 s and
// with ErrClosed after Close.
// Every entry enters the RepairGate shared and the metadata gate, as every
// write does; neither is held from one entry to the next. A rerun starts at
// the root again and changes only what is still wrong.
func (r *Root) RepairOwnership(ctx context.Context, lim OwnershipLimits) (OwnershipReport, error) {
	var report OwnershipReport
	if lim.MaxEntries < 0 || lim.MaxDuration < 0 {
		return report, failure("chown", ".", ErrInvalidArgument)
	}
	entries, duration := r.scanEntries(), r.scanDuration()
	if lim.MaxEntries > 0 {
		entries = min(lim.MaxEntries, maxOwnershipEntries)
	}
	if lim.MaxDuration > 0 {
		duration = min(lim.MaxDuration, maxOwnershipDuration)
	}
	ctx, cancel := context.WithTimeout(ctx, duration)
	defer cancel()
	w := ownershipWalk{r: r, ctx: ctx, owner: r.cfg.Options.Owner, max: entries, report: &report}
	var dir *os.File
	var token *reservation
	defer func() {
		if token != nil {
			token.release()
		}
	}()
	err := w.step(func() error {
		// One inode change at a time: the filesystem-metadata admission of
		// Chmod, held for the pass (S-06; copy-on-write filesystems
		// allocate metadata for an owner change).
		_, block, err := space(int(r.dir.Fd()))
		if err != nil {
			return err
		}
		if token, err = r.reserve(w.ctx, 2*block, false); err != nil {
			return err
		}
		var st unix.Stat_t
		if err = unix.Fstat(int(r.dir.Fd()), &st); err != nil {
			return err
		}
		w.rootStat = st
		w.repair(r.dir, st)
		dir, err = r.open(".", unix.O_RDONLY|unix.O_DIRECTORY)
		return err
	})
	if err == nil {
		err = w.dir(dir, 0)
	}
	if dir != nil {
		_ = dir.Close()
	}
	return report, failure("chown", ".", err)
}

type ownershipWalk struct {
	r     *Root
	ctx   context.Context
	owner Owner
	// rootStat is the root directory's metadata; an entry on another
	// device is a mount point.
	rootStat unix.Stat_t
	max      int64
	report   *OwnershipReport
}

// step runs fn inside the RepairGate (shared) and the metadata gate, in the
// order of enterWrite.
func (w *ownershipWalk) step(fn func() error) error {
	if err := w.ctx.Err(); err != nil {
		return err
	}
	leave, err := w.r.enterRepair(w.ctx)
	if err != nil {
		return err
	}
	defer leave()
	_, done, err := w.r.enter(w.ctx)
	if err != nil {
		return err
	}
	defer done()
	return fn()
}

// dir repairs the entries of a pinned directory page by page and descends
// into its directories. It returns only errors that end the pass.
func (w *ownershipWalk) dir(dir *os.File, depth int) error {
	for {
		var entries []os.DirEntry
		var end error
		if err := w.step(func() error {
			entries, end = dir.ReadDir(w.r.cfg.Limits.PageEntries)
			return nil
		}); err != nil {
			return err
		}
		for _, entry := range entries {
			w.report.Entries++
			if w.report.Entries > w.max {
				return ErrLimitExceeded
			}
			var child *os.File
			if err := w.step(func() error {
				child = w.entry(dir, entry.Name(), depth)
				return nil
			}); err != nil {
				return err
			}
			if child != nil {
				err := w.dir(child, depth+1)
				_ = child.Close()
				if err != nil {
					return err
				}
			}
		}
		if end != nil {
			if !errors.Is(end, io.EOF) {
				w.report.Failed++ // the rest of this directory is not visited
			}
			return nil
		}
		if len(entries) == 0 {
			return nil
		}
	}
}

// entry repairs one directory entry and returns its pinned descriptor when
// it is a directory to descend into.
func (w *ownershipWalk) entry(parent *os.File, name string, depth int) *os.File {
	var st unix.Stat_t
	if err := unix.Fstatat(int(parent.Fd()), name, &st, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		if !errors.Is(err, unix.ENOENT) { // a vanished entry needs nothing
			w.report.Failed++
		}
		return nil
	}
	kind := st.Mode & unix.S_IFMT
	switch {
	case kind == unix.S_IFLNK:
		w.report.Symlinks++
		return nil
	case kind != unix.S_IFREG && kind != unix.S_IFDIR:
		w.report.Special++
		return nil
	case st.Dev != w.rootStat.Dev:
		w.report.Mounts++
		return nil
	case kind == unix.S_IFREG && st.Nlink != 1:
		w.report.Hardlinks++
		return nil
	case kind == unix.S_IFREG && w.owned(st):
		return nil // nothing to change, nothing to enter: no open
	}
	f, err := openOwned(parent, name, st)
	if err != nil {
		switch {
		case errors.Is(err, unix.ENOENT):
		case errors.Is(err, unix.EXDEV):
			// RESOLVE_NO_XDEV: a bind mount from the same filesystem
			// passes the device check above, never this open.
			w.report.Mounts++
		case errors.Is(err, unix.ELOOP), errors.Is(err, ErrSymlinkRefused), errors.Is(err, unix.ENOTDIR), errors.Is(err, ErrNotRegular), errors.Is(err, ErrBusy):
			w.report.Raced++
		default:
			w.report.Failed++
		}
		return nil
	}
	var pinned unix.Stat_t
	if err = unix.Fstat(int(f.Fd()), &pinned); err != nil {
		_ = f.Close()
		w.report.Failed++
		return nil
	}
	// The decision below is taken on the pinned inode itself.
	if pinned.Dev != st.Dev || pinned.Ino != st.Ino || pinned.Mode&unix.S_IFMT != kind {
		_ = f.Close()
		w.report.Raced++
		return nil
	}
	if kind == unix.S_IFREG && pinned.Nlink != 1 {
		_ = f.Close()
		w.report.Hardlinks++
		return nil
	}
	w.repair(f, pinned)
	if kind != unix.S_IFDIR {
		_ = f.Close()
		return nil
	}
	if depth+1 >= w.r.cfg.Limits.Depth {
		_ = f.Close()
		w.report.Deep++
		return nil
	}
	return f
}

// repair sets the owner through the pinned descriptor when it differs.
func (w *ownershipWalk) repair(f *os.File, st unix.Stat_t) {
	if w.owned(st) {
		return
	}
	if err := fchown(int(f.Fd()), w.owner); err != nil {
		w.report.Failed++
		return
	}
	w.report.Changed++
}

func (w *ownershipWalk) owned(st unix.Stat_t) bool {
	return int(st.Uid) == w.owner.UID && int(st.Gid) == w.owner.GID
}
