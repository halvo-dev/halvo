package backups_test

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"
	"google.golang.org/protobuf/types/known/timestamppb"

	apierrors "github.com/halvo/halvo/gen/errors"
	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/backups"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/shared/ids"
)

// statsRunner reads the raw size of a repository, like the runner of the panel.
type statsRunner struct {
	*operationRunner
	read []string // the repositories
}

func (r *statsRunner) RawStats(_ context.Context, p backups.Repo) (int64, error) {
	r.read = append(r.read, path.Base(p.Location))
	return 1, nil
}

// Forget removes the snapshots, as restic does. One that stays listed counts as
// damaged.
func (r *statsRunner) Forget(_ context.Context, _ backups.Repo, snapshots []string) error {
	for _, id := range snapshots {
		delete(r.snapshots, id)
	}
	return nil
}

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
	w.s.Runner = &statsRunner{operationRunner: &operationRunner{w.runner}}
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
	// A transfer refuses a repository that names an exclusive operation.
	if err := db.InTx(t.Context(), w.p.Pool, func(tx pgx.Tx) error {
		_, _, err := w.s.TransferAdmissionTx(t.Context(), tx, w.server, w.node, false)
		return err
	}); err != nil {
		t.Errorf("a transfer after the lost result: %v", err)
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
// taken the repository in between, they get jobs of their own; the check, which
// can take hours, does not run again.
// Task: TASK-0669 AC-03
func TestCheckLeavesTheStepsOfATakenRepositoryToJobs(t *testing.T) {
	for _, tc := range []struct {
		name string
		// taken is the statement before which the next operation comes.
		taken func(sql string) bool
		jobs  string
	}{
		// The job reads the repository first; the scan reads it again.
		{"before the scan", nth(2, containing("SELECT id,server_id,origin_server_id")), "measure_target scan"},
		{"before the measurement", containing("INSERT INTO backups.snapshot_cursors"), "measure_target"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w, repo, _ := jobWorld(t)
			w.exec(t, `DELETE FROM river_job`)
			var held error
			deps := w.s.Deps
			deps.Pool = w.p.TracedPool(func(sql string) {
				if tc.taken(sql) {
					// The scan has a lease of its own, which ends with it.
					w.exec(t, `UPDATE backups.repository_leases SET state='ended',ended_at=now() WHERE ended_at IS NULL`)
					held = w.holdRepositoryLease(context.Background(), repo)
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
				t.Fatalf("%s open leases, the repository was not taken", n)
			}
			if got := w.str(t, `SELECT string_agg(args->>'operation',' ' ORDER BY args->>'operation') FROM river_job`); got != tc.jobs {
				t.Errorf("jobs after the check: %s, want %s", got, tc.jobs)
			}
			if !slices.Equal(w.runner.calls, []string{"check:1/32"}) {
				t.Errorf("calls %v", w.runner.calls)
			}
		})
	}
}

// nth matches only the nth statement that match matches.
func nth(n int, match func(sql string) bool) func(sql string) bool {
	return func(sql string) bool {
		if !match(sql) {
			return false
		}
		n--
		return n == 0
	}
}

// The measurement of a target needs all of its repositories. While one is taken
// it does not begin with the others: the job comes back every few seconds.
// Task: TASK-0669 AC-03
func TestMeasurementWaitsForEveryRepositoryOfTheTarget(t *testing.T) {
	w, repo, _ := jobWorld(t)
	for _, id := range algoRepositories(t, w, 3) {
		if err := os.MkdirAll(filepath.Join(w.root, id), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.holdRepositoryLease(t.Context(), repo); err != nil {
		t.Fatal(err)
	}
	runner := &statsRunner{operationRunner: &operationRunner{w.runner}}
	w.s.Runner = runner
	measure := func() error {
		return (&backups.Worker{Service: w.s}).Work(t.Context(), &river.Job[backups.JobArgs]{Args: backups.JobArgs{Operation: "measure_target", TargetID: w.target}})
	}
	for range 3 {
		var snooze *river.JobSnoozeError
		if err := measure(); !errors.As(err, &snooze) {
			t.Fatalf("measurement beside an exclusive operation: %v", err)
		}
	}
	if len(runner.read) != 0 {
		t.Errorf("read %v for nothing", runner.read)
	}
	w.exec(t, `UPDATE backups.repository_leases SET state='ended',ended_at=now()`)
	if err := measure(); err != nil {
		t.Fatal(err)
	}
	if len(runner.read) != 4 {
		t.Errorf("read %v, want the 4 repositories once", runner.read)
	}
}

// A job that waits for its repository says so in the log, with what holds it,
// once a minute and not with every try.
// Task: TASK-0669 AC-03
func TestWaitingJobIsLoggedOnceAMinute(t *testing.T) {
	w, repo, _ := jobWorld(t)
	if err := w.holdRepositoryLease(t.Context(), repo); err != nil {
		t.Fatal(err)
	}
	var log strings.Builder
	w.s.Logger = slog.New(slog.NewJSONHandler(&log, nil))
	var waited time.Duration
	for n := 0; waited < 2*time.Minute; n++ {
		row := &rivertype.JobRow{Metadata: []byte(`{}`)}
		if n > 0 {
			row.Metadata = fmt.Appendf(nil, `{"snoozes":%d}`, n)
		}
		var snooze *river.JobSnoozeError
		err := (&backups.Worker{Service: w.s}).Work(t.Context(), &river.Job[backups.JobArgs]{JobRow: row, Args: backups.JobArgs{Operation: "check", RepositoryID: repo}})
		if !errors.As(err, &snooze) {
			t.Fatal(err)
		}
		waited += snooze.Duration
	}
	lines := strings.Split(strings.TrimSpace(log.String()), "\n")
	if len(lines) != 2 {
		t.Fatalf("%d lines in two minutes:\n%s", len(lines), log.String())
	}
	for _, want := range []string{`"level":"INFO"`, `"operation":"check"`, `"repository_id":"` + repo + `"`, `"held_by":"lease:exclusive"`} {
		if !strings.Contains(lines[0], want) {
			t.Errorf("no %s in %s", want, lines[0])
		}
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
	// The visit of the target ends a transaction of the sweep. The result may get
	// the repository before the next one, which then passes it by.
	if got := visits(); got == "0" {
		t.Error("the sweep did not visit the target")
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

// twoResults has a node with a backup of two servers on one gateway target, and
// the entries of a Hello that finish both, the one of the higher repository
// first.
func twoResults(t *testing.T) (w *world, d *paneltest.Daemon, entries []*daemonv1.CommandStatus) {
	t.Helper()
	w, d = nodeWorld(t)
	other, _ := w.p.CreateServer(w.cookie, w.node, w.subj.UserID)
	w.exec(t, `UPDATE servers.servers SET provisioning='ready',install_state='skipped',runtime_state='offline',backup_limit=5 WHERE id=$1`, other)
	repos := map[string]string{}
	for i, server := range []string{w.server, other} {
		w.server = server
		cmd := w.deliverBackup(t, w.createBackup(t, false))
		snapshot := strings.Repeat(string("ab"[i]), 64)
		result := paneltest.ResultMsg(cmd.CommandId, "")
		result.CompletedAt = timestamppb.New(w.p.Clock.Now())
		result.Backup = &daemonv1.BackupOutcome{SnapshotId: snapshot, BytesAdded: 10, TotalBytes: 100, Files: 2, Receipt: &daemonv1.BackupReceipt{
			AttemptId: cmd.GetBackupServer().AttemptId, SnapshotId: snapshot, Summary: []byte(`{"message_type":"summary","snapshot_id":"` + snapshot + `"}`)}}
		repo := cmd.GetBackupServer().Repository.RepositoryId
		repos[cmd.CommandId] = repo
		entries = append(entries, &daemonv1.CommandStatus{CommandId: cmd.CommandId, Result: result})
		if err := os.MkdirAll(filepath.Join(w.root, repo), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	slices.SortFunc(entries, func(a, b *daemonv1.CommandStatus) int { return strings.Compare(repos[b.CommandId], repos[a.CommandId]) })
	w.exec(t, `DELETE FROM river_job`)
	return w, d, entries
}

// A Hello settles several operations in one transaction, in the order of the
// daemon, and each result adds the unique jobs of its target. The sweep takes
// repositories and waits for such a job, and a measurement stores the
// repositories of a target in ID order. So the Hello must have all of its
// repositories before its first entry.
// Task: TASK-0669 AC-01
// Task: TASK-0669 AC-02
func TestHelloWithTwoBackupResultsLockOrder(t *testing.T) {
	const holdCommand = `SELECT id FROM backups.operation_commands WHERE id=$1 FOR UPDATE`
	for name, other := range map[string]func(w *world, held string) error{
		// The sweep leaves the repositories of the Hello out and does not wait
		// at all, so the race needs a wait after it.
		"sweep": func(w *world, held string) error {
			if err := w.s.Sweep(context.Background()); err != nil {
				return err
			}
			_, err := w.p.Pool.Exec(context.Background(), holdCommand, held)
			return err
		},
		"measurement": func(w *world, _ string) error {
			return w.s.Work(context.Background(), backups.JobArgs{Operation: "measure_target", TargetID: w.target})
		},
	} {
		t.Run(name, func(t *testing.T) {
			w, d, entries := twoResults(t)
			// The Hello stops at its second entry, behind the first.
			held := entries[1].CommandId
			w.raceBehind(t, holdCommand, held,
				func() error { _, err := d.Hello(nil, entries); return err }, func() error { return other(w, held) })
			if n := w.str(t, `SELECT count(*)::text FROM backups.backups WHERE state='succeeded'`); n != "2" {
				t.Errorf("%s backups are finished, want 2", n)
			}
		})
	}
	t.Run("order of the repositories", func(t *testing.T) {
		w, d, entries := twoResults(t)
		high := w.str(t, `SELECT repository_id FROM backups.operation_commands WHERE id=$1`, entries[0].CommandId)
		w.raceBehind(t, holdRepository, high,
			func() error { _, err := d.Hello(nil, entries); return err }, func() error {
				return w.s.Work(context.Background(), backups.JobArgs{Operation: "measure_target", TargetID: w.target})
			})
	})
}

// An enrollment writes the repositories of its node, a measurement those of its
// target.
// Task: TASK-0669 AC-02
func TestEnrollmentVersusMeasurementLockOrder(t *testing.T) {
	w, repo, _ := jobWorld(t)
	// Reading the raw size takes each repository on its own and would wait
	// before the measurement stores anything.
	w.s.Runner = &operationRunner{w.runner}
	low := algoRepositories(t, w, 1)[0]
	if err := os.MkdirAll(filepath.Join(w.root, low), 0o700); err != nil {
		t.Fatal(err)
	}
	// Known to be small, the table is read as a whole and not in the order of an
	// index. Without room from older rows, the updated one comes last: the
	// higher repository is first.
	w.exec(t, `VACUUM (FULL, ANALYZE) backups.repositories`)
	w.exec(t, `UPDATE backups.repositories SET bound_bytes=bound_bytes+1 WHERE id=$1`, low)
	w.raceBehind(t, holdRepository, repo, func() error {
		ctx := context.Background()
		return db.InTx(ctx, w.p.Pool, func(tx pgx.Tx) error { return w.s.RotateNodeCredentialsTx(ctx, tx, w.node, 99) })
	}, func() error {
		return w.s.Work(context.Background(), backups.JobArgs{Operation: "measure_target", TargetID: w.target})
	})
}

// A Hello takes every repository that its entries can reach, and no other: not
// for an operation that is final, and not for a command of another node (S-04).
// Task: TASK-0669 AC-02
func TestHelloLocksTheRepositoriesOfItsEntries(t *testing.T) {
	w := opsWorld(t, 5)
	foreign := w.p.EnrollNode("foreign").NodeID
	server := func(node string) string {
		id, _ := w.p.CreateServer(w.cookie, node, w.subj.UserID)
		return id
	}
	repository := func(node string, server *string) string {
		id, target := ids.New(ids.BackupRepository), ids.New(ids.BackupTarget)
		w.exec(t, `INSERT INTO backups.targets(id,name,kind,created_at) VALUES($1,$1,'node_local',now())`, target)
		w.exec(t, `INSERT INTO backups.repositories(id,server_id,origin_server_id,origin_server_name,target_id,node_id,path,server_key,credential_user,credential_password,state,bound_bytes,created_at)
 VALUES($1,$2,'x','x',$3,$4,$1,'fixture',$1,'fixture','ready',1024,now())`, id, server, target, node)
		return id
	}
	backup := func(repo string) string {
		id := ids.New(ids.Backup)
		w.exec(t, `INSERT INTO backups.backups(id,repository_id,server_id,name,state,attempt_id,created_at) VALUES($1,$2,$3,'b','running',$1,now())`, id, repo, w.server)
		return id
	}
	operation := func(node, repo, op, state string) string {
		id := ids.New(ids.Command)
		w.exec(t, `INSERT INTO backups.operation_commands(id,node_id,epoch,server_id,repository_id,operation,operation_id,attempt_id,state,expires_at,created_at) VALUES($1,$2,1,$3,$4,'backup',$5,$1,$6,now(),now())`, id, node, w.server, repo, op, state)
		return id
	}
	var commands, want []string
	add := func(command string, repos ...string) {
		commands = append(commands, command)
		want = append(want, repos...)
	}

	plain := repository(w.node, nil)
	add(operation(w.node, plain, backup(plain), "accepted"), plain)
	safety, restored := repository(w.node, nil), repository(w.node, nil)
	pre := backup(safety)
	w.exec(t, `INSERT INTO backups.restores(id,server_id,backup_id,mode,state,created_at,pre_backup_id,safety_waiting) VALUES($1,$2,$3,'merge','pending',now(),$4,true)`, ids.New(ids.Restore), w.server, backup(restored), pre)
	add(operation(w.node, safety, pre, "uncertain"), safety, restored)
	managed := repository(w.node, nil)
	var lease string
	if err := db.InTx(t.Context(), w.p.Pool, func(tx pgx.Tx) (err error) {
		lease, err = w.s.AcquireLeaseTx(t.Context(), tx, backups.Lease{RepositoryID: managed, NodeID: w.node, Epoch: 1, Kind: "management", AttemptID: ids.New(ids.Command), Duration: time.Hour, CommandExpiresAt: w.p.Clock.Now()})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	management := ids.New(ids.Command)
	w.exec(t, `INSERT INTO backups.management_commands(command_id,repository_id,node_id,epoch,operation,effect,state,payload,lease_id,expires_at,created_at) VALUES($1,$2,$3,1,'check','x','accepted','',$4,now(),now())`, management, managed, w.node, lease)
	add(management, managed)
	created := server(w.node)
	source := repository(w.node, nil)
	w.exec(t, `UPDATE servers.servers SET from_backup_id=$2 WHERE id=$1`, created, backup(source))
	own := repository(w.node, &created)
	create := w.str(t, `SELECT id FROM servers.commands WHERE server_id=$1 AND action='create'`, created)
	add(create, source, own)

	final := repository(w.node, nil)
	add(operation(w.node, final, backup(final), "succeeded"))
	alien := repository(foreign, nil)
	add(operation(foreign, alien, backup(alien), "accepted"))
	alienServer := server(foreign)
	repository(foreign, &alienServer)
	add(w.str(t, `SELECT id FROM servers.commands WHERE server_id=$1 AND action='create'`, alienServer))

	// The node still reports commands of servers that are on the other node by
	// now. Only the actions that reach a repository lock one.
	for action, reaches := range map[string]bool{
		"create": true, "delete": true, "update_resources": true,
		"transfer_prepare": true, "transfer_out": true, "transfer_commit": true, "transfer_cancel": true, "transfer_cleanup": true,
		"start": false, "stop": false, "restart": false, "kill": false, "install": false, "reinstall": false, "console": false, "delete_files": false,
	} {
		moved := server(foreign)
		repo := repository(foreign, &moved)
		id := ids.New(ids.Command)
		w.exec(t, `INSERT INTO servers.commands(id,server_id,node_id,action,generation,status,error_code,expires_at,created_at) VALUES($1,$2,$3,$4,1,'expired','command_expired',now(),now())`, id, moved, w.node, action)
		if reaches {
			add(id, repo)
		} else {
			add(id)
		}
	}

	if err := db.InTx(t.Context(), w.p.Pool, func(tx pgx.Tx) error {
		if err := w.s.LockReportedRepositoriesTx(t.Context(), tx, w.node, commands); err != nil {
			return err
		}
		// Another connection finds only the others free.
		rows, err := w.p.Pool.Query(t.Context(), `SELECT id FROM backups.repositories WHERE id NOT IN (SELECT id FROM backups.repositories FOR UPDATE SKIP LOCKED) ORDER BY id`)
		if err != nil {
			return err
		}
		got, err := pgx.CollectRows(rows, pgx.RowTo[string])
		slices.Sort(want)
		if err == nil && !slices.Equal(got, want) {
			t.Errorf("locked %v, want %v", got, want)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

// The listing of a node-local repository can set or end its mark. Like every
// repository job it holds no server, so it writes the repository only once.
// Task: TASK-0663 AC-02
// Task: TASK-0669 AC-01
func TestNodeListingVersusTransferStepLockOrder(t *testing.T) {
	w := opsWorld(t, 5)
	repository, _ := w.nodeBackups(t, digestSnapshot)
	good := &daemonv1.SnapshotInfo{Id: digestSnapshot, Time: timestamppb.New(w.p.Clock.Now()), TreeId: digestTree}
	for _, tc := range []struct {
		run  string
		list []*daemonv1.SnapshotInfo
		want string
	}{
		{"damaged", []*daemonv1.SnapshotInfo{good, {Id: untaggedSnapshot}}, "snapshot_damaged"},
		{"clean", []*daemonv1.SnapshotInfo{good}, ""},
	} {
		t.Run(tc.run, func(t *testing.T) {
			if err := w.scan(t, repository, tc.run); err == nil {
				t.Fatal("the scan finished without the node")
			}
			w.answerNode(t, repository, "snapshots", done, &daemonv1.SnapshotList{Snapshots: tc.list})
			pool, ready, release := pausedPool(w.p, 1, containing("FOR UPDATE OF r"))
			errStep, errScan := raceLocks(t, w.p, ready, release, func() error {
				ctx := context.Background()
				return db.InTx(ctx, pool, func(tx pgx.Tx) error {
					if err := w.p.App.Infra.LockNode(ctx, tx, w.node); err != nil {
						return err
					}
					if _, err := tx.Exec(ctx, holdServer, w.server); err != nil {
						return err
					}
					return w.s.TransferCommittedTx(ctx, tx, w.server)
				})
			}, func() error {
				return w.s.Work(context.Background(), backups.JobArgs{Operation: "scan", RepositoryID: repository, RunID: tc.run})
			})
			if errStep != nil || errScan != nil {
				t.Errorf("transfer step: %v, scan: %v", errStep, errScan)
			}
			if got := w.refusal(t, repository); got != tc.want {
				t.Errorf("the repository is %q, want %q", got, tc.want)
			}
		})
	}
}
