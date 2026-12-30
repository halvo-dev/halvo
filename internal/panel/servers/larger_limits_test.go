package servers_test

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/servers"
)

const (
	gib64 = 64 << 10 // MiB: the most that a daemon below v1.13 takes
	tib   = 1 << 20  // MiB: the most of a server
)

// swapped are limits with extra swap.
func swapped(mem, swap int) map[string]any {
	return with(limits(mem, 50, 256), map[string]any{"swap_mib": swap})
}

// A server can have up to 1 TiB of memory and of swap, at create and on
// change, and the node gets the numbers. One MiB more is refused at its field,
// and what the node does not have is refused as before.
//
// Task: TASK-0745 AC-01
func TestServerLimitsUpTo1TiB(t *testing.T) {
	t.Parallel()
	w := newRW(t, system(3*tib, 8, 1), paneltest.Options{})
	want := func(what, id string, mem, swap int) {
		t.Helper()
		l, _ := w.server(id)["limits"].(map[string]any)
		spec := w.spec(id).GetLimits()
		if l["memory_mib"] != float64(mem) || l["swap_mib"] != float64(swap) || spec.GetMemoryBytes() != uint64(mem)<<20 || int(spec.GetSwapMib()) != swap { //nolint:gosec // test values
			t.Errorf("%s: the server has %v, the spec %v, want %d and %d MiB", what, l, spec, mem, swap)
		}
	}
	big := w.mustCreate(map[string]any{"limits": swapped(tib, tib)})
	want("create", big, tib, tib)
	id := w.mustCreate(map[string]any{"limits": limits(512, 50, 256)})
	up := w.update(id, map[string]any{"limits": swapped(gib64+1, gib64+1)})
	wantStatus(t, "update", up, http.StatusAccepted, "")
	w.succeed(up, nil)
	want("update", id, gib64+1, gib64+1)

	for field, l := range map[string]map[string]any{"memory_mib": limits(tib+1, 50, 256), "swap_mib": swapped(512, tib+1)} {
		for op, res := range map[string]paneltest.Response{"create": w.create(map[string]any{"limits": l}), "update": w.update(id, map[string]any{"limits": l})} {
			wantStatus(t, op, res, http.StatusUnprocessableEntity, "validation_failed")
			if !strings.Contains(string(res.Body), `"/limits/`+field+`"`) {
				t.Errorf("%s: %s, want the field %s", op, res.Body, field)
			}
		}
	}
	// Nearly 2 of the 3 TiB are left, then less than one.
	w.mustCreate(map[string]any{"limits": limits(tib, 50, 256)})
	wantStatus(t, "create above the node", w.create(map[string]any{"limits": limits(tib, 50, 256)}), http.StatusConflict, "node_capacity_exceeded")
	wantStatus(t, "update above the node", w.update(id, map[string]any{"limits": limits(tib, 50, 256)}), http.StatusConflict, "node_capacity_exceeded")
	want("after the refusals", id, gib64+1, gib64+1)
}

// A daemon below v1.13 refuses more than 64 GiB of memory or swap. A create and
// every way to change the limits answer 503 with the reason, before anything
// is stored; up to 64 GiB everything works as before.
//
// Task: TASK-0745 AC-02
func TestLargerLimitsNeedACurrentNode(t *testing.T) {
	t.Parallel()
	w := newLW(t)
	w.d.SystemInfo = system(3*tib, 8, 1)
	w.d.Contract = "v1.12"
	w.d.MustHello(t)
	srv := w.ownedServer(map[string]any{"limits": swapped(gib64, gib64)})
	state := func() string {
		return fmt.Sprint(w.adminServer(srv), w.count(`SELECT count(*) FROM servers.servers`), w.count(`SELECT count(*) FROM servers.commands`),
			w.count(`SELECT count(*) FROM servers.resource_updates`), w.count(`SELECT count(*) FROM servers.idempotency_keys`))
	}
	before := state()
	refused := func(what string, res paneltest.Response) {
		t.Helper()
		outdatedReason(t, what, res)
		if !strings.Contains(string(res.Body), "64 GiB") || !strings.Contains(string(res.Body), "v1.13") {
			t.Errorf("%s: the answer does not say what is wrong: %s", what, res.Body)
		}
	}
	for name, l := range map[string]map[string]any{"memory": swapped(gib64+1, 0), "swap": swapped(512, gib64+1)} {
		refused("create with more "+name, w.createWith(nil, map[string]any{"limits": l}))
		refused("update to more "+name, w.update(srv, map[string]any{"limits": l}))
	}
	if after := state(); after != before {
		t.Errorf("a refused request left something behind:\n%s\n%s", before, after)
	}
	up := w.update(srv, map[string]any{"limits": swapped(gib64-1, -1)})
	wantStatus(t, "less memory and unlimited swap", up, http.StatusAccepted, "")
}

