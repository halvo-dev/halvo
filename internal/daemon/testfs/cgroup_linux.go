//go:build linux && halvo_root

package testfs

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// SliceRoot is the cgroup parent halvod's backup service uses for its
// restic attempts (backup.Cgroups' default root).
const SliceRoot = "/sys/fs/cgroup/halvod.slice"

// Cgroup returns a cgroup directory private to t, below SliceRoot, for a
// backup.Cgroups{Root: ...} of a root test (TASK-0249). The production
// service fences every restic-<id> leftover of its root when it starts, which
// is right for the one service of a node but lets a root test of one package
// kill the in-flight attempts of another package's test running at the same
// time (go test -p>1). Cleanup kills whatever the test left in the subtree and
// removes it.
func Cgroup(t *testing.T) string {
	t.Helper()
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(SliceRoot, "test-"+hex.EncodeToString(b[:]))
	if err := os.MkdirAll(SliceRoot, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := killAndRemove(dir); err != nil {
			t.Errorf("test cgroup %s: %v", dir, err)
		}
	})
	return dir
}

// killAndRemove kills every process of the cgroup subtree dir, waits until it
// is empty and removes its directories bottom-up.
func killAndRemove(dir string) error {
	if err := os.WriteFile(filepath.Join(dir, "cgroup.kill"), []byte("1"), 0600); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	deadline := time.NewTimer(30 * time.Second)
	defer deadline.Stop()
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	for {
		events, err := os.ReadFile(filepath.Join(dir, "cgroup.events")) // #nosec G304 -- root test only, the test's own cgroup.
		if err != nil {
			return err
		}
		if strings.Contains(string(events), "populated 0\n") {
			break
		}
		select {
		case <-deadline.C:
			return errors.New("still populated after cgroup.kill")
		case <-tick.C:
		}
	}
	return removeTree(dir)
}

func removeTree(dir string) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	for _, e := range entries {
		if e.IsDir() {
			if err = removeTree(filepath.Join(dir, e.Name())); err != nil {
				return err
			}
		}
	}
	// A cgroup directory is removed with rmdir while its interface files remain.
	return syscall.Rmdir(dir)
}

// LiveCgroup starts a long-running process in the new cgroup dir (which must
// not exist yet) and returns a check that reports whether that cgroup still
// exists and is populated. It stands in for an in-flight restic attempt of
// another package's test. Cleanup kills the process and removes dir.
func LiveCgroup(t *testing.T, dir string) func() bool {
	t.Helper()
	// A runner booted fresh has no halvod.slice yet until halvod or another
	// root test created it; create the parent for this test and remove it
	// again only if this test made it.
	parent := filepath.Dir(dir)
	if _, err := os.Stat(parent); os.IsNotExist(err) {
		if err := os.Mkdir(parent, 0o750); err != nil && !os.IsExist(err) {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Remove(parent) })
	}
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := killAndRemove(dir); err != nil {
			t.Errorf("live cgroup %s: %v", dir, err)
		}
	})
	group, err := os.Open(dir) // #nosec G304 -- root test only, the test's own cgroup.
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = group.Close() }()
	cmd := exec.CommandContext(t.Context(), "sleep", "600")
	cmd.SysProcAttr = &syscall.SysProcAttr{UseCgroupFD: true, CgroupFD: int(group.Fd())} // #nosec G115 -- a file descriptor fits in int.
	if err = cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	return func() bool {
		events, err := os.ReadFile(filepath.Join(dir, "cgroup.events")) // #nosec G304 -- root test only, the test's own cgroup.
		return err == nil && strings.Contains(string(events), "populated 1\n")
	}
}
