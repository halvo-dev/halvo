package servers_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/netip"
	"strings"
	"sync"
	"testing"

	genactivity "github.com/halvo/halvo/gen/activity"
	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/activity/activitytest"
	"github.com/halvo/halvo/internal/panel/paneltest"
)

// TASK-0211 AC-01: the first server must publish a game port without a
// separate node-allocation or server-allocation request (audit J-04).
func TestFirstNodeServerGetsDefaultGamePort(t *testing.T) {
	t.Parallel()
	w := &aw{rw: newRW(t, paneltest.System(), paneltest.Options{})}
	if got := w.countAllocs(); got != 36 {
		t.Fatalf("first Hello seeded %d allocations, want 36", got)
	}
	srv := w.mustCreateWith(auto(nil, nil, nil, false, 1), nil)
	spec := w.spec(srv)
	if len(spec.GetPorts()) != 1 || !spec.GetPorts()[0].GetPrimary() || spec.GetPorts()[0].GetHostPort() != 25565 || spec.GetPorts()[0].GetContainerPort() != spec.GetContainerPort() {
		t.Fatalf("first server has no primary game binding: %v", spec.GetPorts())
	}
	w.d.MustHello(t)
	if got := w.countAllocs(); got != 36 {
		t.Fatalf("reconnect changed allocations: %d", got)
	}
	second := w.mustCreateWith(auto(nil, nil, nil, false, 1), nil)
	if got := w.primary(second); got != "127.0.0.1:25566" {
		t.Fatalf("second server primary %s, want the next free port", got)
	}
	var enabled bool
	if err := w.p.Pool.QueryRow(context.Background(), "SELECT auto_allocation_enabled FROM infra.nodes WHERE id=$1", w.d.NodeID).Scan(&enabled); err != nil || enabled {
		t.Fatalf("client self-service must remain disabled: enabled=%v err=%v", enabled, err)
	}
	// Deleted defaults are a durable operator choice, including across a
	// fresh enrollment. There are no servers left on this separate node.
	d := w.p.EnrollNode("removed-defaults")
	d.MustHello(t)
	w.exec("DELETE FROM infra.allocations WHERE node_id=$1", d.NodeID)
	enr, err := w.p.App.Infra.IssueEnrollmentToken(context.Background(), d.NodeID)
	if err != nil {
		t.Fatal(err)
	}
	d, _, err = w.p.EnrollWith(enr.Token)
	if err != nil {
		t.Fatal(err)
	}
	d.MustHello(t)
	var count int
	if err := w.p.Pool.QueryRow(context.Background(), "SELECT count(*) FROM infra.allocations WHERE node_id=$1", d.NodeID).Scan(&count); err != nil || count != 0 {
		t.Fatalf("re-enrollment reseeded deleted defaults: count=%d err=%v", count, err)
	}
}

// TASK-0211 AC-02: reuse D2/D3 validation, keep a configured pool and
// range, and avoid network resolution inside the Hello transaction.
func TestDefaultAllocationPoolRules(t *testing.T) {
	t.Parallel()
	w := newAW(t, nil)
	for _, tc := range []struct {
		name, publicURL, ip string
		custom, existing    bool
		count, first        int
	}{
		{"hostname", "https://node.example.test:8443", "0.0.0.0", false, false, 34, 25567},
		{"ipv6", "https://[2001:db8::7]:8443", "2001:db8::7", false, false, 34, 25567},
		{"custom-range", "https://192.0.2.7:8443", "192.0.2.7", true, false, 3, 27000},
		{"existing-pool", "https://192.0.2.7:8443", "10.0.0.7", false, true, 1, 30000},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := w.p.EnrollNode(tc.name)
			w.exec("UPDATE infra.nodes SET public_url=$2 WHERE id=$1", d.NodeID, tc.publicURL)
			if tc.custom {
				w.exec("UPDATE infra.nodes SET auto_allocation_port_start=27000,auto_allocation_port_end=27002 WHERE id=$1", d.NodeID)
			}
			if tc.existing {
				res := w.p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/application/nodes/" + d.NodeID + "/allocations", Cookie: w.admin,
					Body: map[string]any{"ip": tc.ip, "ports": []string{"30000"}, "alias": nil}})
				wantStatus(t, "custom pool before Hello", res, http.StatusCreated, "")
			}
			d.SystemInfo = paneltest.System()
			d.SystemInfo.ApiPort = 25565
			d.SystemInfo.BridgeIpv6 = true
			if _, err := d.HelloWith(&daemonv1.SftpInfo{Port: 25566, HostKeyFingerprint: "SHA256:AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"}, 0); err != nil {
				t.Fatal(err)
			}
			var count, first int
			var ip string
			if err := w.p.Pool.QueryRow(context.Background(), "SELECT count(*),min(port),min(ip) FROM infra.allocations WHERE node_id=$1", d.NodeID).Scan(&count, &first, &ip); err != nil {
				t.Fatal(err)
			}
			if count != tc.count || first != tc.first || ip != tc.ip {
				t.Fatalf("pool count=%d first=%s:%d, want count=%d first=%s:%d", count, ip, first, tc.count, tc.ip, tc.first)
			}
		})
	}
}

