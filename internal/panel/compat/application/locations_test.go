package application_test

import (
	"context"
	"maps"
	"net/http"
	"net/http/httptest"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/halvo/halvo/gen/compat"
	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/compat/identity"
	"github.com/halvo/halvo/internal/panel/servers"
)

func (w *world) nodeTags(node int, tags ...string) {
	w.t.Helper()
	_, err := w.App.Servers.UpdateNodeSettings(w.t.Context(), w.admin, w.nodes[node], servers.SettingsUpdate{Tags: new(append([]string{}, tags...))})
	w.must(err)
}

// location returns the attributes of a location by its number, or nil.
func (w *world) location(number int64) object {
	w.t.Helper()
	res := w.call("A20", http.MethodGet, "/locations/"+strconv.FormatInt(number, 10), nil)
	if res.Code == http.StatusNotFound {
		return nil
	}
	return answer(w.t, res, http.StatusOK).attributes()
}

// locations returns the numbers by the short name.
func (w *world) locations() map[string]int64 {
	w.t.Helper()
	out := map[string]int64{}
	for _, l := range answer(w.t, w.call("A19", http.MethodGet, "/locations", nil), http.StatusOK).list() {
		out[l.text("short")] = l.int("id")
	}
	return out
}

// AC: SPEC-0016 AC-06 (A21 to A23)
func TestReplayLocationWrites(t *testing.T) {
	w := newWorld(t, compat.Pterodactyl)
	w.replay("A21/create")
	refused(t, w.send("A21/create", w.root, nil), http.StatusUnprocessableEntity, "ValidationException", "short")
	refused(t, w.call("A21", http.MethodPost, "/locations", map[string]any{"short": "Not a tag"}), http.StatusUnprocessableEntity, "ValidationException", "short")
	for _, short := range []string{"nyc", "TMP"} {
		answer(t, w.call("A21", http.MethodPost, "/locations", map[string]any{"short": short, "long": "Temporary"}), http.StatusCreated)
	}
	if got := w.location(3); got.text("short") != "tmp" {
		t.Fatalf("a tag has small letters: %v", got)
	}
	w.replay("A22/update")
	w.replay("A23/delete")
	refused(t, w.send("A23/delete", w.root, nil), http.StatusNotFound, "NotFoundHttpException", "")

	w.seedNodes()
	w.replay("A23/has-nodes")
}

// The number of a location belongs to the text of its tag (SPEC-0016 D16):
// a rename through this API keeps it, one in the panel does not, and a tag
// that comes back has its old number again.
//
// Task: TASK-0529 AC-02
func TestLocationNumbers(t *testing.T) {
	w := newWorld(t, compat.Pterodactyl)
	w.seedNodes()
	patch := func(number int64, in map[string]any) object {
		t.Helper()
		return answer(t, w.call("A22", http.MethodPatch, "/locations/"+strconv.FormatInt(number, 10), in), http.StatusOK).attributes()
	}

	// A rename here changes the tag on the nodes and keeps the number.
	if got := patch(1, map[string]any{"short": "ber", "long": "Berlin"}); got.int("id") != 1 || got.text("short") != "ber" || got.text("long") != "Berlin" {
		t.Fatalf("renamed: %v", got)
	}
	if tags := w.count(`SELECT count(*) FROM infra.node_tags WHERE tag = 'ber' AND node_id = $1`, w.nodes[0]); tags != 1 {
		t.Fatal("the node does not have the new tag")
	}
	if got := answer(t, w.call("A11", http.MethodGet, "/nodes/1", nil), http.StatusOK).attributes().int("location_id"); got != 1 {
		t.Fatalf("location of the node: %d", got)
	}
	// Only the long name.
	if got := patch(1, map[string]any{"short": "ber"}); got.text("long") != "Berlin" {
		t.Fatalf("the long name is gone: %v", got)
	}
	refused(t, w.call("A22", http.MethodPatch, "/locations/1", map[string]any{"short": "nyc"}), http.StatusUnprocessableEntity, "ValidationException", "short")

	// This location is there for its node only, not because someone created it.
	w.exec(`DELETE FROM compat.locations WHERE tag = 'nyc'`)
	// Another tag in the panel is another location, and the old one keeps its
	// number for the day that it comes back.
	w.nodeTags(1, "bos")
	known := w.locations()
	if _, there := known["nyc"]; there || known["bos"] <= 2 {
		t.Fatalf("after a change in the panel: %v", known)
	}
	if got := w.location(2); got != nil {
		t.Fatalf("a location without a node that nobody created: %v", got)
	}
	w.nodeTags(1, "nyc")
	if again := w.locations(); again["nyc"] != 2 {
		t.Fatalf("the tag came back with another number: %v", again)
	}

	// Deleted and created again: the same number.
	created := answer(t, w.call("A21", http.MethodPost, "/locations", map[string]any{"short": "tmp"}), http.StatusCreated).attributes().int("id")
	path := "/locations/" + strconv.FormatInt(created, 10)
	answer(t, w.call("A23", http.MethodDelete, path, nil), http.StatusNoContent)
	if got := w.location(created); got != nil {
		t.Fatalf("deleted: %v", got)
	}
	if again := answer(t, w.call("A21", http.MethodPost, "/locations", map[string]any{"short": "tmp"}), http.StatusCreated).attributes().int("id"); again != created {
		t.Fatalf("created again with %d, was %d", again, created)
	}

	// A rename to a name that had a number once ends that number for ever.
	answer(t, w.call("A23", http.MethodDelete, path, nil), http.StatusNoContent)
	if got := patch(1, map[string]any{"short": "tmp"}); got.int("id") != 1 {
		t.Fatalf("renamed: %v", got)
	}
	if got := w.location(created); got != nil {
		t.Fatalf("the number of the old location: %v", got)
	}
	// The name that was free after the rename gets a new number.
	if again := answer(t, w.call("A21", http.MethodPost, "/locations", map[string]any{"short": "ber"}), http.StatusCreated).attributes().int("id"); again == 1 {
		t.Fatal("two locations with one number")
	}
}

