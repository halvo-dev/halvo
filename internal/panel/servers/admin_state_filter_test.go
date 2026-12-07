package servers_test

import (
	"net/http"
	"slices"
	"testing"

	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/shared/ids"
)

// TASK-0321: listAdminServers takes egg_id and state, combined with the
// search, owner_id, node_id and the cursor; malformed values are 422 at
// their pointer.
// Task: TASK-0321 AC-03
func TestAdminServerListEggAndStateFilters(t *testing.T) {
	t.Parallel()
	w := newLW(t)
	other, _ := w.user("other")
	running := w.ownedServer(map[string]any{"name": "Lobby"})
	starting := w.ownedServer(map[string]any{"name": "Survival"})
	stopping := w.ownedServer(map[string]any{"name": "Creative"})
	offline := w.ownedServer(map[string]any{"name": "Lobby offline"})
	unknown := w.ownedServer(map[string]any{"name": "Skyblock"})
	installing := w.ownedServer(map[string]any{"name": "Lobby install"})
	suspended := w.mustCreateWith(nil, map[string]any{"owner_id": other.ID, "name": "Lobby suspended"})

	w.exec("UPDATE servers.servers SET runtime_state = 'running' WHERE id = $1", running)
	w.exec("UPDATE servers.servers SET runtime_state = 'starting' WHERE id = $1", starting)
	w.exec("UPDATE servers.servers SET runtime_state = 'stopping' WHERE id = $1", stopping)
	w.exec("UPDATE servers.servers SET runtime_state = 'offline' WHERE id IN ($1, $2, $3)", offline, installing, suspended)
	w.exec("UPDATE servers.servers SET runtime_state = 'unknown' WHERE id = $1", unknown)
	w.exec("UPDATE servers.servers SET install_state = 'running' WHERE id = $1", installing)
	w.exec("UPDATE servers.servers SET suspended_at = now() WHERE id = $1", suspended)

	// Two of the servers run an egg (the rest are test-server eggs).
	egg := w.p.CreateEgg(w.root, paneltest.EggDefinition())
	// The variables are keyed by (server, egg); the test-server ones go first.
	w.exec("DELETE FROM servers.server_variables WHERE server_id IN ($1, $2)", running, offline)
	w.exec("UPDATE servers.servers SET egg_id = $1 WHERE id IN ($2, $3)", egg.ID, running, offline)

	list := func(query string) []string {
		t.Helper()
		res := w.do(w.admin, http.MethodGet, "/api/application/servers?"+query, nil)
		okStatus(t, query, res, http.StatusOK)
		var body struct {
			Data []struct {
				ID string `json:"id"`
			} `json:"data"`
		}
		res.JSON(t, &body)
		out := make([]string, 0, len(body.Data))
		for _, it := range body.Data {
			out = append(out, it.ID)
		}
		return out
	}
	sorted := func(in ...string) []string {
		out := slices.Clone(in)
		slices.Sort(out)
		return out
	}
	check := func(name, query string, want ...string) {
		t.Helper()
		if got := list(query); !slices.Equal(got, sorted(want...)) {
			t.Fatalf("%s (%s): %v, want %v", name, query, got, sorted(want...))
		}
	}

	check("running", "state=running", running)
	check("starting or stopping", "state=transitioning", starting, stopping)
	check("offline", "state=offline", offline, installing, suspended)
	check("unknown", "state=unknown", unknown)
	check("installing", "state=installing", installing)
	check("suspended", "state=suspended", suspended)
	check("egg", "egg_id="+egg.ID, running, offline)
	check("unknown egg", "egg_id="+ids.New(ids.Egg))
	check("egg and state", "egg_id="+egg.ID+"&state=offline", offline)
	check("state and search", "state=offline&query=Lobby", offline, installing, suspended)
	check("state, search and owner", "state=offline&query=Lobby&owner_id="+w.owner.ID, offline, installing)
	check("state and node", "state=transitioning&node_id="+w.d.NodeID, starting, stopping)
	check("state and other node", "state=transitioning&node_id="+ids.New(ids.Node))

	// The cursor pages through the filtered list only.
	first := list("state=transitioning&limit=1")
	if len(first) != 1 {
		t.Fatalf("page 1: %v", first)
	}
	res := w.do(w.admin, http.MethodGet, "/api/application/servers?state=transitioning&limit=1", nil)
	var page struct {
		NextCursor *string `json:"next_cursor"`
	}
	res.JSON(t, &page)
	if page.NextCursor == nil {
		t.Fatalf("no next cursor: %s", res.Body)
	}
	second := list("state=transitioning&limit=1&cursor=" + *page.NextCursor)
	if got := append(first, second...); !slices.Equal(got, sorted(starting, stopping)) {
		t.Fatalf("pages: %v", got)
	}

	for _, tc := range []struct{ query, pointer string }{
		{"state=sleeping", "/state"},
		{"egg_id=egg_bad", "/egg_id"},
	} {
		res := w.do(w.admin, http.MethodGet, "/api/application/servers?"+tc.query, nil)
		okStatus(t, tc.query, res, http.StatusUnprocessableEntity)
		wantPointer(t, res, tc.pointer)
	}
}
