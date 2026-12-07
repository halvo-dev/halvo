package servers_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"google.golang.org/protobuf/proto"

	genactivity "github.com/halvo/halvo/gen/activity"
	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/activity/activitytest"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/shared/ids"
)

type serverAllocs struct {
	ID      string  `json:"id"`
	IP      string  `json:"ip"`
	Port    int     `json:"port"`
	Notes   *string `json:"notes"`
	Primary bool    `json:"primary"`
	Running bool    `json:"running"`
}

func (w *aw) desired(serverID string) []string {
	w.t.Helper()
	rows, err := w.p.Pool.Query(context.Background(), "SELECT ip || ':' || port FROM infra.allocations WHERE server_id = $1 ORDER BY ip::inet, port", serverID)
	if err != nil {
		w.t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s string
		_ = rows.Scan(&s)
		out = append(out, s)
	}
	return out
}

func (w *aw) primary(serverID string) string {
	w.t.Helper()
	var p *string
	if err := w.p.Pool.QueryRow(context.Background(), `SELECT a.ip || ':' || a.port FROM servers.servers s
		LEFT JOIN infra.allocations a ON a.id = s.primary_allocation_id WHERE s.id = $1`, serverID).Scan(&p); err != nil {
		w.t.Fatal(err)
	}
	return str(p)
}

// AC-12 (D5, D40, D45, D68): create with explicit and automatic
// allocations, another node's and an assigned allocation, exhaustion, > 100,
// none; GetServer ports (AC-15).
// AC: SPEC-0005 AC-12
// AC: SPEC-0005 AC-15
func TestCreateWithAllocations(t *testing.T) {
	t.Parallel()
	w := newAW(t, nil)
	w.mustAllocs("10.0.0.1", "25565-25570")
	w.mustAllocs("10.0.0.2", "25565-25566")
	w.mustAllocs("2001:db8::1", "25565")

	srv := w.mustCreateWith(explicit(w.alloc("10.0.0.1", 25566), w.alloc("10.0.0.1", 25565)), nil)
	if got := w.desired(srv); strings.Join(got, ",") != "10.0.0.1:25565,10.0.0.1:25566" || w.primary(srv) != "10.0.0.1:25566" {
		t.Fatalf("explicit: %v primary %s", got, w.primary(srv))
	}
	// AC-15: primary first with container_port, the others 1:1; egress empty.
	spec := w.spec(srv)
	if len(spec.GetPorts()) != 2 || !spec.GetPorts()[0].GetPrimary() || spec.GetPorts()[0].GetHostPort() != 25566 ||
		spec.GetPorts()[0].GetContainerPort() != spec.GetContainerPort() || spec.GetPorts()[1].GetContainerPort() != 25565 ||
		spec.GetEgressIp() != "" || spec.GetSuspended() {
		t.Fatalf("spec ports: %v egress %q", spec.GetPorts(), spec.GetEgressIp())
	}
	got := w.server(srv)
	if pa, ok := got["primary_allocation"].(map[string]any); !ok || pa["ip"] != "10.0.0.1" || pa["port"] != float64(25566) {
		t.Fatalf("Server.primary_allocation: %v", got["primary_allocation"])
	}

	wantStatus(t, "assigned", w.createWith(explicit(w.alloc("10.0.0.1", 25565)), nil), http.StatusConflict, "allocation_in_use")
	other := w.p.EnrollNode("other-node")
	other.MustHello(t)
	res := w.p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/application/nodes/" + other.NodeID + "/allocations", Cookie: w.admin,
		Body: map[string]any{"ip": "10.9.0.1", "ports": []string{"25565"}, "alias": nil}})
	wantStatus(t, "other node allocations", res, http.StatusCreated, "")
	var foreign string
	_ = w.p.Pool.QueryRow(context.Background(), "SELECT id FROM infra.allocations WHERE node_id = $1", other.NodeID).Scan(&foreign)
	res = w.createWith(explicit(w.alloc("10.0.0.1", 25567), foreign), nil)
	if res.Status != http.StatusUnprocessableEntity || strings.Join(fieldPointers(t, res), ",") != "/allocations/additional_ids/0" {
		t.Fatalf("other node: %d %s", res.Status, res.Body)
	}
	wantStatus(t, "unknown", w.createWith(explicit(ids.New(ids.Alloc)), nil), http.StatusUnprocessableEntity, "validation_failed")
	wantStatus(t, "duplicate", w.createWith(explicit(w.alloc("10.0.0.1", 25567), w.alloc("10.0.0.1", 25567)), nil), http.StatusUnprocessableEntity, "validation_failed")
	// D40: IPv6 without IPv6 on the node's Halvo network.
	wantStatus(t, "ipv6", w.createWith(explicit(w.alloc("2001:db8::1", 25565)), nil), http.StatusConflict, "allocation_unavailable")
	// > 100: 99 additional is the bound.
	hundred := make([]string, 100)
	for i := range hundred {
		hundred[i] = ids.New(ids.Alloc)
	}
	wantStatus(t, "> 100", w.createWith(explicit(hundred[0], hundred[1:]...), nil), http.StatusUnprocessableEntity, "validation_failed")

	// Auto: on an address, in a range, count.
	a := w.mustCreateWith(auto("10.0.0.1", 25568, 25570, false, 2), nil)
	if got := w.desired(a); strings.Join(got, ",") != "10.0.0.1:25568,10.0.0.1:25569" || w.primary(a) != "10.0.0.1:25568" {
		t.Fatalf("auto: %v primary %s", got, w.primary(a))
	}
	// Auto without an address takes the lowest free ports; IPv6 is skipped.
	b := w.mustCreateWith(auto(nil, nil, nil, false, 1), nil)
	if got := w.desired(b); strings.Join(got, ",") != "10.0.0.1:25567" {
		t.Fatalf("auto lowest: %v", got)
	}
	// Dedicated: 10.0.0.1 has holders, 10.0.0.2 none.
	c := w.mustCreateWith(auto(nil, nil, nil, true, 2), nil)
	if got := w.desired(c); strings.Join(got, ",") != "10.0.0.2:25565,10.0.0.2:25566" {
		t.Fatalf("dedicated: %v", got)
	}
	wantStatus(t, "exhausted", w.createWith(auto(nil, nil, nil, false, 2), nil), http.StatusConflict, "auto_allocation_unavailable")
	wantStatus(t, "no dedicated", w.createWith(auto(nil, nil, nil, true, 1), nil), http.StatusConflict, "auto_allocation_unavailable")
	wantStatus(t, "auto ipv6", w.createWith(auto("2001:db8::1", nil, nil, false, 1), nil), http.StatusConflict, "allocation_unavailable")
	wantStatus(t, "auto count 21", w.createWith(auto(nil, nil, nil, false, 21), nil), http.StatusUnprocessableEntity, "validation_failed")
	wantStatus(t, "auto range", w.createWith(auto(nil, 25570, 25565, false, 1), nil), http.StatusUnprocessableEntity, "validation_failed")

	// None: bridge-only, no ports, no primary.
	none := w.mustCreateWith(nil, nil)
	if len(w.desired(none)) != 0 || len(w.spec(none).GetPorts()) != 0 {
		t.Fatal("bridge-only server has ports")
	}
	if got := w.server(none); got["primary_allocation"] != nil {
		t.Fatalf("primary_allocation of a bridge-only server: %v", got["primary_allocation"])
	}
	// D10 at create: force_outgoing_ip needs a concrete, non-loopback primary.
	w.mustAllocs("127.0.0.5", "25565")
	wantStatus(t, "force loopback", w.createWith(explicit(w.alloc("127.0.0.5", 25565)), map[string]any{"force_outgoing_ip": true}),
		http.StatusUnprocessableEntity, "validation_failed")
	wantStatus(t, "force none", w.createWith(nil, map[string]any{"force_outgoing_ip": true}), http.StatusUnprocessableEntity, "validation_failed")
}

