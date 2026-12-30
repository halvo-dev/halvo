package application_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/halvo/halvo/gen/compat"
	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/compat/core/coretest"
	"github.com/halvo/halvo/internal/panel/infra"
	"github.com/halvo/halvo/internal/panel/servers"
)

// AC: SPEC-0016 AC-06 (A09 to A11, A16, A19, A20, A43 to A49)
func TestReplayReads(t *testing.T) {
	both(t, func(t *testing.T, d compat.Dialect) {
		w, _ := recordedServers(t, d)
		list := []string{
			"A09/list", "A09/include", "A09/filter-name", "A09/page-2", "A09/sort-memory-descending", "A10/deployable", "A11/one", "A11/include",
			"A16/list", "A16/include", "A16/page-2", "A16/filter-ip", "A16/filter-port", "A16/filter-ip-alias", "A16/filter-unassigned",
		}
		if d == compat.Pterodactyl {
			list = append(list, "A19/list", "A19/include", "A19/page-2", "A19/filter-short", "A19/sort-id-descending", "A20/one", "A20/include",
				"A43/list", "A43/include", "A43/page-2", "A44/one", "A44/include", "A45/list", "A45/include", "A46/one", "A46/include", "A46/other-nest")
		} else {
			list = append(list, "A47/list", "A47/include", "A47/page-2", "A48/one", "A48/include")
		}
		for _, name := range list {
			w.replay(name)
		}
		if d == compat.Pelican {
			w.replayWith("A49/export-json", nil, func(want object) { // the file of the native export
				want["_comment"], want["image"] = "Egg exported by Halvo in the PLCN_v3 format.", want["icon"]
				delete(want, "icon")
				want["exported_at"] = strings.Replace(want.text("exported_at"), "+00:00", "Z", 1)
				config := object(want["config"].(map[string]any)) //nolint:forcetypeassert // of a recording
				config["files"] = laterNames(config.text("files"))
				bySort(want["variables"], func(v any) any { return v })
			})
		}
	})
}

// A node that no daemon has joined has no capacity, and the SFTP port and the
// upload limit are those of every new node.
//
// AC: SPEC-0016 AC-06 (A13)
func TestCreateNode(t *testing.T) {
	both(t, func(t *testing.T, d compat.Dialect) {
		w := newWorld(t, d)
		refuse := func(field string, fields map[string]any) {
			t.Helper()
			refused(t, w.send("A13/create", w.root, body(t, fields)), http.StatusUnprocessableEntity, "ValidationException", field)
			if n := w.count(`SELECT count(*) FROM infra.nodes`); n != 0 {
				t.Fatalf("%s: %d nodes", field, n)
			}
		}
		if d == compat.Pterodactyl {
			refuse("location_id", map[string]any{"location_id": 99})
			answer(t, w.call("A21", http.MethodPost, "/locations", map[string]any{"short": "fra", "long": "Frankfurt"}), http.StatusCreated)
		} else {
			refuse("tags.0", map[string]any{"tags": []string{"Not a tag!"}})
		}
		refuse("fqdn", map[string]any{"fqdn": "not a host"})
		refuse("memory_overallocate", map[string]any{"memory_overallocate": -1})
		refused(t, w.send("A13/create", w.root, nil), http.StatusUnprocessableEntity, "ValidationException", "scheme")

		w.replayWith("A13/create", native, func(want object) {
			a := want.attributes()
			a["memory"], a["disk"], a["upload_size"] = 0.0, 0.0, 1048576.0
			if d == compat.Pelican { // upstream leaves out what the request did not have
				a["description"], a["daemon_sftp_alias"], a["daemon_config"] = nil, nil, nil
			}
		})
		if tags := w.count(`SELECT count(*) FROM infra.node_tags WHERE tag = 'fra'`); tags != 1 {
			t.Fatalf("%d nodes with the tag", tags)
		}
		refused(t, w.send("A13/create", w.root, native), http.StatusConflict, "ConflictHttpException", "")
	})
}

// seeded changes the attributes of a recorded first node to the resources of
// the seeded servers: the recording changed a server in between.
func seeded(d compat.Dialect, node object) {
	resources := map[string]any{"memory": 512.0, "disk": 4096.0}
	if d == compat.Pelican {
		resources["cpu"] = 200.0
	}
	node["allocated_resources"] = resources
}

