package servers_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/servers"
)

const setServerLifecycle = "-- name: SetServerLifecycle "

// A daemon restarts a crashed server on its own, with the spec it holds. A
// change while it waits for that must reach the node all the same.
//
// Task: TASK-0535 AC-02
func TestCrashRestartGetsAChangedPolicy(t *testing.T) {
	t.Parallel()
	for _, via := range []string{"node default", "own value"} {
		t.Run(via, func(t *testing.T) {
			t.Parallel()
			w := newLW(t)
			srv := w.ownedServer(nil)
			w.runs(srv)
			held := w.held(srv)
			w.reports(srv, held, daemonv1.ServerState_SERVER_STATE_OFFLINE)
			if via == "node default" {
				w.setCrashDefaults(crash(false, true, 60, 2))
			} else {
				okStatus(t, via, w.details(srv, map[string]any{"crash_policy": map[string]any{"enabled": false, "clean_exit_is_crash": true}}), http.StatusOK)
			}
			w.sweep()
			w.reports(srv, held, daemonv1.ServerState_SERVER_STATE_RUNNING) // the restart of the daemon
			cmd := w.lastSync("during the wait", srv, 1)
			if w.base(cmd) <= held {
				t.Fatalf("the sync asks for generation %d, and the node holds %d", w.base(cmd), held)
			}
			// It gets lost: the panel tries again until the node took it over.
			w.settle(cmd, "server_busy")
			w.p.Clock.Advance(5*time.Minute + time.Second)
			w.reports(srv, held, daemonv1.ServerState_SERVER_STATE_RUNNING)
			w.sweep()
			cmd = w.lastSync("after a failure", srv, 2)
			w.settle(cmd, "")
			w.reports(srv, w.base(cmd), daemonv1.ServerState_SERVER_STATE_RUNNING)
			if s := w.server(srv); w.flagged(srv) || s["config_pending_restart"] != false || s["restart_required"] != false {
				t.Errorf("marked %v, hints %v %v", w.flagged(srv), s["config_pending_restart"], s["restart_required"])
			}
		})
	}
}

// The generation of a sync is above every one that the node can hold: a sync
// that expired on the panel may have run there, and a node may be ahead of a
// restored panel. Else the node keeps its spec and the change is lost.
//
// Task: TASK-0535 AC-02
func TestSpecSyncGenerationIsAboveTheNode(t *testing.T) {
	t.Parallel()
	w := newLW(t)
	srv := w.ownedServer(nil)
	w.runs(srv)
	w.setCrashDefaults(crash(false, true, 60, 2))
	w.sweep()
	first := w.lastSync("first change", srv, 1)
	held := w.base(first) + 1 // what the panel announced as the new generation
	w.p.Clock.Advance(61 * time.Second)
	w.reports(srv, w.held(srv), daemonv1.ServerState_SERVER_STATE_RUNNING)
	if w.sweep(); *w.text(`SELECT status FROM servers.commands WHERE id = $1`, first) != "expired" {
		t.Fatal("the first sync did not expire")
	}
	w.setCrashDefaults(crash(true, false, 60, 2))
	w.p.Clock.Advance(5*time.Minute + time.Second)
	w.d.MustHello(t)
	w.runs(srv)
	w.sweep()
	second := w.lastSync("second change", srv, 2)
	if w.base(second) <= held {
		t.Errorf("the second sync asks for generation %d, and the node may hold %d", w.base(second), held)
	}
	w.settle(second, "")

	ahead := w.held(srv) + 20
	w.reports(srv, ahead, daemonv1.ServerState_SERVER_STATE_RUNNING)
	w.setCrashDefaults(crash(false, true, 60, 2))
	w.sweep()
	if third := w.lastSync("a node that is ahead", srv, 3); w.base(third) <= ahead {
		t.Errorf("the sync asks for generation %d, and the node reported %d", w.base(third), ahead)
	}
}