// AC-12 (S-11): two concurrent creates for the last free port: one wins.
// AC: SPEC-0005 AC-12
func TestCreateLastPortConcurrency(t *testing.T) {
	t.Parallel()
	w := newAW(t, nil)
	for i := range 10 {
		port := 26000 + i
		w.mustAllocs("10.0.0.1", fmt.Sprint(port))
		id := w.alloc("10.0.0.1", port)
		var wg sync.WaitGroup
		res := make([]paneltest.Response, 2)
		for j := range res {
			sel := explicit(id)
			if j == 1 {
				sel = auto("10.0.0.1", port, port, false, 1)
			}
			wg.Go(func() { res[j] = w.createWith(sel, nil) })
		}
		wg.Wait()
		won := 0
		for _, r := range res {
			switch {
			case r.Status == http.StatusCreated:
				won++
			case r.Status == http.StatusConflict && (r.Code() == "allocation_in_use" || r.Code() == "auto_allocation_unavailable"):
			default:
				t.Fatalf("round %d: %d %s", i, r.Status, r.Body)
			}
		}
		if won != 1 {
			t.Fatalf("round %d: %d creates won", i, won)
		}
	}
}

// AC-45 (D46): two parallel creates asking for a dedicated address with
// disjoint port ranges get different addresses; with one free address one
// wins; an address with only a running hold is not dedicated.
// AC: SPEC-0005 AC-45
func TestDedicatedIPConcurrency(t *testing.T) {
	t.Parallel()
	w := newAW(t, nil)
	w.mustAllocs("10.0.0.1", "25565-25570")
	w.mustAllocs("10.0.0.2", "25565-25570")
	for round := range 5 {
		var wg sync.WaitGroup
		res := make([]paneltest.Response, 2)
		for j, rng := range [][2]int{{25565, 25567}, {25568, 25570}} {
			wg.Go(func() { res[j] = w.createWith(auto(nil, rng[0], rng[1], true, 1), nil) })
		}
		wg.Wait()
		var ips []string
		for _, r := range res {
			if r.Status != http.StatusCreated {
				t.Fatalf("round %d: %d %s", round, r.Status, r.Body)
			}
			ips = append(ips, strings.Split(w.desired(serverID(t, r))[0], ":")[0])
		}
		if ips[0] == ips[1] {
			t.Fatalf("round %d: both got %s", round, ips[0])
		}
		// Free both addresses again.
		w.exec("UPDATE servers.servers SET primary_allocation_id = NULL")
		w.exec("UPDATE infra.allocations SET server_id = NULL")
	}
	// One free address: one wins, the other is 409.
	w.exec("UPDATE infra.allocations SET hold_server_id = (SELECT id FROM servers.servers LIMIT 1), hold_state = 'running', hold_container_id = 'c' WHERE ip = '10.0.0.2' AND port = 25570")
	var wg sync.WaitGroup
	res := make([]paneltest.Response, 2)
	for j, rng := range [][2]int{{25565, 25567}, {25568, 25569}} {
		wg.Go(func() { res[j] = w.createWith(auto(nil, rng[0], rng[1], true, 1), nil) })
	}
	wg.Wait()
	ok, refused := 0, 0
	for _, r := range res {
		switch {
		case r.Status == http.StatusCreated:
			ok++
			if ip := strings.Split(w.desired(serverID(t, r))[0], ":")[0]; ip != "10.0.0.1" {
				t.Fatalf("a running hold made 10.0.0.2 dedicated: %s", ip)
			}
		case r.Status == http.StatusConflict && r.Code() == "auto_allocation_unavailable":
			refused++
		default:
			t.Fatalf("%d %s", r.Status, r.Body)
		}
	}
	if ok != 1 || refused != 1 {
		t.Fatalf("one free address: %d created, %d refused", ok, refused)
	}
}

