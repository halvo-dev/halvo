package application_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"reflect"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/halvo/halvo/gen/compat"
	"github.com/halvo/halvo/internal/panel/compat/application"
	"github.com/halvo/halvo/internal/panel/compat/core"
	"github.com/halvo/halvo/internal/panel/compat/core/coretest"
	"github.com/halvo/halvo/internal/panel/compat/identity"
	"github.com/halvo/halvo/internal/panel/databases"
	"github.com/halvo/halvo/internal/panel/eggs/format"
	"github.com/halvo/halvo/internal/panel/infra"
)

// bigEggs adds n eggs with an installation script of size bytes and the tags.
func (w *world) bigEggs(n, size int, tags ...string) {
	w.t.Helper()
	egg, err := w.App.Eggs.Get(w.t.Context(), w.admin, w.eggs[0])
	w.must(err)
	def := egg.Definition
	install := format.Install{Image: "debian:12", Shell: "bash", TimeoutSeconds: 60}
	if def.Install != nil {
		install = *def.Install
	}
	install.Script = strings.Repeat("x", size)
	def.Install, def.Tags = &install, tags
	for i := range n {
		def.Name = "Big " + strconv.Itoa(i)
		_, err := w.App.Eggs.Create(w.t.Context(), w.admin, def)
		w.must(err)
	}
}

// row is one row of the database as text.
func (w *world) row(columns int, query string, args ...any) []string {
	w.t.Helper()
	out := make([]string, columns)
	into := make([]any, columns)
	for i := range out {
		into[i] = &out[i]
	}
	w.must(w.Pool.QueryRow(w.t.Context(), query, args...).Scan(into...))
	return out
}

// moreAllocations adds n free allocations to a node.
func (w *world) moreAllocations(node, n int) {
	w.t.Helper()
	prefix := w.row(1, `SELECT split_part(id, '_', 1) FROM infra.allocations LIMIT 1`)[0] + "_01m82v7m00ee9a1gxjf9j" + strconv.Itoa(node)
	w.exec(`INSERT INTO infra.allocations (id, node_id, ip, port, created_at)
SELECT $1 || lpad(i::text, 4, '0'), $2, '198.51.100.7', 30000 + i, now() FROM generate_series(1, $3::integer) i`, prefix, w.nodes[node], n)
}

// tooLarge expects the refusal of an answer for its size, and no other 400.
func tooLarge(t *testing.T, what string, res *httptest.ResponseRecorder) {
	t.Helper()
	if text := res.Body.String(); res.Code != http.StatusBadRequest || !strings.Contains(text, "This list is too large") {
		t.Errorf("%s: %d with %d bytes, want 400 for the size: %.300s", what, res.Code, len(text), text)
	}
}

// The limit is the one of the whole answer: an egg or an allocation counts
// under every item that has it.
//
// Task: TASK-0529 (S-07)
func TestAttackAnswersAreBounded(t *testing.T) {
	const size = 20_000 // of a script; the limit is twenty times that
	seed := func(t *testing.T, d compat.Dialect, tags ...string) *world {
		t.Helper()
		w := newWorld(t, d)
		w.seedNodes()
		w.seedEggs()
		w.bigEggs(10, size, tags...)
		w.maxAnswer = 20 * size
		return w
	}
	t.Run("eggs", func(t *testing.T) {
		w := seed(t, compat.Pterodactyl, "big")
		at := "/nests/" + strconv.FormatInt(w.nests()["big"], 10) + "/eggs"
		if got := answer(t, w.call("A45", http.MethodGet, at, nil), http.StatusOK).list(); len(got) != 10 {
			t.Errorf("%d eggs", len(got))
		}
		tooLarge(t, "the eggs of the nest of each egg", w.call("A45", http.MethodGet, at+"?include=nest.eggs", nil))
	})
	t.Run("nests", func(t *testing.T) {
		w := seed(t, compat.Pterodactyl, "a", "b", "c", "d")
		answer(t, w.call("A44", http.MethodGet, "/nests/"+strconv.FormatInt(w.nests()["a"], 10)+"?include=eggs", nil), http.StatusOK)
		tooLarge(t, "the eggs of four nests", w.call("A43", http.MethodGet, "/nests?include=eggs", nil))
	})
	t.Run("mounts", func(t *testing.T) {
		w := seed(t, compat.Pelican, "big")
		w.exec(`INSERT INTO infra.mounts (id, name, description, source_path, target_path, read_only, user_mountable, created_at)
SELECT 'mnt_01m82v7m00ee9a1gxjf9j38ra' || i, 'M' || i, '', '/srv/m' || i, '/mnt/m' || i, false, false, now() FROM generate_series(1, 4) i`)
		w.exec(`INSERT INTO infra.mount_eggs (mount_id, egg_id) SELECT m.id, e.id FROM infra.mounts m, eggs.eggs e`)
		reads := 0
		w.App.Eggs.Pool = w.TracedPool(func(sql string) {
			if strings.Contains(sql, "-- name: GetEggs ") {
				reads++
			}
		})
		w.number(identity.Mount, "mnt_01m82v7m00ee9a1gxjf9j38ra1")
		answer(t, w.call("A59", http.MethodGet, "/mounts/1?include=eggs", nil), http.StatusOK)
		tooLarge(t, "the eggs of four mounts", w.call("A58", http.MethodGet, "/mounts?include=eggs", nil))
		if reads != 2 {
			t.Errorf("%d reads of the eggs for two requests: each mount reads its own", reads)
		}
	})
	t.Run("allocations", func(t *testing.T) {
		both(t, func(t *testing.T, d compat.Dialect) {
			w := newWorld(t, d)
			w.seedNodes()
			w.moreAllocations(0, 600)
			w.maxAnswer = 1 << 20
			if got := answer(t, w.call("A16", http.MethodGet, "/nodes/1/allocations?per_page=10000", nil), http.StatusOK).list(); len(got) < 600 {
				t.Errorf("%d allocations", len(got))
			}
			tooLarge(t, "the allocations of the node of each allocation", w.call("A16", http.MethodGet, "/nodes/1/allocations?per_page=10000&include=node.allocations", nil))
		})
	})
}

