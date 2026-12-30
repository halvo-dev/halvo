package client_test

import (
	"cmp"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/halvo/halvo/gen/compat"
	"github.com/halvo/halvo/internal/panel/compat/identity"
	"github.com/halvo/halvo/internal/panel/paneltest"
)

// part is what a path names besides the server.
type part map[string]string

func (p part) path(r *compat.Route, server string) string {
	path := strings.ReplaceAll(r.Path, "{server}", strings.TrimPrefix(server, "/api/client/servers/"))
	for name, reference := range p {
		path = strings.ReplaceAll(path, "{"+name+"}", reference)
	}
	return path
}

// parts gives a server one of everything that a path can name.
func (w *databaseWorld) parts(server string, u paneltest.User) part {
	w.t.Helper()
	w.exec(`DELETE FROM platform.rate_buckets`)
	post := func(path string, body any) object {
		w.t.Helper()
		res := w.send(w.t, u, http.MethodPost, w.path(server)+path, body)
		if res.Status != http.StatusOK {
			w.t.Fatalf("%s of %s: %d %s", path, server, res.Status, res.Body)
		}
		var out object
		res.JSON(w.t, &out)
		return out.attributes()
	}
	number := func(o object) string { return strconv.FormatFloat(o["id"].(float64), 'f', -1, 64) }
	out := part{}
	w.pause = w.succeed("password-of-" + server)
	database := post("/databases", map[string]string{"database": "world", "remote": "%"})
	w.pause = nil
	if out["database"], _ = database["id"].(string); out["database"] == "" {
		out["database"] = number(database)
	}
	out["schedule"] = number(post("/schedules", nightly("Nightly", nil)))
	out["task"] = number(post("/schedules/"+out["schedule"]+"/tasks", map[string]any{"action": "command", "payload": "say hi", "time_offset": 0}))
	_, out["backup"] = (&backupWorld{w.world}).done(server, "first")
	var membership, allocation string
	w.must(w.Pool.QueryRow(w.t.Context(), `SELECT id FROM authz.subusers WHERE server_id = $1`, w.servers[server]).Scan(&membership))
	uuid, err := identity.UUID(membership)
	w.must(err)
	out["user"] = uuid
	w.must(w.Pool.QueryRow(w.t.Context(), `SELECT id FROM infra.allocations WHERE server_id = $1 ORDER BY port DESC LIMIT 1`, w.servers[server]).Scan(&allocation))
	out["allocation"] = strconv.FormatInt(w.number(identity.Allocation, allocation).Number, 10)
	return out
}

func newPartsWorld(t *testing.T, d compat.Dialect) *databaseWorld {
	t.Helper()
	w := newDatabaseWorld(t, d)
	w.withBackups()
	w.subuser("Gamma", w.member, "server.files.read")
	w.subuser("Beta", w.member, "server.files.read")
	return w
}

// bodies are a request that is fine for the routes with a part in their path
// and take one.
var bodies = map[string]any{
	"C44": nightly("Renamed", nil), "C47": map[string]any{"action": "command", "payload": "say more", "time_offset": 0},
	"C48": map[string]any{"action": "command", "payload": "say less", "time_offset": 0}, "C52": map[string]any{"notes": "mine"},
	"C58": map[string]any{"permissions": []string{"control.start"}}, "C64": map[string]any{"name": "Renamed"}, "C66": map[string]any{"truncate": false},
}

