package schedules_test

import (
	"strings"
	"testing"

	genactivity "github.com/halvo/halvo/gen/activity"
	openapi "github.com/halvo/halvo/gen/openapi"
	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/activity/activitytest"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/schedules"
)

// SPEC-0008 D3, D5, D6, D9 (TASK-0072): the schedule and task writes
// record their events with the owner as actor and the names of the
// changed fields; a manual execution records server:schedule.execute and
// the finished run server:schedule.run; the scheduled console command and
// power action are recorded by the panel with source schedule and the
// command's length only (D39); a deleted schedule records its name.
func TestScheduleEventsRecorded(t *testing.T) {
	w := setup(t)
	owner := activitytest.Actor(genactivity.UserActor, w.owner.ID)
	secret := "say do-not-record-" + strings.Repeat("x", 8)
	v := w.save("@daily", []any{command(1, secret, 0, false), power(2, "stop", 0, false)})
	sched := activitytest.HasSubject("schedule", v.ID)
	activitytest.AssertOne(t, w.p.Pool, genactivity.ServerScheduleCreate, activitytest.Server(w.server), sched, owner, activitytest.Props(map[string]any{"name": "Nightly"}))

	if res := w.request(w.cookie, "PATCH", "/"+v.ID, map[string]any{"name": "Weekly", "cron": "@weekly"}); res.Status != 200 {
		t.Fatalf("update: %d %s", res.Status, res.Body)
	}
	activitytest.AssertOne(t, w.p.Pool, genactivity.ServerScheduleUpdate, sched, owner, activitytest.Props(map[string]any{"changed": []string{"name", "cron"}}))
	if res := w.request(w.cookie, "PATCH", "/"+v.ID, map[string]any{"name": "Weekly"}); res.Status != 200 {
		t.Fatalf("no-op update: %d %s", res.Status, res.Body)
	}
	if n := activitytest.Count(t, w.p.Pool, genactivity.ServerScheduleUpdate); n != 1 {
		t.Fatalf("%d update events, a no-op update records nothing", n)
	}

	// Tasks: create, update (changed names), delete.
	res := w.request(w.cookie, "POST", "/"+v.ID+"/tasks", power(5, "restart", 0, false))
	if res.Status != 201 {
		t.Fatalf("task create: %d %s", res.Status, res.Body)
	}
	var created schedules.Task
	res.JSON(t, &created)
	task := activitytest.HasSubject("task", created.ID)
	activitytest.AssertOne(t, w.p.Pool, genactivity.ServerTaskCreate, sched, task, owner, activitytest.Props(map[string]any{"action": "power", "sequence": 5}))
	if res := w.request(w.cookie, "PATCH", "/"+v.ID+"/tasks/"+created.ID, map[string]any{"offset_seconds": 30, "continue_on_failure": true}); res.Status != 200 {
		t.Fatalf("task update: %d %s", res.Status, res.Body)
	}
	activitytest.AssertOne(t, w.p.Pool, genactivity.ServerTaskUpdate, sched, task, activitytest.Props(map[string]any{"action": "power", "sequence": 5,
		"changed": []string{"offset_seconds", "continue_on_failure"}}))
	if res := w.request(w.cookie, "DELETE", "/"+v.ID+"/tasks/"+created.ID, nil); res.Status != 204 {
		t.Fatalf("task delete: %d %s", res.Status, res.Body)
	}
	activitytest.AssertOne(t, w.p.Pool, genactivity.ServerTaskDelete, sched, task, activitytest.Props(map[string]any{"action": "power", "sequence": 5}))

	// A manual run: execute, the console step, the power step, the run.
	r := w.run(v)
	activitytest.AssertOne(t, w.p.Pool, genactivity.ServerScheduleExecute, sched, owner, activitytest.Props(map[string]any{"run_id": r.ID}))
	w.advance(r.ID)
	activitytest.AssertOne(t, w.p.Pool, genactivity.ServerConsoleCommand, activitytest.Server(w.server), owner,
		activitytest.Props(map[string]any{"command_id": w.effect(r.ID, 1), "length": len(secret), "source": "schedule"}))
	w.result(w.effect(r.ID, 1), "", daemonv1.ConsoleWriteState_CONSOLE_WRITE_STATE_WRITTEN)
	w.advance(r.ID)
	w.advance(r.ID)
	activitytest.AssertOne(t, w.p.Pool, genactivity.ServerPowerStop, activitytest.Server(w.server), owner, activitytest.Props(map[string]any{"command_id": w.effect(r.ID, 2), "source": "schedule"}))
	w.result(w.effect(r.ID, 2), "", 0)
	w.advance(r.ID)
	if w.state(r.ID) != "succeeded" {
		t.Fatalf("run %s", w.state(r.ID))
	}
	activitytest.AssertOne(t, w.p.Pool, genactivity.ServerScheduleRun, sched, activitytest.Actor(genactivity.SystemActor, ""),
		activitytest.Props(map[string]any{"run_id": r.ID, "kind": "manual", "state": "succeeded", "failed_steps": 0}))

	if res := w.request(w.cookie, "DELETE", "/"+v.ID, nil); res.Status != 204 {
		t.Fatalf("delete: %d %s", res.Status, res.Body)
	}
	activitytest.AssertOne(t, w.p.Pool, genactivity.ServerScheduleDelete, sched, owner, activitytest.Props(map[string]any{"name": "Weekly"}))
	for _, e := range activitytest.Events(t, w.p.Pool, "") {
		if strings.Contains(e.Raw, "do-not-record") {
			t.Fatalf("a console line in %s", e)
		}
	}
}

