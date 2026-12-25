package httpapi_test

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"

	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/auth/authfake"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/shared/ids"
)

// maintenancePending are generated node_maintenance operations whose handler
// is still a contract stub of another task: they answer 501 until that task
// implements them, and this test fails as soon as one stops answering 501
// without answering node_maintenance.
var maintenancePending = []string{"createConsoleLogToken"} // TASK-0508

// SPEC-0014 D70, AC-03 (TASK-0183): the matrix generated from the
// operations that list node_maintenance. While the matrix node is in
// maintenance mode every one answers 409 node_maintenance on the client
// route, for the server owner and for a root admin alike, and creates no
// command; turned off, the next request is no longer refused (no restart,
// no cache). The application API is not refused. getServer reports
// node_maintenance without any other node state.
func TestNodeMaintenanceMatrix(t *testing.T) {
	parallelPanelTest(t)
	g := &minusGrants{}
	p := paneltest.New(t, paneltest.Options{Grants: g})
	root := p.CreateUser("root", true)
	owner := p.CreateUser("owner", false)
	rootCookie := p.Login(root)
	d := p.EnrollNode("matrix")
	d.MustHello(t)
	w := &world{p: p, g: g, nodeID: d.NodeID, owner: owner, root: root,
		subuserID: ids.New(ids.Subuser), member: p.CreateUser("member", false), member2: p.CreateUser("member2", false),
		after: map[string]func(paneltest.User){}}
	_, w.authMail = authfake.Install(p)
	w.eggID = w.freshEgg()
	w.serverID, _ = p.CreateServer(rootCookie, d.NodeID, owner.ID)
	w.victimID, _ = p.CreateServer(rootCookie, d.NodeID, owner.ID)
	w.allocID = w.freeAlloc(w.serverID)
	w.exec(`UPDATE servers.servers SET provisioning = 'ready', runtime_state = 'offline', install_state = 'succeeded', primary_allocation_id = $2, allocation_limit = 100 WHERE id = $1`, w.serverID, w.allocID)
	ownerCookie := p.Login(owner)
	reqs := w.requests()
	setMaintenance := func(on bool) {
		w.exec(`UPDATE infra.nodes SET maintenance_mode = $2 WHERE id = $1`, d.NodeID, on)
	}

	ops := permissions.NodeMaintenanceOperations()
	if len(ops) < 10 {
		t.Fatalf("only %d node_maintenance operations", len(ops))
	}
	for _, op := range ops {
		rules := permissions.OperationRules(op)
		if len(rules) == 0 {
			t.Fatalf("%s has no rule", op)
		}
		for _, r := range rules {
			build := reqs[ruleKey(r)]
			if build == nil {
				t.Fatalf("%s: no matrix request", ruleKey(r))
			}
			for _, caller := range []struct {
				name   string
				cookie string
				user   paneltest.User
			}{{"owner", ownerCookie, owner}, {"root", rootCookie, root}} {
				setMaintenance(false)
				req := build(caller.cookie, caller.user)
				setMaintenance(true)
				before := maintenanceEffects(t, p)
				res := p.Do(req)
				if slices.Contains(maintenancePending, op) || task0509StubbedOperations[op] {
					if res.Status != http.StatusNotImplemented || res.Code() != string(apierrors.NotImplemented) {
						t.Errorf("%s (%s) is no longer a stub: %d %s; it must answer node_maintenance in maintenance mode and leave maintenancePending",
							ruleKey(r), caller.name, res.Status, res.Body)
					}
					if after := maintenanceEffects(t, p); after != before {
						t.Errorf("%s (%s) stub created rows: %v -> %v", ruleKey(r), caller.name, before, after)
					}
					continue
				}
				if res.Status != http.StatusConflict || res.Code() != string(apierrors.NodeMaintenance) {
					t.Errorf("%s (%s) in maintenance: %d %s, want 409 node_maintenance", ruleKey(r), caller.name, res.Status, strings.TrimSpace(string(res.Body)))
				}
				if strings.Contains(string(res.Body), d.NodeID) || strings.Contains(string(res.Body), "matrix") {
					t.Errorf("%s (%s): the refusal names the node: %s", ruleKey(r), caller.name, res.Body)
				}
				if after := maintenanceEffects(t, p); after != before {
					t.Errorf("%s (%s) in maintenance created rows: %v -> %v", ruleKey(r), caller.name, before, after)
				}
				// Turned off, the same request is no longer refused.
				setMaintenance(false)
				if res := p.Do(build(caller.cookie, caller.user)); res.Code() == string(apierrors.NodeMaintenance) {
					t.Errorf("%s (%s) after maintenance: still node_maintenance", ruleKey(r), caller.name)
				}
			}
		}
	}

	// The application API keeps full access for the admin (D70).
	setMaintenance(true)
	w.installDone()
	if res := p.Do(reqs["reinstallServer"](rootCookie, root)); res.Code() == string(apierrors.NodeMaintenance) {
		t.Errorf("reinstallServer (application API) in maintenance: %d %s", res.Status, res.Body)
	}

	// getServer reports the state to the client, nothing else of the node.
	res := p.Do(paneltest.Request{Method: http.MethodGet, Path: "/api/client/servers/" + w.serverID, Cookie: ownerCookie})
	if res.Status != http.StatusOK {
		t.Fatalf("getServer: %d %s", res.Status, res.Body)
	}
	var srv map[string]any
	if err := json.Unmarshal(res.Body, &srv); err != nil {
		t.Fatal(err)
	}
	if srv["node_maintenance"] != true {
		t.Errorf("getServer node_maintenance = %v, want true", srv["node_maintenance"])
	}
	for _, leak := range []string{"maintenance_mode", "node"} {
		if _, ok := srv[leak]; ok {
			t.Errorf("getServer carries node state %q", leak)
		}
	}
	setMaintenance(false)
	res = p.Do(paneltest.Request{Method: http.MethodGet, Path: "/api/client/servers/" + w.serverID, Cookie: ownerCookie})
	if err := json.Unmarshal(res.Body, &srv); err != nil || srv["node_maintenance"] != false {
		t.Errorf("getServer after maintenance: node_maintenance = %v (%v)", srv["node_maintenance"], err)
	}
}

