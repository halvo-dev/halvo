package servers_test

import (
	"net/http"
	"testing"

	"github.com/halvo/halvo/internal/panel/paneltest"
)

// SPEC-0004 AC-52: node settings ranges with pointers (D50 bounds of
// memory_reserve_mib by node RAM and while it is unknown).
// AC: SPEC-0004 AC-52
func TestNodeSettingsRanges(t *testing.T) {
	t.Parallel()
	w := newRW(t, system(8192, 4, 1), paneltest.Options{})
	cases := []struct {
		body    map[string]any
		status  int
		pointer string
	}{
		{map[string]any{"disk_overallocation_percent": 1001}, 422, "/disk_overallocation_percent"},
		{map[string]any{"memory_overallocation_percent": -1}, 422, "/memory_overallocation_percent"},
		{map[string]any{"reserved_shared_cores": 0}, 422, "/reserved_shared_cores"},
		{map[string]any{"reserved_shared_cores": 5}, 422, "/reserved_shared_cores"},
		{map[string]any{"memory_reserve_mib": 511}, 422, "/memory_reserve_mib"},
		{map[string]any{"memory_reserve_mib": 512}, 200, ""},
		{map[string]any{"memory_reserve_mib": 8192 - 1024}, 200, ""},
		{map[string]any{"memory_reserve_mib": 8192 - 1023}, 422, "/memory_reserve_mib"},
		{map[string]any{"disk_overallocation_percent": 1000, "memory_overallocation_percent": 0}, 200, ""},
		{map[string]any{"reserved_shared_cores": 4, "memory_reserve_mib": 1024}, 200, ""},
		{map[string]any{}, 422, ""},
	}
	for _, c := range cases {
		res := w.settings(c.body)
		if res.Status != c.status {
			t.Fatalf("%v: %d %s", c.body, res.Status, res.Body)
		}
		if c.pointer != "" {
			wantPointer(t, res, c.pointer)
		}
	}
	st := w.node()["settings"].(map[string]any)
	if st["disk_overallocation_percent"] != float64(1000) || st["reserved_shared_cores"] != float64(4) || st["memory_reserve_mib"] != float64(1024) {
		t.Fatalf("stored settings: %v", st)
	}
	// The settings reach the daemon in Hello and GetServer (D48).
	if hs := w.mustHello(nil).GetNodeSettings(); hs.GetDiskOverallocationPercent() != 1000 || hs.GetReservedSharedCores() != 4 {
		t.Fatalf("Hello node_settings: %v", hs)
	}
	unknown := system(8192, 4, 1)
	unknown.MemoryBytes = 0
	w.d.SystemInfo = unknown
	w.d.MustHello(t)
	wantPointer(t, w.settings(map[string]any{"memory_reserve_mib": 2048}), "/memory_reserve_mib")
	wantStatus(t, "unknown RAM, default reserve", w.settings(map[string]any{"memory_reserve_mib": 1024}), http.StatusOK, "")
	// Unknown node memory refuses every memory admission.
	wantStatus(t, "create with unknown RAM", w.create(map[string]any{"limits": limits(128, 10, 256)}), http.StatusConflict, "node_capacity_exceeded")
}

