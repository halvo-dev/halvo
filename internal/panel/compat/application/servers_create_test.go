package application_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/halvo/halvo/gen/compat"
	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/compat/core/coretest"
	"github.com/halvo/halvo/internal/panel/compat/identity"
	"github.com/halvo/halvo/internal/panel/infra"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/servers"
)

// withoutServersYet is a world with everything of the recordings that a new
// server needs.
func withoutServersYet(t *testing.T, d compat.Dialect) (*world, []paneltest.User) {
	t.Helper()
	w := newWorld(t, d)
	users := w.seedUsers()
	w.seedNodes()
	w.seedEggs()
	return w, users
}

// created finds the server that a request has made, for the helpers that take
// its place in the list.
func (w *world) created(name string) int {
	w.t.Helper()
	var id string
	w.must(w.Pool.QueryRow(w.t.Context(), `SELECT id FROM servers.servers WHERE name = $1`, name).Scan(&id))
	w.servers = append(w.servers, id)
	return len(w.servers) - 1
}

// request is the body of a recorded request with other fields; nil is a null.
func (w *world) request(name string, fields map[string]any) map[string]any {
	w.t.Helper()
	var in map[string]any
	w.must(json.Unmarshal(coretest.FixtureOf(w.t, w.dialect.String()+" "+name).Request.Body, &in))
	maps.Copy(in, fields)
	return in
}

// has checks what is stored of a server.
func has(t testing.TB, row map[string]any, want map[string]any) {
	t.Helper()
	for k, v := range want {
		if got := fmt.Sprint(row[k]); got != fmt.Sprint(v) {
			t.Errorf("%s is %s, want %v", k, got, v)
		}
	}
}

// Task: TASK-0528 AC-01, AC-02 (A30)
func TestReplayCreateServer(t *testing.T) {
	both(t, func(t *testing.T, d compat.Dialect) {
		w, users := withoutServersYet(t, d)
		w.replay("A30/validation")
		// More memory than a server can have at all is an error at the field, so
		// this is the most that the native service takes.
		w.replayWith("A30/no-node", body(t, w.request("A30/no-node", map[string]any{"limits": map[string]any{"memory": servers.MaxMemoryMiB, "swap": 0, "disk": 256, "io": 500, "cpu": 50}})), nil)
		if n := w.count(`SELECT count(*) FROM servers.servers`); n != 0 {
			t.Errorf("%d servers after refused requests", n)
		}
		w.replay("A30/create")
		alpha := w.created("Alpha")
		has(t, w.serverRow(alpha), map[string]any{
			"node_id": w.nodes[0], "egg_id": w.eggs[0], "owner_id": users[1].ID, "external_id": "srv-1001", "description": "Recorded server Alpha",
			"allocations": "[25565 25566]", "primary_allocation_id": w.allocation(1), "allocation_limit": 3, "backup_limit": 3, "database_limit": 2,
			"memory_mib": 128, "cpu_percent": 50, "disk_mib": 1024, "io_weight": 500, "oom_killer": true, "cpu_mode": "shared",
			"unlimited_cpu": false, "unlimited_disk": false, "skip_install": false, "start_on_completion": false, "custom_image": nil, "startup_command": nil,
		})
		// The deployment is the second server here and the fifth in the recording.
		w.replayWith("A30/deploy", nil, func(want object) { want.attributes()["id"] = 2.0 })
		epsilon := w.created("Epsilon")
		has(t, w.serverRow(epsilon), map[string]any{"node_id": w.nodes[0], "owner_id": users[2].ID, "allocations": "[25570]", "external_id": nil})
		for _, server := range []int{alpha, epsilon} {
			if got := w.events(w.servers[server]); w.open(server) == "" || !slices.Equal(got, []string{"admin:server.create"}) {
				t.Errorf("command %q, events %v", w.open(server), got)
			}
		}
		// The same external ID again is an error at its field.
		before := w.state()
		refused(t, w.call("A30", http.MethodPost, "/servers", w.request("A30/create", map[string]any{"allocation": map[string]any{"default": 3}})),
			http.StatusUnprocessableEntity, "ValidationException", "external_id")
		if w.state() != before {
			t.Error("the refused request left something behind")
		}
	})
}

