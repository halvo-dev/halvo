package backups_test

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"
	"google.golang.org/protobuf/types/known/timestamppb"

	apierrors "github.com/halvo/halvo/gen/errors"
	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/backups"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/halvo/halvo/internal/shared/restic"
)

// deletion is the deletion state of a backup, "deleted" once it is gone.
func (w *world) deletion(t *testing.T, backup string) string {
	t.Helper()
	return w.str(t, `SELECT CASE WHEN deleted_at IS NOT NULL THEN 'deleted' ELSE coalesce(deletion_state,'') END FROM backups.backups WHERE id=$1`, backup)
}

// rotate takes one scheduled backup and finishes it at once.
func (w *world) rotate(t *testing.T, snapshot string) (string, error) {
	t.Helper()
	b, err := w.s.Create(t.Context(), w.subj, w.server, backups.CreateInput{}, backups.CreateOptions{Rotate: true, Scheduled: true})
	if err != nil {
		return "", err
	}
	w.exec(t, `UPDATE backups.backups SET state='succeeded',snapshot_id=$2 WHERE id=$1`, b.Id, snapshot)
	w.exec(t, `UPDATE backups.operation_commands SET state='succeeded'`)
	w.endLeases(t)
	return b.Id, nil
}

func (w *world) endLeases(t *testing.T) {
	t.Helper()
	w.exec(t, `UPDATE backups.repository_leases SET state='ended',ended_at=now() WHERE state<>'ended'`)
}

func (w *world) pruneJobs(t *testing.T, repository string) string {
	t.Helper()
	return w.str(t, `SELECT count(*)::text FROM river_job WHERE args->>'operation'='prune' AND args->>'repository_id'=$1`, repository)
}

// readyDisk is a gateway repository whose snapshot files are in the returned
// folder.
func (w *world) readyDisk(t *testing.T) (repository, dir string) {
	t.Helper()
	r := w.repository(t)
	w.exec(t, `UPDATE backups.repositories SET state='ready',credential_ready=true WHERE id=$1`, r.ID)
	dir = filepath.Join(w.root, r.ID, "snapshots")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	return r.ID, dir
}

func writeSnapshot(t *testing.T, dir, id, content string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, id), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

// The storage cannot read the snapshot of the oldest backup. Its rotation fails,
// the backup stays and shows that, and the next scheduled backups rotate the
// others. The limit still holds without it, and once the file is readable again
// the rotation is completed.
//
// Task: TASK-0663 AC-01
func TestRotationPassesOverASnapshotThatStays(t *testing.T) {
	for _, limit := range []int{1, 2} {
		t.Run(strings.Repeat("i", limit), func(t *testing.T) {
			w := opsWorld(t, limit)
			repository, dir := w.readyDisk(t)
			snapshots := []string{taggedSnapshot, digestSnapshot}[:limit]
			writeSnapshot(t, dir, taggedSnapshot, "damaged")
			old := w.oldBackups(t, repository, snapshots...)
			w.exec(t, `UPDATE backups.backups SET created_at=created_at-interval '1 day' WHERE id=$1`, old[0])
			fault := true
			w.s.Runner = &diskRunner{runner: w.runner, root: dir}
			w.s.Backend = &faultyBackend{held: func() bool { return true }, digest: func(_ int, d string) (string, error) {
				if fault {
					return "", errors.New("bad sector")
				}
				return d, nil
			}}

			all := slices.Clone(old)
			for day, snapshot := range []string{untaggedSnapshot, attemptSnapshot, strings.Repeat("9", 64)} {
				w.p.Clock.Advance(24 * time.Hour)
				next, err := w.rotate(t, snapshot)
				if err != nil {
					t.Fatalf("day %d: %v", day, err)
				}
				if victim := all[day]; w.deletion(t, victim) != "pending" {
					t.Fatalf("day %d: the rotation left %q", day, w.deletion(t, victim))
				}
				// The rotation holds the slot until its deletion has ended.
				if _, err := w.rotate(t, digestTree); problem.CodeOf(err) != apierrors.BackupLimitReached {
					t.Fatalf("day %d: another one during the deletion: %v", day, err)
				}
				for i, id := range all {
					err := w.s.ForgetBackup(t.Context(), id)
					if (err != nil) != (i == 0) {
						t.Fatalf("day %d: forget %d: %v", day, i, err)
					}
				}
				all = append(all, next)
			}
			if got := w.deletion(t, old[0]); got != "failed" {
				t.Errorf("the damaged backup is %q", got)
			}
			if got := w.str(t, `SELECT count(*)::text FROM backups.backups WHERE deleted_at IS NULL AND deletion_state IS NULL`); got != "12"[limit-1:limit] {
				t.Errorf("%s good backups with a limit of %d", got, limit)
			}
			// Asking for the deletion again does not take the slot back.
			if err := w.s.Delete(t.Context(), w.subj, w.server, old[0], false); err != nil {
				t.Fatal(err)
			}
			w.exec(t, `UPDATE backups.backups SET locked=true WHERE deletion_state IS NULL`)
			if _, err := w.rotate(t, digestTree); problem.CodeOf(err) != apierrors.BackupLimitReached {
				t.Errorf("the limit without the damaged one: %v", err)
			}
			w.exec(t, `UPDATE backups.backups SET locked=false`)
			if _, err := w.rotate(t, digestTree); err != nil {
				t.Errorf("after a second request to delete it: %v", err)
			}

			fault = false
			if err := w.s.ForgetBackup(t.Context(), old[0]); err != nil || w.deletion(t, old[0]) != "deleted" {
				t.Errorf("readable again: %v, %q", err, w.deletion(t, old[0]))
			}
		})
	}
}

