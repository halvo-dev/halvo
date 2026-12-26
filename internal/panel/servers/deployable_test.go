package servers_test

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/paneltest"
)

// patchNode changes settings of a node.
func (w *dw) patchNode(d *paneltest.Daemon, fields map[string]any) {
	w.t.Helper()
	if res := w.p.Do(paneltest.Request{Method: http.MethodPatch, Path: "/api/application/nodes/" + d.NodeID, Cookie: w.admin, Body: tagBody(fields)}); res.Status != http.StatusOK {
		w.t.Fatalf("node settings %v: %d %s", fields, res.Status, res.Body)
	}
}

// deployable returns the node IDs of one page of listDeployableNodes.
func (w *dw) deployable(cookie, query string) (list []string, next string) {
	w.t.Helper()
	res := w.p.Do(paneltest.Request{Method: http.MethodGet, Path: "/api/application/nodes/deployable?" + query, Cookie: cookie})
	if res.Status != http.StatusOK {
		w.t.Fatalf("deployable %s: %d %s", query, res.Status, res.Body)
	}
	var page struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
		NextCursor *string `json:"next_cursor"`
	}
	res.JSON(w.t, &page)
	for _, n := range page.Data {
		list = append(list, n.ID)
	}
	if page.NextCursor != nil {
		next = *page.NextCursor
	}
	return list, next
}

// reportDisk stores a usage report with the disk capacity of a node.
func (w *dw) reportDisk(d *paneltest.Daemon, capacity int64) {
	w.t.Helper()
	if _, err := w.p.Pool.Exec(w.t.Context(), `INSERT INTO infra.node_usage (node_id, sampled_at, received_at, cpu_pressure_avg10, cpu_pressure_avg60,
memory_available_bytes, data_capacity_bytes, data_free_bytes, data_committed_bytes, reserve_monitor_tripped)
VALUES ($1, $2, $2, 0, 0, 1, $3, $3, 0, false)`, d.NodeID, w.p.Clock.Now(), capacity); err != nil {
		w.t.Fatal(err)
	}
}

func (w *dw) wantDeployable(what, query string, nodes ...*paneltest.Daemon) {
	w.t.Helper()
	want := []string{}
	for _, d := range nodes {
		want = append(want, d.NodeID)
	}
	slices.Sort(want)
	if got, _ := w.deployable(w.admin, query); !slices.Equal(got, want) && len(got)+len(want) > 0 {
		w.t.Errorf("%s (%s): %v, want %v", what, query, got, want)
	}
}

// TASK-0536 AC-01: automatic placement passes over a node that is not
// public; an explicit node_id still works.
func TestDeploySkipsNonPublicNodes(t *testing.T) {
	t.Parallel()
	w := newDW(t)
	small := w.node("small", 4096, []string{"eu"}, "192.0.2.1", "25565-25569")
	big := w.node("big", 16384, []string{"eu"}, "192.0.2.2", "25565-25569")
	eu := map[string]any{"tags": []string{"eu"}}
	w.patchNode(big, map[string]any{"public": false})
	if c := w.mustDeploy(w.admin, "one", 512, eu); c.NodeID != small.NodeID {
		t.Fatalf("deployed to %s, want the public node %s", c.NodeID, small.NodeID)
	}
	w.wantDeployable("one public node", "tags=eu", small)
	w.patchNode(small, map[string]any{"public": false})
	w.wantNoNode(w.create(w.admin, deployBody("two", 512, eu)), map[string]string{})
	w.wantDeployable("no public node", "tags=eu")
	explicit := map[string]any{"name": "explicit", "egg": "halvo-test-server", "limits": limits(512, 50, 256), "node_id": big.NodeID}
	if res := w.create(w.admin, explicit); res.Status != http.StatusCreated {
		t.Fatalf("explicit node_id: %d %s", res.Status, res.Body)
	}
}