// A key for one node renames its location to the tag of a node that it does not
// see. That does not tell the tag, and the other location keeps its number and
// its long name.
//
// AC: SPEC-0016 AC-03 (S-01)
// Task: TASK-0529 AC-02
func TestAttackRenameLocationToAHiddenOne(t *testing.T) {
	w := newWorld(t, compat.Pterodactyl)
	w.seedNodes()
	w.exec(`DELETE FROM compat.locations WHERE tag = 'nyc'`)
	u := w.role("one-node", authz.NodeScope{NodeIDs: []string{w.nodes[0]}}, permissions.AdminNodesRead, permissions.AdminNodesManage)
	rename := func(short string) *httptest.ResponseRecorder {
		t.Helper()
		return w.callAs(u, "A22", http.MethodPatch, "/locations/1", map[string]any{"short": short, "long": "Mine"})
	}
	for _, path := range []string{"/locations/2", "/locations/99"} { // hidden and missing
		if res := w.callAs(u, "A20", http.MethodGet, path, nil); res.Code != http.StatusNotFound {
			t.Errorf("%s: %d %s", path, res.Code, res.Body)
		}
	}
	if got := answer(t, rename("ber"), http.StatusOK).attributes(); got.int("id") != 1 {
		t.Fatalf("a free name: %v", got)
	}
	if got := answer(t, rename("nyc"), http.StatusOK).attributes(); got.int("id") != 2 || got["long"] != nil {
		t.Fatalf("the name of the hidden location: %v", got)
	}
	if got := w.location(1); got != nil {
		t.Errorf("the location that became one with the other: %v", got)
	}
	for _, path := range []string{"/nodes/1", "/nodes/2"} {
		if got := answer(t, w.call("A11", http.MethodGet, path, nil), http.StatusOK).attributes().int("location_id"); got != 2 {
			t.Errorf("location of %s: %d", path, got)
		}
	}
}

// The nodes without a tag are in one location that nobody can change.
func TestUntaggedLocation(t *testing.T) {
	w := newWorld(t, compat.Pterodactyl)
	w.seedNodes()
	w.nodeTags(0)
	number := w.locations()["untagged"]
	if number == 0 || answer(t, w.call("A11", http.MethodGet, "/nodes/1", nil), http.StatusOK).attributes().int("location_id") != number {
		t.Fatalf("location of a node without a tag: %d", number)
	}
	path := "/locations/" + strconv.FormatInt(number, 10)
	refused(t, w.call("A22", http.MethodPatch, path, map[string]any{"short": "other"}), http.StatusUnprocessableEntity, "ValidationException", "short")
	refused(t, w.call("A23", http.MethodDelete, path, nil), http.StatusBadRequest, "HasActiveNodesException", "")
	nodes := answer(t, w.call("A20", http.MethodGet, path+"?include=nodes", nil), http.StatusOK).attributes().list("relationships", "nodes")
	if !slices.ContainsFunc(nodes, func(n object) bool { return n.int("id") == 1 }) || len(nodes) != 1 {
		t.Fatalf("nodes %v", nodes)
	}
	w.nodeTags(0, "fra")
	if _, there := w.locations()["untagged"]; there {
		t.Error("a location for no node")
	}
}

