package http_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/halvo/halvo/internal/panel/admin/dashboard"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/eggs/format"
	"github.com/halvo/halvo/internal/panel/paneltest"
)

// createRole creates a role through the API (TASK-0091) and returns its ID;
// nodes nil is unrestricted.
func createRole(t *testing.T, p *paneltest.Panel, cookie, name string, perms, nodes []string) string {
	t.Helper()
	scope := map[string]any{"all": true, "node_ids": []string{}}
	if nodes != nil {
		scope = map[string]any{"all": false, "node_ids": nodes}
	}
	res := p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/application/roles", Cookie: cookie,
		Body: map[string]any{"name": name, "permissions": perms, "nodes": scope}})
	var role struct {
		ID string `json:"id"`
	}
	res.JSON(t, &role)
	if res.Status != http.StatusCreated {
		t.Fatalf("create role %s: %d %s", name, res.Status, res.Body)
	}
	return role.ID
}

// cloneServers inserts n copies of the template server on node (fresh IDs
// and database prefixes; the server fixtures of the dashboard tests).
func cloneServers(t *testing.T, p *paneltest.Panel, template, node string, n int, set string) {
	t.Helper()
	if _, err := p.Pool.Exec(context.Background(), `INSERT INTO servers.servers
		SELECT (jsonb_populate_record(NULL::servers.servers, to_jsonb(s) || jsonb_build_object(
			'id', 'srv_' || lpad(to_hex(g) || substr(md5(random()::text), 1, 10), 26, '0'),
			'db_prefix', databases.new_prefix(), 'node_id', $2::text, 'primary_allocation_id', NULL))).*
		FROM servers.servers s, generate_series(1, $3) g WHERE s.id = $1`, template, node, n); err != nil {
		t.Fatal(err)
	}
	if set != "" {
		if _, err := p.Pool.Exec(context.Background(), `UPDATE servers.servers SET `+set+` WHERE node_id = $1 AND id <> $2`, node, template); err != nil {
			t.Fatal(err)
		}
	}
}

type adminDashboard map[string]json.RawMessage

