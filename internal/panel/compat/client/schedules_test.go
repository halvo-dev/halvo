package client_test

import (
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	genactivity "github.com/halvo/halvo/gen/activity"
	"github.com/halvo/halvo/gen/compat"
	"github.com/halvo/halvo/internal/panel/activity/activitytest"
	"github.com/halvo/halvo/internal/panel/paneltest"
)

// ownRun puts the form of a time in the place of the recorded next run, which
// depends on the clock.
func ownRun(want object) {
	list := []any{map[string]any(want)}
	if data, ok := want["data"].([]any); ok {
		list = data
	}
	for _, item := range list {
		object(item.(map[string]any)).attributes()["next_run_at"] = regexpOf(`^\d{4}-\d\d-\d\dT04:30:00\+00:00$`)
	}
}

func nightly(name string, change map[string]any) map[string]any {
	out := map[string]any{"name": name, "minute": "30", "hour": "4", "day_of_month": "*", "month": "*", "day_of_week": "*"}
	for k, v := range change {
		out[k] = v
	}
	return out
}

// The schedules of a server and their tasks answer as recorded, one request
// after the other as the recording made them.
//
// Task: TASK-0531 AC-01
func TestSchedulesAsRecorded(t *testing.T) {
	both(t, func(t *testing.T, d compat.Dialect) {
		w := newWorld(t, d, paneltest.Options{})
		by := []activitytest.Want{activitytest.Server(w.servers["Alpha"]), activitytest.Actor(genactivity.APIKeyActor, w.keyIDs["owner"])}
		one := func(name genactivity.Name) {
			t.Helper()
			activitytest.AssertOne(t, w.Pool, name, by...)
		}
		w.replay(t, "C41/empty", w.owner, nil)
		if d == compat.Pelican { // of Pterodactyl it does not name the month, which Halvo asks for
			w.replay(t, "C42/validation", w.owner, nil)
		} else if res := w.send(t, w.owner, http.MethodPost, w.path("Alpha")+"/schedules", map[string]any{"name": "x"}); res.Status != http.StatusUnprocessableEntity ||
			!strings.Contains(string(res.Body), `"source_field":"month"`) || !strings.Contains(string(res.Body), `"source_field":"minute"`) {
			t.Errorf("C42/validation: %d %s", res.Status, res.Body)
		}
		w.replay(t, "C42/create", w.owner, ownRun)
		one(genactivity.ServerScheduleCreate)
		w.replay(t, "C47/command", w.owner, nil)
		one(genactivity.ServerTaskCreate)
		w.replay(t, "C47/backup", w.owner, nil)
		w.replay(t, "C48/update", w.owner, nil)
		one(genactivity.ServerTaskUpdate)
		w.replay(t, "C41/list", w.owner, ownRun)
		w.replay(t, "C43/one", w.owner, ownRun)
		w.replay(t, "C44/update", w.owner, ownRun)
		one(genactivity.ServerScheduleUpdate)

		// The second schedule has as many tasks as it may have.
		if res := w.send(t, w.owner, http.MethodPost, w.path("Alpha")+"/schedules", nightly("Full", nil)); res.Status != http.StatusOK {
			t.Fatalf("%d %s", res.Status, res.Body)
		}
		w.replay(t, "C42/rate-limited", w.owner, nil)
		for range 10 {
			if res := w.send(t, w.owner, http.MethodPost, w.path("Alpha")+"/schedules/2/tasks", map[string]any{"action": "command", "payload": "hello", "time_offset": 0}); res.Status != http.StatusOK {
				t.Fatalf("%d %s", res.Status, res.Body)
			}
		}
		w.replay(t, "C47/limit", w.owner, nil)

		processing := func() any {
			return w.get(t, w.owner, w.path("Alpha")+"/schedules/1").attributes()["is_processing"]
		}
		if processing() != false {
			t.Error("processing before it was started")
		}
		w.replay(t, "C49/delete", w.owner, nil)
		one(genactivity.ServerTaskDelete)
		w.replayEmpty(t, "C45/execute", w.owner)
		one(genactivity.ServerScheduleExecute)
		if processing() != true {
			t.Error("not processing after it was started")
		}
		w.replay(t, "C46/delete", w.owner, nil)
		one(genactivity.ServerScheduleDelete)
		if got := w.get(t, w.owner, w.path("Alpha")+"/schedules").list(); len(got) != 1 || got[0]["id"] != 2.0 {
			t.Errorf("list: %v", got)
		}
	})
}

