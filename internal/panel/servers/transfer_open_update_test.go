package servers_test

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/servers"
)

// size is what a server takes from its node.
type size struct {
	memory, cpu, disk int
	cores             int // 0: shared
}

func (s size) body() map[string]any {
	b := map[string]any{"limits": limits(s.memory, s.cpu, s.disk), "cpu": shared()}
	if s.cores > 0 {
		b["cpu"] = dedicated(s.cores)
	}
	return b
}

// openUpdateWorld is a transfer world whose target has four cores, one of them
// for shared servers, and 3072 MiB of memory and 9216 MiB of disk for servers. The
// source has more than enough of everything.
func openUpdateWorld(t *testing.T) *tw {
	t.Helper()
	w := newTW(t)
	w.src.SystemInfo, w.dst.SystemInfo = system(65536, 16, 1), system(4096, 4, 1)
	w.src.MustHello(t)
	w.dst.MustHello(t)
	w.reportDisk(w.dst.NodeID)
	return w
}

// reportDisk gives the node 9216 MiB of disk for servers.
func (w *tw) reportDisk(node string) {
	w.t.Helper()
	w.exec(`INSERT INTO infra.node_usage (node_id, sampled_at, received_at, cpu_pressure_avg10, cpu_pressure_avg60,
memory_available_bytes, data_capacity_bytes, data_free_bytes, data_committed_bytes, reserve_monitor_tripped)
VALUES ($1, $2, $2, 0, 0, 1, $3, $3, 0, false)`, node, w.p.Clock.Now(), int64(10<<30))
}

func (w *tw) create(node string, s size) paneltest.Response {
	body := s.body()
	body["name"], body["node_id"], body["egg"], body["owner_id"] = "s", node, "halvo-test-server", w.owner.ID
	return w.p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/application/servers", Cookie: w.admin, Body: body})
}

// placed creates a running server of that size.
func (w *tw) placed(node string, s size) string {
	w.t.Helper()
	res := w.create(node, s)
	wantStatus(w.t, "create", res, http.StatusCreated, "")
	id := serverID(w.t, res)
	w.exec(`UPDATE servers.servers SET provisioning = 'ready', runtime_state = 'running', observed_generation = generation WHERE id = $1`, id)
	return id
}

// resize sends new limits to the source, which accepts them, and its answer
// stays away until the command counts as lost: the update is open.
func (w *tw) resize(serverID string, to size) string {
	w.t.Helper()
	body := to.body()
	body["expected_generation"], body["jvm"], body["confirm_unlimited_cpu_contention"] = configGeneration(w.t, w.p, serverID), nil, false
	res := w.p.Do(paneltest.Request{Method: http.MethodPatch, Path: "/api/application/servers/" + serverID + "/resources", Cookie: w.admin, Body: body})
	wantStatus(w.t, "update", res, http.StatusAccepted, "")
	cmd := commandID(w.t, res)
	w.mustAs(w.src, paneltest.Accepted(cmd, w.p.Clock.Now().Add(time.Second)))
	w.p.Clock.Advance(2 * time.Minute)
	if err := w.p.App.Servers.Sweep(w.t.Context()); err != nil {
		w.t.Fatal(err)
	}
	w.exec(`UPDATE infra.nodes SET last_seen_at = $1`, w.p.Clock.Now())
	if got := w.str(`SELECT state FROM servers.resource_updates WHERE command_id = $1`, cmd); got != "uncertain" {
		w.t.Fatalf("update %s, want uncertain", got)
	}
	return cmd
}

// coreRows are the cores the server has on the node, in order. A core of an open
// update has a "+", one that only its container still uses a "-".
func (w *tw) coreRows(node, serverID string) string {
	w.t.Helper()
	return w.str(`SELECT string_agg(core_index::text || CASE WHEN pending_command_id IS NOT NULL THEN '+' WHEN NOT desired THEN '-' ELSE '' END, ' ' ORDER BY core_index)
FROM servers.dedicated_cores WHERE node_id = $1 AND server_id = $2`, node, serverID)
}