func (d adminDashboard) keys() []string {
	var out []string
	for k := range d {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}

type serverCounts struct {
	Total, Running, Starting, Stopping, Offline, Unknown, Installing, Suspended int64
}

// SPEC-0010 AC-10 (D31) and AC-04 (dashboard): widgets only for their
// permission, node-scoped counts in SQL, absent never zeroed; onboarding
// states; 403 without any admin grant; the client dashboard counts only
// the caller's own visible servers.
// AC: SPEC-0010 AC-04
// AC: SPEC-0010 AC-10
func TestDashboardVisibility(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{Statfs: okStatfs})
	ctx := context.Background()
	root := p.CreateUser("root", true)
	cookie := p.Login(root)
	rootSubj := authz.Subject{UserID: root.ID, RootAdmin: true}
	get := func(c string) (int, adminDashboard) {
		t.Helper()
		res := p.Do(paneltest.Request{Method: http.MethodGet, Path: "/api/application/dashboard", Cookie: c})
		var d adminDashboard
		if res.Status == http.StatusOK {
			res.JSON(t, &d)
		}
		return res.Status, d
	}
	// A fresh instance: every onboarding hint applies.
	status, d := get(cookie)
	if status != http.StatusOK || string(d["onboarding_nodes"]) != "true" || string(d["onboarding_eggs"]) != "true" ||
		string(d["onboarding_backup_target"]) != "true" || string(d["onboarding_mail"]) != "true" {
		t.Fatalf("fresh: %d %v", status, d)
	}

	dA := p.EnrollNode("dash-a")
	dA.MustHello(t)
	nodeB, _ := p.CreateNode("dash-b")
	p.CreateEgg(root, format.TestServer())
	owner := p.CreateUser("owner", false)
	mine, _ := p.CreateServer(cookie, dA.NodeID, owner.ID)
	cloneServers(t, p, mine, dA.NodeID, 4, "runtime_state = 'running', provisioning = 'ready', install_state = 'succeeded'")
	cloneServers(t, p, mine, nodeB, 7, "suspended_at = now()")

	status, d = get(cookie)
	var all serverCounts
	_ = json.Unmarshal(d["servers"], &all)
	var nodes struct{ Online, Total int64 }
	_ = json.Unmarshal(d["nodes"], &nodes)
	if status != http.StatusOK || all.Total != 12 || all.Running != 4 || all.Suspended != 7 || all.Installing+all.Unknown+all.Offline != 1 ||
		nodes.Total != 2 || nodes.Online != 1 || string(d["onboarding_nodes"]) != "false" || string(d["onboarding_eggs"]) != "false" {
		t.Fatalf("root: %v", d)
	}
	for _, k := range []string{"panel_version", "help_links", "users", "admins_without_mfa", "health"} {
		if _, ok := d[k]; !ok {
			t.Errorf("root misses %s", k)
		}
	}
	var links []struct {
		LabelKey string `json:"label_key"`
		URL      string `json:"url"`
	}
	_ = json.Unmarshal(d["help_links"], &links)
	for _, l := range links {
		if !strings.HasPrefix(l.LabelKey, "dashboard.help.") || !strings.HasPrefix(l.URL, "https://") {
			t.Errorf("help link %+v", l)
		}
	}

	// AC-10: only admin.servers.read on node A.
	scoped := p.CreateUser("scoped", false)
	role := createRole(t, p, cookie, "node A readers", []string{"admin.servers.read"}, []string{dA.NodeID})
	if _, err := p.App.Roles.AssignRoles(ctx, rootSubj, scoped.ID, []string{role}); err != nil {
		t.Fatal(err)
	}
	status, d = get(p.Login(scoped))
	var a serverCounts
	_ = json.Unmarshal(d["servers"], &a)
	if status != http.StatusOK || !slices.Equal(d.keys(), []string{"help_links", "panel_version", "servers"}) || a.Total != 5 || a.Running != 4 || a.Suspended != 0 {
		t.Fatalf("node-A server reader: %d %v %+v", status, d.keys(), a)
	}
	// Node-restricted node reader: node counts of its nodes only; the
	// node-independent widgets need their permission unrestricted.
	nodeReader := p.CreateUser("node-reader", false)
	role = createRole(t, p, cookie, "node B", []string{"admin.nodes.manage"}, []string{nodeB})
	if _, err := p.App.Roles.AssignRoles(ctx, rootSubj, nodeReader.ID, []string{role}); err != nil {
		t.Fatal(err)
	}
	status, d = get(p.Login(nodeReader))
	_ = json.Unmarshal(d["nodes"], &nodes)
	if status != http.StatusOK || !slices.Equal(d.keys(), []string{"help_links", "nodes", "panel_version"}) || nodes.Total != 1 || nodes.Online != 0 {
		t.Fatalf("node-B reader: %d %v %+v", status, d.keys(), nodes)
	}
	// Unrestricted users/health/settings readers see their widgets only.
	reader := p.CreateUser("reader", false)
	role = createRole(t, p, cookie, "readers", []string{"admin.users.read", "admin.health.read", "admin.settings.read"}, nil)
	if _, err := p.App.Roles.AssignRoles(ctx, rootSubj, reader.ID, []string{role}); err != nil {
		t.Fatal(err)
	}
	status, d = get(p.Login(reader))
	want := []string{"admins_without_mfa", "health", "help_links", "onboarding_backup_target", "onboarding_mail", "panel_version", "users"}
	if status != http.StatusOK || !slices.Equal(d.keys(), want) {
		t.Fatalf("readers: %d %v", status, d.keys())
	}
	// No admin grant at all: 403; the client dashboard instead.
	if status, _ := get(p.Login(owner)); status != http.StatusForbidden {
		t.Fatalf("owner on the admin dashboard: %d", status)
	}
	client := func(c string) serverCounts {
		t.Helper()
		res := p.Do(paneltest.Request{Method: http.MethodGet, Path: "/api/client/dashboard", Cookie: c})
		var body struct {
			Servers serverCounts `json:"servers"`
		}
		res.JSON(t, &body)
		if res.Status != http.StatusOK {
			t.Fatalf("client dashboard: %d %s", res.Status, res.Body)
		}
		return body.Servers
	}
	if c := client(p.Login(owner)); c.Total != 12 || c.Suspended != 7 {
		t.Fatalf("owner: %+v", c)
	}
	// Admin rights add nothing to the client dashboard.
	if c := client(cookie); c.Total != 0 {
		t.Fatalf("root's own servers: %+v", c)
	}
	if c := client(p.Login(scoped)); c.Total != 0 {
		t.Fatalf("scoped admin's own servers: %+v", c)
	}
}