type createResult struct {
	Created int `json:"created"`
	Skipped int `json:"skipped"`
}

func (w *aw) countAllocs() int {
	w.t.Helper()
	var n int
	if err := w.p.Pool.QueryRow(context.Background(), "SELECT count(*) FROM infra.allocations WHERE node_id = $1", w.d.NodeID).Scan(&n); err != nil {
		w.t.Fatal(err)
	}
	return n
}

// fieldPointers returns the pointers of a 422 problem.
func fieldPointers(t *testing.T, res paneltest.Response) []string {
	t.Helper()
	var p struct {
		Errors []struct {
			Pointer string `json:"pointer"`
		} `json:"errors"`
	}
	res.JSON(t, &p)
	out := make([]string, 0, len(p.Errors))
	for _, e := range p.Errors {
		out = append(out, e.Pointer)
	}
	return out
}

// AC-11 (SPEC-0005 § Behavior 1.2, D2, D3, T-C10, S-12): addresses, CIDRs
// and hostnames, the address and port rules, the daemon ports, duplicates.
// AC: SPEC-0005 AC-11
func TestNodeAllocationCreateRules(t *testing.T) {
	t.Parallel()
	w := newAW(t, func(s *daemonv1.SystemInfo) { s.ApiPort = 8443 })
	if _, err := w.d.HelloWith(&daemonv1.SftpInfo{Port: 2022, HostKeyFingerprint: "SHA256:AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"}, 0); err != nil {
		t.Fatal(err)
	}
	w.res.hosts["play.example.test"] = []netip.Addr{netip.MustParseAddr("203.0.113.7"), netip.MustParseAddr("2001:db8::7")}
	w.res.hosts["loop.example.test"] = []netip.Addr{netip.MustParseAddr("127.0.0.1"), netip.MustParseAddr("::1")}
	w.res.hosts["many.example.test"] = func() []netip.Addr {
		var out []netip.Addr
		for i := range 17 {
			out = append(out, netip.AddrFrom4([4]byte{198, 51, 100, byte(i + 1)}))
		}
		return out
	}()

	ok := []struct {
		ip      string
		ports   []string
		created int
	}{
		{"203.0.113.5", []string{"1024", "65535"}, 2},
		{"10.0.0.0/25", []string{"25565"}, 128},
		{"2001:db8:1::/121", []string{"25565"}, 128},
		{"127.0.0.2", []string{"25565-25570"}, 6},
		{"100.64.0.1", []string{"25565"}, 1},
		{"2001:DB8::5", []string{"25565"}, 1}, // stored canonical
	}
	for _, c := range ok {
		res := w.nodeAllocs(c.ip, c.ports...)
		var r createResult
		if res.Status != http.StatusCreated {
			t.Fatalf("%s %v: %d %s", c.ip, c.ports, res.Status, res.Body)
		}
		res.JSON(t, &r)
		if r.Created != c.created || r.Skipped != 0 {
			t.Fatalf("%s %v: %+v, want %d created", c.ip, c.ports, r, c.created)
		}
	}
	w.alloc("2001:db8::5", 25565) // canonical text

	// Hostname: resolved once, both addresses, alias = the hostname.
	res := w.nodeAllocs("play.example.test", "25600")
	wantStatus(t, "hostname", res, http.StatusCreated, "")
	var alias *string
	if err := w.p.Pool.QueryRow(context.Background(), "SELECT alias FROM infra.allocations WHERE ip = '2001:db8::7' AND port = 25600").Scan(&alias); err != nil ||
		str(alias) != "play.example.test" {
		t.Fatalf("hostname alias %s %v", str(alias), err)
	}
	w.alloc("203.0.113.7", 25600)

	// Duplicates are skipped and counted.
	res = w.nodeAllocs("127.0.0.2", "25565-25571")
	var r createResult
	res.JSON(t, &r)
	if res.Status != http.StatusCreated || r.Created != 1 || r.Skipped != 6 {
		t.Fatalf("duplicates: %d %s", res.Status, res.Body)
	}

	before := w.countAllocs()
	bad := []struct {
		ip      string
		ports   []string
		pointer string
	}{
		{"::1", []string{"25565"}, "/ip"},
		{"fe80::1", []string{"25565"}, "/ip"},
		{"169.254.1.1", []string{"25565"}, "/ip"},
		{"224.0.0.1", []string{"25565"}, "/ip"},
		{"ff02::1", []string{"25565"}, "/ip"},
		{"::ffff:10.0.0.1", []string{"25565"}, "/ip"},
		{"fe80::1%eth0", []string{"25565"}, "/ip"},
		{"0.1.2.3", []string{"25565"}, "/ip"},
		{"255.255.255.255", []string{"25565"}, "/ip"},
		{"10.0.0.0/24", []string{"25565"}, "/ip"},
		{"2001:db8::/120", []string{"25565"}, "/ip"},
		{"loop.example.test", []string{"25565"}, "/ip"},
		{"many.example.test", []string{"25565"}, "/ip"},
		{"unknown.example.test", []string{"25565"}, "/ip"},
		{"bad_host!", []string{"25565"}, "/ip"},
		{"10.1.0.1", []string{"1023"}, "/ports/0"},
		{"10.1.0.1", []string{"65536"}, "/ports/0"},
		{"10.1.0.1", []string{"30000-31000"}, "/ports/0"}, // 1001 ports
		{"10.1.0.1", []string{"25566-25565"}, "/ports/0"},
		{"10.1.0.1", []string{"abc"}, "/ports/0"},
		{"10.1.0.1", []string{"25565", "8443"}, "/ports/1"},               // daemon API port (T-C10)
		{"10.1.0.1", []string{"2000-2100"}, "/ports/0"},                   // SFTP port 2022
		{"10.0.1.0/25", []string{"20000-20999", "21000-21078"}, "/ports"}, // 128 × 1079 > 10 000
	}
	for _, c := range bad {
		res := w.nodeAllocs(c.ip, c.ports...)
		if res.Status != http.StatusUnprocessableEntity {
			t.Fatalf("%s %v: %d %s, want 422", c.ip, c.ports, res.Status, res.Body)
		}
		if ptrs := fieldPointers(t, res); len(ptrs) != 1 || ptrs[0] != c.pointer {
			t.Fatalf("%s %v: pointers %v, want %s", c.ip, c.ports, ptrs, c.pointer)
		}
	}
	// 65 entries are refused by the schema bound.
	many := make([]string, 65)
	for i := range many {
		many[i] = fmt.Sprint(40000 + i)
	}
	wantStatus(t, "65 entries", w.nodeAllocs("10.1.0.1", many...), http.StatusUnprocessableEntity, "validation_failed")
	if after := w.countAllocs(); after != before {
		t.Fatalf("a refused request inserted rows: %d → %d", before, after)
	}
}

