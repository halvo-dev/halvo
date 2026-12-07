package http_test

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/paneltest"
)

func idsOf(t *testing.T, res paneltest.Response, key string) []string {
	t.Helper()
	var body struct {
		Data []map[string]any `json:"data"`
	}
	if err := json.Unmarshal(res.Body, &body); err != nil {
		t.Fatalf("%s: %v", res.Body, err)
	}
	var out []string
	for _, e := range body.Data {
		if s, ok := e[key].(string); ok {
			out = append(out, s)
		}
	}
	slices.Sort(out)
	return out
}

// SPEC-0010 AC-17, D4, D27 (P-PERM-04, T-A04): the converted admin callers
// of infra, servers, backups and databases decide on the resource's node
// and filter their lists in SQL. The delegate holds admin.servers.read,
// admin.servers.suspend, admin.backups.read and admin.servers.databases on
// node A and admin.nodes.manage on node B: it sees node-A servers only
// (no server read on node B although it manages node B), node B only in the
// node list, gets 404 for node-B servers and node-A node writes, 403 for
// what it holds nowhere and for the node-independent decisions (node
// creation, enrollment tokens, backup targets).
// AC: SPEC-0010 AC-17
func TestAttackNodeScopedAdminCallers(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	ctx := context.Background()
	root := p.CreateUser("root", true)
	rootSubj := authz.Subject{UserID: root.ID, RootAdmin: true}
	rootCookie := p.Login(root)
	da := p.EnrollNode("node-a")
	da.MustHello(t)
	db := p.EnrollNode("node-b")
	db.MustHello(t)
	nodeA, nodeB := da.NodeID, db.NodeID
	owner := p.CreateUser("owner", false)
	srvA, _ := p.CreateServer(rootCookie, nodeA, owner.ID)
	srvB, _ := p.CreateServer(rootCookie, nodeB, owner.ID)

	onA, err := p.App.Roles.Create(ctx, rootSubj, authz.RoleInput{Name: ptr("A servers"),
		Permissions: &[]string{"admin.servers.read", "admin.servers.suspend", "admin.backups.read", "admin.servers.databases"},
		Nodes:       &authz.NodeScope{NodeIDs: []string{nodeA}}})
	if err != nil {
		t.Fatal(err)
	}
	onB, err := p.App.Roles.Create(ctx, rootSubj, authz.RoleInput{Name: ptr("B nodes"), Permissions: &[]string{"admin.nodes.manage"},
		Nodes: &authz.NodeScope{NodeIDs: []string{nodeB}}})
	if err != nil {
		t.Fatal(err)
	}
	delegate := p.CreateUser("delegate", false)
	if _, err := p.App.Roles.AssignRoles(ctx, rootSubj, delegate.ID, []string{onA.ID, onB.ID}); err != nil {
		t.Fatal(err)
	}
	c := p.Login(delegate)
	get := func(path string) paneltest.Response {
		t.Helper()
		return p.Do(paneltest.Request{Method: http.MethodGet, Path: path, Cookie: c})
	}

	// Lists: SQL-filtered by the permission's own nodes.
	if res := get("/api/application/servers"); res.Status != http.StatusOK || !slices.Equal(idsOf(t, res, "id"), []string{srvA}) {
		t.Fatalf("admin servers: %d %s", res.Status, res.Body)
	}
	if res := get("/api/application/servers?node_id=" + nodeB); res.Status != http.StatusOK || len(idsOf(t, res, "id")) != 0 {
		t.Fatalf("admin servers on node B: %d %s", res.Status, res.Body)
	}
	if res := get("/api/application/nodes"); res.Status != http.StatusOK || !slices.Equal(idsOf(t, res, "id"), []string{nodeB}) {
		t.Fatalf("nodes: %d %s", res.Status, res.Body)
	}
	if res := get("/api/application/backups"); res.Status != http.StatusOK {
		t.Fatalf("admin backups: %d %s", res.Status, res.Body)
	}
	rootAll := p.Do(paneltest.Request{Method: http.MethodGet, Path: "/api/application/servers", Cookie: rootCookie})
	if want := []string{srvA, srvB}; !slices.Equal(idsOf(t, rootAll, "id"), sorted(want)) {
		t.Fatalf("root servers: %s", rootAll.Body)
	}

	// Single resources: own node allowed, other node 404, nowhere 403.
	for _, tc := range []struct {
		name, method, path string
		body               any
		status             int
	}{
		{"server on A", http.MethodGet, "/api/application/servers/" + srvA, nil, 200},
		{"server on B (nodes.manage on B grants no server read)", http.MethodGet, "/api/application/servers/" + srvB, nil, 404},
		{"suspend on B", http.MethodPost, "/api/application/servers/" + srvB + "/suspension", map[string]any{"suspended": true}, 404},
		{"suspend on A", http.MethodPost, "/api/application/servers/" + srvA + "/suspension", map[string]any{"suspended": false}, 200},
		{"reinstall (held nowhere)", http.MethodPost, "/api/application/servers/" + srvA + "/reinstall", nil, 403},
		{"node B", http.MethodGet, "/api/application/nodes/" + nodeB, nil, 200},
		{"node A", http.MethodGet, "/api/application/nodes/" + nodeA, nil, 404},
		{"node A allocations", http.MethodGet, "/api/application/nodes/" + nodeA + "/allocations", nil, 404},
		{"node B allocations", http.MethodGet, "/api/application/nodes/" + nodeB + "/allocations", nil, 200},
		{"node A settings", http.MethodPatch, "/api/application/nodes/" + nodeA, map[string]any{"disk_overallocation_percent": nil, "memory_overallocation_percent": nil, "reserved_shared_cores": nil, "memory_reserve_mib": nil}, 404},
		{"create node (unrestricted only)", http.MethodPost, "/api/application/nodes", map[string]any{"name": "n", "public_url": "https://n.example.test"}, 403},
		{"enrollment token (unrestricted only)", http.MethodPost, "/api/application/nodes/" + nodeB + "/enrollment-token", nil, 403},
		{"databases on A", http.MethodGet, "/api/application/servers/" + srvA + "/databases", nil, 200},
		{"databases on B", http.MethodGet, "/api/application/servers/" + srvB + "/databases", nil, 404},
		{"tombstones of A", http.MethodGet, "/api/application/nodes/" + nodeA + "/server-tombstones", nil, 200},
		{"tombstones of B", http.MethodGet, "/api/application/nodes/" + nodeB + "/server-tombstones", nil, 404},
		{"backup targets (node-independent)", http.MethodGet, "/api/application/backup-targets", nil, 403},
		{"recovery status (instance-wide)", http.MethodGet, "/api/application/recovery", nil, 403},
	} {
		res := p.Do(paneltest.Request{Method: tc.method, Path: tc.path, Cookie: c, Body: tc.body})
		if res.Status == http.StatusNotFound && strings.Contains(string(res.Body), "No such API route") {
			t.Fatalf("%s: %s %s is no route", tc.name, tc.method, tc.path)
		}
		if res.Status != tc.status {
			t.Errorf("%s: %d %s, want %d", tc.name, res.Status, res.Body, tc.status)
		}
	}
}

