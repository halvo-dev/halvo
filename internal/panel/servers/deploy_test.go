package servers_test

import (
	"context"
	"net/http"
	"slices"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/servers"
	"github.com/halvo/halvo/internal/shared/ids"
)

// dw is the auto-deployment world (SPEC-0014 D21, D65; TASK-0136): a root
// admin and tagged nodes of different memory sizes.
type dw struct {
	t     *testing.T
	p     *paneltest.Panel
	root  paneltest.User
	admin string
	nodes map[string]*paneltest.Daemon
}

func newDW(t *testing.T) *dw {
	t.Helper()
	p := paneltest.New(t, paneltest.Options{})
	root := p.CreateUser("root", true)
	return &dw{t: t, p: p, root: root, admin: p.Login(root), nodes: map[string]*paneltest.Daemon{}}
}

// node enrolls an online node with memMiB RAM, the tags and one allocation
// per port on 192.0.2.<octet>.
func (w *dw) node(name string, memMiB uint64, tags []string, ip string, ports ...string) *paneltest.Daemon {
	w.t.Helper()
	d := w.p.EnrollNode(name)
	d.SystemInfo = system(memMiB, 4, 1)
	w.nodes[name] = d
	if res := w.p.Do(paneltest.Request{Method: http.MethodPatch, Path: "/api/application/nodes/" + d.NodeID, Cookie: w.admin,
		Body: tagBody(map[string]any{"tags": tags})}); res.Status != http.StatusOK {
		w.t.Fatalf("tags of %s: %d %s", name, res.Status, res.Body)
	}
	if len(ports) > 0 {
		if res := w.p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/application/nodes/" + d.NodeID + "/allocations", Cookie: w.admin,
			Body: map[string]any{"ip": ip, "ports": ports, "alias": nil}}); res.Status != http.StatusCreated {
			w.t.Fatalf("allocations of %s: %d %s", name, res.Status, res.Body)
		}
	}
	// Define this test's explicit pool before the first Hello. The default
	// game range must not add candidates to these allocation-exhaustion tests.
	d.MustHello(w.t)
	return d
}

// tagBody adds the required NodeSettingsUpdate members (null keeps them).
func tagBody(body map[string]any) map[string]any {
	full := map[string]any{"disk_overallocation_percent": nil, "memory_overallocation_percent": nil, "reserved_shared_cores": nil, "memory_reserve_mib": nil}
	for k, v := range body {
		full[k] = v
	}
	return full
}

func deployBody(name string, memMiB int, deploy map[string]any) map[string]any {
	return map[string]any{"name": name, "egg": "halvo-test-server", "limits": limits(memMiB, 50, 256), "deploy": deploy}
}

func (w *dw) create(cookie string, body map[string]any) paneltest.Response {
	return w.p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/application/servers", Cookie: cookie, Body: body})
}

type created struct {
	ID     string `json:"id"`
	NodeID string `json:"node_id"`
}

func (w *dw) mustDeploy(cookie, name string, memMiB int, deploy map[string]any) created {
	w.t.Helper()
	res := w.create(cookie, deployBody(name, memMiB, deploy))
	if res.Status != http.StatusCreated {
		w.t.Fatalf("deploy %s: %d %s", name, res.Status, res.Body)
	}
	var c created
	res.JSON(w.t, &c)
	return c
}

type rejections struct {
	Code       string `json:"code"`
	Rejections []struct {
		NodeID string `json:"node_id"`
		Reason string `json:"reason"`
	} `json:"deploy_rejections"`
}

func (w *dw) wantNoNode(res paneltest.Response, want map[string]string) {
	w.t.Helper()
	if res.Status != http.StatusUnprocessableEntity || res.Code() != "no_deployable_node" {
		w.t.Fatalf("want 422 no_deployable_node: %d %s", res.Status, res.Body)
	}
	var r rejections
	res.JSON(w.t, &r)
	got := map[string]string{}
	for _, x := range r.Rejections {
		got[x.NodeID] = x.Reason
	}
	if len(got) != len(want) || len(r.Rejections) != len(want) {
		w.t.Fatalf("rejections %v, want %v", got, want)
	}
	for id, reason := range want {
		if got[id] != reason {
			w.t.Fatalf("rejections %v, want %v", got, want)
		}
	}
}

