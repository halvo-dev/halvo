//go:build linux

// Package dockertest keeps a halvo_root test that restarts the host's Docker
// apart from the tests of other packages that have containers on it:
// `go test ./internal/daemon/...` runs the test packages in parallel. A restart
// stops every container and removes a created one with --rm before it starts.
package dockertest

import (
	"os"
	"path/filepath"
	"sync"
	"testing"

	"golang.org/x/sys/unix"
)

// lockPath is shared by every test process on the host.
var lockPath = filepath.Join(os.TempDir(), "halvo-root-tests-docker.lock")

// KeepRunning holds off a restart of the host's Docker until the test and the
// cleanups registered after this call are done. Several tests can do this at the
// same time. Tests with nfttest.LockHostTable do not need it: the test that
// restarts Docker holds that lock, too.
func KeepRunning(t testing.TB) {
	t.Helper()
	t.Cleanup(lock(t, unix.LOCK_SH))
}

// LockRestart waits for the tests that called KeepRunning and holds off new ones
// until release or the end of the test. Do not call it in a test that called
// KeepRunning.
func LockRestart(t testing.TB) (release func()) {
	t.Helper()
	release = lock(t, unix.LOCK_EX)
	t.Cleanup(release)
	return release
}

func lock(t testing.TB, how int) (release func()) {
	t.Helper()
	f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR|unix.O_NOFOLLOW, 0o600) //nolint:gosec // fixed test path
	if err != nil {
		t.Fatal(err)
	}
	for {
		if err = unix.Flock(int(f.Fd()), how); err != unix.EINTR { //nolint:errorlint // Flock returns a bare errno
			break
		}
	}
	if err != nil {
		_ = f.Close()
		t.Fatal(err)
	}
	return sync.OnceFunc(func() { _ = f.Close() }) // releases the lock
}