// AC: SPEC-0016 AC-06 (A14), D31
func TestUpdateNode(t *testing.T) {
	both(t, func(t *testing.T, d compat.Dialect) {
		w := newWorld(t, d).seed()
		before := func(want object) { seeded(d, want.attributes()) }
		w.replayWith("A14/update", native, nil)
		w.replayWith("A14/maintenance-on", native, before)
		w.replayWith("A14/maintenance-off", native, before)
		w.replayWith("A11/after-maintenance-off", nil, func(want object) {
			before(want)
			want.attributes()["maintenance_mode"] = false // the original Pelican panel leaves it on
		})

		update := func(fields map[string]any) object {
			t.Helper()
			return answer(t, w.send("A14/update", w.root, body(t, fields)), http.StatusOK).attributes()
		}
		// What Halvo keeps, and what it only accepts.
		got := update(map[string]any{"memory_overallocate": 20, "disk_overallocate": 30, "public": false, "upload_size": 256,
			"memory": 1, "disk": 1, "behind_proxy": true, "description": "Changed"})
		for field, want := range map[string]any{"memory_overallocate": 20.0, "disk_overallocate": 30.0, "public": false, "upload_size": 256.0,
			"memory": 4096.0, "disk": 20480.0, "behind_proxy": false, "description": "Changed"} {
			if got[field] != want {
				t.Errorf("%s = %v, want %v", field, got[field], want)
			}
		}
		// The name and the address stay until TASK-0704.
		changed := map[string]any{"name": "other", "fqdn": "other.example.com", "daemon_listen": 9090}
		if d == compat.Pelican {
			changed["daemon_connect"] = 9090
		}
		for field, value := range changed {
			refused(t, w.send("A14/update", w.root, body(t, map[string]any{field: value, "description": "Refused"})), http.StatusUnprocessableEntity, "ValidationException", field)
		}
		refused(t, w.send("A14/update", w.root, nil), http.StatusUnprocessableEntity, "ValidationException", "scheme")
		refused(t, w.send("A14/update", w.root, body(t, map[string]any{"disk_overallocate": 1001})), http.StatusUnprocessableEntity, "ValidationException", "disk_overallocate")
		if got := answer(t, w.call("A11", http.MethodGet, "/nodes/1", nil), http.StatusOK).attributes(); got["description"] != "Changed" {
			t.Errorf("a refused update changed the node: %v", got)
		}
	})
}

// The SFTP port is one of the settings that a daemon has from NodeLink v1.13
// on. An older one refuses the change as a whole.
//
// AC: SPEC-0016 AC-06 (A14), D31
func TestUpdateNodeSFTPPort(t *testing.T) {
	w := newWorld(t, compat.Pterodactyl)
	w.seedNodes()
	move := func(port int) *httptest.ResponseRecorder {
		return w.send("A14/update", w.root, body(t, map[string]any{"daemon_sftp": port, "description": strconv.Itoa(port)}))
	}
	if got := answer(t, move(2222), http.StatusOK).attributes(); got["daemon_sftp"] != 2222.0 || got["description"] != "2222" {
		t.Errorf("moved: %v", got)
	}
	refused(t, move(0), http.StatusUnprocessableEntity, "ValidationException", "daemon_sftp")
	w.exec(`UPDATE infra.nodes SET contract_version = $1`, infra.UploadSFTPContractVersion)
	refused(t, move(2223), http.StatusServiceUnavailable, "HttpException", "")
	if n := w.count(`SELECT count(*) FROM infra.nodes WHERE description = '2222'`); n != 1 {
		t.Error("a refused change of the port changed the description")
	}
}