// TASK-0536 AC-01: placement keeps the CPU limits of a node within its
// capacity × (1 + overallocation). Zero capacity is the CPU the node
// reports; dedicated cores count in full and an unlimited server does not.
func TestDeployCPUCapacity(t *testing.T) {
	t.Parallel()
	w := newDW(t)
	node := w.node("cpu", 65536, []string{"eu"}, "192.0.2.1", "25565-25599") // 4 cores
	n := 0
	deploy := func(what string, cpu int, extra map[string]any, ok bool) {
		t.Helper()
		n++
		body := deployBody(fmt.Sprintf("cpu-%d", n), 128, map[string]any{"tags": []string{"eu"}})
		body["limits"] = limits(128, cpu, 256)
		for k, v := range extra {
			body[k] = v
		}
		res := w.create(w.admin, body)
		if !ok {
			w.wantNoNode(res, map[string]string{node.NodeID: "node_capacity_exceeded"})
		} else if res.Status != http.StatusCreated {
			t.Fatalf("%s: %d %s", what, res.Status, res.Body)
		}
	}
	deploy("no capacity", 300, nil, true)
	deploy("no capacity, above the reported CPU", 200, nil, true)
	w.patchNode(node, map[string]any{"cpu_overallocation_percent": 50})
	deploy("an overallocation alone sets no limit", 200, nil, true) // 700
	w.patchNode(node, map[string]any{"cpu_capacity_percent": 400})
	deploy("capacity below the use", 10, nil, false)
	w.patchNode(node, map[string]any{"cpu_capacity_percent": 500})
	deploy("above the capacity with its overallocation", 60, nil, false)
	deploy("exactly it", 50, nil, true) // 750
	w.patchNode(node, map[string]any{"cpu_capacity_percent": 750, "cpu_overallocation_percent": 0})
	deploy("full at the configured capacity", 10, nil, false)
	w.patchNode(node, map[string]any{"cpu_capacity_percent": 850})
	unlimited := map[string]any{"limits": map[string]any{"memory_mib": 128, "cpu_percent": 100, "disk_mib": 256, "unlimited": map[string]bool{"cpu": true, "disk": false}}}
	deploy("unlimited CPU has no limit to count", 0, unlimited, true)
	deploy("the rest", 100, nil, true)
	deploy("full", 10, nil, false)
	w.patchNode(node, map[string]any{"cpu_capacity_percent": 0})
	deploy("the limit is gone", 400, nil, true)
}

// TASK-0536 AC-01: automatic placement reserves dedicated cores, which it
// refused with an internal error before, and each takes its whole CPU.
func TestDeployCPUCapacityWithDedicatedCores(t *testing.T) {
	t.Parallel()
	w := newDW(t)
	node := w.node("cpu", 65536, []string{"eu"}, "192.0.2.1", "25565-25599") // 4 cores
	w.patchNode(node, map[string]any{"cpu_capacity_percent": 300})
	body := func(name string, cpu int, dedicated any) map[string]any {
		b := deployBody(name, 128, map[string]any{"tags": []string{"eu"}})
		b["limits"] = limits(128, cpu, 256)
		if dedicated != nil {
			b["cpu"] = map[string]any{"mode": "dedicated", "dedicated_cores": dedicated}
		}
		return b
	}
	if res := w.create(w.admin, body("two-cores", 200, 2)); res.Status != http.StatusCreated {
		t.Fatalf("two dedicated cores: %d %s", res.Status, res.Body)
	}
	w.wantDeployable("one core left", "cpu_percent=100", node)
	w.wantDeployable("more than one core", "cpu_percent=101")
	w.wantNoNode(w.create(w.admin, body("shared", 110, nil)), map[string]string{node.NodeID: "node_capacity_exceeded"})
	if res := w.create(w.admin, body("one-core", 100, 1)); res.Status != http.StatusCreated {
		t.Fatalf("the last dedicated core: %d %s", res.Status, res.Body)
	}
	w.wantNoNode(w.create(w.admin, body("full", 10, nil)), map[string]string{node.NodeID: "node_capacity_exceeded"})
	w.patchNode(node, map[string]any{"cpu_capacity_percent": 25600})
	w.wantNoNode(w.create(w.admin, body("too-many-cores", 200, 2)), map[string]string{node.NodeID: "cpu_cores_unavailable"})
}

