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

// checkedDirs are the directories of D9 with their flags.
func checkedDirs(c config.Config) [][2]string {
	return [][2]string{{"--state-dir", c.StateDir}, {"--servers-dir", c.ServersDir}, {"--backups-dir", c.BackupsDir}}
}

// strictDir reports the directories SPEC-0012 D53 refuses when they are
// group-writable too: the state root and the servers directory.
func strictDir(flag string) bool { return flag == "--state-dir" || flag == "--servers-dir" }

// euid is the daemon's effective UID; tests replace it.
var euid = os.Geteuid

// checkDirs checks owner and mode of every configured directory. halvod
// never changes the mode or owner of a directory it did not create
// (SPEC-0012 D53), so the check refuses instead: a world-writable
// directory, one owned by a user other than root or the daemon's user, a
// symlink owned by such a user and a non-directory fail closed; a
// group-writable directory fails closed for --state-dir and --servers-dir
// (D53) and is a warning otherwise. A missing --state-dir or --servers-dir
// is created by the daemon (0700) in its nearest existing parent, so that
// parent is checked the same way and named.
func checkDirs(dirs [][2]string) []dirProblem {
	var out []dirProblem
	for _, d := range dirs {
		flag, dir := d[0], d[1]
		if dir == "" {
			continue
		}
		strict := strictDir(flag)
		link, err := os.Lstat(dir)
		if errors.Is(err, os.ErrNotExist) {
			if strict {
				if parent, ok := existingParent(dir); ok {
					if p, bad := dirFinding(flag, parent, true); bad {
						p.Problem += " (halvod would create " + dir + " in it)"
						out = append(out, p)
					}
				}
			}
			continue
		}
		if err != nil {
			out = append(out, dirProblem{flag, dir, "cannot be read", true})
			continue
		}
		if link.Mode()&os.ModeSymlink != 0 && !trustedOwner(link) {
			out = append(out, dirProblem{flag, dir, "is a symlink owned by another user", true})
			continue
		}
		if p, bad := dirFinding(flag, dir, strict); bad {
			out = append(out, p)
		}
	}
	return out
}

// dirFinding is the finding for the existing directory dir, if any.
func dirFinding(flag, dir string, strict bool) (dirProblem, bool) {
	info, err := os.Stat(dir)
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
	return ok && (st.Uid == 0 || int(st.Uid) == euid())
}

// requireDirs is the start check: any fatal finding stops the daemon.
func requireDirs(c config.Config) error { return refuseDirs(checkedDirs(c)) }

// RequireStateDir is the check of `halvod enroll`, which writes only the
// state directory (SPEC-0012 D53).
func RequireStateDir(dir string) error { return refuseDirs([][2]string{{"--state-dir", dir}}) }

func refuseDirs(dirs [][2]string) error {
	var fatal []string
	for _, p := range checkDirs(dirs) {
		if p.Fatal {
			fatal = append(fatal, p.Flag+" "+p.Dir+" "+p.Problem)
		}
	}
	if len(fatal) > 0 {
		return errors.New("halvod: unsafe directories: " + strings.Join(fatal, "; ") + "; run chmod go-w and chown root on them (halvod never changes an existing directory)")
	}
	return nil
}

// directoryCheck is the doctor's view of D9.
func directoryCheck(c config.Config) doctor.Check {
	check := doctor.Check{ID: "directories", Status: doctor.OK}
	var details []string
	for _, p := range checkDirs(checkedDirs(c)) {
		details = append(details, p.Flag+" "+p.Dir+" "+p.Problem)
		if p.Fatal {
			check.Status = doctor.Failed
		} else if check.Status == doctor.OK {
			check.Status = doctor.Warning
		}
	}
	if check.Status != doctor.OK {
		check.Detail = strings.Join(details, "; ")
		check.Fix = "make the directories owned by root and writable by nobody else (chown root; chmod go-w)"
	}
	return check
}