// AC-13 (D9, D10, D40, D53): the admin build.
// AC: SPEC-0005 AC-13
func TestAdminBuild(t *testing.T) {
	t.Parallel()
	w := newAW(t, nil)
	w.mustAllocs("10.0.0.1", "25565-25569")
	w.mustAllocs("0.0.0.0", "25600")
	w.mustAllocs("127.0.0.2", "25601")
	w.mustAllocs("2001:db8::1", "25565")
	a1, a2, a3 := w.alloc("10.0.0.1", 25565), w.alloc("10.0.0.1", 25566), w.alloc("10.0.0.1", 25567)
	srv := w.mustCreateWith(explicit(a1), nil)

	g := w.gen(srv)
	res := w.build(srv, map[string]any{"add_ids": []string{a2, a3}})
	wantStatus(t, "add", res, http.StatusOK, "")
	var out struct {
		Generation  int            `json:"generation"`
		Allocations []serverAllocs `json:"allocations"`
		Limit       *int           `json:"allocation_limit"`
		Force       bool           `json:"force_outgoing_ip"`
	}
	res.JSON(t, &out)
	var narrow map[string]any
	res.JSON(t, &narrow)
	if len(narrow) != 4 || out.Generation != int(g)+1 || len(out.Allocations) != 3 || !out.Allocations[0].Primary || out.Allocations[0].ID != a1 {
		t.Fatalf("narrow result: %s", res.Body)
	}
	activitytest.AssertOne(t, w.p.Pool, genactivity.AdminServerAllocations, activitytest.Server(srv), activitytest.HasSubject("server", srv),
		activitytest.Actor(genactivity.UserActor, w.root.ID), activitytest.Props(map[string]any{"changed": []string{"allocations"}}))
	// Remove the primary without a new one: 422; with one: switched.
	res = w.build(srv, map[string]any{"remove_ids": []string{a1}})
	if res.Status != http.StatusUnprocessableEntity || strings.Join(fieldPointers(t, res), ",") != "/primary_id" {
		t.Fatalf("remove primary: %d %s", res.Status, res.Body)
	}
	wantStatus(t, "remove primary with new", w.build(srv, map[string]any{"remove_ids": []string{a1}, "primary_id": a2}), http.StatusOK, "")
	if w.primary(srv) != "10.0.0.1:25566" || w.hold(a1).Server != nil {
		t.Fatalf("primary switch: %s", w.primary(srv))
	}
	// allocation_limit alone does not bump the generation.
	g = w.gen(srv)
	wantStatus(t, "limit", w.build(srv, map[string]any{"allocation_limit": 5}), http.StatusOK, "")
	if w.gen(srv) != g {
		t.Fatal("allocation_limit bumped the generation")
	}
	activitytest.AssertOne(t, w.p.Pool, genactivity.AdminServerAllocations, activitytest.Server(srv), activitytest.Props(map[string]any{"changed": []string{"allocation_limit"}}))
	activitytest.AssertOne(t, w.p.Pool, genactivity.AdminServerAllocations, activitytest.Server(srv), activitytest.Props(map[string]any{"changed": []string{"allocations", "primary_allocation_id"}}))
	// force_outgoing_ip: wildcard and loopback primaries refused, concrete ok.
	wild, loop := w.alloc("0.0.0.0", 25600), w.alloc("127.0.0.2", 25601)
	wantStatus(t, "force wildcard", w.build(srv, map[string]any{"add_ids": []string{wild}, "primary_id": wild, "force_outgoing_ip": true}),
		http.StatusUnprocessableEntity, "validation_failed")
	wantStatus(t, "force loopback", w.build(srv, map[string]any{"add_ids": []string{loop}, "primary_id": loop, "force_outgoing_ip": true}),
		http.StatusUnprocessableEntity, "validation_failed")
	g = w.gen(srv)
	wantStatus(t, "force concrete", w.build(srv, map[string]any{"force_outgoing_ip": true}), http.StatusOK, "")
	if w.gen(srv) != g+1 || w.spec(srv).GetEgressIp() != "10.0.0.1" {
		t.Fatalf("egress: gen %d, spec %q", w.gen(srv), w.spec(srv).GetEgressIp())
	}
	// A client primary switch cannot break forced egress (D10).
	wantStatus(t, "add loopback", w.build(srv, map[string]any{"add_ids": []string{loop}}), http.StatusOK, "")
	wantStatus(t, "client primary loopback", w.client(w.admin, http.MethodPost, srv, "/"+loop+"/primary", nil), http.StatusUnprocessableEntity, "validation_failed")
	wantStatus(t, "drop loopback", w.build(srv, map[string]any{"remove_ids": []string{loop}}), http.StatusOK, "")
	g = w.gen(srv)
	// Stale generation.
	res = w.p.Do(paneltest.Request{Method: http.MethodPatch, Path: "/api/application/servers/" + srv + "/allocations", Cookie: w.admin,
		Body: map[string]any{"expected_generation": g - 1, "add_ids": []string{}, "remove_ids": []string{}}})
	wantStatus(t, "stale", res, http.StatusConflict, "conflict")
	// IPv6 without node IPv6 (D40, D55).
	wantStatus(t, "ipv6", w.build(srv, map[string]any{"add_ids": []string{w.alloc("2001:db8::1", 25565)}}), http.StatusConflict, "allocation_unavailable")
	// An allocation of another server and one that is not the server's.
	other := w.mustCreateWith(explicit(w.alloc("10.0.0.1", 25568)), nil)
	wantStatus(t, "in use", w.build(srv, map[string]any{"add_ids": []string{w.alloc("10.0.0.1", 25568)}}), http.StatusConflict, "allocation_in_use")
	wantStatus(t, "remove foreign", w.build(srv, map[string]any{"remove_ids": []string{w.alloc("10.0.0.1", 25568)}}), http.StatusUnprocessableEntity, "validation_failed")
	_ = other
	// Remove all: primary NULL, no ports; force must be off then.
	wantStatus(t, "remove all with force", w.build(srv, map[string]any{"remove_ids": []string{a2, a3}}), http.StatusUnprocessableEntity, "validation_failed")
	wantStatus(t, "remove all", w.build(srv, map[string]any{"remove_ids": []string{a2, a3}, "force_outgoing_ip": false}), http.StatusOK, "")
	if len(w.desired(srv)) != 0 || w.primary(srv) != "<nil>" || len(w.spec(srv).GetPorts()) != 0 {
		t.Fatal("remove all left allocations")
	}
	wantStatus(t, "primary null on empty", w.build(srv, map[string]any{"primary_id": nil}), http.StatusOK, "")
	wantStatus(t, "add without primary", w.build(srv, map[string]any{"add_ids": []string{a1}}), http.StatusUnprocessableEntity, "validation_failed")
	wantStatus(t, "unknown server", w.p.Do(paneltest.Request{Method: http.MethodPatch, Path: "/api/application/servers/" + ids.New(ids.Server) + "/allocations",
		Cookie: w.admin, Body: map[string]any{"expected_generation": 1, "add_ids": []string{}, "remove_ids": []string{}}}), http.StatusNotFound, "not_found")
}

