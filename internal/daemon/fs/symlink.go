//go:build linux || darwin

package fs

import (
	"context"
	"errors"
	"os"
	"path"
	"strings"
	"unicode/utf8"

	"golang.org/x/sys/unix"
)

// Symlink creates the symbolic link name with the target the caller asks for
// (SPEC-0003 D56): the only link a tenant can create. An absolute target
// starts at the server root. The target is a name, not a path to follow: it
// is joined with the link's directory as text and must stay inside the root
// at every step, and it must be an existing directory or singly linked
// regular file that is reached without any link. Everything else is
// ErrLinkTarget. The link stores the shortest relative path to the target,
// so it means the same in the container and never holds a host path. An
// existing name is ErrExists; nothing is replaced.
//
// The link must not become a second name for a denied path (denyLink).
//
// The container can move or replace the target at any time, before or after
// the link is made. No operation of this package follows a link, so that
// changes only what the server's own process reaches.
func (r *Root) Symlink(ctx context.Context, target, name string) error {
	ctx, done, err := r.enterWrite(ctx)
	if err != nil {
		return r.writeFailure("symlink", name, err)
	}
	defer done()
	return r.writeFailure("symlink", name, r.symlink(ctx, target, name))
}

func (r *Root) symlink(ctx context.Context, target, name string) error {
	if err := validate(name, false, r.cfg.Limits); err != nil {
		return err
	}
	resolved, text, err := linkTarget(target, name, r.cfg.Limits)
	if err != nil {
		return err
	}
	parent, base, err := r.parent(name)
	if err != nil {
		return err
	}
	defer func() { _ = parent.Close() }()
	list, err := r.activeDenylist(ctx)
	if err != nil {
		return err
	}
	if err = denyLink(list, name, resolved); err != nil {
		return err
	}
	st, err := nodeStatAt(int(r.dir.Fd()), resolved)
	if err == nil {
		err = checkNode(st, true)
	}
	if err != nil {
		return linkTargetError(err)
	}
	_, block, err := space(int(r.dir.Fd()))
	if err != nil {
		return err
	}
	token, err := r.reserve(ctx, 2*block, true)
	if err != nil {
		return err
	}
	defer token.release()
	if err = unix.Symlinkat(text, int(parent.Fd()), base); err != nil {
		return err
	}
	made, err := ownLink(parent, base, r.cfg.Options.Owner)
	if err != nil {
		r.invalidate(err) // the link may exist without being accounted
		return err
	}
	r.remember(made, block, true)
	r.rememberDirectory(int(parent.Fd()), block)
	return nil
}

// linkTarget joins target with the directory of the link name, as text. It
// returns the target's in-root path and the relative text the link stores.
func linkTarget(target, name string, limits Limits) (resolved, text string, err error) {
	if target == "" || len(target) > limits.PathBytes || !utf8.ValidString(target) || strings.ContainsRune(target, 0) {
		return "", "", ErrLinkTarget
	}
	components := 0
	for _, part := range strings.Split(target, "/") {
		if len(part) > 255 {
			return "", "", ErrLinkTarget
		}
		if part != "" && part != "." {
			components++
		}
	}
	if components > limits.Depth {
		return "", "", ErrLinkTarget
	}
	from := strings.Split(name, "/")
	from = from[:len(from)-1]
	to, inside := joinLink(from, target)
	if !inside {
		return "", "", ErrLinkTarget
	}
	resolved = "."
	if len(to) > 0 {
		resolved = strings.Join(to, "/")
	}
	// The path rules of every operation: component and path length, depth,
	// no backslash, never the private recovery area.
	if validate(resolved, true, limits) != nil {
		return "", "", ErrLinkTarget
	}
	common := 0
	for common < len(from) && common < len(to) && from[common] == to[common] {
		common++
	}
	text = path.Join(strings.Repeat("../", len(from)-common), strings.Join(to[common:], "/"))
	if text == "" {
		text = "." // the link's own directory
	}
	return resolved, text, nil
}