// AC-09 (D20, D21): tags are AND; the candidate with the most free memory
// wins (ties by node ID); the server gets one free allocation of the
// chosen node in the port range; dedicated_ip takes an address no other
// server uses.
// AC: SPEC-0014 AC-09
func TestDeployByTagsAndCapacity(t *testing.T) {
	t.Parallel()
	w := newDW(t)
	small := w.node("small", 4096, []string{"eu", "ssd"}, "192.0.2.1", "25565", "25566")
	big := w.node("big", 16384, []string{"eu", "ssd"}, "192.0.2.2", "25565", "25566", "30000")
	eu := w.node("eu-only", 65536, []string{"eu"}, "192.0.2.3", "25565")

	// AND: eu-only has the most memory but not ssd.
	c := w.mustDeploy(w.admin, "first", 512, map[string]any{"tags": []string{"ssd", "eu"}})
	if c.NodeID != big.NodeID {
		t.Fatalf("deployed to %s, want the bigger tagged node %s", c.NodeID, big.NodeID)
	}
	if c := w.mustDeploy(w.admin, "eu", 512, map[string]any{"tags": []string{"eu"}}); c.NodeID != eu.NodeID {
		t.Fatalf("eu deploy on %s, want %s", c.NodeID, eu.NodeID)
	}
	// The port range limits the allocation (and so the candidates).
	c = w.mustDeploy(w.admin, "ranged", 512, map[string]any{"tags": []string{"ssd"}, "port_range": map[string]int{"start": 29000, "end": 31000}})
	if c.NodeID != big.NodeID || w.primaryPort(c.ID) != 30000 {
		t.Fatalf("ranged deploy on %s port %d", c.NodeID, w.primaryPort(c.ID))
	}
	// big has 16384 − reserve and two servers; fill it so small wins.
	if res := w.create(w.admin, map[string]any{"name": "filler", "node_id": big.NodeID, "egg": "halvo-test-server",
		"limits": limits(13000, 50, 256)}); res.Status != http.StatusCreated {
		t.Fatalf("filler: %d %s", res.Status, res.Body)
	}
	if c := w.mustDeploy(w.admin, "second", 512, map[string]any{"tags": []string{"eu", "ssd"}}); c.NodeID != small.NodeID {
		t.Fatalf("deployed to %s, want %s with more free memory", c.NodeID, small.NodeID)
	}
	// dedicated_ip: small's address is used by "second" now; big's is used
	// too, so nothing is left.
	w.wantNoNode(w.create(w.admin, deployBody("dedicated", 512, map[string]any{"tags": []string{"ssd"}, "dedicated_ip": true})),
		map[string]string{small.NodeID: "allocation_unavailable", big.NodeID: "allocation_unavailable"})
	// Memory: neither tagged node has room for 8 GiB.
	w.wantNoNode(w.create(w.admin, deployBody("huge", 8192, map[string]any{"tags": []string{"ssd"}})),
		map[string]string{small.NodeID: "node_capacity_exceeded", big.NodeID: "node_capacity_exceeded"})
	// An unknown tag: no candidate at all, an empty list.
	w.wantNoNode(w.create(w.admin, deployBody("none", 512, map[string]any{"tags": []string{"nvme"}})), map[string]string{})
	// An offline node is no candidate.
	if _, err := w.p.Pool.Exec(context.Background(), `UPDATE infra.nodes SET last_seen_at = last_seen_at - interval '1 hour' WHERE id = $1`, eu.NodeID); err != nil {
		t.Fatal(err)
	}
	w.wantNoNode(w.create(w.admin, deployBody("offline", 512, map[string]any{"tags": []string{"eu"}, "port_range": map[string]int{"start": 25565, "end": 25565}})),
		map[string]string{eu.NodeID: "node_offline", small.NodeID: "allocation_unavailable", big.NodeID: "allocation_unavailable"})
}

func (w *dw) primaryPort(serverID string) int {
	w.t.Helper()
	var port int
	if err := w.p.Pool.QueryRow(context.Background(), `SELECT a.port FROM servers.servers s JOIN infra.allocations a ON a.id = s.primary_allocation_id WHERE s.id = $1`, serverID).Scan(&port); err != nil {
		w.t.Fatal(err)
	}
	return port
}