// AC-14 (D8, D21, D44, S-11): client allocations.
// AC: SPEC-0005 AC-14
func TestClientAllocations(t *testing.T) {
	t.Parallel()
	w := newAW(t, nil)
	owner, cookie := w.user("owner")
	_, stranger := w.user("stranger")
	w.mustAllocs("10.0.0.1", "25565", "25570")
	srv := w.mustCreateWith(explicit(w.alloc("10.0.0.1", 25565)), map[string]any{"owner_id": owner.ID})
	none := w.mustCreateWith(nil, map[string]any{"owner_id": owner.ID})

	res := w.client(cookie, http.MethodGet, srv, "", nil)
	var list struct {
		Data []serverAllocs `json:"data"`
	}
	res.JSON(t, &list)
	if res.Status != http.StatusOK || len(list.Data) != 1 || !list.Data[0].Primary {
		t.Fatalf("list: %d %s", res.Status, res.Body)
	}
	wantStatus(t, "stranger", w.client(stranger, http.MethodGet, srv, "", nil), http.StatusNotFound, "not_found")

	add := func(id string) paneltest.Response { return w.client(cookie, http.MethodPost, id, "", nil) }
	// Range disabled, no primary, limit NULL.
	wantStatus(t, "disabled", add(srv), http.StatusConflict, "auto_allocation_unavailable")
	wantStatus(t, "settings", w.settings(map[string]any{"auto_allocation": map[string]any{"enabled": true, "port_start": 25565, "port_end": 25567}}), http.StatusOK, "")
	wantStatus(t, "no primary", add(none), http.StatusConflict, "auto_allocation_unavailable")
	w.exec("DELETE FROM platform.rate_counters")
	wantStatus(t, "limit null", add(srv), http.StatusConflict, "allocation_limit_reached")
	wantStatus(t, "limit", w.build(srv, map[string]any{"allocation_limit": 3}), http.StatusOK, "")
	w.exec("DELETE FROM platform.rate_counters")

	// Reuse of a free existing allocation first? 25570 is outside the range;
	// so a new one is created at the lowest unused port on the primary's
	// address (25566).
	res = add(srv)
	wantStatus(t, "add", res, http.StatusCreated, "")
	var a serverAllocs
	res.JSON(t, &a)
	if a.IP != "10.0.0.1" || a.Port != 25566 || a.Primary {
		t.Fatalf("added: %s", res.Body)
	}
	activitytest.AssertOne(t, w.p.Pool, genactivity.ServerAllocationCreate, activitytest.Server(srv), activitytest.HasSubject("allocation", a.ID),
		activitytest.Actor(genactivity.UserActor, owner.ID), activitytest.Props(map[string]any{"ip": "10.0.0.1", "port": 25566}))
	// Rate limit 2/min per server.
	wantStatus(t, "add 2", add(srv), http.StatusCreated, "")
	wantStatus(t, "rate", add(srv), http.StatusTooManyRequests, "rate_limited")
	w.exec("DELETE FROM platform.rate_counters")
	wantStatus(t, "over limit", add(srv), http.StatusConflict, "allocation_limit_reached")
	// Free an existing allocation in range: it is reused before a new one.
	w.mustAllocs("10.0.0.1", "25567") // exists (skipped) — already assigned
	if got := w.desired(srv); strings.Join(got, ",") != "10.0.0.1:25565,10.0.0.1:25566,10.0.0.1:25567" {
		t.Fatalf("desired: %v", got)
	}

	// Notes: 256 ok, 257 refused; another server's allocation is 404.
	id := w.alloc("10.0.0.1", 25566)
	wantStatus(t, "notes", w.client(cookie, http.MethodPatch, srv, "/"+id, map[string]any{"notes": strings.Repeat("ä", 256)}), http.StatusOK, "")
	wantStatus(t, "notes 257", w.client(cookie, http.MethodPatch, srv, "/"+id, map[string]any{"notes": strings.Repeat("a", 257)}),
		http.StatusUnprocessableEntity, "validation_failed")
	wantStatus(t, "nested 404", w.client(cookie, http.MethodPatch, none, "/"+id, map[string]any{"notes": "x"}), http.StatusNotFound, "not_found")
	wantStatus(t, "free 404", w.client(cookie, http.MethodDelete, srv, "/"+w.alloc("10.0.0.1", 25570), nil), http.StatusNotFound, "not_found")

	// Set primary: generation bump and config_pending_restart while running.
	w.exec("UPDATE servers.servers SET runtime_state = 'running', observed_generation = generation WHERE id = $1", srv)
	g := w.gen(srv)
	wantStatus(t, "primary", w.client(cookie, http.MethodPost, srv, "/"+id+"/primary", nil), http.StatusOK, "")
	if w.gen(srv) != g+1 || w.primary(srv) != "10.0.0.1:25566" {
		t.Fatal("set primary did not bump the generation")
	}
	activitytest.AssertOne(t, w.p.Pool, genactivity.ServerAllocationPrimary, activitytest.Server(srv), activitytest.HasSubject("allocation", id), activitytest.Prop("port", 25566))
	if got := w.server(srv); got["config_pending_restart"] != true {
		t.Fatalf("config_pending_restart: %v", got["config_pending_restart"])
	}
	// Delete the primary: 409; a non-primary: notes cleared.
	wantStatus(t, "delete primary", w.client(cookie, http.MethodDelete, srv, "/"+id, nil), http.StatusConflict, "conflict")
	old := w.alloc("10.0.0.1", 25565)
	wantStatus(t, "notes old", w.client(cookie, http.MethodPatch, srv, "/"+old, map[string]any{"notes": "lobby"}), http.StatusOK, "")
	wantStatus(t, "delete", w.client(cookie, http.MethodDelete, srv, "/"+old, nil), http.StatusNoContent, "")
	if h := w.hold(old); h.Server != nil || h.Notes != nil {
		t.Fatalf("removed allocation: %+v", h)
	}
	activitytest.AssertOne(t, w.p.Pool, genactivity.ServerAllocationDelete, activitytest.Server(srv), activitytest.HasSubject("allocation", old),
		activitytest.Actor(genactivity.UserActor, owner.ID), activitytest.Props(map[string]any{"ip": "10.0.0.1", "port": 25565}))
	// Reuse: the freed 25565 is an existing free allocation in the range,
	// taken before a new one is created.
	w.exec("DELETE FROM platform.rate_counters")
	rowsBefore := w.countAllocs()
	res = add(srv)
	wantStatus(t, "re-add", res, http.StatusCreated, "")
	res.JSON(t, &a)
	if a.ID != old || w.countAllocs() != rowsBefore {
		t.Fatalf("reuse: got %s (%d), want %s without a new row", a.ID, a.Port, old)
	}
	// A removed allocation the running container still binds counts toward
	// the limit (D44): remove 25567 while held, then add at the limit.
	held := w.alloc("10.0.0.1", 25567)
	w.exec("UPDATE infra.allocations SET hold_server_id = $2, hold_state = 'running', hold_container_id = 'c' WHERE id = $1", held, srv)
	wantStatus(t, "remove held", w.client(cookie, http.MethodDelete, srv, "/"+held, nil), http.StatusNoContent, "")
	w.exec("DELETE FROM platform.rate_counters")
	wantStatus(t, "add while removed one is held", add(srv), http.StatusConflict, "allocation_limit_reached")
	w.exec("UPDATE infra.allocations SET hold_server_id = NULL, hold_state = NULL, hold_container_id = NULL WHERE id = $1", held)
	w.exec("DELETE FROM platform.rate_counters")
	wantStatus(t, "re-add after release", add(srv), http.StatusCreated, "")
	// Exhausted range: every port of 25565–25567 is assigned.
	wantStatus(t, "limit 4", w.build(srv, map[string]any{"allocation_limit": 4}), http.StatusOK, "")
	w.exec("DELETE FROM platform.rate_counters")
	wantStatus(t, "exhausted", add(srv), http.StatusConflict, "auto_allocation_unavailable")
}

