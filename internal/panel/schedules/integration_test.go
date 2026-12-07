package schedules_test

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"
	"google.golang.org/protobuf/types/known/timestamppb"

	genactivity "github.com/halvo/halvo/gen/activity"
	apierrors "github.com/halvo/halvo/gen/errors"
	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/activity/activitytest"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/platform/clock"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/panel/schedules"
	"github.com/halvo/halvo/internal/shared/ids"
)

type world struct {
	t              *testing.T
	p              *paneltest.Panel
	d              *paneltest.Daemon
	owner, root    paneltest.User
	cookie, server string
	sub            authz.Subject
	s              *schedules.Service
}

func setup(t *testing.T) *world {
	t.Helper()
	return setupAt(t, paneltest.Epoch)
}
func setupAt(t *testing.T, start time.Time) *world {
	t.Helper()
	p := paneltest.New(t, paneltest.Options{Clock: clock.NewManual(start)})
	root, owner := p.CreateUser("root", true), p.CreateUser("owner", false)
	d := p.EnrollNode("schedules")
	d.MustHello(t)
	server, _ := p.CreateServer(p.Login(root), d.NodeID, owner.ID)
	w := &world{t: t, p: p, d: d, root: root, owner: owner, cookie: p.Login(owner), server: server, sub: authz.Subject{UserID: owner.ID}, s: p.App.Schedules}
	w.exec(`UPDATE servers.servers SET provisioning='ready',install_state='skipped',runtime_state='running',backup_limit=2 WHERE id=$1`, server)
	return w
}
func (w *world) exec(q string, args ...any) {
	w.t.Helper()
	if _, err := w.p.Pool.Exec(w.t.Context(), q, args...); err != nil {
		w.t.Fatal(err)
	}
}
func (w *world) count(q string, args ...any) int {
	w.t.Helper()
	var n int
	if err := w.p.Pool.QueryRow(w.t.Context(), q, args...).Scan(&n); err != nil {
		w.t.Fatal(err)
	}
	return n
}
func (w *world) text(q string, args ...any) string {
	w.t.Helper()
	var s string
	if err := w.p.Pool.QueryRow(w.t.Context(), q, args...).Scan(&s); err != nil {
		w.t.Fatal(err)
	}
	return s
}
func (w *world) request(cookie, method, suffix string, body any) paneltest.Response {
	return w.p.Do(paneltest.Request{Method: method, Path: "/api/client/servers/" + w.server + "/schedules" + suffix, Cookie: cookie, Body: body})
}
func (w *world) save(expr string, tasks []any) schedules.Schedule {
	w.t.Helper()
	w.exec(`DELETE FROM platform.rate_counters`)
	res := w.request(w.cookie, "POST", "", map[string]any{"name": "Nightly", "cron": expr, "tasks": tasks})
	if res.Status != 201 {
		w.t.Fatalf("create: %d %s", res.Status, res.Body)
	}
	var v schedules.Schedule
	res.JSON(w.t, &v)
	return v
}
func task(seq int, action string, payload any, offset int, cont bool) any {
	return map[string]any{"sequence": seq, "action": action, "payload": payload, "offset_seconds": offset, "continue_on_failure": cont}
}
func power(seq int, action string, offset int, cont bool) any {
	return task(seq, "power", map[string]string{"power": action}, offset, cont)
}
func command(seq int, line string, offset int, cont bool) any {
	return task(seq, "command", map[string]string{"command": line}, offset, cont)
}
func backup(seq int, cont bool) any {
	return task(seq, "backup", map[string]any{"backup": map[string]any{}}, 0, cont)
}
func (w *world) run(v schedules.Schedule) schedules.Run {
	w.t.Helper()
	r, err := w.s.Execute(w.t.Context(), w.sub, w.server, v.ID)
	if err != nil {
		w.t.Fatal(err)
	}
	return r
}
func (w *world) advance(id string) time.Duration {
	w.t.Helper()
	wait, err := w.s.Advance(w.t.Context(), id)
	if err != nil {
		w.t.Fatal(err)
	}
	return wait
}
func (w *world) effect(run string, seq int) string {
	return w.text(`SELECT effect_id FROM schedules.run_steps WHERE run_id=$1 AND sequence=$2`, run, seq)
}
func (w *world) step(run string, seq int) string {
	return w.text(`SELECT state FROM schedules.run_steps WHERE run_id=$1 AND sequence=$2`, run, seq)
}
func (w *world) state(run string) string {
	return w.text(`SELECT state FROM schedules.runs WHERE id=$1`, run)
}
func (w *world) result(effect, code string, console daemonv1.ConsoleWriteState) {
	w.t.Helper()
	res := paneltest.ResultMsg(effect, code)
	res.CompletedAt = timestamppb.New(w.p.Clock.Now())
	if console != daemonv1.ConsoleWriteState_CONSOLE_WRITE_STATE_UNSPECIFIED {
		n := uint32(0)
		if console == daemonv1.ConsoleWriteState_CONSOLE_WRITE_STATE_WRITTEN {
			n = 5
		}
		res.Console = &daemonv1.ConsoleCommandOutcome{State: console, BytesWritten: n}
	}
	if err := db.InTx(w.t.Context(), w.p.Pool, func(tx pgx.Tx) error {
		_, err := w.p.App.Servers.ApplyResult(w.t.Context(), tx, w.d.NodeID, res)
		return err
	}); err != nil {
		w.t.Fatal(err)
	}
}
func (w *world) member(user paneltest.User, perms ...string) {
	w.exec(`INSERT INTO authz.subusers(id,server_id,user_id,permissions,created_at,updated_at) VALUES($1,$2,$3,$4,$5,$5) ON CONFLICT(server_id,user_id) DO UPDATE SET permissions=EXCLUDED.permissions`, ids.New(ids.Subuser), w.server, user.ID, perms, w.p.Clock.Now())
}