// SPEC-0014 D70, AC-02: updateNodeSettings switches the mode under
// admin.nodes.manage, records admin:node.update with changed
// [maintenance_mode] once per change, reports it on the node and validates
// the type.
// AC: SPEC-0014 AC-02
func TestNodeMaintenanceToggle(t *testing.T) {
	parallelPanelTest(t)
	p := paneltest.New(t, paneltest.Options{})
	root := p.CreateUser("root", true)
	cookie := p.Login(root)
	d := p.EnrollNode("toggle")
	d.MustHello(t)
	patch := func(v any) paneltest.Response {
		return p.Do(paneltest.Request{Method: http.MethodPatch, Path: "/api/application/nodes/" + d.NodeID, Cookie: cookie,
			Body: map[string]any{"disk_overallocation_percent": nil, "memory_overallocation_percent": nil, "reserved_shared_cores": nil,
				"memory_reserve_mib": nil, "maintenance_mode": v}})
	}
	events := func() []string {
		rows, err := p.Pool.Query(context.Background(), `SELECT properties::text FROM activity.events WHERE event = 'admin:node.update' AND properties::text LIKE '%maintenance_mode%' ORDER BY id`)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var out []string
		for rows.Next() {
			var s string
			if err := rows.Scan(&s); err != nil {
				t.Fatal(err)
			}
			out = append(out, s)
		}
		return out
	}
	mode := func(res paneltest.Response) any {
		var n map[string]any
		if err := json.Unmarshal(res.Body, &n); err != nil {
			t.Fatalf("%d %s", res.Status, res.Body)
		}
		return n["maintenance_mode"]
	}
	get := p.Do(paneltest.Request{Method: http.MethodGet, Path: "/api/application/nodes/" + d.NodeID, Cookie: cookie})
	if mode(get) != false {
		t.Fatalf("default maintenance_mode = %v, want false", mode(get))
	}
	if res := patch(true); res.Status != http.StatusOK || mode(res) != true {
		t.Fatalf("on: %d %s", res.Status, res.Body)
	}
	if res := patch(true); res.Status != http.StatusOK {
		t.Fatalf("on again: %d %s", res.Status, res.Body)
	}
	if got := events(); len(got) != 1 || !strings.Contains(got[0], `["maintenance_mode"]`) {
		t.Fatalf("events after on = %v, want one admin:node.update changed [maintenance_mode]", got)
	}
	if res := patch(false); res.Status != http.StatusOK || mode(res) != false {
		t.Fatalf("off: %d %s", res.Status, res.Body)
	}
	if got := events(); len(got) != 2 {
		t.Fatalf("events after off = %v", got)
	}
	if res := patch("on"); res.Status != http.StatusUnprocessableEntity {
		t.Fatalf("string maintenance_mode: %d %s", res.Status, res.Body)
	}
	if res := patch(nil); res.Status != http.StatusUnprocessableEntity {
		t.Fatalf("only nulls: %d %s", res.Status, res.Body)
	}
}