// A handler stops loading at the limit.
//
// Task: TASK-0529 (S-07)
func TestAttackLoadingStopsAtTheLimit(t *testing.T) {
	t.Run("eggs", func(t *testing.T) {
		w := newWorld(t, compat.Pelican)
		w.seedEggs()
		w.bigEggs(1, 10_000, "big")
		// Three reads of 100 eggs; the limit is in the second one.
		w.exec(`INSERT INTO eggs.eggs SELECT (jsonb_populate_record(e, jsonb_build_object('id', 'egg_01m82v7m00ee9a1gxjf9j3' || lpad(i::text, 4, '0'), 'export_uuid', gen_random_uuid()))).*
FROM eggs.eggs e, generate_series(1, 250) i WHERE e.definition->>'name' = 'Big 0'`)
		reads := 0
		w.App.Eggs.Pool = w.TracedPool(func(sql string) {
			if strings.Contains(sql, "-- name: GetEggs ") {
				reads++
			}
		})
		w.maxAnswer = 1_500_000
		tooLarge(t, "every egg", w.call("A47", http.MethodGet, "/eggs", nil))
		if reads != 2 {
			t.Errorf("%d reads of eggs, want 2 of 3", reads)
		}
	})
	t.Run("allocations", func(t *testing.T) {
		both(t, func(t *testing.T, d compat.Dialect) {
			w := newWorld(t, d)
			w.seedNodes()
			w.moreAllocations(0, 600)
			w.moreAllocations(1, 600)
			numbered := `SELECT count(*) FROM compat.legacy_ids WHERE kind = 'allocation'`
			before := w.count(numbered)
			w.maxAnswer = 100_000
			tooLarge(t, "the allocations of every node", w.call("A09", http.MethodGet, "/nodes?include=allocations", nil))
			if after := w.count(numbered); after != before {
				t.Errorf("%d allocations got a number for an answer that nobody gets", after-before)
			}
		})
	})
	t.Run("databases", func(t *testing.T) {
		w := newWorld(t, compat.Pelican).seed()
		w.databaseHost()
		w.jobs(w.succeed)
		answer(t, w.call("A40", http.MethodPost, "/servers/1/databases", map[string]any{"database": "world", "remote": "%", "host": 1}), http.StatusCreated)
		// Three pages of them.
		w.exec(`INSERT INTO databases.databases SELECT (jsonb_populate_record(d, jsonb_build_object('id', left(d.id, -4) || lpad(i::text, 4, '0'), 'schema', d.schema || i, 'username', d.username || i))).*
FROM databases.databases d, generate_series(1, 250) i`)
		opened, pages := 0, 0
		w.App.Databases.Pool = w.TracedPool(func(sql string) {
			if strings.Contains(sql, "FOR UPDATE") {
				opened++
			}
			if strings.Contains(sql, "WHERE d.host_id=$1") {
				pages++
			}
		})
		numbered := `SELECT count(*) FROM compat.legacy_ids WHERE kind = 'database'`
		before := w.count(numbered)
		w.maxAnswer = 150 * int(reflect.TypeFor[databases.Database]().Size())
		tooLarge(t, "the databases of every host", w.call("A53", http.MethodGet, "/database-hosts?include=databases.password", nil))
		if after := w.count(numbered); opened > 0 || pages != 2 || after != before {
			t.Errorf("%d pages, %d passwords opened and %d numbers for an answer that nobody gets", pages, opened, after-before)
		}
	})
}