// AC-14 (S-11, D68): two concurrent client adds at allocation_limit − 1:
// exactly one wins.
// AC: SPEC-0005 AC-14
func TestClientAddConcurrency(t *testing.T) {
	t.Parallel()
	w := newAW(t, nil)
	owner, cookie := w.user("owner")
	w.mustAllocs("10.0.0.1", "25565")
	wantStatus(t, "settings", w.settings(map[string]any{"auto_allocation": map[string]any{"enabled": true, "port_start": 25566, "port_end": 26000}}), http.StatusOK, "")
	srv := w.mustCreateWith(explicit(w.alloc("10.0.0.1", 25565)), map[string]any{"owner_id": owner.ID, "allocation_limit": 2})
	for round := range 10 {
		w.exec("DELETE FROM platform.rate_counters")
		var wg sync.WaitGroup
		res := make([]paneltest.Response, 2)
		for j := range res {
			wg.Go(func() { res[j] = w.client(cookie, http.MethodPost, srv, "", nil) })
		}
		wg.Wait()
		won := 0
		for _, r := range res {
			switch {
			case r.Status == http.StatusCreated:
				won++
			case r.Status == http.StatusConflict && r.Code() == "allocation_limit_reached":
			default:
				t.Fatalf("round %d: %d %s", round, r.Status, r.Body)
			}
		}
		if won != 1 || len(w.desired(srv)) != 2 {
			t.Fatalf("round %d: %d won, %v", round, won, w.desired(srv))
		}
		w.exec("UPDATE infra.allocations SET server_id = NULL, notes = NULL WHERE server_id = $1 AND port <> 25565", srv)
	}
}