// What the values of a request become (D32).
//
// Task: TASK-0528 AC-02
func TestCreateServerFields(t *testing.T) {
	both(t, func(t *testing.T, d compat.Dialect) {
		w, _ := withoutServersYet(t, d)
		limits := func(more map[string]any) map[string]any {
			out := map[string]any{"memory": 128, "swap": 0, "disk": 256, "io": 500, "cpu": 50}
			maps.Copy(out, more)
			return out
		}
		oom := map[compat.Dialect]map[string]any{compat.Pterodactyl: {"oom_disabled": true}, compat.Pelican: {"oom_killer": false}}[d]
		for i, tt := range []struct {
			fields map[string]any
			want   map[string]any
		}{
			{map[string]any{"limits": limits(map[string]any{"threads": "0-1", "cpu": 200})}, map[string]any{"cpu_mode": "dedicated", "dedicated_cores": 2, "cpu_percent": 200, "unlimited_cpu": false}},
			{map[string]any{"limits": limits(map[string]any{"threads": "4", "cpu": 0})}, map[string]any{"cpu_mode": "dedicated", "dedicated_cores": 1, "cpu_percent": 100, "unlimited_cpu": false}},
			{map[string]any{"limits": limits(map[string]any{"cpu": 0, "disk": 0, "swap": -1, "io": 10})}, map[string]any{"unlimited_cpu": true, "unlimited_disk": true, "io_weight": 10}},
			{oom, map[string]any{"oom_killer": false}},
			{map[string]any{"docker_image": "ghcr.io/example/custom:1"}, map[string]any{"custom_image": "ghcr.io/example/custom:1"}},
			{map[string]any{"skip_scripts": true, "start_on_completion": true}, map[string]any{"skip_install": true, "start_on_completion": true}},
			{map[string]any{"feature_limits": map[string]any{"databases": nil, "backups": 1}, "description": nil}, map[string]any{"database_limit": 0, "backup_limit": 1, "allocation_limit": nil, "description": ""}},
			{map[string]any{"environment": map[string]any{"GREETING": true, "BUILD_NUMBER": 12}}, map[string]any{"variables": "map[BUILD_NUMBER:12 GREETING:1]"}},
		} {
			name := fmt.Sprintf("Server %d", i)
			fields := map[string]any{"name": name, "external_id": nil, "allocation": map[string]any{"default": i + 1}}
			maps.Copy(fields, tt.fields)
			answer(t, w.call("A30", http.MethodPost, "/servers", w.request("A30/create", fields)), http.StatusCreated)
			has(t, w.serverRow(w.created(name)), tt.want)
		}
		if d == compat.Pelican { // it asks for neither
			in := w.request("A30/create", map[string]any{"name": "Defaults", "external_id": nil, "allocation": map[string]any{"default": 9}})
			delete(in, "startup")
			delete(in, "docker_image")
			got := answer(t, w.call("A30", http.MethodPost, "/servers", in), http.StatusCreated).attributes()["container"].(map[string]any) //nolint:forcetypeassert // of the contract
			if got["image"] != "ghcr.io/pterodactyl/yolks:alpine" || got["startup_command"] != "sh ./serve.sh {{SERVER_PORT}} {{GREETING}}" {
				t.Errorf("container %v", got)
			}
		}
	})
}

