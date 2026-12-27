package backups_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"google.golang.org/protobuf/types/known/timestamppb"

	apierrors "github.com/halvo/halvo/gen/errors"
	openapi "github.com/halvo/halvo/gen/openapi"
	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/backups"
	"github.com/halvo/halvo/internal/shared/restic"
)

// diskRunner lists the snapshot files of the repository, as restic does, and
// its Forget skips every snapshot, as restic does with one it cannot read.
type diskRunner struct {
	*runner
	root    string
	forgets int
	cat     error
}

func (r *diskRunner) CatSnapshot(_ context.Context, _ backups.Repo, id string) (backups.Snapshot, error) {
	return backups.Snapshot{ID: id}, r.cat
}

func (r *diskRunner) Forget(context.Context, backups.Repo, []string) error { r.forgets++; return nil }

func (r *diskRunner) ListSnapshotIDs(_ context.Context, _ backups.Repo, fn func(string) error) error {
	entries, err := os.ReadDir(r.root)
	if err != nil {
		return err
	}
	for _, e := range entries {
		if err := fn(e.Name()); err != nil {
			return err
		}
	}
	return nil
}

// faultyBackend changes what the storage answers, and records who holds the
// repository while a snapshot file is read and removed.
type faultyBackend struct {
	backups.DiskBackend
	digest  func(read int, digest string) (string, error)
	remove  func() (skip bool, err error)
	held    func() bool
	reads   int
	removes int
	free    int
}

func (b *faultyBackend) SnapshotDigest(ctx context.Context, t backups.Target, r backups.Repository, id string) (string, error) {
	if b.reads++; !b.held() {
		b.free++
	}
	d, err := b.DiskBackend.SnapshotDigest(ctx, t, r, id)
	if b.digest != nil && err == nil {
		return b.digest(b.reads, d)
	}
	return d, err
}

func (b *faultyBackend) DeletePath(ctx context.Context, t backups.Target, r backups.Repository, name string) error {
	if b.removes++; !b.held() {
		b.free++
	}
	if b.remove != nil {
		if skip, err := b.remove(); skip || err != nil {
			return err
		}
	}
	return b.DiskBackend.DeletePath(ctx, t, r, name)
}

