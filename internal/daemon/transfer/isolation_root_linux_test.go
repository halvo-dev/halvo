//go:build linux && halvo_root

package transfer

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/halvo/halvo/internal/daemon/backup"
	"github.com/halvo/halvo/internal/daemon/store"
	"github.com/halvo/halvo/internal/daemon/testfs"
	"github.com/halvo/halvo/internal/shared/ids"
)

// newBackupService is backup.New for root tests: unless the test sets its
// own Groups, the service gets real restic cgroups below a root private to t
// (TASK-0249). A backup service's start fences every restic-<id> leftover of
// its root, so the shared production root lets a transfer root test kill the
// in-flight attempt of a backup root test that runs at the same time.
func newBackupService(ctx context.Context, t *testing.T, o backup.Options) (*backup.Service, error) {
	t.Helper()
	if o.Groups == nil {
		o.Groups = backup.Cgroups{Root: testfs.Cgroup(t)}
	}
	return backup.New(ctx, o)
}

// TASK-0249 AC-01: the backup services of transfer root tests never fence a
// restic cgroup they did not create.
func TestRootTransferBackupServiceLeavesForeignCgroups(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Fatal("root suite requires root")
	}
	foreign := testfs.LiveCgroup(t, filepath.Join(testfs.SliceRoot, "restic-"+ids.New(ids.BackupAttempt)))
	if !foreign() {
		t.Fatal("foreign attempt did not start")
	}
	dir := t.TempDir()
	db, err := store.Open(t.Context(), filepath.Join(dir, "state"), 1)
	must(t, err)
	s, err := newBackupService(t.Context(), t, backup.Options{Store: db, BackupsDir: filepath.Join(dir, "backups"), Owner: owner(), Factory: func(backup.Mounts, *os.File) (backup.Runner, func(), error) { return nil, func() {}, nil }})
	must(t, err)
	s.Close()
	if !foreign() {
		t.Fatal("the test service fenced a foreign restic cgroup")
	}
}