// AC: SPEC-0007 AC-03
// AC: SPEC-0007 AC-26
func TestCRUDValidationPermissionsAndPreview(t *testing.T) {
	w := setup(t)
	v := w.save("@daily", []any{command(1, "list", 0, false), power(2, "kill", 0, false)})
	if v.Timezone != "UTC" || !v.Active || len(v.Tasks) != 2 || v.Authority != w.owner.ID || v.Next == nil {
		t.Fatalf("defaults %+v", v)
	}
	for _, tc := range []struct {
		body    any
		pointer string
	}{
		{map[string]any{"cron": "0 0 30 2 *"}, "/cron"}, {map[string]any{"timezone": "Not/AZone"}, "/timezone"}, {map[string]any{"name": ""}, "/name"}, {map[string]any{"active": nil}, "/active"},
		{map[string]any{"tasks": []any{command(1, "list", 0, false), power(1, "stop", 0, false)}}, "/tasks/1/sequence"},
		{map[string]any{"tasks": []any{command(1, "a\nb", 0, false)}}, "/tasks/0/payload/command"},
		{map[string]any{"tasks": []any{command(1, strings.Repeat("é", 513), 0, false)}}, "/tasks/0/payload/command"},
		{map[string]any{"tasks": []any{task(1, "power", map[string]string{"command": "x"}, 0, false)}}, "/tasks/0/payload"},
	} {
		res := w.request(w.cookie, "PATCH", "/"+v.ID, tc.body)
		if res.Status != 422 || !strings.Contains(string(res.Body), `"pointer":"`+tc.pointer) {
			t.Fatalf("validation %v: %d %s", tc.body, res.Status, res.Body)
		}
	}
	user := w.p.CreateUser("limited", false)
	cookie := w.p.Login(user)
	w.member(user, "server.schedules.read", "server.schedules.update", "server.schedules.create", "server.console.command")
	before := w.count(`SELECT count(*) FROM schedules.runs`)
	for _, req := range []struct {
		method, suffix string
		body           any
	}{{"PATCH", "/" + v.ID, map[string]any{"name": "takeover"}}, {"PATCH", "/" + v.ID + "/tasks/" + v.Tasks[0].ID, map[string]any{"offset_seconds": 1}}, {"POST", "/" + v.ID + "/execute", nil}, {"POST", "", map[string]any{"name": "forbidden", "cron": "* * * * *", "tasks": []any{power(1, "kill", 0, false)}}}} {
		res := w.request(cookie, req.method, req.suffix, req.body)
		if res.Status != 403 {
			t.Fatalf("missing sibling/action permission: %d %s", res.Status, res.Body)
		}
	}
	if w.count(`SELECT count(*) FROM schedules.runs`) != before || w.text(`SELECT authority_user_id FROM schedules.schedules WHERE id=$1`, v.ID) != w.owner.ID {
		t.Fatal("denial stored state")
	}
	w.member(user, "server.schedules.read", "server.schedules.update", "server.console.command", "server.power.stop")
	res := w.request(cookie, "PATCH", "/"+v.ID, map[string]any{"name": "takeover"})
	if res.Status != 200 {
		t.Fatalf("kill with stop: %d %s", res.Status, res.Body)
	}
	res = w.request(w.cookie, "POST", "/"+v.ID+"/tasks", command(2, "list", 0, false))
	if res.Status != 409 || res.Code() != "conflict" {
		t.Fatalf("duplicate: %d %s", res.Status, res.Body)
	}
	res = w.request(w.cookie, "PATCH", "/"+v.ID+"/tasks/"+v.Tasks[0].ID, map[string]any{"sequence": 2})
	if res.Status != 409 {
		t.Fatalf("duplicate patch %d %s", res.Status, res.Body)
	}
	res = w.request(w.cookie, "DELETE", "/"+v.ID+"/tasks/"+v.Tasks[1].ID, nil)
	if res.Status != 204 {
		t.Fatal(string(res.Body))
	}
	res = w.request(w.cookie, "GET", "/"+v.ID, nil)
	if res.Status != 200 {
		t.Fatal(string(res.Body))
	}
	res = w.request(w.cookie, "DELETE", "/"+v.ID, nil)
	if res.Status != 204 {
		t.Fatal(string(res.Body))
	}
	if res = w.request(w.cookie, "GET", "/"+v.ID, nil); res.Status != 404 {
		t.Fatal("deleted schedule visible")
	}
	for _, zone := range []string{"Etc/GMT+5", "America/Port-au-Prince"} {
		r := w.p.Do(paneltest.Request{Method: "POST", Path: "/api/client/cron/preview", Cookie: w.cookie, Body: map[string]string{"cron": "@daily", "timezone": zone}})
		if r.Status != 200 || !strings.Contains(string(r.Body), zone) {
			t.Fatalf("zone %s: %d %s", zone, r.Status, r.Body)
		}
	}
	for i := 2; i < 30; i++ {
		if _, err := w.s.Preview(t.Context(), w.sub, "@daily", "UTC"); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := w.s.Preview(t.Context(), w.sub, "@daily", "UTC"); problem.CodeOf(err) != apierrors.RateLimited {
		t.Fatalf("preview rate %v", err)
	}
}

// AC: SPEC-0007 AC-03
func TestQuotaConcurrencyAndRate(t *testing.T) {
	w := setup(t)
	for range 19 {
		w.save("@daily", []any{})
	}
	w.exec(`DELETE FROM platform.rate_counters`)
	var wg sync.WaitGroup
	errs := make(chan error, 8)
	start := make(chan struct{})
	for range 8 {
		wg.Go(func() {
			<-start
			res := w.request(w.cookie, "POST", "", map[string]string{"name": "last", "cron": "@daily"})
			if res.Status == 201 {
				errs <- nil
			} else {
				errs <- errors.New(res.Code())
			}
		})
	}
	close(start)
	wg.Wait()
	close(errs)
	ok := 0
	for err := range errs {
		if err == nil {
			ok++
		} else if err.Error() != "schedule_limit_reached" {
			t.Fatal(err)
		}
	}
	if ok != 1 || w.count(`SELECT count(*) FROM schedules.schedules WHERE server_id=$1`, w.server) != 20 {
		t.Fatalf("quota successes %d", ok)
	}
	var id string
	if err := w.p.Pool.QueryRow(t.Context(), `SELECT id FROM schedules.schedules LIMIT 1`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	for seq := 1; seq <= 9; seq++ {
		res := w.request(w.cookie, "POST", "/"+id+"/tasks", command(seq, "list", 0, false))
		if res.Status != 201 {
			t.Fatal(string(res.Body))
		}
	}
	errs = make(chan error, 8)
	start = make(chan struct{})
	for range 8 {
		wg.Go(func() {
			<-start
			res := w.request(w.cookie, "POST", "/"+id+"/tasks", command(10, "list", 0, false))
			if res.Status == 201 {
				errs <- nil
			} else {
				errs <- errors.New(res.Code())
			}
		})
	}
	close(start)
	wg.Wait()
	close(errs)
	ok = 0
	for err := range errs {
		if err == nil {
			ok++
		} else if err.Error() != "schedule_task_limit_reached" {
			t.Fatal(err)
		}
	}
	if ok != 1 {
		t.Fatalf("task quota successes %d", ok)
	}
	w.exec(`DELETE FROM schedules.schedules WHERE server_id=$1`, w.server)
	w.exec(`DELETE FROM platform.rate_counters`)
	for i := 0; i < 3; i++ {
		res := w.request(w.cookie, "POST", "", map[string]string{"name": "rate", "cron": "@daily"})
		want := 201
		if i == 2 {
			want = 429
		}
		if res.Status != want {
			t.Fatalf("rate %d: %d %s", i, res.Status, res.Body)
		}
	}
}

// AC: SPEC-0007 AC-04
// AC: SPEC-0007 AC-19
// AC: SPEC-0007 AC-21
func TestReservationsDispatchCatchupAndSnapshot(t *testing.T) {
	w := setup(t)
	v := w.save("* * * * *", []any{command(1, "list", 60, false)})
	start := make(chan struct{})
	var wg sync.WaitGroup
	errs := make(chan error, 2)
	for range 2 {
		wg.Go(func() { <-start; _, err := w.s.Execute(t.Context(), w.sub, w.server, v.ID); errs <- err })
	}
	close(start)
	wg.Wait()
	close(errs)
	ok := 0
	for err := range errs {
		if err == nil {
			ok++
		} else if problem.CodeOf(err) != apierrors.ScheduleRunning {
			t.Fatal(err)
		}
	}
	if ok != 1 {
		t.Fatalf("manual reservations %d", ok)
	}
	w.p.Clock.Advance(3 * time.Hour)
	if err := w.s.Dispatch(t.Context()); err != nil {
		t.Fatal(err)
	}
	if w.count(`SELECT count(*) FROM schedules.runs WHERE state='skipped_overlap'`) != 1 {
		t.Fatal("waiting reservation did not exclude dispatcher")
	}
	w.exec(`UPDATE schedules.runs SET state='failed' WHERE state='queued'`)
	w.p.Clock.Advance(time.Minute)
	start = make(chan struct{})
	errs = make(chan error, 2)
	second := *w.s
	for _, dispatcher := range []*schedules.Service{w.s, &second} {
		wg.Go(func() { <-start; errs <- dispatcher.Dispatch(t.Context()) })
	}
	close(start)
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	if w.count(`SELECT count(*) FROM schedules.runs WHERE state='queued'`) != 1 {
		t.Fatal("dispatchers duplicated slot")
	}
	if _, err := w.s.Execute(t.Context(), w.sub, w.server, v.ID); problem.CodeOf(err) != apierrors.ScheduleRunning {
		t.Fatalf("manual vs dispatcher %v", err)
	}
	var next, slot time.Time
	if err := w.p.Pool.QueryRow(t.Context(), `SELECT s.next_run_at,r.scheduled_for FROM schedules.schedules s JOIN schedules.runs r ON r.schedule_id=s.id WHERE r.state='queued'`).Scan(&next, &slot); err != nil {
		t.Fatal(err)
	}
	if !next.After(w.p.Clock.Now()) || !slot.Equal(w.p.Clock.Now().Truncate(time.Minute)) {
		t.Fatalf("catchup %v %v", next, slot)
	}
	run := w.text(`SELECT id FROM schedules.runs WHERE state='queued'`)
	res := w.request(w.cookie, "PATCH", "/"+v.ID, map[string]any{"tasks": []any{command(1, "changed", 0, false)}})
	if res.Status != 200 {
		t.Fatal(string(res.Body))
	}
	if line := w.text(`SELECT payload->>'command' FROM schedules.run_steps WHERE run_id=$1`, run); line != "list" {
		t.Fatalf("snapshot changed %s", line)
	}
	daily := w.save("0 0 * * *", []any{})
	w.exec(`UPDATE schedules.schedules SET next_run_at=$2 WHERE id=$1`, daily.ID, w.p.Clock.Now().Add(-3*time.Hour))
	if err := w.s.Dispatch(t.Context()); err != nil {
		t.Fatal(err)
	}
	if w.count(`SELECT count(*) FROM schedules.runs WHERE schedule_id=$1 AND state='skipped_missed'`, daily.ID) != 1 {
		t.Fatal("stale daily slot ran")
	}
}

type sender struct{ cmd *daemonv1.Command }

func (s *sender) Send(_ context.Context, _ string, c *daemonv1.Command) error { s.cmd = c; return nil }

// AC: SPEC-0007 AC-05
// AC: SPEC-0007 AC-20
func TestExecutionOffsetsIdempotencyAndHello(t *testing.T) {
	w := setup(t)
	v := w.save("@daily", []any{command(1, "list", 30, false), power(2, "stop", 10, false), backup(3, false)})
	target := ids.New(ids.BackupTarget)
	w.exec(`INSERT INTO backups.targets(id,name,kind,is_default,created_at) VALUES($1,'local','node_local',true,$2)`, target, w.p.Clock.Now())
	w.p.App.Backups.ThrottleSettings = nil // the fields below, not the settings store (TASK-0092)
	w.p.App.Backups.ThrottleLimit = 100
	r := w.run(v)
	if wait := w.advance(r.ID); wait != 30*time.Second {
		t.Fatalf("offset %v", wait)
	}
	w.p.Clock.Advance(30 * time.Second)
	w.d.MustHello(t)
	w.exec(`UPDATE servers.servers SET runtime_state='running' WHERE id=$1`, w.server)
	w.advance(r.ID)
	effect := w.effect(r.ID, 1)
	if !ids.Valid(ids.Command, effect) {
		t.Fatal("derived command ID invalid")
	}
	w.advance(r.ID)
	if w.count(`SELECT count(*) FROM servers.commands WHERE id=$1`, effect) != 1 {
		t.Fatal("retry repeated console effect")
	}
	rec := &sender{}
	w.p.App.Servers.SetSender(rec)
	if _, err := w.p.App.Servers.Deliver(t.Context(), effect); err != nil {
		t.Fatal(err)
	}
	if rec.cmd.GetSendConsoleCommand().GetCommand() != "list" || rec.cmd.GetSendConsoleCommand().GetIdempotencyKey() != effect {
		t.Fatalf("console wire %v", rec.cmd)
	}
	result := paneltest.ResultMsg(effect, "")
	result.Console = &daemonv1.ConsoleCommandOutcome{State: daemonv1.ConsoleWriteState_CONSOLE_WRITE_STATE_WRITTEN, BytesWritten: 5}
	if _, err := w.d.Hello(nil, []*daemonv1.CommandStatus{{CommandId: effect, Result: result}}); err != nil {
		t.Fatal(err)
	}
	w.advance(r.ID)
	if w.step(r.ID, 1) != "succeeded" || w.state(r.ID) != "waiting" {
		t.Fatal("Hello result did not settle")
	}
	if w.count(`SELECT count(*) FROM river_job WHERE kind='schedules.run' AND args->>'run_id'=$1 AND scheduled_at=$2`, r.ID, w.p.Clock.Now().Add(10*time.Second)) != 1 {
		t.Fatal("next offset not stored in River")
	}
	w.p.Clock.Advance(10 * time.Second)
	w.advance(r.ID)
	if w.state(r.ID) != "running" {
		t.Fatal("following step did not leave waiting state")
	}
	effect2 := w.effect(r.ID, 2)
	w.advance(r.ID)
	if w.count(`SELECT count(*) FROM servers.commands WHERE id=$1`, effect2) != 1 {
		t.Fatal("power effect repeated")
	}
	w.result(effect2, "", 0)
	w.advance(r.ID)
	w.advance(r.ID)
	b := w.effect(r.ID, 3)
	if w.count(`SELECT count(*) FROM backups.backups WHERE id=$1 AND scheduled`, b) != 1 {
		t.Fatalf("scheduled backup missing: %s", w.step(r.ID, 3))
	}
	w.advance(r.ID)
	if w.count(`SELECT count(*) FROM backups.backups WHERE id=$1`, b) != 1 {
		t.Fatal("backup effect repeated")
	}
	w.exec(`UPDATE backups.backups SET state='succeeded' WHERE id=$1`, b)
	w.advance(r.ID)
	if w.state(r.ID) != "succeeded" {
		t.Fatalf("run %s", w.state(r.ID))
	}
}

// AC: SPEC-0007 AC-05
// AC: SPEC-0007 AC-06
func TestFailuresAuthorityOfflineAndFencing(t *testing.T) {
	for _, tc := range []struct {
		name, code string
		cont       bool
		want       string
	}{
		{"daemon stop", "server_not_running", false, "failed"}, {"daemon continue", "server_not_running", true, "waiting"},
		{"daemon not found continues", "not_found", true, "waiting"},
		{"uncertain stop", "console_write_uncertain", false, "failed"}, {"uncertain continue", "console_write_uncertain", true, "waiting"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := setup(t)
			v := w.save("@daily", []any{command(1, "list", 0, tc.cont), power(2, "stop", 0, false)})
			r := w.run(v)
			w.advance(r.ID)
			state := daemonv1.ConsoleWriteState_CONSOLE_WRITE_STATE_NOT_WRITTEN
			if tc.code == "console_write_uncertain" {
				state = daemonv1.ConsoleWriteState_CONSOLE_WRITE_STATE_UNCERTAIN
			}
			w.result(w.effect(r.ID, 1), tc.code, state)
			w.advance(r.ID)
			if w.state(r.ID) != tc.want {
				t.Fatalf("%s", w.state(r.ID))
			}
		})
	}
	t.Run("authority abort ignores continue", func(t *testing.T) {
		w := setup(t)
		user := w.p.CreateUser("sub", false)
		w.member(user, "server.schedules.update", "server.power.restart", "server.schedules.read")
		v := w.save("@daily", []any{power(1, "restart", 0, true), power(2, "restart", 0, false)})
		cookie := w.p.Login(user)
		res := w.request(cookie, "PATCH", "/"+v.ID, map[string]string{"name": "sub authority"})
		if res.Status != 200 {
			t.Fatal(string(res.Body))
		}
		r := w.run(v)
		w.member(user, "server.schedules.update", "server.schedules.read")
		w.advance(r.ID)
		if w.state(r.ID) != "failed" || w.step(r.ID, 1) != "failed" || w.text(`SELECT paused_reason FROM schedules.schedules WHERE id=$1`, v.ID) != "schedule_authority_lost" {
			t.Fatal("authority kept executing")
		}
		if w.count(`SELECT count(*) FROM servers.commands WHERE id=$1`, w.effect(r.ID, 1)) != 0 {
			t.Fatal("unauthorized command queued")
		}
		res = w.request(w.cookie, "PATCH", "/"+v.ID, map[string]any{"active": true})
		if res.Status != 200 {
			t.Fatal(string(res.Body))
		}
		r = w.run(v)
		w.advance(r.ID)
		if w.count(`SELECT count(*) FROM servers.commands WHERE id=$1`, w.effect(r.ID, 1)) != 1 {
			t.Fatal("owner reclaim failed")
		}
	})
	// G1 walk-through T-S01: suspension of the authority between two steps
	// (SPEC-0010 D33, SPEC-0009 D51) is a lost authority (D9), even though
	// its permissions are unchanged.
	t.Run("suspended authority between steps", func(t *testing.T) {
		w := setup(t)
		user := w.p.CreateUser("sub", false)
		w.member(user, "server.schedules.update", "server.power.restart", "server.schedules.read")
		v := w.save("@daily", []any{power(1, "restart", 0, true), power(2, "restart", 0, false)})
		if res := w.request(w.p.Login(user), "PATCH", "/"+v.ID, map[string]string{"name": "sub authority"}); res.Status != 200 {
			t.Fatal(string(res.Body))
		}
		r := w.run(v)
		w.advance(r.ID)
		first := w.effect(r.ID, 1)
		if w.count(`SELECT count(*) FROM servers.commands WHERE id=$1`, first) != 1 {
			t.Fatal("an unsuspended authority did not act")
		}
		w.result(first, "", 0)
		w.advance(r.ID)
		if w.step(r.ID, 1) != "succeeded" {
			t.Fatalf("step 1 %s", w.step(r.ID, 1))
		}
		w.exec(`UPDATE auth.users SET suspended_at=now(),suspended_by='system' WHERE id=$1`, user.ID)
		for i := 0; i < 3 && w.state(r.ID) != "failed"; i++ {
			w.advance(r.ID)
		}
		if w.state(r.ID) != "failed" || w.step(r.ID, 2) != "failed" ||
			w.text(`SELECT error_code FROM schedules.run_steps WHERE run_id=$1 AND sequence=2`, r.ID) != "schedule_authority_lost" ||
			w.text(`SELECT paused_reason FROM schedules.schedules WHERE id=$1`, v.ID) != "schedule_authority_lost" {
			t.Fatalf("suspended authority kept executing: run %s step %s", w.state(r.ID), w.step(r.ID, 2))
		}
		if w.count(`SELECT count(*) FROM servers.commands WHERE id=$1`, w.effect(r.ID, 2)) != 0 {
			t.Fatal("a suspended authority queued a command")
		}
		activitytest.AssertOne(t, w.p.Pool, genactivity.ServerSchedulePaused, activitytest.HasSubject("schedule", v.ID),
			activitytest.Props(map[string]any{"reason": "schedule_authority_lost"}))
	})
	t.Run("offline", func(t *testing.T) {
		w := setup(t)
		v := w.save("@daily", []any{command(1, "list", 0, false)})
		res := w.request(w.cookie, "PATCH", "/"+v.ID, map[string]any{"only_when_online": true, "active": false})
		if res.Status != 200 {
			t.Fatal(string(res.Body))
		}
		w.exec(`UPDATE servers.servers SET runtime_state='offline' WHERE id=$1`, w.server)
		r := w.run(v)
		w.advance(r.ID)
		if w.state(r.ID) != "skipped_offline" {
			t.Fatal(w.state(r.ID))
		}
	})
	t.Run("timeout fences late result", func(t *testing.T) {
		w := setup(t)
		v := w.save("@daily", []any{command(1, "list", 0, false), power(2, "stop", 0, false)})
		r := w.run(v)
		w.advance(r.ID)
		e := w.effect(r.ID, 1)
		w.p.Clock.Advance(10 * time.Minute)
		w.advance(r.ID)
		if w.step(r.ID, 1) != "timed_out" {
			t.Fatal(w.step(r.ID, 1))
		}
		w.result(e, "", daemonv1.ConsoleWriteState_CONSOLE_WRITE_STATE_WRITTEN)
		w.advance(r.ID)
		if w.step(r.ID, 1) != "timed_out" || w.step(r.ID, 2) != "skipped" {
			t.Fatal("late result unfenced step")
		}
		if w.text(`SELECT console_state FROM servers.commands WHERE id=$1`, e) != "written" {
			t.Fatal("late result not recorded")
		}
	})
	for _, tc := range []struct{ name, sql, code string }{{"suspended", `suspended_at=now()`, "server_suspended"}, {"restoring", `restore_state='running'`, "server_restoring"}, {"installing", `install_state='running'`, "server_installing"}, {"deleted", `deletion_state='pending'`, ""}} {
		t.Run(tc.name, func(t *testing.T) {
			w := setup(t)
			v := w.save("@daily", []any{power(1, "stop", 0, false)})
			r := w.run(v)
			w.exec(`UPDATE servers.servers SET `+tc.sql+` WHERE id=$1`, w.server)
			w.advance(r.ID)
			if tc.name == "deleted" {
				if w.state(r.ID) != "skipped_deleted" {
					t.Fatal(w.state(r.ID))
				}
			} else if code := w.text(`SELECT error_code FROM schedules.run_steps WHERE run_id=$1`, r.ID); code != tc.code {
				t.Fatalf("got %s", code)
			}
		})
	}
}

// AC: SPEC-0007 AC-20
func TestEffectTransactionRollback(t *testing.T) {
	w := setup(t)
	v := w.save("@daily", []any{power(1, "stop", 0, false)})
	r := w.run(v)
	effect := w.effect(r.ID, 1)
	boom := errors.New("crash before commit")
	w.p.App.Servers.SetBeforeCommit(func(context.Context, pgx.Tx) error { return boom })
	_, err := w.s.Advance(t.Context(), r.ID)
	if !errors.Is(err, boom) {
		t.Fatalf("crash did not retry: %v", err)
	}
	if w.count(`SELECT count(*) FROM servers.commands WHERE id=$1`, effect) != 0 || w.count(`SELECT count(*) FROM schedules.run_steps WHERE run_id=$1 AND effect_linked`, r.ID) != 0 {
		t.Fatal("effect/link escaped rollback")
	}
	w.p.App.Servers.SetBeforeCommit(nil)
	w.advance(r.ID)
	if w.count(`SELECT count(*) FROM servers.commands WHERE id=$1`, effect) != 1 {
		t.Fatal("retry did not reuse effect ID")
	}
}

// TASK-0192 AC-02: the persisted due time, dispatch slot, catch-up window and
// restart deduplication all use the first valid instant after the gap.
func TestDSTGapDispatch(t *testing.T) {
	for _, tc := range []struct {
		name, state string
		delay       time.Duration
	}{
		{"at transition", "queued", 0},
		{"catch-up window inclusive", "queued", 15 * time.Minute},
		{"missed window", "skipped_missed", 15*time.Minute + time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			slot := time.Date(2026, 3, 29, 1, 0, 0, 0, time.UTC)
			next := time.Date(2026, 3, 30, 0, 30, 0, 0, time.UTC)
			// Initialize the fixture on the gap day so its time-dependent
			// state (including activity partitions) shares this timeline.
			w := setupAt(t, slot.Add(-15*time.Minute))
			v := w.save("30 2 * * *", []any{command(1, "list", 0, false)})
			res := w.request(w.cookie, "PATCH", "/"+v.ID, map[string]string{"timezone": "Europe/Berlin"})
			if res.Status != 200 {
				t.Fatal(string(res.Body))
			}
			res.JSON(t, &v)
			if v.Next == nil || !v.Next.Equal(slot) {
				t.Fatalf("next before gap = %v, want %v", v.Next, slot)
			}
			if err := w.s.Dispatch(t.Context()); err != nil {
				t.Fatal(err)
			}
			if w.count(`SELECT count(*) FROM schedules.runs WHERE schedule_id=$1`, v.ID) != 0 {
				t.Fatal("gap slot dispatched early")
			}
			w.p.Clock.Set(slot.Add(tc.delay))
			if err := w.s.Dispatch(t.Context()); err != nil {
				t.Fatal(err)
			}
			if w.count(`SELECT count(*) FROM schedules.runs WHERE schedule_id=$1 AND kind='due' AND scheduled_for=$2 AND state=$3`, v.ID, slot, tc.state) != 1 {
				t.Fatal("gap slot did not use the transition and catch-up state")
			}
			if w.count(`SELECT count(*) FROM schedules.schedules WHERE id=$1 AND active AND next_run_at=$2`, v.ID, next) != 1 {
				t.Fatal("next slot did not advance to the following day")
			}
			// A restarted dispatcher sees a stale due time, but the same slot.
			w.exec(`UPDATE schedules.schedules SET next_run_at=$2 WHERE id=$1`, v.ID, slot)
			if err := w.s.Dispatch(t.Context()); err != nil {
				t.Fatal(err)
			}
			if w.count(`SELECT count(*) FROM schedules.runs WHERE schedule_id=$1`, v.ID) != 1 {
				t.Fatal("gap slot dispatched twice after restart")
			}
		})
	}
}