// Deleting a backup, or a suspicious snapshot, also removes a damaged file that
// restic forget left behind, under the lease of the forget, and one whose content
// matches its name although restic cannot read it. A snapshot that is not proven
// to be damaged stays, and so does one that the storage does not let go: then the
// deletion fails and the backup does not count as deleted.
//
// Task: TASK-0663 AC-01
func TestDeletingADamagedSnapshot(t *testing.T) {
	intact, err := restic.SnapshotDigest(strings.NewReader("content"))
	if err != nil {
		t.Fatal(err)
	}
	damaged, neighbor := strings.Repeat("c", 64), strings.Repeat("d", 64)
	fault := errors.New("storage fault")
	for _, tc := range []struct {
		name, id        string
		cat             error
		digest          func(int, string) (string, error)
		remove          func() (bool, error)
		reads, removals int
		deleted         bool
	}{
		{name: "damaged", id: damaged, reads: 2, removals: 1, deleted: true},
		{name: "second read good", id: damaged, digest: func(n int, d string) (string, error) {
			if n%2 == 0 {
				return damaged, nil
			}
			return d, nil
		}, reads: 2},
		{name: "read fails", id: damaged, digest: func(int, string) (string, error) { return "", fault }, reads: 1},
		{name: "intact", id: intact, reads: 2},
		{name: "intact but no snapshot", id: intact, cat: restic.ErrSnapshot, reads: 2, removals: 1, deleted: true},
		{name: "intact and the repository fails", id: intact, cat: fault, reads: 2},
		{name: "removal refused", id: damaged, remove: func() (bool, error) { return false, fault }, reads: 2, removals: 1},
		{name: "removal without effect", id: damaged, remove: func() (bool, error) { return true, nil }, reads: 2, removals: 1},
	} {
		for _, way := range []string{"backup", "suspicious"} {
			t.Run(tc.name+"/"+way, func(t *testing.T) {
				w := opsWorld(t, 5)
				b := w.createBackup(t, false)
				cmd := w.deliverBackup(t, b)
				w.succeedBackup(t, b, cmd, false)
				repository := cmd.GetBackupServer().Repository.RepositoryId
				dir := filepath.Join(w.root, repository, "snapshots")
				if err := os.MkdirAll(dir, 0o700); err != nil {
					t.Fatal(err)
				}
				for _, id := range []string{tc.id, neighbor} {
					if err := os.WriteFile(filepath.Join(dir, id), []byte("content"), 0o600); err != nil {
						t.Fatal(err)
					}
				}
				run := &diskRunner{runner: w.runner, root: dir, cat: tc.cat}
				back := &faultyBackend{digest: tc.digest, remove: tc.remove, held: func() bool {
					var held bool
					if err := w.p.Pool.QueryRow(t.Context(), `SELECT EXISTS(SELECT 1 FROM backups.repositories r JOIN backups.repository_leases l ON l.id=r.exclusive_op WHERE r.id=$1 AND l.kind='exclusive' AND l.state<>'ended')`, repository).Scan(&held); err != nil {
						t.Error(err)
					}
					return held
				}}
				w.s.Runner, w.s.Backend = run, back
				log := w.captureLog(t)

				var got error
				if way == "backup" {
					w.exec(t, `UPDATE backups.backups SET snapshot_id=$2 WHERE id=$1`, b.Id, tc.id)
					if err := w.s.Delete(t.Context(), w.subj, w.server, b.Id, false); err != nil {
						t.Fatal(err)
					}
					got = w.s.ForgetBackup(t.Context(), b.Id)
					var gone bool
					if err := w.p.Pool.QueryRow(t.Context(), `SELECT deleted_at IS NOT NULL FROM backups.backups WHERE id=$1`, b.Id).Scan(&gone); err != nil {
						t.Fatal(err)
					}
					if gone != tc.deleted {
						t.Errorf("the backup counts as deleted: %v", gone)
					}
				} else {
					w.exec(t, `INSERT INTO backups.suspicious_snapshots(repository_id,snapshot_id,time,tags,first_seen_at) VALUES($1,$2,$3,'{}',$3)`, repository, tc.id, w.p.Clock.Now())
					list, err := w.s.ListSuspicious(t.Context(), w.subj, openapi.ListSuspiciousBackupsParams{})
					if err != nil || len(list.Data) != 1 {
						t.Fatal(list, err)
					}
					if err := w.s.ReviewSuspicious(t.Context(), w.subj, list.Data[0].Id, "delete"); err != nil {
						t.Fatal(err)
					}
					got = w.s.Work(t.Context(), backups.JobArgs{Operation: "suspicious_delete", RepositoryID: repository, SuspiciousID: list.Data[0].Id})
				}
				if (got == nil) != tc.deleted {
					t.Errorf("deletion: %v", got)
				}
				if _, err := os.Stat(filepath.Join(dir, tc.id)); os.IsNotExist(err) != tc.deleted {
					t.Errorf("file: %v", err)
				}
				if _, err := os.Stat(filepath.Join(dir, neighbor)); err != nil {
					t.Errorf("a snapshot nobody asked to delete: %v", err)
				}
				if run.forgets != 1 || back.reads != tc.reads || back.removes != tc.removals || back.free != 0 {
					t.Errorf("%d forgets, %d reads, %d removals, %d of them without the lease", run.forgets, back.reads, back.removes, back.free)
				}
				if logged := strings.Contains(log.String(), "Removed a damaged backup snapshot") && strings.Contains(log.String(), tc.id); logged != tc.deleted {
					t.Errorf("logged %s", log)
				}
			})
		}
	}
}

// refusal is why the repository is flagged, empty when it is not.
func (w *world) refusal(t *testing.T, repository string) (reason string) {
	t.Helper()
	if err := w.p.Pool.QueryRow(t.Context(), `SELECT coalesce(integrity_refusal,'') FROM backups.repositories WHERE id=$1`, repository).Scan(&reason); err != nil {
		t.Fatal(err)
	}
	return reason
}

