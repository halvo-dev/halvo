//go:build linux || darwin

package fs

import (
	"context"
	"errors"
	"io"
	"os"
	"strings"

	"golang.org/x/sys/unix"
)

// RemoveOptions tune RemoveTree.
type RemoveOptions struct {
	// Step, if not nil, runs after every bounded step of at most
	// DefaultLimits().RemoveEntries visits.
	Step func()
	// KeepDenied keeps denied descendants together with their ancestor
	// directories and removes everything else (SPEC-0014 D77). Without it
	// the first denied descendant ends the removal (D15). A denied
	// requested path is refused either way.
	KeepDenied bool
}

// RemoveCount says what RemoveTree did, also when it returned an error.
type RemoveCount struct {
	Deleted int64 // files and directories removed, the requested path included
	Kept    int64 // denied entries kept, without their ancestors (KeepDenied)
}

// RemoveTree removes a file, or a directory tree in repeated bounded steps
// until it is gone or ctx ends, counting every entry removed. Every entry is
// resolved again below the root and checked against the live denylist when it
// is removed; no link is followed. With KeepDenied a tree that keeps
// something is an ErrDenied with Kept > 0.
func (r *Root) RemoveTree(ctx context.Context, p string, o RemoveOptions) (RemoveCount, error) {
	e, err := r.lstatRetry(ctx, p)
	if err != nil {
		return RemoveCount{}, err
	}
	if !e.IsDir() {
		if err = r.Remove(ctx, p); err != nil {
			return RemoveCount{}, err
		}
		return RemoveCount{Deleted: 1}, nil
	}
	w := removeWalk{root: r, o: o, budget: DefaultLimits().RemoveEntries}
	gone, err := w.dir(ctx, p)
	if err == nil && !gone {
		err = failure("remove", p, ErrDenied)
	}
	if o.KeepDenied && w.count.Deleted > 0 && errors.Is(err, ErrNotFound) {
		err = nil // the container removed the rest of the tree itself
	}
	return w.count, err
}

// removeWalk is one RemoveTree.
type removeWalk struct {
	root   *Root
	o      RemoveOptions
	budget int
	count  RemoveCount
	names  int // kept names remembered, at most Limits.WalkEntries
}

// step ends a bounded step: the caller's deadline is checked and the next
// step gets a new budget.
func (w *removeWalk) step(ctx context.Context) error {
	if w.o.Step != nil {
		w.o.Step()
	}
	w.budget = DefaultLimits().RemoveEntries
	return ctx.Err()
}

// dir removes the entries of dir and dir itself once it is empty; false
// without an error means that dir stays because something below it was kept.
//
// The directory is read again after every page, since removals move the
// cursor. With KeepDenied kept entries stay in front of the cursor, so a
// pass reads on to the end; passes repeat until one finds nothing new. The
// names already kept are remembered, so no subtree is walked twice.
func (w *removeWalk) dir(ctx context.Context, dir string) (bool, error) {
	kept := map[string]struct{}{}
	for {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		found, err := w.pass(ctx, dir, kept)
		if err != nil {
			return false, err
		}
		switch found {
		case passGone:
			return true, nil
		case passMore:
			continue
		}
		if len(kept) > 0 {
			return false, nil
		}
		err = w.root.Remove(ctx, dir)
		if w.o.KeepDenied && errors.Is(err, ErrNotEmpty) {
			continue // the container added an entry
		}
		if err != nil {
			return false, err
		}
		w.count.Deleted++
		return true, nil
	}
}

// passResult is what one pass over a directory found.
type passResult int

const (
	passNothing passResult = iota // no entry besides the kept ones
	passMore                      // entries were handled: read again
	passGone                      // the directory itself is gone
)

// pass handles one page of dir, with KeepDenied all of them, except the
// entries in kept, to which it adds.
func (w *removeWalk) pass(ctx context.Context, dir string, kept map[string]struct{}) (passResult, error) {
	d, err := w.root.OpenDir(ctx, dir)
	if err != nil {
		return passNothing, err
	}
	defer func() { _ = d.Close() }()
	result := passNothing
	for {
		page, err := d.Next(ctx, 256)
		if !w.o.KeepDenied {
			_ = d.Close() // one page per pass
		}
		if w.o.KeepDenied && ctx.Err() == nil && (errors.Is(err, ErrNotFound) || errors.Is(err, context.DeadlineExceeded)) {
			// An entry vanished while the page was read, or the stream idled
			// out during a long walk below: read the directory again.
			return passMore, nil
		}
		if err != nil && !errors.Is(err, io.EOF) {
			return result, err
		}
		if len(page) == 0 {
			return result, nil
		}
		for _, e := range page {
			if _, ok := kept[e.Name]; ok {
				continue
			}
			result = passMore
			if w.budget <= 0 {
				if err = w.step(ctx); err != nil {
					return result, err
				}
			}
			w.budget--
			if !e.Addressable && !w.o.KeepDenied {
				// One bounded fs step removes the rest of dir; its entries
				// cannot be named individually.
				if err = w.root.RemoveAll(ctx, dir); err != nil && !errors.Is(err, ErrLimitExceeded) {
					return result, err
				}
				w.count.Deleted++
				if _, e := w.root.Lstat(ctx, dir); errors.Is(e, ErrNotFound) {
					return passGone, nil
				}
				return result, w.step(ctx)
			}
			stays, err := w.entry(ctx, dir, e)
			if err != nil {
				return result, err
			}
			if !stays {
				continue
			}
			if w.names++; w.names > w.root.cfg.Limits.WalkEntries {
				return result, failure("remove", dir, ErrLimitExceeded)
			}
			kept[e.Name] = struct{}{}
		}
		if !w.o.KeepDenied {
			return result, nil
		}
	}
}

