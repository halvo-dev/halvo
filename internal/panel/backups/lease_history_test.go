package backups_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"google.golang.org/protobuf/types/known/timestamppb"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/backups"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/shared/ids"
)

// retention is the time a lease stays after it was over.
const retention = 90 * day

// oldLeases inserts n leases of an hour with two events each. Their command
// expired at an age; a deadline and an end are ages, too, and may be missing.
func (w *world) oldLeases(t *testing.T, repository, prefix, kind string, n int, expired time.Duration, deadline, ended *time.Duration) {
	t.Helper()
	at := func(age *time.Duration) *time.Time {
		if age == nil {
			return nil
		}
		v := w.p.Clock.Now().Add(-*age)
		return &v
	}
	w.exec(t, `INSERT INTO backups.repository_leases(id,repository_id,kind,node_id,epoch,attempt_id,max_duration_seconds,command_expires_at,confirmed_deadline,state,created_at,ended_at)
 SELECT $2||i,id,$3,node_id,1,$2||i,3600,$5,$6::timestamptz,CASE WHEN $7::timestamptz IS NULL THEN 'started' ELSE 'ended' END,least($5,$6::timestamptz,$7::timestamptz),$7::timestamptz FROM backups.repositories,generate_series(1,$4::int) i WHERE id=$1`,
		repository, prefix, kind, n, at(&expired), at(deadline), at(ended))
	w.exec(t, `INSERT INTO backups.repository_lease_events(lease_id,seq,epoch,kind,at,process_ended) SELECT id,s,1,CASE s WHEN 1 THEN 'started' ELSE 'ended' END,created_at,s=2
 FROM backups.repository_leases,generate_series(1,2) s WHERE id LIKE $1||'%'`, prefix)
}

// leaseCount returns the numbers of leases and events with a prefix.
func (w *world) leaseCount(t *testing.T, prefix string) string {
	t.Helper()
	return w.str(t, `SELECT (SELECT count(*) FROM backups.repository_leases WHERE id LIKE $1||'%')||' '||(SELECT count(*) FROM backups.repository_lease_events WHERE lease_id LIKE $1||'%')`, prefix)
}

func (w *world) managementCount(t *testing.T, prefix string) string {
	t.Helper()
	return w.str(t, `SELECT count(*)::text FROM backups.management_commands WHERE command_id LIKE $1||'%'`, prefix)
}

func ago(d time.Duration) *time.Duration { return &d }

// AC-01: a lease goes with its events 90 days after it was over, all of them in
// one sweep while there is time. An open one stays, whatever its age.
// Task: TASK-0668 AC-01
func TestSettledLeasesAreRemoved(t *testing.T) {
	w := opsWorld(t, 5)
	r := w.repository(t)
	const old, young = retention + time.Second, retention - time.Second
	for prefix, c := range map[string]struct {
		expired         time.Duration
		deadline, ended *time.Duration
		want            string
	}{
		"ended-old-":      {old, nil, ago(old), "0 0"},
		"ended-early-":    {old - time.Hour, ago(young), ago(old), "0 0"},
		"ended-young-":    {200 * day, ago(200 * day), ago(young), "1 2"},
		"deadline-old-":   {200 * day, ago(old), nil, "0 0"},
		"deadline-young-": {200 * day, ago(young), nil, "1 2"},
		"silent-old-":     {old + time.Hour, nil, nil, "0 0"},
		"silent-young-":   {young + time.Hour, nil, nil, "1 2"},
		"open-":           {200 * day, ago(-time.Hour), nil, "1 2"},
	} {
		t.Run(prefix, func(t *testing.T) {
			w.oldLeases(t, r.ID, prefix, "backup", 1, c.expired, c.deadline, c.ended)
			w.sweep(t)
			if got := w.leaseCount(t, prefix+"1"); got != c.want {
				t.Errorf("%s leases and events, want %s", got, c.want)
			}
		})
	}

	// More than a page, and somebody holds the whole first one.
	w.oldLeases(t, r.ID, "many", "backup", 1101, old, nil, ago(old))
	held, err := w.p.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer held.Rollback(context.Background()) //nolint:errcheck // it only holds a row
	if _, err := held.Exec(t.Context(), `SELECT 1 FROM backups.repository_leases WHERE id LIKE 'many%' ORDER BY id LIMIT 1000 FOR UPDATE`); err != nil {
		t.Fatal(err)
	}
	w.sweep(t)
	if got := w.leaseCount(t, "many"); got != "1000 2000" {
		t.Fatalf("%s leases and events after a sweep, want the held ones", got)
	}
}

