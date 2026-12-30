package application_test

import (
	"net/http"
	"net/http/httptest"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/halvo/halvo/gen/compat"
	"github.com/halvo/halvo/internal/panel/eggs/format"
	"github.com/halvo/halvo/internal/panel/paneltest"
)

// moreServers adds n servers that are like the given one and belong to owner,
// each with a subuser and a database.
func (w *world) moreServers(server, n int, owner, subuser paneltest.User) {
	w.t.Helper()
	host := w.databaseHost()
	w.exec(`INSERT INTO servers.servers SELECT (jsonb_populate_record(s, jsonb_build_object('id', 'srv_01m82v7m00ee9a1gxjf9j9' || lpad(i::text, 4, '0'),
 'owner_id', $2::text, 'external_id', NULL, 'primary_allocation_id', NULL, 'db_prefix', databases.new_prefix()))).* FROM servers.servers s, generate_series(1, $3::integer) i WHERE s.id = $1`,
		w.servers[server], owner.ID, n)
	w.exec(`INSERT INTO servers.server_variables (server_id, egg_id, env_name, value) SELECT s.id, v.egg_id, v.env_name, v.value FROM servers.servers s, servers.server_variables v
WHERE v.server_id = $1 AND s.id LIKE 'srv\_01m82v7m00ee9a1gxjf9j9%'`, w.servers[server])
	w.exec(`INSERT INTO authz.subusers (id, server_id, user_id, permissions, created_at, updated_at)
SELECT 'sub_' || substr(id, 5), id, $1, '{server.files.read}', now(), now() FROM servers.servers WHERE id LIKE 'srv\_01m82v7m00ee9a1gxjf9j9%'`, subuser.ID)
	w.exec(`INSERT INTO databases.databases (id, host_id, server_id, schema, username, state, host_credential_version, created_at)
SELECT 'db_' || substr(s.id, 5), h.id, s.id, s.db_prefix || '_a', s.db_prefix || '_a', 'ready', h.credential_version, now()
FROM servers.servers s, databases.hosts h WHERE h.id = $1 AND s.id LIKE 'srv\_01m82v7m00ee9a1gxjf9j9%'`, host.ID)
}

// A user can own more servers than one read has.
//
// Task: TASK-0528 AC-01 (A01, S-07)
func TestManyServersOfAUser(t *testing.T) {
	both(t, func(t *testing.T, d compat.Dialect) {
		w := newWorld(t, d).seed()
		owner, subuser := w.CreateUser("owner", false), w.CreateUser("subuser", false)
		w.moreServers(0, 250, owner, subuser)
		include := "servers.subusers,servers.databases,servers.allocations"
		found := 0
		for _, u := range answer(t, w.call("A01", http.MethodGet, "/users?per_page=100&include="+include, nil), http.StatusOK).list() {
			if u.text("username") != "owner" {
				continue
			}
			for _, s := range u.list("relationships", "servers") {
				if len(s.list("relationships", "subusers")) == 1 && len(s.list("relationships", "databases")) == 1 {
					found++
				}
			}
		}
		if found != 250 {
			t.Errorf("%d servers with a subuser and a database, want 250", found)
		}
	})
}

// A server is in the answer as often as it is included, with its values each
// time. An answer that does not reach the limit is not refused, although what
// the handler loads for it counts, too.
//
// Task: TASK-0528 (S-07)
func TestAttackServerAnswersAreBounded(t *testing.T) {
	both(t, func(t *testing.T, d compat.Dialect) {
		w := newWorld(t, d).seed()
		w.moreServers(0, 30, w.CreateUser("owner", false), w.CreateUser("subuser", false))
		requests := [][2]string{
			{"A24", "/servers?per_page=100&include=user.servers"}, {"A24", "/servers?per_page=100&include=node.servers"},
			{"A24", "/servers?per_page=100&include=subusers.server"}, {"A24", "/servers?per_page=100&include=databases.server"},
			{"A01", "/users?per_page=100&include=servers.variables"}, {"A09", "/nodes?per_page=100&include=servers.variables"},
		}
		if d == compat.Pelican {
			requests = append(requests, [2]string{"A47", "/eggs?per_page=100&include=servers.variables"})
		}
		for _, r := range requests {
			w.maxAnswer = 0 // the default
			res := w.call(r[0], http.MethodGet, r[1], nil)
			answer(t, res, http.StatusOK)
			size := res.Body.Len()
			w.maxAnswer = size / 2
			tooLarge(t, r[1], w.call(r[0], http.MethodGet, r[1], nil))
			w.maxAnswer = 3 * size
			if res := w.call(r[0], http.MethodGet, r[1], nil); res.Code != http.StatusOK {
				t.Errorf("%s: %d for an answer of %d bytes with three times that as the limit", r[1], res.Code, size)
			}
		}
	})
}

// The users of a server choose its values. Loading stops at the limit, before
// the servers that follow.
//
// Task: TASK-0528 (S-07)
func TestAttackLoadingServersStopsAtTheLimit(t *testing.T) {
	w := newWorld(t, compat.Pelican).seed()
	owner := w.CreateUser("owner", false)
	name := w.row(1, `SELECT env_name FROM servers.server_variables WHERE server_id = $1 ORDER BY env_name LIMIT 1`, w.servers[0])[0]
	w.exec(`UPDATE servers.server_variables SET value = repeat('x', $3) WHERE server_id = $1 AND env_name = $2`, w.servers[0], name, format.MaxValueBytes)
	w.moreServers(0, 350, owner, w.CreateUser("subuser", false))
	reads := 0
	w.App.Servers.Pool = w.TracedPool(func(sql string) {
		if strings.Contains(sql, "-- name: GetServersByIDs ") {
			reads++
		}
	})
	w.maxAnswer = 150 * format.MaxValueBytes
	tooLarge(t, "the servers of a user", w.call("A01", http.MethodGet, "/users?per_page=100&include=servers", nil))
	if reads == 0 || reads > 2 {
		t.Errorf("%d reads of servers, want at most 2 of 4", reads)
	}
}