// AC-11 (D4): a port is on the wildcard or on concrete addresses of one
// family, never both; each way and within one family only.
// AC: SPEC-0005 AC-11
func TestNodeAllocationWildcardExclusivity(t *testing.T) {
	t.Parallel()
	w := newAW(t, nil)
	w.mustAllocs("0.0.0.0", "25565")
	wantStatus(t, "concrete after wildcard", w.nodeAllocs("10.0.0.1", "25565"), http.StatusConflict, "allocation_conflict")
	w.mustAllocs("10.0.0.1", "25566")
	wantStatus(t, "wildcard after concrete", w.nodeAllocs("0.0.0.0", "25566"), http.StatusConflict, "allocation_conflict")
	// The other family is independent.
	w.mustAllocs("2001:db8::1", "25565")
	w.mustAllocs("::", "25566")
	wantStatus(t, "v6 concrete after v6 wildcard", w.nodeAllocs("2001:db8::2", "25566"), http.StatusConflict, "allocation_conflict")
}

// AC-11 (D4, S-11): two concurrent creates, one wildcard and one concrete of
// the same port, serialize on the node row: exactly one wins.
// AC: SPEC-0005 AC-11
func TestNodeAllocationWildcardConcurrency(t *testing.T) {
	t.Parallel()
	w := newAW(t, nil)
	for i := range 20 {
		port := fmt.Sprint(30000 + i)
		var wg sync.WaitGroup
		statuses := make([]int, 2)
		for j, ip := range []string{"0.0.0.0", "10.0.0.1"} {
			wg.Go(func() { statuses[j] = w.nodeAllocs(ip, port).Status })
		}
		wg.Wait()
		created := 0
		for _, s := range statuses {
			switch s {
			case http.StatusCreated:
				created++
			case http.StatusConflict:
			default:
				t.Fatalf("round %d: status %d", i, s)
			}
		}
		var n int
		if err := w.p.Pool.QueryRow(context.Background(), "SELECT count(*) FROM infra.allocations WHERE port = $1", 30000+i).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if created != 1 || n != 1 {
			t.Fatalf("round %d: %d created, %d rows", i, created, n)
		}
	}
}

