//go:build linux || darwin

package fs

import (
	"context"
	"errors"
	"io"
	iofs "io/fs"
	"os"
	"path"
	"slices"

	"golang.org/x/sys/unix"
)

// mergeAttempts bounds how often one entry is looked at again after the
// container changed its target between the look and the rename.
const mergeAttempts = 3

// mergeTarget looks at the target of one staged entry; tests replace it to
// change the target right after the look.
var mergeTarget = func(dir int, name string, st *unix.Stat_t) error {
	return unix.Fstatat(dir, name, st, unix.AT_SYMLINK_NOFOLLOW)
}

// MergeProgress counts what a merge has done so far.
type MergeProgress struct {
	// Published counts publications: a file, a new directory, or a whole new
	// subtree that one rename moved in place.
	Published int64
	// Conflicts and Denied count the staged entries left out, a directory
	// together with everything below it.
	Conflicts int64
	Denied    int64
}

// MergeResult is the outcome of MergeStaging, also when it returned an error:
// what was published stays.
type MergeResult = MergeProgress

// MergeStaging publishes the entries of the verified staging directory rec
// into the existing directory dest ("." is the root) one by one (SPEC-0003
// D58). It walks the staging tree depth first in byte order:
//
//   - A directory that dest does not have is moved there with its subtree by
//     one no-replace rename; an existing directory is entered.
//   - A file that dest does not have is moved by a no-replace rename; an
//     existing regular file with one link is replaced atomically.
//   - Anything else at the target is a conflict: a file where a directory
//     belongs and the reverse, a link, a special file, a multiply linked
//     file, a mount point, and every file skip names. The entry stays in
//     staging, with its subtree, and is counted.
//   - A target the current denylist denies is left out the same way.
//
// Every step works on descriptors that were opened without following a link
// and stay pinned, so a container that swaps a directory for a link can
// misplace an entry inside the root but never lead it out. ctx ends the
// merge before the next entry; entries already published stay. The staging
// directory and its record remain for RemoveRecovery. report runs after
// every entry, outside all locks.
func (r *Root) MergeStaging(ctx context.Context, rec TempRecord, dest string, skip func(rel string) bool, report func(MergeProgress)) (MergeResult, error) {
	m := &merge{root: r, dest: dest, skip: skip, report: report}
	var src, dst *os.File
	err := m.step(ctx, func(ctx context.Context) error {
		if err := validate(dest, true, r.cfg.Limits); err != nil {
			return err
		}
		if err := r.denied(ctx, dest, true); err != nil {
			return err
		}
		var err error
		if src, err = r.openStaging(rec); err != nil {
			return err
		}
		dst, err = r.open(dest, unix.O_RDONLY|unix.O_DIRECTORY)
		return err
	})
	defer func() { closeAll(src, dst) }()
	if err == nil {
		err = m.dir(ctx, src, dst, "")
	}
	return m.done, r.writeFailure("merge", dest, err)
}

func closeAll(files ...*os.File) {
	for _, f := range files {
		if f != nil {
			_ = f.Close()
		}
	}
}

// merge is one MergeStaging.
type merge struct {
	root   *Root
	dest   string
	skip   func(rel string) bool
	report func(MergeProgress)
	done   MergeProgress
	// visited bounds the staged entries looked at (S-07); staging holds at
	// most what the accounting scan can count.
	visited int64
}

// step runs fn under the locks of one metadata write.
func (m *merge) step(ctx context.Context, fn func(context.Context) error) error {
	ctx, done, err := m.root.enterWrite(ctx)
	if err != nil {
		return err
	}
	defer done()
	return fn(ctx)
}

// dir merges the staged directory src into dst; rel is its path below the
// staging directory ("" for that directory itself).
func (m *merge) dir(ctx context.Context, src, dst *os.File, rel string) error {
	names, err := m.names(ctx, src)
	if err != nil {
		return err
	}
	before := m.done.Published
	for _, name := range names {
		if err = m.entry(ctx, src, dst, path.Join(rel, name)); err != nil {
			break
		}
		if m.report != nil {
			m.report(m.done)
		}
	}
	if m.done.Published > before {
		// One sync per directory makes its renames durable, outside the gate.
		err = errors.Join(err, dst.Sync())
	}
	return err
}

