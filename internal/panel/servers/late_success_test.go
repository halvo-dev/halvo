package servers_test

import (
	"context"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/servers"
)

// container is what the node reports of a container with the limits s on the
// cores of the list.
func container(serverID string, s size, cores []uint32) *daemonv1.ResourceUpdateOutcome {
	mode := daemonv1.CpuMode_CPU_MODE_DEDICATED
	if s.cores == 0 {
		mode, cores = daemonv1.CpuMode_CPU_MODE_SHARED, nil
	}
	a := running(serverID, uint64(s.memory), uint32(s.cpu), mode, cores...) //nolint:gosec // > 0
	a.DiskBytes = uint64(s.disk) << 20                                      //nolint:gosec // > 0
	return &daemonv1.ResourceUpdateOutcome{Applied: a}
}

// desiredCores are the cores that the server has on the source, with those of an
// open update.
func (w *tw) desiredCores() []uint32 {
	w.t.Helper()
	var out []uint32
	for _, c := range strings.Fields(w.coreRows(w.src.NodeID, w.srv)) {
		if strings.HasSuffix(c, "-") {
			continue
		}
		n, err := strconv.ParseUint(strings.TrimSuffix(c, "+"), 10, 32)
		if err != nil {
			w.t.Fatal(err)
		}
		out = append(out, uint32(n))
	}
	return out
}

// loseUpdate ends the open update as lost: the source returns, its containers
// run on, and it does not know the update.
func (w *tw) loseUpdate(cmd string) {
	w.t.Helper()
	if _, err := w.src.Hello([]*daemonv1.ServerObservation{{ServerId: w.srv, State: daemonv1.ServerState_SERVER_STATE_RUNNING}}, nil); err != nil {
		w.t.Fatal(err)
	}
	w.wantUpdate("lost", cmd, "failed command_lost")
}

// An update counts as lost, another one is opened, and then the node reports the
// first one as done. The server has the cores of the values that apply at every
// moment, and no other server gets one that its container uses. When the second
// update has ended, the node works with the values that the panel shows.
//
// Task: TASK-0742 AC-01, AC-02
func TestLateSuccessDuringAnotherUpdate(t *testing.T) {
	t.Parallel()
	one, two, three := size{512, 100, 1024, 1}, size{512, 200, 1024, 2}, size{512, 300, 1024, 3}
	none := size{512, 50, 1024, 0}
	ends := map[string]struct {
		end     func(w *tw, cmd string, to size, cores []uint32)
		applies bool
	}{
		"success": {func(w *tw, cmd string, to size, cores []uint32) {
			w.mustAs(w.src, outcome(cmd, "", container(w.srv, to, cores)))
		}, true},
		"failure": {func(w *tw, cmd string, _ size, _ []uint32) { w.mustAs(w.src, outcome(cmd, "internal", nil)) }, false},
		"loss":    {func(w *tw, cmd string, _ size, _ []uint32) { w.loseUpdate(cmd) }, false},
		"late success": {func(w *tw, cmd string, to size, cores []uint32) {
			w.loseUpdate(cmd)
			w.mustAs(w.src, outcome(cmd, "", container(w.srv, to, cores)))
		}, true},
	}
	for change, c := range map[string]struct{ present, first, second size }{
		"the same again": {one, three, three},
		"fewer":          {one, three, two},
		"more":           {one, two, three},
		"grows again":    {three, one, two},
		"memory only":    {one, three, size{1024, 100, 1024, 1}},
		"disk only":      {one, three, size{512, 100, 2048, 1}},
		"to shared":      {two, three, none},
		"from shared":    {none, two, three},
		"first shared":   {two, none, three},
	} {
		for how, e := range ends {
			t.Run(change+"/"+how, func(t *testing.T) {
				t.Parallel()
				w := openUpdateWorld(t)
				w.srv = w.placed(w.src.NodeID, c.present)
				has := func(what string, want size) {
					t.Helper()
					w.wantLimits(what, w.srv, want)
					if n := w.n(`SELECT count(*) FROM servers.dedicated_cores WHERE server_id = $1 AND desired AND pending_command_id IS NULL`, w.srv); n != want.cores {
						t.Errorf("%s: %d cores are reserved (%q), want %d", what, n, w.coreRows(w.src.NodeID, w.srv), want.cores)
					}
				}
				first := w.resize(w.srv, c.first)
				used := w.desiredCores()[:c.first.cores]
				w.loseUpdate(first)
				second := w.resize(w.srv, c.second)
				cores := w.desiredCores()[:c.second.cores]
				w.mustAs(w.src, outcome(first, "", container(w.srv, c.first, used)))
				has("after the late success", c.present)

				neighbor := w.placed(w.src.NodeID, one)
				if core := w.n(`SELECT core_index FROM servers.dedicated_cores WHERE server_id = $1`, neighbor); slices.Contains(used, uint32(core)) { //nolint:gosec // ≥ 0
					t.Errorf("a new server gets core %d, on which the container runs", core)
				}

				e.end(w, second, c.second, cores)
				want := c.present
				if e.applies {
					want = c.second
				}
				has("after the second update", want)

				if err := w.p.App.Servers.Sweep(context.Background()); err != nil {
					t.Fatal(err)
				}
				sync := w.str(`SELECT max(command_id) FROM servers.resource_updates WHERE server_id = $1 AND spec_sync AND state = 'pending'`, w.srv)
				if sync == "" {
					t.Fatal("the node does not get the values that apply")
				}
				w.accept(w.src, sync)
				w.mustAs(w.src, outcome(sync, "", container(w.srv, want, w.desiredCores())))
				has("in the end", want)
				if got := w.coreRows(w.src.NodeID, w.srv); strings.ContainsAny(got, "+-") {
					t.Errorf("cores in the end %q, want only the ones of the server", got)
				}
				if got := w.str(`SELECT status FROM servers.commands WHERE id = $1`, sync); got != servers.StatusSucceeded {
					t.Errorf("sync %s", got)
				}
			})
		}
	}
}

