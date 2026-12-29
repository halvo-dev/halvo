package servers_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/servers/store"
)

// portRanges are deploy.port_ranges of pairs start, end.
func portRanges(bounds ...int) []map[string]int {
	out := []map[string]int{}
	for pair := range slices.Chunk(bounds, 2) {
		out = append(out, map[string]int{"start": pair[0], "end": pair[1]})
	}
	return out
}

func inRanges(bounds ...int) map[string]any {
	return map[string]any{"tags": []string{"eu"}, "port_ranges": portRanges(bounds...)}
}

// SPEC-0017 D8: a deployment takes the lowest free allocation whose port is in
// any of the ranges. Their order has no meaning, overlapping ones count once,
// and a port next to a range stays free.
//
// Task: TASK-0535 AC-03
func TestDeployPortRanges(t *testing.T) {
	t.Parallel()
	w := newDW(t)
	big := w.node("big", 16384, []string{"eu"}, "192.0.2.1", "25565")
	a := w.node("a", 8192, []string{"eu"}, "192.0.2.2", "25589", "25600", "25611", "30000", "40000")
	for i, c := range []struct {
		ranges []int
		port   int
	}{
		{[]int{30000, 30010, 25590, 25610}, 25600},
		{[]int{30000, 30010, 25590, 25610}, 30000},
		{[]int{39000, 41000, 40000, 40000, 39500, 45000, 41001, 65535}, 40000},
		{[]int{25611, 25611, 1024, 1024}, 25611},
	} {
		if got := w.mustDeploy(w.admin, "ranges", 512, inRanges(c.ranges...)); got.NodeID != a.NodeID || w.primaryPort(got.ID) != c.port {
			t.Fatalf("%d: %v gave port %d on %s, want %d", i, c.ranges, w.primaryPort(got.ID), got.NodeID, c.port)
		}
	}
	w.wantNoNode(w.create(w.admin, deployBody("full", 512, inRanges(25590, 25610, 25612, 65535))),
		map[string]string{big.NodeID: "allocation_unavailable", a.NodeID: "allocation_unavailable"})
	if got := w.mustDeploy(w.admin, "rest", 512, inRanges(25580, 25589)); w.primaryPort(got.ID) != 25589 {
		t.Fatalf("port %d, want 25589", w.primaryPort(got.ID))
	}

	// dedicated_ip: an address in use is passed over, although it has a free
	// port in the ranges.
	d := w.node("d", 32768, []string{"dedicated"}, "192.0.2.3", "26000", "26001")
	okStatus(t, "second address", w.p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/application/nodes/" + d.NodeID + "/allocations", Cookie: w.admin,
		Body: map[string]any{"ip": "192.0.2.4", "ports": []string{"27000", "28000"}, "alias": nil}}), http.StatusCreated)
	own := map[string]any{"tags": []string{"dedicated"}, "dedicated_ip": true, "port_ranges": portRanges(27500, 29000, 26000, 26500)}
	for _, port := range []int{26000, 28000} {
		if got := w.mustDeploy(w.admin, "dedicated", 512, own); w.primaryPort(got.ID) != port {
			t.Fatalf("port %d, want %d", w.primaryPort(got.ID), port)
		}
	}
	w.wantNoNode(w.create(w.admin, deployBody("no address", 512, own)), map[string]string{d.NodeID: "allocation_unavailable"})
}

// The list is bounded and excludes port_range; a bad range is an error at its
// place, and nothing is created.
//
// Task: TASK-0535 AC-03
func TestDeployPortRangesAreValidated(t *testing.T) {
	t.Parallel()
	w := newDW(t)
	w.node("a", 4096, []string{"eu"}, "192.0.2.1", "25565")
	many := func(n int) []map[string]int {
		var bounds []int
		for i := range n {
			bounds = append(bounds, 25565+2*i, 25565+2*i)
		}
		return portRanges(bounds...)
	}
	const at = "/deploy/port_ranges"
	for _, c := range []struct {
		name, pointer string
		ranges        any
	}{
		{"none", at, []any{}},
		{"null", at, nil},
		{"no list", at, map[string]int{"start": 25565, "end": 25565}},
		{"17 ranges", at, many(17)},
		{"end before start", at + "/1", portRanges(25565, 25565, 25571, 25570)},
		{"port below 1024", at + "/0/start", portRanges(1023, 25565)},
		{"port over 65535", at + "/0/end", portRanges(25565, 65536)},
		{"missing end", at + "/0/end", []any{map[string]int{"start": 25565}}},
		{"text", at + "/0", []any{"25565-25570"}},
		{"unknown member", at + "/0/step", []any{map[string]int{"start": 25565, "end": 25570, "step": 2}}},
	} {
		res := w.create(w.admin, deployBody("s", 512, map[string]any{"tags": []string{"eu"}, "port_ranges": c.ranges}))
		wantStatus(t, c.name, res, http.StatusUnprocessableEntity, "validation_failed")
		wantPointer(t, res, c.pointer)
	}
	both := inRanges(25565, 25565)
	both["port_range"] = map[string]int{"start": 25565, "end": 25565}
	res := w.create(w.admin, deployBody("both", 512, both))
	wantStatus(t, "both", res, http.StatusUnprocessableEntity, "validation_failed")
	wantPointer(t, res, at)
	w.mustDeploy(w.admin, "16 ranges", 512, map[string]any{"tags": []string{"eu"}, "port_ranges": many(16)})
	var names []string
	if err := w.p.Pool.QueryRow(t.Context(), `SELECT array_agg(name) FROM servers.servers`).Scan(&names); err != nil || !slices.Equal(names, []string{"16 ranges"}) {
		t.Fatalf("servers %v, %v", names, err)
	}
}

