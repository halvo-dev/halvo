package platform

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"golang.org/x/sys/unix"

	"github.com/halvo/halvo/internal/daemon/platform/config"
)

// maxDirLinks is the longest chain of symlinks to a directory (SPEC-0017
// D13).
const maxDirLinks = 8

var (
	// errIsLink is openDirAt's answer for a symlink.
	errIsLink = errors.New("is a symlink")
	// errDangling is a symlink that leads to nothing.
	errDangling = errors.New("does not exist")
)

// Dirs are the daemon's directories as one start resolved them. They stay
// open until Close.
type Dirs struct {
	// Links are the directories configured through a symlink.
	Links []DirLink
	// Overlap is an overlap that no symlink makes but the operator's mounts
	// (checkMounts): halvod always started with it, so it is a warning.
	Overlap string
	held    map[string]*os.File // by resolved path; a missing directory is not in it
}

// DirLink is a configured directory that a symlink leads to.
type DirLink struct {
	Flag, Configured, Resolved string
	// Via are the symlinks on the way, in the order they were followed.
	Via []string
	// Missing is set when they lead to nothing (only for uninstall --purge).
	Missing bool
}

func (l DirLink) String() string { return l.Flag + " " + l.Configured + " → " + l.Resolved }

// Close releases the directories.
func (d *Dirs) Close() {
	for _, f := range d.held {
		_ = f.Close()
	}
	d.held = nil
}

// stat reads a directory, through its descriptor if d holds it open.
func (d *Dirs) stat(path string) (os.FileInfo, error) {
	if f := d.held[path]; f != nil {
		return f.Stat()
	}
	return os.Stat(path)
}

// linked reports whether symlinks lead to the directory of a setting.
func (d *Dirs) linked(flag string) bool {
	return slices.ContainsFunc(d.Links, func(l DirLink) bool { return l.Flag == flag })
}

// Unchanged fails when another directory than the one that was checked now has
// a resolved path. Docker, the quota manager and the backups open the
// directories by path; a directory renamed away during the start would lead
// them elsewhere.
func (d *Dirs) Unchanged() error {
	for path, f := range d.held {
		checked, err := f.Stat()
		if err != nil {
			return fmt.Errorf("halvod: %s: %w", path, err)
		}
		if now, err := os.Lstat(path); err != nil || !os.SameFile(checked, now) {
			return fmt.Errorf("halvod: %s was replaced during the start", path)
		}
	}
	return nil
}

// ResolveDirs resolves the symlinks in the daemon's directory settings once
// (SPEC-0017 D13) and returns c with the real paths. The caller uses only
// those, so a link that changes later has no effect before the next start.
//
// Every symlink on the way must belong to root (or the daemon's own user),
// in a directory of such an owner that nobody else can write to, and a chain
// has at most maxDirLinks links. Nobody else may be able to exchange a
// directory on the way either (exchangeable). A link may not lead below
// /proc, /sys or /dev, nor to a place where a server could reach a directory
// of the daemon, by its path (checkSeparate) or through a mount
// (checkMounts). A directory that does not exist yet is fine, a link to
// nothing is not. All problems are reported together, each with the path, the
// reason and what to do.
func ResolveDirs(c config.Config) (config.Config, *Dirs, error) { return resolveDirs(c, false) }

// resolveDirs is ResolveDirs; with missing, a link to nothing is accepted as
// a directory that does not exist.
func resolveDirs(c config.Config, missing bool) (config.Config, *Dirs, error) {
	dirs := &Dirs{held: map[string]*os.File{}}
	configured := c
	var problems []string
	for _, d := range []struct {
		flag string
		path *string
	}{
		{"--state-dir", &c.StateDir}, {"--servers-dir", &c.ServersDir}, {"--backups-dir", &c.BackupsDir},
		{"--install-log-dir", &c.InstallLogDir}, {"--update-dir", &c.UpdateDir},
		{"--volume-dir", &c.VolumeDir}, {"the ACME cache", &c.TLSACMEDir},
	} {
		if *d.path == "" {
			continue
		}
		r, err := resolveDir(*d.path)
		dangling := errors.Is(err, errDangling)
		if err != nil && (!dangling || !missing) {
			if d.flag == "--volume-dir" {
				continue // deprecated and only read: its owner checks each image
			}
			problems = append(problems, d.flag+" "+*d.path+": "+err.Error())
			continue
		}
		if r.dir != nil {
			if old := dirs.held[r.path]; old != nil {
				_ = old.Close()
			}
			dirs.held[r.path] = r.dir
		}
		if len(r.via) > 0 {
			dirs.Links = append(dirs.Links, DirLink{Flag: d.flag, Configured: *d.path, Resolved: r.path, Via: r.via, Missing: dangling})
		}
		*d.path = r.path
	}
	if len(problems) == 0 {
		err := checkSeparate(c, within)
		if err == nil {
			err = dirs.checkMounts(c)
		}
		switch {
		case err == nil:
		case len(dirs.Links) == 0:
			dirs.Overlap = err.Error()
		default:
			for _, l := range dirs.Links {
				problems = append(problems, l.String())
			}
			problems = append(problems, err.Error())
		}
	}
	if len(problems) > 0 {
		dirs.Close()
		return configured, nil, errors.New("halvod: unsafe directories: " + strings.Join(problems, "; "))
	}
	return c, dirs, nil
}

