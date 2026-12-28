//go:build halvo_restic

package backups_test

import (
	"bytes"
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

// Three damaged snapshot files keep every prune from working, and forget has no
// effect on them; the last one has the name of its content. After an admin deleted
// one as a backup and the others as suspicious snapshots, prune works again and
// the good snapshot is restorable.
//
// Task: TASK-0663 AC-01, AC-02
func TestPinnedPruneAfterDeletingDamagedSnapshots(t *testing.T) {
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
	var snapshots []string
	for _, content := range []string{"good", "backup", "suspicious"} {
		if err := os.WriteFile(source, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		summary, err := native.Backup(ctx, repo, restic.BackupOptions{Paths: []string{source}, AttemptTag: "halvo:attempt=" + content}, nil)
		if err != nil {
			t.Fatal(err)
		}
		snapshots = append(snapshots, summary.SnapshotID)
	}
	w.oldBackups(t, r.ID, snapshots[0], snapshots[1])
	files, err := os.OpenRoot(filepath.Join(full.Location, "snapshots"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = files.Close() }()
	for _, id := range snapshots[1:] {
		if err := files.Remove(id); err != nil {
			t.Fatal(err)
		}
		if err := files.WriteFile(id, []byte("damaged"), 0o600); err != nil {
			t.Fatal(err)
		}
		// Why forgetSnapshot looks again: restic reports success.
		if err := native.Forget(ctx, repo, []string{id}); err != nil {
			t.Fatal(err)
		}
		if _, err := files.Stat(id); err != nil {
			t.Fatalf("this restic removes a damaged snapshot itself: %v", err)
		}
	}
	garbage := "content that is no snapshot"
	id, err := restic.SnapshotDigest(strings.NewReader(garbage))
	if err != nil {
		t.Fatal(err)
	}
	if err := files.WriteFile(id, []byte(garbage), 0o600); err != nil {
		t.Fatal(err)
	}
	snapshots = append(snapshots, id)
	if err := native.Prune(ctx, repo); err == nil {
		t.Fatal("this restic prunes in spite of a damaged snapshot")
	}
	prune := func() string {
		t.Helper()
		log := w.captureLog(t)
		if err := w.s.Work(ctx, backups.JobArgs{Operation: "prune", RepositoryID: r.ID}); err != nil {
			t.Fatal(err)
		}
		return log.String()
	}
	// The error that names the snapshots, and the refusal.
	if got := prune(); strings.Count(got, `"code":"snapshot_damaged"`) != 2 || !strings.Contains(got, snapshots[1]) || !strings.Contains(got, snapshots[2]) || !strings.Contains(got, snapshots[3]) || strings.Contains(got, snapshots[0]) {
		t.Fatalf("logged %s", got)
	}

	var backup string
	if err := w.p.Pool.QueryRow(ctx, `UPDATE backups.backups SET deletion_state='pending' WHERE repository_id=$1 AND snapshot_id=$2 RETURNING id`, r.ID, snapshots[1]).Scan(&backup); err != nil {
		t.Fatal(err)
	}
	if err := w.s.ForgetBackup(ctx, backup); err != nil {
		t.Fatal(err)
	}
	if err := w.s.ScanSnapshots(ctx, r.ID); err != nil {
		t.Fatal(err)
	}
	for _, id := range snapshots[2:] {
		var suspicious int64
		if err := w.p.Pool.QueryRow(ctx, `SELECT id FROM backups.suspicious_snapshots WHERE repository_id=$1 AND snapshot_id=$2`, r.ID, id).Scan(&suspicious); err != nil {
			t.Fatal(err)
		}
		if err := w.s.ReviewSuspicious(ctx, w.subj, suspicious, "delete"); err != nil {
			t.Fatal(err)
		}
		if err := w.s.Work(ctx, backups.JobArgs{Operation: "suspicious_delete", RepositoryID: r.ID, SuspiciousID: suspicious}); err != nil {
			t.Fatal(err)
		}
	}

	if got := prune(); strings.Contains(got, "snapshot_damaged") || strings.Contains(got, "prune refused") {
		t.Fatalf("logged %s", got)
	}
	var pruned bool
	if err := w.p.Pool.QueryRow(ctx, `SELECT ok FROM backups.maintenance_results WHERE repository_id=$1 AND operation='prune'`, r.ID).Scan(&pruned); err != nil || !pruned {
		t.Fatalf("pruned: %v %v", pruned, err)
	}
	if err := native.Check(ctx, repo, restic.CheckAllData); err != nil {
		t.Fatal(err)
	}
	left, err := native.Snapshots(ctx, repo, "")
	if err != nil || len(left) != 1 || left[0].ID != snapshots[0] {
		t.Fatal(left, err)
	}
	var restored bytes.Buffer
	if err := native.Dump(ctx, repo, snapshots[0], source, &restored); err != nil {
		t.Fatal(err)
	}
	// restic writes a single file as it is, not as an archive.
	if restored.String() != "good" {
		t.Fatalf("restored %q", restored.String())
	}
}

// restic crashes on a snapshot file of 15 bytes whose name is right. The scan
// lists it, the prune names it, an admin deletes it, and backups work again.
//
// Task: TASK-0679 AC-01
func TestPinnedDeletionOfAShortSnapshot(t *testing.T) {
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
	if err := os.WriteFile(source, []byte("world"), 0o600); err != nil {
		t.Fatal(err)
	}
	backup := func() (restic.Summary, error) {
		return native.Backup(ctx, repo, restic.BackupOptions{Paths: []string{source}, AttemptTag: "halvo:attempt=world"}, nil)
	}
	good, err := backup()
	if err != nil {
		t.Fatal(err)
	}
	w.oldBackups(t, r.ID, good.SnapshotID)
	content := "fifteen bytes.."
	short, err := restic.SnapshotDigest(strings.NewReader(content))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(full.Location, "snapshots", short), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := backup(); err == nil {
		t.Fatal("this restic backs up beside a short snapshot file")
	}

	log := w.captureLog(t)
	if err := w.s.Work(ctx, backups.JobArgs{Operation: "prune", RepositoryID: r.ID}); err != nil {
		t.Fatal(err)
	}
	if got := log.String(); !strings.Contains(got, `"code":"snapshot_damaged"`) || !strings.Contains(got, short) || strings.Contains(got, good.SnapshotID) {
		t.Fatalf("logged %s", got)
	}
	if err := w.s.ScanSnapshots(ctx, r.ID); err != nil {
		t.Fatal(err)
	}
	w.wantEvidence(t, r.ID, map[string]string{short: "|none|0001-01-01T00:00:00Z"})
	var suspicious int64
	if err := w.p.Pool.QueryRow(ctx, `SELECT id FROM backups.suspicious_snapshots WHERE repository_id=$1 AND snapshot_id=$2`, r.ID, short).Scan(&suspicious); err != nil {
		t.Fatal(err)
	}
	if err := w.s.ReviewSuspicious(ctx, w.subj, suspicious, "delete"); err != nil {
		t.Fatal(err)
	}
	if err := w.s.Work(ctx, backups.JobArgs{Operation: "suspicious_delete", RepositoryID: r.ID, SuspiciousID: suspicious}); err != nil {
		t.Fatal(err)
	}

	if _, err := backup(); err != nil {
		t.Fatalf("backup after the deletion: %v", err)
	}
	if err := native.Prune(ctx, repo); err != nil {
		t.Fatal(err)
	}
	if err := native.Check(ctx, repo, restic.CheckAllData); err != nil {
		t.Fatal(err)
	}
}