type allocList struct {
	Data []struct {
		ID         string  `json:"id"`
		IP         string  `json:"ip"`
		Port       int     `json:"port"`
		ServerID   *string `json:"server_id"`
		ServerName *string `json:"server_name"`
		HeldBy     *string `json:"held_by_server_id"`
		Primary    bool    `json:"primary"`
	} `json:"data"`
	NextCursor *string `json:"next_cursor"`
}

func (w *aw) list(query string) allocList {
	w.t.Helper()
	res := w.p.Do(paneltest.Request{Method: http.MethodGet, Path: "/api/application/nodes/" + w.d.NodeID + "/allocations" + query, Cookie: w.admin})
	if res.Status != http.StatusOK {
		w.t.Fatalf("list %s: %d %s", query, res.Status, res.Body)
	}
	var l allocList
	res.JSON(w.t, &l)
	return l
}

// AC-11 (§ Behavior 1.1, 1.3, 1.4, D44): list filters and keyset pagination
// by (ip, port), alias update, single and bulk delete all or nothing with
// the conflicts extension, delete by address.
// AC: SPEC-0005 AC-11
func TestNodeAllocationListAndDelete(t *testing.T) {
	t.Parallel()
	w := newAW(t, nil)
	w.mustAllocs("10.0.0.10", "25565-25569")
	w.mustAllocs("10.0.0.9", "25565-25566")
	w.mustAllocs("2001:db8::1", "25565")
	srv := w.mustCreateWith(explicit(w.alloc("10.0.0.10", 25565)), nil)

	all := w.list("")
	if len(all.Data) != 8 || all.Data[0].IP != "10.0.0.9" || all.Data[2].IP != "10.0.0.10" || all.Data[7].IP != "2001:db8::1" {
		t.Fatalf("order by address: %+v", all.Data)
	}
	if d := all.Data[2]; str(d.ServerID) != srv || str(d.ServerName) != "s" || !d.Primary {
		t.Fatalf("assigned item: %+v", d)
	}
	// Keyset pages of 3.
	var seen []string
	q := "?limit=3"
	for {
		page := w.list(q)
		for _, d := range page.Data {
			seen = append(seen, fmt.Sprintf("%s:%d", d.IP, d.Port))
		}
		if page.NextCursor == nil {
			break
		}
		q = "?limit=3&cursor=" + *page.NextCursor
	}
	if len(seen) != 8 || seen[0] != "10.0.0.9:25565" || seen[7] != "2001:db8::1:25565" {
		t.Fatalf("pages: %v", seen)
	}
	if l := w.list("?ip=10.0.0.9"); len(l.Data) != 2 {
		t.Fatalf("ip filter: %+v", l.Data)
	}
	if l := w.list("?port=25566"); len(l.Data) != 2 {
		t.Fatalf("port filter: %+v", l.Data)
	}
	if l := w.list("?assigned=true"); len(l.Data) != 1 {
		t.Fatalf("assigned filter: %+v", l.Data)
	}
	if l := w.list("?assigned=false"); len(l.Data) != 7 {
		t.Fatalf("unassigned filter: %+v", l.Data)
	}
	wantStatus(t, "bad cursor", w.p.Do(paneltest.Request{Method: http.MethodGet, Cookie: w.admin,
		Path: "/api/application/nodes/" + w.d.NodeID + "/allocations?cursor=eHh4"}), http.StatusUnprocessableEntity, "validation_failed")

	// Alias.
	id := w.alloc("10.0.0.9", 25565)
	res := w.p.Do(paneltest.Request{Method: http.MethodPatch, Path: "/api/application/nodes/" + w.d.NodeID + "/allocations/" + id, Cookie: w.admin,
		Body: map[string]any{"alias": "lobby.example"}})
	wantStatus(t, "alias", res, http.StatusOK, "")
	wantStatus(t, "alias control", w.p.Do(paneltest.Request{Method: http.MethodPatch, Path: "/api/application/nodes/" + w.d.NodeID + "/allocations/" + id,
		Cookie: w.admin, Body: map[string]any{"alias": "a\nb"}}), http.StatusUnprocessableEntity, "validation_failed")

	del := func(id string) paneltest.Response {
		return w.p.Do(paneltest.Request{Method: http.MethodDelete, Path: "/api/application/nodes/" + w.d.NodeID + "/allocations/" + id, Cookie: w.admin})
	}
	bulk := func(body map[string]any) paneltest.Response {
		return w.p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/application/nodes/" + w.d.NodeID + "/allocations/delete", Cookie: w.admin, Body: body})
	}
	assigned := w.alloc("10.0.0.10", 25565)
	wantStatus(t, "delete assigned", del(assigned), http.StatusConflict, "allocation_in_use")
	// A held (no longer desired) allocation is in use too (D44).
	held := w.alloc("10.0.0.10", 25566)
	w.exec("UPDATE infra.allocations SET hold_server_id = $2, hold_state = 'releasing' WHERE id = $1", held, srv)
	wantStatus(t, "delete held", del(held), http.StatusConflict, "allocation_in_use")

	free := w.alloc("10.0.0.10", 25567)
	res = bulk(map[string]any{"ids": []string{free, assigned, held}, "ip": nil})
	wantStatus(t, "bulk with in-use", res, http.StatusConflict, "allocation_in_use")
	var p struct {
		Conflicts []string `json:"conflicts"`
	}
	_ = json.Unmarshal(res.Body, &p)
	if len(p.Conflicts) != 2 || !strings.Contains(strings.Join(p.Conflicts, ","), assigned) || !strings.Contains(strings.Join(p.Conflicts, ","), held) {
		t.Fatalf("conflicts extension: %s", res.Body)
	}
	if w.hold(free).Server != nil || len(w.list("?ip=10.0.0.10").Data) != 5 {
		t.Fatal("bulk delete was not all or nothing")
	}
	wantStatus(t, "bulk both", bulk(map[string]any{"ids": []string{free}, "ip": "10.0.0.9"}), http.StatusUnprocessableEntity, "validation_failed")
	wantStatus(t, "bulk neither", bulk(map[string]any{"ids": nil, "ip": nil}), http.StatusUnprocessableEntity, "validation_failed")
	res = bulk(map[string]any{"ids": []string{free}, "ip": nil})
	wantStatus(t, "bulk free", res, http.StatusOK, "")
	res = bulk(map[string]any{"ids": nil, "ip": "10.0.0.9"})
	var d struct {
		Deleted int `json:"deleted"`
	}
	res.JSON(t, &d)
	if res.Status != http.StatusOK || d.Deleted != 2 {
		t.Fatalf("delete by ip: %d %s", res.Status, res.Body)
	}
	wantStatus(t, "delete by ip in use", bulk(map[string]any{"ids": nil, "ip": "10.0.0.10"}), http.StatusConflict, "allocation_in_use")
	wantStatus(t, "single delete", del(w.alloc("2001:db8::1", 25565)), http.StatusNoContent, "")
	// SPEC-0008 D5, D7: creates, the alias and the deletes as one event
	// per request with the node; nothing for the refused ones.
	node := activitytest.HasSubject("node", w.d.NodeID)
	activitytest.AssertOne(t, w.p.Pool, genactivity.AdminAllocationCreate, node, activitytest.Actor(genactivity.UserActor, w.root.ID),
		activitytest.Props(map[string]any{"ip": "10.0.0.10", "port_count": 5}))
	activitytest.AssertOne(t, w.p.Pool, genactivity.AdminAllocationUpdate, node, activitytest.HasSubject("allocation", id), activitytest.Props(map[string]any{"changed": []string{"alias"}}))
	activitytest.AssertOne(t, w.p.Pool, genactivity.AdminAllocationDelete, node, activitytest.Props(map[string]any{"count": 2}))
	if n := activitytest.Count(t, w.p.Pool, genactivity.AdminAllocationDelete, node, activitytest.Props(map[string]any{"count": 1})); n != 2 {
		t.Fatalf("%d single deletes recorded, want 2 (bulk of one, single)", n)
	}
	wantStatus(t, "unknown", del(w.alloc("10.0.0.10", 25568)[:6]+strings.Repeat("0", 26)), http.StatusNotFound, "not_found")
}