// The largest case of the review with the real limit: 5,000 allocations with
// the 5,000 of their node would be about 3 GB.
//
// Task: TASK-0529 (S-07)
func TestAttackMemoryOfARefusedAnswer(t *testing.T) { //nolint:paralleltest // measures the memory of the process
	w := newWorldAlone(t, compat.Pterodactyl)
	w.seedNodes()
	w.moreAllocations(0, 5000)
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	res := w.call("A16", http.MethodGet, "/nodes/1/allocations?per_page=10000&include=node.allocations", nil)
	runtime.ReadMemStats(&after)
	tooLarge(t, "allocations", res)
	// All that the request ever allocated, so its peak is below that. It reads
	// the 5,000 allocations twice and checks a permission for each of them,
	// which is about 80 MiB and grows with their number, not with its square.
	used := (after.TotalAlloc - before.TotalAlloc) >> 20
	t.Logf("%d MiB", used)
	if used > 128 {
		t.Errorf("%d MiB for a refused answer", used)
	}
}

// Every list that is put together for an answer counts, also when the items in
// it were read once: a thousand mounts can each have the same thousand eggs.
//
// Task: TASK-0529 (S-07)
func TestAttackEveryListCounts(t *testing.T) {
	const items = 10
	limit := 3 * items * int(reflect.TypeFor[compat.ApplicationAllocationItem]().Size())
	res := coretest.FixtureOf(t, "pterodactyl A16/list").Replay(t, func(_ context.Context, call *core.Call) (core.Reply, error) {
		for n := range 3 {
			if err := application.PickAllocations(call, items); err != nil {
				t.Errorf("list %d was refused within the limit", n+1)
			}
		}
		return core.Reply{Body: compat.ApplicationAllocationPage{Data: []compat.ApplicationAllocationItem{}}}, application.PickAllocations(call, 1)
	}, func(w *coretest.World) { w.Config.MaxAnswerBytes = limit })
	tooLarge(t, "one item more than the limit", res)
}

// A user waits for 16 jobs at the same time. The next request changes nothing
// and does not hold back another user.
//
// Task: TASK-0529 (S-08, S-09), D30
func TestAttackWaitingRequestsOfOneUser(t *testing.T) {
	both(t, func(t *testing.T, d compat.Dialect) {
		w := newWorld(t, d).seed()
		w.databaseHost()
		other := w.CreateUser("other-admin", true)
		release := w.fullOfWaits()
		in := map[string]any{"database": "shop", "remote": "%", "host": 1}
		res := w.call("A40", http.MethodPost, "/servers/1/databases", in)
		if res.Code != http.StatusTooManyRequests || res.Header().Get("Retry-After") == "" {
			t.Errorf("the 17th request: %d %s", res.Code, res.Body)
		}
		if n := w.count(`SELECT count(*) FROM databases.databases`); n != 0 {
			t.Errorf("a refused request created %d databases", n)
		}
		w.jobs(w.succeed)
		answer(t, w.callAs(other, "A40", http.MethodPost, "/servers/1/databases", in), http.StatusCreated)
		reset := func() *httptest.ResponseRecorder {
			return w.call("A41", http.MethodPost, "/servers/1/databases/1/reset-password", nil)
		}
		if res := reset(); res.Code != http.StatusTooManyRequests {
			t.Errorf("a new password: %d %s", res.Code, res.Body)
		}
		release()
		w.jobs(w.succeed)
		answer(t, reset(), http.StatusNoContent)
		in["database"] = "more"
		w.jobs(w.succeed)
		answer(t, w.call("A40", http.MethodPost, "/servers/1/databases", in), http.StatusCreated)
		w.fullOfWaits()() // every request gave its place back
	})
}

// fullOfWaits takes the 16 places of the root admin.
func (w *world) fullOfWaits() (release func()) {
	w.t.Helper()
	call := &core.Call{Subject: w.admin}
	var done []func()
	for range 16 {
		start := time.Now()
		end, err := w.services.Wait(w.t.Context(), call)
		if err != nil || time.Since(start) > 4*time.Second {
			w.t.Fatalf("place %d after %s: %v", len(done)+1, time.Since(start), err)
		}
		done = append(done, end)
	}
	return func() {
		for _, end := range done {
			end()
		}
	}
}

