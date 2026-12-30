package application_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/halvo/halvo/gen/compat"
	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/compat/core/coretest"
	"github.com/halvo/halvo/internal/panel/compat/identity"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/shared/ids"
)

// recordedServers is a world with the users and the servers of the
// recordings, as they were at first.
func recordedServers(t *testing.T, d compat.Dialect) (*world, []paneltest.User) {
	t.Helper()
	w := newWorld(t, d)
	users := w.seedUsers()
	w.seed()
	for i, s := range w.recorded("A24/list").list() {
		var externalID *string
		if id := s.text("external_id"); id != "" {
			externalID = &id
		}
		w.exec(`UPDATE servers.servers SET owner_id = $2, description = $3, external_id = $4, allocation_limit = 3, backup_limit = 3, database_limit = 2, skip_install = false,
 install_state = 'succeeded' WHERE id = $1`, w.servers[i], users[s.int("user")-1].ID, s.text("description"), externalID)
	}
	w.exec(`UPDATE servers.commands SET status = 'succeeded'`)
	return w, users
}

// changeBeta gives the second server what it has in the later recordings.
func (w *world) changeBeta() {
	w.t.Helper()
	w.exec(`UPDATE servers.servers SET name = 'Beta renamed', description = 'Changed', external_id = 'srv-1002', memory_mib = 160, cpu_percent = 40, disk_mib = 1200, oom_killer = false,
 allocation_limit = 1, backup_limit = 1, database_limit = 1 WHERE id = $1`, w.servers[1])
	w.variable(1, "GREETING", "hi")
	w.variable(1, "BUILD_NUMBER", "9")
}

func (w *world) variable(server int, name, value string) {
	w.t.Helper()
	w.exec(`INSERT INTO servers.server_variables (server_id, egg_id, env_name, value) VALUES ($1, $2, $3, $4)
 ON CONFLICT (server_id, env_name) DO UPDATE SET value = $4`, w.servers[server], w.eggs[0], name, value)
}

// transferring moves a server to the other node.
func (w *world) transferring(server int, target int64) {
	w.t.Helper()
	allocation, ok, err := w.ids.NativeID(w.t.Context(), identity.Allocation, target)
	if err != nil || !ok {
		w.t.Fatalf("allocation %d: %v", target, err)
	}
	w.exec(`INSERT INTO servers.transfers (id, server_id, source_node_id, target_node_id, state, take_node_local_repository, start_on_completion, target_primary_id, created_at)
 VALUES ($1, $2, $3, $4, 'streaming', false, false, $5, now())`, ids.New(ids.Transfer), w.servers[server], w.nodes[0], w.nodes[1], allocation)
}

// replayKey is replay for a key that has only the scopes.
func (w *world) replayKey(name string, scopes ...permissions.Permission) {
	w.t.Helper()
	got := answer(w.t, w.send(name, w.root, nil, scopes...), http.StatusOK)
	compare(w.t, name, "", map[string]any(got), w.expected(map[string]any(w.recorded(name))))
}

// Task: TASK-0528 AC-01 (A24 to A26)
func TestReplayServers(t *testing.T) {
	both(t, func(t *testing.T, d compat.Dialect) {
		w, _ := recordedServers(t, d)
		for _, name := range []string{
			"A24/list", "A24/filter-name", "A24/filter-external-id", "A24/page-2", "A24/sort-id-descending", "A24/unknown-filter", "A24/include",
			"A25/one", "A25/not-found", "A25/include", "A26/external",
		} {
			w.replay(name)
		}
		// A key without the permissions gets the relationships without a resource.
		w.replayKey("A25/include-not-permitted", permissions.AdminServersRead)
		w.changeBeta()
		state := func(set, name string) {
			t.Helper()
			w.exec(`UPDATE servers.servers SET `+set+` WHERE id = $1`, w.servers[1])
			w.replay(name)
			w.exec(`UPDATE servers.servers SET suspended_at = NULL, install_state = 'succeeded', install_error_code = NULL WHERE id = $1`, w.servers[1])
		}
		state(`suspended_at = now()`, "A25/suspended")
		state(`install_state = 'running'`, "A25/installing")
		state(`install_state = 'failed', install_error_code = 'install_failed'`, "A25/install-failed")
		w.transferring(1, 13)
		w.replay("A25/transferring")
		if d == compat.Pelican { // it ignores the name; the recording of Pterodactyl is an error of its own
			w.replay("A25/transferring-include")
			w.replay("A25/include-transfer")
			return
		}
		got := answer(t, w.call("A25", http.MethodGet, "/servers/2?include=transfer", nil), http.StatusOK).attributes()["relationships"]
		transfer := got.(map[string]any)["transfer"].(map[string]any) //nolint:forcetypeassert // of the contract
		at := transfer["attributes"].(map[string]any)                 //nolint:forcetypeassert // of the contract
		if transfer["object"] != "server_transfer" || at["old_node"] != 1.0 || at["new_node"] != 2.0 || at["old_allocation"] != 3.0 || at["new_allocation"] != 13.0 {
			t.Errorf("transfer %v", transfer)
		}
		none := answer(t, w.call("A25", http.MethodGet, "/servers/1?include=transfer", nil), http.StatusOK).attributes()["relationships"]
		if want := map[string]any{"transfer": map[string]any{"object": "null_resource", "attributes": nil}}; !reflect.DeepEqual(none, want) {
			t.Errorf("without a transfer: %v", none)
		}
	})
}

