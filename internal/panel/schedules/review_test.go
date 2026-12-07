package schedules_test

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/riverqueue/river"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/schedules"
	"github.com/halvo/halvo/internal/panel/servers"
	"github.com/halvo/halvo/internal/shared/ids"
)

func seedDue(w *world, n int) []string {
	w.t.Helper()
	server := w.server
	rootCookie := ""
	out := make([]string, 0, n)
	for i := range n {
		if i > 0 && i%20 == 0 {
			if rootCookie == "" {
				rootCookie = w.p.Login(w.root)
			}
			server, _ = w.p.CreateServer(rootCookie, w.d.NodeID, w.owner.ID)
		}
		id := ids.New(ids.Schedule)
		w.exec(`INSERT INTO schedules.schedules(id,server_id,name,cron,timezone,active,only_when_online,authority_user_id,next_run_at,created_at,updated_at) VALUES($1,$2,'due','* * * * *','UTC',true,false,$3,$4,$5,$5)`, id, server, w.owner.ID, w.p.Clock.Now().Add(-time.Minute), w.p.Clock.Now())
		out = append(out, id)
	}
	return out
}

type poisonScheduleInserter struct {
	inner servers.Inserter
	id    string
}

func (p poisonScheduleInserter) InsertTx(ctx context.Context, tx pgx.Tx, args river.JobArgs, opts *river.InsertOpts) error {
	if run, ok := args.(schedules.RunArgs); ok {
		var schedule string
		if err := tx.QueryRow(ctx, `SELECT schedule_ref FROM schedules.runs WHERE id=$1`, run.RunID).Scan(&schedule); err != nil {
			return err
		}
		if schedule == p.id {
			_, err := tx.Exec(ctx, `SELECT 1/0`)
			return err
		}
	}
	return p.inner.InsertTx(ctx, tx, args, opts)
}