// used is the memory in MiB and the disk in MiB that servers take on the node.
func (w *tw) used(node string) (memory, disk int) {
	w.t.Helper()
	res := w.p.Do(paneltest.Request{Method: http.MethodGet, Path: "/api/application/nodes/" + node, Cookie: w.admin})
	var n struct {
		Allocation struct {
			Memory int `json:"memory_allocated_mib"`
			Disk   int `json:"disk_allocated_bytes"`
		} `json:"allocation"`
	}
	res.JSON(w.t, &n)
	return n.Allocation.Memory, n.Allocation.Disk >> 20
}

// revert sends the server back to the source after a commit that failed.
func (w *tw) revert(id string) {
	w.t.Helper()
	res := w.p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/application/servers/" + w.srv + "/transfer/revert", Cookie: w.admin})
	wantStatus(w.t, "revert", res, http.StatusAccepted, "")
	w.advance(id)
	w.result(w.dst, w.cleanupCmd(id, w.dst.NodeID), "", cancelState(daemonv1.CancelTransferState_CANCEL_TRANSFER_STATE_PUBLISHED))
	w.advance(id)
}

// A transfer is refused if the values of an open update do not fit on the
// target, with the answer that a new server of that size gets there. So is one
// whose present values do not fit, although those of the update would: the
// update can fail.
//
// Task: TASK-0730 AC-01
func TestTransferRefusesAnOpenUpdateThatDoesNotFit(t *testing.T) {
	t.Parallel()
	small := size{512, 50, 1024, 0}
	for name, c := range map[string]struct {
		present, open size
		neighbor      *size // on the target
		code          string
	}{
		"memory":              {small, size{3073, 50, 1024, 0}, nil, "node_capacity_exceeded"},
		"disk":                {small, size{512, 50, 9217, 0}, nil, "disk_allocation_exceeded"},
		"CPU of the pool":     {small, size{512, 300, 1024, 0}, &size{512, 200, 1024, 2}, "cpu_cores_unavailable"},
		"cores":               {small, size{512, 300, 1024, 3}, &size{512, 200, 1024, 2}, "cpu_cores_unavailable"},
		"more cores":          {size{512, 100, 1024, 1}, size{512, 300, 1024, 3}, &size{512, 100, 1024, 1}, "cpu_cores_unavailable"},
		"memory that is less": {size{3073, 50, 1024, 0}, small, nil, "node_capacity_exceeded"},
		"disk that is less":   {size{512, 50, 9217, 0}, small, nil, "disk_allocation_exceeded"},
		"fewer cores":         {size{512, 300, 1024, 3}, size{512, 100, 1024, 1}, &size{512, 100, 1024, 1}, "cpu_cores_unavailable"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := openUpdateWorld(t)
			if c.neighbor != nil {
				w.placed(w.dst.NodeID, *c.neighbor)
			}
			srv := w.placed(w.src.NodeID, c.present)
			w.resize(srv, c.open)
			tooBig := c.open
			if strings.Contains(name, "less") || strings.Contains(name, "fewer") {
				tooBig = c.present
			}
			before := w.n(`SELECT count(*) FROM servers.dedicated_cores WHERE node_id = $1`, w.dst.NodeID)
			create, transfer := w.create(w.dst.NodeID, tooBig), w.start(srv, nil)
			if create.Status != transfer.Status || create.Code() != c.code || transfer.Code() != c.code {
				t.Errorf("a new server gets %d %s, the transfer %d %s, want %s", create.Status, create.Code(), transfer.Status, transfer.Code(), c.code)
			}
			if n := w.n(`SELECT count(*) FROM servers.transfers`); n != 0 {
				t.Errorf("%d transfers after the refusal", n)
			}
			if n := w.n(`SELECT count(*) FROM servers.dedicated_cores WHERE node_id = $1`, w.dst.NodeID); n != before {
				t.Errorf("%d cores taken on the target, %d before", n, before)
			}
		})
	}
}