// SPEC-0008 D5: a run whose authority lost a permission pauses the
// schedule (server:schedule.paused with the reason) and the failed run is
// server:schedule.run with its failed step.
func TestSchedulePausedRecorded(t *testing.T) {
	w := setup(t)
	user := w.p.CreateUser("sub", false)
	w.member(user, "server.schedules.update", "server.power.restart", "server.schedules.read")
	v := w.save("@daily", []any{power(1, "restart", 0, true)})
	if res := w.request(w.p.Login(user), "PATCH", "/"+v.ID, map[string]string{"name": "sub authority"}); res.Status != 200 {
		t.Fatal(string(res.Body))
	}
	r := w.run(v)
	w.member(user, "server.schedules.update", "server.schedules.read")
	w.advance(r.ID)
	if w.state(r.ID) != "failed" {
		t.Fatalf("run %s", w.state(r.ID))
	}
	sched := activitytest.HasSubject("schedule", v.ID)
	activitytest.AssertOne(t, w.p.Pool, genactivity.ServerSchedulePaused, sched, activitytest.Server(w.server), activitytest.Actor(genactivity.SystemActor, ""),
		activitytest.Props(map[string]any{"reason": "schedule_authority_lost"}))
	activitytest.AssertOne(t, w.p.Pool, genactivity.ServerScheduleRun, sched, activitytest.Props(map[string]any{"run_id": r.ID, "kind": "manual", "state": "failed", "failed_steps": 1}))
	activitytest.AssertOne(t, w.p.Pool, genactivity.ServerScheduleUpdate, sched, activitytest.Actor(genactivity.UserActor, user.ID), activitytest.Props(map[string]any{"changed": []string{"name"}}))
}

// TASK-0063 follow-up (filled by TASK-0072): Server.schedule_count is the
// number of the server's schedules.
func TestServerScheduleCount(t *testing.T) {
	w := setup(t)
	count := func() int64 {
		t.Helper()
		res := w.p.Do(paneltest.Request{Method: "GET", Path: "/api/client/servers/" + w.server, Cookie: w.cookie})
		var srv openapi.Server
		res.JSON(t, &srv)
		if res.Status != 200 || srv.ScheduleCount == nil {
			t.Fatalf("server %d %s", res.Status, res.Body)
		}
		return *srv.ScheduleCount
	}
	if n := count(); n != 0 {
		t.Fatalf("schedule_count %d before any schedule", n)
	}
	first := w.save("@daily", []any{power(1, "stop", 0, false)})
	w.save("@weekly", []any{power(1, "stop", 0, false)})
	if n := count(); n != 2 {
		t.Fatalf("schedule_count %d, want 2", n)
	}
	if res := w.request(w.cookie, "DELETE", "/"+first.ID, nil); res.Status != 204 {
		t.Fatalf("delete: %d %s", res.Status, res.Body)
	}
	if n := count(); n != 1 {
		t.Fatalf("schedule_count %d after a delete, want 1", n)
	}
}

// D65 (cross-review H1): a schedule name of 191 two-byte code points (382
// bytes) is within the API bound; create and delete both succeed and
// their events hold the name cut at a code point boundary.
func TestScheduleMultibyteNameRecorded(t *testing.T) {
	w := setup(t)
	name := strings.Repeat("ä", 191)
	res := w.request(w.cookie, "POST", "", map[string]any{"name": name, "cron": "@daily", "tasks": []any{power(1, "stop", 0, false)}})
	if res.Status != 201 {
		t.Fatalf("create: %d %s", res.Status, res.Body)
	}
	var v schedules.Schedule
	res.JSON(t, &v)
	cut := strings.Repeat("ä", 95)
	activitytest.AssertOne(t, w.p.Pool, genactivity.ServerScheduleCreate, activitytest.HasSubject("schedule", v.ID), activitytest.Props(map[string]any{"name": cut}))
	if res := w.request(w.cookie, "DELETE", "/"+v.ID, nil); res.Status != 204 {
		t.Fatalf("delete: %d %s", res.Status, res.Body)
	}
	activitytest.AssertOne(t, w.p.Pool, genactivity.ServerScheduleDelete, activitytest.HasSubject("schedule", v.ID), activitytest.Props(map[string]any{"name": cut}))
}
