package platform

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/halvo/halvo/internal/daemon/doctor"
	"github.com/halvo/halvo/internal/daemon/platform/config"
)

// dirProblem is one finding of the directory setup check (SPEC-0014 D9).
type dirProblem struct {
	Flag, Dir, Problem string
	// Fatal fails the start and the doctor (fail closed); otherwise a
	// warning.
	Fatal bool
}

// checkedDirs are the directories of D9 and the ones a symlink may lead to
// (SPEC-0017 D13), with their flags.
func checkedDirs(c config.Config) [][2]string {
	return [][2]string{{"--state-dir", c.StateDir}, {"--servers-dir", c.ServersDir}, {"--backups-dir", c.BackupsDir},
		{"--install-log-dir", c.InstallLogDir}, {"--update-dir", c.UpdateDir}, {"the ACME cache", c.TLSACMEDir}}
}

// startDir reports the directories D9 checks at every start. An unsafe other
// one stops the start only behind a symlink; configured directly it is a
// warning, since halvod always started with it.
func startDir(flag string) bool { return strictDir(flag) || flag == "--backups-dir" }

// strictDir reports the directories SPEC-0012 D53 refuses when they are
// group-writable too: the state root and the servers directory.
func strictDir(flag string) bool { return flag == "--state-dir" || flag == "--servers-dir" }

// euid is the daemon's effective UID; tests replace it.
var euid = os.Geteuid

// check checks owner and mode of every configured directory. halvod
// never changes the mode or owner of a directory it did not create
// (SPEC-0012 D53), so the check refuses instead: a world-writable
// directory, one owned by a user other than root or the daemon's user, a
// symlink owned by such a user and a non-directory fail closed; a
// group-writable directory fails closed for --state-dir and --servers-dir
// (D53) and is a warning otherwise. A missing --state-dir or --servers-dir
// is created by the daemon (0700) in its nearest existing parent, so that
// parent is checked the same way and named. A directory d holds open is
// checked through its descriptor. The install log, update and ACME
// directories follow startDir; one that is the same as an earlier directory is
// not checked again.
func (d *Dirs) check(dirs [][2]string) []dirProblem {
	var out []dirProblem
	seen := map[string]bool{"": true}
	for _, entry := range dirs {
		flag, dir := entry[0], entry[1]
		if seen[dir] {
			continue
		}
		seen[dir] = true
		strict := strictDir(flag)
		link, err := os.Lstat(dir)
		if errors.Is(err, os.ErrNotExist) {
			if strict {
				if parent, ok := existingParent(dir); ok {
					if p, bad := d.finding(flag, parent, true); bad {
						p.Problem += " (halvod would create " + dir + " in it)"
						out = append(out, p)
					}
				}
			}
			continue
		}
		if err != nil {
			out = append(out, dirProblem{flag, dir, "cannot be read", d.stops(flag)})
			continue
		}
		if link.Mode()&os.ModeSymlink != 0 && !trustedOwner(link) {
			out = append(out, dirProblem{flag, dir, "is a symlink owned by another user", d.stops(flag)})
			continue
		}
		if p, bad := d.finding(flag, dir, strict); bad {
			p.Fatal = p.Fatal && d.stops(flag)
			out = append(out, p)
		}
	}
	return out
}

// stops reports whether an unsafe directory of the setting stops the start.
func (d *Dirs) stops(flag string) bool { return startDir(flag) || d.linked(flag) }

// finding is the finding for the existing directory dir, if any.
func (d *Dirs) finding(flag, dir string, strict bool) (dirProblem, bool) {
	info, err := d.stat(dir)
	switch {
	case err != nil:
		return dirProblem{flag, dir, "cannot be read", true}, true
	case !info.IsDir():
		return dirProblem{flag, dir, "is not a directory", true}, true
	case info.Mode().Perm()&0002 != 0:
		return dirProblem{flag, dir, fmt.Sprintf("is world-writable (mode %04o)", info.Mode().Perm()), true}, true
	case !trustedOwner(info):
		return dirProblem{flag, dir, "is owned by another user than root or the daemon's user", true}, true
	case info.Mode().Perm()&0020 != 0:
		return dirProblem{flag, dir, fmt.Sprintf("is group-writable (mode %04o)", info.Mode().Perm()), strict}, true
	}
	return dirProblem{}, false
}