// AC: SPEC-0007 AC-21
func TestDSTFoldDispatchAndFrozenAuthority(t *testing.T) {
	w := setup(t)
	w.p.Clock.Set(time.Date(2026, 10, 25, 0, 0, 0, 0, time.UTC))
	w.cookie = w.p.Login(w.owner)
	v := w.save("30 2 * * *", []any{command(1, "list", 0, false)})
	res := w.request(w.cookie, "PATCH", "/"+v.ID, map[string]string{"timezone": "Europe/Berlin"})
	if res.Status != 200 {
		t.Fatal(string(res.Body))
	}
	w.p.Clock.Set(time.Date(2026, 10, 25, 0, 35, 0, 0, time.UTC))
	if err := w.s.Dispatch(t.Context()); err != nil {
		t.Fatal(err)
	}
	w.exec(`UPDATE schedules.runs SET state='succeeded' WHERE schedule_id=$1`, v.ID)
	w.p.Clock.Set(time.Date(2026, 10, 25, 1, 35, 0, 0, time.UTC))
	w.exec(`UPDATE schedules.schedules SET next_run_at=$2 WHERE id=$1`, v.ID, time.Date(2026, 10, 25, 0, 30, 0, 0, time.UTC))
	if err := w.s.Dispatch(t.Context()); err != nil {
		t.Fatal(err)
	}
	if w.count(`SELECT count(*) FROM schedules.runs WHERE schedule_id=$1`, v.ID) != 1 {
		t.Fatal("fold dispatched twice after restart")
	}
	// Different saver while a run waits does not replace its frozen subject.
	w.p.Clock.Set(paneltest.Epoch)
	w.cookie = w.p.Login(w.owner)
	v = w.save("@daily", []any{command(1, "list", 10, true)})
	u := w.p.CreateUser("frozen-sub", false)
	w.member(u, "server.schedules.update", "server.console.command")
	cookie := w.p.Login(u)
	res = w.request(cookie, "PATCH", "/"+v.ID, map[string]string{"name": "sub saved"})
	if res.Status != 200 {
		t.Fatal(string(res.Body))
	}
	r := w.run(v)
	res = w.request(w.cookie, "PATCH", "/"+v.ID, map[string]any{"tasks": []any{power(1, "stop", 0, false)}})
	if res.Status != 200 {
		t.Fatal(string(res.Body))
	}
	w.member(u, "server.schedules.update")
	w.p.Clock.Advance(10 * time.Second)
	w.advance(r.ID)
	if w.text(`SELECT error_code FROM schedules.run_steps WHERE run_id=$1`, r.ID) != "schedule_authority_lost" {
		t.Fatal("snapshot authority changed")
	}
	if w.count(`SELECT count(*) FROM schedules.schedules WHERE id=$1 AND active AND paused_reason IS NULL AND authority_user_id=$2`, v.ID, w.owner.ID) != 1 {
		t.Fatal("frozen authority loss paused the owner's reclaimed schedule")
	}
}