// A refused create leaves nothing behind, and says which field is wrong.
//
// Task: TASK-0528 AC-01, AC-02
func TestCreateServerErrors(t *testing.T) {
	w, _ := recordedServers(t, compat.Pterodactyl)
	limits := func(name string, value any) map[string]any {
		out := map[string]any{"memory": 128, "swap": 0, "disk": 1024, "io": 500, "cpu": 50}
		out[name] = value
		return map[string]any{"limits": out}
	}
	deploy := func(fields map[string]any) map[string]any {
		return map[string]any{"allocation": nil, "deploy": fields}
	}
	many := make([]int, infra.MaxAllocationsPerServer)
	before := w.state()
	for _, tt := range []struct {
		field  string
		fields map[string]any
	}{
		{"user", map[string]any{"user": 99}},
		{"egg", map[string]any{"egg": 99}},
		{"limits.memory", limits("memory", 0)},
		{"limits.memory", limits("memory", 127)},
		{"limits.cpu", limits("cpu", 9)},
		{"limits.disk", limits("disk", 255)},
		{"limits.io", limits("io", 5)},
		{"limits.threads", limits("threads", "1,-")},
		{"feature_limits.databases", map[string]any{"feature_limits": map[string]any{"databases": 101, "backups": 0}}},
		{"startup", map[string]any{"startup": "sh -c {{NOBODY}}"}},
		{"environment.NOBODY", map[string]any{"environment": map[string]any{"NOBODY": "x"}}},
		{"environment.BUILD_NUMBER", map[string]any{"environment": map[string]any{"BUILD_NUMBER": strings.Repeat("7", 21)}}},
		{"environment.GREETING", map[string]any{"environment": map[string]any{"GREETING": nil}}}, // it is required
		{"docker_image", map[string]any{"docker_image": "not an image"}},
		{"allocation.default", map[string]any{"allocation": map[string]any{"default": 99}}},
		{"allocation.additional.1", map[string]any{"allocation": map[string]any{"default": 5, "additional": []int{7, 99}}}},
		{"allocation.default", map[string]any{"allocation": map[string]any{"additional": []int{7}}}},
		{"allocation.default", map[string]any{"allocation": nil}},
		{"allocation.additional.0", map[string]any{"allocation": map[string]any{"default": 5, "additional": many}}},
		{"deploy.locations.0", deploy(map[string]any{"locations": []int{99}, "dedicated_ip": false, "port_range": []string{}})},
		{"deploy.port_range.1", deploy(map[string]any{"locations": []int{1}, "dedicated_ip": false, "port_range": []string{"25565", "80"}})},
		{"deploy.port_range.0", deploy(map[string]any{"locations": []int{1}, "dedicated_ip": false, "port_range": []string{"25570-25565"}})},
	} {
		fields := map[string]any{"name": "Refused", "external_id": nil, "allocation": map[string]any{"default": 5}}
		maps.Copy(fields, tt.fields)
		in := w.request("A30/create", fields)
		maps.DeleteFunc(in, func(k string, v any) bool { return v == nil && k == "allocation" })
		refused(t, w.call("A30", http.MethodPost, "/servers", in), http.StatusUnprocessableEntity, "ValidationException", tt.field)
		if w.state() != before {
			t.Fatalf("%v left something behind", tt.fields)
		}
	}
	// An allocation that is taken, and an address that no node has for itself.
	for _, fields := range []map[string]any{
		{"allocation": map[string]any{"default": 1}},
		{"allocation": map[string]any{"default": 5, "additional": []int{3}}},
		{"allocation": map[string]any{"default": 5, "additional": []int{13}}},
	} {
		fields["name"], fields["external_id"] = "Refused", nil
		if res := w.call("A30", http.MethodPost, "/servers", w.request("A30/create", fields)); res.Code/100 != 4 {
			t.Errorf("%v: %d %s", fields, res.Code, res.Body)
		}
	}
	for _, place := range []map[string]any{
		{"locations": []int{1}, "dedicated_ip": true, "port_range": []string{}},
		{"locations": []int{1}, "dedicated_ip": false, "port_range": []string{"25565-25568"}},
		{"locations": []int{2}, "dedicated_ip": false, "port_range": []string{"25580"}},
	} {
		in := w.request("A30/deploy", map[string]any{"name": "Refused", "deploy": place})
		res := w.call("A30", http.MethodPost, "/servers", in)
		if res.Code != http.StatusBadRequest || !strings.Contains(res.Body.String(), "NoViable") {
			t.Errorf("%v: %d %s", place, res.Code, res.Body)
		}
	}
	if w.state() != before {
		t.Error("a refused place left something behind")
	}
}