// AC-01: a lease stays while a command names it, and goes with it.
// Task: TASK-0668 AC-01
func TestLeaseOfARemainingCommandStays(t *testing.T) {
	w := opsWorld(t, 5)
	b := w.createBackup(t, false)
	first := w.deliverBackup(t, b).CommandId
	r := w.repository(t)
	w.oldLeases(t, r.ID, "operation", "backup", 1, 100*day, nil, ago(100*day))
	w.settledCommands(t, first, "operation", "succeeded", 1, 10*day)
	w.exec(t, `UPDATE backups.operation_commands SET lease_id=id WHERE id='operation1'`)
	w.managementCommand(t, r.ID, "management", "measure", "measure/run", "succeeded", 100*day, ago(10*day))
	w.sweep(t)
	if got := w.leaseCount(t, "operation1") + ", " + w.leaseCount(t, "management1"); got != "1 2, 1 2" {
		t.Errorf("leases and events with a command: %s", got)
	}
	old := w.p.Clock.Now().Add(-91 * day)
	w.exec(t, `UPDATE backups.operation_commands SET completed_at=$1,expires_at=$1 WHERE id='operation1'`, old)
	w.exec(t, `UPDATE backups.management_commands SET completed_at=$1 WHERE command_id='management1'`, old)
	w.sweep(t)
	if got := w.leaseCount(t, "operation1") + ", " + w.leaseCount(t, "management1"); got != "0 0, 0 0" {
		t.Errorf("leases and events after their commands: %s", got)
	}
	if got := w.str(t, `SELECT count(*)::text FROM backups.operation_commands WHERE id=$1 AND lease_id IN (SELECT id FROM backups.repository_leases)`, first); got != "1" {
		t.Error("the running backup lost its lease")
	}
}

// managementCommand inserts a command, <prefix>1, with a settled lease of the
// same name. It expired and was completed at an age.
func (w *world) managementCommand(t *testing.T, repository, prefix, operation, effect, state string, expired time.Duration, completed *time.Duration) {
	t.Helper()
	w.oldLeases(t, repository, prefix, "management", 1, expired, ago(expired), ago(expired))
	var at *time.Time
	if completed != nil {
		v := w.p.Clock.Now().Add(-*completed)
		at = &v
	}
	w.exec(t, `INSERT INTO backups.management_commands(command_id,repository_id,node_id,epoch,operation,effect,state,payload,lease_id,expires_at,created_at,completed_at)
 SELECT id,repository_id,node_id,epoch,$2,$3,$4,'x',id,command_expires_at,created_at,$5::timestamptz FROM backups.repository_leases WHERE id=$1||'1'`, prefix, operation, effect, state, at)
}

// AC-01, AC-02: the commands of repository maintenance name most leases. They
// go after the same time, but a command that an unfinished initialization, key
// change or deletion will look up stays, whatever its age.
// Task: TASK-0668 AC-01 AC-02
func TestUnfinishedMaintenanceKeepsItsCommands(t *testing.T) {
	w := opsWorld(t, 5)
	b := w.createBackup(t, false)
	r := w.repository(t)
	const old, young = retention + time.Second, retention - time.Second
	for prefix, c := range map[string]struct {
		operation, state string
		expired          time.Duration
		completed        *time.Duration
		want             string
	}{
		"succeeded-": {"measure", "succeeded", old, ago(old), "0"},
		"failed-":    {"prune", "failed", old, ago(old), "0"},
		"lost-":      {"measure", "accepted", old, nil, "0"},
		"young-":     {"measure", "succeeded", young, ago(young), "1"},
		"late-":      {"measure", "succeeded", old, ago(young), "1"},
	} {
		w.managementCommand(t, r.ID, prefix, c.operation, prefix, c.state, c.expired, c.completed)
		w.sweep(t)
		if got := w.managementCount(t, prefix); got != c.want {
			t.Errorf("%s: %s commands, want %s", prefix, got, c.want)
		}
	}

	w.exec(t, `INSERT INTO backups.recovery_rotations(repository_id,rotation_id,state,old_fingerprint,new_fingerprint,new_file) VALUES($1,'rot_1','key_added','','x','x')`, r.ID)
	for operation, c := range map[string]struct{ effect, open, done string }{
		"init":   {"init", `UPDATE backups.repositories SET state='failed'`, `UPDATE backups.repositories SET state='ready'`},
		"delete": {"delete-repository", `UPDATE backups.repositories SET delete_requested=true`, `UPDATE backups.repositories SET delete_requested=false`},
		"key":    {"rot_1/add", `UPDATE backups.recovery_rotations SET state='key_added'`, `UPDATE backups.recovery_rotations SET state='done'`},
		"forget": {"backup-forget/" + b.Id, `UPDATE backups.backups SET deletion_state='failed'`, `UPDATE backups.backups SET deleted_at=now()`},
	} {
		w.exec(t, c.open)
		w.managementCommand(t, r.ID, operation, operation, c.effect, "succeeded", 200*day, ago(200*day))
		w.sweep(t)
		if w.managementCount(t, operation) != "1" || w.leaseCount(t, operation) != "1 2" {
			t.Errorf("%s: the command of unfinished work is gone", operation)
		}
		w.exec(t, c.done)
		w.sweep(t)
		if w.managementCount(t, operation) != "0" || w.leaseCount(t, operation) != "0 0" {
			t.Errorf("%s: the command of finished work stays", operation)
		}
	}

	w.exec(t, `UPDATE backups.backups SET deletion_state='failed',deleted_at=NULL`)
	w.managementCommand(t, r.ID, "other", "forget", "backup-forget/another", "succeeded", 200*day, ago(200*day))
	w.sweep(t)
	if w.managementCount(t, "other") != "0" {
		t.Error("the open deletion of one backup keeps the command of another")
	}
}

