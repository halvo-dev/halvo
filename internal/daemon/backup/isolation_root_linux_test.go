//go:build linux && halvo_root

package backup

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/halvo/halvo/internal/daemon/store"
	"github.com/halvo/halvo/internal/daemon/testfs"
	"github.com/halvo/halvo/internal/shared/ids"
)

// newRootService is New for root tests: unless the test sets its own Groups,
// the service gets a cgroup root private to t (TASK-0249). A service's start
// fences every restic-<id> leftover of its root, so a shared default root
// lets one package's root test kill another package's in-flight attempt.
func newRootService(ctx context.Context, t *testing.T, o Options) (*Service, error) {
	t.Helper()
	if o.Groups == nil {
		o.Groups = rootCgroups(t)
	}
	return New(ctx, o)
}

// rootCgroups are the real restic cgroups below a root private to t.
func rootCgroups(t *testing.T) Cgroups {
	t.Helper()
	return Cgroups{Root: testfs.Cgroup(t)}
}

// TASK-0249 AC-01: a root test's service never fences a restic cgroup it did
// not create, such as the in-flight attempt of a transfer root test that runs
// at the same time.
func TestRootTestServiceLeavesForeignCgroups(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Fatal("root suite requires root")
	}
	foreign := testfs.LiveCgroup(t, filepath.Join(testfs.SliceRoot, "restic-"+ids.New(ids.BackupAttempt)))
	if !foreign() {
		t.Fatal("foreign attempt did not start")
	}
	dir := t.TempDir()
	db, err := store.Open(t.Context(), filepath.Join(dir, "state"), 1)
	if err != nil {
		t.Fatal(err)
	}
	s, err := newRootService(t.Context(), t, Options{Store: db, BackupsDir: filepath.Join(dir, "backups"), Factory: func(Mounts, *os.File) (Runner, func(), error) { return nil, func() {}, nil }})
	if err != nil {
		t.Fatal(err)
	}
	s.Close()
	if !foreign() {
		t.Fatal("the test service fenced a foreign restic cgroup")
	}
}