// shrinkSource leaves 1024 MiB of memory and 1024 MiB of disk on the source for
// servers, less than those that are there have.
func (w *tw) shrinkSource() {
	w.t.Helper()
	wantStatus(w.t, "settings", w.p.Do(paneltest.Request{Method: http.MethodPatch, Path: "/api/application/nodes/" + w.src.NodeID, Cookie: w.admin, Body: map[string]any{
		"disk_overallocation_percent": nil, "memory_overallocation_percent": nil, "reserved_shared_cores": nil, "memory_reserve_mib": 65536 - 1024}}), http.StatusOK, "")
	w.exec(`UPDATE infra.node_usage SET data_capacity_bytes = $2 WHERE node_id = $1`, w.src.NodeID, int64(2<<30))
}

// The node reports an update as done after the panel has released what it had
// reserved. The new limits apply only if the node still has room for them, also
// when its answer says that the container has them already. The source has
// 64512 MiB of memory and 9216 MiB of disk for servers, and the server of the
// world takes 512 and 1024 of them.
//
// Task: TASK-0747 AC-01, AC-02
func TestLateSuccessAppliesOnlyWhatFits(t *testing.T) {
	t.Parallel()
	present := size{512, 50, 1024, 0}
	neighbor := func(s size) func(w *tw) { return func(w *tw) { w.placed(w.src.NodeID, s) } }
	for name, c := range map[string]struct {
		present, to size
		meanwhile   func(w *tw) // after the update was lost
		want        string
		others      size // what the other servers take
	}{
		"memory fits": {present, size{40000, 50, 1024, 0}, neighbor(size{24000, 50, 1024, 0}),
			"applied", size{memory: 24512, disk: 2048}},
		"memory does not fit": {present, size{40000, 50, 1024, 0}, neighbor(size{24001, 50, 1024, 0}),
			"drift node_capacity_exceeded", size{memory: 24513, disk: 2048}},
		"disk fits": {present, size{512, 50, 6144, 0}, neighbor(size{512, 50, 2048, 0}),
			"applied", size{memory: 1024, disk: 3072}},
		"disk does not fit": {present, size{512, 50, 6144, 0}, neighbor(size{512, 50, 2049, 0}),
			"drift disk_allocation_exceeded", size{memory: 1024, disk: 3073}},
		// An update that raises neither applies although the servers have more than
		// the node has for them.
		"less of both on a full node": {size{2048, 50, 2048, 0}, size{1024, 50, 1024, 0}, (*tw).shrinkSource,
			"applied", size{memory: 512, disk: 1024}},
		"more CPU on a full node": {size{1024, 50, 1024, 0}, size{1024, 100, 1024, 0}, (*tw).shrinkSource,
			"applied", size{memory: 512, disk: 1024}},
	} {
		for _, reported := range []bool{true, false} {
			how := "without the container"
			if reported {
				how = "with the container"
			}
			t.Run(name+"/"+how, func(t *testing.T) {
				t.Parallel()
				w := openUpdateWorld(t)
				w.reportDisk(w.src.NodeID)
				w.srv = w.placed(w.src.NodeID, c.present)
				cmd := w.resize(w.srv, c.to)
				w.loseUpdate(cmd)
				c.meanwhile(w)

				var out *daemonv1.ResourceUpdateOutcome
				if reported {
					out = container(w.srv, c.to, nil)
				}
				w.mustAs(w.src, outcome(cmd, "", out))
				w.wantUpdate("late", cmd, c.want)
				limits := c.present
				if c.want == "applied" {
					limits = c.to
				}
				w.wantLimits("late", w.srv, limits)

				taken := func(what string, memory, disk int) {
					t.Helper()
					memory, disk = memory+c.others.memory, disk+c.others.disk
					if m, d := w.used(w.src.NodeID); m != memory || d != disk {
						t.Errorf("%s: the node page shows %d MiB of memory and %d MiB of disk as taken, want %d and %d", what, m, d, memory, disk)
					}
				}
				container := limits
				if reported {
					container = c.to
				}
				taken("late", max(limits.memory, container.memory), max(limits.disk, container.disk))
				// The files stay when the container stops, its memory does not.
				w.mustAs(w.src, paneltest.Event(w.src.Epoch, 1, w.srv, daemonv1.ServerState_SERVER_STATE_OFFLINE))
				taken("stopped", limits.memory, max(limits.disk, container.disk))
			})
		}
	}
}