// A sync that the node never answered holds back nobody: suspension with its
// revocation (S-03), egg update and startup changes go on. Its late success is
// outdated, so the current spec is sent again.
//
// Task: TASK-0535 AC-02
func TestOpenSpecSyncHoldsBackNoChange(t *testing.T) {
	t.Parallel()
	w := newLW(t)
	egg := w.p.CreateEgg(w.root, startupEgg())
	srv := w.ownedServer(map[string]any{"egg": "egg_id", "egg_id": egg.ID, "skip_install": true})
	w.runs(srv)
	w.setCrashDefaults(crash(false, true, 60, 2))
	w.sweep()
	cmd := w.lastSync("change", srv, 1)
	if err := w.process(paneltest.Accepted(cmd, w.p.Clock.Now().Add(time.Minute))); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		w.p.Clock.Advance(24 * time.Hour)
		w.sweep()
	}
	w.admin, w.ownerSession = w.p.Login(w.root), w.p.Login(w.owner)
	if state := *w.text(`SELECT state FROM servers.resource_updates WHERE command_id = $1`, cmd); state != "uncertain" {
		t.Fatalf("the sync is %s", state)
	}
	changes := []struct {
		what string
		do   func()
	}{
		{"owner's startup", func() {
			res := w.do(w.ownerSession, http.MethodPatch, w.clientPath(srv, "/startup"), map[string]any{"variables": map[string]string{"MOTD": "changed"}})
			okStatus(t, "owner's startup", res, http.StatusOK)
		}},
		{"admin's startup", func() {
			okStatus(t, "admin's startup", w.patchStartup(srv, map[string]any{"variables": map[string]string{"MOTD": "again"}}), http.StatusOK)
		}},
		{"egg update", func() {
			def := startupEgg()
			def.Name = "Renamed egg"
			if _, err := w.p.App.Eggs.Update(t.Context(), authz.Subject{UserID: w.root.ID, RootAdmin: true}, egg.ID, egg.Version, def); err != nil {
				t.Fatalf("egg update: %v", err)
			}
		}},
		{"suspension", func() {
			okStatus(t, "suspension", w.do(w.admin, http.MethodPost, w.adminPath(srv, "/suspension"), map[string]any{"suspended": true}), http.StatusOK)
		}},
	}
	revoked, _ := w.grantGeneration(srv)
	for _, c := range changes {
		gen := w.gen(srv)
		if c.do(); w.gen(srv) <= gen {
			t.Errorf("%s: the generation stays %d", c.what, gen)
		}
	}
	if gg, _ := w.grantGeneration(srv); gg <= revoked {
		t.Error("the suspension revoked nothing")
	}
	// The node is back and reports the end of the sync.
	w.mustHello(func(r *daemonv1.HelloRequest) {
		r.Servers = []*daemonv1.ServerObservation{{ServerId: srv, ObservedGeneration: w.base(cmd), State: daemonv1.ServerState_SERVER_STATE_OFFLINE}}
		r.Commands = []*daemonv1.CommandStatus{{CommandId: cmd, Result: outcome(cmd, "", nil).GetCommandResult()}}
	})
	if !w.flagged(srv) {
		t.Fatal("the outdated success ends the sync")
	}
	okStatus(t, "end of the suspension", w.do(w.admin, http.MethodPost, w.adminPath(srv, "/suspension"), map[string]any{"suspended": false}), http.StatusOK)
	w.sweep()
	if again := w.lastSync("after the outdated success", srv, 2); w.base(again) <= w.base(cmd) {
		t.Errorf("the second sync asks for generation %d after %d", w.base(again), w.base(cmd))
	}
}

