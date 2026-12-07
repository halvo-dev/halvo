package servers_test

import (
	"context"
	"net/http"
	"slices"
	"sync"
	"testing"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/paneltest"
)

func dedicatedBody(n int) map[string]any {
	return map[string]any{"limits": limits(1024, n*100, 1024), "cpu": dedicated(n)}
}

// SPEC-0004 AC-28: the D46 rule at its boundaries.
// AC: SPEC-0004 AC-28
func TestCoreSchedulerBoundaries(t *testing.T) {
	t.Parallel()
	t.Run("8 cores, reserved 1, shared server at 300 %", func(t *testing.T) {
		t.Parallel()
		w := newRW(t, system(65536, 8, 1), paneltest.Options{})
		w.mustCreate(map[string]any{"limits": limits(1024, 300, 1024)})
		wantStatus(t, "6 dedicated", w.create(dedicatedBody(6)), http.StatusConflict, "cpu_cores_unavailable")
		res := w.create(dedicatedBody(5))
		wantStatus(t, "5 dedicated", res, http.StatusCreated, "")
		id := serverID(t, res)
		if got := coreIndexes(w.server(id)); !slices.Equal(got, []int{0, 1, 2, 3, 4}) {
			t.Fatalf("core_indexes %v, want the lowest five", got)
		}
		// A shared create or update above the remaining pool (3 CPUs).
		wantStatus(t, "shared 400 %", w.create(map[string]any{"limits": limits(1024, 400, 1024)}), http.StatusConflict, "cpu_cores_unavailable")
		wantStatus(t, "shared 300 %", w.create(map[string]any{"limits": limits(1024, 300, 1024)}), http.StatusCreated, "")
	})
	t.Run("reserved 4", func(t *testing.T) {
		t.Parallel()
		w := newRW(t, system(65536, 8, 1), paneltest.Options{})
		wantStatus(t, "reserve 4", w.settings(map[string]any{"reserved_shared_cores": 4}), http.StatusOK, "")
		wantStatus(t, "5 dedicated", w.create(dedicatedBody(5)), http.StatusConflict, "cpu_cores_unavailable")
		wantStatus(t, "4 dedicated", w.create(dedicatedBody(4)), http.StatusCreated, "")
		// Raising reserved_shared_cores against the allocation; lowering is free.
		wantStatus(t, "reserve 5", w.settings(map[string]any{"reserved_shared_cores": 5}), http.StatusConflict, "cpu_cores_unavailable")
		wantStatus(t, "reserve 2", w.settings(map[string]any{"reserved_shared_cores": 2}), http.StatusOK, "")
	})
	t.Run("SMT counted in logical CPUs", func(t *testing.T) {
		t.Parallel()
		w := newRW(t, system(65536, 4, 2), paneltest.Options{})
		// reserved 1 core = 2 logical CPUs.
		wantStatus(t, "4 dedicated", w.create(dedicatedBody(4)), http.StatusConflict, "cpu_cores_unavailable")
		w.mustCreate(map[string]any{"limits": limits(1024, 300, 1024)})
		wantStatus(t, "3 dedicated beside 300 %", w.create(dedicatedBody(3)), http.StatusConflict, "cpu_cores_unavailable")
		res := w.create(dedicatedBody(2))
		wantStatus(t, "2 dedicated", res, http.StatusCreated, "")
		spec, err := w.d.Client().GetServer(context.Background(), &daemonv1.GetServerRequest{ServerId: serverID(t, res)})
		if err != nil {
			t.Fatal(err)
		}
		if got := spec.GetServer().GetCpu().GetDedicatedCpus(); !slices.Equal(got, []uint32{0, 1, 2, 3}) {
			t.Fatalf("dedicated_cpus %v, want the logical CPUs of cores 0 and 1", got)
		}
	})
	t.Run("validation and missing topology", func(t *testing.T) {
		t.Parallel()
		w := newRW(t, system(65536, 8, 1), paneltest.Options{})
		res := w.create(map[string]any{"limits": limits(1024, 250, 1024), "cpu": dedicated(2)})
		wantStatus(t, "cpu_percent ≠ N × 100", res, http.StatusUnprocessableEntity, "validation_failed")
		wantPointer(t, res, "/limits/cpu_percent")
		res = w.create(map[string]any{"limits": map[string]any{"memory_mib": 1024, "cpu_percent": 200, "disk_mib": 1024,
			"unlimited": map[string]any{"disk": false, "cpu": true}}, "cpu": dedicated(2)})
		wantPointer(t, res, "/limits/unlimited/cpu")
		res = w.create(map[string]any{"limits": limits(1024, 100, 1024), "cpu": map[string]any{"mode": "shared", "dedicated_cores": 1}})
		wantPointer(t, res, "/cpu/dedicated_cores")
		res = w.create(map[string]any{"limits": limits(1024, 6500, 1024), "cpu": dedicated(65)})
		wantPointer(t, res, "/cpu/dedicated_cores")
		none := system(65536, 8, 1)
		none.CpuCores = nil
		w2 := newRW(t, none, paneltest.Options{})
		wantStatus(t, "no topology", w2.create(dedicatedBody(1)), http.StatusConflict, "cpu_cores_unavailable")
		wantStatus(t, "shared without topology", w2.create(map[string]any{"limits": limits(1024, 100, 1024)}), http.StatusCreated, "")
	})
}

