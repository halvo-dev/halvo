package application_test

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/halvo/halvo/gen/compat"
	"github.com/halvo/halvo/gen/permissions"
	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/compat/core"
	"github.com/halvo/halvo/internal/panel/compat/core/coretest"
	"github.com/halvo/halvo/internal/panel/compat/identity"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/platform/clock"
)

// open is the command of a server that its node has not answered, if there is
// one.
func (w *world) open(server int) (id string) {
	w.t.Helper()
	w.must(w.Pool.QueryRow(w.t.Context(), `SELECT coalesce(max(id), '') FROM servers.commands WHERE server_id = $1 AND status IN ('pending', 'sent', 'accepted')`, w.servers[server]).Scan(&id))
	return id
}

// finish answers the open command of a server for its node.
func (w *world) finish(server int, code string) {
	w.t.Helper()
	cmd := w.open(server)
	var node, action string
	w.must(w.Pool.QueryRow(w.t.Context(), `SELECT node_id, action FROM servers.commands WHERE id = $1`, cmd).Scan(&node, &action))
	result := paneltest.ResultMsg(cmd, code)
	if action == "update_resources" {
		result.ResourceUpdate = &daemonv1.ResourceUpdateOutcome{}
	}
	d := w.daemons[slices.Index(w.nodes, node)]
	for _, msg := range []*daemonv1.ConnectRequest{
		paneltest.Accepted(cmd, w.Clock.Now().Add(time.Minute)),
		{Msg: &daemonv1.ConnectRequest_CommandResult{CommandResult: result}},
	} {
		_, err := w.App.NodeLink.Process(w.t.Context(), d.NodeID, int64(d.Epoch), msg) //nolint:gosec // epoch ≥ 1
		w.must(err)
	}
}

// meanwhile runs act when a request waits for the open command of a server.
func (w *world) meanwhile(server int, request, act func()) {
	w.t.Helper()
	done := make(chan struct{})
	go func() {
		defer close(done)
		request()
	}()
	paneltest.Eventually(w.t, 20*time.Second, "the command", func() bool { return w.open(server) != "" })
	act()
	paneltest.Wait(w.t, done)
}

// readClock counts how often a service asks for the time.
type readClock struct {
	clock.Clock
	reads atomic.Int64
}

func (c *readClock) Now() time.Time {
	c.reads.Add(1)
	return c.Clock.Now()
}

// outlast runs a request that waits for a node until its time is over. A
// request reads the clock when it begins to wait and at each look, and the
// first look can still be on its way.
func (w *world) outlast(request func()) {
	w.t.Helper()
	c := &readClock{Clock: w.Clock}
	w.services.Clock = c
	defer func() { w.services.Clock = w.Clock }()
	done := make(chan struct{})
	go func() {
		defer close(done)
		request()
	}()
	paneltest.Eventually(w.t, 20*time.Second, "the wait of the request", func() bool { return c.reads.Load() > 3 })
	w.Clock.Advance(31 * time.Second)
	paneltest.Wait(w.t, done)
}

// serverRow is a server as it is stored.
func (w *world) serverRow(server int) map[string]any {
	w.t.Helper()
	var data []byte
	w.must(w.Pool.QueryRow(w.t.Context(), `SELECT to_jsonb(s) || jsonb_build_object('variables',
 (SELECT coalesce(jsonb_object_agg(v.env_name, v.value), '{}') FROM servers.server_variables v WHERE v.server_id = s.id), 'allocations',
 (SELECT jsonb_agg(a.port ORDER BY a.port) FROM infra.allocations a WHERE a.server_id = s.id)) FROM servers.servers s WHERE s.id = $1`, w.servers[server]).Scan(&data))
	var out map[string]any
	w.must(json.Unmarshal(data, &out))
	return out
}