// AC-09 (D65, P-PERM-04): candidates are only the nodes on which the caller
// holds admin.servers.create; the reasons never name another node.
// AC: SPEC-0014 AC-09
func TestDeployCallerScope(t *testing.T) {
	t.Parallel()
	w := newDW(t)
	a := w.node("a", 4096, []string{"eu"}, "192.0.2.1", "25565")
	b := w.node("b", 16384, []string{"eu"}, "192.0.2.2", "25565")
	limited := w.p.CreateUser("limited", false)
	rootSubj := authz.Subject{UserID: w.root.ID, RootAdmin: true}
	name, perms, scope := "node a creator", []string{"admin.servers.create"}, authz.OnNodes(a.NodeID)
	role, err := w.p.App.Roles.Create(context.Background(), rootSubj, authz.RoleInput{Name: &name, Permissions: &perms, Nodes: &scope})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.p.App.Roles.AssignRoles(context.Background(), rootSubj, limited.ID, []string{role.ID}); err != nil {
		t.Fatal(err)
	}
	cookie := w.p.Login(limited)
	// b has more memory, but the caller may only create on a.
	if c := w.mustDeploy(cookie, "scoped", 512, map[string]any{"tags": []string{"eu"}}); c.NodeID != a.NodeID {
		t.Fatalf("deployed to %s, want %s", c.NodeID, a.NodeID)
	}
	// a is full now: only a is named, never b.
	w.wantNoNode(w.create(cookie, deployBody("full", 512, map[string]any{"tags": []string{"eu"}})), map[string]string{a.NodeID: "allocation_unavailable"})
	_ = b
	// An unlimited flag needs admin.servers.unlimited on a candidate.
	body := deployBody("unlimited", 512, map[string]any{"tags": []string{"eu"}})
	body["limits"] = map[string]any{"memory_mib": 512, "cpu_percent": 50, "disk_mib": 256, "unlimited": map[string]bool{"disk": true, "cpu": false}}
	if res := w.create(cookie, body); res.Status != http.StatusForbidden {
		t.Fatalf("unlimited without the permission: %d %s", res.Status, res.Body)
	}
	// Without admin.servers.create anywhere: 403.
	nobody := w.p.Login(w.p.CreateUser("nobody", false))
	if res := w.create(nobody, deployBody("x", 512, map[string]any{"tags": []string{"eu"}})); res.Status != http.StatusForbidden {
		t.Fatalf("no permission: %d %s", res.Status, res.Body)
	}
}

// AC-09 (D65): node_id and deploy are exclusive and one is required;
// deploy with from_backup_id is 422 at /deploy, with allocations at
// /allocations; bad deploy members are field errors.
// AC: SPEC-0014 AC-09
func TestDeployExclusivity(t *testing.T) {
	t.Parallel()
	w := newDW(t)
	a := w.node("a", 4096, []string{"eu"}, "192.0.2.1", "25565")
	pointer := func(res paneltest.Response) string {
		t.Helper()
		var p struct {
			Errors []struct {
				Pointer string `json:"pointer"`
			} `json:"errors"`
		}
		res.JSON(t, &p)
		if res.Status != http.StatusUnprocessableEntity || len(p.Errors) == 0 {
			t.Fatalf("want 422: %d %s", res.Status, res.Body)
		}
		return p.Errors[0].Pointer
	}
	both := deployBody("both", 512, map[string]any{"tags": []string{"eu"}})
	both["node_id"] = a.NodeID
	neither := deployBody("neither", 512, nil)
	delete(neither, "deploy")
	backup := deployBody("backup", 512, map[string]any{"tags": []string{"eu"}})
	backup["from_backup_id"] = ids.New(ids.Backup)
	allocs := deployBody("allocs", 512, map[string]any{"tags": []string{"eu"}})
	allocs["allocations"] = auto(nil, nil, nil, false, 1)
	for _, c := range []struct {
		name string
		body map[string]any
		want []string
	}{
		{"both", both, []string{"/deploy"}},
		{"neither", neither, []string{"/node_id"}},
		{"backup", backup, []string{"/deploy"}},
		{"allocations", allocs, []string{"/allocations"}},
		{"bad tag", deployBody("t", 512, map[string]any{"tags": []string{"EU"}}), []string{"/deploy/tags/0"}},
		{"duplicate tags", deployBody("t", 512, map[string]any{"tags": []string{"eu", "eu"}}), []string{"/deploy/tags"}},
		{"nine tags", deployBody("t", 512, map[string]any{"tags": []string{"a", "b", "c", "d", "e", "f", "g", "h", "i"}}), []string{"/deploy/tags"}},
		{"range", deployBody("t", 512, map[string]any{"tags": []string{}, "port_range": map[string]int{"start": 30000, "end": 29000}}), []string{"/deploy/port_range"}},
		{"unknown member", deployBody("t", 512, map[string]any{"tags": []string{}, "location": "x"}), []string{"/deploy/location"}},
	} {
		if got := pointer(w.create(w.admin, c.body)); !slices.Contains(c.want, got) {
			t.Errorf("%s: pointer %q, want %v", c.name, got, c.want)
		}
	}
	var n int
	if err := w.p.Pool.QueryRow(context.Background(), `SELECT count(*) FROM servers.servers`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("a refused create left %d servers (%v)", n, err)
	}
}