// A change of the time zone needs a restart. During an open resource update it
// must neither make the update's success outdated nor lose the hint.
//
// Task: TASK-0535 AC-02
func TestTimezoneChangeDuringAnUpdate(t *testing.T) {
	w := newLifecycleWorld(t)
	for _, state := range []string{"running", "offline"} {
		for code, mib := range map[string]float64{"": 600, "internal": 512} {
			what := fmt.Sprintf("%s, update ended with %q", state, code)
			srv := w.ownedServer(nil)
			w.exec(`UPDATE servers.servers SET runtime_state = $2, observed_generation = generation WHERE id = $1`, srv, state)
			res := w.update(srv, map[string]any{"limits": limits(600, 50, 1024)})
			wantStatus(t, what, res, http.StatusAccepted, "")
			gen := w.gen(srv)
			okStatus(t, what, w.details(srv, map[string]any{"timezone": "Europe/Berlin"}), http.StatusOK)
			if w.gen(srv) != gen || !w.flagged(srv) {
				t.Fatalf("%s: generation %d after %d, marked %v", what, w.gen(srv), gen, w.flagged(srv))
			}
			hint := func(when string) {
				t.Helper()
				if got := w.server(srv)["restart_required"]; got != (state == "running") {
					t.Errorf("%s, %s: restart_required %v", what, when, got)
				}
			}
			hint("before the end")
			w.settle(commandID(t, res), code)
			w.wantMemory(what, srv, mib)
			hint("after the end")
			w.sweep()
			cmd := w.lastSync(what, srv, 1)
			if w.spec(srv).GetTimezone() != "Europe/Berlin" {
				t.Errorf("%s: the node loads the old time zone", what)
			}
			w.settle(cmd, "")
			w.wantMemory(what, srv, mib)
			hint("after the sync")
		}
	}
}

// Whether a sync is due is decided again under the lock of the server: a start
// that got there first may still load the older spec.
//
// Task: TASK-0535 AC-02
func TestSpecSyncIsCheckedUnderTheLock(t *testing.T) {
	t.Parallel()
	w := newLW(t)
	srv := w.ownedServer(nil)
	w.setCrashDefaults(crash(false, true, 60, 2))
	gen := w.gen(srv)
	s, ready, release := pausedService(t, w.p, lockServer)
	done := make(chan error, 1)
	go func() { done <- s.Sweep(context.Background()) }()
	paneltest.Wait(t, ready)
	w.start(srv)
	close(release)
	if err := paneltest.Outcome(t, done); err != nil {
		t.Fatal(err)
	}
	if n := len(w.syncs(srv)); n != 0 || !w.flagged(srv) || w.gen(srv) != gen+1 {
		t.Errorf("the sweep overtook the start: %d syncs, marked %v, generation %d after %d", n, w.flagged(srv), w.gen(srv), gen)
	}
}