// difference is what of b is not in a, without the numbers of the versions.
func difference(a, b map[string]any) string {
	var out []string
	for _, k := range slices.Sorted(maps.Keys(b)) {
		if before, after := fmt.Sprint(a[k]), fmt.Sprint(b[k]); before != after && !strings.HasSuffix(k, "generation") && k != "last_command_id" && k != "io_weight_state" {
			out = append(out, k+"="+after)
		}
	}
	return strings.Join(out, " ")
}

// state is everything that a refused request must not change.
func (w *world) state() string {
	w.t.Helper()
	return w.Snapshot() + w.tables() + fmt.Sprint(w.count(`SELECT count(*) FROM activity.events`), w.count(`SELECT count(*) FROM authz.revocation_log`),
		w.count(`SELECT count(*) FROM servers.server_variables`), w.count(`SELECT count(*) FROM servers.transfers`))
}

// revoked counts the entries that end the sessions of a server on its node.
func (w *world) revoked(server int) int {
	w.t.Helper()
	return w.count(`SELECT count(*) FROM authz.revocation_log WHERE server_id = $1`, w.servers[server])
}

// Task: TASK-0528 AC-01, AC-02 (A27 to A29, A31 to A33)
func TestReplayServerUpdates(t *testing.T) {
	both(t, func(t *testing.T, d compat.Dialect) {
		w, _ := recordedServers(t, d)
		id, stored := w.servers[1], w.serverRow(1)
		step := func(name, events, changed string) {
			t.Helper()
			before := len(w.events(id))
			w.replay(name)
			if got := strings.Join(w.events(id)[before:], " "); got != events {
				t.Errorf("%s: events %q, want %q", name, got, events)
			}
			if w.open(1) != "" && name != "A33/reinstall" {
				w.finish(1, "")
			}
			now := w.serverRow(1)
			if got := difference(stored, now); got != changed {
				t.Errorf("%s: changed %q, want %q", name, got, changed)
			}
			stored = now
		}
		step("A27/details", "admin:server.details", "description=Changed external_id=srv-1002 name=Beta renamed")
		step("A28/build", "admin:server.allocations admin:server.details admin:server.resources admin:server.feature-limits",
			"allocation_limit=1 allocations=[25567 25574] backup_limit=1 cpu_percent=40 database_limit=1 disk_mib=1200 memory_mib=160 oom_killer=false")
		step("A28/remove-allocation", "admin:server.allocations", "allocations=[25567]")
		step("A29/startup", "admin:server.startup", "variables=map[BUILD_NUMBER:9 GREETING:hi]")

		sessions := w.revoked(1)
		w.replay("A31/suspend")
		if w.serverRow(1)["suspended_at"] == nil || w.revoked(1) != sessions+1 {
			t.Errorf("suspended at %v, %d revocations", w.serverRow(1)["suspended_at"], w.revoked(1)-sessions)
		}
		events := len(w.events(id))
		w.replay("A31/suspend") // again is no change
		if w.revoked(1) != sessions+1 || len(w.events(id)) != events {
			t.Error("the second suspension did something")
		}
		w.replay("A32/unsuspend")
		if w.serverRow(1)["suspended_at"] != nil {
			t.Error("still suspended")
		}
		stored = w.serverRow(1)
		w.replay("A33/reinstall")
		if w.open(1) == "" || answer(t, w.call("A25", http.MethodGet, "/servers/2", nil), http.StatusOK).attributes()["status"] != "installing" {
			t.Errorf("reinstall: %s", difference(stored, w.serverRow(1)))
		}
		if got := w.events(id); !slices.Contains(got, "admin:server.suspend") || !slices.Contains(got, "admin:server.unsuspend") || !slices.Contains(got, "server:reinstall") {
			t.Errorf("events %v", got)
		}
	})
}

