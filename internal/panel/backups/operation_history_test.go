package backups_test

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"google.golang.org/protobuf/types/known/timestamppb"

	openapi "github.com/halvo/halvo/gen/openapi"
	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/shared/ids"
)

const day = 24 * time.Hour

func (w *world) sweep(t *testing.T) {
	t.Helper()
	if err := w.s.SweepOperations(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := w.s.PruneHistory(t.Context()); err != nil {
		t.Fatal(err)
	}
}

// settledCommands copies a command n times in a final state, settled at an age.
func (w *world) settledCommands(t *testing.T, command, prefix, state string, n int, age time.Duration) {
	t.Helper()
	at := w.p.Clock.Now().Add(-age)
	w.exec(t, `INSERT INTO backups.operation_commands(id,repository_id,server_id,node_id,epoch,operation,operation_id,attempt_id,state,expires_at,created_at,completed_at)
 SELECT $2||i,repository_id,server_id,node_id,epoch,operation,$2||i,$2||i,$3,$5,$5,$5 FROM backups.operation_commands,generate_series(1,$4::int) i WHERE id=$1`, command, prefix, state, n, at)
}

func (w *world) commandCount(t *testing.T, prefix string) string {
	t.Helper()
	return w.str(t, `SELECT count(*)::text FROM backups.operation_commands WHERE id LIKE $1||'%'`, prefix)
}

// AC-01: a command goes 90 days after it was settled, in batches of a bounded
// number for each sweep. A younger one, an open one and one of an operation
// that is still open stay, whatever their age.
// Task: TASK-0655 AC-01
func TestSettledOperationCommandsAreRemoved(t *testing.T) {
	w := opsWorld(t, 5)
	b := w.createBackup(t, false)
	first := w.deliverBackup(t, b).CommandId
	const age = 90*day + time.Second
	for _, state := range []string{"succeeded", "failed", "fenced"} {
		w.settledCommands(t, first, "old-"+state, state, 1, age)
	}
	w.settledCommands(t, first, "young", "succeeded", 1, 90*day-time.Second)
	// Sent long ago and settled only now: the time counts from the settlement.
	w.settledCommands(t, first, "late", "failed", 1, age)
	w.exec(t, `UPDATE backups.operation_commands SET completed_at=$1 WHERE id='late1'`, w.p.Clock.Now())
	// An old command of the backup that still runs.
	w.settledCommands(t, first, "attempt", "failed", 1, age)
	w.exec(t, `UPDATE backups.operation_commands SET operation_id=$1 WHERE id='attempt1'`, b.Id)
	w.sweep(t)
	for id, want := range map[string]string{"old-": "0", "young": "1", "late": "1", "attempt": "1", first: "1"} {
		if got := w.commandCount(t, id); got != want {
			t.Errorf("%s: %s commands, want %s", id, got, want)
		}
	}
	w.exec(t, `UPDATE backups.backups SET state='failed' WHERE id=$1`, b.Id)
	w.sweep(t)
	if got := w.commandCount(t, "attempt"); got != "0" {
		t.Error("the command of a settled backup stays")
	}

	w.settledCommands(t, first, "many", "succeeded", 10_500, age)
	for _, want := range []string{"500", "0"} {
		w.sweep(t)
		if got := w.commandCount(t, "many"); got != want {
			t.Fatalf("%s commands after a sweep, want %s", got, want)
		}
	}
}

// AC-01: every open operation keeps its commands.
// Task: TASK-0655 AC-01
func TestOpenOperationsKeepTheirCommands(t *testing.T) {
	w := newExportWorld(t)
	download := w.create(t)
	restore, err := w.s.Restore(t.Context(), w.subj, w.server, w.backup.Id, "replace", true)
	if err != nil {
		t.Fatal(err)
	}
	comparison := ids.New(ids.BackupComparison)
	w.exec(t, `INSERT INTO backups.comparisons(id,server_id,backup_id,node_id,hello_session,created_at) SELECT $1,server_id,id,$3,1,$4 FROM backups.backups WHERE id=$2`,
		comparison, w.backup.Id, w.node, w.p.Clock.Now())
	template := w.str(t, `SELECT id FROM backups.operation_commands WHERE operation_id=$1`, w.backup.Id)
	for operation, id := range map[string]string{"download": download, "restore": restore.Id, "compare": comparison} {
		w.settledCommands(t, template, operation, "failed", 1, 91*day)
		w.exec(t, `UPDATE backups.operation_commands SET operation=$2,operation_id=$3 WHERE id=$1`, operation+"1", operation, id)
	}
	w.sweep(t)
	for _, operation := range []string{"download", "restore", "compare"} {
		if w.commandCount(t, operation) != "1" {
			t.Errorf("the command of an open %s is gone", operation)
		}
	}
	w.exec(t, `UPDATE backups.restores SET state='failed',finished_at=$2 WHERE id=$1`, restore.Id, w.p.Clock.Now())
	w.exec(t, `UPDATE backups.comparisons SET state='failed' WHERE id=$1`, comparison)
	w.exec(t, `DELETE FROM backups.downloads WHERE id=$1`, download)
	w.sweep(t)
	for _, operation := range []string{"download", "restore", "compare"} {
		if w.commandCount(t, operation) != "0" {
			t.Errorf("the command of a settled %s stays", operation)
		}
	}
}

// nodeWorld is opsWorld with a server on a node that sends its own Hello.
func nodeWorld(t *testing.T) (*world, *paneltest.Daemon) {
	t.Helper()
	w := opsWorld(t, 5)
	d := w.p.EnrollNode("history")
	d.MustHello(t)
	w.node = d.NodeID
	w.server, _ = w.p.CreateServer(w.cookie, w.node, w.subj.UserID)
	w.exec(t, `UPDATE servers.servers SET provisioning='ready',install_state='skipped',runtime_state='offline',backup_limit=5 WHERE id=$1`, w.server)
	return w, d
}

func (w *world) backupState(t *testing.T, b openapi.Backup) string {
	t.Helper()
	return w.str(t, `SELECT state||' '||attempts||' '||coalesce(error_code,'-') FROM backups.backups WHERE id=$1`, b.Id)
}

func (w *world) interrupted(cmd *daemonv1.Command) *daemonv1.CommandStatus {
	res := paneltest.ResultMsg(cmd.CommandId, "backup_interrupted")
	res.CompletedAt = timestamppb.New(w.p.Clock.Now())
	return &daemonv1.CommandStatus{CommandId: cmd.CommandId, AttemptId: cmd.GetBackupServer().AttemptId, Fenced: true, Result: res}
}

// AC-01: a node that was off for weeks reports the attempt it had to end on
// its return. The panel settled it long before and still has the command, also
// when a restored dump made every row two months older. Once the command is
// gone, the same report changes nothing either, and what else the Hello and
// the stream report still counts.
// Task: TASK-0655 AC-01
func TestLateReportsAfterTheHistory(t *testing.T) {
	w, d := nodeWorld(t)
	b := w.createBackup(t, false)
	cmd := w.deliverBackup(t, b)
	w.p.Clock.Advance(55 * time.Hour) // the longest lease is over
	w.sweep(t)
	settled := w.backupState(t, b)
	if settled == "running 1 -" || w.str(t, `SELECT state FROM backups.operation_commands WHERE id=$1`, cmd.CommandId) != "failed" {
		t.Fatalf("the attempt of the lost node is not settled: %s", settled)
	}
	report := func(when, commands string) {
		t.Helper()
		if _, err := d.Hello(nil, []*daemonv1.CommandStatus{w.interrupted(cmd)}); err != nil {
			t.Fatalf("%s: %v", when, err)
		}
		for _, msg := range []*daemonv1.ConnectRequest{
			paneltest.Accepted(cmd.CommandId, w.p.Clock.Now().Add(time.Hour)),
			{Msg: &daemonv1.ConnectRequest_CommandResult{CommandResult: w.interrupted(cmd).Result}},
		} {
			if _, err := w.p.App.NodeLink.Process(t.Context(), w.node, 1, msg); err != nil {
				t.Fatalf("%s: %v", when, err)
			}
		}
		if got := w.backupState(t, b); got != settled {
			t.Errorf("%s: the backup is %s, was %s", when, got, settled)
		}
		if got := w.commandCount(t, cmd.CommandId); got != commands {
			t.Errorf("%s: %s commands, want %s", when, got, commands)
		}
	}
	w.p.Clock.Advance(21 * day)
	w.sweep(t)
	report("after three weeks", "1")
	w.p.Clock.Advance(60 * day)
	w.sweep(t)
	report("with the age of a dump", "1")
	w.p.Clock.Advance(9*day + time.Minute)
	w.sweep(t)
	report("after the retention", "0")

	w.exec(t, `SELECT activity.ensure_partition(date_trunc('month', $1::timestamptz)::date)`, w.p.Clock.Now())
	next := w.createBackup(t, false)
	fresh := w.deliverBackup(t, next)
	if _, err := d.Hello(nil, []*daemonv1.CommandStatus{w.interrupted(cmd), w.interrupted(fresh)}); err != nil {
		t.Fatal(err)
	}
	if got := w.str(t, `SELECT state FROM backups.operation_commands WHERE id=$1`, fresh.CommandId); got != "failed" {
		t.Errorf("the other report of the Hello left its command %s", got)
	}
}

// AC-01: the second attempt of a backup has a command of its own. The first
// one may be gone while the second runs in no case, and a late result of the
// first never reaches the second.
// Task: TASK-0655 AC-01
func TestSecondAttemptAfterTheHistory(t *testing.T) {
	w, d := nodeWorld(t)
	b := w.createBackup(t, false)
	first := w.deliverBackup(t, b)
	w.exec(t, `UPDATE backups.repository_leases SET confirmed_deadline=$2 WHERE id=(SELECT lease_id FROM backups.operation_commands WHERE id=$1)`, first.CommandId, w.p.Clock.Now().Add(-3*time.Minute))
	w.exec(t, `UPDATE backups.operation_commands SET execution_deadline=$2 WHERE id=$1`, first.CommandId, w.p.Clock.Now().Add(-time.Second))
	w.sweep(t)
	second := w.deliverBackup(t, b)
	if second.CommandId == first.CommandId || w.backupState(t, b) != "running 2 -" {
		t.Fatalf("no second attempt: %s", w.backupState(t, b))
	}
	// As old as a restored dump may make it: the backup is open, so it stays.
	w.exec(t, `UPDATE backups.operation_commands SET expires_at=$2,completed_at=$2 WHERE id=$1`, first.CommandId, w.p.Clock.Now().Add(-100*day))
	for _, want := range []string{"1", "0"} {
		w.sweep(t)
		if got := w.commandCount(t, first.CommandId); got != want {
			t.Fatalf("%s commands of the first attempt, want %s", got, want)
		}
		before := w.backupState(t, b)
		if _, err := d.Hello(nil, []*daemonv1.CommandStatus{w.interrupted(first)}); err != nil {
			t.Fatal(err)
		}
		if got := w.backupState(t, b); got != before {
			t.Fatalf("the first attempt changed the second: %s, was %s", got, before)
		}
		if want == "1" {
			w.succeedBackup(t, w.get(t, b), second, false)
		}
	}
}

func (w *world) get(t *testing.T, b openapi.Backup) openapi.Backup {
	t.Helper()
	got, err := w.s.Get(t.Context(), w.subj, w.server, b.Id)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

// AC-01: a report that waits for a command which the sweep removes finds none
// and does not fail its Hello. The sweep itself never waits for a report.
// Task: TASK-0655 AC-01
func TestHistoryRacesReport(t *testing.T) {
	w, d := nodeWorld(t)
	ctx := context.Background()
	b := w.createBackup(t, false)
	cmd := w.deliverBackup(t, b)
	w.exec(t, `UPDATE backups.backups SET state='failed' WHERE id=$1`, b.Id)
	old := w.p.Clock.Now().Add(-91 * day)
	w.exec(t, `UPDATE backups.operation_commands SET state='failed',expires_at=$2,completed_at=$2 WHERE id=$1`, cmd.CommandId, old)
	w.settledCommands(t, cmd.CommandId, "other", "failed", 1, 91*day)

	held, err := w.p.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer held.Rollback(ctx) //nolint:errcheck // rolled back below
	if _, err := held.Exec(ctx, `SELECT 1 FROM backups.operation_commands WHERE id=$1 FOR UPDATE`, cmd.CommandId); err != nil {
		t.Fatal(err)
	}
	limited, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if err := w.s.PruneHistory(limited); err != nil {
		t.Fatalf("the sweep waited for a held command: %v", err)
	}
	if w.commandCount(t, "other") != "0" || w.commandCount(t, cmd.CommandId) != "1" {
		t.Error("a held command stopped the sweep, or was removed")
	}
	if _, err := held.Exec(ctx, `DELETE FROM backups.operation_commands WHERE id=$1`, cmd.CommandId); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := d.Hello(nil, []*daemonv1.CommandStatus{w.interrupted(cmd)})
		done <- err
	}()
	paneltest.Eventually(t, 10*time.Second, "the Hello waits", func() bool {
		return w.str(t, `SELECT count(*)::text FROM pg_stat_activity WHERE datname=current_database() AND wait_event_type='Lock'`) == "1"
	})
	if err := held.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := paneltest.Outcome(t, done); err != nil {
		t.Errorf("Hello: %v", err)
	}
}

// AC-01: the limit of downloads counts a lease of the longest duration until
// its very end.
// Task: TASK-0655 AC-01
func TestDownloadLimitCountsTheLongestLease(t *testing.T) {
	w := newExportWorld(t)
	id, _ := w.building(t)
	const longest = 54 * time.Hour
	w.create(t)
	for _, c := range []struct {
		since time.Duration
		want  int
	}{{2*time.Minute - time.Second, http.StatusTooManyRequests}, {2*time.Minute + time.Second, http.StatusAccepted}} {
		expired := w.p.Clock.Now().Add(-longest - c.since)
		w.exec(t, `UPDATE backups.repository_leases SET max_duration_seconds=$2,command_expires_at=$3,confirmed_deadline=NULL WHERE attempt_id=$1`, id, int64(longest/time.Second), expired)
		w.exec(t, `UPDATE backups.operation_commands SET expires_at=$2 WHERE operation_id=$1`, id, expired)
		res := w.p.Do(paneltest.Request{Method: http.MethodPost, Path: strings.TrimSuffix(w.path(""), "s/"), Cookie: w.cookie})
		if res.Status != c.want {
			t.Errorf("%v after the deadline: %d %s, want %d", c.since, res.Status, res.Body, c.want)
		}
	}
}
