//go:build halvo_restic

package restic

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/halvo/halvo/internal/shared/binaries"
	"github.com/halvo/halvo/internal/shared/secret"
)

// AC: SPEC-0006 AC-04
// AC: SPEC-0006 AC-42
func TestPinnedResticRepository(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Fatal("halvo_restic requires Linux")
	}
	bin := os.Getenv("HALVO_RESTIC_PATH")
	if bin == "" {
		bin = "../../../.cache/binaries/restic"
	}
	abs, e := filepath.Abs(bin)
	if e != nil {
		t.Fatal(e)
	}
	if e = binaries.Verify("restic", abs); e != nil {
		t.Fatal(e)
	}
	r, e := New(Config{BinaryPath: abs, Timeout: time.Minute})
	if e != nil {
		t.Fatal(e)
	}
	dir := t.TempDir()
	repo := Repo{Location: filepath.Join(dir, "repo"), Password: secret.New(fixturePassword)}
	ctx := context.Background()
	if e = r.Init(ctx, repo); e != nil {
		t.Fatal(e)
	}
	data := filepath.Join(dir, "data")
	if e = os.Mkdir(data, 0o700); e != nil {
		t.Fatal(e)
	}
	if e = os.WriteFile(filepath.Join(data, "file.txt"), []byte("sample contents"), 0o600); e != nil {
		t.Fatal(e)
	}
	summary, e := r.Backup(ctx, repo, BackupOptions{Paths: []string{data}, AttemptTag: fixtureAttempt, Tags: []string{"halvo:backup=test"}}, nil)
	if e != nil {
		t.Fatal(e)
	}
	if summary.ExitCode != 0 || summary.Incomplete {
		t.Fatal(summary)
	}
	snapshots, e := r.Snapshots(ctx, repo, "halvo:backup=test")
	if e != nil || len(snapshots) != 1 {
		t.Fatal(snapshots, e)
	}
	var ids []string
	if e = r.ListSnapshotIDs(ctx, repo, func(id string) error { ids = append(ids, id); return nil }); e != nil || len(ids) != 1 {
		t.Fatal(ids, e)
	}
	snapshot, e := r.CatSnapshot(ctx, repo, ids[0])
	if e != nil || !slices.Contains(snapshot.Tags, fixtureAttempt) {
		t.Fatal(snapshot, e)
	}
	if _, e = r.CatTree(ctx, repo, snapshot.Tree); e != nil {
		t.Fatal(e)
	}
	report, e := r.VerifySample(ctx, repo, summary.SnapshotID, SampleSelection{})
	if e != nil || report.Files != 1 || report.Bytes != 15 {
		t.Fatal(report, e)
	}
	var archive bytes.Buffer
	if e = r.Dump(ctx, repo, summary.SnapshotID, data, &archive); e != nil || archive.Len() == 0 {
		t.Fatal(e)
	}
	stats, e := r.Stats(ctx, repo, summary.SnapshotID, StatsRestoreSize)
	if e != nil || stats.TotalBytes != 15 {
		t.Fatal(stats, e)
	}
	if _, e = r.Stats(ctx, repo, "", StatsRawData); e != nil {
		t.Fatal(e)
	}
	key, e := r.KeyAdd(ctx, repo, secret.New("new-public-password"), fixtureMarker)
	if e != nil {
		t.Fatal(e)
	}
	same, e := r.KeyAdd(ctx, repo, secret.New("new-public-password"), fixtureMarker)
	if e != nil || key != same {
		t.Fatal(same, e)
	}
	if e = r.KeyRemove(ctx, repo, key); e != nil {
		t.Fatal(e)
	}
	if e = r.Unlock(ctx, repo); e != nil {
		t.Fatal(e)
	}
	if e = r.Check(ctx, repo, "1/32"); e != nil {
		t.Fatal(e)
	}
	// A missing source produces a real exit 3 and still needs the tagged receipt.
	incomplete, e := r.Backup(ctx, repo, BackupOptions{Paths: []string{data, filepath.Join(dir, "missing")}, AttemptTag: fixtureAttempt}, nil)
	if e != nil || !incomplete.Incomplete || incomplete.ExitCode != 3 || incomplete.UnreadableFiles != 1 {
		t.Fatal(incomplete, e)
	}
	if e = r.Forget(ctx, repo, []string{summary.SnapshotID, incomplete.SnapshotID}); e != nil {
		t.Fatal(e)
	}
	if e = r.Prune(ctx, repo); e != nil {
		t.Fatal(e)
	}
	if e = r.CatBlob(ctx, repo, fixtureID, io.Discard); e == nil {
		t.Fatal("missing blob accepted")
	}
}