// names lists the staged directory in byte order.
func (m *merge) names(ctx context.Context, dir *os.File) ([]string, error) {
	var names []string
	for {
		var page []iofs.DirEntry
		err := m.step(ctx, func(context.Context) (err error) {
			page, err = dir.ReadDir(m.root.cfg.Limits.PageEntries)
			return err
		})
		for _, e := range page {
			names = append(names, e.Name())
		}
		if m.visited += int64(len(page)); m.visited > m.root.scanEntries() {
			return nil, ErrLimitExceeded
		}
		if errors.Is(err, io.EOF) {
			slices.Sort(names)
			return names, nil
		}
		if err != nil {
			return nil, err
		}
	}
}

// entry publishes one staged entry, or enters it when it is a directory that
// dst has too.
func (m *merge) entry(ctx context.Context, src, dst *os.File, rel string) error {
	var below, target *os.File
	err := m.step(ctx, func(ctx context.Context) (err error) {
		below, target, err = m.publish(ctx, src, dst, rel)
		return err
	})
	defer func() { closeAll(below, target) }()
	if err != nil || target == nil {
		return err
	}
	return m.dir(ctx, below, target, rel)
}

// publish handles the staged entry rel, whose staged parent is src and whose
// target parent is dst. For a directory to enter it returns both sides.
func (m *merge) publish(ctx context.Context, src, dst *os.File, rel string) (below, target *os.File, err error) {
	r, name := m.root, path.Base(rel)
	var staged unix.Stat_t
	if err = unix.Fstatat(int(src.Fd()), name, &staged, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		return nil, nil, err
	}
	isDir := staged.Mode&unix.S_IFMT == unix.S_IFDIR
	if !isDir && (staged.Mode&unix.S_IFMT != unix.S_IFREG || staged.Nlink != 1) {
		return nil, nil, ErrNotRegular // extraction stages nothing else
	}
	to := path.Join(m.dest, rel)
	if err = r.denied(ctx, to, isDir); err != nil {
		if errors.Is(err, ErrDenylistPending) || !errors.Is(err, ErrDenied) {
			return nil, nil, err
		}
		return nil, nil, m.leave(src, name, isDir, &m.done.Denied)
	}
	if err = m.sameTarget(ctx, dst, path.Dir(to)); err != nil {
		return nil, nil, err
	}
	if !isDir && m.skip != nil && m.skip(rel) {
		return nil, nil, m.leave(src, name, false, &m.done.Conflicts)
	}
	_, block, err := space(int(r.dir.Fd()))
	if err != nil {
		return nil, nil, err
	}
	for range mergeAttempts {
		var old unix.Stat_t
		err = mergeTarget(int(dst.Fd()), name, &old)
		missing := errors.Is(err, unix.ENOENT)
		switch {
		case err != nil && !missing:
			return nil, nil, err
		case missing && isDir:
			below, target, err = m.newDirectory(ctx, src, dst, name, to, staged, block)
			if target != nil {
				return below, target, nil
			}
		case missing:
			err = m.move(ctx, src, dst, name, nil, block)
		case isDir && old.Mode&unix.S_IFMT == unix.S_IFDIR:
			if target, err = openAt(int(dst.Fd()), name, unix.O_RDONLY|unix.O_DIRECTORY, 0); err == nil {
				below, err = openAt(int(src.Fd()), name, unix.O_RDONLY|unix.O_DIRECTORY, 0)
				return below, target, err
			}
		case !isDir && old.Mode&unix.S_IFMT == unix.S_IFREG && old.Nlink == 1:
			err = m.move(ctx, src, dst, name, &old, block)
		default:
			return nil, nil, m.leave(src, name, isDir, &m.done.Conflicts)
		}
		if err == nil {
			m.done.Published++
			return nil, nil, nil
		}
		if !targetChanged(err) {
			return nil, nil, err
		}
	}
	return nil, nil, m.leave(src, name, isDir, &m.done.Conflicts)
}

// sameTarget is ErrNotFound when the server has a denylist and the open target
// directory dst is no longer at name. The list knows an entry only by its path,
// and no lock is held between two entries: a rename of the directory in between
// would publish the next one under a name the list never saw (T-R02).
func (m *merge) sameTarget(ctx context.Context, dst *os.File, name string) error {
	list, err := m.root.activeDenylist(ctx)
	if err != nil || list == nil {
		return err
	}
	return stillAt(m.root.dir, dst, name)
}