func wantPointer(t *testing.T, res paneltest.Response, pointer string) {
	t.Helper()
	var p struct {
		Errors []struct {
			Pointer string `json:"pointer"`
		} `json:"errors"`
	}
	res.JSON(t, &p)
	for _, e := range p.Errors {
		if e.Pointer == pointer {
			return
		}
	}
	t.Fatalf("no field error at %s: %d %s", pointer, res.Status, res.Body)
}

// SPEC-0004 AC-28, D46, D51: an unlimited-CPU shared server beside
// dedicated cores, in both orders, needs confirm_unlimited_cpu_contention;
// the acknowledgement is stored per allocation, survives unrelated changes
// and ends when the allocation's cores change.
// AC: SPEC-0004 AC-28
func TestUnlimitedContention(t *testing.T) {
	t.Parallel()
	unlimitedCPU := map[string]any{"limits": map[string]any{"memory_mib": 1024, "cpu_percent": 100, "disk_mib": 1024,
		"unlimited": map[string]any{"disk": false, "cpu": true}}}
	t.Run("unlimited first", func(t *testing.T) {
		t.Parallel()
		w := newRW(t, system(65536, 8, 1), paneltest.Options{})
		w.mustCreate(clone(unlimitedCPU))
		wantStatus(t, "dedicated without confirmation", w.create(dedicatedBody(2)), http.StatusConflict, "cpu_cores_unavailable")
		body := dedicatedBody(2)
		body["confirm_unlimited_cpu_contention"] = true
		wantStatus(t, "dedicated with confirmation", w.create(body), http.StatusCreated, "")
	})
	t.Run("dedicated first and the acknowledgement's lifetime", func(t *testing.T) {
		t.Parallel()
		w := newRW(t, system(65536, 8, 1), paneltest.Options{})
		ded := w.mustCreate(dedicatedBody(2))
		wantStatus(t, "unlimited without confirmation", w.create(clone(unlimitedCPU)), http.StatusConflict, "cpu_cores_unavailable")
		body := clone(unlimitedCPU)
		body["confirm_unlimited_cpu_contention"] = true
		wantStatus(t, "unlimited with confirmation", w.create(body), http.StatusCreated, "")
		acked := func() []bool {
			var out []bool
			for _, c := range w.node()["cpu_cores"].([]any) {
				m := c.(map[string]any)
				if m["server_id"] == ded {
					out = append(out, m["contention_acknowledged"].(bool))
				}
			}
			return out
		}
		if got := acked(); !slices.Equal(got, []bool{true, true}) {
			t.Fatalf("acknowledgement not stored per core of the allocation: %v", got)
		}
		// Unrelated changes keep it: another server, node settings, an
		// update of the same server that keeps its cores.
		w.mustCreate(map[string]any{"limits": limits(1024, 100, 1024)})
		wantStatus(t, "settings", w.settings(map[string]any{"memory_overallocation_percent": 10}), http.StatusOK, "")
		res := w.update(ded, map[string]any{"limits": limits(2048, 200, 1024)})
		wantStatus(t, "update keeping the cores", res, http.StatusAccepted, "")
		w.succeed(res, nil)
		if got := acked(); !slices.Equal(got, []bool{true, true}) {
			t.Fatalf("acknowledgement lost by an unrelated change: %v", got)
		}
		// Changing the allocation's cores needs a new confirmation.
		res = w.update(ded, map[string]any{"limits": limits(2048, 300, 1024), "cpu": dedicated(3)})
		wantStatus(t, "core change without confirmation", res, http.StatusConflict, "cpu_cores_unavailable")
		res = w.update(ded, map[string]any{"limits": limits(2048, 300, 1024), "cpu": dedicated(3), "confirm_unlimited_cpu_contention": true})
		wantStatus(t, "core change with confirmation", res, http.StatusAccepted, "")
	})
}

func clone(m map[string]any) map[string]any {
	out := map[string]any{}
	for k, v := range m {
		out[k] = v
	}
	return out
}

// SPEC-0004 AC-28, S-11: two parallel creates for the last free cores
// yield one 201 and one 409 and never share a core.
// AC: SPEC-0004 AC-28
func TestCoreSchedulerConcurrency(t *testing.T) {
	t.Parallel()
	w := newRW(t, system(65536, 4, 1), paneltest.Options{})
	var wg sync.WaitGroup
	statuses := make([]int, 2)
	for i := range statuses {
		wg.Go(func() { statuses[i] = w.create(dedicatedBody(3)).Status })
	}
	wg.Wait()
	slices.Sort(statuses)
	if !slices.Equal(statuses, []int{http.StatusCreated, http.StatusConflict}) {
		t.Fatalf("statuses %v, want one 201 and one 409", statuses)
	}
	if n := len(w.cores()); n != 3 {
		t.Fatalf("%d core rows, want 3", n)
	}
}