// AC: SPEC-0007 AC-07
func TestBackupRotationThrottleStorageAndBound(t *testing.T) {
	for _, mode := range []string{"rotation", "throttle", "storage", "running bound"} {
		t.Run(mode, func(t *testing.T) {
			w := setup(t)
			v := w.save("@daily", []any{backup(1, false)})
			target := ids.New(ids.BackupTarget)
			w.exec(`INSERT INTO backups.targets(id,name,kind,is_default,created_at) VALUES($1,'local','node_local',true,$2)`, target, w.p.Clock.Now())
			w.p.App.Backups.ThrottleSettings = nil // the fields below, not the settings store (TASK-0092)
			w.p.App.Backups.ThrottleLimit = 100
			if mode == "throttle" {
				w.p.App.Backups.ThrottleLimit = 1
			}
			r := w.run(v)
			w.advance(r.ID)
			b := w.effect(r.ID, 1)
			if mode == "running bound" {
				w.exec(`UPDATE backups.backups SET state='running',started_at=$2 WHERE id=$1`, b, w.p.Clock.Now())
				w.p.Clock.Advance(10 * time.Minute)
				w.advance(r.ID)
				if w.state(r.ID) != "succeeded" {
					t.Fatalf("running backup bound %s", w.state(r.ID))
				}
				return
			}
			w.exec(`UPDATE backups.backups SET state='succeeded' WHERE id=$1`, b)
			w.advance(r.ID)
			if mode == "rotation" {
				w.exec(`UPDATE servers.servers SET backup_limit=1 WHERE id=$1`, w.server)
			}
			if mode == "storage" {
				w.exec(`UPDATE backups.repositories SET used_bytes=bound_bytes WHERE server_id=$1`, w.server)
			}
			r = w.run(v)
			w.advance(r.ID)
			switch mode {
			case "rotation":
				if w.count(`SELECT count(*) FROM backups.backups WHERE server_id=$1`, w.server) != 2 || w.text(`SELECT deletion_reason FROM backups.backups WHERE id=$1`, b) != "rotation" {
					t.Fatal("rotation API bypassed")
				}
			case "throttle", "storage":
				want := "rate_limited"
				if mode == "storage" {
					want = "backup_storage_limit"
				}
				if got := w.text(`SELECT error_code FROM schedules.run_steps WHERE run_id=$1`, r.ID); got != want {
					t.Fatalf("got %s want %s", got, want)
				}
			}
		})
	}
}