// The servers and the roles of the users. A root admin has no role natively.
//
// Task: TASK-0528 AC-01 (A01, A02)
func TestReplayUsersWithServers(t *testing.T) {
	both(t, func(t *testing.T, d compat.Dialect) {
		w, _ := recordedServers(t, d)
		w.replayWith("A01/include", nil, func(want object) {
			if d == compat.Pelican {
				roles := want.list()[0]["relationships"].(map[string]any)["roles"].(map[string]any) //nolint:forcetypeassert // of a recording
				roles["data"] = []any{}
			}
		})
		w.replay("A02/include")
		w.replayKey("A01/include-not-permitted", permissions.AdminUsersRead, permissions.AdminServersRead) // but the key may read servers
	})
}

// The states and limits that the recordings do not have.
//
// Task: TASK-0528 AC-01 (D32)
func TestServerStates(t *testing.T) {
	w, _ := recordedServers(t, compat.Pelican)
	get := func(set string) object {
		t.Helper()
		w.exec(`UPDATE servers.servers SET suspended_at = NULL, install_state = 'succeeded', install_error_code = NULL, provisioning = 'ready', provisioning_error_code = NULL, restore_state = NULL WHERE id = $1`, w.servers[0])
		w.exec(`UPDATE servers.servers SET `+set+` WHERE id = $1`, w.servers[0])
		return answer(t, w.call("A25", http.MethodGet, "/servers/1", nil), http.StatusOK).attributes()
	}
	for set, want := range map[string]struct {
		status    any
		installed float64
	}{
		`install_state = 'skipped'`:                                     {nil, 1},
		`install_state = 'pending'`:                                     {"installing", 0},
		`provisioning = 'pending'`:                                      {"installing", 0},
		`provisioning = 'failed', provisioning_error_code = 'internal'`: {"install_failed", 0},
		`suspended_at = now(), install_state = 'failed', install_error_code = 'install_failed'`: {"suspended", 0},
		`restore_state = 'pending'`:                            {"restoring_backup", 1},
		`restore_state = 'running'`:                            {"restoring_backup", 1},
		`restore_state = 'failed'`:                             {nil, 1},
		`restore_state = 'running', install_state = 'running'`: {"installing", 0},
		`suspended_at = now(), restore_state = 'running'`:      {"suspended", 1},
	} {
		got := get(set)
		if installed := got["container"].(map[string]any)["installed"]; got["status"] != want.status || installed != want.installed { //nolint:forcetypeassert // of the contract
			t.Errorf("%s: status %v, installed %v", set, got["status"], installed)
		}
	}
	limits := get(`unlimited_cpu = true, unlimited_disk = true, io_weight = 700, oom_killer = false, allocation_limit = NULL`)
	if want := map[string]any{"memory": 128.0, "swap": 0.0, "disk": 0.0, "io": 700.0, "cpu": 0.0, "threads": nil, "oom_disabled": true, "oom_killer": false}; !reflect.DeepEqual(limits["limits"], want) {
		t.Errorf("limits %v", limits["limits"])
	}
	if got := limits["feature_limits"].(map[string]any)["allocations"]; got != nil { //nolint:forcetypeassert // of the contract
		t.Errorf("allocations %v", got)
	}
	for cores, want := range map[int]string{1: "0", 3: "0-2"} {
		got := get(fmt.Sprintf(`unlimited_cpu = false, cpu_mode = 'dedicated', dedicated_cores = %d, cpu_percent = %d`, cores, cores*100))["limits"].(map[string]any) //nolint:forcetypeassert // of the contract
		if got["threads"] != want || got["cpu"] != float64(cores*100) {
			t.Errorf("%d cores: %v", cores, got)
		}
	}
}