// SPEC-0004 AC-28: GetServer sends the logical CPUs of the allocated cores;
// after a topology change that drops an index the list is empty (the daemon
// refuses the start); Node.cpu_cores shows the holder.
// AC: SPEC-0004 AC-28
func TestDedicatedPlacementAndStale(t *testing.T) {
	t.Parallel()
	w := newRW(t, system(65536, 4, 1), paneltest.Options{})
	w.mustCreate(dedicatedBody(2)) // cores 0, 1
	id := w.mustCreate(dedicatedBody(1))
	spec := func() []uint32 {
		res, err := w.d.Client().GetServer(context.Background(), &daemonv1.GetServerRequest{ServerId: id})
		if err != nil {
			t.Fatal(err)
		}
		if res.GetServer().GetCpu().GetMode() != daemonv1.CpuMode_CPU_MODE_DEDICATED {
			t.Fatalf("mode %v", res.GetServer().GetCpu().GetMode())
		}
		return res.GetServer().GetCpu().GetDedicatedCpus()
	}
	if got := spec(); !slices.Equal(got, []uint32{2}) {
		t.Fatalf("dedicated_cpus %v", got)
	}
	holders := map[float64]any{}
	for _, c := range w.node()["cpu_cores"].([]any) {
		m := c.(map[string]any)
		holders[m["index"].(float64)] = m["server_id"]
	}
	if holders[2] != id || holders[3] != nil {
		t.Fatalf("holders: %v", holders)
	}
	w.d.SystemInfo = system(65536, 2, 1)
	w.d.MustHello(t)
	if got := spec(); len(got) != 0 {
		t.Fatalf("stale allocation sent %v", got)
	}
}

// SPEC-0004 AC-50: unlimited flags need admin.servers.unlimited in addition
// (without it 403 and nothing stored); unlimited CPU with dedicated is 422;
// unlimited disk counts 0 in Node.allocation; responses show the flags.
// AC: SPEC-0004 AC-50
func TestUnlimitedFlags(t *testing.T) {
	t.Parallel()
	g := &without{}
	w := newRW(t, system(65536, 8, 1), paneltest.Options{Grants: g})
	unlimited := func(disk, cpu bool) map[string]any {
		return map[string]any{"memory_mib": 1024, "cpu_percent": 100, "disk_mib": 4096, "unlimited": map[string]any{"disk": disk, "cpu": cpu}}
	}
	rows := func() int {
		var n int
		_ = w.p.Pool.QueryRow(context.Background(), "SELECT count(*) FROM servers.servers").Scan(&n)
		return n
	}
	g.set("admin.servers.unlimited")
	before := rows()
	wantStatus(t, "create with unlimited disk", w.create(map[string]any{"limits": unlimited(true, false)}), http.StatusForbidden, "forbidden")
	wantStatus(t, "create with unlimited cpu", w.create(map[string]any{"limits": unlimited(false, true)}), http.StatusForbidden, "forbidden")
	if rows() != before {
		t.Fatal("a refused create stored a server")
	}
	plain := w.mustCreate(map[string]any{"limits": unlimited(false, false)})
	wantStatus(t, "update setting unlimited", w.update(plain, map[string]any{"limits": unlimited(true, false)}), http.StatusForbidden, "forbidden")
	wantStatus(t, "update keeping the flags", w.update(plain, map[string]any{"limits": unlimited(false, false)}), http.StatusAccepted, "")
	g.set("")
	w.exec("UPDATE servers.resource_updates SET state = 'applied'")
	res := w.create(map[string]any{"limits": unlimited(true, false)})
	wantStatus(t, "create with the permission", res, http.StatusCreated, "")
	unl := serverID(t, res)
	srv := w.server(unl)
	if u := srv["limits"].(map[string]any)["unlimited"].(map[string]any); u["disk"] != true || u["cpu"] != false {
		t.Fatalf("flags: %v", srv["limits"])
	}
	a := w.node()["allocation"].(map[string]any)
	if a["disk_allocated_bytes"] != float64(4096<<20) || a["unlimited_disk_servers"] != float64(1) {
		t.Fatalf("allocation: %v", a)
	}
	g.set("admin.servers.unlimited")
	wantStatus(t, "update clearing unlimited", w.update(unl, map[string]any{"limits": unlimited(false, false)}), http.StatusForbidden, "forbidden")
	res = w.create(map[string]any{"limits": map[string]any{"memory_mib": 1024, "cpu_percent": 100, "disk_mib": 4096,
		"unlimited": map[string]any{"disk": false, "cpu": false, "swap": true}}})
	wantPointer(t, res, "/limits/unlimited/swap")
}