// What the clients can say about a schedule and a task arrives natively, and
// what they cannot say stays.
//
// Task: TASK-0531 AC-01
func TestScheduleValues(t *testing.T) {
	both(t, func(t *testing.T, d compat.Dialect) {
		w := newWorld(t, d, paneltest.Options{})
		path := w.path("Alpha") + "/schedules"
		post := func(path string, body any) paneltest.Response { return w.send(t, w.owner, http.MethodPost, path, body) }
		if res := post(path, nightly("Zoned", map[string]any{"is_active": false, "only_when_online": true})); res.Status != http.StatusOK {
			t.Fatalf("%d %s", res.Status, res.Body)
		}
		w.exec(`UPDATE schedules.schedules SET timezone = 'Europe/Berlin'`)
		if res := post(path+"/1", nightly("Zoned", map[string]any{"minute": "*/5", "month": "jan-mar"})); res.Status != http.StatusOK || !strings.Contains(string(res.Body), `"month":"jan-mar"`) {
			t.Errorf("update: %d %s", res.Status, res.Body)
		}
		if n := w.count(`SELECT count(*) FROM schedules.schedules WHERE timezone = 'Europe/Berlin' AND cron = '*/5 4 * jan-mar *' AND NOT active AND only_when_online`); n != 1 {
			t.Error("the update changed what it did not name")
		}
		w.exec(`UPDATE schedules.schedules SET cron = '@daily'`)
		if cron := w.get(t, w.owner, path+"/1").attributes()["cron"].(map[string]any); cron["minute"] != "0" || cron["hour"] != "0" || cron["day_of_week"] != "*" {
			t.Errorf("a macro: %v", cron)
		}

		w.Clock.Advance(time.Hour)
		for field, value := range map[string]any{"minute": "61", "hour": "4 *", "day_of_month": "1\t2", "month": "", "day_of_week": "* *"} {
			res := post(path, nightly("Refused", map[string]any{field: value}))
			if res.Status != http.StatusUnprocessableEntity || !strings.Contains(string(res.Body), `"source_field":"`+field+`"`) {
				t.Errorf("%s %q: %d %s", field, value, res.Status, res.Body)
			}
		}
		if res := post(path, nightly("Never", map[string]any{"day_of_month": "30", "month": "2"})); res.Status != http.StatusUnprocessableEntity || !strings.Contains(string(res.Body), `"source_field":"day_of_month"`) {
			t.Errorf("a day that never comes: %d %s", res.Status, res.Body)
		}
		// A field that is empty must not let another one move into its place.
		if res := post(path, nightly("Moved", map[string]any{"minute": "0 5", "hour": ""})); res.Status != http.StatusUnprocessableEntity {
			t.Errorf("moved fields: %d %s", res.Status, res.Body)
		}
		if n := w.count(`SELECT count(*) FROM schedules.schedules`); n != 1 {
			t.Errorf("%d schedules", n)
		}

		tasks := path + "/1/tasks"
		task := func(action string, payload any) map[string]any {
			return map[string]any{"action": action, "payload": payload, "time_offset": 0}
		}
		if res := post(tasks, task("backup", "*.log\r\n\ncache/\n")); res.Status != http.StatusOK || !strings.Contains(string(res.Body), `"payload":"*.log\ncache/"`) {
			t.Errorf("patterns: %d %s", res.Status, res.Body)
		}
		if res := post(tasks, map[string]any{"action": "backup", "time_offset": 0}); res.Status != http.StatusOK || !strings.Contains(string(res.Body), `"payload":""`) {
			t.Errorf("a backup of everything: %d %s", res.Status, res.Body)
		}
		for name, c := range map[string]struct {
			body  map[string]any
			field string
		}{
			"no command": {task("command", ""), "payload"}, "no payload": {task("power", nil), "payload"}, "another action": {task("power", "explode"), "payload"},
			"two lines": {task("command", "say a\nstop"), "payload"}, "of nobody": {task("reboot", "x"), "action"},
			"too late": {map[string]any{"action": "command", "payload": "say", "time_offset": 901}, "time_offset"},
			"far away": {map[string]any{"action": "command", "payload": "say", "time_offset": 0, "sequence_id": 11}, "sequence_id"},
		} {
			if res := post(tasks, c.body); res.Status != http.StatusUnprocessableEntity || !strings.Contains(string(res.Body), `"source_field":"`+c.field+`"`) {
				t.Errorf("%s: %d %s", name, res.Status, res.Body)
			}
		}
		res := post(tasks, task("delete_files", "logs/old.log\ncache"))
		if d == compat.Pelican && (res.Status != http.StatusOK || !strings.Contains(string(res.Body), `"payload":"logs/old.log\ncache"`)) ||
			d == compat.Pterodactyl && (res.Status != http.StatusUnprocessableEntity || !strings.Contains(string(res.Body), `"source_field":"action"`)) {
			t.Errorf("delete_files: %d %s", res.Status, res.Body)
		}
	})
}