// An update changes the fields that the request has and nothing else.
//
// Task: TASK-0528 AC-02
func TestServerUpdateFields(t *testing.T) {
	w, users := recordedServers(t, compat.Pelican)
	details := map[string]any{"name": "Alpha", "user": 2}
	build := map[string]any{"feature_limits": map[string]any{"databases": 2, "backups": 3}}
	startup := map[string]any{"environment": map[string]any{}, "egg": 1, "skip_scripts": false}
	for _, tt := range []struct {
		route   string
		base    map[string]any
		fields  map[string]any
		changed string
	}{
		{"details", details, nil, ""},
		{"details", details, map[string]any{"name": "Other"}, "name=Other"},
		{"details", details, map[string]any{"name": "Alpha", "description": nil}, "description= name=Alpha"},
		{"details", details, map[string]any{"description": "Text"}, "description=Text"},
		{"details", details, map[string]any{"external_id": nil}, "external_id=<nil>"},
		{"details", details, map[string]any{"external_id": "crm:7"}, "external_id=crm:7"},
		{"details", details, map[string]any{"user": 3}, "owner_id=" + users[2].ID},
		{"build", build, nil, ""},
		{"build", build, map[string]any{"limits": map[string]any{"memory": 192}}, "memory_mib=192"},
		{"build", build, map[string]any{"limits": map[string]any{"cpu": 60}}, "cpu_percent=60"},
		{"build", build, map[string]any{"limits": map[string]any{"disk": 2048}}, "disk_mib=2048"},
		{"build", build, map[string]any{"limits": map[string]any{"io": 700}}, "io_weight=700"},
		{"build", build, map[string]any{"limits": map[string]any{"swap": 512}}, ""},
		{"build", build, map[string]any{"limits": map[string]any{"threads": "0,1", "cpu": 200}}, "cpu_mode=dedicated cpu_percent=200 dedicated_cores=2"},
		{"build", build, map[string]any{"limits": map[string]any{"threads": nil}}, "cpu_mode=shared dedicated_cores=<nil>"},
		{"build", build, map[string]any{"oom_killer": false}, "oom_killer=false"},
		{"build", build, map[string]any{"feature_limits": map[string]any{"databases": 2, "backups": 3, "allocations": nil}}, "allocation_limit=<nil>"},
		{"build", build, map[string]any{"feature_limits": map[string]any{"databases": nil, "backups": 5}}, "backup_limit=5 database_limit=0"},
		{"build", map[string]any{"feature_limits": map[string]any{"databases": 0, "backups": 5}}, map[string]any{"allocation": 2}, "primary_allocation_id=" + w.allocation(2)},
		{"startup", startup, nil, ""},
		{"startup", startup, map[string]any{"environment": map[string]any{"GREETING": "hey"}}, "variables=map[BUILD_NUMBER:7 GREETING:hey]"},
		{"startup", startup, map[string]any{"environment": map[string]any{"BUILD_NUMBER": 8, "STARTUP": "x", "P_SERVER_UUID": "y"}}, "variables=map[BUILD_NUMBER:8 GREETING:hey]"},
		{"startup", startup, map[string]any{"image": "ghcr.io/example/custom:1"}, "custom_image=ghcr.io/example/custom:1"},
		{"startup", startup, map[string]any{"skip_scripts": true}, "skip_install=true"},
	} {
		in, before := maps.Clone(tt.base), w.serverRow(0)
		maps.Copy(in, tt.fields)
		route := map[string]string{"details": "A27", "build": "A28", "startup": "A29"}[tt.route]
		if w.open(0) != "" {
			w.finish(0, "")
		}
		answer(t, w.call(route, http.MethodPatch, "/servers/1/"+tt.route, in), http.StatusOK)
		if w.open(0) != "" {
			w.finish(0, "")
		}
		if got := difference(before, w.serverRow(0)); got != tt.changed {
			t.Errorf("%s %v: changed %q, want %q", tt.route, tt.fields, got, tt.changed)
		}
	}
}