// The variables of a server with the rules of its egg, and who has access to
// it.
//
// Task: TASK-0528 AC-01
func TestServerVariablesAndSubusers(t *testing.T) {
	both(t, func(t *testing.T, d compat.Dialect) {
		w, users := recordedServers(t, d)
		w.exec(`UPDATE servers.servers SET name = 'Alpha renamed', description = $2 WHERE id = $1`, w.servers[0], w.recorded("A25/with-subusers").attributes().text("description"))
		w.variable(0, "GREETING", "welcome")
		w.exec(`INSERT INTO authz.subusers (id, server_id, user_id, permissions, created_at, updated_at)
 VALUES ($1, $2, $3, '{server.console.read,server.console.command,server.power.start,server.files.read}', now(), now())`, ids.New(ids.Subuser), w.servers[0], users[2].ID)
		w.databaseHost()
		create := func(server int, name string) {
			t.Helper()
			w.jobs(w.succeed)
			answer(t, w.call("A40", http.MethodPost, fmt.Sprintf("/servers/%d/databases", server), map[string]any{"database": name, "remote": "%", "host": 1}), http.StatusCreated)
		}
		// The names are of the native service, as in the replays of TASK-0529.
		named := func(want object) {
			for _, at := range want.attributes().list("relationships", "databases") {
				at["database"], at["username"] = schemaForm, usernameForm
			}
		}
		create(1, "world")
		w.replayWith("A25/with-subusers", nil, func(want object) {
			named(want)
			if d == compat.Pelican { // natively everybody with access reads the mounts
				at := want.attributes().list("relationships", "subusers")[0]
				at["permissions"] = []any{"control.console", "control.start", "file.read", "mount.read", "websocket.connect"}
			}
		})
		create(2, "shop")
		w.changeBeta()
		w.replayWith("A25/with-databases", nil, named)
		if d == compat.Pelican {
			return
		}
		got := answer(t, w.call("A25", http.MethodGet, "/servers/1?include=variables.parent,subusers.user,subusers.server", nil), http.StatusOK).attributes()
		for _, v := range got.list("relationships", "variables") {
			parent := v["relationships"].(map[string]any)["parent"].(map[string]any)["attributes"].(map[string]any) //nolint:forcetypeassert // of the contract
			if parent["id"] != v["id"] || parent["rules"] != v["rules"] || parent["env_variable"] != v["env_variable"] {
				t.Errorf("parent %v of %v", parent, v)
			}
		}
		member := got.list("relationships", "subusers")[0]["relationships"].(map[string]any) //nolint:forcetypeassert // of the contract
		user, server := member["user"].(map[string]any)["attributes"], member["server"].(map[string]any)["attributes"]
		if user.(map[string]any)["username"] != "member" || server.(map[string]any)["name"] != "Alpha renamed" { //nolint:forcetypeassert // of the contract
			t.Errorf("subuser %v", member)
		}
	})
}

