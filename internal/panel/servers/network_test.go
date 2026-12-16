package servers_test

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"

	genactivity "github.com/halvo/halvo/gen/activity"
	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/activity/activitytest"
	"github.com/halvo/halvo/internal/panel/eggs/format"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/servers"
)

// SPEC-0013 AC-04 (TASK-0123): macvlan pools, network modes and the
// macvlan allocation lifecycle (D1, D3, D25(19), D28, D31(1), D32).

func pool(subnet, gateway, ipRange string) map[string]any {
	return map[string]any{"subnet": subnet, "gateway": gateway, "ip_range": ipRange}
}

// patchNode sends a NodeSettingsUpdate with only the given members set.
func patchNode(p *paneltest.Panel, admin, node string, members map[string]any) paneltest.Response {
	body := map[string]any{"disk_overallocation_percent": nil, "memory_overallocation_percent": nil, "reserved_shared_cores": nil, "memory_reserve_mib": nil}
	for k, v := range members {
		body[k] = v
	}
	return p.Do(paneltest.Request{Method: http.MethodPatch, Path: "/api/application/nodes/" + node, Cookie: admin, Body: body})
}

func setPool(t *testing.T, p *paneltest.Panel, admin, node string, pl any) {
	t.Helper()
	if res := patchNode(p, admin, node, map[string]any{"macvlan": map[string]any{"pool": pl}}); res.Status != http.StatusOK {
		t.Fatalf("set pool: %d %s", res.Status, res.Body)
	}
}

func generation(t *testing.T, p *paneltest.Panel, serverID string) int64 {
	t.Helper()
	var g int64
	if err := p.Pool.QueryRow(context.Background(), `SELECT generation FROM servers.servers WHERE id=$1`, serverID).Scan(&g); err != nil {
		t.Fatal(err)
	}
	return g
}

func switchMode(t *testing.T, p *paneltest.Panel, admin, serverID, mode string) paneltest.Response {
	t.Helper()
	return p.Do(paneltest.Request{Method: http.MethodPatch, Path: "/api/application/servers/" + serverID + "/startup", Cookie: admin,
		Body: map[string]any{"expected_generation": generation(t, p, serverID), "network_mode": mode}})
}

func mustSwitch(t *testing.T, p *paneltest.Panel, admin, serverID, mode string) {
	t.Helper()
	if res := switchMode(t, p, admin, serverID, mode); res.Status != http.StatusOK {
		t.Fatalf("switch %s to %s: %d %s", serverID, mode, res.Status, res.Body)
	}
}

// macvlanAddr is the server's macvlan allocation (ip, id), "" without one.
func macvlanAddr(t *testing.T, p *paneltest.Panel, serverID string) (string, string) {
	t.Helper()
	var ip, id *string
	if err := p.Pool.QueryRow(context.Background(), `SELECT max(ip), max(id) FROM infra.allocations WHERE server_id=$1 AND kind='macvlan'`, serverID).Scan(&ip, &id); err != nil {
		t.Fatal(err)
	}
	if ip == nil {
		return "", ""
	}
	return *ip, *id
}