// longRules gives the egg of the servers 50 variables with 6 KB of rules each,
// which every server of it shows.
func (w *world) longRules() {
	w.t.Helper()
	egg, err := w.App.Eggs.Get(w.t.Context(), w.admin, w.eggs[0])
	w.must(err)
	values := make([]string, 30)
	for i := range values {
		values[i] = strconv.Itoa(i) + strings.Repeat("x", 200)
	}
	def := egg.Definition
	for i := range 50 {
		name := "LONG_" + strconv.Itoa(i)
		def.Variables = append(def.Variables, format.Variable{EnvName: name, Name: name, Default: values[0], UserAccess: "read",
			Rules: format.Rules{Type: "enum", Required: true, Values: values}})
	}
	_, err = w.App.Eggs.Update(w.t.Context(), w.admin, egg.ID, egg.Version, def)
	w.must(err)
}

// The largest answers with the real limit: 100 servers, each with the 1,000 of
// its owner, and an owner with 1,000 servers and their variables. What a request
// allocates does not grow with the rules of the egg for each server.
//
// Task: TASK-0528 (S-07)
func TestAttackMemoryOfRefusedServers(t *testing.T) { //nolint:paralleltest // measures the memory of the process
	w := newWorldAlone(t, compat.Pterodactyl)
	w.seed()
	w.longRules()
	w.moreServers(0, 1000, w.CreateUser("owner", false), w.CreateUser("subuser", false))
	w.exec(`UPDATE servers.servers SET owner_id = (SELECT owner_id FROM servers.servers WHERE id LIKE 'srv\_01m82v7m00ee9a1gxjf9j9%' LIMIT 1)`)
	for _, r := range []struct {
		route, path string
		refused     bool
	}{
		{"A24", "/servers?per_page=100&include=user.servers", true},
		{"A01", "/users?per_page=100&include=servers.variables", true},
		{"A24", "/servers?per_page=100&include=subusers.server,subusers.user", false},
		{"A24", "/servers?per_page=100&include=variables.parent", false},
	} {
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		res := w.call(r.route, http.MethodGet, r.path, nil)
		runtime.ReadMemStats(&after)
		used := (after.TotalAlloc - before.TotalAlloc) >> 20
		t.Logf("%s: %d with %d bytes, %d MiB", r.path, res.Code, res.Body.Len(), used)
		// Another refusal, such as that of an include, loads nothing.
		if r.refused && !strings.Contains(res.Body.String(), "too large") || !r.refused && res.Code != http.StatusOK {
			t.Errorf("%s: %d %.300s", r.path, res.Code, res.Body)
		}
		if used > 192 {
			t.Errorf("%s: %d MiB", r.path, used)
		}
	}
}

// A request that waits for a node needs a place, of which a user has 16. It
// changes nothing without one, and a request that does not wait needs none.
//
// Task: TASK-0528 (S-08, S-09), D30
func TestAttackWaitingServerRequests(t *testing.T) {
	both(t, func(t *testing.T, d compat.Dialect) {
		w, _ := recordedServers(t, d)
		build := map[string]any{"allocation": 3, "limits": map[string]any{"memory": 200}, "feature_limits": map[string]any{"databases": 1, "backups": 1}}
		release := w.fullOfWaits()
		answer(t, w.call("A33", http.MethodPost, "/servers/3/reinstall", nil), http.StatusNoContent)
		answer(t, w.call("A28", http.MethodPatch, "/servers/2/build", build), http.StatusOK)
		before := w.state()
		build["limits"] = map[string]any{"memory": 220}
		type request struct {
			route, method, path string
			in                  any
		}
		requests := []request{
			{"A28", http.MethodPatch, "/servers/2/build", build},
			{"A29", http.MethodPatch, "/servers/2/startup", w.request("A29/startup", nil)},
			{"A36", http.MethodDelete, "/servers/5", nil},
		}
		if d == compat.Pelican {
			w.exec(`UPDATE infra.nodes SET data_tls_spki_sha256 = decode(repeat('ab', 32), 'hex')`)
			w.exec(`UPDATE servers.servers SET restore_state = 'running' WHERE id = $1`, w.servers[0])
			before = w.state()
			requests = append(requests, request{"A34", http.MethodPost, "/servers/1/transfer", map[string]any{"node_id": 2}})
		}
		results := make([]*httptest.ResponseRecorder, len(requests))
		var all sync.WaitGroup
		for i, r := range requests {
			all.Go(func() { results[i] = w.call(r.route, r.method, r.path, r.in) })
		}
		all.Wait()
		for i, res := range results {
			if res.Code != http.StatusTooManyRequests || res.Header().Get("Retry-After") == "" {
				t.Errorf("%s: %d %s", requests[i].route, res.Code, res.Body)
			}
		}
		if w.state() != before {
			t.Error("a refused request changed something")
		}
		release()
		w.meanwhile(1, func() { answer(t, w.call("A28", http.MethodPatch, "/servers/2/build", build), http.StatusOK) }, func() { w.finish(1, "") })
		w.meanwhile(4, func() { answer(t, w.call("A36", http.MethodDelete, "/servers/5", nil), http.StatusNoContent) }, func() { w.finish(4, "") })
		w.fullOfWaits()() // every request gave its place back
	})
}