// The limits that just fit are no reason to refuse the transfer, and the target
// gets the server with its present values, because the update is still open.
//
// Task: TASK-0730 AC-01
func TestTransferWithAnOpenUpdateThatFits(t *testing.T) {
	t.Parallel()
	w := openUpdateWorld(t)
	w.srv = w.placed(w.src.NodeID, size{512, 100, 1024, 1})
	w.resize(w.srv, size{3072, 300, 9216, 3})
	stream := w.dst.Connect(t)
	id := w.mustStart()
	if got := w.coreRows(w.dst.NodeID, w.srv); got != "0 1+ 2+" {
		t.Errorf("cores on the target %q, want the present one and two of the update", got)
	}
	if memory, disk := w.used(w.dst.NodeID); memory != 3072 || disk != 9216 {
		t.Errorf("%d MiB of memory and %d MiB of disk are taken on the target", memory, disk)
	}
	spec := w.deliver(stream, w.cmd(id, "prepare_command_id")).GetPrepareTransferIn().GetServerSpec()
	if cpus := spec.GetCpu().GetDedicatedCpus(); !slices.Equal(cpus, []uint32{0}) || spec.GetLimits().GetMemoryBytes() != 512<<20 {
		t.Errorf("the target prepares CPUs %v and %d MiB, want CPU 0 and 512 MiB", cpus, spec.GetLimits().GetMemoryBytes()>>20)
	}
}

// Whenever and however the source answers the update, the node that the server
// ends up on holds exactly the values that apply.
//
// Task: TASK-0730 AC-02
func TestTransferSettlesAnOpenUpdate(t *testing.T) {
	t.Parallel()
	const (
		beforeCommit = "before the move"
		afterCommit  = "after the move"
		beforeRevert = "before the return"
		afterRevert  = "after the return"
	)
	answers := map[string]struct {
		answer  func(w *tw, cmd string)
		applies bool
		state   string
	}{
		"success": {func(w *tw, cmd string) { w.mustAs(w.src, outcome(cmd, "", nil)) }, true, "applied"},
		"failure": {func(w *tw, cmd string) { w.mustAs(w.src, outcome(cmd, "internal", nil)) }, false, "failed"},
		"loss":    {func(w *tw, _ string) { w.src.MustHello(w.t) }, false, "failed"},
		// The source knows nothing of the update and then reports it after all: its
		// place on the target is gone, so it no longer counts.
		"late success": {func(w *tw, cmd string) {
			w.src.MustHello(w.t)
			w.mustAs(w.src, outcome(cmd, "", nil))
		}, false, "applied"},
	}
	changes := map[string]struct{ present, open size }{
		"grows":     {size{512, 100, 1024, 1}, size{1024, 300, 2048, 3}},
		"shrinks":   {size{1024, 300, 2048, 3}, size{512, 100, 1024, 1}},
		"dedicated": {size{512, 50, 1024, 0}, size{512, 200, 1024, 2}},
		"shared":    {size{512, 200, 1024, 2}, size{1024, 50, 1024, 0}},
	}
	for change, c := range changes {
		for _, moment := range []string{beforeCommit, afterCommit, beforeRevert, afterRevert} {
			for answer, a := range answers {
				if answer == "late success" && moment == afterRevert {
					continue // like without a transfer: TestLateUpdateResults
				}
				t.Run(change+"/"+moment+"/"+answer, func(t *testing.T) {
					t.Parallel()
					w := openUpdateWorld(t)
					w.srv = w.placed(w.src.NodeID, c.present)
					cmd := w.resize(w.srv, c.open)
					id := w.mustStart()
					at := func(m string) {
						if m == moment {
							a.answer(w, cmd)
						}
					}
					at(beforeCommit)
					w.toVerified(id)
					w.advance(id)
					node, other := w.dst.NodeID, w.src.NodeID
					if w.nodeOf(w.srv) != node {
						t.Fatal("the server did not move")
					}
					at(afterCommit)
					if moment == beforeRevert || moment == afterRevert {
						node, other = other, node
						w.result(w.dst, w.cmd(id, "commit_command_id"), "not_found", nil)
						w.advance(id)
						at(beforeRevert)
						w.revert(id)
						at(afterRevert)
						w.sourceReleased(id)
					} else {
						w.result(w.dst, w.cmd(id, "commit_command_id"), "", nil)
						w.advance(id)
					}
					want := c.present
					if a.applies {
						want = c.open
					}
					if got := w.str(`SELECT state FROM servers.resource_updates WHERE command_id = $1`, cmd); got != a.state {
						t.Errorf("update %s, want %s", got, a.state)
					}
					if got := w.str(`SELECT concat_ws(' ', memory_mib, cpu_percent, disk_mib, coalesce(dedicated_cores, 0)) FROM servers.servers WHERE id = $1`, w.srv); got != fmt.Sprint(want.memory, want.cpu, want.disk, want.cores) {
						t.Errorf("the server has %s, want %v", got, want)
					}
					if got := strings.Fields(w.coreRows(node, w.srv)); len(got) != want.cores || strings.ContainsAny(strings.Join(got, ""), "+-") {
						t.Errorf("cores on its node %v, want %d", got, want.cores)
					}
					if got := w.coreRows(other, w.srv); got != "" {
						t.Errorf("cores on the other node %q", got)
					}
					neighbors := 0
					if node == w.src.NodeID {
						neighbors = 1 // the server of the world
					}
					if memory, disk := w.used(node); memory != want.memory+512*neighbors || disk != want.disk+1024*neighbors {
						t.Errorf("%d MiB of memory and %d MiB of disk are taken on its node, want %v", memory, disk, want)
					}
				})
			}
		}
	}
}