// What a compatible request may write is what a native one may.
//
// Task: TASK-0529 (S-12)
func TestAttackNativeChecksOfTexts(t *testing.T) {
	both(t, func(t *testing.T, d compat.Dialect) {
		w := newWorld(t, d)
		w.seedNodes()
		before := w.tables()
		for _, alias := range []string{"a\nb\u001b[31m", "a\u0000b", "a\u0085b", strings.Repeat("a", infra.MaxAliasRunes+1)} {
			refused(t, w.call("A17", http.MethodPost, "/nodes/1/allocations", map[string]any{"ip": "192.0.2.99", "alias": alias, "ports": []string{"2000"}}),
				http.StatusUnprocessableEntity, "ValidationException", "alias")
		}
		if d == compat.Pterodactyl {
			for _, long := range []string{"a\u0000b", "a\u0007b", strings.Repeat("a", 192)} {
				refused(t, w.call("A21", http.MethodPost, "/locations", map[string]any{"short": "nul", "long": long}), http.StatusUnprocessableEntity, "ValidationException", "long")
				refused(t, w.call("A22", http.MethodPatch, "/locations/1", map[string]any{"short": "fra", "long": long}), http.StatusUnprocessableEntity, "ValidationException", "long")
			}
		} else {
			tags := make([]string, infra.MaxNodeTags+1)
			for i := range tags {
				tags[i] = "tag-" + strconv.Itoa(i)
			}
			refused(t, w.send("A14/update", w.root, body(t, map[string]any{"tags": tags})), http.StatusUnprocessableEntity, "ValidationException", "tags")
		}
		if after := w.tables(); after != before {
			t.Errorf("a refused request changed something:\n%s\n%s", before, after)
		}
		if d == compat.Pelican { // the largest list, with an entry twice
			tags := make([]string, infra.MaxNodeTags+1)
			for i := range tags {
				tags[i] = "tag-" + strconv.Itoa(i%infra.MaxNodeTags)
			}
			answer(t, w.send("A14/update", w.root, body(t, map[string]any{"tags": tags})), http.StatusOK)
		}
	})
}

// writes has a request for every write route whose answer can have
// relationships. They run in the order of the contract, on one seeded world.
var writes = map[string]func(w *world, include func(*coretest.Fixture)) *httptest.ResponseRecorder{
	"A04": sends("A04/create", nil),
	"A05": sends("A05/update", nil),
	"A06": sends("A06/assign", nil),
	"A07": sends("A07/remove", nil),
	"A13": sends("A13/create", map[string]any{"name": "third", "fqdn": "third.example.com"}),
	"A14": sends("A14/update", map[string]any{"description": "Changed"}),
	"A21": sends("A21/create", map[string]any{"short": "fresh"}),
	"A22": sends("A22/update", map[string]any{"short": "renamed"}),
	"A27": sends("A27/details", nil),
	"A28": sends("A28/build", nil),
	"A29": func(w *world, include func(*coretest.Fixture)) *httptest.ResponseRecorder {
		w.finish(1, "") // the change of A28
		return sends("A29/startup", nil)(w, include)
	},
	"A30": sends("A30/create", map[string]any{"name": "Gamma", "external_id": nil, "allocation": map[string]any{"default": 9}}),
	"A40": func(w *world, include func(*coretest.Fixture)) *httptest.ResponseRecorder {
		w.jobs(w.succeed)
		return sends("A40/create", map[string]any{"database": "shop", "host": 1})(w, include)
	},
	"A50": func(w *world, include func(*coretest.Fixture)) *httptest.ResponseRecorder {
		return w.send("A50/import", w.root, func(f *coretest.Fixture) { greeting(f); include(f) })
	},
	"A55": sends("A55/create", nil),
	"A56": sends("A56/update", map[string]any{"name": "Changed"}),
	"A63": sends("A63/create", nil),
	"A64": sends("A64/add", nil),
	"A65": sends("A65/add", nil),
	"A66": sends("A66/add", nil),
	"A67": sends("A67/update", map[string]any{"user_mountable": true}),
	"A74": sends("A74/create", map[string]any{"permissions": []string{"viewList user", "view user"}}),
	"A75": sends("A75/update", nil),
}