// A part of another server has the answer of one that does not exist, whatever
// the body of the request is, and a reference that is none is not found either.
//
// Task: TASK-0531 AC-01 (S-01, T-A07)
func TestAttackHiddenPartsLookMissing(t *testing.T) {
	both(t, func(t *testing.T, d compat.Dialect) {
		w := newPartsWorld(t, d)
		own, foreign := w.parts("Alpha", w.owner), w.parts("Gamma", w.stranger)
		missing := part{"database": "9999", "schedule": "9999", "task": "9999", "allocation": "9999", "user": "00000000-0000-7000-8000-000000000000", "backup": "00000000-0000-7000-8000-000000000000"}
		if d == compat.Pterodactyl {
			missing["database"] = "aaaaaaaa"
		}
		before := w.state()
		seen := 0
		for _, r := range partsOfServers(d) {
			names := slices.DeleteFunc(slices.Sorted(maps.Keys(own)), func(name string) bool { return !strings.Contains(r.Path, "{"+name+"}") })
			for _, name := range names {
				seen++
				with := func(reference string) string {
					p := maps.Clone(own)
					p[name] = reference
					return p.path(r, w.path("Alpha"))
				}
				for body, in := range map[string]any{"no body": nil, "an empty one": map[string]any{}, "a wrong one": map[string]any{"name": 7, "action": "x", "permissions": 1}, "no JSON": "{", "a right one": bodies[r.ID]} {
					hidden, none := w.send(t, w.owner, r.Method, with(foreign[name]), in), w.send(t, w.owner, r.Method, with(missing[name]), in)
					if hidden.Status != none.Status || string(hidden.Body) != string(none.Body) || hidden.Status < 400 || hidden.Status >= 500 {
						t.Errorf("%s, %s, %s: hidden %d %s, missing %d %s", r.ID, name, body, hidden.Status, hidden.Body, none.Status, none.Body)
					}
					if body == "a right one" && none.Status != http.StatusNotFound {
						t.Errorf("%s, %s, %s: %d %s", r.ID, name, body, none.Status, none.Body)
					}
				}
				for _, reference := range []string{"%00", "a%00b", "%FF", "-1", "0", "1%20", "0x1", strings.Repeat("9", 40), strings.Repeat("a", 300)} {
					if res := w.send(t, w.owner, r.Method, with(reference), bodies[r.ID]); res.Status != http.StatusNotFound {
						t.Errorf("%s, %s %.20q: %d %s", r.ID, name, reference, res.Status, res.Body)
					}
				}
			}
		}
		if want := map[compat.Dialect]int{compat.Pterodactyl: 22, compat.Pelican: 23}[d]; seen != want {
			t.Errorf("%d references, want %d", seen, want)
		}
		w.unchanged(t, "the requests", before)
	})
}

// state is the content of every table that a request of a client can change,
// by its name. The budgets and the use of the keys are not part of it: an
// attempt counts.
func (w *world) state() map[string]string {
	w.t.Helper()
	rows, err := w.Pool.Query(w.t.Context(), `SELECT format('%I.%I', schemaname, tablename) FROM pg_tables
		WHERE schemaname NOT IN ('pg_catalog', 'information_schema') AND schemaname || '.' || tablename NOT IN ('platform.rate_buckets', 'platform.rate_counters', 'auth.api_keys', 'auth.sessions')`)
	w.must(err)
	var tables []string
	for rows.Next() {
		var name string
		w.must(rows.Scan(&name))
		tables = append(tables, name)
	}
	w.must(rows.Err())
	out := map[string]string{}
	for _, name := range tables {
		var content string
		w.must(w.Pool.QueryRow(w.t.Context(), `SELECT coalesce(string_agg(row, E'\n' ORDER BY row), '') FROM (SELECT t::text AS row FROM `+name+` t) x`).Scan(&content))
		out[name] = content
	}
	return out
}

func (w *world) unchanged(t *testing.T, what string, before map[string]string) {
	t.Helper()
	for name, content := range w.state() {
		if content != before[name] {
			t.Errorf("%s changed %s:\n%.2000s\nbefore:\n%.2000s", what, name, content, before[name])
		}
	}
}

