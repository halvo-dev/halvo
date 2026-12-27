package backups_test

import (
	"context"
	"errors"
	"slices"
	"strings"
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

// jobWorld has an initialized gateway repository with one backup.
func jobWorld(t *testing.T) (w *world, repo, backup string) {
	t.Helper()
	w = opsWorld(t, 5)
	repo = w.repository(t).ID
	if err := w.s.Work(t.Context(), backups.JobArgs{Operation: "init", RepositoryID: repo}); err != nil {
		t.Fatal(err)
	}
	snapshot := strings.Repeat("a", 64)
	backup = ids.New(ids.Backup)
	w.exec(t, `INSERT INTO backups.backups(id,repository_id,server_id,name,state,snapshot_id,attempt_id,created_at) VALUES($1,$2,$3,'b','succeeded',$4,$1,$5)`,
		backup, repo, w.server, snapshot, w.p.Clock.Now())
	w.runner.snapshots[snapshot] = backups.Snapshot{ID: snapshot}
	return w, repo, backup
}

func (w *world) openLeases(t *testing.T) string {
	t.Helper()
	return w.str(t, `SELECT count(*)::text FROM backups.repository_leases WHERE ended_at IS NULL`)
}

// holdRepositoryLease gives the repository an exclusive lease of something else.
func (w *world) holdRepositoryLease(ctx context.Context, repo string) error {
	return db.InTx(ctx, w.p.Pool, func(tx pgx.Tx) error {
		_, err := w.s.AcquireLeaseTx(ctx, tx, backups.Lease{RepositoryID: repo, NodeID: w.node, Epoch: 1, Kind: "exclusive",
			AttemptID: ids.New(ids.Command), Duration: time.Hour, CommandExpiresAt: w.p.Clock.Now()})
		return err
	})
}

// A step of a transfer holds the nodes and the server and then takes the
// repositories of the server. A repository job holds the repository and no
// server, so it must not reach the server row through a foreign key: the end of
// a check wrote the repository twice, and PostgreSQL checks the foreign keys of
// a row again with the second update. The job died in the deadlock and left its
// lease behind.
// Task: TASK-0669 AC-01
// Task: TASK-0669 AC-02
func TestRepositoryJobVersusTransferStepLockOrder(t *testing.T) {
	w, repo, backup := jobWorld(t)
	if err := w.saveRecovery(); err != nil {
		t.Fatal(err)
	}
	for _, job := range []backups.JobArgs{
		{Operation: "check", RepositoryID: repo},
		{Operation: "sample", RepositoryID: repo},
		{Operation: "unlock", RepositoryID: repo},
		{Operation: "prune", RepositoryID: repo},
		{Operation: "recovery", RepositoryID: repo},
		{Operation: "scan", RepositoryID: repo},
		{Operation: "measure", RepositoryID: repo},
		{Operation: "measure_target", TargetID: w.target},
		{Operation: "credential_rotate", RepositoryID: repo},
		{Operation: "epoch_rotate", RepositoryID: repo},
		{Operation: "forget_backup", CommandID: backup},
	} {
		t.Run(job.Operation, func(t *testing.T) {
			if job.Operation == "forget_backup" {
				w.exec(t, `UPDATE backups.backups SET deletion_state='pending' WHERE id=$1`, backup)
			}
			pool, ready, release := pausedPool(w.p, 1, containing("FOR UPDATE OF r"))
			step := func() error {
				ctx := context.Background()
				return db.InTx(ctx, pool, func(tx pgx.Tx) error {
					// Like servers.Service.Advance.
					if err := w.p.App.Infra.LockNode(ctx, tx, w.node); err != nil {
						return err
					}
					if _, err := tx.Exec(ctx, holdServer, w.server); err != nil {
						return err
					}
					return w.s.TransferCommittedTx(ctx, tx, w.server)
				})
			}
			errStep, errJob := raceLocks(t, w.p, ready, release, step,
				func() error { return w.s.Work(context.Background(), job) })
			if errStep != nil || errJob != nil {
				t.Errorf("transfer step: %v, job: %v", errStep, errJob)
			}
			if n := w.openLeases(t); n != "0" {
				t.Errorf("%s leases are left", n)
			}
		})
	}
	if w.str(t, `SELECT (deleted_at IS NOT NULL)::text FROM backups.backups WHERE id=$1`, backup) != "true" {
		t.Error("the forget did nothing")
	}
	if state := w.str(t, `SELECT state FROM backups.recovery_rotations WHERE repository_id=$1`, repo); state != "done" {
		t.Errorf("the recovery key is %s", state)
	}
}

// The process of an exclusive operation has ended when its result is stored. A
// result that cannot be stored must not hold the repository for the hours the
// operation could have run.
// Task: TASK-0669 AC-03
func TestExclusiveJobEndsItsLeaseWithoutItsResult(t *testing.T) {
	w, repo, _ := jobWorld(t)
	w.exec(t, `CREATE FUNCTION refuse_result() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'refused'; END $$`)
	w.exec(t, `CREATE TRIGGER refuse_result BEFORE INSERT ON backups.maintenance_results FOR EACH ROW EXECUTE FUNCTION refuse_result()`)
	check := backups.JobArgs{Operation: "check", RepositoryID: repo}
	if err := w.s.Work(t.Context(), check); err == nil || !strings.Contains(err.Error(), "refused") {
		t.Fatalf("the lost result is not reported: %v", err)
	}
	if n := w.openLeases(t); n != "0" {
		t.Fatalf("%s leases are left", n)
	}
	w.exec(t, `DROP TRIGGER refuse_result ON backups.maintenance_results`)
	if err := w.s.Work(t.Context(), check); err != nil {
		t.Fatalf("the next check: %v", err)
	}
	if op := w.str(t, `SELECT coalesce(exclusive_op,'') FROM backups.repositories WHERE id=$1`, repo); op != "" {
		t.Errorf("the repository still names the operation %s", op)
	}
}

// A job whose repository is taken runs again after seconds: the pauses between
// failed attempts would grow to minutes and hours. Every other failure stays
// one.
// Task: TASK-0669 AC-03
func TestJobOfATakenRepositoryRunsAgainSoon(t *testing.T) {
	w, repo, backup := jobWorld(t)
	w.exec(t, `UPDATE backups.backups SET deletion_state='pending' WHERE id=$1`, backup)
	jobs := []backups.JobArgs{
		{Operation: "check", RepositoryID: repo},
		{Operation: "prune", RepositoryID: repo},
		{Operation: "scan", RepositoryID: repo},
		{Operation: "credential_rotate", RepositoryID: repo},
		{Operation: "forget_backup", CommandID: backup},
	}
	worker := &backups.Worker{Service: w.s}
	run := func(args backups.JobArgs) error {
		return worker.Work(t.Context(), &river.Job[backups.JobArgs]{Args: args})
	}
	if err := w.holdRepositoryLease(t.Context(), repo); err != nil {
		t.Fatal(err)
	}
	for _, job := range jobs {
		var snooze *river.JobSnoozeError
		if err := run(job); !errors.As(err, &snooze) || snooze.Duration <= 0 || snooze.Duration > 30*time.Second {
			t.Errorf("%s of a taken repository: %v", job.Operation, err)
		}
		if err := w.s.Work(t.Context(), job); problem.CodeOf(err) != apierrors.BackupRepositoryBusy {
			t.Errorf("%s does not name the reason: %v", job.Operation, err)
		}
	}
	w.exec(t, `UPDATE backups.repository_leases SET state='ended',ended_at=now()`)
	w.runner.checkErr = map[string]error{"1/32": errors.New("damaged")}
	var snooze *river.JobSnoozeError
	if err := run(jobs[0]); err == nil || errors.As(err, &snooze) {
		t.Errorf("failed check: %v", err)
	}
	w.runner.checkErr = nil
	for _, job := range jobs {
		if err := run(job); err != nil {
			t.Errorf("%s of a free repository: %v", job.Operation, err)
		}
	}
}

// The scan and the measurement follow a check. When the next operation has
// taken the repository in between, the scan gets a job of its own; the check,
// which can take hours, does not run again.
// Task: TASK-0669 AC-03
func TestCheckLeavesTheScanOfATakenRepositoryToAJob(t *testing.T) {
	w, repo, _ := jobWorld(t)
	w.exec(t, `DELETE FROM river_job`)
	reads := 0
	var held error
	deps := w.s.Deps
	deps.Pool = w.p.TracedPool(func(sql string) {
		// The job reads the repository first; the scan reads it again.
		if strings.HasPrefix(sql, "SELECT id,server_id,origin_server_id") {
			if reads++; reads == 2 {
				held = w.holdRepositoryLease(context.Background(), repo)
			}
		}
	})
	s, err := backups.NewService(deps)
	if err != nil {
		t.Fatal(err)
	}
	if err := (&backups.Worker{Service: s}).Work(t.Context(), &river.Job[backups.JobArgs]{Args: backups.JobArgs{Operation: "check", RepositoryID: repo}}); err != nil || held != nil {
		t.Fatalf("check: %v, lease: %v", err, held)
	}
	if n := w.openLeases(t); n != "1" {
		t.Fatalf("%s open leases, the scan was not kept away", n)
	}
	if got := w.str(t, `SELECT string_agg(args->>'operation',' ' ORDER BY args->>'operation') FROM river_job`); got != "gateway_sync measure_target scan" {
		t.Errorf("jobs after the check: %s", got)
	}
	if !slices.Equal(w.runner.calls, []string{"check:1/32"}) {
		t.Errorf("calls %v", w.runner.calls)
	}
}

// The maintenance sweep adds jobs and notes its visit of each repository; the
// result of a backup holds its repository and adds the same jobs. The sweep
// must not wait for the repository while it holds a job.
// Task: TASK-0669 AC-01 AC-02
func TestSweepVersusBackupResultLockOrder(t *testing.T) {
	w, repo, _ := jobWorld(t)
	result := func(tx pgx.Tx) error {
		if _, err := tx.Exec(context.Background(), holdRepository, repo); err != nil {
			return err
		}
		return w.s.AfterBackupTx(context.Background(), tx, repo)
	}
	visits := func() string {
		return w.str(t, `SELECT count(*)::text FROM backups.maintenance_results WHERE repository_id=$1 AND operation LIKE 'sweep%'`, repo)
	}

	w.exec(t, `DELETE FROM river_job`)
	pool, ready, release := pausedPool(w.p, 1, containing("INSERT INTO backups.maintenance_results"))
	deps := w.s.Deps
	deps.Pool = pool
	s, err := backups.NewService(deps)
	if err != nil {
		t.Fatal(err)
	}
	sweep, stored := raceLocks(t, w.p, ready, release, func() error { return s.Sweep(context.Background()) },
		func() error { return db.InTx(context.Background(), w.p.Pool, result) })
	if sweep != nil || stored != nil {
		t.Errorf("sweep: %v, result: %v", sweep, stored)
	}
	if got := visits(); got != "2" {
		t.Errorf("%s visits, want one of the target and one of the repository", got)
	}

	// The other way round the sweep passes the repository by.
	w.exec(t, `DELETE FROM river_job`)
	w.exec(t, `DELETE FROM backups.maintenance_results`)
	if err := db.InTx(t.Context(), w.p.Pool, func(tx pgx.Tx) error {
		if err := result(tx); err != nil {
			return err
		}
		ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
		defer cancel()
		return w.s.Sweep(ctx)
	}); err != nil {
		t.Fatalf("sweep beside a result: %v", err)
	}
	if got := visits(); got != "0" {
		t.Errorf("%s visits of a taken repository", got)
	}
	if err := w.s.Sweep(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := visits(); got != "2" {
		t.Errorf("%s visits in the next run", got)
	}
}