// atOnce runs the calls in their order, all of them from a time when none has
// changed anything: each has read the locations when the first one writes.
func (w *world) atOnce(calls ...func() *httptest.ResponseRecorder) []*httptest.ResponseRecorder {
	w.t.Helper()
	tx, err := w.Pool.Begin(w.t.Context())
	w.must(err)
	defer func() { _ = tx.Rollback(context.Background()) }()
	w.must(w.App.Infra.LockTagNames(w.t.Context(), tx))
	out, done := make([]*httptest.ResponseRecorder, len(calls)), make(chan struct{})
	for i, call := range calls {
		go func() { out[i] = call(); done <- struct{}{} }()
		for w.count(`SELECT count(*) FROM pg_locks WHERE locktype = 'advisory' AND NOT granted AND database = (SELECT oid FROM pg_database WHERE datname = current_database())`) <= i {
			runtime.Gosched()
		}
	}
	w.must(tx.Commit(w.t.Context()))
	for range calls {
		<-done
	}
	return out
}

// Of two requests at the same time, the second one sees what the first one
// did: it is refused, and no number is lost.
//
// Task: TASK-0529
func TestAttackLocationRequestsAtTheSameTime(t *testing.T) {
	const at = "/locations/1"
	send := func(w *world, route, method, path string, in map[string]any) func() *httptest.ResponseRecorder {
		return func() *httptest.ResponseRecorder {
			if in == nil {
				return w.call(route, method, path, nil)
			}
			return w.call(route, method, path, in)
		}
	}
	create := map[string]any{"short": "fresh", "long": "Fresh"}
	for name, tc := range map[string]struct {
		first, second func(w *world) func() *httptest.ResponseRecorder
		want          [2]int
		locations     map[string]int64
	}{
		"two renames": {
			func(w *world) func() *httptest.ResponseRecorder {
				return send(w, "A22", http.MethodPatch, at, map[string]any{"short": "alpha"})
			},
			func(w *world) func() *httptest.ResponseRecorder {
				return send(w, "A22", http.MethodPatch, at, map[string]any{"short": "beta"})
			},
			[2]int{http.StatusOK, http.StatusNotFound}, map[string]int64{"alpha": 1, "nyc": 2, "own": 3},
		},
		"a rename and a new long name": {
			func(w *world) func() *httptest.ResponseRecorder {
				return send(w, "A22", http.MethodPatch, at, map[string]any{"short": "alpha"})
			},
			func(w *world) func() *httptest.ResponseRecorder {
				return send(w, "A22", http.MethodPatch, at, map[string]any{"short": "fra", "long": "Late"})
			},
			[2]int{http.StatusOK, http.StatusNotFound}, map[string]int64{"alpha": 1, "nyc": 2, "own": 3},
		},
		"a deletion and a rename": {
			func(w *world) func() *httptest.ResponseRecorder {
				return send(w, "A23", http.MethodDelete, "/locations/3", nil)
			},
			func(w *world) func() *httptest.ResponseRecorder {
				return send(w, "A22", http.MethodPatch, "/locations/3", map[string]any{"short": "beta"})
			},
			[2]int{http.StatusNoContent, http.StatusNotFound}, map[string]int64{"fra": 1, "nyc": 2},
		},
		"a rename and a deletion": {
			func(w *world) func() *httptest.ResponseRecorder {
				return send(w, "A22", http.MethodPatch, "/locations/3", map[string]any{"short": "beta"})
			},
			func(w *world) func() *httptest.ResponseRecorder {
				return send(w, "A23", http.MethodDelete, "/locations/3", nil)
			},
			[2]int{http.StatusOK, http.StatusNotFound}, map[string]int64{"fra": 1, "nyc": 2, "beta": 3},
		},
		"two creations": {
			func(w *world) func() *httptest.ResponseRecorder {
				return send(w, "A21", http.MethodPost, "/locations", create)
			},
			func(w *world) func() *httptest.ResponseRecorder {
				return send(w, "A21", http.MethodPost, "/locations", map[string]any{"short": "fresh", "long": "Second"})
			},
			[2]int{http.StatusCreated, http.StatusUnprocessableEntity}, map[string]int64{"fra": 1, "nyc": 2, "own": 3, "fresh": 4},
		},
		"a creation and a rename to its name": {
			func(w *world) func() *httptest.ResponseRecorder {
				return send(w, "A21", http.MethodPost, "/locations", create)
			},
			func(w *world) func() *httptest.ResponseRecorder {
				return send(w, "A22", http.MethodPatch, at, map[string]any{"short": "fresh"})
			},
			[2]int{http.StatusCreated, http.StatusUnprocessableEntity}, map[string]int64{"fra": 1, "nyc": 2, "own": 3, "fresh": 4},
		},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t, compat.Pterodactyl)
			w.seedNodes()
			w.exec(`DELETE FROM compat.locations`)
			answer(t, w.call("A21", http.MethodPost, "/locations", map[string]any{"short": "own"}), http.StatusCreated)
			res := w.atOnce(tc.first(w), tc.second(w))
			for i, r := range res {
				if r.Code != tc.want[i] {
					t.Errorf("request %d: %d %s, want %d", i+1, r.Code, r.Body, tc.want[i])
				}
			}
			if got := w.locations(); !maps.Equal(got, tc.locations) {
				t.Errorf("locations %v, want %v", got, tc.locations)
			}
			if _, there := tc.locations["fresh"]; there && w.location(4).text("long") != "Fresh" {
				t.Errorf("the location of the first request: %v", w.location(4))
			}
		})
	}
}