// Several deployments at once get an allocation each, as long as there are
// some and the node has the memory. The others leave nothing behind (S-11).
//
// Task: TASK-0528 AC-02
func TestAttackCreateServerConcurrency(t *testing.T) {
	both(t, func(t *testing.T, d compat.Dialect) {
		w, _ := withoutServersYet(t, d)
		for _, tt := range []struct {
			what   string
			ports  []string
			memory int // MiB, of the 3072 that the node gives away
			want   int
		}{
			{"allocations", []string{"25565-25566"}, 128, 2},
			{"memory", []string{"25567-25580"}, 1200, 2},
		} {
			before := w.count(`SELECT count(*) FROM servers.servers`)
			place := map[string]any{"dedicated_ip": false, "port_range": tt.ports}
			if place["locations"] = []int{1}; d == compat.Pelican {
				delete(place, "locations")
				place["tags"] = []string{"fra"}
			}
			results := make([]*httptest.ResponseRecorder, 6)
			var all sync.WaitGroup
			for i := range results {
				in := w.request("A30/deploy", map[string]any{"name": fmt.Sprintf("%s %d", tt.what, i), "deploy": place,
					"limits": map[string]any{"memory": tt.memory, "swap": 0, "disk": 256, "io": 500, "cpu": 50}})
				all.Go(func() { results[i] = w.call("A30", http.MethodPost, "/servers", in) })
			}
			all.Wait()
			created := 0
			for _, res := range results {
				switch {
				case res.Code == http.StatusCreated:
					created++
				case res.Code != http.StatusBadRequest || !bytes.Contains(res.Body.Bytes(), []byte("NoViable")):
					t.Errorf("%s: %d %s", tt.what, res.Code, res.Body)
				}
			}
			if now := w.count(`SELECT count(*) FROM servers.servers`); created != tt.want || now-before != tt.want {
				t.Errorf("%s: %d answers, %d servers, want %d", tt.what, created, now-before, tt.want)
			}
		}
		if n := w.count(`SELECT count(*) FROM infra.allocations WHERE server_id IS NOT NULL`); n != 4 {
			t.Errorf("%d allocations for 4 servers", n)
		}
		if n := w.count(`SELECT count(*) FROM servers.commands`); n != 4 {
			t.Errorf("%d commands for 4 servers", n)
		}
	})
}

