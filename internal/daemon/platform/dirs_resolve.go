package platform

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"golang.org/x/sys/unix"

	"github.com/halvo/halvo/internal/daemon/mounts"
	"github.com/halvo/halvo/internal/daemon/platform/config"
)

// maxDirLinks is the longest chain of symlinks to a directory (SPEC-0017
// D13).
const maxDirLinks = 8

// errIsLink is openDirAt's answer for a symlink.
var errIsLink = errors.New("is a symlink")

// Dirs are the daemon's directories as one start resolved them. They stay
// open until Close.
type Dirs struct {
	// Links are the directories configured through a symlink.
	Links []DirLink
	held  map[string]*os.File // by resolved path; a missing directory is not in it
}

// DirLink is a configured directory that a symlink leads to.
type DirLink struct {
	Flag, Configured, Resolved string
	// Via are the symlinks on the way, in the order they were followed.
	Via []string
}

func (l DirLink) String() string { return l.Flag + " " + l.Configured + " → " + l.Resolved }

// Close releases the directories.
func (d *Dirs) Close() {
	for _, f := range d.held {
		_ = f.Close()
	}
	d.held = nil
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
// has at most maxDirLinks links. A link may not lead below /proc, /sys or
// /dev, nor to a place where a server could reach a directory of the daemon
// (checkSeparate). A directory that does not exist yet is fine, a link to
// nothing is not. All problems are reported together.
func ResolveDirs(c config.Config) (config.Config, *Dirs, error) {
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
		if err != nil {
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
			dirs.Links = append(dirs.Links, DirLink{Flag: d.flag, Configured: *d.path, Resolved: r.path, Via: r.via})
		}
		*d.path = r.path
	}
	if len(problems) == 0 && len(dirs.Links) > 0 {
		if err := checkSeparate(c); err != nil {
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
// may be there.
func checkSeparate(c config.Config) error {
	for _, own := range c.OwnDirs() {
		if own != c.ServersDir && within(own, c.ServersDir) {
			return errors.New(own + " would be inside --servers-dir, where servers write")
		}
	}
	for _, other := range []string{c.StateDir, c.UpdateDir, c.InstallLogDir, c.TLSACMEDir} {
		if other != "" && other == c.ServersDir {
			return errors.New("--servers-dir needs a directory of its own, not " + other)
		}
	}
	if within(c.ServersDir, c.BackupsDir) || within(c.ServersDir, c.VolumeDir) {
		return errors.New("--servers-dir must be separate from --backups-dir and --volume-dir")
	}
	for _, own := range []string{c.StateDir, c.ServersDir, c.BackupsDir, c.InstallLogDir, c.UpdateDir, c.TLSACMEDir} {
		if within(own, c.MountStagingDir) {
			return errors.New(own + " would be inside --mount-staging-dir")
		}
	}
	return mounts.ValidateRoots(c.MountRoots, c.OwnDirs())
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
	special := ""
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
		switch {
		case err == nil:
			stack = append(stack, walked{fd, full})
			if slices.Contains([]string{"/proc", "/sys", "/dev"}, full) {
				special = full
			}
		case errors.Is(err, errIsLink):
			if len(via) == maxDirLinks {
				return resolution{}, fmt.Errorf("more than %d symlinks (the last one is %s)", maxDirLinks, full)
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
			return resolution{}, fmt.Errorf("the symlink %s leads to %s, which does not exist%s", via[len(via)-1], full, hiddenHint)
		case errors.Is(err, unix.ENOENT):
			for _, s := range todo {
				full = filepath.Join(full, s.name)
			}
			return finishResolution(resolution{path: full, via: via}, special)
		case errors.Is(err, unix.ENOTDIR):
			return resolution{}, fmt.Errorf("%s is not a directory", full)
		default:
			return resolution{}, fmt.Errorf("%s cannot be opened: %w", full, err)
		}
	}
	last := stack[len(stack)-1]
	r, err := finishResolution(resolution{path: last.path, via: via}, special)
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

// finishResolution refuses a chain of links through a kernel file system;
// without a link the path is the operator's own and only checked as before.
func finishResolution(r resolution, special string) (resolution, error) {
	if len(r.via) > 0 && special != "" {
		return resolution{}, fmt.Errorf("the symlink %s leads through %s", r.via[len(r.via)-1], special)
	}
	return r, nil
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
		return "", fmt.Errorf("the symlink %s is in a directory owned by another user than root or the daemon's user", link)
	}
	if mode := dir.Mode & 0o7777; mode&0o022 != 0 {
		return "", fmt.Errorf("the symlink %s is in a directory that other users can write to (%s, mode %04o; chmod go-w %s, or put the link elsewhere)", link, at.path, mode, at.path)
	}
	if target == "" {
		return "", fmt.Errorf("the symlink %s is empty", link)
	}
	return target, nil
}

func trustedUID(uid uint32) bool { return uid == 0 || int(uid) == euid() }
