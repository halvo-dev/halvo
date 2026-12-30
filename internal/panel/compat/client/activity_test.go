package client_test

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	genactivity "github.com/halvo/halvo/gen/activity"
	"github.com/halvo/halvo/gen/compat"
	"github.com/halvo/halvo/internal/panel/paneltest"
)

// occurred is an event of the native log.
type occurred struct {
	name  genactivity.Name
	actor string // "key" or "user" of the owner, "member", or "system"
}

// log makes the events the whole native log, one a second.
func (w *world) log(events ...occurred) {
	w.t.Helper()
	tx, err := w.Pool.Begin(w.t.Context())
	w.must(err)
	defer func() { _ = tx.Rollback(w.t.Context()) }()
	// The log refuses to be changed; the test starts with an empty one.
	_, err = tx.Exec(w.t.Context(), `SET LOCAL session_replication_role = replica; DELETE FROM activity.event_subjects; DELETE FROM activity.events`)
	w.must(err)
	for i, e := range events {
		d, ok := genactivity.Describe(e.name)
		if !ok {
			w.t.Fatalf("no event %s", e.name)
		}
		kind, id, server, ip := e.actor, new(w.owner.ID), new(w.servers["Alpha"]), new("192.0.2.30")
		switch e.actor {
		case "key":
			kind, id = "api_key", new(w.keyIDs["owner"])
		case "member":
			kind, id = "user", new(w.member.ID)
		case "system":
			id, ip = nil, nil
		}
		if d.Scope != "server" {
			server = nil
		}
		var event int64
		at := w.Clock.Now().Add(time.Duration(i) * time.Second)
		w.must(tx.QueryRow(w.t.Context(), `INSERT INTO activity.events (occurred_at, event, scope, actor_kind, actor_id, ip, server_id, properties)
			VALUES ($1, $2, $3, $4, $5, $6::inet, $7, '{}') RETURNING id`, at, string(e.name), d.Scope, kind, id, ip, server).Scan(&event))
		subject, subjectID := "user", w.owner.ID
		if server != nil {
			subject, subjectID = "server", *server
		}
		_, err := tx.Exec(w.t.Context(), `INSERT INTO activity.event_subjects (event_id, occurred_at, position, subject_type, subject_id) VALUES ($1, $2, 0, $3, $4)`, event, at, subject, subjectID)
		w.must(err)
	}
	w.must(tx.Commit(w.t.Context()))
}

// native are the native events with the names of recorded ones. An event that
// Halvo does not have, or has only for its admins, is left out.
func native(recorded []object) []occurred {
	names := map[string]genactivity.Name{}
	for _, name := range genactivity.All() {
		if d, ok := genactivity.Describe(name); ok && d.Scope != "admin" {
			names[compat.UpstreamActivity(name)] = name
		}
	}
	out := []occurred{}
	for _, e := range recorded {
		if name, ok := names[e.text("event")]; ok {
			actor := "key"
			if e["is_api"] == false {
				actor = "system"
			}
			out = append(out, occurred{name, actor})
		}
	}
	return out
}

// asLogged adapts recorded events to those of log: Halvo has its own
// properties, and does not repeat the address of a key.
func asLogged(want object) {
	want["data"] = slices.DeleteFunc(want["data"].([]any), func(e any) bool {
		return len(native([]object{object(e.(map[string]any)).attributes()})) == 0
	})
	for _, e := range want.list() {
		e["id"], e["ip"], e["has_additional_metadata"] = regexpOf(`^[0-9a-f]{40}$`), nil, false
		if list, ok := e["properties"].([]any); !ok || len(list) > 0 {
			e["properties"] = map[string]any{}
		}
	}
}

// The activity of an account and of a server answers as recorded: the oldest
// first, a page at a time, with the event names of the other panels.
//
// Task: TASK-0530 AC-01
func TestActivityAsRecorded(t *testing.T) {
	both(t, func(t *testing.T, d compat.Dialect) {
		w := newWorld(t, d, paneltest.Options{})
		empty := func(want object) { // the properties of an event without any
			asLogged(want)
			if d == compat.Pelican {
				for _, e := range want.list() {
					e["properties"] = []any{}
				}
			}
		}
		// total is what the recording has without the events that Halvo has not.
		total := func(n int, adapt func(object)) func(object) {
			return func(want object) {
				adapt(want)
				pagination := want["meta"].(map[string]any)["pagination"].(map[string]any)
				size := pagination["per_page"].(float64)
				if pagination["count"].(float64) > float64(len(want.list())) {
					pagination["count"] = float64(len(want.list()))
				}
				pagination["total"], pagination["total_pages"] = float64(n), float64((n+int(size)-1)/int(size))
			}
		}

		account := native(w.recorded("C10/list").list())
		w.log(append(account, occurred{genactivity.ServerPowerStart, "key"})...) // what a user did on a server is not here
		if d == compat.Pelican {
			for _, name := range []string{"list", "page-2", "sort-timestamp-descending", "include"} {
				w.replay(t, "C10/"+name, w.owner, empty)
			}
		} else {
			// The recording begins with the creation of the user, which is an
			// event of the admins here.
			w.replay(t, "C10/list", w.owner, total(2, empty))
			w.replay(t, "C10/sort-timestamp-descending", w.owner, func(want object) {
				total(2, empty)(want)
				want["meta"].(map[string]any)["pagination"].(map[string]any)["links"] = map[string]any{}
			})
		}

		first := native(w.recorded("C21/list").list())
		last := native(w.recorded("C21/sort-timestamp-descending").list())
		slices.Reverse(last)
		n := int(w.recorded("C21/list")["meta"].(map[string]any)["pagination"].(map[string]any)["total"].(float64))
		events := slices.Clone(first)
		for len(events) < n-len(last) {
			events = append(events, occurred{genactivity.ServerSettingsRename, "key"})
		}
		w.log(append(events, last...)...)
		w.replay(t, "C21/sort-timestamp-descending", w.owner, empty)
		w.replay(t, "C21/include", w.owner, empty)
		w.replay(t, "C21/list", w.owner, func(want object) {
			empty(want)
			// One more event is on the page in the place of the one that Halvo
			// has not.
			page := want["data"].([]any)
			more := map[string]any{}
			for k, v := range want.list()[0] {
				more[k] = v
			}
			more["event"], more["is_api"] = "server:settings.rename", true
			want["data"] = append(page, map[string]any{"object": "activity_log", "attributes": more})
		})
		if d == compat.Pelican {
			w.replay(t, "C21/page-2", w.owner, empty)
		}
		backups := native(w.recorded("C21/filter-event").list())
		w.log(append(slices.Clone(first), backups...)...)
		w.replay(t, "C21/filter-event", w.owner, empty)
	})
}

