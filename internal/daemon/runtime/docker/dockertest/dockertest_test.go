//go:build linux

package dockertest

import (
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"
)

// free reports whether another process could take the lock now: flock treats
// a second open file description like another process.
func free(t *testing.T, how int) bool {
	t.Helper()
	f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	return unix.Flock(int(f.Fd()), how|unix.LOCK_NB) == nil
}

func TestRestartAndContainersExcludeEachOther(t *testing.T) {
	old := lockPath
	lockPath = filepath.Join(t.TempDir(), "lock")
	t.Cleanup(func() { lockPath = old })
	t.Run("containers", func(t *testing.T) {
		KeepRunning(t)
		if free(t, unix.LOCK_EX) || !free(t, unix.LOCK_SH) {
			t.Error("a restart is possible, or other tests have to wait")
		}
		t.Cleanup(func() {
			if free(t, unix.LOCK_EX) {
				t.Error("released before the test's other cleanups ran")
			}
		})
	})
	if !free(t, unix.LOCK_EX) {
		t.Error("still held after the test with containers")
	}
	t.Run("restart", func(t *testing.T) {
		release := LockRestart(t)
		if free(t, unix.LOCK_SH) {
			t.Error("a test can start containers during the restart")
		}
		release()
		if !free(t, unix.LOCK_EX) {
			t.Error("still held after the restart")
		}
		LockRestart(t)
	})
	if !free(t, unix.LOCK_EX) {
		t.Error("still held after the test that restarts")
	}
}