// A new server needs the right for each part, on the node that it goes to.
//
// Task: TASK-0528 AC-02, negative case 1
func TestAttackCreateServer(t *testing.T) {
	both(t, func(t *testing.T, d compat.Dialect) {
		w, _ := withoutServersYet(t, d)
		all := coretest.Without(permissions.AdminScope, permissions.AdminServersUnlimited)
		one := w.role("one-node", authz.NodeScope{NodeIDs: []string{w.nodes[1]}}, all...)
		weak := w.role("weak", authz.AllNodes(), coretest.Without(permissions.AdminScope, permissions.AdminServersCreate)...)
		before := w.state()
		send := func(user paneltest.User, name string, fields map[string]any, scopes ...permissions.Permission) *httptest.ResponseRecorder {
			t.Helper()
			res := w.callAs(user, "A30", http.MethodPost, "/servers", w.request(name, fields), scopes...)
			if w.state() != before {
				t.Fatalf("something changed: %d %s", res.Code, res.Body)
			}
			return res
		}
		const forbidden = "AccessDeniedHttpException"
		for _, need := range []permissions.Permission{permissions.AdminServersCreate, permissions.AdminServersStartup} {
			refused(t, send(w.root, "A30/create", nil, coretest.Without(permissions.AdminScope, need)...), http.StatusForbidden, forbidden, "")
		}
		refused(t, send(weak, "A30/create", nil, all...), http.StatusForbidden, forbidden, "")
		for _, name := range []string{"cpu", "disk"} {
			limits := map[string]any{"memory": 128, "swap": 0, "disk": 1024, "io": 500, "cpu": 50}
			limits[name] = 0
			res := send(w.root, "A30/create", map[string]any{"limits": limits}, all...)
			if refused(t, res, http.StatusForbidden, forbidden, ""); !strings.Contains(res.Body.String(), "limit") {
				t.Errorf("no reason: %s", res.Body)
			}
		}
		// The other node is one that there is not, and no deployment goes there.
		hidden := send(one, "A30/create", nil, all...)
		missing := send(one, "A30/create", map[string]any{"allocation": map[string]any{"default": 999}}, all...)
		if refused(t, hidden, http.StatusUnprocessableEntity, "ValidationException", "allocation.default"); hidden.Body.String() != missing.Body.String() {
			t.Errorf("hidden %s, missing %s", hidden.Body, missing.Body)
		}
		// The allocations of a server are on one node.
		more := func(user paneltest.User, first, other int) string {
			res := send(user, "A30/create", map[string]any{"allocation": map[string]any{"default": first, "additional": []int{other}}}, all...)
			refused(t, res, http.StatusUnprocessableEntity, "ValidationException", "allocation.additional.0")
			return res.Body.String()
		}
		if hidden, missing := more(one, 13, 5), more(one, 13, 999); hidden != missing {
			t.Errorf("hidden %s, missing %s", hidden, missing)
		}
		if other, missing := more(w.root, 5, 13), more(w.root, 5, 999); other != missing {
			t.Errorf("on another node %s, missing %s", other, missing)
		}
		if d == compat.Pterodactyl {
			place := func(location int) string {
				in := map[string]any{"deploy": map[string]any{"locations": []int{location}, "dedicated_ip": false, "port_range": []string{}}}
				res := send(one, "A30/deploy", in, all...)
				refused(t, res, http.StatusUnprocessableEntity, "ValidationException", "deploy.locations.0")
				return res.Body.String()
			}
			if hidden, missing := place(1), place(999); hidden != missing {
				t.Errorf("hidden %s, missing %s", hidden, missing)
			}
			return
		}
		for _, tag := range []string{"fra", "nowhere"} {
			res := send(one, "A30/deploy", map[string]any{"deploy": map[string]any{"tags": []string{tag}, "dedicated_ip": false, "port_range": []string{}}}, all...)
			if res.Code != http.StatusBadRequest || !strings.Contains(res.Body.String(), "NoViable") {
				t.Errorf("deployment to the other node: %d %s", res.Code, res.Body)
			}
		}
	})
}

// The locations of the nodes that a user has are there for a deployment, and
// for a user with every node also one without a node.
//
// Task: TASK-0528 AC-02
func TestDeployToLocations(t *testing.T) {
	w, _ := withoutServersYet(t, compat.Pterodactyl)
	all := coretest.Without(permissions.AdminScope)
	one := w.role("one-node", authz.NodeScope{NodeIDs: []string{w.nodes[1]}}, all...)
	created := answer(t, w.call("A21", http.MethodPost, "/locations", map[string]any{"short": "empty"}), http.StatusCreated).attributes().int("id")
	deploy := func(user paneltest.User, name string, locations ...int64) *httptest.ResponseRecorder {
		return w.callAs(user, "A30", http.MethodPost, "/servers", w.request("A30/deploy", map[string]any{"name": name, "external_id": nil,
			"deploy": map[string]any{"locations": locations, "dedicated_ip": false, "port_range": []string{}}}), all...)
	}
	place := w.number(identity.Location, w.tagOf(1))
	answer(t, deploy(one, "Second node", place), http.StatusCreated)
	if got := w.serverRow(w.created("Second node"))["node_id"]; got != w.nodes[1] {
		t.Errorf("on node %v, want %s", got, w.nodes[1])
	}
	if res := deploy(w.root, "Nowhere", created); res.Code != http.StatusBadRequest || !strings.Contains(res.Body.String(), "NoViable") {
		t.Errorf("a location without a node: %d %s", res.Code, res.Body)
	}
	refused(t, deploy(one, "Hidden", place, created), http.StatusUnprocessableEntity, "ValidationException", "deploy.locations.1")
}