// checkSeparate repeats the overlap rules of the configuration for resolved
// paths. Servers write below --servers-dir, to admin mounts below a
// --mount-root and through the staging mounts, so no directory of the daemon
// may be there. inside compares two of the paths, as within does.
func checkSeparate(c config.Config, inside func(path, dir string) bool) error {
	for _, other := range []string{c.StateDir, c.UpdateDir, c.InstallLogDir, c.TLSACMEDir} {
		if inside(other, c.ServersDir) && inside(c.ServersDir, other) {
			return errors.New("--servers-dir needs a directory of its own, not " + other)
		}
	}
	for _, own := range c.OwnDirs() {
		if own != c.ServersDir && inside(own, c.ServersDir) {
			return errors.New(own + " would be inside --servers-dir, where servers write; move it out of " + c.ServersDir)
		}
	}
	if inside(c.ServersDir, c.BackupsDir) || inside(c.ServersDir, c.VolumeDir) {
		return errors.New("--servers-dir must be separate from --backups-dir and --volume-dir; move " + c.ServersDir + " out of them")
	}
	for _, own := range []string{c.StateDir, c.ServersDir, c.BackupsDir, c.InstallLogDir, c.UpdateDir, c.TLSACMEDir} {
		if inside(own, c.MountStagingDir) {
			return errors.New(own + " would be inside --mount-staging-dir; move it out of " + c.MountStagingDir)
		}
	}
	for _, root := range c.MountRoots {
		for _, own := range c.OwnDirs() {
			if inside(root, own) || inside(own, root) {
				return errors.New("--mount-root " + root + " is or overlaps a refused directory (" + own + "); choose a dedicated directory such as /srv/halvo/mounts")
			}
		}
	}
	return nil
}

// within reports whether path is dir or below it; an empty path or dir is
// not configured.
func within(path, dir string) bool {
	return path != "" && dir != "" && (path == dir || strings.HasPrefix(path, strings.TrimSuffix(dir, "/")+"/"))
}

// resolution is a path without symlinks. dir is the open directory, nil when
// it does not exist yet.
type resolution struct {
	path string
	dir  *os.File
	via  []string
}

// step is one name of a path that is still to be walked.
type step struct {
	name string
	link bool // from the target of a symlink, not from the configured path
}

func steps(path string, link bool) []step {
	var out []step
	for name := range strings.SplitSeq(path, "/") {
		if name != "" && name != "." {
			out = append(out, step{name, link})
		}
	}
	return out
}

// walked is a directory the walk has entered.
type walked struct {
	fd   int
	path string
}

// resolveDir walks path name by name on directory descriptors. A directory
// is entered by a call that refuses a symlink; a symlink is itself opened,
// and its owner and its target are read from that one descriptor, its
// directory's owner and mode from the descriptor it was opened in. No name
// is looked up a second time after its check, so nobody can exchange a link
// between the check and the use. ".." goes back to the directory the walk
// came from.
func resolveDir(path string) (resolution, error) {
	root, err := openDirAt(walked{fd: unix.AT_FDCWD}, "/")
	if err != nil {
		return resolution{}, fmt.Errorf("cannot open /: %w", err)
	}
	stack := []walked{{root, "/"}}
	defer func() {
		for _, w := range stack {
			_ = unix.Close(w.fd)
		}
	}()
	back := func(depth int) {
		for len(stack) > depth {
			_ = unix.Close(stack[len(stack)-1].fd)
			stack = stack[:len(stack)-1]
		}
	}
	var via []string
	special, exposed := "", ""
	todo := steps(path, false)
	for len(todo) > 0 {
		next := todo[0]
		todo = todo[1:]
		if next.name == ".." {
			back(max(1, len(stack)-1))
			continue
		}
		at := stack[len(stack)-1]
		full := filepath.Join(at.path, next.name)
		fd, err := openDirAt(at, next.name)
		if exposed == "" && !errors.Is(err, errIsLink) { // followLink checks a link
			exposed = exchangeable(at, next.name, fd)
		}
		switch {
		case err == nil:
			stack = append(stack, walked{fd, full})
			if slices.Contains([]string{"/proc", "/sys", "/dev"}, full) {
				special = full
			}
		case errors.Is(err, errIsLink):
			if len(via) == maxDirLinks {
				return resolution{}, fmt.Errorf("more than %d symlinks (the last one is %s); let the first one lead to the real directory", maxDirLinks, full)
			}
			target, err := followLink(at, next.name)
			if err != nil {
				return resolution{}, err
			}
			via = append(via, full)
			if filepath.IsAbs(target) {
				back(1)
			}
			todo = append(steps(target, true), todo...)
		case errors.Is(err, unix.ENOENT) && next.link:
			return resolution{path: rest(full, todo), via: via}, fmt.Errorf("the symlink %s leads to %s, which %w%s; mount the disk or correct the symlink", via[len(via)-1], full, errDangling, hiddenHint)
		case errors.Is(err, unix.ENOENT):
			return finishResolution(resolution{path: rest(full, todo), via: via}, special, exposed)
		case errors.Is(err, unix.ENOTDIR):
			return resolution{}, fmt.Errorf("%s is not a directory", full)
		default:
			return resolution{}, fmt.Errorf("%s cannot be opened: %w", full, err)
		}
	}
	last := stack[len(stack)-1]
	r, err := finishResolution(resolution{path: last.path, via: via}, special, exposed)
	if err != nil {
		return r, err
	}
	if len(via) > 0 && readOnly(last.fd) {
		return resolution{}, fmt.Errorf("halvod cannot write to %s, which the symlink %s leads to: it is read-only%s", last.path, via[len(via)-1], readOnlyHint(last.path))
	}
	stack = stack[:len(stack)-1] // the caller keeps this one
	r.dir = os.NewFile(uintptr(last.fd), last.path)
	return r, nil
}