// A start or restart before the next sweep makes the node load the current spec.
// The success of an open resource update must find its generation, so the change
// follows after that one.
//
// Task: TASK-0535 AC-02
func TestStartBringsAChangedPolicy(t *testing.T) {
	t.Parallel()
	w := newLW(t)
	power := func(srv, action string) (cmd string, generation int) {
		t.Helper()
		res := w.do(w.admin, http.MethodPost, w.clientPath(srv, "/power"), map[string]string{"action": action})
		wantStatus(t, action, res, http.StatusAccepted, "")
		cmd = commandID(t, res)
		return cmd, w.count(`SELECT generation FROM servers.commands WHERE id = $1`, cmd)
	}
	succeed := func(cmd string) {
		t.Helper()
		for _, msg := range []*daemonv1.ConnectRequest{paneltest.Accepted(cmd, w.p.Clock.Now().Add(time.Minute)), paneltest.Result(cmd, "")} {
			if err := w.process(msg); err != nil {
				t.Fatal(err)
			}
		}
	}
	offline, running, updated := w.ownedServer(nil), w.ownedServer(nil), w.ownedServer(nil)
	w.runs(running)
	w.runs(updated)
	w.exec(`UPDATE servers.servers SET observed_generation = generation WHERE id = $1`, offline)
	gen := func(srv string) int {
		t.Helper()
		return w.count(`SELECT generation FROM servers.servers WHERE id = $1`, srv)
	}
	before := map[string]int{offline: gen(offline), running: gen(running), updated: gen(updated)}
	update := w.update(updated, map[string]any{"limits": limits(600, 50, 1024)})
	wantStatus(t, "update", update, http.StatusAccepted, "")

	w.setCrashDefaults(crash(false, true, 60, 2))
	actions, cmds := map[string]string{offline: "start", running: "restart"}, map[string]string{}
	for srv, action := range actions {
		var got int
		cmds[srv], got = power(srv, action)
		if got <= before[srv] || got != gen(srv) || w.spec(srv).GetCrashPolicy().GetEnabled() {
			t.Errorf("%s asks for generation %d of %d, and the node holds %d", action, got, gen(srv), before[srv])
		}
	}
	// It can fail before the node loads the spec, so the sync follows. The sweep
	// raises the generation of every server, so it comes after both.
	for srv, cmd := range cmds {
		succeed(cmd)
		w.runs(srv)
	}
	w.sweep()
	for srv, action := range actions {
		if len(w.syncs(srv)) != 1 {
			t.Errorf("no sync after the %s", action)
		}
	}

	cmd, got := power(updated, "restart")
	if got != before[updated] || !w.flagged(updated) {
		t.Errorf("the restart during an update asks for generation %d, want %d; marked %v", got, before[updated], w.flagged(updated))
	}
	w.succeed(update, nil)
	w.wantMemory("after the update", updated, 600)
	succeed(cmd)
	w.runs(updated)
	w.sweep()
	w.lastSync("after the update", updated, 1)
}

// A server that runs already loads no spec for a start, so the start asks for
// none: nobody would know why the server needs a restart. The sync follows.
//
// Task: TASK-0535 AC-02
func TestStartOfARunningServerAsksForNoRestart(t *testing.T) {
	t.Parallel()
	w := newLW(t)
	for _, state := range []string{"running", "starting"} {
		srv := w.ownedServer(nil)
		w.runs(srv)
		w.exec(`UPDATE servers.servers SET runtime_state = $2 WHERE id = $1`, srv, state)
		hints := func(when string) {
			t.Helper()
			if s := w.server(srv); s["config_pending_restart"] != false || s["restart_required"] != false {
				t.Errorf("%s, %s: pending %v, required %v", state, when, s["config_pending_restart"], s["restart_required"])
			}
		}
		policy := state == "starting"
		w.setCrashDefaults(crash(policy, true, 60, 2))
		res := w.do(w.admin, http.MethodPost, w.clientPath(srv, "/power"), map[string]string{"action": "start"})
		wantStatus(t, "start", res, http.StatusAccepted, "")
		hints("after the request")
		w.settle(commandID(t, res), "")
		hints("after the start")
		if w.sweep(); w.flagged(srv) {
			t.Fatalf("%s: no sync after the start", state)
		}
		hints("during the sync")
		w.settle(w.lastSync(state, srv, 1), "")
		hints("after the sync")
		if w.spec(srv).GetCrashPolicy().GetEnabled() != policy {
			t.Errorf("%s: the node keeps the old policy", state)
		}
	}
}