// TASK-0536 AC-02: listDeployableNodes and the create agree on every node,
// while servers fill nodes that run out of memory, disk or CPU first.
func TestDeployableNodesAgreeWithCreate(t *testing.T) {
	t.Parallel()
	w := newDW(t)
	for i, n := range []struct {
		name   string
		memMiB uint64
		fields map[string]any
	}{
		{"memory", 4096, nil},
		{"cpu", 65536, map[string]any{"cpu_capacity_percent": 150}},
		{"overcommitted", 65536, map[string]any{"cpu_capacity_percent": 100, "cpu_overallocation_percent": 100}},
		{"overmemory", 4096, map[string]any{"memory_overallocation_percent": 50}},
		{"disk", 65536, map[string]any{"disk_overallocation_percent": 10}},
		{"reserved", 65536, map[string]any{"reserved_shared_cores": 1}},
		{"private", 65536, map[string]any{"public": false}},
		{"maintenance", 65536, map[string]any{"maintenance_mode": true}},
	} {
		d := w.node(n.name, n.memMiB, []string{n.name}, fmt.Sprintf("192.0.2.%d", i+1), "25565-25599")
		if n.fields != nil {
			w.patchNode(d, n.fields)
		}
		if n.name == "disk" {
			w.reportDisk(d, 8<<30)
		}
	}
	yes, no := map[string]int{}, map[string]int{}
	for round, r := range []struct{ mem, cpu, disk int }{
		{512, 50, 256}, {1024, 60, 512}, {2048, 100, 256}, {256, 40, 256}, {1024, 10, 256}, {512, 10, 1048576}, {128, 10, 256}, {65536, 10, 256}, {128, 10, 6144}, {128, 10, 2048},
	} {
		for name, d := range w.nodes {
			list, _ := w.deployable(w.admin, fmt.Sprintf("tags=%s&memory_mib=%d&cpu_percent=%d&disk_mib=%d", name, r.mem, r.cpu, r.disk))
			body := deployBody(fmt.Sprintf("%s-%d", name, round), r.mem, map[string]any{"tags": []string{name}})
			body["limits"] = limits(r.mem, r.cpu, r.disk)
			res := w.create(w.admin, body)
			created := res.Status == http.StatusCreated
			if !created && res.Code() != "no_deployable_node" {
				t.Fatalf("%s %+v: %d %s", name, r, res.Status, res.Body)
			}
			if listed := slices.Contains(list, d.NodeID); listed != created {
				t.Errorf("%s %+v: listed %v, created %v (%s)", name, r, listed, created, res.Body)
			}
			if created {
				yes[name]++
			} else {
				no[name]++
			}
		}
	}
	for _, name := range []string{"memory", "cpu", "overcommitted", "overmemory", "disk"} {
		if yes[name] == 0 || no[name] == 0 {
			t.Errorf("%s: %d creates and %d refusals; the test needs both", name, yes[name], no[name])
		}
	}
	if yes["private"]+yes["maintenance"] != 0 {
		t.Errorf("created on a skipped node: %v", yes)
	}
}

// TASK-0536 AC-01: a dedicated core counts with every thread it has.
func TestDeployCPUCapacityCountsThreads(t *testing.T) {
	t.Parallel()
	w := newDW(t)
	node := w.node("smt", 65536, []string{"eu"}, "192.0.2.1", "25565-25569")
	node.SystemInfo = system(65536, 2, 2)
	node.MustHello(t)
	w.patchNode(node, map[string]any{"cpu_capacity_percent": 400})
	w.wantDeployable("four threads", "cpu_percent=400", node)
	body := deployBody("core", 128, map[string]any{"tags": []string{"eu"}})
	body["limits"], body["cpu"] = limits(128, 100, 256), dedicated(1)
	wantStatus(t, "one dedicated core", w.create(w.admin, body), http.StatusCreated, "")
	w.wantDeployable("the other core", "cpu_percent=200", node)
	w.wantDeployable("more than the other core", "cpu_percent=201")
	w.patchNode(node, map[string]any{"cpu_capacity_percent": 300})
	w.wantDeployable("the rest of the configured capacity", "cpu_percent=100", node)
	w.wantDeployable("more than the configured capacity", "cpu_percent=101")
}

// TASK-0536 AC-01: a server that leaves its dedicated cores holds them until
// its container restarts and counts once, with the larger value.
func TestDeployCPUCapacityDuringModeChange(t *testing.T) {
	t.Parallel()
	w := newDW(t)
	node := w.node("cpu", 65536, []string{"eu"}, "192.0.2.1", "25565-25569") // 4 cores
	body := deployBody("changing", 128, map[string]any{"tags": []string{"eu"}})
	body["limits"], body["cpu"] = limits(128, 200, 256), dedicated(2)
	res := w.create(w.admin, body)
	wantStatus(t, "two dedicated cores", res, http.StatusCreated, "")
	var c created
	res.JSON(t, &c)
	if _, err := w.p.Pool.Exec(t.Context(), `UPDATE servers.servers SET cpu_mode = 'shared', dedicated_cores = NULL, cpu_percent = 100 WHERE id = $1`, c.ID); err != nil {
		t.Fatal(err)
	}
	w.patchNode(node, map[string]any{"cpu_capacity_percent": 400})
	w.wantDeployable("two of four cores are taken", "cpu_percent=200", node)
	w.wantDeployable("more than the other two", "cpu_percent=201")
}