// joinLink joins the link text target with the directory from of the link, as
// text ("a/../b" is "b"). An absolute target starts at the server root.
// inside is false when any step leaves the root, even if a later one returns.
func joinLink(from []string, target string) (to []string, inside bool) {
	if !strings.HasPrefix(target, "/") {
		to = append(to, from...)
	}
	for _, part := range strings.Split(target, "/") {
		switch part {
		case "", ".":
		case "..":
			if len(to) == 0 {
				return nil, false
			}
			to = to[:len(to)-1]
		default:
			to = append(to, part)
		}
	}
	return to, true
}

// denyLink refuses a link that would give a denied path a second name
// (SPEC-0003 D56; T-R02, T-D13); d nil refuses nothing. The server's process
// follows links, so the link's name and its target are checked, each as a
// file and as a directory, because the target can be replaced by the other
// kind later. For the same reason the list must decide every path below the
// two names alike, whatever is there now: with "/cfg/secret.yml" neither a
// link cfg to a directory of the tenant nor a link to cfg is made.
func denyLink(d *Denylist, name, target string) error {
	if d == nil {
		return nil
	}
	link := d.cursorOf(name)
	if link == nil || d.Match(name, false) || d.Match(name, true) {
		return ErrDenied
	}
	return denyLinkTarget(link, target)
}

// denyLinkTarget is denyLink for a link whose own path is checked: link is
// its state.
func denyLinkTarget(link *denyCursor, target string) error {
	d := link.d
	if d.Match(target, false) || d.Match(target, true) {
		return ErrDenied
	}
	if to := d.cursorOf(target); to == nil || !link.sameBelow(to) {
		return ErrDenied
	}
	return nil
}

// dirMove is a directory that a rename moves, or one below it: its in-root
// path before and after.
type dirMove struct{ from, to string }

// child is the move of the entry name in the directory.
func (m *dirMove) child(name string) *dirMove {
	if m == nil {
		return nil
	}
	return &dirMove{from: m.from + "/" + name, to: m.to + "/" + name}
}

// leavingLink joins the relative text of a link in the moved directory with
// its new place. A text that leaves the root there and did not from the old
// place is ErrDenied: the server's process follows it to wherever its
// container has a file, also back into the root by the name under which that
// is mounted, and no rule of this package holds there.
func (m dirMove) leavingLink(text string) (to []string, inside bool, err error) {
	if to, inside = joinLink(strings.Split(m.to, "/"), text); inside {
		return to, true, nil
	}
	if _, was := joinLink(strings.Split(m.from, "/"), text); was {
		return nil, false, ErrDenied
	}
	return nil, false, nil
}

// movedLink checks the link base in a directory that a rename moves. states
// are the link's states under its old and its new name. Both must decide the
// paths below the link alike, and a relative text, which means another target
// in the new place, must stay inside the root and pass denyLinkTarget there.
// One that left the root before the rename is refused too: it can come back
// to a denied path by the name of the mount, which nothing here can tell. An
// absolute text was made in the container and means the same in every place.
func (r *Root) movedLink(dir *os.File, base string, states []*denyCursor, move dirMove) error {
	for _, s := range states {
		if s.decide(true) || !s.sameBelow(states[0]) {
			return ErrDenied
		}
	}
	text, err := r.readLink(dir, base)
	if err != nil {
		return err
	}
	if strings.HasPrefix(text, "/") {
		return nil
	}
	to, inside, err := move.leavingLink(text)
	if err != nil {
		return err
	}
	if !inside {
		return ErrDenied
	}
	target := "."
	if len(to) > 0 {
		target = strings.Join(to, "/")
	}
	return denyLinkTarget(states[len(states)-1], target)
}