// A fault of the repository is not one of the snapshot: the rotation keeps its
// slot, also when the repository stops answering while the file is examined.
// When the job has no attempt left, the deletion has failed for good.
//
// Task: TASK-0663 AC-01
func TestRotationKeepsItsSlotWhileTheRepositoryIsAway(t *testing.T) {
	for _, tc := range []struct {
		name string
		fail func(w *world, dir string)
	}{
		{"forget fails", func(w *world, _ string) {
			w.s.Runner = &failingForgetRunner{runner: w.runner, fail: true}
		}},
		{"gone during the read", func(w *world, dir string) {
			run := &diskRunner{runner: w.runner, root: dir}
			w.s.Runner = run
			w.s.Backend = &faultyBackend{held: func() bool { return true }, digest: func(int, string) (string, error) {
				run.root = dir + "-away"
				return "", errors.New("unreachable")
			}}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := opsWorld(t, 1)
			repository, dir := w.readyDisk(t)
			writeSnapshot(t, dir, taggedSnapshot, "damaged")
			old := w.oldBackups(t, repository, taggedSnapshot)[0]
			if _, err := w.rotate(t, untaggedSnapshot); err != nil {
				t.Fatal(err)
			}
			worker := &backups.Worker{Service: w.s}
			for attempt, want := range map[int]string{24: "pending", 25: "failed"} {
				w.exec(t, `UPDATE backups.backups SET deletion_state='pending' WHERE id=$1`, old)
				tc.fail(w, dir)
				job := &river.Job[backups.JobArgs]{JobRow: &rivertype.JobRow{Attempt: attempt, MaxAttempts: 25}, Args: backups.JobArgs{Operation: "forget_backup", CommandID: old}}
				if err := worker.Work(t.Context(), job); err == nil {
					t.Fatal("the forget worked")
				}
				if got := w.deletion(t, old); got != want {
					t.Errorf("after attempt %d the deletion is %q, want %q", attempt, got, want)
				}
				if _, err := w.s.Create(t.Context(), w.subj, w.server, backups.CreateInput{}, backups.CreateOptions{Rotate: true}); want == "pending" && problem.CodeOf(err) != apierrors.BackupLimitReached {
					t.Errorf("the rotation gave up its slot: %v", err)
				}
			}
		})
	}
}

// answerNode ends the pending command of an operation on a node's repository.
func (w *world) answerNode(t *testing.T, repository, operation string, outcome daemonv1.CommandOutcome, list *daemonv1.SnapshotList) {
	t.Helper()
	res := &daemonv1.CommandResult{Outcome: outcome, Snapshots: list,
		CommandId: w.str(t, `SELECT command_id FROM backups.management_commands WHERE repository_id=$1 AND operation=$2 AND state='pending'`, repository, operation)}
	if found, err := w.applyListing(t, w.node, 1, res); !found || err != nil {
		t.Fatal(found, err)
	}
	if outcome == refused {
		w.p.Clock.Advance(time.Minute) // past the backoff
	}
}

const (
	refused = daemonv1.CommandOutcome_COMMAND_OUTCOME_FAILED
	done    = daemonv1.CommandOutcome_COMMAND_OUTCOME_SUCCEEDED
)

// nodeBackups is a ready node-local repository with one backup per snapshot.
func (w *world) nodeBackups(t *testing.T, snapshots ...string) (string, []string) {
	t.Helper()
	r := nodeRepository(t, w)
	w.exec(t, `UPDATE backups.repositories SET state='ready' WHERE id=$1`, r.ID)
	return r.ID, w.oldBackups(t, r.ID, snapshots...)
}

