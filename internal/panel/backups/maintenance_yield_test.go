package backups_test

import (
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/riverqueue/river"

	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/internal/panel/backups"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/shared/ids"
)

// restoreWorld has a backup in an initialized gateway repository, and its node
// takes commands.
func restoreWorld(t *testing.T) (w *world, repo, backup string) {
	t.Helper()
	w, repo, backup = jobWorld(t)
	w.exec(t, `UPDATE backups.repositories SET credential_ready=true WHERE id=$1`, repo)
	w.s.Sender = &operationSender{}
	return w, repo, backup
}

func (w *world) restore(t *testing.T, backup string) string {
	t.Helper()
	r, err := w.s.Restore(t.Context(), w.subj, w.server, backup, "merge", false)
	if err != nil {
		t.Fatalf("restore: %v", err)
	}
	return r.Id
}

func (w *world) restoreState(t *testing.T, id string) string {
	t.Helper()
	return w.str(t, `SELECT state||' '||coalesce(error_code,'-')||' '||coalesce(phase_reached,'-') FROM backups.restores WHERE id=$1`, id)
}

// The lease of a restore comes with its command, after its admission. A check,
// a sample or a prune that started in between made the restore fail with
// backup_repository_busy; they now come back later. An operation that expired
// without a command holds nothing up.
//
// Task: TASK-0669 AC-01
func TestMaintenanceYieldsToAnAdmittedRestore(t *testing.T) {
	w, repo, backup := restoreWorld(t)
	worker := &backups.Worker{Service: w.s}
	runs := func(when string, wanted bool) {
		t.Helper()
		for _, op := range []string{"check", "sample", "prune"} {
			err := worker.Work(t.Context(), &river.Job[backups.JobArgs]{Args: backups.JobArgs{Operation: op, RepositoryID: repo}})
			var snooze *river.JobSnoozeError
			if wanted && err != nil || !wanted && (!errors.As(err, &snooze) || snooze.Duration > 30*time.Second) {
				t.Errorf("%s %s: %v", op, when, err)
			}
		}
	}

	restore := w.restore(t, backup)
	runs("before the restore has its lease", false)
	delivered := w.s.DeliverOperation(t.Context(), operationID(t, w, restore))
	if got := w.str(t, `SELECT coalesce(max(l.kind),'none') FROM backups.operation_commands c JOIN backups.repository_leases l ON l.id=c.lease_id WHERE c.operation_id=$1`, restore); got != "restore" {
		t.Fatalf("lease of the restore: %s, %s, %v", got, w.restoreState(t, restore), delivered)
	}
	w.finishRestore(t, restore, "succeeded", "", "done")
	runs("after the restore", true)

	restore = w.restore(t, backup)
	runs("before the restore expires", false)
	expires := w.str(t, `SELECT ceil(extract(epoch FROM expires_at-$2))::text FROM backups.operation_commands WHERE operation_id=$1`, restore, w.p.Clock.Now())
	wait, err := time.ParseDuration(expires + "s")
	if err != nil {
		t.Fatal(err)
	}
	w.p.Clock.Advance(wait)
	if got := w.str(t, `SELECT state FROM backups.operation_commands WHERE operation_id=$1`, restore); got != "pending" {
		t.Fatalf("the expired operation is %s", got)
	}
	runs("beside an expired operation", true)
}

// finishRestore ends a restore and its lease.
func (w *world) finishRestore(t *testing.T, restore, state, code, phase string) {
	t.Helper()
	w.exec(t, `UPDATE backups.restores SET state=$2,error_code=nullif($3,''),phase_reached=nullif($4,'') WHERE id=$1`, restore, state, code, phase)
	w.exec(t, `UPDATE backups.operation_commands SET state=$2 WHERE operation_id=$1`, restore, state)
	w.exec(t, `UPDATE backups.repository_leases SET state='ended',ended_at=now() WHERE ended_at IS NULL`)
	w.exec(t, `UPDATE servers.servers SET restore_state=NULL,restore_id=NULL WHERE id=$1`, w.server)
}

// loseRestore lets a restore lose its repository to exclusive work before it
// has a lease.
func (w *world) loseRestore(t *testing.T, repo, backup string) {
	t.Helper()
	restore := w.restore(t, backup)
	if err := db.InTx(t.Context(), w.p.Pool, func(tx pgx.Tx) error {
		_, err := w.s.AcquireLeaseTx(t.Context(), tx, backups.Lease{RepositoryID: repo, NodeID: w.node, Epoch: 1, Kind: "exclusive", AttemptID: ids.New(ids.Command), Duration: time.Hour, CommandExpiresAt: w.p.Clock.Now()})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := w.s.DeliverOperation(t.Context(), operationID(t, w, restore)); err != nil {
		t.Fatal(err)
	}
	if got := w.restoreState(t, restore); got != "failed backup_repository_busy -" {
		t.Fatalf("the restore is %s", got)
	}
	w.exec(t, `UPDATE backups.repository_leases SET state='ended',ended_at=now() WHERE ended_at IS NULL`)
}

func (w *world) wantRestoreLimit(t *testing.T, backup string) {
	t.Helper()
	if _, err := w.s.Restore(t.Context(), w.subj, w.server, backup, "merge", false); problem.CodeOf(err) != apierrors.RateLimited {
		t.Fatalf("restore over the limit: %v", err)
	}
}

// A restore that never began does not use up the limit of its server. One that
// began counts, whatever it ended with.
//
// Task: TASK-0669 AC-01
func TestRestoreThatNeverBeganDoesNotCount(t *testing.T) {
	w, repo, backup := restoreWorld(t)
	w.loseRestore(t, repo, backup)
	w.finishRestore(t, w.restore(t, backup), "failed", "backup_repository_busy", "accepted")
	w.loseRestore(t, repo, backup)
	w.finishRestore(t, w.restore(t, backup), "failed", "backup_target_unavailable", "")
	w.wantRestoreLimit(t, backup)
	w.p.Clock.Advance(10 * time.Minute)
	w.restore(t, backup)
}

// Each of them has stopped the server, so nobody gets them without a limit
// while the repository is held.
//
// Task: TASK-0669 AC-01
func TestRestoresThatNeverBeganAreBounded(t *testing.T) {
	w, repo, backup := restoreWorld(t)
	for range 10 {
		w.loseRestore(t, repo, backup)
	}
	w.wantRestoreLimit(t, backup)
	w.p.Clock.Advance(10 * time.Minute)
	w.restore(t, backup)
}