// The filter finds a part of the name of the other panels, in the order that
// the request asks for, and the actor is only ever the user of the key.
//
// Task: TASK-0530 AC-01, negative case 1
func TestActivityFilterAndActor(t *testing.T) {
	both(t, func(t *testing.T, d compat.Dialect) {
		w := newWorld(t, d, paneltest.Options{})
		w.log(occurred{genactivity.ServerPowerStart, "key"}, occurred{genactivity.ServerPowerStop, "member"}, occurred{genactivity.ServerPowerKill, "user"},
			occurred{genactivity.ServerSettingsRename, "system"}, occurred{genactivity.AccountPasswordChange, "user"})
		events := func(u paneltest.User, path string) string {
			out := []string{}
			for _, e := range w.get(t, u, path).list() {
				actor := "-"
				if relations, ok := e["relationships"].(map[string]any); ok {
					if actor = "null"; relations["actor"].(map[string]any)["object"] == "user" {
						actor = e.relation("actor").text("email")
					}
				}
				out = append(out, fmt.Sprintf("%s %v %s", e.text("event"), e["is_api"], actor))
			}
			return strings.Join(out, ", ")
		}
		server := w.path("Alpha") + "/activity"
		owner, member := w.owner.Email, w.member.Email
		w.exec(`UPDATE authz.subusers SET permissions = '{server.activity.read}'`)
		for _, c := range []struct {
			u          paneltest.User
			path, want string
		}{
			{w.owner, server, "server:power.start true -, server:power.stop false -, server:power.kill false -, server:settings.rename false -"},
			{w.owner, server + "?filter[event]=POWER&sort=-timestamp", "server:power.kill false -, server:power.stop false -, server:power.start true -"},
			{w.owner, server + "?filter[event]=start,rename", "server:power.start true -, server:settings.rename false -"},
			{w.owner, server + "?filter[event]=password", ""},
			{w.owner, server + "?include=actor", "server:power.start true " + owner + ", server:power.stop false null, server:power.kill false " + owner + ", server:settings.rename false null"},
			{w.member, server + "?include=actor", "server:power.start true null, server:power.stop false " + member + ", server:power.kill false null, server:settings.rename false null"},
			{w.owner, "/api/client/account/activity?include=actor", "user:account.password-changed false " + owner},
			{w.member, "/api/client/account/activity", ""},
			{w.admin, "/api/client/account/activity", ""},
		} {
			if got := events(c.u, c.path); got != c.want {
				t.Errorf("%s of %s: %s, want %s", c.path, c.u.Username, got, c.want)
			}
		}
		// The actor is loaded once, not for every event.
		cost := func(events int) int64 {
			w.log(slices.Repeat([]occurred{{genactivity.ServerPowerKill, "user"}}, events)...)
			w.get(t, w.owner, server+"?include=actor") // fills the caches
			before := w.Pool.Stat().AcquireCount()
			if got := len(w.get(t, w.owner, server+"?include=actor&per_page=100").list()); got != events {
				t.Fatalf("%d events, want %d", got, events)
			}
			return w.Pool.Stat().AcquireCount() - before
		}
		if one, many := cost(1), cost(50); one != many {
			t.Errorf("a page of 50 events costs %d connections, one of a single event %d", many, one)
		}
		for path, code := range map[string]string{"?filter[ip]=192": "InvalidFilterQuery", "?sort=event": "InvalidSortQuery"} {
			refused(t, path, w.send(t, w.owner, http.MethodGet, server+path, nil), http.StatusBadRequest, code, "")
		}
		// The text of the member's address is nowhere in what the owner reads.
		if res := w.send(t, w.owner, http.MethodGet, server+"?include=actor", nil); strings.Contains(string(res.Body), member) {
			t.Errorf("the owner sees the address of another actor: %s", res.Body)
		}
	})
}