// A request that is refused has changed nothing, however late the reason is
// found: every value that can be checked is checked before the first write.
//
// Task: TASK-0531 AC-01
// Task: TASK-0531 AC-03 (S-01)
func TestAttackRefusedChangesNothing(t *testing.T) {
	both(t, func(t *testing.T, d compat.Dialect) {
		w := newPartsWorld(t, d)
		w.must(w.App.Backups.ConfigureThrottle(100, 1))
		own := w.parts("Alpha", w.owner)
		w.exec(`UPDATE authz.subusers SET permissions = $2 WHERE server_id = $1`, w.servers["Alpha"], []string{"server.settings.rename", "server.subusers.update", "server.subusers.create", "server.backups.create", "server.startup.update"})
		w.subuser("Alpha", w.stranger, "server.files.read")
		w.exec(`INSERT INTO schedules.tasks (id, schedule_id, sequence, action, payload, offset_seconds, continue_on_failure)
			SELECT 'tsk_' || lpad(n::text, 26, '0'), id, n, 'command', '{"command": "x"}', 0, false FROM schedules.schedules, generate_series(2, 10) n WHERE server_id = $1`, w.servers["Alpha"])
		_, locked := (&backupWorld{w.world}).done("Alpha", "locked")
		w.exec(`UPDATE backups.backups SET locked = true WHERE name = 'locked'`)
		schedule, long := "/schedules/"+own["schedule"], strings.Repeat("x", 192)
		task := schedule + "/tasks/" + own["task"]
		strangers := strings.TrimPrefix(w.membership("Alpha", w.stranger), w.path("Alpha"))
		requests := map[string]struct {
			u            paneltest.User
			method, path string
			body         any
		}{
			"a database of a name that is taken":  {w.owner, http.MethodPost, "/databases", map[string]string{"database": "world", "remote": "%"}},
			"a database for no address":           {w.owner, http.MethodPost, "/databases", map[string]string{"database": "other", "remote": "10.0.0.0/33"}},
			"a schedule for a day that never is":  {w.owner, http.MethodPost, "/schedules", nightly("Never", map[string]any{"day_of_month": "30", "month": "2"})},
			"a new name, but no time":             {w.owner, http.MethodPost, schedule, nightly("New name", map[string]any{"minute": "61"})},
			"a task too many":                     {w.owner, http.MethodPost, schedule + "/tasks", map[string]any{"action": "command", "payload": "x", "time_offset": 0}},
			"a task at a place that is taken":     {w.owner, http.MethodPost, task, map[string]any{"action": "power", "payload": "stop", "time_offset": 9, "sequence_id": 2}},
			"a task of an action without payload": {w.owner, http.MethodPost, task, map[string]any{"action": "power", "payload": "explode", "time_offset": 9}},
			"notes with a control character":      {w.owner, http.MethodPost, "/network/allocations/1", map[string]any{"notes": "a\x01"}},
			"the primary address":                 {w.owner, http.MethodDelete, "/network/allocations/1", nil},
			"a subuser who is there":              {w.owner, http.MethodPost, "/users", map[string]any{"email": w.stranger.Email, "permissions": []string{"file.read"}}},
			"the owner as a subuser":              {w.owner, http.MethodPost, "/users", map[string]any{"email": w.owner.Email, "permissions": []string{"file.read"}}},
			"a new account with too much":         {w.member, http.MethodPost, "/users", map[string]any{"email": "new@example.com", "permissions": []string{"settings.rename", "file.delete"}}},
			"a new account with a wrong name":     {w.owner, http.MethodPost, "/users", map[string]any{"email": "new@example.com", "permissions": []string{"file.read", "file.x"}}},
			"grants, one of them not had":         {w.member, http.MethodPost, strangers, map[string]any{"permissions": []string{"file.read", "settings.rename", "file.delete"}}},
			"a backup that may not be locked":     {w.member, http.MethodPost, "/backups", map[string]any{"name": "x", "is_locked": true}},
			"a backup of a name that is too long": {w.owner, http.MethodPost, "/backups", map[string]any{"name": long}},
			"a locked backup":                     {w.owner, http.MethodDelete, "/backups/" + locked, nil},
			"a value against its rule":            {w.owner, http.MethodPut, "/startup/variable", map[string]any{"key": "GREETING", "value": strings.Repeat("a", 21)}},
			"a variable that is read-only":        {w.owner, http.MethodPut, "/startup/variable", map[string]any{"key": "BUILD_NUMBER", "value": "8"}},
			"a name, but no description":          {w.owner, http.MethodPost, "/settings/rename", map[string]any{"name": "New", "description": "a\x01"}},
			"a name and a forbidden description":  {w.member, http.MethodPost, "/settings/rename", map[string]any{"name": "New", "description": "new"}},
			"an image of nobody":                  {w.owner, http.MethodPut, "/settings/docker-image", map[string]any{"docker_image": "example.com/x:1"}},
		}
		if d == compat.Pelican {
			requests["a backup without a name"] = requests["a locked backup"]
			c := requests["a backup without a name"]
			c.method, c.path, c.body = http.MethodPut, "/backups/"+own["backup"]+"/rename", map[string]any{"name": long}
			requests["a backup without a name"] = c
		}
		for name, r := range requests {
			w.exec(`DELETE FROM platform.rate_buckets`)
			before := w.state()
			res := w.send(t, r.u, r.method, w.path("Alpha")+r.path, r.body)
			if res.Status < 400 || res.Status >= 500 {
				t.Errorf("%s: %d %s", name, res.Status, res.Body)
			}
			w.unchanged(t, name, before)
		}
	})
}