// A schedule is one of the server in the path and a task one of the schedule.
// A task does only what its author may do, and a subuser who may only change
// schedules does not learn whether one runs.
//
// Task: TASK-0531 AC-01 (S-01, T-A07)
func TestAttackSchedules(t *testing.T) {
	both(t, func(t *testing.T, d compat.Dialect) {
		w := newWorld(t, d, paneltest.Options{})
		create := func(u paneltest.User, server string) {
			t.Helper()
			if res := w.send(t, u, http.MethodPost, w.path(server)+"/schedules", nightly(server, nil)); res.Status != http.StatusOK {
				t.Fatalf("%d %s", res.Status, res.Body)
			}
		}
		create(w.owner, "Alpha")    // 1
		create(w.stranger, "Gamma") // 2
		create(w.owner, "Beta")     // 3
		command := map[string]any{"action": "command", "payload": "say", "time_offset": 0}
		for _, c := range []struct {
			user   paneltest.User
			server string
			n      string
		}{{w.owner, "Alpha", "1"}, {w.stranger, "Gamma", "2"}, {w.owner, "Beta", "3"}} { // the tasks 1, 2 and 3
			if res := w.send(t, c.user, http.MethodPost, w.path(c.server)+"/schedules/"+c.n+"/tasks", command); res.Status != http.StatusOK {
				t.Fatalf("%d %s", res.Status, res.Body)
			}
		}
		for _, c := range []struct {
			name, method, path string
			body               any
		}{
			{"of a stranger", http.MethodGet, "/schedules/2", nil}, {"of another server", http.MethodGet, "/schedules/3", nil}, {"of nobody", http.MethodGet, "/schedules/99", nil},
			{"change", http.MethodPost, "/schedules/2", nightly("mine", nil)}, {"run", http.MethodPost, "/schedules/2/execute", nil}, {"delete", http.MethodDelete, "/schedules/3", nil},
			{"add a task", http.MethodPost, "/schedules/2/tasks", command}, {"a task of a stranger", http.MethodPost, "/schedules/1/tasks/2", command},
			{"delete a task of another schedule", http.MethodDelete, "/schedules/1/tasks/3", nil},
		} {
			if res := w.send(t, w.owner, c.method, w.path("Alpha")+c.path, c.body); res.Status != http.StatusNotFound {
				t.Errorf("%s: %d %s", c.name, res.Status, res.Body)
			}
		}
		if a, b, r := w.count(`SELECT count(*) FROM schedules.schedules`), w.count(`SELECT count(*) FROM schedules.tasks`), w.count(`SELECT count(*) FROM schedules.runs`); a != 3 || b != 3 || r != 0 {
			t.Errorf("%d schedules, %d tasks, %d runs", a, b, r)
		}

		w.grant("Alpha", w.member, "server.schedules.update", "server.schedules.create", "server.power.start")
		tasks := w.path("Alpha") + "/schedules/1/tasks"
		for name, body := range map[string]any{"a command": command, "a backup": map[string]any{"action": "backup", "payload": "", "time_offset": 0},
			"a stop": map[string]any{"action": "power", "payload": "stop", "time_offset": 0}} {
			refused(t, name, w.send(t, w.member, http.MethodPost, tasks, body), http.StatusForbidden, "AccessDeniedHttpException", forbidden)
		}
		refused(t, "run a command of the owner", w.send(t, w.member, http.MethodPost, w.path("Alpha")+"/schedules/1/execute", nil), http.StatusForbidden, "AccessDeniedHttpException", forbidden)
		refused(t, "read", w.send(t, w.member, http.MethodGet, w.path("Alpha")+"/schedules", nil), http.StatusForbidden, "AccessDeniedHttpException", forbidden)

		w.exec(`DELETE FROM schedules.tasks WHERE schedule_id IN (SELECT id FROM schedules.schedules WHERE server_id = $1)`, w.servers["Alpha"])
		if res := w.send(t, w.owner, http.MethodPost, w.path("Alpha")+"/schedules/1/execute", nil); res.Status != http.StatusAccepted {
			t.Fatalf("%d %s", res.Status, res.Body)
		}
		var changed object
		res := w.send(t, w.member, http.MethodPost, w.path("Alpha")+"/schedules/1", nightly("Alpha", nil))
		if res.JSON(t, &changed); res.Status != http.StatusOK || changed.attributes()["is_processing"] != false {
			t.Errorf("without server.schedules.read: %d %s", res.Status, res.Body)
		}
		if got := w.get(t, w.owner, w.path("Alpha")+"/schedules").list(); !slices.ContainsFunc(got, func(o object) bool { return o["is_processing"] == true }) {
			t.Errorf("for the owner: %v", got)
		}
	})
}

// replayEmpty is replay for a recorded answer that is an empty list.
func (w *world) replayEmpty(t testing.TB, name string, u paneltest.User) {
	t.Helper()
	f := w.fixture(name)
	var body any
	if len(f.Request.Body) > 0 {
		body = []byte(f.Request.Body)
	}
	if res := w.send(t, u, f.Request.Method, f.Request.Path, body); res.Status != f.Response.Status || strings.TrimSpace(string(res.Body)) != "[]" {
		t.Errorf("%s: %d %s, want %d []", name, res.Status, res.Body, f.Response.Status)
	}
}