// AC-59 (D67, D68): node capacity under the node lock at 3 999 counted
// allocations: two parallel builds, two client adds and create vs build
// each give one success and one 409 node_capacity_exceeded; a releasing
// hold counts.
// AC: SPEC-0005 AC-59
func TestNodeCapacity(t *testing.T) {
	t.Parallel()
	w := newAW(t, nil)
	owner, cookie := w.user("owner")
	w.mustAllocs("10.0.0.1", "25565")
	wantStatus(t, "settings", w.settings(map[string]any{"auto_allocation": map[string]any{"enabled": true, "port_start": 30000, "port_end": 30010}}), http.StatusOK, "")
	a := w.mustCreateWith(explicit(w.alloc("10.0.0.1", 25565)), map[string]any{"owner_id": owner.ID, "allocation_limit": 100})
	b := w.mustCreateWith(nil, map[string]any{"owner_id": owner.ID})
	// 3 998 more committed allocations: desired by a filler server and one
	// releasing hold without a desired holder.
	filler := w.mustCreateWith(nil, nil)
	w.exec(`INSERT INTO infra.allocations (id, node_id, ip, port, server_id, created_at)
		SELECT 'alloc_' || lpad(to_hex(g), 26, '0'), $1, '10.1.' || (g / 250) || '.' || (g % 250 + 1), 25565, $2, now()
		FROM generate_series(1, 3997) g`, w.d.NodeID, filler)
	w.exec(`INSERT INTO infra.allocations (id, node_id, ip, port, hold_server_id, hold_state, hold_container_id, created_at)
		VALUES ('alloc_`+strings.Repeat("z", 26)+`', $1, '10.2.0.1', 25565, $2, 'releasing', 'c', now())`, w.d.NodeID, filler)
	var n int
	_ = w.p.Pool.QueryRow(context.Background(), "SELECT count(*) FROM infra.allocations WHERE server_id IS NOT NULL OR hold_state IS NOT NULL").Scan(&n)
	if n != 3999 {
		t.Fatalf("setup: %d committed", n)
	}
	w.mustAllocs("10.0.0.1", "25566-25570")
	f1, f2 := w.alloc("10.0.0.1", 25566), w.alloc("10.0.0.1", 25567)

	race := func(what string, fns ...func() paneltest.Response) {
		t.Helper()
		var wg sync.WaitGroup
		res := make([]paneltest.Response, len(fns))
		for i, fn := range fns {
			wg.Go(func() { res[i] = fn() })
		}
		wg.Wait()
		ok, full := 0, 0
		for _, r := range res {
			switch {
			case r.Status/100 == 2:
				ok++
			case r.Status == http.StatusConflict && r.Code() == "node_capacity_exceeded":
				full++
			default:
				t.Fatalf("%s: %d %s", what, r.Status, r.Body)
			}
		}
		if ok != 1 || full != 1 {
			t.Fatalf("%s: %d ok, %d full", what, ok, full)
		}
	}
	reset := func() {
		w.exec("UPDATE servers.servers SET primary_allocation_id = NULL WHERE id <> $1", a)
		w.exec("UPDATE infra.allocations SET server_id = NULL, notes = NULL WHERE node_id = $1 AND ip = '10.0.0.1' AND port <> 25565", w.d.NodeID)
		w.exec("DELETE FROM infra.allocations WHERE ip = '10.0.0.1' AND port >= 30000")
		w.exec("DELETE FROM platform.rate_counters")
	}
	race("two builds",
		func() paneltest.Response { return w.build(a, map[string]any{"add_ids": []string{f1}}) },
		func() paneltest.Response {
			return w.build(b, map[string]any{"add_ids": []string{f2}, "primary_id": f2})
		})
	reset()
	other, otherCookie := w.user("other")
	c := w.mustCreateWith(explicit(w.alloc("10.0.0.1", 25570)), map[string]any{"owner_id": other.ID, "allocation_limit": 100})
	// c took the last slot; free one for the client race.
	w.exec("UPDATE servers.servers SET primary_allocation_id = NULL WHERE id = $1", filler)
	w.exec("UPDATE infra.allocations SET server_id = NULL WHERE id = (SELECT id FROM infra.allocations WHERE server_id = $1 ORDER BY id LIMIT 1)", filler)
	race("two client adds",
		func() paneltest.Response { return w.client(cookie, http.MethodPost, a, "", nil) },
		func() paneltest.Response { return w.client(otherCookie, http.MethodPost, c, "", nil) })
	reset()
	// Back to 3 999: the filler takes its slot again.
	w.exec("UPDATE infra.allocations SET server_id = $1 WHERE id = (SELECT id FROM infra.allocations WHERE server_id IS NULL AND ip LIKE '10.1.%' LIMIT 1)", filler)
	race("create vs build",
		func() paneltest.Response { return w.createWith(explicit(f1), nil) },
		func() paneltest.Response { return w.build(a, map[string]any{"add_ids": []string{f2}}) })
}