// A server with more than 64 GiB is on an older daemon only when its node went
// back to one. It shows node_outdated, and start, restart and reinstall are
// refused without a command; stop still works, and so does going back to 64 GiB.
//
// Task: TASK-0745 AC-02
func TestLargerLimitsAfterTheNodeWentBack(t *testing.T) {
	t.Parallel()
	w := newLW(t)
	w.d.SystemInfo = system(3*tib, 8, 1)
	w.d.MustHello(t)
	srv := w.ownedServer(map[string]any{"limits": limits(2*gib64, 50, 256)})
	outdated := func() any { return w.server(srv)["node_outdated"] }
	if outdated() != false {
		t.Error("a v1.13 node is outdated")
	}
	w.d.Contract = "v1.12"
	w.d.MustHello(t)
	if outdated() != true {
		t.Error("node_outdated is not set")
	}
	n := w.count(`SELECT count(*) FROM servers.commands`)
	for _, action := range []string{"start", "restart"} {
		outdatedReason(t, action, w.power(w.ownerSession, srv, action))
	}
	outdatedReason(t, "admin reinstall", w.do(w.admin, http.MethodPost, w.adminPath(srv, "/reinstall"), nil))
	outdatedReason(t, "client reinstall", w.do(w.ownerSession, http.MethodPost, w.clientPath(srv, "/reinstall"), nil))
	if got := w.count(`SELECT count(*) FROM servers.commands`); got != n {
		t.Errorf("%d commands were queued", got-n)
	}
	up := w.update(srv, map[string]any{"limits": limits(gib64, 50, 256)})
	wantStatus(t, "back to 64 GiB", up, http.StatusAccepted, "")
	w.succeed(up, nil)
	if outdated() != false {
		t.Error("node_outdated stays set")
	}
	wantStatus(t, "start", w.power(w.ownerSession, srv, "start"), http.StatusAccepted, "")
}

// Automatic placement and the list of nodes with room pass over a node that
// does not know the limits, and a create names the reason when no other node
// is left.
//
// Task: TASK-0745 AC-02
func TestDeployPassesOverAnOutdatedNodeForLargerLimits(t *testing.T) {
	t.Parallel()
	w := newDW(t)
	eu := map[string]any{"tags": []string{"eu"}}
	old := w.node("bigger, but outdated", 2*tib, []string{"eu"}, "192.0.2.1", "25565", "25566")
	current := w.node("current", tib, []string{"eu"}, "192.0.2.2", "25565")
	old.Contract, current.Contract = "v1.12", "v1.12"
	old.MustHello(t)
	current.MustHello(t)
	w.wantDeployable("64 GiB", fmt.Sprintf("tags=eu&memory_mib=%d", gib64), old, current)
	w.wantDeployable("more on outdated nodes", fmt.Sprintf("tags=eu&memory_mib=%d", gib64+1))
	outdatedReason(t, "without a current node", w.create(w.admin, deployBody("s", gib64+1, eu)))
	current.Contract = "v1.13"
	current.MustHello(t)
	w.wantDeployable("more", fmt.Sprintf("tags=eu&memory_mib=%d", gib64+1), current)
	if c := w.mustDeploy(w.admin, "s", gib64+1, eu); c.NodeID != current.NodeID {
		t.Errorf("deployed to %s, want %s", c.NodeID, current.NodeID)
	}
	if c := w.mustDeploy(w.admin, "smaller", gib64, eu); c.NodeID != old.NodeID {
		t.Errorf("64 GiB went to %s, want %s", c.NodeID, old.NodeID)
	}
}

// A server with more than 64 GiB moves only to a node that takes it, and when
// the target goes back to an older daemon meanwhile, the transfer ends without
// the start.
//
// Task: TASK-0745 AC-02
func TestTransferOfLargerLimits(t *testing.T) {
	t.Parallel()
	w := newTW(t)
	w.exec(`UPDATE servers.servers SET swap_mib = $2 WHERE id = $1`, w.srv, gib64+1)
	w.dst.Contract = "v1.12"
	w.dst.MustHello(t)
	wantStatus(t, "older target", w.start(w.srv, nil), http.StatusServiceUnavailable, "transfer_target_unavailable")
	if n := w.n(`SELECT count(*) FROM servers.transfers`); n != 0 {
		t.Fatalf("a refused start stored %d transfers", n)
	}
	w.dst.Contract = "v1.13"
	w.dst.MustHello(t)
	res := w.start(w.srv, map[string]any{"target_node_id": w.dst.NodeID, "allocations": map[string]any{"auto": autoAny()}, "start_on_completion": true})
	wantStatus(t, "start", res, http.StatusAccepted, "")
	id := w.str(`SELECT id FROM servers.transfers WHERE server_id = $1`, w.srv)
	w.toVerified(id)
	w.advance(id)
	w.result(w.dst, w.cmd(id, "commit_command_id"), "", nil)
	w.dst.Contract = "v1.12"
	w.dst.MustHello(t)
	w.advance(id)
	w.wantState("committed", id, servers.TransferCommitted)
	if n := w.n(`SELECT count(*) FROM servers.commands WHERE server_id = $1 AND action = 'start'`, w.srv); n != 0 {
		t.Errorf("%d starts queued on a node that does not take the limits", n)
	}
}

// The heap that the panel shows for a server with 128 GiB: with Java 21 or
// later, four CPUs and automatic settings ZGC with a quarter
// in reserve, else G1 with 15 percent in reserve.
//
// Task: TASK-0745 AC-03
func TestHeapOf128GiB(t *testing.T) {
	t.Parallel()
	w := newRW(t, system(tib, 8, 1), paneltest.Options{})
	egg := paperEgg(t, w, nil)
	for _, c := range []struct {
		name string
		cpu  int
		jvm  map[string]any
		heap float64
	}{
		{"automatic", 800, nil, 98304},
		{"two CPUs", 200, nil, 111411},
		{"G1 chosen", 800, jvmSettings("profile", "g1-aikar-large"), 111411},
	} {
		res := w.create(jvmBody(egg, 2*gib64, c.cpu, c.jvm))
		wantStatus(t, c.name, res, http.StatusCreated, "")
		if got := w.server(serverID(t, res))["heap_mib"]; got != c.heap {
			t.Errorf("%s: heap %v MiB, want %v", c.name, got, c.heap)
		}
	}
}