// A created location without a node is hidden from a key for one node. A
// rename to its name tells nothing about it and leaves it its number, as with
// the location of a hidden node.
//
// Task: TASK-0529 (S-01)
func TestAttackRenameLocationToAHiddenCreatedOne(t *testing.T) {
	w := newWorld(t, compat.Pterodactyl)
	w.seedNodes()
	answer(t, w.call("A21", http.MethodPost, "/locations", map[string]any{"short": "spare", "long": "Spare"}), http.StatusCreated)
	spare := w.locations()["spare"]
	u := w.role("one-node", authz.NodeScope{NodeIDs: []string{w.nodes[0]}}, permissions.AdminNodesRead, permissions.AdminNodesManage)
	if res := w.callAs(u, "A20", http.MethodGet, "/locations/"+strconv.FormatInt(spare, 10), nil); res.Code != http.StatusNotFound {
		t.Errorf("a location of no node: %d %s", res.Code, res.Body)
	}
	answer(t, w.callAs(u, "A22", http.MethodPatch, "/locations/1", map[string]any{"short": "spare", "long": "Mine"}), http.StatusOK)
	if got := w.location(spare); got.text("short") != "spare" || got.text("long") != "Spare" {
		t.Errorf("the hidden location: %v", got)
	}
}

// A location is deleted after the request has read the created locations and
// before it reads their numbers, which gives it its number again. The request
// still finds that it is gone.
//
// Task: TASK-0529
func TestAttackLocationDeletedWhileItIsRead(t *testing.T) {
	for name, send := range map[string]func(w *world) *httptest.ResponseRecorder{
		"a new name": func(w *world) *httptest.ResponseRecorder {
			return w.call("A22", http.MethodPatch, "/locations/3", map[string]any{"short": "beta"})
		},
		"a new long name": func(w *world) *httptest.ResponseRecorder {
			return w.call("A22", http.MethodPatch, "/locations/3", map[string]any{"short": "own", "long": "Late"})
		},
		"a deletion": func(w *world) *httptest.ResponseRecorder {
			return w.call("A23", http.MethodDelete, "/locations/3", nil)
		},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t, compat.Pterodactyl)
			w.seedNodes()
			w.exec(`DELETE FROM compat.locations`)
			answer(t, w.call("A21", http.MethodPost, "/locations", map[string]any{"short": "own"}), http.StatusCreated)
			deleted := false
			traced, err := identity.New(w.TracedPool(func(sql string) {
				if deleted || !strings.Contains(sql, "-- name: LegacyIDsOf ") {
					return
				}
				deleted = true
				if err := w.App.Servers.ChangeUnusedNodeTag(context.Background(), w.admin, "own", func(ctx context.Context, tx pgx.Tx) error { return w.ids.DeleteLocation(ctx, tx, "own") }); err != nil {
					t.Errorf("deletion: %v", err)
				}
			}), w.Clock, func(context.Context) (bool, error) { return true, nil })
			w.must(err)
			w.services.Identity = traced
			res := send(w)
			w.services.Identity = w.ids
			if !deleted {
				t.Error("the location was not deleted meanwhile")
			}
			refused(t, res, http.StatusNotFound, "NotFoundHttpException", "")
			if got := w.locations(); !maps.Equal(got, map[string]int64{"fra": 1, "nyc": 2}) {
				t.Errorf("locations %v", got)
			}
		})
	}
}
