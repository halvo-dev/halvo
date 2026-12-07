//go:build linux || darwin

package quota

import (
	"context"
	"errors"
	"io"
	"os"

	"github.com/halvo/halvo/internal/daemon/fs"
	"golang.org/x/sys/unix"
)

// stagingPrefix names a loop-volume migration's staging directory (Stage).
const stagingPrefix = ".migrating-"

// Purge runs one bounded fs.Purge step of a server's data directory with
// KeepRoot (SPEC-0005 D64, D69): its contents are removed through the
// pinned --servers-dir descriptor without following any link, the root and
// its self bind mount stay. done reports contents-done.
func (m *Manager) Purge(ctx context.Context, id string, cursor fs.PurgeCursor, budget fs.PurgeBudget) (fs.PurgeCursor, bool, error) {
	if !m.validRootID(id) {
		return cursor, false, ErrInvalidArgument
	}
	return fs.Purge(ctx, m.dir, id, cursor, budget, fs.PurgeOptions{KeepRoot: true})
}

// PurgeStaging runs one bounded fs.Purge step that removes a migration's
// staging directory entirely (a deletion leftover, SPEC-0005 D47 (4)).
func (m *Manager) PurgeStaging(ctx context.Context, id string, cursor fs.PurgeCursor, budget fs.PurgeBudget) (fs.PurgeCursor, bool, error) {
	if !m.validRootID(id) {
		return cursor, false, ErrInvalidArgument
	}
	return fs.Purge(ctx, m.dir, stagingPrefix+id, cursor, budget, fs.PurgeOptions{})
}

// Exists reports whether the server's data directory exists.
func (m *Manager) Exists(id string) (bool, error) {
	if !m.validRootID(id) {
		return false, ErrInvalidArgument
	}
	var st unix.Stat_t
	err := unix.Fstatat(int(m.dir.Fd()), id, &st, unix.AT_SYMLINK_NOFOLLOW)
	if errors.Is(err, unix.ENOENT) {
		return false, nil
	}
	return err == nil, err
}

// emptyRoot reports whether the data directory exists and refuses one with
// entries; its descriptor is closed before it returns.
func (m *Manager) emptyRoot(id string) (bool, error) {
	f, err := m.open(id)
	if errors.Is(err, unix.ENOENT) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	defer func() { _ = f.Close() }()
	entries, err := f.ReadDir(1)
	if err != nil && !errors.Is(err, io.EOF) {
		return false, err
	}
	if len(entries) != 0 {
		return false, ErrNotEmpty
	}
	return true, nil
}

// Deprovision releases a purged data directory (SPEC-0005 D69, § Package
// APIs): it unmounts the self bind mount, removes the hard limit, removes
// the empty root relative to the --servers-dir descriptor and deletes the
// project row only when the kernel reports neither usage nor a limit for
// the ID. Each step is idempotent (not mounted, no limit and ENOENT count as
// done); a root with any entry is refused with ErrNotEmpty; it never walks
// a tree.
func (m *Manager) Deprovision(ctx context.Context, id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.validRootID(id) {
		return ErrInvalidArgument
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	exists, err := m.emptyRoot(id)
	if err != nil {
		return err
	}
	var f *os.File
	if exists {
		if e := m.hook("before-unmount"); e != nil {
			return e
		}
		// The self bind mount (a crash between bind and remount leaves a
		// bound one); a stacked mount is removed one at a time.
		for range 4 {
			state, e := m.k.mounted(m.Dir(id))
			if e != nil {
				return e
			}
			if state == mountNone {
				break
			}
			if e = m.k.unmount(m.Dir(id)); e != nil {
				return e
			}
			if e = m.hook("unmount"); e != nil {
				return e
			}
		}
		if state, e := m.k.mounted(m.Dir(id)); e != nil || state != mountNone {
			if e == nil {
				e = errors.New("quota: data directory is still a mount point")
			}
			return e
		}
		// The directory below the former mount (the same directory of a
		// self bind); no descriptor was held across the unmount (EBUSY).
		f, err = m.open(id)
		switch {
		case errors.Is(err, unix.ENOENT):
			f = nil
		case err != nil:
			return err
		default:
			defer func() { _ = f.Close() }()
			entries, e := f.ReadDir(1)
			if e != nil && !errors.Is(e, io.EOF) {
				return e
			}
			if len(entries) != 0 {
				return ErrNotEmpty
			}
		}
	}
	project, hasRow, err := m.cfg.Store.Project(ctx, id)
	if err != nil {
		return err
	}
	if hasRow && (project < m.cfg.FirstID || project >= m.cfg.LastID) {
		return ErrForeignProject
	}
	if hasRow && m.mode != ModeMeasured {
		q, e := m.k.get(project)
		if e != nil {
			return e
		}
		if q.Limit != 0 {
			if e = m.k.set(project, 0); e != nil {
				return e
			}
		}
		if e = m.hook("unlimit"); e != nil {
			return e
		}
	}
	if f != nil {
		// Move the root's own inode out of the project before it goes
		// (XFS may keep the charge of an unlinked inode until inodegc).
		if hasRow && m.mode != ModeMeasured {
			if a, e := m.k.attr(f); e == nil && a.ID == project {
				if e = m.k.assign(f, 0); e != nil {
					return e
				}
			}
		}
		var a, b unix.Stat_t
		if err = unix.Fstat(int(f.Fd()), &a); err != nil {
			return err
		}
		err = unix.Fstatat(int(m.dir.Fd()), id, &b, unix.AT_SYMLINK_NOFOLLOW)
		switch {
		case errors.Is(err, unix.ENOENT):
		case err != nil:
			return err
		case a.Dev != b.Dev || a.Ino != b.Ino:
			return ErrForeignProject
		default:
			if err = m.hook("before-rmdir"); err != nil {
				return err
			}
			err = unix.Unlinkat(int(m.dir.Fd()), id, unix.AT_REMOVEDIR)
			if errors.Is(err, unix.ENOTEMPTY) || errors.Is(err, unix.EEXIST) {
				return ErrNotEmpty
			}
			if err != nil && !errors.Is(err, unix.ENOENT) {
				return err
			}
			if err = m.dir.Sync(); err != nil {
				return err
			}
		}
		if err = m.hook("rmdir"); err != nil {
			return err
		}
	}
	if !hasRow {
		return nil
	}
	if m.mode != ModeMeasured {
		q, e := m.k.get(project)
		if e != nil {
			return e
		}
		if q.Used != 0 || q.Limit != 0 {
			// The ID stays reserved while the kernel still charges it (XFS
			// inodegc, a lingering descriptor); the release is not done and
			// the caller retries (idempotent: the root is already gone).
			return ErrReleasePending
		}
	}
	return m.cfg.Store.DeleteProject(ctx, id)
}