// existingParent is the nearest existing ancestor of the missing dir.
func existingParent(dir string) (string, bool) {
	for p := filepath.Dir(dir); ; p = filepath.Dir(p) {
		if _, err := os.Lstat(p); err == nil {
			return p, true
		} else if !errors.Is(err, os.ErrNotExist) || p == filepath.Dir(p) {
			return "", false
		}
	}
}

// ensureDir creates the missing directory dir with mode 0700 (and missing
// parents, which halvod creates as well). An existing directory keeps its
// mode and owner (SPEC-0012 D53: halvod never narrows a directory it did
// not create; checkDirs refuses an unsafe one instead).
func ensureDir(dir string) error {
	if _, err := os.Stat(dir); err == nil {
		return nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return os.MkdirAll(dir, 0o700)
}

// ensureDirs is ensureDir for each directory.
func ensureDirs(dirs ...string) error {
	for _, d := range dirs {
		if err := ensureDir(d); err != nil {
			return err
		}
	}
	return nil
}

func trustedOwner(info os.FileInfo) bool {
	st, ok := info.Sys().(*syscall.Stat_t)
	return ok && trustedUID(st.Uid)
}

// requireDirs is the start check on resolved directories (ResolveDirs): any
// fatal finding stops the daemon.
func requireDirs(c config.Config, dirs *Dirs) error { return dirs.refuse(checkedDirs(c)) }

// RequireStateDir is the check of `halvod enroll`, which writes only the
// state directory (SPEC-0012 D53). It returns the directory without
// symlinks (SPEC-0017 D13).
func RequireStateDir(dir string) (string, error) {
	c, dirs, err := ResolveDirs(config.Config{StateDir: dir})
	if err != nil {
		return "", err
	}
	defer dirs.Close()
	return c.StateDir, dirs.refuse([][2]string{{"--state-dir", c.StateDir}})
}

func (d *Dirs) refuse(dirs [][2]string) error {
	var fatal []string
	for _, p := range d.check(dirs) {
		if p.Fatal {
			fatal = append(fatal, p.Flag+" "+p.Dir+" "+p.Problem)
		}
	}
	if len(fatal) > 0 {
		return errors.New("halvod: unsafe directories: " + strings.Join(fatal, "; ") + "; run chmod go-w and chown root on them (halvod never changes an existing directory)")
	}
	return nil
}

// directoryCheck is the doctor's view of D9 and of the symlinks to the
// directories (SPEC-0017 D13): it resolves them as the next start will,
// shows both paths, and asks systemd whether halvod.service may write there,
// which the doctor cannot see from its own shell.
func directoryCheck(c config.Config) doctor.Check {
	check := doctor.Check{ID: "directories", Status: doctor.OK}
	resolved, dirs, err := ResolveDirs(c)
	if err != nil {
		check.Status = doctor.Failed
		check.Detail = strings.TrimPrefix(err.Error(), "halvod: unsafe directories: ")
		check.Fix = "do what the detail says for each path (the symlinks, the directories they are in and all parents of the real directory belong to root and are writable by nobody else); then restart halvod.service"
		return check
	}
	defer dirs.Close()
	var details, fixes []string
	for _, p := range dirs.check(checkedDirs(resolved)) {
		details = append(details, p.Flag+" "+p.Dir+" "+p.Problem)
		if p.Fatal {
			check.Status = doctor.Failed
		} else if check.Status == doctor.OK {
			check.Status = doctor.Warning
		}
	}
	if check.Status != doctor.OK {
		fixes = append(fixes, "make the directories owned by root and writable by nobody else (chown root; chmod go-w)")
	}
	if dirs.Overlap != "" {
		details = append(details, dirs.Overlap)
		if check.Status == doctor.OK {
			check.Status = doctor.Warning
		}
	}
	if len(dirs.Links) > 0 {
		unit := unitSettings()
		for _, l := range dirs.Links {
			detail := l.String()
			if setting, hidden := unitForbids(unit, l.Resolved); setting != "" {
				check.Status = doctor.Failed
				detail += ", which " + setting + " in halvod.service forbids"
				fixes = append(fixes, unitFix(l.Resolved, hidden))
			}
			details = append(details, detail)
		}
	}
	check.Detail, check.Fix = strings.Join(details, "; "), strings.Join(fixes, "; ")
	return check
}