func sorted(s []string) []string {
	out := slices.Clone(s)
	slices.Sort(out)
	return out
}

// SPEC-0010 D27, AC-12/AC-17 (TASK-0092 review L4): an application key
// with admin.servers.read from a creator who holds that key on node A only
// sees only node A: the admin server list holds the node-A server, the
// node-B server is 404, the node-A server 200.
// AC: SPEC-0010 AC-12
// AC: SPEC-0010 AC-17
func TestAttackApplicationKeyKeepsCreatorNodeScope(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	ctx := context.Background()
	root := p.CreateUser("root", true)
	rootSubj := authz.Subject{UserID: root.ID, RootAdmin: true}
	rootCookie := p.Login(root)
	da := p.EnrollNode("node-a")
	da.MustHello(t)
	db := p.EnrollNode("node-b")
	db.MustHello(t)
	srvA, _ := p.CreateServer(rootCookie, da.NodeID, root.ID)
	srvB, _ := p.CreateServer(rootCookie, db.NodeID, root.ID)
	onA, err := p.App.Roles.Create(ctx, rootSubj, authz.RoleInput{Name: ptr("A read"), Permissions: &[]string{"admin.servers.read"},
		Nodes: &authz.NodeScope{NodeIDs: []string{da.NodeID}}})
	if err != nil {
		t.Fatal(err)
	}
	keys, err := p.App.Roles.Create(ctx, rootSubj, authz.RoleInput{Name: ptr("Keys"), Permissions: &[]string{"admin.api_keys.manage"}})
	if err != nil {
		t.Fatal(err)
	}
	creator := p.CreateUser("keycreator", false)
	if _, err := p.App.Roles.AssignRoles(ctx, rootSubj, creator.ID, []string{onA.ID, keys.ID}); err != nil {
		t.Fatal(err)
	}
	res := p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/application/api-keys", Cookie: p.SudoLogin(creator),
		Body: map[string]any{"description": "node a reader", "scopes": []string{"admin.servers.read"}}})
	var key struct {
		Key string `json:"key"`
	}
	res.JSON(t, &key)
	if res.Status != http.StatusCreated || key.Key == "" {
		t.Fatalf("create key: %d %s", res.Status, res.Body)
	}
	bearer := map[string]string{"Authorization": "Bearer " + key.Key}
	get := func(path string) paneltest.Response {
		t.Helper()
		return p.Do(paneltest.Request{Method: http.MethodGet, Path: path, Headers: bearer})
	}
	if res := get("/api/application/servers"); res.Status != http.StatusOK || !slices.Equal(idsOf(t, res, "id"), []string{srvA}) {
		t.Fatalf("key list: %d %s", res.Status, res.Body)
	}
	if res := get("/api/application/servers/" + srvB); res.Status != http.StatusNotFound {
		t.Fatalf("key on the node-B server: %d %s", res.Status, res.Body)
	}
	if res := get("/api/application/servers/" + srvA); res.Status != http.StatusOK {
		t.Fatalf("key on the node-A server: %d %s", res.Status, res.Body)
	}
}