// A late result of a node that the server has left locks its command and then
// the server. A change that drops the failed syncs holds the server already, so
// it leaves a command that is locked; the next change drops that one.
//
// Task: TASK-0535 AC-02
func TestLateSyncResultVersusDetails(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		pause string // the query before which the first transaction waits
		late  bool   // the first one is the late result
		left  int    // failed syncs after both
	}{
		{"the result is first", lockServer, true, 2},
		{"the change is first", "-- name: RequestSpecSync ", false, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w := newLW(t)
			former := w.p.EnrollNode("former")
			srv := w.ownedServer(nil)
			w.runs(srv)
			for i := range 2 {
				w.exec(`UPDATE servers.servers SET spec_sync_pending = true WHERE id = $1`, srv)
				w.exec(`UPDATE servers.resource_updates SET finished_at = finished_at - interval '1 day' WHERE server_id = $1`, srv)
				w.sweep()
				w.settle(w.lastSync("sync", srv, i+1), "server_busy")
			}
			lost := w.syncs(srv)[0]
			w.exec(`UPDATE servers.commands SET error_code = 'command_lost' WHERE id = $1`, lost)
			w.exec(`UPDATE servers.resource_updates SET error_code = 'command_lost' WHERE command_id = $1`, lost)
			w.exec(`UPDATE servers.commands SET node_id = $2 WHERE server_id = $1`, srv, former.NodeID)
			w.exec(`UPDATE servers.resource_updates SET node_id = $2 WHERE server_id = $1`, srv, former.NodeID)

			result := func(s *servers.Service) error {
				return db.InTx(context.Background(), s.Pool, func(tx pgx.Tx) error {
					if err := s.Infra.LockNode(context.Background(), tx, former.NodeID); err != nil {
						return err
					}
					_, err := s.ApplyResult(context.Background(), tx, former.NodeID, outcome(lost, "server_busy", nil).GetCommandResult())
					return err
				})
			}
			change := func(s *servers.Service, enabled bool) error {
				_, err := s.UpdateDetails(context.Background(), authz.Subject{UserID: w.root.ID, RootAdmin: true}, srv, servers.DetailsInput{
					CrashOverrides: &servers.CrashOverridesUpdate{Enabled: servers.Override[bool]{Set: true, Value: &enabled}}})
				return err
			}
			s, ready, release := pausedService(t, w.p, tc.pause)
			first, second := func() error { return change(s, false) }, func() error { return result(w.p.App.Servers) }
			if tc.late {
				first, second = func() error { return result(s) }, func() error { return change(w.p.App.Servers, false) }
			}
			errFirst, errSecond := raceNodeLock(t, w.p, ready, release, first, second)
			wantNoError(t, map[string]error{"first": errFirst, "second": errSecond})
			if n := len(w.syncs(srv)); n != tc.left || !w.flagged(srv) || w.spec(srv).GetCrashPolicy().GetEnabled() {
				t.Errorf("%d failed syncs, want %d; marked %v; policy %v", n, tc.left, w.flagged(srv), w.spec(srv).GetCrashPolicy())
			}
			if err := change(w.p.App.Servers, true); err != nil {
				t.Fatal(err)
			}
			w.lastSync("after the next change", srv, 1)
		})
	}
}

// A server that gives its own value back follows the node from then on. The
// crash defaults that change at the same moment must reach it.
//
// Task: TASK-0535 AC-02
func TestCrashDefaultsVersusAnOwnValueGivenBack(t *testing.T) {
	t.Parallel()
	w := newLW(t)
	// Following no default at all, it is not among the servers that a change of
	// the defaults locks.
	srv := w.ownedServer(map[string]any{"crash_overrides": map[string]any{"enabled": true, "clean_exit_is_crash": true, "lock_seconds": 60, "excerpt_lines": 2}})
	w.runs(srv)
	subj := authz.Subject{UserID: w.root.ID, RootAdmin: true}
	s, ready, release := pausedService(t, w.p, setServerLifecycle)
	errDetails, errNode := raceNodeLock(t, w.p, ready, release, func() error {
		_, err := s.UpdateDetails(context.Background(), subj, srv, servers.DetailsInput{CrashOverrides: &servers.CrashOverridesUpdate{Enabled: servers.Override[bool]{Set: true}}})
		return err
	}, func() error {
		_, err := w.p.App.Servers.UpdateNodeSettings(context.Background(), subj, w.d.NodeID, servers.SettingsUpdate{
			CrashDefaults: &servers.CrashPolicy{Enabled: false, CleanExitIsCrash: true, LockSeconds: 60, ExcerptLines: 2}})
		return err
	})
	wantNoError(t, map[string]error{"details": errDetails, "node settings": errNode})
	if w.spec(srv).GetCrashPolicy().GetEnabled() || !w.flagged(srv) {
		t.Error("the node keeps the old policy")
	}
}