// SPEC-0010 AC-04, D24, D50: the dashboard's server and node counts use
// indexes at 10 000 servers (EXPLAIN without a sequential scan of
// servers.servers); the measured time is logged for the PR, never
// asserted (AGENTS.md §8).
// AC: SPEC-0010 AC-04
func TestDashboardIndexUseAt10000Servers(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{Statfs: okStatfs})
	ctx := context.Background()
	root := p.CreateUser("root", true)
	cookie := p.Login(root)
	d := p.EnrollNode("big-0")
	d.MustHello(t)
	p.CreateEgg(root, format.TestServer())
	tmpl, _ := p.CreateServer(cookie, d.NodeID, "")
	nodes := []string{d.NodeID}
	for i := 1; i < 20; i++ {
		n, _ := p.CreateNode(fmt.Sprintf("big-%d", i))
		nodes = append(nodes, n)
	}
	for _, n := range nodes {
		cloneServers(t, p, tmpl, n, 500, "")
	}
	if _, err := p.Pool.Exec(ctx, `VACUUM ANALYZE servers.servers`); err != nil {
		t.Fatal(err)
	}
	var count int
	if err := p.Pool.QueryRow(ctx, `SELECT count(*) FROM servers.servers`).Scan(&count); err != nil || count < 10000 {
		t.Fatalf("%d servers %v", count, err)
	}
	explain := func(query string, args ...any) string {
		t.Helper()
		var plan []byte
		if err := p.Pool.QueryRow(ctx, "EXPLAIN (FORMAT JSON) "+query, args...).Scan(&plan); err != nil {
			t.Fatal(err)
		}
		return string(plan)
	}
	for name, sc := range map[string]authz.NodeScope{"all": authz.AllNodes(), "two nodes": authz.OnNodes(nodes[0], nodes[1])} {
		where, args := authz.NodeFilterSQL(sc, "node_id")
		plan := explain(fmt.Sprintf(dashboard.ServerCountsSQL, where), args...)
		if strings.Contains(plan, `"Node Type": "Seq Scan"`) || !strings.Contains(plan, `"Index Name": "servers_dashboard"`) {
			t.Errorf("%s: not an index scan of servers_dashboard:\n%s", name, plan)
		}
		start := time.Now()
		var total int64
		if err := p.Pool.QueryRow(ctx, fmt.Sprintf(`SELECT count(*) FROM (`+dashboard.ServerCountsSQL+`) c`, where), args...).Scan(&total); err != nil {
			t.Fatal(err)
		}
		t.Logf("D50 measurement: server counts (%s) at %d servers took %v", name, count, time.Since(start))
	}
	start := time.Now()
	res := p.Do(paneltest.Request{Method: http.MethodGet, Path: "/api/application/dashboard", Cookie: cookie})
	t.Logf("D50 measurement: GET /api/application/dashboard at %d servers took %v (local test container)", count, time.Since(start))
	if res.Status != http.StatusOK || !strings.Contains(string(res.Body), fmt.Sprintf(`"total":%d`, count)) {
		t.Fatalf("%d %s", res.Status, res.Body)
	}
}
