//go:build linux || darwin

package fs

import (
	"context"
	"errors"
	"io"
	"os"
	"sync/atomic"

	"golang.org/x/sys/unix"
)

// ErrDenylistPending matches a tenant operation on a root whose server's
// denylist has not been loaded yet (DenylistSource before its first Set):
// the operation fails closed. It also matches ErrDenied, so a caller that
// maps only ErrDenied answers file_denied.
var ErrDenylistPending error = denylistPending{}

type denylistPending struct{}

func (denylistPending) Error() string        { return "file denylist not loaded yet" }
func (denylistPending) Is(target error) bool { return target == ErrDenied }

// DenylistSource holds one server's compiled denylist (SPEC-0014 D15, D16,
// D36). It belongs to the server, not to a Root: the owner keeps one source
// per server ID, passes it in Config.Denylist to every Root it opens for
// that server (idle re-opens and generation retires included) and sets it
// from the server's current spec, at daemon start from the stored spec and
// on every SyncServer. A source that has never been Set is pending: every
// tenant operation on its roots fails closed with ErrDenylistPending.
// Set swaps atomically; an operation reads the list when it starts, and a
// walking operation (rename, recursive removal, compress, extract, search,
// the entry stream) per entry or per step as documented on it.
type DenylistSource struct {
	state atomic.Pointer[denylistState]
}

type denylistState struct{ list *Denylist }

// NewDenylistSource returns a pending source.
func NewDenylistSource() *DenylistSource { return &DenylistSource{} }

// Set installs d (nil or empty: the server has no denylist) and ends the
// pending state.
func (s *DenylistSource) Set(d *Denylist) {
	if d.Empty() {
		d = nil
	}
	s.state.Store(&denylistState{list: d})
}

// Load returns the current list and whether the source was ever Set.
func (s *DenylistSource) Load() (*Denylist, bool) {
	st := s.state.Load()
	if st == nil {
		return nil, false
	}
	return st.list, true
}

// Denylist returns the root's current list: nil without a source, while
// the source is pending, or when the server has none.
func (r *Root) Denylist() *Denylist {
	if r.cfg.Denylist == nil {
		return nil
	}
	d, _ := r.cfg.Denylist.Load()
	return d
}

// activeDenylist is the list an operation started with ctx enforces: nil
// when ctx carries BypassDenylist, when the root has no source (trusted
// roots: migration, backup, restore, tests) or when the server has no list;
// ErrDenylistPending while the source was never Set.
func (r *Root) activeDenylist(ctx context.Context) (*Denylist, error) {
	if DenylistBypassed(ctx) || r.cfg.Denylist == nil {
		return nil, nil
	}
	d, loaded := r.cfg.Denylist.Load()
	if !loaded {
		return nil, ErrDenylistPending
	}
	return d, nil
}

// CheckDenied returns an error matching ErrDenied when the current denylist
// denies name (dir: name is a directory) for ctx; it touches no file. archive
// checks every member and extract target with it, SFTP every open for
// writing (SPEC-0014 D15). name must be a canonical in-root path (no empty,
// "." or ".." component; otherwise ErrInvalidPath or ErrOutsideRoot, so a
// non-canonical alias is never matched); the length and depth bounds are
// those of an extract target (a destination plus an archive entry name).
func (r *Root) CheckDenied(ctx context.Context, name string, dir bool) error {
	limits := r.cfg.Limits
	limits.PathBytes, limits.Depth = 2*limits.PathBytes+1, 2*limits.Depth
	if err := validate(name, true, limits); err != nil {
		return failure("denylist", name, err)
	}
	return failure("denylist", name, r.denied(ctx, name, dir))
}

// denied is ErrDenied when the list ctx enforces denies name, or
// ErrDenylistPending.
func (r *Root) denied(ctx context.Context, name string, dir bool) error {
	d, err := r.activeDenylist(ctx)
	if err != nil {
		return err
	}
	return deny(d, name, dir)
}

// deny is ErrDenied when d denies name; d nil denies nothing.
func deny(d *Denylist, name string, dir bool) error {
	if d.Match(name, dir) {
		return ErrDenied
	}
	return nil
}