// A node that keeps refusing to forget one snapshot does not hold the scheduled
// backups either: the deletion has failed once the panel gives up asking.
//
// Task: TASK-0663 AC-01
func TestRotationPassesOverARefusalOfTheNode(t *testing.T) {
	w := opsWorld(t, 1)
	repository, old := w.nodeBackups(t, taggedSnapshot)
	next, err := w.rotate(t, untaggedSnapshot)
	if err != nil {
		t.Fatal(err)
	}
	for range 3 {
		if err := w.s.ForgetBackup(t.Context(), old[0]); err == nil || w.deletion(t, old[0]) != "pending" {
			t.Fatalf("while the node is asked: %v, %q", err, w.deletion(t, old[0]))
		}
		w.answerNode(t, repository, "forget", refused, nil)
	}
	if err := w.s.ForgetBackup(t.Context(), old[0]); err == nil || w.deletion(t, old[0]) != "failed" {
		t.Fatalf("after three refusals: %v, %q", err, w.deletion(t, old[0]))
	}
	if _, err := w.rotate(t, attemptSnapshot); err != nil || w.deletion(t, next) != "pending" {
		t.Errorf("the next rotation: %v, %q", err, w.deletion(t, next))
	}
}

// The deletion of a whole node-local repository goes on after a snapshot that the
// node cannot forget: the node removes that file with the others.
//
// Task: TASK-0663 AC-01
func TestNodeRepositoryDeletionGoesOnAfterARefusedForget(t *testing.T) {
	w := opsWorld(t, 5)
	repository, old := w.nodeBackups(t, taggedSnapshot, untaggedSnapshot)
	w.exec(t, `UPDATE backups.repositories SET server_id=NULL,delete_requested=true WHERE id=$1`, repository)
	w.exec(t, `UPDATE backups.backups SET server_id=NULL WHERE repository_id=$1`, repository)
	stays := w.str(t, `SELECT snapshot_id FROM backups.backups WHERE id=$1`, min(old[0], old[1]))
	step := func(operation string, outcome daemonv1.CommandOutcome, list *daemonv1.SnapshotList) {
		t.Helper()
		if err := w.s.DeleteRepository(t.Context(), repository); err == nil {
			t.Fatal("finished before the node's", operation)
		}
		w.answerNode(t, repository, operation, outcome, list)
	}
	for range 3 {
		step("forget", refused, nil)
	}
	step("forget", done, nil)
	step("snapshots", done, &daemonv1.SnapshotList{Snapshots: []*daemonv1.SnapshotInfo{{Id: stays}}})
	step("delete", done, nil)
	if err := w.s.DeleteRepository(t.Context(), repository); err != nil {
		t.Fatal(err)
	}
	if n := w.str(t, `SELECT count(*)::text FROM backups.repositories WHERE id=$1`, repository); n != "0" {
		t.Error("the repository is still there")
	}
}

// page is one page of a node's answer to the current scan.
func (w *world) page(t *testing.T, repository, run string, list *daemonv1.SnapshotList) {
	t.Helper()
	if err := w.scan(t, repository, run); err == nil {
		t.Fatal("the scan finished without the node")
	}
	w.answerNode(t, repository, "snapshots", done, list)
	if err := w.scan(t, repository, run); (err == nil) == list.Truncated {
		t.Fatal(err)
	}
}

// The mark of a node-local repository ends with a complete listing without a
// damaged snapshot, and with nothing less: not with the last page alone, and not
// when the mark has another reason.
//
// Task: TASK-0663 AC-02
func TestNodeMarkEndsWithACleanListing(t *testing.T) {
	w := opsWorld(t, 5)
	repository, _ := w.nodeBackups(t, digestSnapshot)
	at := timestamppb.New(w.p.Clock.Now())
	damaged, good := &daemonv1.SnapshotInfo{Id: untaggedSnapshot}, &daemonv1.SnapshotInfo{Id: digestSnapshot, Time: at, TreeId: digestTree}
	more := func(next string, reset bool, infos ...*daemonv1.SnapshotInfo) *daemonv1.SnapshotList {
		return &daemonv1.SnapshotList{Snapshots: infos, Truncated: next != "", NextCursor: next, CursorReset: reset}
	}
	for i, step := range []struct {
		list *daemonv1.SnapshotList
		want string
	}{
		{more("", false, damaged, good), "snapshot_damaged"},
		{more("a", false, damaged), "snapshot_damaged"},
		{more("", false, good), "snapshot_damaged"}, // the damaged one was on the page before
		{more("b", false, good), "snapshot_damaged"},
		{more("", false, good), ""},
		{more("c", false, damaged), "snapshot_damaged"},
		{more("", true, good), ""}, // the node began again: this page is everything
	} {
		w.page(t, repository, "run", step.list)
		w.exec(t, `UPDATE backups.management_commands SET effect=effect||'/'||command_id WHERE operation='snapshots'`)
		if got := w.refusal(t, repository); got != step.want {
			t.Fatalf("page %d: the repository is %q, want %q", i, got, step.want)
		}
	}
	w.exec(t, `UPDATE backups.repositories SET integrity_refused_at=now(),integrity_refusal='snapshot_missing' WHERE id=$1`, repository)
	w.page(t, repository, "other", more("", false, good))
	if got := w.refusal(t, repository); got != "snapshot_missing" {
		t.Errorf("a clean listing changed another reason to %q", got)
	}
}