// The cores of an update that failed are free again while the transfer still
// copies, not only when it ends.
//
// Task: TASK-0730 AC-02
func TestTransferReleasesCoresOfAFailedUpdate(t *testing.T) {
	t.Parallel()
	w := openUpdateWorld(t)
	w.srv = w.placed(w.src.NodeID, size{512, 100, 1024, 1})
	cmd := w.resize(w.srv, size{512, 300, 1024, 3})
	id := w.mustStart()
	jobs := func() int {
		return w.n(`SELECT count(*) FROM river_job WHERE kind = 'servers.transfer_advance' AND args->>'transfer_id' = $1`, id)
	}
	wantStatus(t, "two cores during the update", w.create(w.dst.NodeID, size{512, 200, 1024, 2}), http.StatusConflict, "cpu_cores_unavailable")
	before := jobs()
	w.mustAs(w.src, outcome(cmd, "internal", nil))
	if jobs() == before {
		t.Error("nothing wakes the transfer after the answer")
	}
	w.advance(id)
	if got := w.coreRows(w.dst.NodeID, w.srv); got != "0" {
		t.Errorf("cores on the target %q, want the one of the server", got)
	}
	wantStatus(t, "two cores after the failure", w.create(w.dst.NodeID, size{512, 200, 1024, 2}), http.StatusCreated, "")
}

// A server that returns to the source after a failed update keeps the core that
// its container used there, also if the update had reserved a lower one.
//
// Task: TASK-0730 AC-02
func TestReturnAfterAFailedUpdateKeepsTheCore(t *testing.T) {
	t.Parallel()
	w := openUpdateWorld(t)
	w.srv = w.placed(w.src.NodeID, size{512, 100, 1024, 1})
	w.exec(`UPDATE servers.dedicated_cores SET core_index = 5 WHERE server_id = $1`, w.srv)
	cmd := w.resize(w.srv, size{512, 200, 1024, 2})
	if got := w.coreRows(w.src.NodeID, w.srv); got != "0+ 5" {
		t.Fatalf("cores with the update %q", got)
	}
	id := w.mustStart()
	w.toVerified(id)
	w.advance(id)
	w.result(w.dst, w.cmd(id, "commit_command_id"), "not_found", nil)
	w.advance(id)
	w.mustAs(w.src, outcome(cmd, "internal", nil))
	w.revert(id)
	w.sourceReleased(id)
	if got := w.coreRows(w.src.NodeID, w.srv); got != "5" {
		t.Errorf("cores after the return %q, want the one of before", got)
	}
}