func TestScheduledPowerRetainsPortHolds(t *testing.T) {
	w := setup(t)
	allocation := ids.New(ids.Alloc)
	w.exec(`INSERT INTO infra.allocations(id,node_id,ip,port,server_id,created_at) VALUES($1,$2,'203.0.113.62',25565,$3,$4)`, allocation, w.d.NodeID, w.server, w.p.Clock.Now())
	w.exec(`UPDATE servers.servers SET primary_allocation_id=$2,runtime_state='offline' WHERE id=$1`, w.server, allocation)
	v := w.save("@daily", []any{power(1, "start", 0, false)})
	r := w.run(v)
	w.advance(r.ID)
	if got := w.text(`SELECT hold_command_id FROM infra.allocations WHERE id=$1`, allocation); got != w.effect(r.ID, 1) {
		t.Fatalf("scheduled start did not own its hold: %s", got)
	}
}

func TestTimeoutContinueAndDeletedServer(t *testing.T) {
	w := setup(t)
	v := w.save("@daily", []any{command(1, "list", 0, true), power(2, "stop", 0, false)})
	r := w.run(v)
	w.advance(r.ID)
	w.p.Clock.Advance(10 * time.Minute)
	w.advance(r.ID)
	if w.step(r.ID, 1) != "timed_out" || w.state(r.ID) != "waiting" {
		t.Fatal("timeout did not continue")
	}
	w.exec(`UPDATE servers.servers SET deletion_state='pending' WHERE id=$1`, w.server)
	w.advance(r.ID)
	if w.state(r.ID) != "skipped_deleted" {
		t.Fatal(w.state(r.ID))
	}
}