// AC-02: an initialization that waited for months uses the answer of the node
// instead of a second command.
// Task: TASK-0668 AC-02
func TestInitializationAfterTheHistory(t *testing.T) {
	w := setup(t)
	r := nodeRepository(t, w)
	job := backups.JobArgs{Operation: "init", RepositoryID: r.ID}
	if err := w.s.Work(t.Context(), job); err == nil {
		t.Fatal("init completed before the node's result")
	}
	command := w.str(t, `SELECT command_id FROM backups.management_commands`)
	res := &daemonv1.CommandResult{CommandId: command, Outcome: daemonv1.CommandOutcome_COMMAND_OUTCOME_SUCCEEDED, Management: &daemonv1.ManagementOutcome{ServerKeyId: strings.Repeat("a", 64)}}
	if _, err := w.p.App.NodeLink.Process(t.Context(), w.node, 1, &daemonv1.ConnectRequest{Msg: &daemonv1.ConnectRequest_CommandResult{CommandResult: res}}); err != nil {
		t.Fatal(err)
	}
	w.p.Clock.Advance(100 * day)
	w.sweep(t)
	if err := w.s.Work(t.Context(), job); err != nil {
		t.Fatalf("the stored result was not used: %v", err)
	}
	if got := w.str(t, `SELECT state FROM backups.repositories WHERE id=$1`, r.ID); got != "ready" {
		t.Errorf("the repository is %s", got)
	}
	w.sweep(t)
	if w.managementCount(t, command) != "0" || w.str(t, `SELECT count(*)::text FROM backups.repository_leases`) != "0" {
		t.Error("the finished initialization keeps its command or its lease")
	}
}

// AC-02: repositories.exclusive_op names a lease without a foreign key. Only
// the row of the lease proves that an operation the panel lost is over, so it
// stays until the next admission has cleared the name.
// Task: TASK-0668 AC-02
func TestLostExclusiveOperationAfterTheHistory(t *testing.T) {
	w := opsWorld(t, 5)
	b := w.createBackup(t, false)
	w.succeedBackup(t, b, w.deliverBackup(t, b), false)
	r := w.repository(t)
	w.oldLeases(t, r.ID, "lost", "exclusive", 1, 100*day, ago(100*day), nil)
	w.exec(t, `UPDATE backups.repositories SET exclusive_op='lost1' WHERE id=$1`, r.ID)
	w.sweep(t)
	if got := w.leaseCount(t, "lost"); got != "1 2" {
		t.Errorf("%s leases and events of the lost operation", got)
	}
	w.createBackup(t, false) // refused as busy for good without the lease
	w.sweep(t)
	if got := w.leaseCount(t, "lost"); got != "0 0" {
		t.Errorf("%s leases and events after the admission", got)
	}
}