func sends(name string, fields map[string]any) func(*world, func(*coretest.Fixture)) *httptest.ResponseRecorder {
	return func(w *world, include func(*coretest.Fixture)) *httptest.ResponseRecorder {
		w.t.Helper()
		return w.send(name, w.root, func(f *coretest.Fixture) { body(w.t, fields)(f); include(f) })
	}
}

// A request that has changed something never answers that a list is too large:
// the client would send it again. It answers without the relationships that it
// asked for, which the same request has under the normal limit.
//
// Task: TASK-0529, TASK-0528 (S-07)
func TestAttackAWriteIsNeverRefusedForItsAnswer(t *testing.T) {
	const normal, tiny = 0, 1
	both(t, func(t *testing.T, d compat.Dialect) {
		t.Run("normal", func(t *testing.T) { everyWrite(t, d, normal, true) })
		t.Run("tiny", func(t *testing.T) { everyWrite(t, d, tiny, false) })
	})
}

// everyWrite sends every write route that can have relationships with all of
// them and expects its success, with or without the relationships.
func everyWrite(t *testing.T, d compat.Dialect, limit int, relationships bool) {
	t.Helper()
	w, _ := recordedServers(t, d)
	w.databaseHost()
	if d == compat.Pelican {
		w.seedRoles()
	}
	state := func() string {
		return w.Snapshot() + w.tables() + w.row(1, `SELECT string_agg(n::text, '|' ORDER BY id) FROM infra.nodes n`)[0]
	}
	sent := 0
	w.maxAnswer = limit
	for _, route := range compat.Routes() {
		if route.Method == http.MethodGet || !strings.HasPrefix(route.ID, "A") || !route.Dialects.Has(d) || len(compat.Includes(route.Resource)) == 0 || route.Response == nil {
			continue
		}
		request, ok := writes[route.ID]
		if !ok {
			// The routes of a later task; with their handler they need a request here.
			if res := w.call(route.ID, route.Method, strings.TrimPrefix(strings.ReplaceAll(strings.ReplaceAll(route.Path, "{", ""), "}", ""), "/api/application"), map[string]any{}); res.Code != http.StatusNotImplemented {
				t.Errorf("%s %s has no request in this test: %d %s", route.ID, route.Path, res.Code, res.Body)
			}
			continue
		}
		var names []string
		for _, include := range compat.Includes(route.Resource) {
			if include.Dialects.Has(d) {
				names = append(names, include.Name)
			}
		}
		before := state()
		res := request(w, func(f *coretest.Fixture) { f.Request.Query = "include=" + strings.Join(names, ",") })
		text := res.Body.String()
		if res.Code != route.Status || strings.Contains(text, `"relationships"`) != relationships || !strings.Contains(text, `"attributes"`) {
			t.Errorf("%s: %d %.500s, want %d and relationships %t", route.ID, res.Code, text, route.Status, relationships)
		}
		if state() == before {
			t.Errorf("%s changed nothing", route.ID)
		}
		sent++
	}
	if want := map[compat.Dialect]int{compat.Pterodactyl: 11, compat.Pelican: 21}[d]; sent < want {
		t.Errorf("%d writes, want %d", sent, want)
	}
}

// The answer to an update has the relationships whenever the one to a read
// has them: what the update itself reads does not count.
//
// Task: TASK-0529
func TestUpdateHasTheRelationshipsOfARead(t *testing.T) {
	both(t, func(t *testing.T, d compat.Dialect) {
		w := newWorld(t, d)
		w.seedNodes()
		w.moreAllocations(0, 600)
		low, high := 1, 1<<20 // the smallest limit that the read needs
		for low < high {
			w.maxAnswer = (low + high) / 2
			if w.call("A11", http.MethodGet, "/nodes/1?include=allocations", nil).Code == http.StatusOK {
				high = w.maxAnswer
			} else {
				low = w.maxAnswer + 1
			}
		}
		for _, tc := range []struct{ limit, allocations int }{{low + 1000, 600}, {low - 1000, 0}} {
			w.maxAnswer = tc.limit
			got := answer(t, w.send("A14/update", w.root, func(f *coretest.Fixture) {
				body(t, map[string]any{"description": "Changed"})(f)
				f.Request.Query = "include=allocations"
			}), http.StatusOK).attributes()
			var list []object
			if got["relationships"] != nil {
				list = got.list("relationships", "allocations")
			}
			if len(list) < tc.allocations || tc.allocations == 0 && len(list) > 0 {
				t.Errorf("limit %d, a read needs %d: %d allocations", tc.limit, low, len(list))
			}
		}
	})
}