// targetChanged reports an error that only a change of the target explains:
// something appeared, vanished or changed its type since the look at it, or
// it is a mount point.
func targetChanged(err error) bool {
	for _, known := range []error{unix.EEXIST, unix.ENOENT, unix.ELOOP, unix.ENOTDIR, unix.EISDIR, unix.ENOTEMPTY, unix.EXDEV, unix.EBUSY, ErrSymlinkRefused, ErrHardlinkRefused, ErrNotRegular} {
		if errors.Is(err, known) {
			return true
		}
	}
	return false
}

// move renames the staged entry name into dst. old nil: only when dst has no
// such entry (kernel no-replace). Otherwise it takes the place of old, the
// regular file just seen there; a link or special file that a container puts
// there in between is replaced as an entry, never followed, as in WriteFile.
// RENAME_EXCHANGE could notice that, but it would move a directory swapped in
// at that moment out of the container's mount.
func (m *merge) move(ctx context.Context, src, dst *os.File, name string, old *unix.Stat_t, block int64) error {
	r := m.root
	token, err := r.reserve(ctx, 2*block, false)
	if err != nil {
		return err
	}
	defer token.release()
	if old == nil {
		err = renameExclusive(int(src.Fd()), name, int(dst.Fd()), name)
	} else {
		err = unix.Renameat(int(src.Fd()), name, int(dst.Fd()), name)
	}
	if err != nil {
		return err
	}
	if old != nil {
		r.forget(*old) // the staged file was charged when it was written
	}
	r.rememberDirectory(int(src.Fd()), block)
	r.rememberDirectory(int(dst.Fd()), block)
	return nil
}

// newDirectory publishes the staged directory name, which dst does not have:
// with its whole subtree when the denylist allows every entry of it, else as
// a new empty directory whose entries are then merged one by one.
func (m *merge) newDirectory(ctx context.Context, src, dst *os.File, name, to string, staged unix.Stat_t, block int64) (below, target *os.File, err error) {
	r := m.root
	list, err := r.activeDenylist(ctx)
	if err != nil {
		return nil, nil, err
	}
	// Staging never holds a link (denyStaged), so no link moves with it.
	err = r.denyTree(ctx, list, src, name, nil, to)
	if err == nil {
		return nil, nil, m.move(ctx, src, dst, name, nil, block)
	}
	if !errors.Is(err, ErrDenied) && !errors.Is(err, ErrLimitExceeded) {
		return nil, nil, err
	}
	token, err := r.reserve(ctx, 2*block, true)
	if err != nil {
		return nil, nil, err
	}
	defer token.release()
	var made unix.Stat_t
	if _, err = r.mkdirAt(dst, name, iofs.FileMode(rawMode(staged)&0777), &made); err != nil {
		return nil, nil, err
	}
	m.done.Published++
	r.remember(made, block, true)
	r.rememberDirectory(int(dst.Fd()), block)
	if target, err = openAt(int(dst.Fd()), name, unix.O_RDONLY|unix.O_DIRECTORY, 0); err != nil {
		return nil, nil, err
	}
	below, err = openAt(int(src.Fd()), name, unix.O_RDONLY|unix.O_DIRECTORY, 0)
	return below, target, err
}

// leave counts the staged entry name of src, with everything below it, as
// left out.
func (m *merge) leave(src *os.File, name string, isDir bool, counter *int64) error {
	*counter++
	if !isDir {
		return nil
	}
	dir, err := openAt(int(src.Fd()), name, unix.O_RDONLY|unix.O_DIRECTORY, 0)
	if err != nil {
		return err
	}
	defer func() { _ = dir.Close() }()
	for {
		page, err := dir.ReadDir(m.root.cfg.Limits.PageEntries)
		if m.visited += int64(len(page)); m.visited > m.root.scanEntries() {
			return ErrLimitExceeded
		}
		for _, e := range page {
			if err := m.leave(dir, e.Name(), e.IsDir(), counter); err != nil {
				return err
			}
		}
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
	}
}
