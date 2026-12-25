//go:build linux

// Package nfttest serializes the halvo_root tests that write the host's nft
// table "inet halvo". A host runs one halvod, so the product has one writer;
// `go test ./internal/daemon/...` runs the test packages in parallel.
package nfttest

import (
	"os"
	"path/filepath"
	"sync"
	"testing"

	"golang.org/x/sys/unix"
)

// lockPath is shared by every test process on the host.
var lockPath = filepath.Join(os.TempDir(), "halvo-root-tests-nft.lock")

var held struct {
	sync.Mutex
	users int
	file  *os.File
}

// LockHostTable holds the host table for this test process until the test
// and the cleanups registered after this call are done. Call it before the
// test starts a deadline. Nested calls in one process share the lock.
func LockHostTable(t testing.TB) {
	t.Helper()
	held.Lock()
	defer held.Unlock()
	if held.users == 0 {
		f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR|unix.O_NOFOLLOW, 0o600) //nolint:gosec // fixed test path
		if err != nil {
			t.Fatal(err)
		}
		for {
			if err = unix.Flock(int(f.Fd()), unix.LOCK_EX); err != unix.EINTR { //nolint:errorlint // Flock returns a bare errno
				break
			}
		}
		if err != nil {
			_ = f.Close()
			t.Fatal(err)
		}
		held.file = f
	}
	held.users++
	t.Cleanup(func() {
		held.Lock()
		defer held.Unlock()
		if held.users--; held.users == 0 {
			_ = held.file.Close() // releases the lock
			held.file = nil
		}
	})
}