// AC-02: events and results about a lease and a command that are gone change
// nothing and never fail the stream or the Hello, also when the sweep removed
// the row while the report waited for the repository.
// Task: TASK-0668 AC-02
func TestLateReportsAfterTheLeaseHistory(t *testing.T) {
	w, d := nodeWorld(t)
	b := w.createBackup(t, false)
	cmd := w.deliverBackup(t, b)
	r := w.repository(t)
	event := func(id string, seq uint64) *daemonv1.OperationEvent {
		return &daemonv1.OperationEvent{Seq: seq, Epoch: 1, Event: &daemonv1.OperationEvent_Lease{Lease: &daemonv1.LeaseEvent{
			RepositoryId: r.ID, AttemptId: id, Epoch: 1, Kind: daemonv1.LeaseEventKind_LEASE_EVENT_KIND_ENDED, At: timestamppb.New(w.p.Clock.Now()), ProcessEnded: true,
		}}}
	}
	seq := uint64(0)
	reports := map[string]func(ctx context.Context, id string) error{
		"event": func(ctx context.Context, id string) error {
			seq++
			ack, err := w.p.App.NodeLink.ProcessOperation(ctx, w.node, 1, event(id, seq))
			if err == nil && ack.GetSeq() != seq {
				t.Errorf("the event of %s is not acknowledged", id)
			}
			return err
		},
		"result": func(ctx context.Context, id string) error {
			_, err := w.p.App.NodeLink.Process(ctx, w.node, 1, paneltest.Result(id, "backup_target_unavailable"))
			return err
		},
		"hello": func(_ context.Context, id string) error {
			_, err := d.Hello(nil, []*daemonv1.CommandStatus{{CommandId: id, Result: paneltest.ResultMsg(id, "backup_target_unavailable")}})
			return err
		},
	}
	for name, report := range reports {
		// Open for the report, and 100 days old.
		id := ids.New(ids.Command)
		id = id[:len(id)-1] + "1"
		w.managementCommand(t, r.ID, strings.TrimSuffix(id, "1"), "measure", name, "accepted", 100*day, nil)
		w.exec(t, `UPDATE backups.repository_leases SET ended_at=NULL,state='started' WHERE id=$1`, id)
		held, err := w.p.Pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer held.Rollback(context.Background()) //nolint:errcheck // committed below
		if _, err := held.Exec(t.Context(), `SELECT 1 FROM backups.repositories WHERE id=$1 FOR UPDATE`, r.ID); err != nil {
			t.Fatal(err)
		}
		done := make(chan error, 1)
		go func() { done <- report(context.Background(), id) }()
		paneltest.Eventually(t, 10*time.Second, name+" waits", func() bool {
			return w.str(t, `SELECT count(*)::text FROM pg_stat_activity WHERE datname=current_database() AND wait_event_type='Lock'`) == "1"
		})
		w.sweep(t)
		if w.managementCount(t, id) != "0" || w.leaseCount(t, id) != "0 0" {
			t.Errorf("%s: the sweep left the command or the lease", name)
		}
		if err := held.Commit(t.Context()); err != nil {
			t.Fatal(err)
		}
		if err := paneltest.Outcome(t, done); err != nil {
			t.Errorf("%s that waited: %v", name, err)
		}
		if err := report(t.Context(), id); err != nil {
			t.Errorf("%s after the removal: %v", name, err)
		}
		if w.managementCount(t, id) != "0" || w.leaseCount(t, id) != "0 0" {
			t.Errorf("%s brought a removed row back", name)
		}
	}
	if got := w.backupState(t, b); got != "running 1 -" {
		t.Errorf("the running backup is %s", got)
	}
	if got := w.str(t, `SELECT count(*)::text FROM backups.repository_leases l JOIN backups.operation_commands c ON c.lease_id=l.id WHERE c.id=$1 AND l.ended_at IS NULL`, cmd.CommandId); got != "1" {
		t.Error("the running backup lost its lease")
	}
}