// The pinned restic does not describe a file whose name is right but whose
// content is no snapshot, and forget leaves it. A good snapshot, and one behind
// a wrong password, are not taken for it.
//
// Task: TASK-0663 AC-01
func TestPinnedResticUndescribedSnapshot(t *testing.T) {
	bin, err := filepath.Abs("../../../.cache/binaries/restic")
	if path := os.Getenv("HALVO_RESTIC_PATH"); path != "" {
		bin, err = filepath.Abs(path)
	}
	if err != nil {
		t.Fatal(err)
	}
	r, err := New(Config{BinaryPath: bin, Timeout: time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	dir, ctx := t.TempDir(), t.Context()
	repo := Repo{Location: filepath.Join(dir, "repo"), Password: secret.New(fixturePassword)}
	if err := r.Init(ctx, repo); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(dir, "file")
	if err := os.WriteFile(file, []byte("content"), 0o600); err != nil {
		t.Fatal(err)
	}
	good, err := r.Backup(ctx, repo, BackupOptions{Paths: []string{file}, AttemptTag: fixtureAttempt}, nil)
	if err != nil {
		t.Fatal(err)
	}
	garbage := []byte("content that is no snapshot")
	id, err := SnapshotDigest(bytes.NewReader(garbage))
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(repo.Location, "snapshots", id)
	if err := os.WriteFile(path, garbage, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := r.Forget(ctx, repo, []string{id}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("this restic removes it itself: %v", err)
	}
	if got, err := r.Undescribed(ctx, repo, id); !got || err != nil {
		t.Errorf("garbage: %v %v", got, err)
	}
	if got, err := r.Undescribed(ctx, repo, good.SnapshotID); got || err != nil {
		t.Errorf("good snapshot: %v %v", got, err)
	}
	wrong := repo
	wrong.Password = secret.New("wrong-public-password")
	if got, err := r.Undescribed(ctx, wrong, id); got || err == nil {
		t.Errorf("wrong password: %v %v", got, err)
	}
}

// The pinned restic crashes on a snapshot file of less than 16 bytes whose name
// is right, and no backup works beside it. It is named as damaged, no command
// for it leaves a lock, and without the file everything works again.
//
// Task: TASK-0679 AC-01
func TestPinnedResticShortSnapshot(t *testing.T) {
	bin, err := filepath.Abs("../../../.cache/binaries/restic")
	if path := os.Getenv("HALVO_RESTIC_PATH"); path != "" {
		bin, err = filepath.Abs(path)
	}
	if err != nil {
		t.Fatal(err)
	}
	r, err := New(Config{BinaryPath: bin, Timeout: time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	dir, ctx := t.TempDir(), t.Context()
	repo := Repo{Location: filepath.Join(dir, "repo"), Password: secret.New(fixturePassword)}
	if err := r.Init(ctx, repo); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(dir, "file")
	if err := os.WriteFile(file, []byte("content"), 0o600); err != nil {
		t.Fatal(err)
	}
	backup := func() (Summary, error) {
		return r.Backup(ctx, repo, BackupOptions{Paths: []string{file}, AttemptTag: fixtureAttempt}, nil)
	}
	locks := func() int {
		t.Helper()
		entries, err := os.ReadDir(filepath.Join(repo.Location, "locks"))
		if err != nil {
			t.Fatal(err)
		}
		return len(entries)
	}
	if _, err := backup(); err != nil {
		t.Fatal(err)
	}
	for _, content := range []string{"", "fifteen bytes.."} {
		good, err := backup()
		if err != nil {
			t.Fatal(err)
		}
		id, err := SnapshotDigest(strings.NewReader(content))
		if err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(repo.Location, "snapshots", id)
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := r.Prune(ctx, repo); !crashed(err) {
			t.Errorf("prune: %v", err)
		}
		if err := r.Check(ctx, repo, CheckStructure); !crashed(err) {
			t.Errorf("check: %v", err)
		}
		if got, err := r.DamagedSnapshots(ctx, repo); err != nil || !slices.Equal(got, []string{id}) {
			t.Errorf("named %v, %v", got, err)
		}
		if err := r.Forget(ctx, repo, []string{good.SnapshotID, id}); err != nil {
			t.Error(err)
		}
		if _, err := os.Stat(filepath.Join(repo.Location, "snapshots", good.SnapshotID)); !os.IsNotExist(err) {
			t.Errorf("the good snapshot was not forgotten: %v", err)
		}
		if got, err := r.Undescribed(ctx, repo, id); !got || err != nil {
			t.Errorf("undescribed: %v %v", got, err)
		}
		if n := locks(); n != 0 {
			t.Errorf("%d locks left", n)
		}
		if _, err := backup(); !crashed(err) {
			t.Errorf("backup beside it: %v", err)
		}
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
		if _, err := backup(); err != nil {
			t.Errorf("backup after its removal: %v", err)
		}
		if err := r.Unlock(ctx, repo); err != nil {
			t.Fatal(err)
		}
	}
	if err := r.Prune(ctx, repo); err != nil {
		t.Error(err)
	}
	if err := r.Check(ctx, repo, CheckAllData); err != nil {
		t.Error(err)
	}
}