// A server whose sync fails on the panel holds back neither the sync of
// another one nor a transfer, and the sweep reports the error.
//
// Task: TASK-0535 AC-02
func TestSweepGoesOnAfterAFailedSpecSync(t *testing.T) {
	t.Parallel()
	w := newTW(t)
	w.allocs(w.src.NodeID, "25567")
	srvs := []string{w.server(w.src.NodeID, w.allocID(w.src.NodeID, 25566)), w.server(w.src.NodeID, w.allocID(w.src.NodeID, 25567))}
	slices.Sort(srvs)
	id := w.mustStart()
	w.accept(w.dst, w.cmd(id, "prepare_command_id"))
	w.exec(`UPDATE servers.servers SET spec_sync_pending = true WHERE id = ANY ($1)`, srvs)
	forced := errors.New("forced failure")
	var calls atomic.Int32
	w.p.App.Servers.SetBeforeCommit(func(context.Context, pgx.Tx) error {
		if calls.Add(1) == 1 {
			return forced
		}
		return nil
	})
	if err := w.p.App.Servers.Sweep(t.Context()); !errors.Is(err, forced) {
		t.Errorf("the sweep returned %v", err)
	}
	syncs := func(srv string) int {
		return w.n(`SELECT count(*) FROM servers.resource_updates WHERE server_id = $1 AND spec_sync`, srv)
	}
	if syncs(srvs[0]) != 0 || syncs(srvs[1]) != 1 {
		t.Errorf("%d and %d syncs, want 0 and 1", syncs(srvs[0]), syncs(srvs[1]))
	}
	w.wantState("after the sweep", id, servers.TransferClaimed)
	if err := w.p.App.Servers.Sweep(t.Context()); err != nil || syncs(srvs[0]) != 1 {
		t.Errorf("the next sweep: %v, %d syncs", err, syncs(srvs[0]))
	}
}

// The crash defaults of the target change while it commits a transfer. It may
// have loaded the spec of the moved server before that, so the start after the
// transfer makes it load the spec again.
//
// Task: TASK-0535 AC-02
func TestTransferStartBringsAChangedPolicy(t *testing.T) {
	t.Parallel()
	w := newTW(t)
	res := w.start(w.srv, map[string]any{"target_node_id": w.dst.NodeID, "allocations": map[string]any{"auto": autoAny()}, "start_on_completion": true})
	wantStatus(t, "start", res, http.StatusAccepted, "")
	id := w.str(`SELECT id FROM servers.transfers WHERE server_id = $1`, w.srv)
	w.toVerified(id)
	w.advance(id)
	held := w.n(`SELECT generation FROM servers.servers WHERE id = $1 AND node_id = $2`, w.srv, w.dst.NodeID)
	okStatus(t, "crash defaults", w.p.Do(paneltest.Request{Method: http.MethodPatch, Path: "/api/application/nodes/" + w.dst.NodeID, Cookie: w.admin, Body: map[string]any{
		"disk_overallocation_percent": nil, "memory_overallocation_percent": nil, "reserved_shared_cores": nil, "memory_reserve_mib": nil,
		"crash_defaults": crash(false, true, 60, 2)}}), http.StatusOK)
	w.result(w.dst, w.cmd(id, "commit_command_id"), "", nil)
	w.advance(id)
	w.wantState("committed", id, servers.TransferCommitted)
	if got := w.n(`SELECT generation FROM servers.commands WHERE server_id = $1 AND action = 'start' AND node_id = $2`, w.srv, w.dst.NodeID); got <= held {
		t.Errorf("the start asks for generation %d, and the target may hold %d", got, held)
	}
}