// AC-44 (D45): the composite foreign key order against PostgreSQL. Each
// path succeeds in the specified order and fails at the statement (not at
// commit) in the wrong order.
// AC: SPEC-0005 AC-44
func TestPrimaryForeignKeyOrder(t *testing.T) {
	t.Parallel()
	w := newAW(t, nil)
	w.mustAllocs("10.0.0.1", "25565-25567")
	srv := w.mustCreateWith(explicit(w.alloc("10.0.0.1", 25565), w.alloc("10.0.0.1", 25566)), nil)
	a1, a2, a3 := w.alloc("10.0.0.1", 25565), w.alloc("10.0.0.1", 25566), w.alloc("10.0.0.1", 25567)
	ctx := context.Background()
	fk := func(what string, stmts ...string) {
		t.Helper()
		tx, err := w.p.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		for i, s := range stmts {
			_, err := tx.Exec(ctx, s)
			last := i == len(stmts)-1
			var pg *pgconn.PgError
			switch {
			case last && (!errors.As(err, &pg) || pg.Code != "23503"):
				t.Fatalf("%s: statement %q did not fail with a foreign key violation: %v", what, s, err)
			case !last && err != nil:
				t.Fatalf("%s: %q: %v", what, s, err)
			}
		}
	}
	ok := func(what string, stmts ...string) {
		t.Helper()
		err := pgx.BeginFunc(ctx, w.p.Pool, func(tx pgx.Tx) error {
			for _, s := range stmts {
				if _, err := tx.Exec(ctx, s); err != nil {
					return fmt.Errorf("%q: %w", s, err)
				}
			}
			return errors.New("rollback")
		})
		if err == nil || err.Error() != "rollback" {
			t.Fatalf("%s: %v", what, err)
		}
	}
	q := func(s string, args ...any) string {
		for _, a := range args {
			s = strings.Replace(s, "?", "'"+fmt.Sprint(a)+"'", 1)
		}
		return s
	}
	// Create: primary set before the allocation is the server's fails.
	fk("primary of a free allocation", q("UPDATE servers.servers SET primary_allocation_id = ? WHERE id = ?", a3, srv))
	ok("create order", q("UPDATE infra.allocations SET server_id = ? WHERE id = ?", srv, a3), q("UPDATE servers.servers SET primary_allocation_id = ? WHERE id = ?", a3, srv))
	// Primary switch between two own allocations.
	ok("switch", q("UPDATE servers.servers SET primary_allocation_id = ? WHERE id = ?", a2, srv))
	// Release of the primary before moving it fails at the statement.
	fk("release primary first", q("UPDATE infra.allocations SET server_id = NULL WHERE id = ?", a1))
	ok("release order", q("UPDATE servers.servers SET primary_allocation_id = ? WHERE id = ?", a2, srv), q("UPDATE infra.allocations SET server_id = NULL WHERE id = ?", a1))
	// Remove all: primary NULL first.
	ok("remove all", q("UPDATE servers.servers SET primary_allocation_id = NULL WHERE id = ?", srv),
		q("UPDATE infra.allocations SET server_id = NULL WHERE server_id = ?", srv))
	fk("remove all wrong order", q("UPDATE infra.allocations SET server_id = NULL WHERE server_id = ?", srv))
	// Delete: the allocations' desired holder must go before the server row.
	ok("delete order", q("UPDATE servers.servers SET primary_allocation_id = NULL WHERE id = ?", srv),
		q("UPDATE infra.allocations SET server_id = NULL, notes = NULL, hold_server_id = NULL, hold_state = NULL WHERE server_id = ?", srv))
	fk("delete server first", q("UPDATE servers.servers SET primary_allocation_id = NULL WHERE id = ?", srv),
		q("DELETE FROM servers.commands WHERE server_id = ?", srv), q("DELETE FROM servers.server_variables WHERE server_id = ?", srv),
		q("DELETE FROM servers.servers WHERE id = ?", srv))
	// The API's own paths keep the order: create, switch, remove-all.
	wantStatus(t, "api switch", w.build(srv, map[string]any{"primary_id": a2}), http.StatusOK, "")
	wantStatus(t, "api remove all", w.build(srv, map[string]any{"remove_ids": []string{a1, a2}}), http.StatusOK, "")
}