// The old form of Pterodactyl has the limits next to the other fields.
//
// Task: TASK-0528 AC-02
func TestFlatServerLimits(t *testing.T) {
	flat, _ := recordedServers(t, compat.Pterodactyl)
	before := flat.serverRow(0)
	in := map[string]any{"allocation": 1, "memory": 192, "swap": 0, "io": 600, "cpu": 60, "disk": 2048, "threads": nil, "feature_limits": map[string]any{"databases": 2, "backups": 3}, "oom_disabled": true}
	if got := answer(t, flat.call("A28", http.MethodPatch, "/servers/1/build", in), http.StatusOK).attributes()["limits"]; fmt.Sprint(got) !=
		"map[cpu:60 disk:2048 io:600 memory:192 oom_disabled:true swap:0 threads:<nil>]" {
		t.Errorf("answer %v", got)
	}
	flat.finish(0, "")
	if got := difference(before, flat.serverRow(0)); got != "cpu_percent=60 disk_mib=2048 io_weight=600 memory_mib=192 oom_killer=false" {
		t.Errorf("flat limits: %s", got)
	}
}

// allocation is the ID of an allocation by number.
func (w *world) allocation(number int64) string {
	w.t.Helper()
	id, ok, err := w.ids.NativeID(w.t.Context(), identity.Allocation, number)
	if err != nil || !ok {
		w.t.Fatalf("allocation %d: %v", number, err)
	}
	return id
}

// A billing module changes the build and right after it the startup. The
// second request waits for the node, and gives up after half a minute.
//
// Task: TASK-0528 AC-02 (D30)
func TestServerUpdatesWaitForTheNode(t *testing.T) {
	w, _ := recordedServers(t, compat.Pterodactyl)
	w.replay("A27/details")
	w.replay("A28/build")
	w.meanwhile(1, func() { w.replay("A29/startup") }, func() { w.finish(1, "") })

	limits := func(memory int) map[string]any {
		return map[string]any{"allocation": 3, "limits": map[string]any{"memory": memory}, "feature_limits": map[string]any{"databases": 1, "backups": 1}}
	}
	answer(t, w.call("A28", http.MethodPatch, "/servers/2/build", limits(200)), http.StatusOK)
	before := w.state()
	w.outlast(func() {
		refused(t, w.call("A28", http.MethodPatch, "/servers/2/build", limits(220)), http.StatusConflict, "ConflictHttpException", "")
	})
	if w.state() != before {
		t.Error("the refused request changed something")
	}
	// The values that are on their way are no other change, so a request that adds
	// a port to them does not wait. When the node answers, the server has both.
	ports := func() int {
		return w.count(`SELECT count(*) FROM infra.allocations WHERE server_id = $1`, w.servers[1])
	}
	had, more := ports(), limits(200)
	more["add_allocations"] = []int{7}
	answer(t, w.call("A28", http.MethodPatch, "/servers/2/build", more), http.StatusOK)
	if w.open(1) == "" {
		t.Error("the limits are not on their way any more")
	}
	w.finish(1, "")
	if memory := w.serverRow(1)["memory_mib"]; memory != 200.0 || ports() != had+1 {
		t.Errorf("the server has %v MiB and %d ports, want 200 and %d", memory, ports(), had+1)
	}
}