// SPEC-0004 AC-52: memory admission at its boundary for p = 0 and p = 50,
// with the default and a changed reserve (never scaled by p); a reserve
// raise above the allocation is accepted (over_allowed, running servers
// untouched, the next create refused); D69 non-increasing updates pass.
// AC: SPEC-0004 AC-52
func TestMemoryAdmission(t *testing.T) {
	t.Parallel()
	boundary := func(t *testing.T, p, reserve, allowed int) {
		t.Helper()
		w := newRW(t, system(8192, 4, 1), paneltest.Options{})
		wantStatus(t, "settings", w.settings(map[string]any{"memory_overallocation_percent": p, "memory_reserve_mib": reserve}), http.StatusOK, "")
		w.mustCreate(map[string]any{"limits": limits(allowed-512, 10, 256)})
		wantStatus(t, "allowed + 1", w.create(map[string]any{"limits": limits(513, 10, 256)}), http.StatusConflict, "node_capacity_exceeded")
		wantStatus(t, "allowed − 1", w.create(map[string]any{"limits": limits(511, 10, 256)}), http.StatusCreated, "")
		w2 := newRW(t, system(8192, 4, 1), paneltest.Options{})
		wantStatus(t, "settings", w2.settings(map[string]any{"memory_overallocation_percent": p, "memory_reserve_mib": reserve}), http.StatusOK, "")
		w2.mustCreate(map[string]any{"limits": limits(allowed-512, 10, 256)})
		wantStatus(t, "allowed", w2.create(map[string]any{"limits": limits(512, 10, 256)}), http.StatusCreated, "")
		a := w2.node()["allocation"].(map[string]any)
		if a["memory_allowed_mib"] != float64(allowed) || a["memory_allocated_mib"] != float64(allowed) || a["over_allowed"] != false {
			t.Fatalf("allocation: %v", a)
		}
	}
	t.Run("p 0, default reserve", func(t *testing.T) { t.Parallel(); boundary(t, 0, 1024, 8192-1024) })
	t.Run("p 50, default reserve", func(t *testing.T) { t.Parallel(); boundary(t, 50, 1024, 8192*3/2-1024) })
	t.Run("p 50, reserve 2048", func(t *testing.T) { t.Parallel(); boundary(t, 50, 2048, 8192*3/2-2048) })

	t.Run("reserve raise above the allocation", func(t *testing.T) {
		t.Parallel()
		w := newRW(t, system(8192, 4, 1), paneltest.Options{})
		id := w.mustCreate(map[string]any{"limits": limits(6144, 100, 1024)})
		wantStatus(t, "raise", w.settings(map[string]any{"memory_reserve_mib": 4096}), http.StatusOK, "")
		if a := w.node()["allocation"].(map[string]any); a["over_allowed"] != true || a["memory_allowed_mib"] != float64(4096) {
			t.Fatalf("allocation: %v", a)
		}
		if srv := w.server(id); srv["limits"].(map[string]any)["memory_mib"] != float64(6144) || srv["generation"] != float64(1) {
			t.Fatalf("existing server changed: %v", srv)
		}
		wantStatus(t, "next create", w.create(map[string]any{"limits": limits(128, 10, 256)}), http.StatusConflict, "node_capacity_exceeded")
		// D69: an update that raises no memory value passes.
		wantStatus(t, "non-increasing update", w.update(id, map[string]any{"limits": limits(6144, 200, 1024)}), http.StatusAccepted, "")
		w.exec("UPDATE servers.resource_updates SET state = 'applied'")
		wantStatus(t, "increasing update", w.update(id, map[string]any{"limits": limits(6145, 100, 1024)}), http.StatusConflict, "node_capacity_exceeded")
		// Lowering an overallocation below the allocation is accepted too.
		wantStatus(t, "back", w.settings(map[string]any{"memory_reserve_mib": 1024, "memory_overallocation_percent": 50}), http.StatusOK, "")
		w.mustCreate(map[string]any{"limits": limits(4096, 100, 1024)})
		wantStatus(t, "lower p", w.settings(map[string]any{"memory_overallocation_percent": 0}), http.StatusOK, "")
		if a := w.node()["allocation"].(map[string]any); a["over_allowed"] != true {
			t.Fatalf("over_allowed after lowering p: %v", a)
		}
	})
}

// SPEC-0004 AC-52, § Behavior 2: the disk pre-check uses the last reported
// capacity (C × (1 + p/100) − 1 GiB); without a report it is skipped.
// AC: SPEC-0004 AC-52
func TestDiskPrecheck(t *testing.T) {
	t.Parallel()
	w := newRW(t, system(65536, 4, 1), paneltest.Options{})
	wantStatus(t, "no capacity reported", w.create(map[string]any{"limits": limits(128, 10, 1048576)}), http.StatusCreated, "")
	w2 := newRW(t, system(65536, 4, 1), paneltest.Options{})
	if err := w2.process(report(w2.d.Epoch, w2.p.Clock.Now())); err != nil { // capacity 10 GiB
		t.Fatal(err)
	}
	wantStatus(t, "over capacity − reserve", w2.create(map[string]any{"limits": limits(128, 10, 9217)}), http.StatusInsufficientStorage, "disk_allocation_exceeded")
	id := w2.mustCreate(map[string]any{"limits": limits(128, 10, 9216)})
	wantStatus(t, "grow", w2.update(id, map[string]any{"limits": limits(128, 10, 9217)}), http.StatusInsufficientStorage, "disk_allocation_exceeded")
	wantStatus(t, "p 100", w2.settings(map[string]any{"disk_overallocation_percent": 100}), http.StatusOK, "")
	wantStatus(t, "overallocated", w2.create(map[string]any{"limits": limits(128, 10, 10240)}), http.StatusCreated, "")
	a := w2.node()["allocation"].(map[string]any)
	if a["disk_allowed_bytes"] != float64(19<<30) || a["disk_used_bytes"] != float64(4<<30) || a["disk_allocated_bytes"] != float64(19456<<20) {
		t.Fatalf("allocation: %v", a)
	}
	wantStatus(t, "p 0 again", w2.settings(map[string]any{"disk_overallocation_percent": 0}), http.StatusOK, "")
	if a := w2.node()["allocation"].(map[string]any); a["over_allowed"] != true {
		t.Fatalf("over_allowed: %v", a)
	}
}