// The modes of several files are one request, and the node takes one file at a
// time: a mode that it refuses must not be found after the first file.
//
// Task: TASK-0531 AC-02
func TestAttackModesAllOrNothing(t *testing.T) {
	both(t, func(t *testing.T, d compat.Dialect) {
		w, node := newFileWorld(t, d)
		for _, mode := range []string{"4755", "2755", "1777", "7777", "888", "77", "", "07777"} {
			node.take()
			res := w.send(t, w.owner, http.MethodPost, w.path("Alpha")+"/files/chmod", map[string]any{"root": "/", "files": []any{map[string]string{"file": "serve.sh", "mode": "600"}, map[string]string{"file": "world.bin", "mode": mode}}})
			if res.Status != http.StatusUnprocessableEntity || !strings.Contains(string(res.Body), `"source_field":"files.1.mode"`) {
				t.Errorf("%q: %d %s", mode, res.Status, res.Body)
			}
			if got := node.operations(); len(got) != 0 || node.files["serve.sh"].mode != "0644" {
				t.Errorf("%q: the node got %v, and serve.sh has %s", mode, got, node.files["serve.sh"].mode)
			}
		}
		if res := w.send(t, w.owner, http.MethodPost, w.path("Alpha")+"/files/chmod", map[string]any{"root": "/", "files": []any{map[string]string{"file": "serve.sh", "mode": "0600"}}}); res.Status != http.StatusNoContent || node.files["serve.sh"].mode != "0600" {
			t.Errorf("0600: %d %s", res.Status, res.Body)
		}
	})
}