// maintenanceEffects counts every row a refused operation must not create
// (review rv0183 L1): daemon commands, backup operation commands, backups
// backup downloads and schedule runs.
func maintenanceEffects(t *testing.T, p *paneltest.Panel) [5]int {
	t.Helper()
	var n [5]int
	if err := p.Pool.QueryRow(context.Background(), `SELECT (SELECT count(*) FROM servers.commands), (SELECT count(*) FROM backups.operation_commands),
 (SELECT count(*) FROM backups.backups), (SELECT count(*) FROM backups.downloads), (SELECT count(*) FROM schedules.runs)`).Scan(&n[0], &n[1], &n[2], &n[3], &n[4]); err != nil {
		t.Fatal(err)
	}
	return n
}

// SPEC-0014 D70, S-01 (review rv0183 L3): the toggle is decided on the node:
// an admin with admin.nodes.manage on node A only gets 404 for node B, an
// admin with only admin.nodes.read on node A gets 403 for node A; neither
// changes the column or records an event. The holder of node A switches A.
func TestNodeMaintenanceToggleNodeScope(t *testing.T) {
	parallelPanelTest(t)
	p := paneltest.New(t, paneltest.Options{})
	ctx := context.Background()
	root := p.CreateUser("root", true)
	rootCookie := p.Login(root)
	rootSubj := authz.Subject{UserID: root.ID, RootAdmin: true}
	a, b := p.EnrollNode("node-a"), p.EnrollNode("node-b")
	role := func(name string, perms ...string) string {
		res := p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/application/roles", Cookie: rootCookie,
			Body: map[string]any{"name": name, "permissions": perms, "nodes": map[string]any{"all": false, "node_ids": []string{a.NodeID}}}})
		var r struct {
			ID string `json:"id"`
		}
		res.JSON(t, &r)
		if res.Status != http.StatusCreated {
			t.Fatalf("create role %s: %d %s", name, res.Status, res.Body)
		}
		return r.ID
	}
	holder := func(name, roleID string) string {
		u := p.CreateUser(name, false)
		if _, err := p.App.Roles.AssignRoles(ctx, rootSubj, u.ID, []string{roleID}); err != nil {
			t.Fatal(err)
		}
		return p.Login(u)
	}
	manager := holder("manager", role("node A managers", "admin.nodes.manage"))
	reader := holder("reader", role("node A readers", "admin.nodes.read"))
	patch := func(cookie, node string) paneltest.Response {
		return p.Do(paneltest.Request{Method: http.MethodPatch, Path: "/api/application/nodes/" + node, Cookie: cookie,
			Body: map[string]any{"disk_overallocation_percent": nil, "memory_overallocation_percent": nil, "reserved_shared_cores": nil,
				"memory_reserve_mib": nil, "maintenance_mode": true}})
	}
	state := func() (bool, bool, int) {
		var onA, onB bool
		var events int
		if err := p.Pool.QueryRow(ctx, `SELECT (SELECT maintenance_mode FROM infra.nodes WHERE id = $1), (SELECT maintenance_mode FROM infra.nodes WHERE id = $2),
 (SELECT count(*) FROM activity.events WHERE event = 'admin:node.update')`, a.NodeID, b.NodeID).Scan(&onA, &onB, &events); err != nil {
			t.Fatal(err)
		}
		return onA, onB, events
	}
	_, _, before := state()
	if res := patch(manager, b.NodeID); res.Status != http.StatusNotFound {
		t.Fatalf("manager of A on B: %d %s, want 404", res.Status, res.Body)
	}
	if res := patch(reader, a.NodeID); res.Status != http.StatusForbidden {
		t.Fatalf("reader of A on A: %d %s, want 403", res.Status, res.Body)
	}
	if onA, onB, events := state(); onA || onB || events != before {
		t.Fatalf("a refused toggle changed something: A %v, B %v, events %d -> %d", onA, onB, before, events)
	}
	if res := patch(manager, a.NodeID); res.Status != http.StatusOK {
		t.Fatalf("manager of A on A: %d %s", res.Status, res.Body)
	}
	if onA, onB, events := state(); !onA || onB || events != before+1 {
		t.Fatalf("after the manager's toggle: A %v, B %v, events %d -> %d", onA, onB, before, events)
	}
}