// Every filter counts, also together with others.
//
// Task: TASK-0528 AC-01 (D21)
func TestServerFilters(t *testing.T) {
	both(t, func(t *testing.T, d compat.Dialect) {
		w, _ := recordedServers(t, d)
		w.exec(`UPDATE servers.servers SET image_label = 'Debian' WHERE id = $1`, w.servers[3])
		one := answer(t, w.call("A25", http.MethodGet, "/servers/3", nil), http.StatusOK).attributes()
		short := map[compat.Dialect]string{compat.Pterodactyl: "uuidShort", compat.Pelican: "uuid_short"}[d]
		for query, want := range map[string][]int64{
			"filter[uuid]=" + one.text("uuid"):                {3},
			"filter[" + short + "]=" + one.text("identifier"): {3},
			"filter[description]=server%20d":                  {4},
			"filter[image]=debian":                            {4},
			"filter[image]=alpine&filter[name]=eta":           {2},
			"filter[external_id]=srv":                         {1},
			"filter[name]=a&sort=-id&per_page=2":              {4, 3},
			"filter[name]=a&sort=-id&per_page=2&page=2":       {2, 1},
			"filter[name]=nobody":                             nil,
		} {
			var got []int64
			for _, s := range answer(t, w.call("A24", http.MethodGet, "/servers?"+query, nil), http.StatusOK).list() {
				got = append(got, s.int("id"))
			}
			if !slices.Equal(got, want) {
				t.Errorf("%s: %v, want %v", query, got, want)
			}
		}
	})
}

// A key reads the servers on the nodes of its user, and the relationships only
// with their own permission.
//
// Task: TASK-0528 negative case 1 (S-01)
func TestAttackServerReads(t *testing.T) {
	both(t, func(t *testing.T, d compat.Dialect) {
		w, _ := recordedServers(t, d)
		all := coretest.Without(permissions.AdminScope)
		u := w.role("one-node", authz.NodeScope{NodeIDs: []string{w.nodes[1]}}, all...)
		get := func(route, path string) *httptest.ResponseRecorder {
			t.Helper()
			return w.callAs(u, route, http.MethodGet, path, nil, all...)
		}
		list := answer(t, get("A24", "/servers"), http.StatusOK).list()
		if len(list) != 1 || list[0].int("id") != 4 {
			t.Errorf("servers %v", list)
		}
		for path, route := range map[string]string{"/servers/1": "A25", "/servers/external/srv-1001": "A26"} {
			hidden, missing := get(route, path), get(route, strings.Replace(strings.Replace(path, "/1", "/999", 1), "1001", "9999", 1))
			if hidden.Code != http.StatusNotFound || hidden.Body.String() != missing.Body.String() {
				t.Errorf("%s: %d %s, a missing one %s", path, hidden.Code, hidden.Body, missing.Body)
			}
		}
		refused(t, get("A26", "/servers/external/..."), http.StatusNotFound, "NotFoundHttpException", "")
		// Without their permission the relationships have no content.
		res := w.callAs(w.root, "A25", http.MethodGet, "/servers/1?include=user,subusers,allocations,node,egg,databases", nil, permissions.AdminServersRead)
		relations := answer(t, res, http.StatusOK).attributes()["relationships"].(map[string]any) //nolint:forcetypeassert // of the contract
		if len(relations) != 6 {
			t.Errorf("relationships %v", relations)
		}
		for name, r := range relations {
			if r.(map[string]any)["object"] != "null_resource" { //nolint:forcetypeassert // of the contract
				t.Errorf("%s: %v", name, r)
			}
		}
		refused(t, w.callAs(w.root, "A25", http.MethodGet, "/servers/1", nil, permissions.AdminUsersRead), http.StatusForbidden, "AccessDeniedHttpException", "")
	})
}

// A page of servers needs the same number of statements for one server and for
// several.
//
// Task: TASK-0528 AC-01
func TestServerListIsBatched(t *testing.T) {
	w, users := recordedServers(t, compat.Pterodactyl)
	for i := range w.servers {
		w.exec(`INSERT INTO authz.subusers (id, server_id, user_id, permissions, created_at, updated_at) VALUES ($1, $2, $3, '{server.files.read}', now(), now())`,
			ids.New(ids.Subuser), w.servers[i], users[3].ID)
	}
	w.transferring(0, 13)
	w.transferring(1, 14)
	statements := w.counted()
	get := func(perPage int) (servers int, cost int64) {
		t.Helper()
		before := statements.Load()
		list := answer(t, w.call("A24", http.MethodGet, fmt.Sprintf("/servers?include=user,subusers,variables,transfer&per_page=%d", perPage), nil), http.StatusOK)
		return len(list.list()), statements.Load() - before
	}
	one, first := get(1)
	all, rest := get(100)
	if one != 1 || all != 5 || first == 0 || first != rest {
		t.Errorf("%d statements for %d servers, %d for %d", first, one, rest, all)
	}
}