// S-11: two deployments at the same time never get the same allocation. With
// two free ports in the ranges both succeed, with one of them left exactly one
// does.
//
// Task: TASK-0535 AC-03
func TestDeployPortRangesRace(t *testing.T) {
	t.Parallel()
	w := newDW(t)
	w.node("a", 16384, []string{"eu"}, "192.0.2.1", "25565", "26000", "30000", "35000")
	w.node("b", 8192, []string{"eu"}, "192.0.2.2", "25565", "35000")
	race := func() (got []int) {
		t.Helper()
		results := make([]paneltest.Response, 2)
		start := make(chan struct{})
		var wg sync.WaitGroup
		for i := range results {
			wg.Go(func() {
				<-start
				// The two requests name the ranges in another order and overlap.
				ranges := inRanges(26000, 27000, 29000, 31000, 26500, 28000)
				if i == 1 {
					ranges = inRanges(30000, 30000, 26000, 27500)
				}
				results[i] = w.create(w.admin, deployBody("race", 512, ranges))
			})
		}
		close(start)
		wg.Wait()
		for _, res := range results {
			if res.Status == http.StatusCreated {
				var c created
				res.JSON(t, &c)
				got = append(got, w.primaryPort(c.ID))
				continue
			}
			wantStatus(t, "the other deployment", res, http.StatusUnprocessableEntity, "no_deployable_node")
		}
		slices.Sort(got)
		return got
	}
	if got := race(); !slices.Equal(got, []int{26000, 30000}) {
		t.Fatalf("two free ports: %v", got)
	}
	okStatus(t, "one more port", w.p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/application/nodes/" + w.nodes["b"].NodeID + "/allocations", Cookie: w.admin,
		Body: map[string]any{"ip": "192.0.2.2", "ports": []string{"27000"}, "alias": nil}}), http.StatusCreated)
	if got := race(); !slices.Equal(got, []int{27000}) {
		t.Fatalf("one free port: %v", got)
	}
}

// Ports are often added right before a server is created, when the table has no
// statistics yet. The search for a free address must not read the table once
// per port then.
//
// Task: TASK-0535 AC-03
func TestFreeAllocationsInRangesReadsOnce(t *testing.T) {
	t.Parallel()
	const ports = 2000
	w := newLW(t)
	w.exec(`ALTER TABLE infra.allocations SET (autovacuum_enabled = false)`)
	w.exec(`INSERT INTO infra.allocations (id, node_id, ip, port, kind, created_at)
SELECT 'alc_' || lpad(n::text, 26, '0'), $1, '198.51.100.' || n % 4, 1024 + n, 'port', now() FROM generate_series(1, $2::int) n`, w.d.NodeID, ports)
	var query string
	q := store.New(w.p.TracedPool(func(sql string) {
		if strings.Contains(sql, "-- name: FreeAllocationsInRanges ") {
			query = sql
		}
	}))
	free, err := q.FreeAllocationsInRanges(t.Context(), store.FreeAllocationsInRangesParams{NodeID: w.d.NodeID, Ipv6Allowed: true,
		PortStarts: []int32{1024}, PortEnds: []int32{65535}, Dedicated: true, Max: 1})
	if err != nil || len(free) != 1 || query == "" {
		t.Fatalf("free: %v %v", free, err)
	}
	conn, err := w.p.Pool.Acquire(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	exec := func(sql string) {
		t.Helper()
		if _, err := conn.Exec(t.Context(), sql); err != nil {
			t.Fatal(err)
		}
	}
	exec("PREPARE free AS " + query)
	for _, mode := range []string{"force_custom_plan", "force_generic_plan"} {
		exec("SET plan_cache_mode = " + mode)
		var raw []byte
		if err := conn.QueryRow(t.Context(), `EXPLAIN (ANALYZE, FORMAT JSON) EXECUTE free ('`+w.d.NodeID+`', true, '{1024}', '{65535}', true, 1)`).Scan(&raw); err != nil {
			t.Fatal(err)
		}
		var plan []struct{ Plan planNode }
		if err := json.Unmarshal(raw, &plan); err != nil || len(plan) != 1 {
			t.Fatalf("%v: %s", err, raw)
		}
		if n := plan[0].Plan.scanned(); n < ports || n > 4*ports {
			t.Errorf("%s: %0.f rows read for %d ports\n%s", mode, n, ports, raw)
		}
	}
	exec("RESET plan_cache_mode")
	exec("DEALLOCATE free")
}

// planNode is a node of EXPLAIN (ANALYZE, FORMAT JSON).
type planNode struct {
	Relation string     `json:"Relation Name"`
	Rows     float64    `json:"Actual Rows"`
	Removed  float64    `json:"Rows Removed by Filter"`
	Loops    float64    `json:"Actual Loops"`
	Plans    []planNode `json:"Plans"`
}

// scanned is the number of table rows that the plan read.
func (n planNode) scanned() float64 {
	sum := 0.0
	if n.Relation != "" {
		sum = (n.Rows + n.Removed) * n.Loops
	}
	for _, p := range n.Plans {
		sum += p.scanned()
	}
	return sum
}