// keepLinksInside refuses, with ErrDenied, the rename of the directory base
// below parent when a relative link in it would start to leave the root
// (leavingLink). It is the check of a rename without a denylist, where such a
// link gives access to nothing denied but is broken for the server and left
// out of a restore. A text can only start to leave from a place nearer to the
// root, so every other rename is not walked. It looks at Limits.WalkEntries
// entries and Limits.Depth levels; what it cannot read or reach does not stop
// a rename that no list forbids.
func (r *Root) keepLinksInside(ctx context.Context, parent *os.File, base string, move *dirMove) error {
	if strings.Count(move.to, "/") >= strings.Count(move.from, "/") {
		return nil
	}
	remaining := r.cfg.Limits.WalkEntries
	return r.linksInsideBelow(ctx, parent, base, move, 0, &remaining)
}

func (r *Root) linksInsideBelow(ctx context.Context, parent *os.File, base string, move *dirMove, depth int, remaining *int) error {
	if depth > r.cfg.Limits.Depth {
		return nil
	}
	dir, err := openAt(int(parent.Fd()), base, unix.O_RDONLY|unix.O_DIRECTORY, 0)
	if err != nil {
		return nil // best effort, see keepLinksInside
	}
	defer func() { _ = dir.Close() }()
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		entries, page := dir.ReadDir(r.cfg.Limits.PageEntries)
		for _, e := range entries {
			if *remaining <= 0 {
				return nil
			}
			*remaining--
			switch {
			case e.IsDir():
				if err := r.linksInsideBelow(ctx, dir, e.Name(), move.child(e.Name()), depth+1, remaining); err != nil {
					return err
				}
			case e.Type()&os.ModeSymlink != 0:
				text, err := r.readLink(dir, e.Name())
				if err != nil || strings.HasPrefix(text, "/") {
					continue
				}
				if _, _, err := move.leavingLink(text); err != nil {
					return err
				}
			}
		}
		if page != nil || len(entries) == 0 {
			return nil
		}
	}
}

// readLink reads the text of the link base in dir; a text over
// Limits.PathBytes is ErrLimitExceeded.
func (r *Root) readLink(dir *os.File, base string) (string, error) {
	buf := make([]byte, r.cfg.Limits.PathBytes+1) // one more shows a cut text
	n, err := unix.Readlinkat(int(dir.Fd()), base, buf)
	if err != nil {
		return "", err
	}
	if n == len(buf) {
		return "", ErrLimitExceeded
	}
	return string(buf[:n]), nil
}

// linkTargetError turns a refusal of the target into ErrLinkTarget, so that
// it is never mistaken for one of the link's own path.
func linkTargetError(err error) error {
	switch cause := publicCause(err); {
	case errors.Is(cause, ErrNotFound), errors.Is(cause, ErrSymlinkRefused), errors.Is(cause, ErrHardlinkRefused),
		errors.Is(cause, ErrNotRegular), errors.Is(cause, ErrOutsideRoot), errors.Is(cause, ErrLimitExceeded):
		return ErrLinkTarget
	}
	return err
}

// Readlink returns the stored text of the symbolic link name, unchanged and
// never resolved (SPEC-0003 D56). The container may have made the link, so
// the text can be anything, absolute host-like paths included; a text over
// Limits.PathBytes is ErrLimitExceeded, any other entry than a link
// ErrInvalidArgument.
func (r *Root) Readlink(ctx context.Context, name string) (string, error) {
	ctx, done, err := r.enter(ctx)
	if err != nil {
		return "", failure("readlink", name, err)
	}
	defer done()
	if err = validate(name, false, r.cfg.Limits); err != nil {
		return "", failure("readlink", name, err)
	}
	if err = r.denied(ctx, name, false); err != nil {
		return "", failure("readlink", name, err)
	}
	parent, base, err := r.parent(name)
	if err != nil {
		return "", failure("readlink", name, err)
	}
	defer func() { _ = parent.Close() }()
	text, err := r.readLink(parent, base)
	return text, failure("readlink", name, err)
}
