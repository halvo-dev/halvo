//go:build halvo_restic

package backups_test

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/halvo/halvo/internal/panel/backups"
	"github.com/halvo/halvo/internal/shared/restic"
	"github.com/halvo/halvo/internal/shared/secret"
)

// The pinned restic reports a damaged snapshot file so that the scan stores the
// other two as before, and a wrong password so that it is not taken for damage.
//
// Task: TASK-0644 AC-01, AC-02
func TestPinnedGatewayScanWithADamagedSnapshot(t *testing.T) {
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
	for _, content := range []string{"first", "second", "third"} {
		if err := os.WriteFile(source, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := native.Backup(ctx, repo, restic.BackupOptions{Paths: []string{source}, AttemptTag: "halvo:attempt=" + content}, nil); err != nil {
			t.Fatal(err)
		}
	}
	snapshots, err := native.Snapshots(ctx, repo, "")
	if err != nil || len(snapshots) != 3 {
		t.Fatal(snapshots, err)
	}
	slices.SortFunc(snapshots, func(a, b restic.Snapshot) int { return strings.Compare(a.ID, b.ID) })
	want := map[string]string{}
	for i, x := range snapshots {
		if i == 1 {
			want[x.ID] = "|none|0001-01-01T00:00:00Z"
			continue
		}
		attempt := ""
		for _, tag := range x.Tags {
			if value, ok := strings.CutPrefix(tag, "halvo:attempt="); ok {
				attempt = value
			}
		}
		want[x.ID] = strings.Join(x.Tags, ",") + "|" + attempt + "|" + x.Time.UTC().Format(time.RFC3339)
	}

	files, err := os.OpenRoot(filepath.Join(full.Location, "snapshots"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = files.Close() }()
	data, err := files.ReadFile(snapshots[1].ID)
	if err != nil {
		t.Fatal(err)
	}
	data[len(data)/2] ^= 0xff
	if err := files.Remove(snapshots[1].ID); err != nil {
		t.Fatal(err)
	}
	if err := files.WriteFile(snapshots[1].ID, data, 0o600); err != nil {
		t.Fatal(err)
	}

	if err := w.s.ScanSnapshots(ctx, r.ID); err != nil {
		t.Fatalf("the damaged snapshot failed the scan: %v", err)
	}
	w.wantEvidence(t, r.ID, want)

	if _, err := native.CatSnapshot(ctx, repo, snapshots[1].ID); !errors.Is(err, restic.ErrSnapshot) {
		t.Errorf("damaged file: %v", err)
	}
	wrong := repo
	wrong.Password = secret.New("wrong-public-password")
	if _, err := native.CatSnapshot(ctx, wrong, snapshots[0].ID); err == nil || errors.Is(err, restic.ErrSnapshot) {
		t.Errorf("wrong password: %v", err)
	}
	gone := repo
	gone.Location = filepath.Join(t.TempDir(), "none")
	if _, err := native.CatSnapshot(ctx, gone, snapshots[0].ID); err == nil || errors.Is(err, restic.ErrSnapshot) {
		t.Errorf("missing repository: %v", err)
	}
}