// Nothing but a prune frees the space of a deleted suspicious snapshot, and on a
// node-local repository the mark waits for it too. A suspicious path needs none.
//
// Task: TASK-0663 AC-02
func TestDeletedSuspiciousSnapshotQueuesAPrune(t *testing.T) {
	const add = `INSERT INTO backups.suspicious_snapshots(repository_id,snapshot_id,time,tags,first_seen_at) VALUES($1,$2,now(),'{}',now())`
	review := func(t *testing.T, w *world, table string) int64 {
		t.Helper()
		var id int64
		if err := w.p.Pool.QueryRow(t.Context(), `SELECT id FROM backups.`+table).Scan(&id); err != nil {
			t.Fatal(err)
		}
		if err := w.s.ReviewSuspicious(t.Context(), w.subj, id, "delete"); err != nil {
			t.Fatal(err)
		}
		return id
	}
	t.Run("gateway", func(t *testing.T) {
		w := opsWorld(t, 5)
		repository, dir := w.readyDisk(t)
		w.s.Runner = &diskRunner{runner: w.runner, root: dir}
		writeSnapshot(t, dir, taggedSnapshot, "damaged")
		w.exec(t, add, repository, taggedSnapshot)
		if err := w.s.Work(t.Context(), backups.JobArgs{Operation: "suspicious_delete", RepositoryID: repository, SuspiciousID: review(t, w, "suspicious_snapshots")}); err != nil || w.pruneJobs(t, repository) != "1" {
			t.Fatalf("%v, %s prunes", err, w.pruneJobs(t, repository))
		}
	})
	t.Run("path", func(t *testing.T) {
		w := opsWorld(t, 5)
		repository, dir := w.readyDisk(t)
		writeSnapshot(t, filepath.Dir(dir), "planted", "x")
		w.exec(t, `INSERT INTO backups.suspicious_paths(repository_id,path,bytes,first_seen_at) VALUES($1,'planted',1,now())`, repository)
		if err := w.s.Work(t.Context(), backups.JobArgs{Operation: "suspicious_delete", RepositoryID: repository, SuspiciousID: review(t, w, "suspicious_paths")}); err != nil || w.pruneJobs(t, repository) != "0" {
			t.Fatalf("%v, %s prunes", err, w.pruneJobs(t, repository))
		}
	})
	t.Run("node", func(t *testing.T) {
		w := opsWorld(t, 5)
		repository, _ := w.nodeBackups(t)
		w.exec(t, add, repository, taggedSnapshot)
		job := backups.JobArgs{Operation: "suspicious_delete", RepositoryID: repository, SuspiciousID: review(t, w, "suspicious_snapshots"), RunID: "run"}
		if err := w.s.Work(t.Context(), job); err == nil || w.pruneJobs(t, repository) != "0" {
			t.Fatalf("before the node's answer: %v, %s prunes", err, w.pruneJobs(t, repository))
		}
		w.answerNode(t, repository, "forget", done, nil)
		if err := w.s.Work(t.Context(), job); err != nil || w.pruneJobs(t, repository) != "1" {
			t.Fatalf("%v, %s prunes", err, w.pruneJobs(t, repository))
		}
	})
}