func count(t *testing.T, p *paneltest.Panel, sql string, args ...any) int {
	t.Helper()
	var n int
	if err := p.Pool.QueryRow(context.Background(), sql, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func wantCode(t *testing.T, what string, res paneltest.Response, status int, code string) {
	t.Helper()
	if res.Status != status || res.Code() != code {
		t.Fatalf("%s: %d %s, want %d %s", what, res.Status, res.Body, status, code)
	}
}

// AC-04, D28, SPEC-0007 D67: a pool change validates the pool, bumps
// settings_revision in its transaction, pushes ApplyNodeSettings with the
// pool as NodeSettings.macvlan = 14 and is recorded as admin:node.update
// with changed [macvlan]; null removes it.
// AC: SPEC-0013 AC-04
func TestMacvlanPoolSettings(t *testing.T) {
	w := newAW(t, nil)
	ctx := context.Background()
	rev := func() int64 {
		var r int64
		if err := w.p.Pool.QueryRow(ctx, `SELECT settings_revision FROM infra.nodes WHERE id=$1`, w.d.NodeID).Scan(&r); err != nil {
			t.Fatal(err)
		}
		return r
	}
	before := rev()
	pl := pool("10.77.0.0/16", "10.77.0.1", "10.77.1.0/29")
	res := patchNode(w.p, w.admin, w.d.NodeID, map[string]any{"macvlan": map[string]any{"pool": pl}})
	if res.Status != http.StatusOK {
		t.Fatalf("set: %d %s", res.Status, res.Body)
	}
	var node struct {
		Settings struct {
			Macvlan *struct {
				Subnet, Gateway string
				IPRange         string `json:"ip_range"`
			} `json:"macvlan"`
		} `json:"settings"`
	}
	res.JSON(t, &node)
	if m := node.Settings.Macvlan; m == nil || m.Subnet != "10.77.0.0/16" || m.Gateway != "10.77.0.1" || m.IPRange != "10.77.1.0/29" {
		t.Fatalf("node view: %s", res.Body)
	}
	after := rev()
	if after <= before {
		t.Fatalf("settings_revision %d → %d, not bumped", before, after)
	}
	snap, err := w.p.App.NodeSettings.Snapshot(ctx, w.d.NodeID)
	if err != nil {
		t.Fatal(err)
	}
	if m := snap.Settings.GetMacvlan(); m.GetSubnet() != "10.77.0.0/16" || m.GetGateway() != "10.77.0.1" || m.GetIpRange() != "10.77.1.0/29" ||
		snap.Settings.GetSettingsRevision() != uint64(after) { //nolint:gosec // ≥ 0
		t.Fatalf("snapshot %v", snap.Settings)
	}
	// The push after commit persisted the delivery of this revision.
	var delivered int64
	if err := w.p.Pool.QueryRow(ctx, `SELECT revision FROM infra.node_settings_delivery WHERE node_id=$1`, w.d.NodeID).Scan(&delivered); err != nil {
		t.Fatal(err)
	}
	if delivered != after {
		t.Fatalf("delivery revision %d, want %d (ApplyNodeSettings not pushed)", delivered, after)
	}
	activitytest.AssertOne(t, w.p.Pool, genactivity.AdminNodeUpdate, activitytest.HasSubject("node", w.d.NodeID),
		activitytest.Prop("changed", []any{"macvlan"}))
	// The same pool again changes nothing.
	setPool(t, w.p, w.admin, w.d.NodeID, pl)
	if rev() != after {
		t.Fatal("an unchanged pool bumped the revision")
	}
	for name, bad := range map[string]map[string]any{
		"/macvlan/pool/subnet":   pool("10.77.0.1/16", "10.77.0.1", "10.77.1.0/29"),
		"/macvlan/pool/ip_range": pool("10.77.0.0/16", "10.77.0.1", "10.78.1.0/29"),
		"/macvlan/pool/gateway":  pool("10.77.0.0/16", "10.77.1.1", "10.77.1.0/29"),
	} {
		res := patchNode(w.p, w.admin, w.d.NodeID, map[string]any{"macvlan": map[string]any{"pool": bad}})
		if res.Status != http.StatusUnprocessableEntity || !strings.Contains(string(res.Body), `"`+name+`"`) {
			t.Errorf("%s: %d %s", name, res.Status, res.Body)
		}
	}
	for _, bad := range []any{
		pool("fd00::/64", "fd00::1", "fd00::/80"), // IPv4 only (D32(2))
		pool("10.0.0.0/31", "10.0.0.0", "10.0.0.1/32"),
		map[string]any{"subnet": "10.77.0.0/16", "gateway": "10.77.0.1"},
	} {
		if res := patchNode(w.p, w.admin, w.d.NodeID, map[string]any{"macvlan": map[string]any{"pool": bad}}); res.Status != http.StatusUnprocessableEntity {
			t.Errorf("%v: %d %s", bad, res.Status, res.Body)
		}
	}
	if res := patchNode(w.p, w.admin, w.d.NodeID, map[string]any{"macvlan": nil}); res.Status != http.StatusUnprocessableEntity {
		t.Errorf("macvlan null: %d %s", res.Status, res.Body)
	}
	setPool(t, w.p, w.admin, w.d.NodeID, nil)
	if snap, _ := w.p.App.NodeSettings.Snapshot(ctx, w.d.NodeID); snap.Settings.GetMacvlan() != nil {
		t.Fatal("removed pool still delivered")
	}
}

// AC-04, D1, D3, D30(1), D32(3): the network-mode switch of an offline
// server releases its port allocations and makes one free pool address
// (the lowest usable) its only, primary kind=macvlan allocation; the spec
// is MACVLAN with that address and the pool's gateway, no ports, no egress
// and the egg's features; the switch back releases the address (deleted,
// no hold) and takes one port allocation, never on a pool address.
// AC: SPEC-0013 AC-04
func TestMacvlanNetworkModeSwitch(t *testing.T) {
	w := newAW(t, nil)
	w.mustAllocs("192.0.2.10", "25565-25567")
	a := w.mustCreateWith(explicit(w.alloc("192.0.2.10", 25565)), nil)
	b := w.mustCreateWith(explicit(w.alloc("192.0.2.10", 25566)), nil)
	wantCode(t, "without a pool", switchMode(t, w.p, w.admin, a, servers.NetworkMacvlan), http.StatusConflict, "macvlan_unavailable")
	setPool(t, w.p, w.admin, w.d.NodeID, pool("10.77.0.0/16", "10.77.0.1", "10.77.1.0/31"))

	res := switchMode(t, w.p, w.admin, a, servers.NetworkMacvlan)
	if res.Status != http.StatusOK {
		t.Fatalf("switch: %d %s", res.Status, res.Body)
	}
	var out struct {
		NetworkMode string `json:"network_mode"`
	}
	res.JSON(t, &out)
	if out.NetworkMode != "macvlan" {
		t.Fatalf("result %s", res.Body)
	}
	ip, allocID := macvlanAddr(t, w.p, a)
	if ip != "10.77.1.0" {
		t.Fatalf("address %q, want the lowest usable 10.77.1.0", ip)
	}
	if n := count(t, w.p, `SELECT count(*) FROM infra.allocations WHERE server_id=$1`, a); n != 1 {
		t.Fatalf("%d allocations, want the one macvlan address", n)
	}
	if n := count(t, w.p, `SELECT count(*) FROM servers.servers WHERE id=$1 AND primary_allocation_id=$2 AND network_mode='macvlan'`, a, allocID); n != 1 {
		t.Fatal("the macvlan address is not the primary")
	}
	w.wantHold("released port", w.alloc("192.0.2.10", 25565), "", "")
	if h := w.hold(w.alloc("192.0.2.10", 25565)); h.Server != nil {
		t.Fatal("the port allocation is still assigned")
	}
	activitytest.AssertOne(t, w.p.Pool, genactivity.AdminServerStartup, activitytest.Server(a), activitytest.Prop("changed", []any{"network_mode"}))
	spec := w.spec(a)
	if n := spec.GetNetwork(); n.GetMode() != daemonv1.NetworkMode_NETWORK_MODE_MACVLAN || n.GetAddressV4() != "10.77.1.0" || n.GetGateway() != "10.77.0.1" {
		t.Fatalf("network %v", n)
	}
	if len(spec.GetPorts()) != 0 || spec.GetEgressIp() != "" {
		t.Fatalf("macvlan spec publishes %v egress %q", spec.GetPorts(), spec.GetEgressIp())
	}
	if w.spec(b).GetNetwork() != nil {
		t.Fatal("a bridge spec carries a network")
	}
	// The server view shows the mode and the allocation's kind.
	view := w.p.Do(paneltest.Request{Method: http.MethodGet, Path: "/api/application/servers/" + a, Cookie: w.admin})
	var adm struct {
		NetworkMode string `json:"network_mode"`
		Allocations []struct {
			IP   string `json:"ip"`
			Kind string `json:"kind"`
		} `json:"allocations"`
	}
	view.JSON(t, &adm)
	if adm.NetworkMode != "macvlan" || len(adm.Allocations) != 1 || adm.Allocations[0].Kind != "macvlan" || adm.Allocations[0].IP != "10.77.1.0" {
		t.Fatalf("admin view %s", view.Body)
	}
	// The next server gets the next address; the pool then is full.
	mustSwitch(t, w.p, w.admin, b, servers.NetworkMacvlan)
	if ip, _ := macvlanAddr(t, w.p, b); ip != "10.77.1.1" {
		t.Fatalf("second address %q", ip)
	}
	c := w.mustCreateWith(explicit(w.alloc("192.0.2.10", 25567)), nil)
	wantCode(t, "pool full", switchMode(t, w.p, w.admin, c, servers.NetworkMacvlan), http.StatusConflict, "allocation_unavailable")

	// Back to bridge: the address is gone, one free port allocation is the
	// primary.
	mustSwitch(t, w.p, w.admin, a, servers.NetworkBridge)
	if n := count(t, w.p, `SELECT count(*) FROM infra.allocations WHERE id=$1`, allocID); n != 0 {
		t.Fatal("the released macvlan address without a hold was kept")
	}
	if n := count(t, w.p, `SELECT count(*) FROM infra.allocations a JOIN servers.servers s ON s.primary_allocation_id=a.id
		WHERE s.id=$1 AND a.kind='port' AND a.ip='192.0.2.10' AND s.network_mode='bridge'`, a); n != 1 {
		t.Fatal("the bridge server has no port primary")
	}
	if len(w.spec(a).GetPorts()) != 1 {
		t.Fatal("bridge spec without its binding")
	}
}

// AC-04, D3, D32(3): force_outgoing_ip refuses macvlan; a running server
// cannot switch; a previous-minor node has no macvlan.
// AC: SPEC-0013 AC-04
func TestMacvlanSwitchRefusals(t *testing.T) {
	w := newAW(t, nil)
	w.mustAllocs("192.0.2.10", "25565-25566")
	a := w.mustCreateWith(explicit(w.alloc("192.0.2.10", 25565)), nil)
	setPool(t, w.p, w.admin, w.d.NodeID, pool("10.77.0.0/16", "10.77.0.1", "10.77.1.0/29"))
	if res := w.build(a, map[string]any{"force_outgoing_ip": true}); res.Status != http.StatusOK {
		t.Fatalf("force: %d %s", res.Status, res.Body)
	}
	wantCode(t, "forced egress", switchMode(t, w.p, w.admin, a, servers.NetworkMacvlan), http.StatusUnprocessableEntity, "force_outgoing_ip_macvlan")
	if res := w.build(a, map[string]any{"force_outgoing_ip": false}); res.Status != http.StatusOK {
		t.Fatalf("unforce: %d %s", res.Status, res.Body)
	}
	w.exec(`UPDATE servers.servers SET runtime_state='running' WHERE id=$1`, a)
	wantCode(t, "running", switchMode(t, w.p, w.admin, a, servers.NetworkMacvlan), http.StatusConflict, "server_must_be_offline")
	w.exec(`UPDATE servers.servers SET runtime_state='offline' WHERE id=$1`, a)
	if res := w.p.Do(paneltest.Request{Method: http.MethodPatch, Path: "/api/application/servers/" + a + "/startup", Cookie: w.admin,
		Body: map[string]any{"expected_generation": w.gen(a), "network_mode": "ipvlan"}}); res.Status != http.StatusUnprocessableEntity {
		t.Fatalf("unknown mode: %d %s", res.Status, res.Body)
	}
	w.exec(`UPDATE infra.nodes SET contract_version='v1.8' WHERE id=$1`, w.d.NodeID)
	wantCode(t, "previous-minor node", switchMode(t, w.p, w.admin, a, servers.NetworkMacvlan), http.StatusConflict, "macvlan_unavailable")
	if n := count(t, w.p, `SELECT count(*) FROM infra.allocations WHERE kind='macvlan'`); n != 0 {
		t.Fatalf("a refused switch left %d macvlan rows", n)
	}
}

// AC-04, D3, D31(1), D32(3): a macvlan server keeps its one allocation (no
// add, remove, primary change, forced egress, client add); the node
// allocation operations refuse the macvlan row; no port allocation is
// created inside the ip_range; a pool change keeps in-use addresses inside
// and never covers a port allocation; subnet and gateway change only while
// every macvlan server is offline.
// AC: SPEC-0013 AC-04
func TestMacvlanAllocationRefusals(t *testing.T) {
	w := newAW(t, nil)
	w.mustAllocs("192.0.2.10", "25565-25566")
	owner, ownerCookie := w.user("owner")
	a := w.mustCreateWith(explicit(w.alloc("192.0.2.10", 25565)), map[string]any{"owner_id": owner.ID, "allocation_limit": 5})
	w.exec(`UPDATE infra.nodes SET auto_allocation_enabled=true, auto_allocation_port_start=26000, auto_allocation_port_end=26010 WHERE id=$1`, w.d.NodeID)
	setPool(t, w.p, w.admin, w.d.NodeID, pool("10.77.0.0/16", "10.77.0.1", "10.77.1.0/29"))
	mustSwitch(t, w.p, w.admin, a, servers.NetworkMacvlan)
	_, macID := macvlanAddr(t, w.p, a)

	wantCode(t, "build add", w.build(a, map[string]any{"add_ids": []string{w.alloc("192.0.2.10", 25566)}}), http.StatusConflict, "allocation_in_use")
	wantCode(t, "build remove", w.build(a, map[string]any{"remove_ids": []string{macID}, "primary_id": nil}), http.StatusConflict, "allocation_in_use")
	wantCode(t, "build force", w.build(a, map[string]any{"force_outgoing_ip": true}), http.StatusUnprocessableEntity, "force_outgoing_ip_macvlan")
	if res := w.build(a, map[string]any{"allocation_limit": 3}); res.Status != http.StatusOK {
		t.Fatalf("limit change: %d %s", res.Status, res.Body)
	}
	wantCode(t, "client add", w.client(ownerCookie, http.MethodPost, a, "", nil), http.StatusConflict, "allocation_in_use")
	wantCode(t, "client remove", w.client(ownerCookie, http.MethodDelete, a, "/"+macID, nil), http.StatusConflict, "allocation_in_use")
	// A bridge server never gets the macvlan row.
	b := w.mustCreateWith(explicit(w.alloc("192.0.2.10", 25566)), nil)
	wantCode(t, "other server adds it", w.build(b, map[string]any{"add_ids": []string{macID}}), http.StatusConflict, "allocation_in_use")

	nodeAlloc := "/api/application/nodes/" + w.d.NodeID + "/allocations/" + macID
	wantCode(t, "alias", w.p.Do(paneltest.Request{Method: http.MethodPatch, Path: nodeAlloc, Cookie: w.admin, Body: map[string]any{"alias": "x"}}),
		http.StatusConflict, "allocation_in_use")
	wantCode(t, "delete", w.p.Do(paneltest.Request{Method: http.MethodDelete, Path: nodeAlloc, Cookie: w.admin}), http.StatusConflict, "allocation_in_use")
	wantCode(t, "port inside ip_range", w.nodeAllocs("10.77.1.5", "25565"), http.StatusConflict, "allocation_conflict")
	wantCode(t, "CIDR over ip_range", w.nodeAllocs("10.77.1.0/30", "25565"), http.StatusConflict, "allocation_conflict")
	w.mustAllocs("10.77.1.200", "25565")

	change := func(pl any) paneltest.Response {
		return patchNode(w.p, w.admin, w.d.NodeID, map[string]any{"macvlan": map[string]any{"pool": pl}})
	}
	wantCode(t, "in-use address outside", change(pool("10.77.0.0/16", "10.77.0.1", "10.77.3.0/29")), http.StatusConflict, "allocation_in_use")
	wantCode(t, "remove in use", change(nil), http.StatusConflict, "allocation_in_use")
	wantCode(t, "over a port allocation", change(pool("10.77.0.0/16", "10.77.0.1", "10.77.1.0/24")), http.StatusConflict, "allocation_conflict")
	w.exec(`UPDATE servers.servers SET runtime_state='running' WHERE id=$1`, a)
	wantCode(t, "gateway while running", change(pool("10.77.0.0/16", "10.77.0.2", "10.77.1.0/29")), http.StatusConflict, "allocation_in_use")
	if res := change(pool("10.77.0.0/16", "10.77.0.1", "10.77.1.0/28")); res.Status != http.StatusOK {
		t.Fatalf("an ip_range-only change while running: %d %s", res.Status, res.Body)
	}
	w.exec(`UPDATE servers.servers SET runtime_state='offline' WHERE id=$1`, a)
	if res := change(pool("10.77.0.0/16", "10.77.0.2", "10.77.1.0/28")); res.Status != http.StatusOK {
		t.Fatalf("a gateway change while offline: %d %s", res.Status, res.Body)
	}
}

// AC-04, S-11, D25(19): concurrent switches under the node lock never
// share an address: with one free address exactly one switch wins.
// AC: SPEC-0013 AC-04
func TestMacvlanConcurrentAllocation(t *testing.T) {
	w := newAW(t, nil)
	w.mustAllocs("192.0.2.10", "25565-25568")
	var srvs []string
	for port := 25565; port <= 25568; port++ {
		srvs = append(srvs, w.mustCreateWith(explicit(w.alloc("192.0.2.10", port)), nil))
	}
	setPool(t, w.p, w.admin, w.d.NodeID, pool("10.77.0.0/16", "10.77.0.1", "10.77.1.4/31"))
	var wg sync.WaitGroup
	results := make([]paneltest.Response, len(srvs))
	for i, s := range srvs {
		gen := w.gen(s)
		wg.Add(1)
		go func() {
			defer wg.Done()
			results[i] = w.p.Do(paneltest.Request{Method: http.MethodPatch, Path: "/api/application/servers/" + s + "/startup", Cookie: w.admin,
				Body: map[string]any{"expected_generation": gen, "network_mode": "macvlan"}})
		}()
	}
	wg.Wait()
	ok := 0
	for _, res := range results {
		switch {
		case res.Status == http.StatusOK:
			ok++
		case res.Status == http.StatusConflict && res.Code() == "allocation_unavailable":
			// Review F4(a): a loser loses for the full pool, nothing else.
		default:
			t.Fatalf("unexpected answer %d %s", res.Status, res.Body)
		}
	}
	if ok != 2 {
		t.Fatalf("%d switches won for 2 addresses", ok)
	}
	if n := count(t, w.p, `SELECT count(DISTINCT ip) FROM infra.allocations WHERE kind='macvlan' AND node_id=$1`, w.d.NodeID); n != 2 {
		t.Fatalf("%d distinct addresses", n)
	}
}

// AC-04, D25(19), SPEC-0005 D59: a macvlan start holds the address
// (pending) with the port-set hash of the empty port list; the deletion
// releases it and the address is deleted once its hold clears.
// AC: SPEC-0013 AC-04
func TestMacvlanHoldsAndDeletion(t *testing.T) {
	w := newAW(t, nil)
	w.mustAllocs("192.0.2.10", "25565")
	a := w.mustCreateWith(explicit(w.alloc("192.0.2.10", 25565)), nil)
	setPool(t, w.p, w.admin, w.d.NodeID, pool("10.77.0.0/16", "10.77.0.1", "10.77.1.0/29"))
	mustSwitch(t, w.p, w.admin, a, servers.NetworkMacvlan)
	_, macID := macvlanAddr(t, w.p, a)
	cmd := w.start(a)
	w.wantHold("start", macID, a, "pending")
	var hash string
	if err := w.p.Pool.QueryRow(context.Background(), `SELECT port_set_sha256 FROM servers.commands WHERE id=$1`, cmd).Scan(&hash); err != nil {
		t.Fatal(err)
	}
	if hash != servers.PortSetHash(nil) {
		t.Fatalf("port-set hash %s, want the empty set's", hash)
	}
	gen, specHash := w.specHash(a)
	if specHash != hash {
		t.Fatal("spec and command hash differ")
	}
	w.accept(cmd)
	w.mustProcess(w.startResult(cmd, a, gen, hash, "ctr-1"))
	w.wantHold("running", macID, a, "running")
	w.offline(a)
	w.wantHold("offline", macID, "", "")
	res := w.p.Do(paneltest.Request{Method: http.MethodDelete, Path: "/api/application/servers/" + a + "?force=true", Cookie: w.admin})
	if res.Status >= 300 {
		t.Fatalf("force delete: %d %s", res.Status, res.Body)
	}
	if n := count(t, w.p, `SELECT count(*) FROM infra.allocations WHERE id=$1`, macID); n != 0 {
		t.Fatal("the deleted server's macvlan address was kept")
	}
}

// AC-04, D3, D32(3): a macvlan server's transfer takes one free address of
// the target pool as a pending kind=macvlan allocation held for the
// transfer (only auto, the target needs a pool), runs on it with the
// target gateway, and at the commit the source address is released (and
// deleted once the transfer_source reservation ends).
// AC: SPEC-0013 AC-04
func TestMacvlanTransfer(t *testing.T) {
	w := newTW(t)
	setPool(t, w.p, w.admin, w.src.NodeID, pool("10.77.0.0/16", "10.77.0.1", "10.77.1.0/29"))
	mustSwitch(t, w.p, w.admin, w.srv, servers.NetworkMacvlan)
	_, srcMac := macvlanAddr(t, w.p, w.srv)
	wantCode(t, "target without pool", w.start(w.srv, nil), http.StatusConflict, "macvlan_unavailable")
	setPool(t, w.p, w.admin, w.dst.NodeID, pool("10.88.0.0/16", "10.88.0.1", "10.88.4.0/30"))
	explicitSel := map[string]any{"target_node_id": w.dst.NodeID, "allocations": map[string]any{"primary_id": w.allocID(w.dst.NodeID, 30000), "additional_ids": []string{}}}
	if res := w.start(w.srv, explicitSel); res.Status != http.StatusUnprocessableEntity {
		t.Fatalf("explicit selection: %d %s", res.Status, res.Body)
	}
	wantIP := "10.88.4.2"
	stream := w.dst.Connect(t)
	res := w.start(w.srv, map[string]any{"target_node_id": w.dst.NodeID, "allocations": map[string]any{"auto": map[string]any{
		"ip": wantIP, "port_start": nil, "port_end": nil, "dedicated_ip": false}}})
	if res.Status != http.StatusAccepted {
		t.Fatalf("start: %d %s", res.Status, res.Body)
	}
	var tr struct {
		ID string `json:"id"`
	}
	res.JSON(t, &tr)
	var target string
	if err := w.p.Pool.QueryRow(context.Background(), `SELECT id FROM infra.allocations WHERE node_id=$1 AND kind='macvlan' AND ip=$2
		AND hold_state='transfer' AND hold_transfer_id=$3 AND server_id IS NULL`, w.dst.NodeID, wantIP, tr.ID).Scan(&target); err != nil {
		t.Fatalf("pending target address: %v", err)
	}
	if n := w.n(`SELECT count(*) FROM infra.allocations WHERE node_id=$1 AND kind='port' AND hold_state IS NOT NULL`, w.dst.NodeID); n != 0 {
		t.Fatal("a macvlan transfer held port allocations")
	}
	// A pool change cannot drop the pending target address.
	wantCode(t, "pending address outside", patchNode(w.p, w.admin, w.dst.NodeID, map[string]any{"macvlan": map[string]any{"pool": pool("10.88.0.0/16", "10.88.0.1", "10.88.5.0/30")}}),
		http.StatusConflict, "allocation_in_use")
	spec := w.deliver(stream, w.cmd(tr.ID, "prepare_command_id")).GetPrepareTransferIn().GetServerSpec()
	if n := spec.GetNetwork(); n.GetMode() != daemonv1.NetworkMode_NETWORK_MODE_MACVLAN || n.GetAddressV4() != wantIP || n.GetGateway() != "10.88.0.1" || len(spec.GetPorts()) != 0 {
		t.Fatalf("PrepareTransferIn spec network %v ports %v", n, spec.GetPorts())
	}
	stream.Close()
	w.toVerified(tr.ID)
	w.advance(tr.ID)
	w.wantState("committing", tr.ID, servers.TransferCommitting)
	if n := w.n(`SELECT count(*) FROM servers.servers WHERE id=$1 AND primary_allocation_id=$2`, w.srv, target); n != 1 {
		t.Fatal("the target address is not the primary after the commit")
	}
	if got := w.str(`SELECT hold_state FROM infra.allocations WHERE id=$1`, srcMac); got != "transfer_source" {
		t.Fatalf("source address hold %q, want transfer_source", got)
	}
	w.result(w.dst, w.cmd(tr.ID, "commit_command_id"), "", func(r *daemonv1.CommandResult) {
		r.CommitTransferIn = &daemonv1.CommitTransferInOutcome{Attempt: 1, Bytes: 100}
	})
	w.advance(tr.ID)
	w.wantState("committed", tr.ID, servers.TransferCommitted)
	if n := w.n(`SELECT count(*) FROM infra.allocations WHERE id=$1`, srcMac); n != 0 {
		t.Fatal("the source address outlived the commit")
	}
}

// AC-04, D32(3): a canceled macvlan transfer deletes its pending target
// address; the source address stays the server's.
// AC: SPEC-0013 AC-04
func TestMacvlanTransferCancel(t *testing.T) {
	w := newTW(t)
	setPool(t, w.p, w.admin, w.src.NodeID, pool("10.77.0.0/16", "10.77.0.1", "10.77.1.0/29"))
	setPool(t, w.p, w.admin, w.dst.NodeID, pool("10.88.0.0/16", "10.88.0.1", "10.88.4.0/30"))
	mustSwitch(t, w.p, w.admin, w.srv, servers.NetworkMacvlan)
	_, srcMac := macvlanAddr(t, w.p, w.srv)
	id := w.mustStart()
	if n := w.n(`SELECT count(*) FROM infra.allocations WHERE node_id=$1 AND kind='macvlan' AND ip='10.88.4.0'`, w.dst.NodeID); n != 1 {
		t.Fatal("no pending target address (lowest usable)")
	}
	w.accept(w.dst, w.cmd(id, "prepare_command_id"))
	w.advance(id)
	res := w.p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/application/servers/" + w.srv + "/transfer/cancel", Cookie: w.admin})
	wantCode(t, "cancel", res, http.StatusAccepted, "")
	w.advance(id)
	w.result(w.dst, w.cleanupCmd(id, w.dst.NodeID), "", cancelState(daemonv1.CancelTransferState_CANCEL_TRANSFER_STATE_STAGING))
	w.advance(id)
	w.result(w.src, w.cleanupCmd(id, w.src.NodeID), "", func(r *daemonv1.CommandResult) {
		r.CancelTransfer = &daemonv1.CancelTransferOutcome{FenceReleased: true}
	})
	w.advance(id)
	w.wantState("canceled", id, servers.TransferCanceled)
	if n := w.n(`SELECT count(*) FROM infra.allocations WHERE node_id=$1 AND kind='macvlan'`, w.dst.NodeID); n != 0 {
		t.Fatal("the canceled transfer kept its target address")
	}
	if ip, cur := macvlanAddr(t, w.p, w.srv); ip == "" || cur != srcMac {
		t.Fatal("the source address left the server")
	}
}

// AC-04, D32(3), SPEC-0011 D24, D36: a revert in commit_failed restores the
// source address as the server's primary and deletes the target address.
// AC: SPEC-0013 AC-04
func TestMacvlanTransferRevert(t *testing.T) {
	w := newTW(t)
	setPool(t, w.p, w.admin, w.src.NodeID, pool("10.77.0.0/16", "10.77.0.1", "10.77.1.0/29"))
	setPool(t, w.p, w.admin, w.dst.NodeID, pool("10.88.0.0/16", "10.88.0.1", "10.88.4.0/30"))
	mustSwitch(t, w.p, w.admin, w.srv, servers.NetworkMacvlan)
	_, srcMac := macvlanAddr(t, w.p, w.srv)
	id := w.mustStart()
	w.toVerified(id)
	w.advance(id)
	w.result(w.dst, w.cmd(id, "commit_command_id"), "not_found", nil)
	w.advance(id)
	w.wantState("commit_failed", id, servers.TransferCommitFailed)
	res := w.p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/application/servers/" + w.srv + "/transfer/revert", Cookie: w.admin})
	wantCode(t, "revert", res, http.StatusAccepted, "")
	w.advance(id)
	w.result(w.dst, w.cleanupCmd(id, w.dst.NodeID), "", cancelState(daemonv1.CancelTransferState_CANCEL_TRANSFER_STATE_PUBLISHED))
	w.advance(id)
	w.sourceReleased(id)
	w.wantState("reverted", id, servers.TransferReverted)
	if w.str(`SELECT primary_allocation_id FROM servers.servers WHERE id=$1`, w.srv) != srcMac || w.str(`SELECT server_id FROM infra.allocations WHERE id=$1`, srcMac) != w.srv {
		t.Fatal("the source address is not restored as the primary")
	}
	if n := w.n(`SELECT count(*) FROM infra.allocations WHERE node_id=$1 AND kind='macvlan'`, w.dst.NodeID); n != 0 {
		t.Fatal("the reverted transfer kept its target address")
	}
}

// SPEC-0013 D10, D11 (TASK-0123): ServerSpec.features are the egg's
// feature ids, unique, in enum order; an egg without features sends none.
func TestSpecFeatures(t *testing.T) {
	w := newAW(t, nil)
	egg := paperEgg(t, w.rw, func(d *format.Definition) { d.Features = []string{"steam_disk_space", "eula", "java_version"} })
	res := w.create(jvmBody(egg, 2048, 100, nil))
	if res.Status != http.StatusCreated {
		t.Fatalf("create: %d %s", res.Status, res.Body)
	}
	got := w.spec(serverID(t, res)).GetFeatures()
	want := []daemonv1.EggFeature{daemonv1.EggFeature_EGG_FEATURE_EULA, daemonv1.EggFeature_EGG_FEATURE_JAVA_VERSION, daemonv1.EggFeature_EGG_FEATURE_STEAM_DISK_SPACE}
	if !slices.Equal(got, want) {
		t.Fatalf("features %v, want %v", got, want)
	}
	plain := w.mustCreateWith(nil, nil)
	if f := w.spec(plain).GetFeatures(); len(f) != 0 {
		t.Fatalf("the test-server egg sends features %v", f)
	}
}

// AC-04, S-11 (review F4(b)): the three writers of a node's pool addresses
// race on one target node: a network-mode switch on it, the transfer of a
// macvlan server into it and a pool shrink. Each holds the node row FOR
// UPDATE, so whatever wins, the node's macvlan addresses stay distinct and
// inside the final pool, and every loser answers with its documented code.
// AC: SPEC-0013 AC-04
func TestMacvlanMixedWritersRace(t *testing.T) {
	for range 3 {
		w := newTW(t)
		setPool(t, w.p, w.admin, w.src.NodeID, pool("10.77.0.0/16", "10.77.0.1", "10.77.1.0/29"))
		setPool(t, w.p, w.admin, w.dst.NodeID, pool("10.88.0.0/16", "10.88.0.1", "10.88.4.0/29"))
		mustSwitch(t, w.p, w.admin, w.srv, servers.NetworkMacvlan)
		local := w.server(w.dst.NodeID, w.allocID(w.dst.NodeID, 30000))
		// Occupy the lowest address, so the shrink to a /31 (.0, .1) leaves
		// room for exactly one more taker.
		other := w.server(w.dst.NodeID, w.allocID(w.dst.NodeID, 30001))
		mustSwitch(t, w.p, w.admin, other, servers.NetworkMacvlan)
		gen := generation(t, w.p, local)
		var wg sync.WaitGroup
		var sw, tr, shrink paneltest.Response
		wg.Add(3)
		go func() {
			defer wg.Done()
			sw = w.p.Do(paneltest.Request{Method: http.MethodPatch, Path: "/api/application/servers/" + local + "/startup", Cookie: w.admin,
				Body: map[string]any{"expected_generation": gen, "network_mode": "macvlan"}})
		}()
		go func() { defer wg.Done(); tr = w.start(w.srv, nil) }()
		go func() {
			defer wg.Done()
			shrink = patchNode(w.p, w.admin, w.dst.NodeID, map[string]any{"macvlan": map[string]any{"pool": pool("10.88.0.0/16", "10.88.0.1", "10.88.4.0/31")}})
		}()
		wg.Wait()
		for name, c := range map[string]struct {
			res  paneltest.Response
			ok   int
			lose []string
		}{
			"switch":   {sw, http.StatusOK, []string{"allocation_unavailable"}},
			"transfer": {tr, http.StatusAccepted, []string{"allocation_unavailable"}},
			"shrink":   {shrink, http.StatusOK, []string{"allocation_in_use"}},
		} {
			if c.res.Status != c.ok && (c.res.Status != http.StatusConflict || !slices.Contains(c.lose, c.res.Code())) {
				t.Fatalf("%s: %d %s", name, c.res.Status, c.res.Body)
			}
		}
		var ipRange string
		if err := w.p.Pool.QueryRow(context.Background(), `SELECT macvlan_ip_range FROM infra.nodes WHERE id=$1`, w.dst.NodeID).Scan(&ipRange); err != nil {
			t.Fatal(err)
		}
		var total, distinct, outside int
		if err := w.p.Pool.QueryRow(context.Background(), `SELECT count(*), count(DISTINCT ip), count(*) FILTER (WHERE NOT ip::inet <<= $2::cidr)
			FROM infra.allocations WHERE node_id=$1 AND kind='macvlan'`, w.dst.NodeID, ipRange).Scan(&total, &distinct, &outside); err != nil {
			t.Fatal(err)
		}
		if total != distinct || outside != 0 {
			t.Fatalf("%d addresses, %d distinct, %d outside %s (switch %d, transfer %d, shrink %d)", total, distinct, outside, ipRange, sw.Status, tr.Status, shrink.Status)
		}
	}
}

// Review F2, SPEC-0014 D55: a macvlan server on a node of the previous
// minor (v1.10, which knows ServerSpec.network) starts and gets its network;
// a node whose contract is older than both supported minors is offline and
// refuses the start before any spec is built.
func TestMacvlanPreviousMinorNode(t *testing.T) {
	w := newAW(t, nil)
	w.mustAllocs("192.0.2.10", "25565")
	a := w.mustCreateWith(explicit(w.alloc("192.0.2.10", 25565)), nil)
	setPool(t, w.p, w.admin, w.d.NodeID, pool("10.77.0.0/16", "10.77.0.1", "10.77.1.0/29"))
	mustSwitch(t, w.p, w.admin, a, servers.NetworkMacvlan)
	w.exec(`UPDATE infra.nodes SET contract_version=$2 WHERE id=$1`, w.d.NodeID, "v1.8")
	res := w.p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/client/servers/" + a + "/power", Cookie: w.admin,
		Body: map[string]string{"action": "start"}})
	if res.Status != http.StatusConflict || res.Code() != "node_offline" {
		t.Fatalf("start on a v1.8 node: %d %s", res.Status, res.Body)
	}
	w.exec(`UPDATE infra.nodes SET contract_version=$2 WHERE id=$1`, w.d.NodeID, "v1.10")
	spec, err := w.d.Client().GetServer(context.Background(), &daemonv1.GetServerRequest{ServerId: a})
	if err != nil || spec.GetServer().GetNetwork().GetMode() != daemonv1.NetworkMode_NETWORK_MODE_MACVLAN {
		t.Fatalf("GetServer on a v1.10 node: %v %v", spec, err)
	}
	w.start(a)
	// A bridge server on the same node still starts.
	w.mustAllocs("192.0.2.11", "25565")
	b := w.mustCreateWith(explicit(w.alloc("192.0.2.11", 25565)), nil)
	w.start(b)
}
