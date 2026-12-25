//go:build linux

package nfttest

import (
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"
)

// free reports whether another process could take the lock now: flock treats
// a second open file description like another process.
func free(t *testing.T) bool {
	t.Helper()
	f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	return unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB) == nil
}

func TestLockHostTable(t *testing.T) {
	old := lockPath
	lockPath = filepath.Join(t.TempDir(), "lock")
	t.Cleanup(func() { lockPath = old })
	t.Run("held", func(t *testing.T) {
		t.Run("nested", func(t *testing.T) {
			LockHostTable(t)
			LockHostTable(t)
			if free(t) {
				t.Error("not held")
			}
		})
		if !free(t) {
			t.Error("still held after the last user")
		}
		LockHostTable(t)
		t.Cleanup(func() {
			if free(t) {
				t.Error("released before the test's other cleanups ran")
			}
		})
	})
	if !free(t) {
		t.Error("still held after the test")
	}
}
