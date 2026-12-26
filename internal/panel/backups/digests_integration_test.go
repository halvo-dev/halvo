//go:build halvo_restic

package backups_test

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/halvo/halvo/internal/panel/backups"
	"github.com/halvo/halvo/internal/shared/restic"
)

// The digest the panel reads from a gateway repository is the tree that
// restic snapshots --json reports for the snapshot.
//
// Task: TASK-0550 AC-01 (SPEC-0006 AC-72)
func TestPinnedGatewayListingDigestIsTheResticTree(t *testing.T) {
	w := opsWorld(t, 5)
	ctx := t.Context()
	w.s.Runner = backups.SharedRunner{BinaryPath: pinned(t, "restic")}
	r := w.repository(t)
	if err := w.s.Work(ctx, backups.JobArgs{Operation: "init", RepositoryID: r.ID}); err != nil {
		t.Fatal(err)
	}
	full, err := w.s.FullAccess(ctx, r)
	if err != nil {
		t.Fatal(err)
	}
	defer full.Close()
	native, err := restic.New(restic.Config{BinaryPath: pinned(t, "restic"), Timeout: time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	repo := restic.Repo{Location: full.Location, Password: full.Password}
	source := filepath.Join(t.TempDir(), "world.dat")
	for _, content := range []string{"first", "second"} {
		if err := os.WriteFile(source, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := native.Backup(ctx, repo, restic.BackupOptions{Paths: []string{source}, AttemptTag: "halvo:attempt=" + content}, nil); err != nil {
			t.Fatal(err)
		}
	}
	snapshots, err := native.Snapshots(ctx, repo, "")
	if err != nil || len(snapshots) != 2 || snapshots[0].Tree == snapshots[1].Tree {
		t.Fatal(snapshots, err)
	}
	old := w.oldBackups(t, r.ID, snapshots[0].ID, snapshots[1].ID)
	if err := w.s.ScanSnapshots(ctx, r.ID); err != nil {
		t.Fatal(err)
	}
	for i, id := range old {
		if got, want := w.digests(t, id), "restic-tree:"+snapshots[i].Tree+noDigests; got != want {
			t.Errorf("backup %d: %s, want %s", i, got, want)
		}
	}
}