// AC: SPEC-0007 AC-03
func TestEveryTaskActionPermissionAtSaveAndExecute(t *testing.T) {
	w := setup(t)
	u := w.p.CreateUser("actions", false)
	cookie := w.p.Login(u)
	for _, tc := range []struct {
		permission string
		task       any
	}{
		{"server.power.start", power(1, "start", 0, false)},
		{"server.power.stop", power(1, "stop", 0, false)},
		{"server.power.restart", power(1, "restart", 0, false)},
		{"server.power.stop", power(1, "kill", 0, false)},
		{"server.console.command", command(1, "list", 0, false)},
		{"server.backups.create", backup(1, false)},
	} {
		v := w.save("@daily", []any{})
		w.member(u, "server.schedules.create", "server.schedules.update", "server.schedules.read")
		for _, req := range []struct {
			method, suffix string
			body           any
		}{
			{"POST", "", map[string]any{"name": "denied", "cron": "@daily", "tasks": []any{tc.task}}},
			{"PATCH", "/" + v.ID, map[string]any{"tasks": []any{tc.task}}},
			{"POST", "/" + v.ID + "/tasks", tc.task},
		} {
			res := w.request(cookie, req.method, req.suffix, req.body)
			if res.Status != 403 {
				t.Fatalf("%s %s: %d %s", tc.permission, req.method, res.Status, res.Body)
			}
		}
		w.member(u, "server.schedules.update", "server.schedules.read", tc.permission)
		res := w.request(cookie, "POST", "/"+v.ID+"/tasks", tc.task)
		if res.Status != 201 {
			t.Fatal(string(res.Body))
		}
		var created schedules.Task
		res.JSON(t, &created)
		w.member(u, "server.schedules.update", "server.schedules.read")
		res = w.request(cookie, "PATCH", "/"+v.ID+"/tasks/"+created.ID, map[string]int{"offset_seconds": 1})
		if res.Status != 403 {
			t.Fatalf("unchanged action %s: %d %s", tc.permission, res.Status, res.Body)
		}
		res = w.request(cookie, "POST", "/"+v.ID+"/execute", nil)
		if res.Status != 403 {
			t.Fatalf("manual %s: %d %s", tc.permission, res.Status, res.Body)
		}
	}
}