// A refused update changes nothing, whichever of its fields is the wrong one.
func TestUpdateNodeAllOrNothing(t *testing.T) {
	both(t, func(t *testing.T, d compat.Dialect) {
		w := newWorld(t, d)
		w.seedNodes()
		state := func() string {
			return answer(t, w.call("A11", http.MethodGet, "/nodes/1", nil), http.StatusOK).attributes().json(t) + w.tables()
		}
		before := state()
		wrong := map[string]any{"description": "a\u0001b", "upload_size": 2_000_000, "disk_overallocate": 1001, "daemon_sftp": 0}
		if d == compat.Pelican { // the other one has no such fields
			wrong["daemon_sftp_alias"], wrong["cpu"] = "bad alias", 2_000_000_000
		}
		for field, value := range wrong {
			in := map[string]any{"daemon_sftp": 2055, "maintenance_mode": true, "public": false, "description": "Other"}
			in[field] = value
			if res := w.send("A14/update", w.root, body(t, in)); res.Code != http.StatusUnprocessableEntity {
				t.Errorf("%s: %d %s", field, res.Code, res.Body)
			}
			if after := state(); after != before {
				t.Errorf("%s: the refused update changed the node:\n%s\n%s", field, before, after)
			}
		}
		got := answer(t, w.send("A14/update", w.root, body(t, map[string]any{"daemon_sftp": 2055, "daemon_sftp_alias": "sftp.example.com"})), http.StatusOK).attributes()
		if got.int("daemon_sftp") != 2055 {
			t.Errorf("the port: %v", got)
		}
		if d == compat.Pterodactyl {
			return
		}
		if got.text("daemon_sftp_alias") != "sftp.example.com" {
			t.Errorf("the alias: %v", got)
		}
		if n := w.count(`SELECT count(*) FROM infra.nodes WHERE sftp_alias = 'sftp.example.com'`); n != 1 {
			t.Errorf("%d nodes with the alias", n)
		}
	})
}

// A location of a request replaces the tag that the node has its location
// from; the other tags stay (D31).
func TestUpdateNodeLocation(t *testing.T) {
	w := newWorld(t, compat.Pterodactyl)
	w.seedNodes()
	_, err := w.App.Servers.UpdateNodeSettings(t.Context(), w.admin, w.nodes[0], servers.SettingsUpdate{Tags: &[]string{"fra", "ssd"}})
	w.must(err)
	move := func(location int) object {
		t.Helper()
		return answer(t, w.send("A14/update", w.root, body(t, map[string]any{"location_id": location})), http.StatusOK).attributes()
	}
	wantTags := func(want ...string) {
		t.Helper()
		node, err := w.App.Infra.TagsOfNodes(t.Context(), authz.NodeScope{All: true})
		if err != nil || !slices.Equal(node[w.nodes[0]], want) {
			t.Fatalf("tags %v, want %v: %v", node, want, err)
		}
	}
	if got := move(1); got.int("location_id") != 1 {
		t.Fatalf("location %v", got["location_id"])
	}
	wantTags("fra", "ssd")
	if got := move(2); got.int("location_id") != 2 {
		t.Fatalf("location %v", got["location_id"])
	}
	wantTags("nyc", "ssd")
	refused(t, w.send("A14/update", w.root, body(t, map[string]any{"location_id": 77})), http.StatusUnprocessableEntity, "ValidationException", "location_id")

	// It takes the place of the other one, also in a list that is full.
	full := []string{"nyc"}
	for i := range infra.MaxNodeTags - 1 {
		full = append(full, fmt.Sprintf("t%02d", i))
	}
	_, err = w.App.Servers.UpdateNodeSettings(t.Context(), w.admin, w.nodes[0], servers.SettingsUpdate{Tags: &full})
	w.must(err)
	move(1)
	wantTags(append([]string{"fra"}, full[1:]...)...)
	_, err = w.App.Servers.UpdateNodeSettings(t.Context(), w.admin, w.nodes[0], servers.SettingsUpdate{Tags: &[]string{"nyc", "ssd"}})
	w.must(err)

	// The location of the nodes without a tag takes no node with one.
	_, err = w.App.Servers.UpdateNodeSettings(t.Context(), w.admin, w.nodes[1], servers.SettingsUpdate{Tags: &[]string{}})
	w.must(err)
	untagged := answer(t, w.call("A11", http.MethodGet, "/nodes/2", nil), http.StatusOK).attributes().int("location_id")
	if untagged <= 2 {
		t.Fatalf("location of a node without a tag: %d", untagged)
	}
	refused(t, w.send("A14/update", w.root, body(t, map[string]any{"location_id": untagged})), http.StatusUnprocessableEntity, "ValidationException", "location_id")
	wantTags("nyc", "ssd")
}