// A billing module changes the limits and right after it suspends the server, or
// ends the suspension. Neither waits for the node, and the limits are not lost.
//
// Task: TASK-0528 AC-02
func TestSuspendDuringAnOpenUpdate(t *testing.T) {
	both(t, func(t *testing.T, d compat.Dialect) {
		w, _ := recordedServers(t, d)
		w.exec(`UPDATE servers.servers SET runtime_state = 'offline' WHERE id = $1`, w.servers[1]) // no stop command
		answer(t, w.call("A28", http.MethodPatch, "/servers/2/build", map[string]any{"allocation": 3, "limits": map[string]any{"memory": 200},
			"feature_limits": map[string]any{"databases": 1, "backups": 1}}), http.StatusOK)
		update := w.open(1)
		for i, route := range []string{"A31", "A32", "A31"} {
			path := map[string]string{"A31": "/servers/2/suspend", "A32": "/servers/2/unsuspend"}[route]
			answer(t, w.call(route, http.MethodPost, path, nil), http.StatusNoContent)
			if suspended := w.serverRow(1)["suspended_at"] != nil; suspended != (route == "A31") || update == "" || w.open(1) != update {
				t.Errorf("%d. %s: suspended is %v, open command %q, want %q", i+1, route, suspended, w.open(1), update)
			}
		}
		w.finish(1, "")
		if row := w.serverRow(1); row["memory_mib"] != 200.0 || row["suspended_at"] == nil {
			t.Errorf("the server has %v MiB and is suspended at %v", row["memory_mib"], row["suspended_at"])
		}
	})
}

// What the native service refuses has the field of the request, and leaves
// nothing behind.
//
// Task: TASK-0528 AC-01, AC-02
func TestServerUpdateErrors(t *testing.T) {
	w, _ := recordedServers(t, compat.Pterodactyl)
	const invalid = http.StatusUnprocessableEntity
	details := func(more map[string]any) map[string]any {
		in := map[string]any{"name": "Alpha", "user": 2}
		maps.Copy(in, more)
		return in
	}
	build := func(limits, more map[string]any) map[string]any {
		in := map[string]any{"allocation": 1, "feature_limits": map[string]any{"databases": 2, "backups": 3}}
		if limits != nil {
			in["limits"] = limits
		}
		maps.Copy(in, more)
		return in
	}
	startup := func(more map[string]any) map[string]any {
		in := map[string]any{"egg": 1, "environment": map[string]any{}, "skip_scripts": false, "image": "ghcr.io/pterodactyl/yolks:alpine", "startup": "sh ./serve.sh {{SERVER_PORT}} {{GREETING}}"}
		maps.Copy(in, more)
		return in
	}
	before := w.state()
	for _, tt := range []struct {
		route  string
		in     map[string]any
		status int
		code   string
		field  string
	}{
		{"details", details(map[string]any{"user": 99}), invalid, "ValidationException", "user"},
		{"details", details(map[string]any{"name": strings.Repeat("n", 65)}), invalid, "ValidationException", "name"},
		{"details", details(map[string]any{"description": strings.Repeat("d", 501)}), invalid, "ValidationException", "description"},
		{"details", details(map[string]any{"external_id": "with space"}), invalid, "ValidationException", "external_id"},
		{"details", details(map[string]any{"external_id": "srv-1002"}), http.StatusOK, "", ""}, // nobody has it yet
		{"build", build(map[string]any{"memory": 0}, nil), invalid, "ValidationException", "limits.memory"},
		{"build", build(map[string]any{"memory": 127}, nil), invalid, "ValidationException", "limits.memory"},
		{"build", build(map[string]any{"cpu": 9}, nil), invalid, "ValidationException", "limits.cpu"},
		{"build", build(map[string]any{"disk": 255}, nil), invalid, "ValidationException", "limits.disk"},
		{"build", build(map[string]any{"io": 9}, nil), invalid, "ValidationException", "limits.io"},
		{"build", build(map[string]any{"threads": "3-1"}, nil), invalid, "ValidationException", "limits.threads"},
		{"build", build(map[string]any{"threads": strings.Repeat("0,", 1024) + "0"}, nil), invalid, "ValidationException", "limits.threads"},
		{"build", build(map[string]any{"threads": "0-1", "cpu": 150}, nil), invalid, "ValidationException", "limits.cpu"},
		{"build", map[string]any{"allocation": 1, "memory": 1, "feature_limits": map[string]any{"databases": 2, "backups": 3}}, invalid, "ValidationException", "memory"},
		{"build", build(nil, map[string]any{"allocation": 99}), invalid, "ValidationException", "allocation"},
		{"build", build(nil, map[string]any{"add_allocations": []int{7, 99}}), invalid, "ValidationException", "add_allocations.1"},
		{"build", build(nil, map[string]any{"feature_limits": map[string]any{"databases": 2, "backups": 1001}}), invalid, "ValidationException", "feature_limits.backups"},
		{"startup", startup(map[string]any{"egg": 99}), invalid, "ValidationException", "egg"},
		{"startup", startup(map[string]any{"environment": map[string]any{"NOBODY": "1"}}), invalid, "ValidationException", "environment.NOBODY"},
		{"startup", startup(map[string]any{"environment": map[string]any{"GREETING": []string{"a"}}}), invalid, "ValidationException", "environment.GREETING"},
		{"startup", startup(map[string]any{"environment": map[string]any{"BUILD_NUMBER": strings.Repeat("7", 21)}}), invalid, "ValidationException", "environment.BUILD_NUMBER"},
		{"startup", startup(map[string]any{"startup": "sh -c {{NOBODY}}"}), invalid, "ValidationException", "startup"},
		{"startup", startup(map[string]any{"image": "not an image"}), invalid, "ValidationException", "image"},
	} {
		route := map[string]string{"details": "A27", "build": "A28", "startup": "A29"}[tt.route]
		res := w.call(route, http.MethodPatch, "/servers/1/"+tt.route, tt.in)
		if tt.status == http.StatusOK {
			answer(t, res, tt.status)
			w.exec(`UPDATE servers.servers SET external_id = 'srv-1001' WHERE id = $1`, w.servers[0])
			w.exec(`UPDATE servers.servers SET external_id = 'srv-1002' WHERE id = $1`, w.servers[1])
			before = w.state()
			refused(t, w.call(route, http.MethodPatch, "/servers/1/"+tt.route, tt.in), invalid, "ValidationException", "external_id")
		} else {
			refused(t, res, tt.status, tt.code, tt.field)
		}
		if w.state() != before {
			t.Fatalf("%s %v left something behind", tt.route, tt.in)
		}
	}
	// Allocations that the server has already, and that it does not have, are no
	// change; one of another server is refused. A server does not have one that
	// is on another node or that there is not either.
	answer(t, w.call("A28", http.MethodPatch, "/servers/1/build", build(nil, map[string]any{"add_allocations": []int{1, 2}, "remove_allocations": []int{7, 3, 13, 99}})), http.StatusOK)
	if res := w.call("A28", http.MethodPatch, "/servers/1/build", build(nil, map[string]any{"add_allocations": []int{3}})); res.Code/100 != 4 {
		t.Errorf("the allocation of another server: %d %s", res.Code, res.Body)
	}
	if w.state() != before {
		t.Error("the allocations changed something")
	}
}