// A late success during the transfer changes nothing in the panel, but the
// source works with the new values by then. If the server stays there after all,
// the source gets the values that apply.
//
// Task: TASK-0730 AC-02
func TestCanceledTransferAfterALateSuccess(t *testing.T) {
	t.Parallel()
	w := openUpdateWorld(t)
	w.srv = w.placed(w.src.NodeID, size{512, 50, 1024, 0})
	cmd := w.resize(w.srv, size{1024, 50, 1024, 0})
	id := w.mustStart()
	if _, err := w.src.Hello([]*daemonv1.ServerObservation{{ServerId: w.srv, State: daemonv1.ServerState_SERVER_STATE_RUNNING}}, nil); err != nil {
		t.Fatal(err)
	}
	w.mustAs(w.src, outcome(cmd, "", nil))
	if n := w.n(`SELECT count(*) FROM servers.resource_updates WHERE command_id = $1 AND outdated`, cmd); n != 1 {
		t.Error("the late success is not only recorded")
	}
	wantStatus(t, "cancel", w.p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/application/servers/" + w.srv + "/transfer/cancel", Cookie: w.admin}), http.StatusAccepted, "")
	w.advance(id)
	for _, d := range []*paneltest.Daemon{w.src, w.dst} {
		if w.n(`SELECT count(*) FROM servers.transfer_cleanups WHERE transfer_id = $1 AND node_id = $2 AND command_id IS NOT NULL`, id, d.NodeID) == 1 {
			w.result(d, w.cleanupCmd(id, d.NodeID), "", cancelState(daemonv1.CancelTransferState_CANCEL_TRANSFER_STATE_UNKNOWN))
		}
	}
	w.advance(id)
	w.wantState("canceled", id, servers.TransferCanceled)
	if err := w.p.App.Servers.Sweep(t.Context()); err != nil {
		t.Fatal(err)
	}
	if n := w.n(`SELECT count(*) FROM servers.resource_updates WHERE server_id = $1 AND node_id = $2 AND spec_sync AND state = 'pending' AND memory_mib = 512`, w.srv, w.src.NodeID); n != 1 {
		t.Errorf("%d syncs bring the values that apply to the source, want 1", n)
	}
}

// A node reports an update as done after it counted as lost. Its container runs
// on cores that the panel has released. Until the container stops, no new server
// gets one of them, whether the values apply or not. A core that another server
// got in between stays with that server, and the node is told to leave it.
//
// Task: TASK-0730 AC-02
func TestLateSuccessKeepsTheCoresOfTheContainer(t *testing.T) {
	t.Parallel()
	one := size{512, 100, 1024, 1}
	for name, c := range map[string]struct {
		meanwhile func(w *tw) // after the update was lost
		update    string      // after the late success
		running   string      // the cores of the server after it
		next      string      // the core that the next server gets, none if it is refused
		stopped   string      // the cores of the server when its container has stopped
		sync      bool        // the node gets the cores that apply
	}{
		"applies": {func(*tw) {}, "applied", "0 1 2", "3", "0 1 2", false},
		// The shared server needs 14 of the 16 cores.
		"does not fit":         {func(w *tw) { w.placed(w.src.NodeID, size{512, 1400, 1024, 0}) }, "drift cpu_cores_unavailable", "0 1- 2-", "", "0", false},
		"moves":                {func(w *tw) { w.mustStart() }, "applied", "0 1- 2-", "3", "0", true},
		"core taken":           {func(w *tw) { w.placed(w.src.NodeID, one) }, "applied", "0 2 3", "4", "0 2 3", true},
		"core taken and moves": {func(w *tw) { w.placed(w.src.NodeID, one); w.mustStart() }, "applied", "0 2-", "3", "0", true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := openUpdateWorld(t)
			w.srv = w.placed(w.src.NodeID, one)
			cmd := w.resize(w.srv, size{512, 300, 1024, 3})
			if _, err := w.src.Hello([]*daemonv1.ServerObservation{{ServerId: w.srv, State: daemonv1.ServerState_SERVER_STATE_RUNNING}}, nil); err != nil {
				t.Fatal(err)
			}
			c.meanwhile(w)
			w.mustAs(w.src, outcome(cmd, "", &daemonv1.ResourceUpdateOutcome{
				Applied: running(w.srv, 512, 300, daemonv1.CpuMode_CPU_MODE_DEDICATED, 0, 1, 2)}))
			w.wantUpdate("late", cmd, c.update)
			if got := w.coreRows(w.src.NodeID, w.srv); got != c.running {
				t.Errorf("cores %q, want %q", got, c.running)
			}
			if got := w.n(`SELECT count(*) FROM servers.servers WHERE id = $1 AND spec_sync_pending`, w.srv) == 1; got != c.sync {
				t.Errorf("the node gets the cores again: %v, want %v", got, c.sync)
			}
			if c.next == "" {
				wantStatus(t, "new server", w.create(w.src.NodeID, one), http.StatusConflict, "cpu_cores_unavailable")
			} else if got := w.coreRows(w.src.NodeID, w.placed(w.src.NodeID, one)); got != c.next {
				t.Errorf("a new server gets core %q, want %q", got, c.next)
			}
			w.mustAs(w.src, paneltest.Event(w.src.Epoch, 1, w.srv, daemonv1.ServerState_SERVER_STATE_OFFLINE))
			if got := w.coreRows(w.src.NodeID, w.srv); got != c.stopped {
				t.Errorf("cores after the stop %q, want %q", got, c.stopped)
			}
		})
	}
}