// Several locations or tags mean any of them.
func TestDeployableNodesOfSeveralLocations(t *testing.T) {
	both(t, func(t *testing.T, d compat.Dialect) {
		w := newWorld(t, d)
		w.seedNodes()
		for query, want := range map[string]int{
			"": 2, map[compat.Dialect]string{compat.Pterodactyl: "&location_ids[]=1&location_ids[]=2", compat.Pelican: "&tags[]=fra&tags[]=nyc"}[d]: 2,
			map[compat.Dialect]string{compat.Pterodactyl: "&location_ids[]=2", compat.Pelican: "&tags[]=nyc"}[d]:      1,
			map[compat.Dialect]string{compat.Pterodactyl: "&location_ids[]=99", compat.Pelican: "&tags[]=missing"}[d]: 0,
		} {
			if got := answer(t, w.call("A10", http.MethodGet, "/nodes/deployable?memory=128&disk=256"+query, nil), http.StatusOK).list(); len(got) != want {
				t.Errorf("%q: %d nodes, want %d", query, len(got), want)
			}
		}
		if got := answer(t, w.call("A10", http.MethodGet, "/nodes/deployable?memory=999999999999&disk=256", nil), http.StatusOK).list(); len(got) != 0 {
			t.Errorf("a node for more memory than there is: %v", got)
		}
	})
}

// A key reaches the nodes of its role and no other, on every route, and a
// change that concerns all nodes needs a role for all of them (S-01).
//
// AC: SPEC-0016 AC-03
func TestAttackRolesOnOneNode(t *testing.T) {
	both(t, func(t *testing.T, d compat.Dialect) {
		w := newWorld(t, d).seed()
		_ = w.databaseHost()
		all := coretest.Without(permissions.AdminScope)
		u := w.role("one-node", authz.NodeScope{NodeIDs: []string{w.nodes[1]}}, all...)
		get := func(route, path string) *httptest.ResponseRecorder {
			t.Helper()
			return w.callAs(u, route, http.MethodGet, path, nil, all...)
		}
		ids := func(res *httptest.ResponseRecorder) []int64 {
			t.Helper()
			var out []int64
			for _, item := range answer(t, res, http.StatusOK).list() {
				out = append(out, item.int("id"))
			}
			return out
		}
		if got := ids(get("A09", "/nodes")); !slices.Equal(got, []int64{2}) {
			t.Errorf("nodes %v", got)
		}
		if got := ids(get("A10", "/nodes/deployable?memory=1&disk=1")); !slices.Equal(got, []int64{2}) {
			t.Errorf("deployable nodes %v", got)
		}
		if got := ids(get("A16", "/nodes/2/allocations")); len(got) != 5 {
			t.Errorf("allocations %v", got)
		}
		// Nor does a filter tell that there is a server on the other node.
		filtered, without := get("A16", "/nodes/2/allocations?filter[server_id]=1"), get("A16", "/nodes/2/allocations?filter[server_id]=99")
		if got := ids(filtered); len(got) != 0 || strings.ReplaceAll(filtered.Body.String(), "=1", "=99") != without.Body.String() {
			t.Errorf("hidden server: %s, missing server: %s", filtered.Body, without.Body)
		}
		snapshot := w.Snapshot() + w.tables()
		status := func(want int, route, method, path string, in any) {
			t.Helper()
			if res := w.callAs(u, route, method, path, in, all...); res.Code != want {
				t.Errorf("%s %s: %d %s, want %d", method, path, res.Code, res.Body, want)
			}
		}
		// What the key may not see answers like a number without an entity,
		// also when the request is wrong.
		hidden := func(route, method, path, without string, in any) {
			t.Helper()
			there, missing := w.callAs(u, route, method, path, in, all...), w.callAs(u, route, method, without, in, all...)
			if missing.Code != http.StatusNotFound || there.Code != missing.Code || there.Body.String() != missing.Body.String() {
				t.Errorf("%s %s with %v: hidden %d %s, missing %d %s", method, path, in, there.Code, there.Body, missing.Code, missing.Body)
			}
		}
		hidden("A11", http.MethodGet, "/nodes/1", "/nodes/99", nil)
		hidden("A14", http.MethodPatch, "/nodes/1", "/nodes/99", map[string]any{})
		hidden("A16", http.MethodGet, "/nodes/1/allocations", "/nodes/99/allocations", nil)
		hidden("A41", http.MethodPost, "/servers/1/databases/1/reset-password", "/servers/99/databases/1/reset-password", nil)
		for _, in := range []map[string]any{{}, {"ip": "192.0.2.99", "ports": []string{"1024"}}} {
			hidden("A17", http.MethodPost, "/nodes/1/allocations", "/nodes/99/allocations", in)
		}
		for _, in := range []map[string]any{{}, {"database": "x", "remote": "%", "host": 77}, {"database": "x", "remote": "%", "host": 1}} {
			hidden("A40", http.MethodPost, "/servers/1/databases", "/servers/99/databases", in)
		}
		status(http.StatusNotFound, "A16", http.MethodGet, "/nodes/1/allocations", nil)
		status(http.StatusNotFound, "A17", http.MethodPost, "/nodes/1/allocations", map[string]any{"ip": "192.0.2.99", "ports": []string{"1024"}})
		status(http.StatusNotFound, "A18", http.MethodDelete, "/nodes/1/allocations/5", nil)
		// The allocation belongs to another node than the one in the path.
		status(http.StatusNotFound, "A18", http.MethodDelete, "/nodes/2/allocations/5", nil)
		status(http.StatusNotFound, "A38", http.MethodGet, "/servers/1/databases", nil)
		status(http.StatusNotFound, "A40", http.MethodPost, "/servers/1/databases", map[string]any{"database": "x", "remote": "%", "host": 1})
		if res := w.sendAs(u, "A14/update", all...); res.Code != http.StatusNotFound {
			t.Errorf("update of another node: %d", res.Code)
		}
		if res := w.sendAs(u, "A13/create", all...); res.Code != http.StatusForbidden {
			t.Errorf("creation of a node: %d %s", res.Code, res.Body)
		}
		if d == compat.Pterodactyl {
			// Both locations are created ones with a long name; the first one
			// is only on a node that the key does not see.
			if n := w.count(`SELECT count(*) FROM compat.locations WHERE tag IN ('fra', 'nyc')`); n != 2 {
				t.Fatalf("%d created locations", n)
			}
			if got := ids(get("A19", "/locations")); !slices.Equal(got, []int64{2}) {
				t.Errorf("locations %v", got)
			}
			if got := answer(t, get("A20", "/locations/2?include=nodes"), http.StatusOK).attributes().list("relationships", "nodes"); len(got) != 1 {
				t.Errorf("nodes of the own location: %v", got)
			}
			hidden("A20", http.MethodGet, "/locations/1", "/locations/99", nil)
			hidden("A22", http.MethodPatch, "/locations/1", "/locations/99", map[string]any{"short": "renamed"})
			hidden("A23", http.MethodDelete, "/locations/1", "/locations/99", nil)
			status(http.StatusForbidden, "A21", http.MethodPost, "/locations", map[string]any{"short": "new"})
			status(http.StatusForbidden, "A21", http.MethodPost, "/locations", map[string]any{"short": "fra"})
		} else {
			status(http.StatusForbidden, "A53", http.MethodGet, "/database-hosts", nil)
			status(http.StatusForbidden, "A57", http.MethodDelete, "/database-hosts/1", nil)
			status(http.StatusForbidden, "A58", http.MethodGet, "/mounts", nil)
		}
		if after := w.Snapshot() + w.tables(); after != snapshot {
			t.Errorf("a refused request changed something:\n%s\n%s", snapshot, after)
		}
	})
}