// deniedBelow walks the directory dir below the gate the caller holds,
// following no link, and returns ErrDenied when an entry below it is denied
// under any of its names (one cursor per name of dir: a rename checks the
// source and the target name of every descendant, a recursive removal the
// one name). It never enters a denied directory: the cursors carry the
// automaton state of dir's names, so each entry costs one step. More than
// *remaining entries or a depth beyond the limit is ErrLimitExceeded: with
// an active denylist an unchecked subtree is refused, never moved or
// removed.
//
// move is the rename of dir (nil: dir is not moved); then every link below
// dir must keep the rule of denyLinkTarget under its new name (movedLink).
func (r *Root) deniedBelow(ctx context.Context, dir *os.File, cursors []*denyCursor, move *dirMove, depth int, remaining *int) error {
	if depth > r.cfg.Limits.Depth {
		return ErrLimitExceeded
	}
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		entries, page := dir.ReadDir(r.cfg.Limits.PageEntries)
		if page != nil && !errors.Is(page, io.EOF) {
			return page
		}
		for _, e := range entries {
			if *remaining <= 0 {
				return ErrLimitExceeded
			}
			*remaining--
			var st unix.Stat_t
			if err := unix.Fstatat(int(dir.Fd()), e.Name(), &st, unix.AT_SYMLINK_NOFOLLOW); err != nil {
				return err
			}
			isDir := st.Mode&unix.S_IFMT == unix.S_IFDIR
			children := make([]*denyCursor, len(cursors))
			for i, c := range cursors {
				next, denied := c.child(e.Name(), isDir)
				if denied {
					return ErrDenied
				}
				children[i] = next
			}
			if move != nil && st.Mode&unix.S_IFMT == unix.S_IFLNK {
				if err := r.movedLink(dir, e.Name(), children, *move); err != nil {
					return err
				}
			}
			if !isDir {
				continue
			}
			sub, err := openAt(int(dir.Fd()), e.Name(), unix.O_RDONLY|unix.O_DIRECTORY, 0)
			if err != nil {
				return err
			}
			err = r.deniedBelow(ctx, sub, children, move.child(e.Name()), depth+1, remaining)
			_ = sub.Close()
			if err != nil {
				return err
			}
		}
		if errors.Is(page, io.EOF) || len(entries) == 0 {
			return nil
		}
	}
}

// denyTree refuses an operation on the directory base below parent when any
// descendant is denied under any of names (the directory's in-root names,
// each already checked itself); d nil checks nothing. A rename passes move, a
// removal nil.
func (r *Root) denyTree(ctx context.Context, d *Denylist, parent *os.File, base string, move *dirMove, names ...string) error {
	if d == nil {
		return nil
	}
	cursors := make([]*denyCursor, len(names))
	for i, n := range names {
		if cursors[i] = d.cursorOf(n); cursors[i] == nil {
			return ErrDenied // over budget: fail closed
		}
	}
	dir, err := openAt(int(parent.Fd()), base, unix.O_RDONLY|unix.O_DIRECTORY, 0)
	if err != nil {
		return err
	}
	defer func() { _ = dir.Close() }()
	remaining := r.cfg.Limits.WalkEntries
	return r.deniedBelow(ctx, dir, cursors, move, 0, &remaining)
}

// denyStaged checks a staging tree about to be published at dest: dest
// itself and every entry under its published name. It never holds a link:
// archive extraction skips link entries (SPEC-0003 D10).
func (r *Root) denyStaged(ctx context.Context, staging *os.File, dest string) error {
	list, err := r.activeDenylist(ctx)
	if err != nil || list == nil {
		return err
	}
	if err = deny(list, dest, true); err != nil {
		return err
	}
	cursor := list.cursorOf(dest)
	if cursor == nil {
		return ErrDenied // over budget: fail closed
	}
	remaining := r.cfg.Limits.WalkEntries
	return r.deniedBelow(ctx, staging, []*denyCursor{cursor}, nil, 0, &remaining)
}