// tagOf is the tag of a node, "" if it has none.
func (w *world) tagOf(node int) (tag string) {
	w.t.Helper()
	w.must(w.Pool.QueryRow(w.t.Context(), `SELECT coalesce(min(tag), '') FROM infra.node_tags WHERE node_id = $1`, w.nodes[node]).Scan(&tag))
	return tag
}

// The tags of a deployment have the limits of the native request. An empty
// text is no tag; for the native service it stands for the nodes without one.
//
// Task: TASK-0528 AC-02 (S-07, S-12)
func TestAttackDeployTags(t *testing.T) {
	w, _ := withoutServersYet(t, compat.Pelican)
	before := w.state()
	deploy := func(name string, tags ...string) *httptest.ResponseRecorder {
		return w.call("A30", http.MethodPost, "/servers", w.request("A30/deploy", map[string]any{"name": name, "external_id": nil,
			"deploy": map[string]any{"tags": tags, "dedicated_ip": false, "port_range": []string{}}}))
	}
	many := make([]string, infra.MaxDeployTags+1)
	for i := range many {
		many[i] = fmt.Sprintf("tag-%d", i)
	}
	for _, tt := range []struct {
		field string
		tags  []string
	}{
		{"deploy.tags", many}, {"deploy.tags.1", []string{"fra", "a b"}}, {"deploy.tags.0", []string{"a\u0000b"}},
		{"deploy.tags.0", []string{strings.Repeat("a", 65)}}, {"deploy.tags.1", []string{"fra", " "}},
	} {
		refused(t, deploy("Refused", tt.tags...), http.StatusUnprocessableEntity, "ValidationException", tt.field)
	}
	if w.state() != before {
		t.Error("a refused deployment left something behind")
	}
	answer(t, deploy("Twice", "FRA", "fra", "fra", "fra", "fra", "fra", "fra", "fra", "fra"), http.StatusCreated)
}

// A yes to servers that compete for the CPU counts for every core of the node
// (SPEC-0004 D51). A new server gives it only if it needs it.
//
// Task: TASK-0528 AC-02
func TestCreateServerAcknowledgesCoresOnlyForTheCPU(t *testing.T) {
	w, _ := withoutServersYet(t, compat.Pterodactyl)
	allocation := 0
	create := func(name string, cpu int, threads any) {
		t.Helper()
		allocation++
		answer(t, w.call("A30", http.MethodPost, "/servers", w.request("A30/create", map[string]any{"name": name, "external_id": nil, "allocation": map[string]any{"default": allocation},
			"limits": map[string]any{"memory": 128, "swap": 0, "disk": 256, "io": 500, "cpu": cpu, "threads": threads}})), http.StatusCreated)
	}
	create("Own cores", 100, "0")
	w.exec(`UPDATE servers.dedicated_cores SET contention_acknowledged = false, acknowledged_at = NULL, acknowledged_by = NULL`)
	missing := func() int {
		return w.count(`SELECT count(*) FROM servers.dedicated_cores WHERE NOT contention_acknowledged`)
	}
	if n := missing(); n != 1 {
		t.Fatalf("%d cores, want 1", n)
	}
	if create("Shared", 50, nil); missing() != 1 {
		t.Error("a server with a CPU limit acknowledged the core of another server")
	}
	if create("Unlimited", 0, nil); missing() != 0 {
		t.Error("a server without a CPU limit did not acknowledge the core")
	}
}