func TestDispatchIsolatesInvalidZoneCronAndSQLFailure(t *testing.T) {
	w := setup(t)
	all := seedDue(w, 13)
	w.exec(`UPDATE schedules.schedules SET timezone='Not/AZone' WHERE id=$1`, all[0])
	w.exec(`UPDATE schedules.schedules SET cron='invalid' WHERE id=$1`, all[1])
	w.s.Inserter = poisonScheduleInserter{inner: w.s.Inserter, id: all[2]}
	if err := w.s.Dispatch(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := w.count(`SELECT count(*) FROM schedules.runs WHERE state='queued'`); got != 10 {
		t.Fatalf("healthy dispatched %d/10", got)
	}
	for i, want := range []string{"urn:halvo:problem:validation_failed", "urn:halvo:problem:cron_invalid", "urn:halvo:problem:internal"} {
		if got := w.text(`SELECT dispatch_error_type FROM schedules.schedules WHERE id=$1 AND NOT active AND last_run_state='failed'`, all[i]); got != want {
			t.Fatalf("failure %d: %s", i, got)
		}
		if w.count(`SELECT count(*) FROM schedules.runs WHERE schedule_ref=$1`, all[i]) != 0 {
			t.Fatal("failed savepoint leaked a run")
		}
	}
	if err := w.s.Dispatch(t.Context()); err != nil {
		t.Fatal(err)
	}
	if w.count(`SELECT count(*) FROM schedules.runs`) != 10 {
		t.Fatal("paused poison ran again")
	}
}

func TestDispatchDrainsMoreThanOneBatch(t *testing.T) {
	w := setup(t)
	seedDue(w, 137)
	if err := w.s.Dispatch(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := w.count(`SELECT count(*) FROM schedules.runs WHERE state='queued'`); got != 137 {
		t.Fatalf("dispatched %d/137", got)
	}
	if err := w.s.Dispatch(t.Context()); err != nil {
		t.Fatal(err)
	}
	if w.count(`SELECT count(*) FROM schedules.runs`) != 137 {
		t.Fatal("drained slot repeated")
	}
}

func TestDispatchSearchMissRetriesOnlyItsSchedule(t *testing.T) {
	w := setup(t)
	all := seedDue(w, 2)
	w.exec(`UPDATE schedules.schedules SET cron='0 0 30 2 *' WHERE id=$1`, all[0])
	if err := w.s.Dispatch(t.Context()); err != nil {
		t.Fatal(err)
	}
	if w.count(`SELECT count(*) FROM schedules.schedules WHERE id=$1 AND active AND next_run_at=$2 AND dispatch_error_type='urn:halvo:problem:cron_invalid' AND last_run_state='failed'`, all[0], w.p.Clock.Now().Add(time.Minute)) != 1 {
		t.Fatal("cron budget/no-match miss did not get a per-row retry")
	}
	if w.count(`SELECT count(*) FROM schedules.runs WHERE schedule_id=$1 AND state='queued'`, all[1]) != 1 {
		t.Fatal("search miss blocked healthy schedule")
	}
}

// AC: SPEC-0007 AC-04
func TestDispatchThreeHourOutageWithoutActiveRun(t *testing.T) {
	w := setup(t)
	all := seedDue(w, 1)
	w.p.Clock.Advance(3 * time.Hour)
	if err := w.s.Dispatch(t.Context()); err != nil {
		t.Fatal(err)
	}
	if w.count(`SELECT count(*) FROM schedules.runs WHERE schedule_id=$1 AND state='queued' AND scheduled_for=$2`, all[0], w.p.Clock.Now()) != 1 {
		t.Fatal("did not reserve exactly the latest missed minute")
	}
	if w.count(`SELECT count(*) FROM schedules.runs`) != 1 {
		t.Fatal("replayed outage slots")
	}
}

func TestRenamePreservesDueSlotAndLocalIsRejected(t *testing.T) {
	w := setup(t)
	v := w.save("* * * * *", []any{})
	w.p.Clock.Advance(75 * time.Second)
	res := w.request(w.cookie, "PATCH", "/"+v.ID, map[string]any{"name": "rename", "only_when_online": true})
	if res.Status != 200 {
		t.Fatal(string(res.Body))
	}
	var next time.Time
	if err := w.p.Pool.QueryRow(t.Context(), `SELECT next_run_at FROM schedules.schedules WHERE id=$1`, v.ID).Scan(&next); err != nil {
		t.Fatal(err)
	}
	if !next.Equal(*v.Next) {
		t.Fatal("rename dropped due slot")
	}
	if err := w.s.Dispatch(t.Context()); err != nil {
		t.Fatal(err)
	}
	if w.count(`SELECT count(*) FROM schedules.runs WHERE schedule_id=$1 AND scheduled_for=$2`, v.ID, *v.Next) != 1 {
		t.Fatal("renamed due slot was missed")
	}
	res = w.request(w.cookie, "PATCH", "/"+v.ID, map[string]string{"timezone": "Local"})
	if res.Status != 422 {
		t.Fatalf("Local accepted: %d %s", res.Status, res.Body)
	}
	if _, err := w.s.Preview(t.Context(), w.sub, "@daily", "Local"); err == nil {
		t.Fatal("Local preview accepted")
	}
	w.exec(`UPDATE schedules.schedules SET timezone='Local' WHERE id=$1`, v.ID)
	if res := w.request(w.cookie, "PATCH", "/"+v.ID, map[string]string{"timezone": "Local"}); res.Status != 422 {
		t.Fatal("unchanged legacy Local was accepted")
	}
}

func TestDeleteStopsFutureStepsAndRecordsLinkedOutcome(t *testing.T) {
	for _, linked := range []bool{false, true} {
		name := "waiting"
		if linked {
			name = "linked"
		}
		t.Run(name, func(t *testing.T) {
			w := setup(t)
			offset := 600
			if linked {
				offset = 0
			}
			v := w.save("@daily", []any{command(1, "list", offset, false), power(2, "stop", 600, false)})
			r := w.run(v)
			if linked {
				w.advance(r.ID)
			}
			res := w.request(w.cookie, "DELETE", "/"+v.ID, nil)
			if res.Status != 204 {
				t.Fatal(string(res.Body))
			}
			if w.state(r.ID) != "skipped_deleted" || w.step(r.ID, 1) != "skipped" || w.step(r.ID, 2) != "skipped" {
				t.Fatal("delete left an active run")
			}
			if linked {
				effect := w.effect(r.ID, 1)
				w.result(effect, "", daemonv1.ConsoleWriteState_CONSOLE_WRITE_STATE_WRITTEN)
				w.advance(r.ID)
				if w.step(r.ID, 1) != "succeeded" {
					t.Fatal("linked outcome was not recorded")
				}
			}
			w.p.Clock.Advance(20 * time.Minute)
			w.advance(r.ID)
			if w.state(r.ID) != "skipped_deleted" || w.step(r.ID, 2) != "skipped" || w.count(`SELECT count(*) FROM servers.commands WHERE id=$1`, w.effect(r.ID, 2)) != 0 {
				t.Fatal("deleted run started a later step")
			}
			if !linked && w.count(`SELECT count(*) FROM servers.commands WHERE id=$1`, w.effect(r.ID, 1)) != 0 {
				t.Fatal("deleted waiting effect started")
			}
		})
	}
}

// AC: SPEC-0007 AC-20
func TestConsoleLostIsUncertainWithoutReplayAndLateResultIsFenced(t *testing.T) {
	w := setup(t)
	v := w.save("@daily", []any{command(1, "list", 0, false), power(2, "stop", 0, false)})
	r := w.run(v)
	w.advance(r.ID)
	effect := w.effect(r.ID, 1)
	w.exec(`UPDATE servers.commands SET status='failed',error_code='command_lost',completed_at=$2 WHERE id=$1`, effect, w.p.Clock.Now())
	w.advance(r.ID)
	if w.step(r.ID, 1) != "uncertain" || w.state(r.ID) != "failed" {
		t.Fatal("lost console was not uncertain")
	}
	w.advance(r.ID)
	if w.count(`SELECT count(*) FROM servers.commands WHERE id=$1`, effect) != 1 {
		t.Fatal("lost console replayed")
	}
	w.result(effect, "", daemonv1.ConsoleWriteState_CONSOLE_WRITE_STATE_WRITTEN)
	w.advance(r.ID)
	if w.step(r.ID, 1) != "uncertain" || w.step(r.ID, 2) != "skipped" || w.text(`SELECT console_state FROM servers.commands WHERE id=$1`, effect) != "written" {
		t.Fatal("late lost-command result escaped the fence")
	}
}