var errInjectedCrash = errors.New("injected outbox failure before commit")

type brokenInserter struct{}

func (brokenInserter) InsertTx(context.Context, pgx.Tx, river.JobArgs, *river.InsertOpts) error {
	return errInjectedCrash
}

func TestConsoleAndBackupEffectLinkRollBackTogether(t *testing.T) {
	for _, action := range []string{"command", "backup"} {
		t.Run(action, func(t *testing.T) {
			w := setup(t)
			item := command(1, "list", 0, false)
			if action == "backup" {
				item = backup(1, false)
				w.exec(`INSERT INTO backups.targets(id,name,kind,is_default,created_at) VALUES($1,'local','node_local',true,$2)`, ids.New(ids.BackupTarget), w.p.Clock.Now())
			}
			v := w.save("@daily", []any{item})
			r := w.run(v)
			originalServer, originalBackup := w.p.App.Servers.Inserter, w.p.App.Backups.Inserter
			w.p.App.Servers.Inserter = brokenInserter{}
			w.p.App.Backups.Inserter = brokenInserter{}
			if _, err := w.s.Advance(t.Context(), r.ID); !errors.Is(err, errInjectedCrash) {
				t.Fatalf("failure did not retry: %v", err)
			}
			if w.count(`SELECT count(*) FROM schedules.run_steps WHERE run_id=$1 AND effect_linked`, r.ID) != 0 {
				t.Fatal("link escaped effect rollback")
			}
			e := w.effect(r.ID, 1)
			table := "servers.commands"
			if action == "backup" {
				table = "backups.backups"
			}
			if w.count(`SELECT count(*) FROM `+table+` WHERE id=$1`, e) != 0 {
				t.Fatal("effect escaped rollback")
			}
			w.p.App.Servers.Inserter = originalServer
			w.p.App.Backups.Inserter = originalBackup
			w.advance(r.ID)
			w.advance(r.ID)
			if w.count(`SELECT count(*) FROM `+table+` WHERE id=$1`, e) != 1 {
				t.Fatal("retry did not reuse committed effect")
			}
		})
	}
}