// AC-15 (§ Behavior 2.5, S-07): the spec stays ≤ 1 MiB with 100
// allocations and carries suspended.
// AC: SPEC-0005 AC-15
func TestSpecSizeWithAllocations(t *testing.T) {
	t.Parallel()
	w := newAW(t, nil)
	w.mustAllocs("2001:db8:ffff:ffff:ffff:ffff:ffff:0/121", "25565")
	w.d.SystemInfo.BridgeIpv6 = true
	w.mustHello(nil)
	srv := w.mustCreateWith(auto(nil, nil, nil, false, 20), nil)
	var add []string
	rows, _ := w.p.Pool.Query(context.Background(), "SELECT id FROM infra.allocations WHERE server_id IS NULL ORDER BY id LIMIT 80")
	for rows.Next() {
		var id string
		_ = rows.Scan(&id)
		add = append(add, id)
	}
	rows.Close()
	wantStatus(t, "build to 100", w.build(srv, map[string]any{"add_ids": add}), http.StatusOK, "")
	w.exec("UPDATE servers.servers SET suspended_at = now() WHERE id = $1", srv)
	spec := w.spec(srv)
	if len(spec.GetPorts()) != 100 || !spec.GetSuspended() || proto.Size(spec) > 1<<20 {
		t.Fatalf("spec: %d ports, suspended %v, %d bytes", len(spec.GetPorts()), spec.GetSuspended(), proto.Size(spec))
	}
	wantStatus(t, "101", w.build(srv, map[string]any{"add_ids": []string{w.alloc("2001:db8:ffff:ffff:ffff:ffff:ffff:7f", 25565)}}),
		http.StatusUnprocessableEntity, "validation_failed")
}

// AC-15 (D3, D34, D40): Hello v1.3 is refused with conflict; v1.4 stores
// bridge_ipv6 and api_port; an api_port of 0 is invalid.
// AC: SPEC-0005 AC-15
func TestHelloNetworkFacts(t *testing.T) {
	t.Parallel()
	w := newAW(t, func(s *daemonv1.SystemInfo) { s.ApiPort, s.BridgeIpv6 = 9443, true })
	var v6 *bool
	var port *int32
	if err := w.p.Pool.QueryRow(context.Background(), "SELECT bridge_ipv6, api_port FROM infra.nodes WHERE id = $1", w.d.NodeID).Scan(&v6, &port); err != nil ||
		v6 == nil || !*v6 || port == nil || *port != 9443 {
		t.Fatalf("stored facts: %v %v %v", v6, port, err)
	}
	_, err := w.hello(func(r *daemonv1.HelloRequest) { r.ContractVersion = "v1.3" })
	if paneltest.ErrorCode(err) != "conflict" {
		t.Fatalf("v1.3: %v", err)
	}
	_, err = w.hello(func(r *daemonv1.HelloRequest) { r.System = proto.CloneOf(r.GetSystem()); r.System.ApiPort = 0 })
	if paneltest.ErrorCode(err) != "validation_failed" {
		t.Fatalf("api_port 0: %v", err)
	}
	// The API port is refused for allocations (T-C10).
	wantStatus(t, "api port", w.nodeAllocs("10.0.0.1", "9443"), http.StatusUnprocessableEntity, "validation_failed")
}