// An admin can set a server back to what its container still has, also when the
// servers have more than the node has for them. An answer in time applies there
// as well: the update has kept its reservation.
//
// Task: TASK-0747 AC-03
func TestUpdateInTimeOnAFullNode(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		more   size // one MiB more than the container has
		status int
		code   string
	}{
		"memory": {size{4097, 50, 1024, 0}, http.StatusConflict, "node_capacity_exceeded"},
		"disk":   {size{512, 50, 4097, 0}, http.StatusInsufficientStorage, "disk_allocation_exceeded"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := openUpdateWorld(t)
			w.reportDisk(w.src.NodeID)
			before, less := size{4096, 50, 4096, 0}, size{512, 50, 1024, 0}
			w.srv = w.placed(w.src.NodeID, before)
			w.mustAs(w.src, outcome(w.accepted(w.src, w.srv, less), "", container(w.srv, before, nil)))
			w.wantLimits("less", w.srv, less)
			w.shrinkSource()

			wantStatus(t, "more than the container has", w.change(w.srv, c.more), c.status, c.code)
			cmd := w.resize(w.srv, before)
			w.mustAs(w.src, outcome(cmd, "", container(w.srv, before, nil)))
			w.wantUpdate("in time", cmd, "applied")
			w.wantLimits("in time", w.srv, before)
		})
	}
}