// entry removes one entry of dir; true: it stays, because it or something
// below it is denied.
func (w *removeWalk) entry(ctx context.Context, dir string, e Entry) (bool, error) {
	child, gone := dir+"/"+e.Name, false
	var err error
	switch {
	case !e.Addressable:
		for err == nil && !gone {
			if gone, err = w.root.removeUnnamed(ctx, dir, e.Name); err == nil {
				w.count.Deleted++
				if !gone {
					err = w.step(ctx)
				}
			}
		}
	case e.IsDir():
		gone, err = w.dir(ctx, child)
	default:
		if err = w.root.Remove(ctx, child); err == nil || (!w.o.KeepDenied && errors.Is(err, ErrNotFound)) {
			w.count.Deleted++
			return false, nil
		}
	}
	switch {
	case err == nil:
		return !gone, nil
	case w.o.KeepDenied && errors.Is(err, ErrNotFound):
		return false, nil // removed by someone else; the next pass looks again
	case w.o.KeepDenied && errors.Is(err, ErrDenied):
		w.count.Kept++
		return true, nil
	}
	return false, err
}

// removeUnnamed is one bounded step that removes the entry name of dir,
// whose name the path policy rejects, so that no in-root path can name it.
// name comes from a directory page. An entry that is denied, that has a
// denied descendant, or whose descendants cannot all be checked is kept
// whole (ErrDenied). False: the step ended before the entry was gone.
func (r *Root) removeUnnamed(ctx context.Context, dir, name string) (bool, error) {
	ctx, done, err := r.enterWrite(ctx)
	if err != nil {
		return false, failure("remove", dir, err)
	}
	defer done()
	if err = validate(dir, false, r.cfg.Limits); err != nil {
		return false, failure("remove", dir, err)
	}
	if name == "" || name == "." || name == ".." || strings.ContainsAny(name, "/\x00") {
		return false, failure("remove", dir, ErrInvalidPath)
	}
	parent, err := r.open(dir, unix.O_RDONLY|unix.O_DIRECTORY)
	if err != nil {
		return false, failure("remove", dir, err)
	}
	defer func() { _ = parent.Close() }()
	guard, err := r.denyUnnamed(ctx, parent, dir, name)
	if err != nil {
		return false, failure("remove", dir, err)
	}
	token, err := r.reserve(ctx, 0, false)
	if err != nil {
		return false, failure("remove", dir, err)
	}
	defer token.release()
	if r.onRemove != nil {
		r.onRemove()
	}
	remaining := r.cfg.Limits.RemoveEntries
	err = r.removeAt(ctx.Err, parent, name, guard, true, strings.Count(dir, "/")+2, &remaining)
	if errors.Is(err, ErrLimitExceeded) && remaining <= 0 {
		return false, nil
	}
	return err == nil, failure("remove", dir, err)
}

// denyUnnamed is ErrDenied when the live list denies the entry name of the
// open directory parent (in-root name dir) or anything below it. It returns
// the list's state at dir for the removal (removeAt), nil without a list.
func (r *Root) denyUnnamed(ctx context.Context, parent *os.File, dir, name string) (*denyCursor, error) {
	list, err := r.activeDenylist(ctx)
	if err != nil || list == nil {
		return nil, err
	}
	if err = deny(list, dir, true); err != nil {
		return nil, err
	}
	var st unix.Stat_t
	if err = unix.Fstatat(int(parent.Fd()), name, &st, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		return nil, err
	}
	isDir := st.Mode&unix.S_IFMT == unix.S_IFDIR
	at := list.cursorOf(dir)
	if at == nil {
		return nil, ErrDenied // over budget: fail closed
	}
	cursor, denied := at.child(name, isDir)
	if denied {
		return nil, ErrDenied
	}
	if !isDir {
		return at, nil
	}
	sub, err := openAt(int(parent.Fd()), name, unix.O_RDONLY|unix.O_DIRECTORY, 0)
	if err != nil {
		return nil, err
	}
	defer func() { _ = sub.Close() }()
	remaining := r.cfg.Limits.WalkEntries
	if err = r.deniedBelow(ctx, sub, []*denyCursor{cursor}, nil, 0, &remaining); errors.Is(err, ErrLimitExceeded) {
		return nil, ErrDenied // not checked completely: keep
	}
	return at, err
}

// lstatRetry is Lstat, repeated once after an error that may be transient.
func (r *Root) lstatRetry(ctx context.Context, name string) (Entry, error) {
	e, err := r.Lstat(ctx, name)
	if err != nil && (errors.Is(err, ErrIO) || errors.Is(err, ErrUnsupported) || errors.Is(err, ErrPermission) || errors.Is(err, ErrClosed)) {
		e, err = r.Lstat(ctx, name)
	}
	return e, err
}