// AC-01: the sweep never waits for a command, a lease or an event that somebody
// holds, such as the deletion of the node, and removes the others.
// Task: TASK-0668 AC-01
func TestLeaseHistoryNeverWaits(t *testing.T) {
	w := opsWorld(t, 5)
	r := w.repository(t)
	for held, lock := range map[string]string{
		"command": `SELECT 1 FROM backups.management_commands WHERE command_id='command1' FOR UPDATE`,
		"lease":   `SELECT 1 FROM backups.repository_leases WHERE id='lease1' FOR KEY SHARE`,
		"event":   `SELECT 1 FROM backups.repository_lease_events WHERE lease_id='event1' AND seq=2 FOR UPDATE`,
	} {
		w.managementCommand(t, r.ID, held, "measure", held, "succeeded", 100*day, ago(100*day))
		w.managementCommand(t, r.ID, "other", "measure", "other", "succeeded", 100*day, ago(100*day))
		tx, err := w.p.Pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(context.Background()) //nolint:errcheck // rolled back below
		if _, err := tx.Exec(t.Context(), lock); err != nil {
			t.Fatal(err)
		}
		limited, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		err = w.s.PruneHistory(limited)
		cancel()
		if err != nil {
			t.Fatalf("the sweep waited for a held %s: %v", held, err)
		}
		if got := w.leaseCount(t, "other"); got != "0 0" {
			t.Errorf("a held %s stopped the sweep: %s", held, got)
		}
		if got := w.str(t, `SELECT count(*)::text FROM backups.repository_leases WHERE id=$1||'1'`, held); got != "1" {
			t.Errorf("the lease of a held %s is gone", held)
		}
		if err := tx.Rollback(t.Context()); err != nil {
			t.Fatal(err)
		}
		w.sweep(t)
		if w.managementCount(t, held) != "0" || w.leaseCount(t, held) != "0 0" {
			t.Errorf("the next sweep left the %s", held)
		}
	}
}

// AC-01: one sweep removes a bounded number of management commands, too.
// Task: TASK-0668 AC-01
func TestManagementHistoryInBatches(t *testing.T) {
	w := opsWorld(t, 5)
	r := w.repository(t)
	w.managementCommand(t, r.ID, "first", "measure", "first", "succeeded", 100*day, ago(100*day))
	w.exec(t, `INSERT INTO backups.management_commands(command_id,repository_id,node_id,epoch,operation,effect,state,payload,lease_id,expires_at,created_at,completed_at)
 SELECT 'many'||i,repository_id,node_id,epoch,operation,'many'||i,state,payload,lease_id,expires_at,created_at,completed_at FROM backups.management_commands,generate_series(1,10499) i`)
	for _, want := range []string{"500", "0"} {
		w.sweep(t)
		if got := w.str(t, `SELECT count(*)::text FROM backups.management_commands`); got != want {
			t.Fatalf("%s commands after a sweep, want %s", got, want)
		}
	}
}

// contextTracer lets a test see and replace the context of a query.
type contextTracer func(ctx context.Context, sql string) context.Context

func (f contextTracer) TraceQueryStart(ctx context.Context, _ *pgx.Conn, q pgx.TraceQueryStartData) context.Context {
	return f(ctx, q.SQL)
}