// A late change that does not fit leaves the server running with the new values,
// and their room stays taken. When it starts again, the node still has the spec
// from before the change, or loads the one of the panel. Both have the values of
// the panel, so the room that another server took meanwhile is not used twice.
// What the node does with an update is tested in internal/daemon/server
// (TestStartAfterAnUpdateThatThePanelDidNotTake).
//
// Task: TASK-0748 AC-01, AC-02
func TestStartAfterADrift(t *testing.T) {
	t.Parallel()
	offline := func(w *tw, seq uint64) {
		w.mustAs(w.src, paneltest.Event(w.src.Epoch, seq, w.srv, daemonv1.ServerState_SERVER_STATE_OFFLINE))
	}
	for limit, c := range map[string]struct {
		present, to, neighbor, taker size
		want                         string
		running, stopped, taken      string // the cores of the server, and of the taker
	}{
		// The world has a server with 512 MiB of memory and 1024 MiB of disk. With
		// the taker, the servers have the 64512 MiB of memory that the source has.
		"shared": {size{512, 50, 1024, 0}, size{40000, 50, 1024, 0}, size{30000, 50, 1024, 0}, size{33488, 50, 1024, 0},
			"drift node_capacity_exceeded", "", "", ""},
		// The shared neighbor needs 14 of the 16 cores.
		"dedicated": {size{512, 100, 1024, 1}, size{512, 300, 1024, 3}, size{512, 1400, 1024, 0}, size{512, 100, 1024, 1},
			"drift cpu_cores_unavailable", "0 1- 2-", "0", "1"},
	} {
		for how, action := range map[string]string{
			"stop and start":                       servers.ActionStart,
			"stop, restart of the node and start":  servers.ActionStart,
			"restart":                              servers.ActionRestart,
			"restart of the node and then restart": servers.ActionRestart,
		} {
			t.Run(limit+"/"+how, func(t *testing.T) {
				t.Parallel()
				w := openUpdateWorld(t)
				w.srv = w.placed(w.src.NodeID, c.present)
				before := w.n(`SELECT generation FROM servers.servers WHERE id = $1`, w.srv)
				cmd := w.resize(w.srv, c.to)
				w.loseUpdate(cmd)
				w.placed(w.src.NodeID, c.neighbor)
				w.mustAs(w.src, outcome(cmd, "", container(w.srv, c.to, []uint32{0, 1, 2})))
				w.wantUpdate("late", cmd, c.want)

				// The panel leaves the server alone, and nobody gets its room.
				if err := w.p.App.Servers.Sweep(t.Context()); err != nil {
					t.Fatal(err)
				}
				if n := w.n(`SELECT count(*) FROM servers.commands WHERE server_id = $1 AND id <> $2 AND action <> 'create'`, w.srv, cmd); n != 0 {
					t.Errorf("the panel sends %d commands after the drift, want none", n)
				}
				if got := w.str(`SELECT runtime_state FROM servers.servers WHERE id = $1`, w.srv); got != "running" {
					t.Errorf("after the drift the server is %s", got)
				}
				if got := w.coreRows(w.src.NodeID, w.srv); got != c.running {
					t.Errorf("cores after the drift %q, want %q", got, c.running)
				}
				if res := w.create(w.src.NodeID, c.taker); res.Status != http.StatusConflict {
					t.Errorf("another server gets the room of the container: %d %s", res.Status, res.Body)
				}

				state := daemonv1.ServerState_SERVER_STATE_RUNNING
				if action == servers.ActionStart {
					offline(w, 1)
					state = daemonv1.ServerState_SERVER_STATE_OFFLINE
				}
				if strings.Contains(how, "of the node") {
					if _, err := w.src.Hello([]*daemonv1.ServerObservation{{ServerId: w.srv, State: state}}, nil); err != nil {
						t.Fatal(err)
					}
				}
				take := func() string { return w.coreRows(w.src.NodeID, w.placed(w.src.NodeID, c.taker)) }
				taken := ""
				if action == servers.ActionStart {
					taken = take()
				}

				w.p.Clock.Advance(time.Second)
				w.exec(`UPDATE infra.nodes SET last_seen_at = $1`, w.p.Clock.Now())
				res := w.p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/client/servers/" + w.srv + "/power", Cookie: w.admin, Body: map[string]string{"action": action}})
				wantStatus(t, action, res, http.StatusAccepted, "")
				start := commandID(t, res)
				// The node keeps its spec if the command has no higher generation.
				if got := w.n(`SELECT generation FROM servers.commands WHERE id = $1`, start); got != before {
					t.Errorf("the %s has generation %d, want %d as before the change", action, got, before)
				}
				answer, err := w.src.Client().GetServer(t.Context(), &daemonv1.GetServerRequest{ServerId: w.srv})
				if err != nil {
					t.Fatal(err)
				}
				spec := answer.GetServer()
				got := size{int(spec.GetLimits().GetMemoryBytes() >> 20), int(spec.GetLimits().GetCpuPercent()), int(spec.GetLimits().GetDiskBytes() >> 20), len(spec.GetCpu().GetDedicatedCpus())}
				if got != c.present || spec.GetGeneration() != uint64(before) { //nolint:gosec // > 0
					t.Errorf("the node loads %v with generation %d, want %v with %d", got, spec.GetGeneration(), c.present, before)
				}

				w.accept(w.src, start)
				w.result(w.src, start, "", func(r *daemonv1.CommandResult) {
					r.Start = &daemonv1.StartOutcome{Applied: container(w.srv, got, spec.GetCpu().GetDedicatedCpus()).GetApplied()}
				})
				if action == servers.ActionRestart {
					taken = take()
				}
				w.wantLimits("after the start", w.srv, c.present)
				if got := w.coreRows(w.src.NodeID, w.srv); got != c.stopped || taken != c.taken {
					t.Errorf("after the start the server has the cores %q and the other one %q, want %q and %q", got, taken, c.stopped, c.taken)
				}
				memory := 512 + c.present.memory + c.neighbor.memory + c.taker.memory
				if m, _ := w.used(w.src.NodeID); m != memory || m > 64512 {
					t.Errorf("%d MiB are taken after the start, want %d of 64512", m, memory)
				}
			})
		}
	}
}