// A value that the native API refuses is refused here too, with the field of
// the request: the routes have no shorter way to the services.
//
// Task: TASK-0531 AC-01 (S-01, S-07, S-12)
func TestAttackNativeRulesHold(t *testing.T) {
	both(t, func(t *testing.T, d compat.Dialect) {
		w := newPartsWorld(t, d)
		w.must(w.App.Backups.ConfigureThrottle(100, 1))
		own := w.parts("Alpha", w.owner)
		cookie, native := w.Login(w.owner), "/api/client/servers/"+w.servers["Alpha"]
		var schedule, allocation string
		w.must(w.Pool.QueryRow(t.Context(), `SELECT id FROM schedules.schedules WHERE server_id = $1`, w.servers["Alpha"]).Scan(&schedule))
		allocation, _, err := w.ids.NativeID(t.Context(), identity.Allocation, 1)
		w.must(err)
		type object = map[string]any
		cron := "30 4 * * *"
		task := func(action string, payload any, change object) object {
			out := object{"action": action, "payload": object{action: payload}, "sequence": 5, "offset_seconds": 0}
			maps.Copy(out, change)
			return out
		}
		compatTask := func(action, payload string, change object) object {
			out := object{"action": action, "payload": payload, "time_offset": 0}
			maps.Copy(out, change)
			return out
		}
		type pair struct {
			native, path string
			in, body     object
			field        string
			method       string // of both, POST if empty
			compatMethod string
		}
		cases := map[string]pair{}
		for name, v := range map[string]string{"long": strings.Repeat("ä", 257), "control": "a\x7fb", "line": "a\nb"} {
			cases["notes "+name] = pair{native: "/allocations/" + allocation, path: "/network/allocations/1", in: object{"notes": v}, body: object{"notes": v}, field: "notes", method: http.MethodPatch, compatMethod: http.MethodPost}
		}
		for name, v := range map[string]string{"no at": "nobody", "two": "a@b@c", "space": "a b@example.com", "control": "a\x01@example.com", "only at": "@", "long": strings.Repeat("a", 250) + "@example.com"} {
			cases["email "+name] = pair{native: "/subusers", path: "/users", in: object{"email": v, "permissions": []string{"server.files.read"}}, body: object{"email": v, "permissions": []string{"file.read"}}, field: "email"}
		}
		for name, v := range map[string]string{"short": "", "sign": "a-b;", "umlaut": "wörld", "space": "a b c", "long": strings.Repeat("a", 49)} {
			cases["database "+name] = pair{native: "/databases", path: "/databases", in: object{"name": v}, body: object{"database": v, "remote": "%"}, field: "database"}
		}
		for name, v := range map[string]string{"bits": "10.0.0.0/33", "name": "host.example.com", "wildcard": "10.0.0.%", "mapped": "::ffff:10.0.0.1", "mask": "10.0.0.0/255.0.255.0", "slash": "%/8", "host bits": "10.0.0.0/08"} {
			cases["remote "+name] = pair{native: "/databases", path: "/databases", in: object{"name": "other", "remote": v}, body: object{"database": "other", "remote": v}, field: "remote"}
		}
		for name, v := range map[string]string{"empty": "", "long": strings.Repeat("ä", 192), "zero": "a\x00b"} {
			cases["schedule "+name] = pair{native: "/schedules", path: "/schedules", in: object{"name": v, "cron": cron}, body: nightly(v, nil), field: "name"}
			if v != "" { // without one the backup gets a name
				cases["backup "+name] = pair{native: "/backups", path: "/backups", in: object{"name": v}, body: object{"name": v}, field: "name"}
			}
		}
		for name, v := range map[string]string{"long": strings.Repeat("x", 1025), "control": "say \x1b[31m", "line": "stop\nstart"} {
			cases["command "+name] = pair{native: "/schedules/" + schedule + "/tasks", path: "/schedules/" + own["schedule"] + "/tasks", in: task("command", v, nil), body: compatTask("command", v, nil), field: "payload"}
		}
		for name, v := range map[string][]string{"long": {strings.Repeat("x", 513)}, "zero": {"a\x00"}, "many": strings.Split(strings.Repeat("a\n", 1000)+"a", "\n")} {
			text := strings.Join(v, "\n")
			cases["ignored "+name] = pair{native: "/backups", path: "/backups", in: object{"ignored": v}, body: object{"ignored": text}, field: "ignored"}
			cases["task ignored "+name] = pair{native: "/schedules/" + schedule + "/tasks", path: "/schedules/" + own["schedule"] + "/tasks", in: task("backup", object{"ignored": v}, nil), body: compatTask("backup", text, nil), field: "payload"}
		}
		if d == compat.Pelican {
			for name, v := range map[string][]string{"out": {"../x"}, "absolute": {"/etc"}, "twice": {"a", "a"}, "many": strings.Split(strings.Repeat("a\n", 1000)+"b", "\n")} {
				cases["delete "+name] = pair{native: "/schedules/" + schedule + "/tasks", path: "/schedules/" + own["schedule"] + "/tasks", in: task("delete_files", v, nil), body: compatTask("delete_files", strings.Join(v, "\n"), nil), field: "payload"}
			}
		}
		cases["power"] = pair{native: "/schedules/" + schedule + "/tasks", path: "/schedules/" + own["schedule"] + "/tasks", in: task("power", "explode", nil), body: compatTask("power", "explode", nil), field: "payload"}
		cases["offset"] = pair{native: "/schedules/" + schedule + "/tasks", path: "/schedules/" + own["schedule"] + "/tasks", in: task("power", "stop", object{"offset_seconds": 901}), body: compatTask("power", "stop", object{"time_offset": 901}), field: "time_offset"}
		cases["sequence"] = pair{native: "/schedules/" + schedule + "/tasks", path: "/schedules/" + own["schedule"] + "/tasks", in: task("power", "stop", object{"sequence": 11}), body: compatTask("power", "stop", object{"sequence_id": 11}), field: "sequence_id"}
		for name, v := range map[string]string{"long": strings.Repeat("x", 4097), "control": "a\x00b", "rule": strings.Repeat("ä", 21)} {
			cases["variable "+name] = pair{native: "/startup", path: "/startup/variable", in: object{"variables": object{"GREETING": v}}, body: object{"key": "GREETING", "value": v}, field: "value", method: http.MethodPatch, compatMethod: http.MethodPut}
		}
		for name, v := range map[string]string{"empty": "", "long": strings.Repeat("ä", 65), "control": "a\tb"} {
			cases["server "+name] = pair{native: "/settings", path: "/settings/rename", in: object{"name": v}, body: object{"name": v}, field: "name", method: http.MethodPatch, compatMethod: http.MethodPost}
		}
		for name, v := range map[string]string{"long": strings.Repeat("ä", 501), "control": "a\x01b"} {
			cases["description "+name] = pair{native: "/settings", path: "/settings/rename", in: object{"name": "Alpha", "description": v}, body: object{"name": "Alpha", "description": v}, field: "description", method: http.MethodPatch, compatMethod: http.MethodPost}
		}
		if d == compat.Pelican {
			c := cases["description long"]
			c.path, c.body = "/settings/description", object{"description": strings.Repeat("ä", 501)}
			cases["description alone"] = c
		}
		before := w.state()
		for name, c := range cases {
			w.exec(`DELETE FROM platform.rate_buckets`)
			if res := w.Do(paneltest.Request{Method: cmp.Or(c.method, http.MethodPost), Path: native + c.native, Cookie: cookie, Body: c.in}); res.Status != http.StatusUnprocessableEntity {
				t.Errorf("%s, natively: %d %s", name, res.Status, res.Body)
			}
			if res := w.send(t, w.owner, cmp.Or(c.compatMethod, http.MethodPost), w.path("Alpha")+c.path, c.body); res.Status != http.StatusUnprocessableEntity || !strings.Contains(string(res.Body), `"source_field":"`+c.field+`"`) {
				t.Errorf("%s: %d %.300s", name, res.Status, res.Body)
			}
		}
		w.unchanged(t, "a refused value", before)
	})
}