// AC-09, S-11: concurrent auto-deploys never take the same allocation or
// overcommit a node: two nodes with one allocation each and room for one
// server each, four concurrent deploys, exactly two succeed on distinct
// nodes and allocations and the others are no_deployable_node.
// AC: SPEC-0014 AC-09
func TestDeployRace(t *testing.T) {
	t.Parallel()
	w := newDW(t)
	// 2048 MiB RAM with the 1024 MiB reserve leaves 1024 MiB: one 768 MiB
	// server fits, two do not.
	a := w.node("a", 2048, []string{"eu"}, "192.0.2.1", "25565", "25566")
	b := w.node("b", 2048, []string{"eu"}, "192.0.2.2", "25565")
	const n = 4
	results := make([]paneltest.Response, n)
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			results[i] = w.create(w.admin, deployBody("race", 768, map[string]any{"tags": []string{"eu"}}))
		}()
	}
	close(start)
	wg.Wait()
	nodes := map[string]int{}
	ok := 0
	for _, res := range results {
		switch {
		case res.Status == http.StatusCreated:
			ok++
			var c created
			res.JSON(t, &c)
			nodes[c.NodeID]++
		case res.Status == http.StatusUnprocessableEntity && res.Code() == "no_deployable_node":
		default:
			t.Fatalf("unexpected answer: %d %s", res.Status, res.Body)
		}
	}
	if ok != 2 || nodes[a.NodeID] != 1 || nodes[b.NodeID] != 1 {
		t.Fatalf("%d created, per node %v", ok, nodes)
	}
	var allocs []string
	if err := w.p.Pool.QueryRow(context.Background(), `SELECT coalesce(array_agg(primary_allocation_id ORDER BY id), '{}') FROM servers.servers`).Scan(&allocs); err != nil {
		t.Fatal(err)
	}
	if len(allocs) != 2 || allocs[0] == allocs[1] {
		t.Fatalf("primary allocations %v", allocs)
	}
	var over int
	if err := w.p.Pool.QueryRow(context.Background(), `SELECT count(*) FROM (SELECT node_id FROM servers.servers GROUP BY node_id HAVING sum(memory_mib) > 1024) x`).Scan(&over); err != nil || over != 0 {
		t.Fatalf("overcommitted nodes %d (%v)", over, err)
	}
}

// AC-09 with SPEC-0014 D70: a node in maintenance mode gets no new server
// from auto-deployment; it is neither a candidate nor a rejection.
func TestDeploySkipsMaintenanceNodes(t *testing.T) {
	t.Parallel()
	w := newDW(t)
	small := w.node("small", 4096, []string{"eu"}, "192.0.2.1", "25565")
	big := w.node("big", 16384, []string{"eu"}, "192.0.2.2", "25565")
	maintenance := func(nodeID string, on bool) {
		t.Helper()
		if _, err := w.p.Pool.Exec(context.Background(), `UPDATE infra.nodes SET maintenance_mode = $2 WHERE id = $1`, nodeID, on); err != nil {
			t.Fatal(err)
		}
	}
	maintenance(big.NodeID, true)
	if c := w.mustDeploy(w.admin, "one", 512, map[string]any{"tags": []string{"eu"}}); c.NodeID != small.NodeID {
		t.Fatalf("deployed to %s, want %s (big is in maintenance)", c.NodeID, small.NodeID)
	}
	maintenance(small.NodeID, true)
	w.wantNoNode(w.create(w.admin, deployBody("two", 512, map[string]any{"tags": []string{"eu"}})), map[string]string{})
	maintenance(big.NodeID, false)
	if c := w.mustDeploy(w.admin, "three", 512, map[string]any{"tags": []string{"eu"}}); c.NodeID != big.NodeID {
		t.Fatalf("deployed to %s, want %s after maintenance", c.NodeID, big.NodeID)
	}
}

// Re-check N1 (SPEC-0014 D70, S-11): the maintenance mode is decided under
// the node locks: a toggle that commits after the candidates were read and
// before they are locked keeps the node out of the placement.
func TestDeployMaintenanceToggleBeforeTheLocks(t *testing.T) {
	t.Parallel()
	w := newDW(t)
	small := w.node("small", 4096, []string{"eu"}, "192.0.2.1", "25565")
	big := w.node("big", 16384, []string{"eu"}, "192.0.2.2", "25565")
	var once atomic.Bool
	w.p.App.Servers.Hooks.Set(func(ctx context.Context, point string) {
		if point != servers.HookDeployCandidates || !once.CompareAndSwap(false, true) {
			return
		}
		// A committed toggle on another connection (updateNodeSettings holds
		// the node row lock for it, which the deploy has not taken yet).
		if _, err := w.p.Pool.Exec(context.Background(), `UPDATE infra.nodes SET maintenance_mode = true WHERE id = $1`, big.NodeID); err != nil {
			t.Error(err)
		}
	})
	if c := w.mustDeploy(w.admin, "toggled", 512, map[string]any{"tags": []string{"eu"}}); c.NodeID != small.NodeID {
		t.Fatalf("deployed to %s, want %s: the maintenance toggle before the locks was not seen", c.NodeID, small.NodeID)
	}
	if !once.Load() {
		t.Fatal("the hook did not run")
	}
}