func (contextTracer) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// traced returns the service with a pool whose queries pass the tracer.
func (w *world) traced(t *testing.T, tracer contextTracer) *backups.Service {
	t.Helper()
	cfg := w.p.Pool.Config()
	cfg.ConnConfig.Tracer = tracer
	pool, err := pgxpool.NewWithConfig(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	deps := w.s.Deps
	deps.Pool = pool
	s, err := backups.NewService(deps)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// The history is the last step of a sweep: whatever happens to it, the
// measurements and checks are scheduled. One step of it does not stop the next.
// It ends well before River ends the job, and running out of time is no failure.
// Task: TASK-0668 AC-01
func TestSlowHistoryDoesNotStopTheSweep(t *testing.T) {
	fails := func(ctx context.Context) context.Context {
		ctx, cancel := context.WithCancel(ctx)
		cancel()
		return ctx
	}
	late := func(ctx context.Context) context.Context {
		ctx, cancel := context.WithDeadline(ctx, time.Unix(0, 0))
		cancel()
		return ctx
	}
	works := func(ctx context.Context) context.Context { return ctx }
	for name, c := range map[string]struct {
		commands, leases func(ctx context.Context) context.Context
		failed           bool
		left             string
	}{
		"fails":                   {fails, works, true, "0 0"},
		"out of time":             {late, works, false, "0 0"},
		"fails, then out of time": {fails, late, true, "1 2"},
	} {
		t.Run(name, func(t *testing.T) {
			w := opsWorld(t, 5)
			r := w.repository(t)
			w.exec(t, `UPDATE backups.repositories SET state='ready',used_measured_at=NULL`)
			w.oldLeases(t, r.ID, "old", "backup", 1, 100*day, nil, ago(100*day))
			w.exec(t, `DELETE FROM river_job`)
			var budget time.Duration
			s := w.traced(t, func(ctx context.Context, sql string) context.Context {
				if strings.HasPrefix(sql, "DELETE FROM backups.repository_leases") {
					return c.leases(ctx)
				}
				if !strings.HasPrefix(sql, "DELETE FROM backups.management_commands") {
					return ctx
				}
				if deadline, ok := ctx.Deadline(); ok {
					budget = time.Until(deadline)
				}
				return c.commands(ctx)
			})
			if err := s.Sweep(t.Context()); (err != nil) != c.failed {
				t.Errorf("the sweep returned %v", err)
			}
			if budget <= 0 || budget > 30*time.Second {
				t.Errorf("the history has %s", budget)
			}
			if got := w.str(t, `SELECT string_agg(DISTINCT args->>'operation',' ' ORDER BY args->>'operation') FROM river_job`); got != "check gateway_refusals measure_target sample" {
				t.Errorf("scheduled: %s", got)
			}
			if got := w.leaseCount(t, "old"); got != c.left {
				t.Errorf("%s leases and events after the next step, want %s", got, c.left)
			}
			if !strings.Contains(w.p.Logs.String(), `"level":"WARN","msg":"Old backup commands and leases were not all removed`) {
				t.Error("no warning in the log")
			}
		})
	}
}

// The leases go in small transactions, so a sweep that is cancelled keeps what
// it has removed.
// Task: TASK-0668 AC-01
func TestCancelledSweepKeepsWhatItRemoved(t *testing.T) {
	w := opsWorld(t, 5)
	r := w.repository(t)
	w.oldLeases(t, r.ID, "old", "backup", 25, 100*day, nil, ago(100*day))
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	batches := 0
	s := w.traced(t, func(ctx context.Context, sql string) context.Context {
		if strings.HasPrefix(sql, "DELETE FROM backups.repository_leases") {
			if batches++; batches == 2 {
				cancel()
			}
		}
		return ctx
	})
	if err := s.Sweep(ctx); err == nil {
		t.Error("the cancelled sweep returned no error")
	}
	if got := w.leaseCount(t, "old"); got != "15 30" {
		t.Errorf("%s leases and events left, want 15 30", got)
	}
}

// An event waits while somebody deletes its lease, and is acknowledged without
// one. Without the lock on the lease, its foreign key would fail the stream.
// Task: TASK-0668 AC-02
func TestLeaseEventBesideTheRemovalOfItsLease(t *testing.T) {
	w, _ := nodeWorld(t)
	r := w.repository(t)
	id := ids.New(ids.Command)
	id = id[:len(id)-1] + "1"
	w.oldLeases(t, r.ID, strings.TrimSuffix(id, "1"), "management", 1, 100*day, nil, nil)
	held, err := w.p.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer held.Rollback(context.Background()) //nolint:errcheck // committed below
	for _, sql := range []string{
		`SELECT 1 FROM backups.repository_leases WHERE id=$1 FOR UPDATE`,
		`DELETE FROM backups.repository_lease_events WHERE lease_id=$1`,
		`DELETE FROM backups.repository_leases WHERE id=$1`,
	} {
		if _, err := held.Exec(t.Context(), sql, id); err != nil {
			t.Fatal(err)
		}
	}
	done := make(chan error, 1)
	go func() {
		ack, err := w.p.App.NodeLink.ProcessOperation(context.Background(), w.node, 1, &daemonv1.OperationEvent{Seq: 1, Epoch: 1, Event: &daemonv1.OperationEvent_Lease{Lease: &daemonv1.LeaseEvent{
			RepositoryId: r.ID, AttemptId: id, Epoch: 1, Kind: daemonv1.LeaseEventKind_LEASE_EVENT_KIND_ENDED, At: timestamppb.New(w.p.Clock.Now()), ProcessEnded: true,
		}}})
		if err == nil && ack.GetSeq() != 1 {
			t.Error("the event is not acknowledged")
		}
		done <- err
	}()
	paneltest.Eventually(t, 10*time.Second, "the event waits", func() bool {
		return w.str(t, `SELECT count(*)::text FROM pg_stat_activity WHERE datname=current_database() AND wait_event_type='Lock'`) == "1"
	})
	if err := held.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := paneltest.Outcome(t, done); err != nil {
		t.Errorf("the event failed: %v", err)
	}
	if got := w.leaseCount(t, id); got != "0 0" {
		t.Errorf("%s leases and events", got)
	}
}
