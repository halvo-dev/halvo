//go:build linux || darwin

package fs

import (
	"context"
	"errors"
	"io"
	"os"
	"path"
	"runtime"

	"golang.org/x/sys/unix"
)

type treeVisitor func(parent *os.File, name, relative string, st unix.Stat_t, opened *os.File, after bool) error

// visitTree retains no-follow directory descriptors, bounded by depth, and
// eagerly stats entries. No special file is ever opened for I/O. With
// skipVanished, an entry removed between ReadDir and its stat/open is skipped
// (SetProjectTree: a removed inode needs no project; a writer's temp cleanup
// does not hold the RepairGate). CopyTree's read-only source never sets it.
func (r *Root) visitTree(ctx context.Context, dir *os.File, relative string, depth int, count *int64, maxEntries int64, skipVanished bool, visit treeVisitor) error {
	if depth > r.cfg.Limits.Depth {
		return ErrLimitExceeded
	}
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		entries, err := dir.ReadDir(r.cfg.Limits.PageEntries)
		if err != nil && !errors.Is(err, io.EOF) {
			return err
		}
		for _, entry := range entries {
			*count++
			if *count > maxEntries {
				return ErrLimitExceeded
			}
			if e := ctx.Err(); e != nil {
				return e
			}
			name := entry.Name()
			rel := path.Join(relative, name)
			var st unix.Stat_t
			if e := unix.Fstatat(int(dir.Fd()), name, &st, unix.AT_SYMLINK_NOFOLLOW); e != nil {
				if skipVanished && errors.Is(e, unix.ENOENT) {
					continue
				}
				return e
			}
			if st.Mode&unix.S_IFMT == unix.S_IFREG || st.Mode&unix.S_IFMT == unix.S_IFDIR {
				f, e := openTreeFile(dir, name, st)
				if skipVanished && errors.Is(e, unix.ENOENT) {
					continue
				}
				if e != nil {
					return e
				}
				e = visit(dir, name, rel, st, f, false)
				if e == nil && st.Mode&unix.S_IFMT == unix.S_IFDIR {
					e = r.visitTree(ctx, f, rel, depth+1, count, maxEntries, skipVanished, visit)
					if e == nil {
						e = visit(dir, name, rel, st, f, true)
					}
				}
				_ = f.Close()
				if e != nil {
					return e
				}
			} else if e := visit(dir, name, rel, st, nil, false); e != nil {
				return e
			}
		}
		if errors.Is(err, io.EOF) {
			return nil
		}
	}
}

// SetProjectTree assigns checked descriptors only. Batches release the
// metadata gate every 10,000 entries so reads and cancellation can progress;
// Repair holds the independent RepairGate across every batch and final pass.
// Rerunning after any partial failure safely starts again at the root.
func (r *Root) SetProjectTree(ctx context.Context, projectID uint32) error {
	ctx, cancel := context.WithTimeout(ctx, r.scanDuration())
	defer cancel()
	_, done, err := r.enterDuration(ctx, r.scanDuration())
	if err != nil {
		return failure("project", ".", err)
	}
	defer func() { done() }()
	if err = assignProject(r.dir, projectID); err != nil {
		return failure("project", ".", err)
	}
	r.accounting.Lock()
	r.usageState.project = projectID
	r.accounting.Unlock()
	count := int64(0)
	visit := func(_ *os.File, _, _ string, _ unix.Stat_t, f *os.File, after bool) error {
		if after || f == nil {
			return nil
		}
		if count%10000 == 0 {
			done()
			runtime.Gosched()
			_, done, err = r.enterDuration(ctx, r.scanDuration())
			if err != nil {
				return err
			}
		}
		return assignProject(f, projectID)
	}
	for _, base := range []*os.File{r.dir, r.tmp} {
		if base == nil {
			continue
		}
		if err = assignProject(base, projectID); err != nil {
			break
		}
		var dir *os.File
		dir, err = openAt(int(base.Fd()), ".", unix.O_RDONLY|unix.O_DIRECTORY, 0)
		if err != nil {
			break
		}
		err = r.visitTree(ctx, dir, "", 0, &count, r.scanEntries(), true, visit)
		_ = dir.Close()
		if err != nil {
			break
		}
	}
	return failure("project", ".", err)
}