// Task: TASK-0528 AC-01, AC-04 (A34, A35)
func TestReplayTransfer(t *testing.T) {
	w, _ := recordedServers(t, compat.Pelican)
	refused(t, w.send("A35/not-transferring", w.root, nil), http.StatusNotAcceptable, "HttpException", "")
	w.exec(`UPDATE infra.nodes SET data_tls_spki_sha256 = decode(repeat('ab', 32), 'hex')`)
	before := w.state()
	for field, in := range map[string]map[string]any{
		"node_id": {"node_id": 99}, "allocation_id": {"node_id": 2, "allocation_id": 99},
	} {
		refused(t, w.call("A34", http.MethodPost, "/servers/2/transfer", in), http.StatusUnprocessableEntity, "ValidationException", field)
	}
	// An allocation is one of the target node, or none that there is.
	first := w.call("A34", http.MethodPost, "/servers/2/transfer", map[string]any{"node_id": 2, "allocation_id": 5})
	none := w.call("A34", http.MethodPost, "/servers/2/transfer", map[string]any{"node_id": 2, "allocation_id": 99})
	if refused(t, first, http.StatusUnprocessableEntity, "ValidationException", "allocation_id"); first.Body.String() != none.Body.String() {
		t.Errorf("on another node %s, missing %s", first.Body, none.Body)
	}
	refused(t, w.call("A34", http.MethodPost, "/servers/2/transfer", map[string]any{"node_id": 1}), http.StatusUnprocessableEntity, "ValidationException", "node_id")
	unchanged := func() {
		t.Helper()
		if w.state() != before {
			t.Error("a refused transfer left something behind")
		}
	}
	unchanged()
	// A node that the creator of the key does not have is one that there is not.
	all := coretest.Without(permissions.AdminScope)
	one := w.role("one-node", authz.NodeScope{NodeIDs: []string{w.nodes[0]}}, all...)
	before = w.state()
	hidden := w.callAs(one, "A34", http.MethodPost, "/servers/2/transfer", map[string]any{"node_id": 2}, all...)
	missing := w.callAs(one, "A34", http.MethodPost, "/servers/2/transfer", map[string]any{"node_id": 99}, all...)
	if refused(t, hidden, http.StatusUnprocessableEntity, "ValidationException", "node_id"); hidden.Body.String() != missing.Body.String() {
		t.Errorf("hidden %s, missing %s", hidden.Body, missing.Body)
	}
	unchanged()

	transfer := func(server int) (out string) {
		t.Helper()
		w.must(w.Pool.QueryRow(t.Context(), `SELECT concat_ws(' ', t.target_node_id, t.state, t.take_node_local_repository, t.start_on_completion,
 (SELECT count(*) FROM infra.allocations a WHERE a.node_id = t.target_node_id AND a.hold_server_id = t.server_id)) FROM servers.transfers t WHERE t.server_id = $1 ORDER BY t.created_at DESC LIMIT 1`,
			w.servers[server]).Scan(&out))
		return out
	}
	w.replay("A34/transfer")
	if got := transfer(1); !strings.HasPrefix(got, w.nodes[1]+" pending f f 1") {
		t.Errorf("transfer %s", got)
	}
	if res := w.send("A34/transfer", w.root, nil); res.Code != http.StatusConflict {
		t.Errorf("a second transfer: %d %s", res.Code, res.Body)
	}
	w.replay("A35/cancel")
	if got := transfer(1); !strings.Contains(got, " cancel") {
		t.Errorf("transfer %s", got)
	}
	if got := w.events(w.servers[1]); !slices.Contains(got, "admin:server.transfer-start") || !slices.Contains(got, "admin:server.transfer-cancel") {
		t.Errorf("events %v", got)
	}
	// A running server runs again afterwards, and gets as many allocations as
	// it has. The backups on its node come along.
	w.exec(`UPDATE servers.servers SET runtime_state = 'running' WHERE id = $1`, w.servers[0])
	w.exec(`INSERT INTO backups.targets (id, name, kind, created_at) VALUES ('btgt_local', 'local', 'node_local', now())`)
	w.exec(`INSERT INTO backups.repositories (id, server_id, origin_server_id, origin_server_name, target_id, node_id, path, server_key, credential_user, credential_password, state, bound_bytes, created_at)
 VALUES ('brep_local', $1, $1, 'Alpha', 'btgt_local', $2, 'p', 'k', 'u', 'p', 'ready', 1, now())`, w.servers[0], w.nodes[0])
	if res := w.call("A34", http.MethodPost, "/servers/1/transfer", map[string]any{"node_id": 2}); res.Code != http.StatusNoContent {
		t.Fatalf("%d %s", res.Code, res.Body)
	}
	if got := transfer(0); !strings.HasSuffix(got, " pending t t 2") {
		t.Errorf("transfer %s", got)
	}
}