// TASK-0536 AC-02: automatic placement checks the CPU input and the
// contention of unlimited servers with dedicated cores like a create on a
// named node.
func TestDeployDedicatedRules(t *testing.T) {
	t.Parallel()
	w := newDW(t)
	node := w.node("cpu", 65536, []string{"eu"}, "192.0.2.1", "25565-25569")
	body := func(name string, cpu any) map[string]any {
		b := deployBody(name, 128, map[string]any{"tags": []string{"eu"}})
		b["limits"] = limits(128, 100, 256)
		if cpu != nil {
			b["cpu"] = cpu
		} else {
			b["limits"].(map[string]any)["unlimited"] = map[string]bool{"cpu": true, "disk": false}
		}
		return b
	}
	res := w.create(w.admin, body("no-count", map[string]any{"mode": "dedicated", "dedicated_cores": nil}))
	wantPointer(t, res, "/cpu/dedicated_cores")
	wantStatus(t, "dedicated", w.create(w.admin, body("dedicated", dedicated(1))), http.StatusCreated, "")
	w.wantNoNode(w.create(w.admin, body("unlimited", nil)), map[string]string{node.NodeID: "cpu_cores_unavailable"})
	confirmed := body("unlimited", nil)
	confirmed["confirm_unlimited_cpu_contention"] = true
	wantStatus(t, "confirmed contention", w.create(w.admin, confirmed), http.StatusCreated, "")
	w.patchNode(node, map[string]any{"reserved_shared_cores": 2})
	two := body("two", dedicated(2))
	two["limits"], two["confirm_unlimited_cpu_contention"] = limits(128, 200, 256), true
	w.wantNoNode(w.create(w.admin, two), map[string]string{node.NodeID: "cpu_cores_unavailable"})
}

// TASK-0536 AC-02: filters, bounds, paging and the scope of the caller.
func TestDeployableNodesListing(t *testing.T) {
	t.Parallel()
	w := newDW(t)
	a := w.node("a", 4096, []string{"eu", "ssd"}, "192.0.2.1")
	b := w.node("b", 16384, []string{"eu"}, "192.0.2.2")
	c := w.node("c", 16384, []string{"us"}, "192.0.2.3")
	offline := w.p.EnrollNode("offline")
	w.wantDeployable("no filter", "", a, b, c)
	w.wantDeployable("one tag", "tags=eu", a, b)
	w.wantDeployable("two tags", "tags=eu,ssd", a)
	w.wantDeployable("memory", "memory_mib=8192", b, c)
	w.wantDeployable("memory and tag", "memory_mib=8192&tags=eu", b)
	w.wantDeployable("every core of a node", "cpu_percent=400", a, b, c)
	w.wantDeployable("more than a node has", "cpu_percent=401")
	w.patchNode(a, map[string]any{"cpu_capacity_percent": 300})
	w.wantDeployable("CPU at the capacity", "cpu_percent=300", a, b, c)
	w.wantDeployable("CPU above it", "cpu_percent=301", b, c)
	w.wantDeployable("no CPU", "cpu_percent=0", a, b, c)

	var paged []string
	query := "limit=1"
	for range 5 {
		page, next := w.deployable(w.admin, query)
		paged = append(paged, page...)
		if next == "" {
			break
		}
		query = "limit=1&cursor=" + next
	}
	want := []string{a.NodeID, b.NodeID, c.NodeID}
	slices.Sort(want)
	if !slices.Equal(paged, want) {
		t.Errorf("pages %v, want %v without %s", paged, want, offline.NodeID)
	}

	for _, query := range []string{"memory_mib=0", "memory_mib=1048577", "disk_mib=0", "disk_mib=104857601", "cpu_percent=-1", "cpu_percent=25601", "tags=", "limit=0"} {
		if res := w.p.Do(paneltest.Request{Method: http.MethodGet, Path: "/api/application/nodes/deployable?" + query, Cookie: w.admin}); res.Status != http.StatusUnprocessableEntity {
			t.Errorf("%s: %d %s", query, res.Status, res.Body)
		}
	}

	limited := w.p.CreateUser("limited", false)
	rootSubj := authz.Subject{UserID: w.root.ID, RootAdmin: true}
	name, perms, scope := "node b reader", []string{"admin.nodes.read"}, authz.OnNodes(b.NodeID)
	role, err := w.p.App.Roles.Create(context.Background(), rootSubj, authz.RoleInput{Name: &name, Permissions: &perms, Nodes: &scope})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.p.App.Roles.AssignRoles(context.Background(), rootSubj, limited.ID, []string{role.ID}); err != nil {
		t.Fatal(err)
	}
	if got, _ := w.deployable(w.p.Login(limited), ""); !slices.Equal(got, []string{b.NodeID}) {
		t.Errorf("reader of node b sees %v", got)
	}
	nobody := w.p.Login(w.p.CreateUser("nobody", false))
	if res := w.p.Do(paneltest.Request{Method: http.MethodGet, Path: "/api/application/nodes/deployable", Cookie: nobody}); res.Status != http.StatusForbidden {
		t.Errorf("no permission: %d %s", res.Status, res.Body)
	}

	w.p.Clock.Advance(5 * time.Minute)
	b.MustHello(t)
	w.wantDeployable("only b is online", "", b)
}
