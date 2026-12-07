package cli

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// TASK-0263: `halvo uninstall` waits for the dpkg lock like install.sh
// (TASK-0251). The daemon has the same check
// (internal/daemon/platform/dpkglock.go); the panel does not import the
// daemon's packages.

// dpkgLockWait is the installers' DPKG_LOCK_WAIT_SECONDS.
const dpkgLockWait = 10 * time.Minute

// dpkgLockPoll is the pause between two lock checks.
const dpkgLockPoll = 5 * time.Second

// dpkgLockFiles are the locks dpkg and apt take (fcntl, seen in /proc/locks).
var dpkgLockFiles = []string{"/var/lib/dpkg/lock-frontend", "/var/lib/dpkg/lock"}

// hostDpkgLock reports the PID of a process that holds a dpkg lock.
func hostDpkgLock() (int, bool) { return dpkgLockHolder("/proc/locks", dpkgLockFiles) }

// dpkgLockHolder finds a holder of one of files in a /proc/locks table by
// the files' inode numbers; a blocked waiter ("->") holds nothing.
func dpkgLockHolder(procLocks string, files []string) (int, bool) {
	inodes := map[string]bool{}
	for _, f := range files {
		fi, err := os.Stat(f)
		if err != nil {
			continue
		}
		if st, ok := fi.Sys().(*syscall.Stat_t); ok {
			inodes[strconv.FormatUint(st.Ino, 10)] = true
		}
	}
	if len(inodes) == 0 {
		return 0, false
	}
	f, err := os.Open(procLocks) //nolint:gosec // /proc/locks or a test file
	if err != nil {
		return 0, false
	}
	defer func() { _ = f.Close() }()
	s := bufio.NewScanner(f)
	for s.Scan() {
		// "1: POSIX  ADVISORY  WRITE 1234 08:01:131090 0 EOF"
		line := s.Text()
		if strings.Contains(line, "->") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 6 {
			continue
		}
		dev := fields[5]
		if inodes[dev[strings.LastIndex(dev, ":")+1:]] {
			if pid, err := strconv.Atoi(fields[4]); err == nil {
				return pid, true
			}
		}
	}
	return 0, false
}

// waitFor pauses for d or until ctx ends (a canceled uninstall stops
// waiting for the lock).
func waitFor(ctx context.Context, d time.Duration) {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
	case <-t.C:
	}
}

// runDpkg runs dpkg once no other package manager holds its lock, waiting
// up to deps.lockWait (and again when dpkg lost the race for the lock). A
// lock still held after that fails with dpkg_locked, the installers' code.
func runDpkg(ctx context.Context, deps uninstallDeps, out io.Writer, args ...string) error {
	var waited time.Duration
	announced := false
	for {
		if pid, held := deps.dpkgLock(); held {
			if waited >= deps.lockWait {
				return fmt.Errorf("another package manager (pid %d) still holds the dpkg lock after %s (dpkg_locked); wait until it has finished (ps -p %d) and run halvo uninstall again", pid, deps.lockWait, pid)
			}
			if !announced {
				_, _ = fmt.Fprintf(out, "Another package manager (pid %d, e.g. unattended-upgrades) is running; waiting up to %s for it to finish.\n", pid, deps.lockWait)
				announced = true
			}
			deps.sleep(ctx, dpkgLockPoll)
			if err := ctx.Err(); err != nil {
				return err
			}
			waited += dpkgLockPoll
			continue
		}
		err := deps.run(ctx, "dpkg", args...)
		if err == nil {
			return nil
		}
		if _, held := deps.dpkgLock(); held && waited < deps.lockWait {
			continue
		}
		return err
	}
}

// pkgState is what dpkg knows about the halvo package (TASK-0283).
type pkgState int

const (
	// pkgUnknown: dpkg-query failed for another reason; the steps run.
	pkgUnknown pkgState = iota
	// pkgInstalled: installed or half-installed; the unit may exist.
	pkgInstalled
	// pkgConfigFiles: removed, only its configuration files are left.
	pkgConfigFiles
	// pkgAbsent: purged or never installed (or no dpkg on the host).
	pkgAbsent
)

// hostPackageState asks dpkg-query (quietly) about the halvo package, so a
// purge re-run does not pass systemd's and dpkg's complaints about a unit
// and a package that are already gone through to the operator.
func hostPackageState(ctx context.Context) pkgState {
	path, err := exec.LookPath("dpkg-query")
	if err != nil {
		return pkgAbsent
	}
	out, err := exec.CommandContext(ctx, path, "--show", "--showformat=${db:Status-Abbrev}", "--", "halvo").Output() //nolint:gosec // dpkg-query from PATH, fixed arguments
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() == 1 {
		// "no packages found matching halvo".
		return pkgAbsent
	}
	if err != nil {
		return pkgUnknown
	}
	return parsePackageState(string(out))
}

// parsePackageState reads ${db:Status-Abbrev} ("ii ", "rc ", "un "): its
// second letter is the package's state.
func parsePackageState(abbrev string) pkgState {
	if len(abbrev) < 2 {
		return pkgUnknown
	}
	switch abbrev[1] {
	case 'n':
		return pkgAbsent
	case 'c':
		return pkgConfigFiles
	default:
		return pkgInstalled
	}
}