// A deletion answers when the node has done it. It ends the sessions of the
// server at once (S-03), and the number of the server is never used again. Its
// external ID is free, also when a node that is offline removes the files later.
//
// Task: TASK-0528 AC-01, AC-02 (A36, A37)
func TestReplayDeleteServer(t *testing.T) {
	both(t, func(t *testing.T, d compat.Dialect) {
		w, _ := recordedServers(t, d)
		id, sessions := w.servers[4], w.revoked(4)
		w.meanwhile(4, func() { w.replay("A36/delete") }, func() {
			if w.revoked(4) != sessions+1 {
				t.Error("the sessions go on")
			}
			w.finish(4, "")
		})
		if w.count(`SELECT count(*) FROM servers.servers WHERE id = $1`, id) != 0 || !slices.Contains(w.events(id), "admin:server.delete") {
			t.Errorf("events %v", w.events(id))
		}
		refused(t, w.send("A36/delete", w.root, nil), http.StatusNotFound, "NotFoundHttpException", "")

		// The node of the fourth server is offline: nothing happens without force.
		w.exec(`UPDATE servers.servers SET external_id = 'svc-77' WHERE id = $1`, w.servers[3])
		w.exec(`UPDATE infra.nodes SET last_seen_at = last_seen_at - interval '1 hour' WHERE id = $1`, w.nodes[1])
		before := w.state()
		res := w.send("A36/daemon-offline", w.root, nil)
		status, code := http.StatusGatewayTimeout, "DaemonConnectionException"
		if d == compat.Pelican {
			status, code = http.StatusInternalServerError, "HttpException"
		}
		if refused(t, res, status, code, ""); w.state() != before {
			t.Error("the refused deletion changed something")
		}
		sessions = w.revoked(3)
		w.replay("A37/force")
		if w.revoked(3) != sessions+1 || w.count(`SELECT count(*) FROM infra.allocations WHERE server_id = $1`, w.servers[3]) != 0 {
			t.Error("the forced deletion left sessions or allocations")
		}
		refused(t, w.call("A25", http.MethodGet, "/servers/4", nil), http.StatusNotFound, "NotFoundHttpException", "")
		refused(t, w.call("A26", http.MethodGet, "/servers/external/svc-77", nil), http.StatusNotFound, "NotFoundHttpException", "")
		// A billing module orders the service again, with the external ID that it had.
		in := w.request("A30/create", map[string]any{"name": "Next", "external_id": "svc-77", "allocation": map[string]any{"default": 6}})
		if number := answer(t, w.call("A30", http.MethodPost, "/servers", in), http.StatusCreated).attributes().int("id"); number != 6 {
			t.Errorf("number %d", number)
		}
	})
}

// A node that does not answer in time, and one that refuses.
//
// Task: TASK-0528 AC-02 (D30)
func TestDeleteServerWithoutAnswer(t *testing.T) {
	w, _ := recordedServers(t, compat.Pterodactyl)
	remove := func(path string, status int) func() {
		return func() {
			if res := w.call("A36", http.MethodDelete, path, nil); res.Code != status {
				t.Errorf("%s: %d %s, want %d", path, res.Code, res.Body, status)
			}
		}
	}
	w.outlast(remove("/servers/5", http.StatusGatewayTimeout))
	if w.serverRow(4)["deletion_state"] != "pending" {
		t.Error("the deletion does not go on")
	}
	w.meanwhile(0, func() {
		if res := w.call("A36", http.MethodDelete, "/servers/1", nil); res.Code/100 != 5 && res.Code/100 != 4 {
			t.Errorf("%d %s", res.Code, res.Body)
		}
	}, func() { w.finish(0, "internal") })
	if w.serverRow(0)["deletion_state"] == nil {
		t.Error("no deletion")
	}
}