// A backup was deleted while the file of its damaged snapshot stayed, and a
// restore keeps the row. The snapshot is evidence that can be deleted; a readable
// one, and one whose backup is not deleted, is not.
//
// Task: TASK-0663 AC-01
func TestDamagedSnapshotOfADeletedBackupIsEvidence(t *testing.T) {
	const evidence = "|none|0001-01-01T00:00:00Z"
	late := strings.Repeat("9", 64)
	prepare := func(t *testing.T, w *world, repository string) []string {
		t.Helper()
		b := w.oldBackups(t, repository, taggedSnapshot, untaggedSnapshot, attemptSnapshot, late)
		for _, id := range b[:2] {
			w.exec(t, `INSERT INTO backups.restores(id,backup_id,server_id,mode,state,created_at) VALUES($1,$2,$3,'merge','succeeded',$4)`, ids.New(ids.Restore), id, w.server, w.p.Clock.Now())
			w.exec(t, `UPDATE backups.backups SET deleted_at=$2 WHERE id=$1`, id, w.p.Clock.Now())
		}
		w.p.Clock.Advance(365 * 24 * time.Hour)
		if err := w.s.SweepOperations(t.Context()); err != nil {
			t.Fatal(err)
		}
		return b
	}
	t.Run("gateway", func(t *testing.T) {
		w := opsWorld(t, 5)
		repository, broken := w.threeSnapshots(t)
		prepare(t, w, repository)
		broken.cat[taggedSnapshot], broken.cat[attemptSnapshot] = restic.ErrSnapshot, restic.ErrSnapshot
		if err := w.s.ScanSnapshots(t.Context(), repository); err != nil {
			t.Fatal(err)
		}
		w.wantEvidence(t, repository, map[string]string{taggedSnapshot: evidence})
	})
	t.Run("node", func(t *testing.T) {
		w := opsWorld(t, 5)
		repository, _ := w.nodeBackups(t)
		b := prepare(t, w, repository)
		if err := w.scan(t, repository, "run"); err == nil {
			t.Fatal("the scan finished without the node")
		}
		// Deleted while the node was listing.
		w.p.Clock.Advance(time.Second)
		w.exec(t, `UPDATE backups.backups SET deleted_at=$2 WHERE id=$1`, b[3], w.p.Clock.Now())
		w.answerNode(t, repository, "snapshots", done, &daemonv1.SnapshotList{Snapshots: []*daemonv1.SnapshotInfo{
			{Id: taggedSnapshot}, {Id: untaggedSnapshot, Time: timestamppb.New(w.p.Clock.Now()), TreeId: digestTree}, {Id: attemptSnapshot}, {Id: late},
		}})
		if err := w.scan(t, repository, "run"); err != nil {
			t.Fatal(err)
		}
		w.wantEvidence(t, repository, map[string]string{taggedSnapshot: evidence})
	})
}

// The node sends a readable snapshot without its tags when there are too many or
// too long ones. It is evidence with its time, and the repository is fine.
//
// Task: TASK-0663 AC-03
func TestNodeListingWithoutTagsIsNotDamaged(t *testing.T) {
	w := opsWorld(t, 5)
	repository, _ := w.nodeBackups(t)
	at := w.p.Clock.Now()
	log := w.captureLog(t)
	w.page(t, repository, "run", &daemonv1.SnapshotList{Snapshots: []*daemonv1.SnapshotInfo{{Id: taggedSnapshot, Time: timestamppb.New(at), TreeId: digestTree}}})
	w.wantEvidence(t, repository, map[string]string{taggedSnapshot: "|none|" + at.UTC().Format(time.RFC3339)})
	if got := w.refusal(t, repository); got != "" || strings.Contains(log.String(), "damaged") {
		t.Errorf("the repository is %q, logged %s", got, log)
	}
}

// A deletion whose repository is taken by something else has not failed, not
// even at its last attempt: the job waits, and the rotation keeps its slot.
//
// Task: TASK-0663 AC-01
// Task: TASK-0669 AC-03
func TestRotationWaitsForATakenRepository(t *testing.T) {
	w := opsWorld(t, 1)
	repository, dir := w.readyDisk(t)
	writeSnapshot(t, dir, taggedSnapshot, "good")
	old := w.oldBackups(t, repository, taggedSnapshot)[0]
	if _, err := w.rotate(t, untaggedSnapshot); err != nil {
		t.Fatal(err)
	}
	if err := w.holdRepositoryLease(t.Context(), repository); err != nil {
		t.Fatal(err)
	}
	job := &river.Job[backups.JobArgs]{JobRow: &rivertype.JobRow{Attempt: 25, MaxAttempts: 25, Metadata: []byte(`{}`)}, Args: backups.JobArgs{Operation: "forget_backup", CommandID: old}}
	var snooze *river.JobSnoozeError
	if err := (&backups.Worker{Service: w.s}).Work(t.Context(), job); !errors.As(err, &snooze) {
		t.Errorf("the forget of a taken repository: %v", err)
	}
	if got := w.deletion(t, old); got != "pending" {
		t.Errorf("the deletion is %q", got)
	}
}