// A key without the right of a route changes nothing, no key removes a limit
// of a server, and a server on a node that the creator of the key does not
// have is not there.
//
// Task: TASK-0528 AC-02, negative case 1
func TestAttackServerWrites(t *testing.T) {
	both(t, func(t *testing.T, d compat.Dialect) {
		w, _ := recordedServers(t, d)
		w.exec(`UPDATE servers.servers SET unlimited_cpu = true WHERE id = $1`, w.servers[2])
		type request struct {
			method, path string
			in           map[string]any
			need         permissions.Permission
		}
		recorded := func(name string) (in map[string]any) {
			f := coretest.FixtureOf(t, d.String()+" "+name)
			w.must(json.Unmarshal(f.Request.Body, &in))
			return in
		}
		requests := map[string]request{
			"A27": {http.MethodPatch, "/details", recorded("A27/details"), permissions.AdminServersDetails},
			"A28": {http.MethodPatch, "/build", recorded("A28/build"), permissions.AdminServersResources},
			"A29": {http.MethodPatch, "/startup", recorded("A29/startup"), permissions.AdminServersStartup},
			"A31": {http.MethodPost, "/suspend", nil, permissions.AdminServersSuspend},
			"A32": {http.MethodPost, "/unsuspend", nil, permissions.AdminServersSuspend},
			"A33": {http.MethodPost, "/reinstall", nil, permissions.AdminServersReinstall},
			"A36": {http.MethodDelete, "", nil, permissions.AdminServersDelete},
			"A37": {http.MethodDelete, "/force", nil, permissions.AdminServersDelete},
		}
		if d == compat.Pelican {
			requests["A34"] = request{http.MethodPost, "/transfer", recorded("A34/transfer"), permissions.AdminServersTransfer}
			requests["A35"] = request{http.MethodPost, "/transfer/cancel", nil, permissions.AdminServersTransfer}
		}
		all := coretest.Without(permissions.AdminScope)
		one := w.role("one-node", authz.NodeScope{NodeIDs: []string{w.nodes[1]}}, all...)
		weak := map[permissions.Permission]paneltest.User{}
		for _, r := range requests {
			if _, ok := weak[r.need]; !ok {
				weak[r.need] = w.role("weak-"+strconv.Itoa(len(weak)), authz.AllNodes(), coretest.Without(permissions.AdminScope, r.need)...)
			}
		}
		before := w.state()
		send := func(user paneltest.User, route string, server int, scopes ...permissions.Permission) *httptest.ResponseRecorder {
			r := requests[route]
			var in any
			if r.in != nil {
				in = r.in
			}
			res := w.callAs(user, route, r.method, fmt.Sprintf("/servers/%d%s", server, r.path), in, scopes...)
			if w.state() != before {
				t.Fatalf("%s changed something: %d %s", route, res.Code, res.Body)
			}
			return res
		}
		// A request that waits looks for the server before it asks for a place, so
		// a hidden one is also missing for a user who has none left.
		for range 16 {
			done, err := w.services.Wait(t.Context(), &core.Call{Subject: paneltest.Subject(one)})
			w.must(err)
			defer done()
		}
		for route, r := range requests {
			// The scopes of the key, and the rights of its creator now.
			refused(t, send(w.root, route, 2, coretest.Without(permissions.AdminScope, r.need)...), http.StatusForbidden, "AccessDeniedHttpException", "")
			refused(t, send(weak[r.need], route, 2, all...), http.StatusForbidden, "AccessDeniedHttpException", "")
			hidden, missing := send(one, route, 2, all...), send(one, route, 999, all...)
			if hidden.Code != http.StatusNotFound || hidden.Body.String() != missing.Body.String() {
				t.Errorf("%s: %d %s, a missing one %s", route, hidden.Code, hidden.Body, missing.Body)
			}
		}
		// The other parts of a build have rights of their own.
		for _, need := range []permissions.Permission{permissions.AdminServersAllocations, permissions.AdminServersDetails} {
			refused(t, send(w.root, "A28", 2, coretest.Without(permissions.AdminScope, need)...), http.StatusForbidden, "AccessDeniedHttpException", "")
		}
		// No resource of a key gives the right for a server without a limit: not
		// to set 0, and not to change a limit of a server that has none.
		in := maps.Clone(requests["A28"].in)
		for server, limits := range map[int]map[string]any{2: {"cpu": 0}, 1: {"disk": 0}, 3: {"cpu": 100}} {
			in["limits"], in["allocation"] = limits, map[int]int{1: 1, 2: 3, 3: 4}[server]
			delete(in, "add_allocations")
			requests["A28"] = request{http.MethodPatch, "/build", in, permissions.AdminServersUnlimited}
			res := send(w.root, "A28", server, coretest.Without(permissions.AdminScope, permissions.AdminServersUnlimited)...)
			refused(t, res, http.StatusForbidden, "AccessDeniedHttpException", "")
			if !strings.Contains(res.Body.String(), "limit") {
				t.Errorf("no reason: %s", res.Body)
			}
		}
	})
}