// rest is path with the names that were not walked any more.
func rest(path string, todo []step) string {
	for _, s := range todo {
		path = filepath.Join(path, s.name)
	}
	return path
}

// finishResolution refuses a chain of links through a kernel file system or
// past a directory that another user could exchange; without a link the path
// is the operator's own and only checked as before.
func finishResolution(r resolution, special, exposed string) (resolution, error) {
	switch {
	case len(r.via) == 0:
	case special != "":
		return resolution{}, fmt.Errorf("the symlink %s leads through %s; let it lead to a directory on a disk", r.via[len(r.via)-1], special)
	case exposed != "":
		return resolution{}, fmt.Errorf("the symlink %s leads to %s, but %s", r.via[len(r.via)-1], r.path, exposed)
	}
	return r, nil
}

// exchangeable says why another user could put something of their own at name
// in the directory at, or "": the directory is theirs, or they can write to
// it. In a sticky directory such as /tmp the kernel lets nobody rename what
// root or the daemon's user owns there; child is the open directory, negative
// when there is none.
func exchangeable(at walked, name string, child int) string {
	full := filepath.Join(at.path, name)
	var dir, st unix.Stat_t
	if err := unix.Fstat(at.fd, &dir); err != nil {
		return fmt.Sprintf("%s cannot be read: %v", at.path, err)
	}
	if !trustedUID(dir.Uid) {
		return fmt.Sprintf("another user could exchange %s, because %s is owned by another user than root or the daemon's user; use a directory whose parents all belong to root", full, at.path)
	}
	mode := dir.Mode & 0o7777
	if mode&0o022 == 0 || mode&unix.S_ISVTX != 0 && child >= 0 && unix.Fstat(child, &st) == nil && trustedUID(st.Uid) {
		return ""
	}
	return fmt.Sprintf("other users could exchange %s, because they can write to %s (mode %04o); run chmod go-w %s or use another directory", full, at.path, mode, at.path)
}

// followLink checks the symlink name in the directory at and returns its
// target.
func followLink(at walked, name string) (string, error) {
	link := filepath.Join(at.path, name)
	target, uid, err := readLinkAt(at.fd, name)
	if err != nil {
		return "", fmt.Errorf("the symlink %s cannot be read: %w", link, err)
	}
	if !trustedUID(uid) {
		return "", fmt.Errorf("the symlink %s is owned by another user than root or the daemon's user (chown -h root %s)", link, link)
	}
	var dir unix.Stat_t
	if err := unix.Fstat(at.fd, &dir); err != nil {
		return "", fmt.Errorf("%s cannot be read: %w", at.path, err)
	}
	if !trustedUID(dir.Uid) {
		return "", fmt.Errorf("the symlink %s is in a directory owned by another user than root or the daemon's user (%s; put the link into a directory of root)", link, at.path)
	}
	if mode := dir.Mode & 0o7777; mode&0o022 != 0 {
		return "", fmt.Errorf("the symlink %s is in a directory that other users can write to (%s, mode %04o; chmod go-w %s, or put the link elsewhere)", link, at.path, mode, at.path)
	}
	if target == "" {
		return "", fmt.Errorf("the symlink %s is empty; create it again", link)
	}
	return target, nil
}

func trustedUID(uid uint32) bool { return uid == 0 || int(uid) == euid() }