// The log and the state after a refused prune tell a damaged snapshot, with the
// backup it belongs to, from every other failure of the check.
//
// Task: TASK-0663 AC-02
func TestRefusedPruneNamesADamagedSnapshot(t *testing.T) {
	w := opsWorld(t, 5)
	b := w.createBackup(t, false)
	cmd := w.deliverBackup(t, b)
	w.succeedBackup(t, b, cmd, false)
	repository := cmd.GetBackupServer().Repository.RepositoryId
	// The size of the repository is measured after a prune that works.
	if err := os.MkdirAll(filepath.Join(w.root, repository), 0o700); err != nil {
		t.Fatal(err)
	}
	w.exec(t, `UPDATE backups.backups SET snapshot_id=$2 WHERE id=$1`, b.Id, taggedSnapshot)
	w.runner.snapshots[taggedSnapshot] = backups.Snapshot{ID: taggedSnapshot, Tree: digestTree, Time: w.p.Clock.Now()}
	prune := func(damaged ...string) string {
		t.Helper()
		log := w.captureLog(t)
		w.runner.damaged = damaged
		if err := w.s.Work(t.Context(), backups.JobArgs{Operation: "prune", RepositoryID: repository}); err != nil {
			t.Fatal(err)
		}
		return log.String()
	}
	state := func(want string) {
		t.Helper()
		if got := w.refusal(t, repository); got != want {
			t.Errorf("the repository is %q, want %q", got, want)
		}
	}
	w.runner.checkErr = map[string]error{restic.CheckStructure: &restic.Error{Code: apierrors.BackupFailed, ExitCode: 1}}
	const line = `"code":"snapshot_damaged"`
	// The error that names the snapshot, and the refusal.
	if got := prune(taggedSnapshot); strings.Count(got, line) != 2 || !strings.Contains(got, `"snapshot_ids":["`+taggedSnapshot+`"],"backup_ids":["`+b.Id+`"]`) {
		t.Errorf("logged %s", got)
	}
	state("snapshot_damaged")
	if got := prune(); strings.Contains(got, line) || !strings.Contains(got, `"code":"check_failed"`) {
		t.Errorf("another failure logged %s", got)
	}
	state("check_failed")
	w.runner.checkErr = nil
	if got := prune(taggedSnapshot); strings.Contains(got, line) || w.runner.prunes != 1 {
		t.Errorf("a prune that works logged %s", got)
	}
	state("")
}

// The listing of a node-local repository with a damaged snapshot is stored as a
// whole, the log names the damaged one, and the repository is flagged until a
// prune works.
//
// Task: TASK-0663 AC-02, AC-03
func TestNodeListingWithADamagedSnapshot(t *testing.T) {
	w := opsWorld(t, 5)
	r := nodeRepository(t, w)
	w.oldBackups(t, r.ID, digestSnapshot)
	if err := w.scan(t, r.ID, "run"); err == nil {
		t.Fatal("the scan finished without the node")
	}
	res := w.nodeListing(t, r.ID, nil)
	at := timestamppb.New(w.p.Clock.Now())
	res.Snapshots.Snapshots = []*daemonv1.SnapshotInfo{
		{Id: taggedSnapshot, Time: at, TreeId: digestTree}, {Id: untaggedSnapshot}, {Id: digestSnapshot}, {Id: attemptSnapshot, Time: at, TreeId: digestTree},
	}
	if found, err := w.applyListing(t, w.node, 1, res); !found || err != nil {
		t.Fatal(found, err)
	}
	log := w.captureLog(t)
	if err := w.scan(t, r.ID, "run"); err != nil {
		t.Fatal(err)
	}
	good := "|none|" + w.p.Clock.Now().UTC().Format(time.RFC3339)
	w.wantEvidence(t, r.ID, map[string]string{taggedSnapshot: good, untaggedSnapshot: "|none|0001-01-01T00:00:00Z", attemptSnapshot: good})
	got := log.String()
	if strings.Count(got, `"code":"snapshot_damaged"`) != 1 || !strings.Contains(got, `"snapshot_ids":["`+untaggedSnapshot+`","`+digestSnapshot+`"]`) || slices.Contains(strings.Split(got, `"`), taggedSnapshot) {
		t.Errorf("logged %s", got)
	}
	if got := w.refusal(t, r.ID); got != "snapshot_damaged" {
		t.Errorf("the repository is %q", got)
	}

	sender := &operationSender{}
	w.s.Sender = sender
	prune := backups.JobArgs{Operation: "prune", RepositoryID: r.ID, RunID: "after"}
	for _, state := range []string{"snapshot_damaged", ""} {
		if err := w.s.Work(t.Context(), prune); (err == nil) != (state == "") {
			t.Fatal(err)
		}
		if got := w.refusal(t, r.ID); got != state {
			t.Errorf("the repository is %q, want %q", got, state)
		}
		w.exec(t, `UPDATE backups.management_commands SET state='succeeded',result='' WHERE repository_id=$1 AND operation='prune'`, r.ID)
	}
}