// The node that never answered is deleted after the server left it. Its update
// can no longer succeed, so its cores on the other node are free.
//
// Task: TASK-0730 AC-02
func TestNodeDeletionReleasesCoresOfAnOpenUpdate(t *testing.T) {
	t.Parallel()
	w := openUpdateWorld(t)
	rest := w.srv
	w.srv = w.placed(w.src.NodeID, size{512, 100, 1024, 1})
	w.resize(w.srv, size{512, 300, 1024, 3})
	id := w.mustStart()
	w.toVerified(id)
	w.advance(id)
	w.result(w.dst, w.cmd(id, "commit_command_id"), "", nil)
	w.advance(id)
	w.result(w.src, w.cleanupCmd(id, w.src.NodeID), "", nil)
	w.advance(id)
	w.wantState("moved", id, servers.TransferDone)
	if got := w.coreRows(w.dst.NodeID, w.srv); got != "0 1+ 2+" {
		t.Fatalf("cores before the deletion %q", got)
	}
	// The source has to be empty.
	w.exec(`UPDATE servers.servers SET node_id = $2, primary_allocation_id = NULL WHERE id = $1`, rest, w.dst.NodeID)
	w.exec(`UPDATE infra.allocations SET server_id = NULL WHERE node_id = $1`, w.src.NodeID)
	lose(w.p)
	if err := w.p.App.Servers.DeleteNode(t.Context(), authz.Subject{UserID: w.root.ID, RootAdmin: true}, w.src.NodeID); err != nil {
		t.Fatal(err)
	}
	if got := w.coreRows(w.dst.NodeID, w.srv); got != "0" {
		t.Errorf("cores after the deletion %q, want the one of the server", got)
	}
}

// Two transfers with open updates, or one and a new server, want the last of the
// target at the same time: exactly one of them gets it.
//
// Task: TASK-0730 AC-03
func TestTransfersWithOpenUpdatesDoNotOverbookTogether(t *testing.T) {
	t.Parallel()
	small := size{512, 100, 1024, 1}
	for name, c := range map[string]struct {
		open size
		code string
	}{
		"memory": {size{2048, 100, 1024, 1}, "node_capacity_exceeded"},
		"disk":   {size{512, 100, 5120, 1}, "disk_allocation_exceeded"},
		"cores":  {size{512, 200, 1024, 2}, "cpu_cores_unavailable"},
	} {
		for _, rival := range []string{"transfer", "new server"} {
			t.Run(name+"/"+rival, func(t *testing.T) {
				t.Parallel()
				w := openUpdateWorld(t)
				a, b := w.placed(w.src.NodeID, small), ""
				w.resize(a, c.open)
				if rival == "transfer" {
					b = w.placed(w.src.NodeID, size{512, 50, 1024, 0})
					w.resize(b, c.open)
				}
				got := make([]paneltest.Response, 2)
				var wg sync.WaitGroup
				wg.Go(func() { got[0] = w.start(a, nil) })
				wg.Go(func() {
					if b == "" {
						got[1] = w.create(w.dst.NodeID, c.open)
					} else {
						got[1] = w.start(b, nil)
					}
				})
				wg.Wait()
				won := 0
				for _, res := range got {
					if res.Status == http.StatusAccepted || res.Status == http.StatusCreated {
						won++
					} else if res.Code() != c.code {
						t.Errorf("refused with %d %s, want %s", res.Status, res.Body, c.code)
					}
				}
				if won != 1 {
					t.Errorf("%d of two got the last room of the target", won)
				}
				memory, disk := w.used(w.dst.NodeID)
				if n := w.n(`SELECT count(*) FROM servers.dedicated_cores WHERE node_id = $1`, w.dst.NodeID); memory > 3072 || disk > 9216 || n > 3 {
					t.Errorf("%d MiB of memory, %d MiB of disk and %d cores are taken on the target", memory, disk, n)
				}
			})
		}
	}
}
