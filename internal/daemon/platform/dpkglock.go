package platform

import (
	"bufio"
	"context"
	"errors"
	"os"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/halvo/halvo/internal/daemon/selfupdate"
)

// TASK-0263: `halvod uninstall` waits for the dpkg lock like node.sh
// (TASK-0251): a running unattended-upgrade made `dpkg --purge` fail at once
// on the VPS.

// DpkgLockWait is how long the uninstaller waits for another package
// manager, the installers' DPKG_LOCK_WAIT_SECONDS.
const DpkgLockWait = 10 * time.Minute

// dpkgLockPoll is the pause between two lock checks.
const dpkgLockPoll = 5 * time.Second

// dpkgLockFiles are the locks dpkg and apt take (fcntl, seen in /proc/locks).
var dpkgLockFiles = []string{"/var/lib/dpkg/lock-frontend", "/var/lib/dpkg/lock"}

// packagePurged queries dpkg's status like the panel uninstaller (TASK-0283).
// Only a known-absent package skips cleanup: errors, partial installations
// and remaining configuration files still need the service/package steps.
func packagePurged(ctx context.Context, sys selfupdate.System) bool {
	out, err := sys.Run(ctx, "dpkg-query", "--show", "--showformat=${db:Status-Abbrev}", "--", packageName)
	if err != nil {
		var exit selfupdate.ExitCoder
		// dpkg-query exits 1 when no package matches; other errors cannot
		// establish absence, including a tool that could not be started.
		return errors.As(err, &exit) && exit.ExitCode() == 1
	}
	// The second letter is the package's current state: 'n' means not
	// installed. In particular, 'c' still requires dpkg --purge.
	return len(out) >= 2 && out[1] == 'n'
}

// hostDpkgLock reports the PID of a process that holds a dpkg lock.
func hostDpkgLock() (int, bool) {
	return dpkgLockHolder("/proc/locks", dpkgLockFiles)
}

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

// dpkgStep runs dpkg once no other package manager holds its lock, waiting
// up to o.LockWait (and again when dpkg lost the race for the lock). A lock
// still held after that fails with dpkg_locked, the installers' code.
func dpkgStep(ctx context.Context, o UninstallOptions, code *int, what string, args ...string) bool {
	var waited time.Duration
	announced := false
	for {
		if pid, held := o.DpkgLock(); held {
			if waited >= o.LockWait {
				*code = 1
				sayf(o.Out, "%s failed: another package manager (pid %d) still holds the dpkg lock after %s (dpkg_locked); wait until it has finished (ps -p %d) and run halvod uninstall again\n",
					what, pid, o.LockWait, pid)
				return false
			}
			if !announced {
				sayf(o.Out, "another package manager (pid %d, e.g. unattended-upgrades) is running; waiting up to %s for it to finish\n", pid, o.LockWait)
				announced = true
			}
			o.Sleep(ctx, dpkgLockPoll)
			if ctx.Err() != nil {
				*code = 1
				sayf(o.Out, "%s failed: %v\n", what, ctx.Err())
				return false
			}
			waited += dpkgLockPoll
			continue
		}
		out, err := o.System.Run(ctx, "dpkg", args...)
		if err == nil {
			say(o.Out, what+": done")
			return true
		}
		if _, held := o.DpkgLock(); held && waited < o.LockWait {
			continue
		}
		*code = 1
		sayf(o.Out, "%s failed: %v %s\n", what, err, strings.TrimSpace(string(out)))
		return false
	}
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

// stopUnit stops and disables halvod.service; a unit that no longer exists
// (a re-run after the package was purged) is not an error.
func stopUnit(ctx context.Context, o UninstallOptions, code *int) bool {
	what := "stop and disable " + selfupdate.DaemonUnit
	out, err := o.System.Run(ctx, "systemctl", "disable", "--now", selfupdate.DaemonUnit)
	if err == nil {
		say(o.Out, what+": done")
		return true
	}
	if state, serr := o.System.Run(ctx, "systemctl", "show", "--property=LoadState", "--value", selfupdate.DaemonUnit); serr == nil && strings.TrimSpace(string(state)) == "not-found" {
		say(o.Out, selfupdate.DaemonUnit+" is not installed: nothing to stop")
		return true
	}
	*code = 1
	sayf(o.Out, "%s failed: %v %s\n", what, err, strings.TrimSpace(string(out)))
	return false
}