// Every route of this package refuses a key without its permission, and the
// request changes nothing.
//
// AC: SPEC-0016 AC-03
// AC: SPEC-0016 AC-10
func TestAttackRoutesNeedTheirPermission(t *testing.T) {
	both(t, func(t *testing.T, d compat.Dialect) {
		w := newWorld(t, d).seed()
		_ = w.databaseHost()
		snapshot, n := w.Snapshot()+w.tables(), 0
		for _, route := range compat.Routes() {
			number, _ := strconv.Atoi(strings.TrimPrefix(route.ID, "A"))
			if !route.Dialects.Has(d) || route.Mapping == compat.NotApplicable || !strings.HasPrefix(route.ID, "A") || number < 9 || number > 71 || number >= 24 && number <= 37 {
				continue
			}
			for _, missing := range route.Permissions {
				path := regexp.MustCompile(`\{[a-z_]+\}`).ReplaceAllString(strings.TrimPrefix(route.Path, "/api/application"), "1")
				var in any
				if route.Method == http.MethodPost || route.Method == http.MethodPatch {
					in = map[string]any{}
				}
				res := w.callAs(w.root, route.ID, route.Method, path, in, coretest.Without(permissions.AdminScope, missing)...)
				if res.Code != http.StatusForbidden {
					t.Errorf("%s without %s: %d %s", route.ID, missing, res.Code, res.Body)
				}
				n++
			}
		}
		if want := map[compat.Dialect]int{compat.Pterodactyl: 22, compat.Pelican: 38}[d]; n < want {
			t.Errorf("%d refusals, want at least %d", n, want)
		}
		if after := w.Snapshot() + w.tables(); after != snapshot {
			t.Error("a refused request changed something")
		}
	})
}