func TestConcurrentEffectDeliveryReusesIntent(t *testing.T) {
	w := setup(t)
	v := w.save("@daily", []any{command(1, "list", 0, false)})
	r := w.run(v)
	var wg sync.WaitGroup
	start := make(chan struct{})
	errs := make(chan error, 8)
	for range 8 {
		wg.Go(func() { <-start; _, err := w.s.Advance(t.Context(), r.ID); errs <- err })
	}
	close(start)
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	if w.count(`SELECT count(*) FROM servers.commands WHERE id=$1`, w.effect(r.ID, 1)) != 1 {
		t.Fatal("concurrent effect repeated")
	}
}

func TestReadModelsUseUTCAcrossDatabaseScanLocations(t *testing.T) {
	w := setup(t)
	v := w.save("@daily", []any{command(1, "list", 0, false)})
	r := w.run(v)
	w.advance(r.ID)
	cfg := w.p.Pool.Config()
	cfg.AfterConnect = func(_ context.Context, c *pgx.Conn) error {
		c.TypeMap().RegisterType(&pgtype.Type{Name: "timestamptz", OID: pgtype.TimestamptzOID, Codec: &pgtype.TimestamptzCodec{ScanLocation: time.FixedZone("database-local", 3600)}})
		return nil
	}
	pool, err := pgxpool.NewWithConfig(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	svc := *w.s
	svc.Pool = pool
	got, err := svc.Get(t.Context(), w.sub, w.server, v.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, date := range []*time.Time{got.Next, &got.Created, &got.Updated} {
		if date == nil || date.Location() != time.UTC {
			t.Fatalf("non-UTC schedule date %v", date)
		}
	}
	runs, err := svc.Runs(t.Context(), w.sub, w.server, v.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(runs) != 1 || runs[0].Started == nil || runs[0].Started.Location() != time.UTC || runs[0].Steps[0].Started.Location() != time.UTC {
		t.Fatalf("non-UTC run dates %+v", runs)
	}
}

func TestAbsoluteRunDeadlineStopsContinuation(t *testing.T) {
	w := setup(t)
	v := w.save("@daily", []any{command(1, "list", 0, true), power(2, "stop", 900, true), command(3, "list", 900, true)})
	r := w.run(v)
	var deadline time.Time
	var attempts int
	if err := w.p.Pool.QueryRow(t.Context(), `SELECT deadline FROM schedules.runs WHERE id=$1`, r.ID).Scan(&deadline); err != nil {
		t.Fatal(err)
	}
	if err := w.p.Pool.QueryRow(t.Context(), `SELECT max_attempts FROM river_job WHERE kind='schedules.run' AND args->>'run_id'=$1`, r.ID).Scan(&attempts); err != nil {
		t.Fatal(err)
	}
	if time.Duration(attempts)*5*time.Second < deadline.Sub(w.p.Clock.Now()) {
		t.Fatal("retry budget cannot reach the absolute deadline")
	}
	w.advance(r.ID)
	w.p.Clock.Set(deadline)
	w.advance(r.ID)
	if w.state(r.ID) != "failed" || w.step(r.ID, 1) != "timed_out" || w.step(r.ID, 2) != "skipped" || w.step(r.ID, 3) != "skipped" {
		t.Fatal("run continued after its absolute deadline")
	}
	if w.count(`SELECT count(*) FROM river_job WHERE kind='schedules.run' AND args->>'run_id'=$1`, r.ID) != 1 {
		t.Fatal("expired run queued later offsets")
	}
	w.run(v) // The expired reservation was released.
}

func TestBackupCompletionAfterBoundaryKeepsRunningAcceptance(t *testing.T) {
	w := setup(t)
	v := w.save("@daily", []any{backup(1, false)})
	w.exec(`INSERT INTO backups.targets(id,name,kind,is_default,created_at) VALUES($1,'local','node_local',true,$2)`, ids.New(ids.BackupTarget), w.p.Clock.Now())
	r := w.run(v)
	w.advance(r.ID)
	b := w.effect(r.ID, 1)
	started := w.p.Clock.Now()
	w.p.Clock.Advance(10*time.Minute + time.Second)
	w.exec(`UPDATE backups.backups SET state='succeeded',started_at=$2,finished_at=$3 WHERE id=$1`, b, started, w.p.Clock.Now())
	w.advance(r.ID)
	if w.step(r.ID, 1) != "succeeded" || w.state(r.ID) != "succeeded" {
		t.Fatal("completion made a running-at-boundary backup worse")
	}
}

func TestOverlapReservationPrecedesMissedSlot(t *testing.T) {
	w := setup(t)
	v := w.save("0 0 * * *", []any{})
	w.run(v)
	w.exec(`UPDATE schedules.schedules SET next_run_at=$2 WHERE id=$1`, v.ID, w.p.Clock.Now().Add(-3*time.Hour))
	if err := w.s.Dispatch(t.Context()); err != nil {
		t.Fatal(err)
	}
	if w.count(`SELECT count(*) FROM schedules.runs WHERE schedule_id=$1 AND state='skipped_overlap'`, v.ID) != 1 {
		t.Fatal("active reservation did not take precedence")
	}
}

func TestDispatcherSkipsLockedSchedule(t *testing.T) {
	w := setup(t)
	v := w.save("* * * * *", []any{})
	w.p.Clock.Advance(time.Minute)
	lock, err := w.p.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = lock.Rollback(context.WithoutCancel(t.Context())) }()
	if _, err := lock.Exec(t.Context(), `SELECT 1 FROM schedules.schedules WHERE id=$1 FOR UPDATE`, v.ID); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	second := *w.s
	if err := second.Dispatch(ctx); err != nil {
		t.Fatalf("dispatcher waited for a locked row instead of skipping it: %v", err)
	}
	if w.count(`SELECT count(*) FROM schedules.runs WHERE schedule_id=$1`, v.ID) != 0 {
		t.Fatal("locked schedule was dispatched")
	}
	if err := lock.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := w.s.Dispatch(t.Context()); err != nil {
		t.Fatal(err)
	}
	if w.count(`SELECT count(*) FROM schedules.runs WHERE schedule_id=$1 AND state='queued'`, v.ID) != 1 {
		t.Fatal("unlocked schedule was not dispatched")
	}
}
