package servers_test

import (
	"cmp"
	"fmt"
	"net/http"
	"slices"
	"testing"
	"time"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/paneltest"
)

// crash is a complete NodeCrashDefaults.
func crash(enabled, clean bool, lock, lines int) map[string]any {
	return map[string]any{"enabled": enabled, "clean_exit_is_crash": clean, "lock_seconds": lock, "excerpt_lines": lines}
}

func (w *lw) setCrashDefaults(c map[string]any) {
	w.t.Helper()
	okStatus(w.t, "crash defaults", w.settings(map[string]any{"crash_defaults": c}), http.StatusOK)
}

func (w *lw) details(srv string, body map[string]any) paneltest.Response {
	w.t.Helper()
	return w.do(w.admin, http.MethodPatch, w.adminPath(srv, "/details"), body)
}

// runs makes srv a running server whose node holds the current spec.
func (w *lw) runs(srv string) {
	w.t.Helper()
	w.exec(`UPDATE servers.servers SET runtime_state = 'running', observed_generation = generation WHERE id = $1`, srv)
}

// held is the generation of the spec that the node reports for srv.
func (w *lw) held(srv string) (gen uint64) {
	w.t.Helper()
	if err := w.p.Pool.QueryRow(w.t.Context(), `SELECT observed_generation FROM servers.servers WHERE id = $1`, srv).Scan(&gen); err != nil {
		w.t.Fatal(err)
	}
	return gen
}

// reports sends a Hello of the node with srv in state, on the spec gen.
func (w *lw) reports(srv string, gen uint64, state daemonv1.ServerState) {
	w.t.Helper()
	w.mustHello(func(r *daemonv1.HelloRequest) {
		r.ContractVersion = cmp.Or(w.d.Contract, r.GetContractVersion())
		r.Servers = []*daemonv1.ServerObservation{{ServerId: srv, ObservedGeneration: gen, State: state}}
	})
}

// base is the generation that the sync cmd makes the node load.
func (w *lw) base(cmd string) (gen uint64) {
	w.t.Helper()
	if err := w.p.Pool.QueryRow(w.t.Context(), `SELECT base_generation FROM servers.resource_updates WHERE command_id = $1`, cmd).Scan(&gen); err != nil {
		w.t.Fatal(err)
	}
	return gen
}

// lastSync is the newest of exactly n spec syncs of srv.
func (w *lw) lastSync(what, srv string, n int) string {
	w.t.Helper()
	cmds := w.syncs(srv)
	if len(cmds) != n || n == 0 {
		w.t.Fatalf("%s: %d spec syncs, want %d", what, len(cmds), n)
	}
	return cmds[n-1]
}

func (w *lw) sweep() {
	w.t.Helper()
	if err := w.p.App.Servers.Sweep(w.t.Context()); err != nil {
		w.t.Fatal(err)
	}
}

// syncs are the spec sync commands of srv, the oldest first.
func (w *lw) syncs(srv string) []string {
	w.t.Helper()
	rows, err := w.p.Pool.Query(w.t.Context(), `SELECT c.id FROM servers.commands c JOIN servers.resource_updates u ON u.command_id = c.id
WHERE c.server_id = $1 AND c.action = 'update_resources' AND u.spec_sync ORDER BY c.generation`, srv)
	if err != nil {
		w.t.Fatal(err)
	}
	defer rows.Close()
	out := []string{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			w.t.Fatal(err)
		}
		out = append(out, id)
	}
	if err := rows.Err(); err != nil {
		w.t.Fatal(err)
	}
	return out
}

func (w *lw) flagged(srv string) bool {
	w.t.Helper()
	return w.count(`SELECT count(*) FROM servers.servers WHERE id = $1 AND spec_sync_pending`, srv) == 1
}

// settle reports the command as accepted and ended with code ("" succeeded).
func (w *lw) settle(cmd, code string) {
	w.t.Helper()
	for _, msg := range []*daemonv1.ConnectRequest{paneltest.Accepted(cmd, w.p.Clock.Now().Add(time.Minute)), outcome(cmd, code, nil)} {
		if err := w.process(msg); err != nil {
			w.t.Fatal(err)
		}
	}
}

// visible is what the owner and an admin see of the server that a sync must
// not change, and the number of activity entries.
func (w *lw) visible(srv string) string {
	w.t.Helper()
	out := ""
	for _, path := range []string{w.clientPath(srv, ""), w.adminPath(srv, "")} {
		res := w.do(w.admin, http.MethodGet, path, nil)
		okStatus(w.t, "read", res, http.StatusOK)
		var m map[string]any
		res.JSON(w.t, &m)
		if s, ok := m["server"].(map[string]any); ok {
			m = s
		}
		for _, k := range []string{"crash_policy", "node_last_seen_at"} {
			delete(m, k)
		}
		out += fmt.Sprint(m)
	}
	return out + fmt.Sprint(w.count(`SELECT count(*) FROM activity.events WHERE event NOT LIKE 'auth:%'`))
}

// SPEC-0017 D2: a changed crash default reaches every server that follows it,
// without a restart and without a trace for its users. That includes a server
// without a container, because a daemon restarts a crashed one on its own. One
// that is installed, restored, moved or suspended waits for the end of that.
//
// Task: TASK-0535 AC-02
func TestCrashDefaultsReachTheServers(t *testing.T) {
	t.Parallel()
	w := newLW(t)
	other := w.p.EnrollNode("other")
	states := map[string]string{
		"running":      `runtime_state = 'running'`,
		"starting":     `runtime_state = 'starting'`,
		"offline":      `runtime_state = 'offline'`,
		"stopping":     `runtime_state = 'stopping'`,
		"installing":   `runtime_state = 'running', install_state = 'running'`,
		"restoring":    `runtime_state = 'running', restore_state = 'running'`,
		"transferring": `runtime_state = 'running'`,
		"suspended":    `runtime_state = 'running', suspended_at = now()`,
	}
	ids, before, seen := map[string]string{}, map[string]int64{}, map[string]string{}
	for name, set := range states {
		srv := w.ownedServer(map[string]any{"name": name})
		w.exec(`UPDATE servers.servers SET observed_generation = generation, `+set+` WHERE id = $1`, srv)
		ids[name], before[name] = srv, w.gen(srv)
	}
	w.exec(`INSERT INTO servers.transfers(id,server_id,source_node_id,target_node_id,state,take_node_local_repository,start_on_completion,created_at)
VALUES ('trf_01m834d12we2e8b2v8d8353hcz',$1,$2,$3,'streaming',false,false,now())`, ids["transferring"], w.d.NodeID, other.NodeID)
	own := w.ownedServer(map[string]any{"name": "own", "crash_overrides": map[string]any{"enabled": true}})
	w.runs(own)
	ownGen := w.gen(own)

	w.sweep() // stops the suspended server, which is no part of the sync
	w.setCrashDefaults(crash(false, true, 60, 2))
	for name, srv := range ids {
		if w.gen(srv) != before[name] || !w.flagged(srv) {
			t.Errorf("%s: the change itself raised the generation or did not request the sync", name)
		}
		seen[name] = w.visible(srv)
	}
	if w.flagged(own) {
		t.Error("a server with its own value gets a sync")
	}
	w.sweep()
	busy := []string{"installing", "restoring", "transferring", "suspended"}
	for name, srv := range ids {
		want := 1
		if slices.Contains(busy, name) {
			want = 0
		}
		if got := w.syncs(srv); len(got) != want || w.gen(srv) != before[name]+int64(want) || w.flagged(srv) != (want == 0) {
			t.Errorf("%s: %d commands, generation %d after %d, flagged %v", name, len(got), w.gen(srv), before[name], w.flagged(srv))
		}
		if got := w.visible(srv); got != seen[name] {
			t.Errorf("%s: the sync is visible\n%s\n%s", name, seen[name], got)
		}
		if p := w.spec(srv).GetCrashPolicy(); p.GetEnabled() || !p.GetCleanExitIsCrash() {
			t.Errorf("%s: the spec has %v", name, p)
		}
	}
	if w.gen(own) != ownGen || !w.spec(own).GetCrashPolicy().GetEnabled() {
		t.Error("a server with its own value changed")
	}
	w.exec(`UPDATE servers.servers SET install_state = 'succeeded' WHERE id = $1`, ids["installing"])
	w.exec(`UPDATE servers.transfers SET state = 'failed', finished_at = now()`)
	w.exec(`UPDATE servers.servers SET restore_state = NULL WHERE id = $1`, ids["restoring"])
	w.exec(`UPDATE servers.servers SET suspended_at = NULL, runtime_state = 'offline' WHERE id = $1`, ids["suspended"])
	w.sweep()
	for _, name := range busy {
		if srv := ids[name]; len(w.syncs(srv)) != 1 || w.gen(srv) != before[name]+1 || w.flagged(srv) {
			t.Errorf("%s has ended: %d commands, generation %d after %d", name, len(w.syncs(srv)), w.gen(srv), before[name])
		}
	}

	for _, name := range []string{"running", "offline"} {
		srv := ids[name]
		cmd := w.lastSync(name, srv, 1)
		if n := w.count(`SELECT count(*) FROM servers.resource_updates WHERE command_id = $1 AND base_generation = $2 AND new_generation = $2 + 1`,
			cmd, before[name]+1); n != 1 {
			t.Fatalf("%s: the command does not make the node load the current spec", name)
		}
		w.settle(cmd, "")
		if w.gen(srv) != before[name]+2 || w.visible(srv) != seen[name] {
			t.Errorf("%s: after the success: generation %d, want %d; or it is visible", name, w.gen(srv), before[name]+2)
		}
		// The node goes on reporting the generation of the spec it loaded.
		w.exec(`UPDATE servers.servers SET observed_generation = $2 WHERE id = $1`, srv, w.base(cmd))
		if got := w.visible(srv); got != seen[name] {
			t.Errorf("%s: a later report changes what is shown\n%s\n%s", name, seen[name], got)
		}
		w.sweep()
		if got := w.syncs(srv); len(got) != 1 {
			t.Errorf("%s: a finished sync starts again: %v", name, got)
		}
	}
}

// Each crash default reaches the servers without an own value of exactly that
// member.
//
// Task: TASK-0535 AC-02
func TestCrashDefaultsPassOwnValues(t *testing.T) {
	w := newLifecycleWorld(t)
	own := map[string]any{"enabled": true, "clean_exit_is_crash": true, "lock_seconds": 60, "excerpt_lines": 2}
	ids := map[string]string{}
	for member, value := range own {
		ids[member] = w.ownedServer(map[string]any{"name": member, "crash_overrides": map[string]any{member: value}})
	}
	for member, defaults := range map[string]map[string]any{
		"enabled":             crash(false, true, 60, 2),
		"clean_exit_is_crash": crash(true, false, 60, 2),
		"lock_seconds":        crash(true, true, 90, 2),
		"excerpt_lines":       crash(true, true, 60, 9),
	} {
		w.setCrashDefaults(crash(true, true, 60, 2))
		w.exec(`UPDATE servers.servers SET spec_sync_pending = false`)
		w.setCrashDefaults(defaults)
		for name, srv := range ids {
			if w.flagged(srv) != (name != member) {
				t.Errorf("%s changed: the server with its own %s is marked: %v", member, name, w.flagged(srv))
			}
		}
	}
}

// Changes in short succession end with the newest value and never queue more
// than one command at a time.
//
// Task: TASK-0535 AC-02
func TestSpecSyncNewestValueWins(t *testing.T) {
	t.Parallel()
	w := newLW(t)
	srv := w.ownedServer(nil)
	w.runs(srv)
	jobs := func() int { return w.count(`SELECT count(*) FROM river_job`) }
	before := jobs()
	w.setCrashDefaults(crash(false, true, 60, 2))
	w.setCrashDefaults(crash(false, false, 60, 2))
	if n := jobs() - before; n != 0 {
		t.Errorf("two changes queued %d jobs", n)
	}
	w.sweep()
	if got := w.syncs(srv); len(got) != 1 || jobs() != before+1 {
		t.Fatalf("two changes sent %v in %d jobs", got, jobs()-before)
	}
	// The node loads the spec for the open command; both changes after that
	// need another one.
	w.setCrashDefaults(crash(true, false, 60, 2))
	okStatus(t, "own value", w.details(srv, map[string]any{"crash_overrides": map[string]any{"clean_exit_is_crash": true}}), http.StatusOK)
	w.sweep()
	w.sweep()
	if got := w.syncs(srv); len(got) != 1 {
		t.Fatalf("an open sync is overtaken: %v", got)
	}
	w.settle(w.syncs(srv)[0], "")
	w.sweep()
	cmds := w.syncs(srv)
	if len(cmds) != 2 || jobs() != before+2 {
		t.Fatalf("the later changes sent %v", cmds)
	}
	if p := w.spec(srv).GetCrashPolicy(); !p.GetEnabled() || !p.GetCleanExitIsCrash() {
		t.Fatalf("the node loads %v, not the newest policy", p)
	}
	w.settle(cmds[1], "")
	w.sweep()
	if got := w.syncs(srv); len(got) != 2 || w.flagged(srv) {
		t.Fatalf("the sync does not end: %v", got)
	}
	// Back to the value that the node has: nothing to do.
	gen := w.gen(srv)
	w.setCrashDefaults(crash(true, false, 60, 2))
	if w.flagged(srv) || w.gen(srv) != gen {
		t.Error("an unchanged default starts a sync")
	}
}

// A node with many servers gets them in batches, and every other job of the
// panel comes first.
//
// Task: TASK-0535 AC-02
func TestSpecSyncRunsInBatches(t *testing.T) {
	t.Parallel()
	const batch, servers = 25, 31
	w := newLW(t)
	srv := w.ownedServer(nil)
	w.runs(srv)
	w.exec(`INSERT INTO servers.servers SELECT (jsonb_populate_record(s, jsonb_build_object('id', 'srv_01m834d12we2e8b2v8d8353h' || lpad(n::text, 2, '0'), 'db_prefix', databases.new_prefix()))).*
FROM servers.servers s, generate_series(1, $1) n`, servers-1)
	open := func() int {
		return w.count(`SELECT count(*) FROM servers.resource_updates WHERE spec_sync AND state = 'pending'`)
	}
	w.setCrashDefaults(crash(false, true, 60, 2))
	for range 3 {
		if w.sweep(); open() != batch {
			t.Fatalf("%d syncs are open, want %d", open(), batch)
		}
	}
	first := w.text(`SELECT command_id FROM servers.resource_updates WHERE spec_sync ORDER BY server_id LIMIT 1`)
	w.settle(*first, "")
	if w.sweep(); open() != batch || w.count(`SELECT count(*) FROM servers.resource_updates WHERE spec_sync`) != batch+1 {
		t.Fatalf("a finished sync makes no room: %d open", open())
	}
	low, others := w.count(`SELECT count(*) FROM river_job WHERE priority = 4`), w.count(`SELECT count(*) FROM river_job WHERE priority <> 1`)
	if low != batch+1 || others != low {
		t.Fatalf("%d jobs have the lowest priority, %d another than the first; want %d", low, others, batch+1)
	}
}

// A sync that fails, expires or gets lost is no failure of the server: nobody
// sees it, and the panel tries again after a pause, which doubles from 5
// minutes to 6 hours. A sync that never succeeds leaves only its latest rows.
//
// Task: TASK-0535 AC-02
func TestFailedSpecSyncIsRetried(t *testing.T) {
	t.Parallel()
	w := newLW(t)
	srv := w.ownedServer(nil)
	w.runs(srv)
	// The failed update of the admin stays visible next to the sync.
	res := w.update(srv, map[string]any{"limits": limits(600, 50, 1024)})
	wantStatus(t, "update", res, http.StatusAccepted, "")
	w.settle(commandID(t, res), "internal")
	held := w.held(srv)
	hello := func() { t.Helper(); w.reports(srv, held, daemonv1.ServerState_SERVER_STATE_RUNNING) }
	hello()
	w.setCrashDefaults(crash(false, true, 60, 2))
	seen := w.visible(srv)
	rows := func(table string) int {
		return w.count(`SELECT count(*) FROM servers.`+table+` WHERE server_id = $1`, srv)
	}
	cmds, updates := rows("commands"), rows("resource_updates")

	// A sync that the node never answered expires here.
	w.sweep()
	w.lastSync("first", srv, 1)
	w.p.Clock.Advance(61 * time.Second)
	hello()
	if w.sweep(); !w.flagged(srv) || w.visible(srv) != seen {
		t.Fatalf("expired: not requested again, or visible:\n%s\n%s", seen, w.visible(srv))
	}
	last := w.gen(srv)
	for i, pause := range []time.Duration{5, 10, 20, 40, 80, 160, 320, 360, 360, 360, 360} {
		w.p.Clock.Advance(pause*time.Minute - time.Second)
		w.admin = w.p.Login(w.root)
		hello()
		if w.sweep(); w.gen(srv) != last {
			t.Fatalf("failure %d: retried before %d minutes", i+1, pause)
		}
		w.p.Clock.Advance(2 * time.Second)
		hello()
		if w.sweep(); w.gen(srv) <= last || w.flagged(srv) {
			t.Fatalf("failure %d: no retry after %d minutes", i+1, pause)
		}
		last = w.gen(srv)
		open := w.syncs(srv)
		w.settle(open[len(open)-1], "server_busy")
		if !w.flagged(srv) || w.visible(srv) != seen {
			t.Fatalf("failure %d: not requested again, or visible:\n%s\n%s", i+2, seen, w.visible(srv))
		}
	}
	if c, u := rows("commands")-cmds, rows("resource_updates")-updates; c != 9 || u != 9 {
		t.Errorf("12 failures left %d commands and %d updates, want 9", c, u)
	}
	// An own change waits for the shortest pause only, and a success starts the
	// pauses anew.
	w.admin = w.p.Login(w.root)
	hello()
	okStatus(t, "own value", w.details(srv, map[string]any{"crash_overrides": map[string]any{"clean_exit_is_crash": false}}), http.StatusOK)
	w.p.Clock.Advance(5*time.Minute + time.Second)
	hello()
	if w.sweep(); w.gen(srv) <= last {
		t.Fatal("the own change waits for the long pause")
	}
	open := w.syncs(srv)
	w.settle(open[len(open)-1], "")
	if p := w.spec(srv).GetCrashPolicy(); w.flagged(srv) || p.GetEnabled() || p.GetCleanExitIsCrash() {
		t.Fatalf("the change did not reach the node: %v", p)
	}
	held = w.held(srv)
	w.setCrashDefaults(crash(true, true, 60, 2))
	w.sweep()
	open = w.syncs(srv)
	w.settle(open[len(open)-1], "server_busy")
	last = w.gen(srv)
	w.p.Clock.Advance(5*time.Minute + time.Second)
	hello()
	if w.sweep(); w.gen(srv) <= last {
		t.Error("the pause after a success is not the first one")
	}
}

// An offline node keeps the request until it is back.
//
// Task: TASK-0535 AC-02
func TestSpecSyncWaitsForTheNode(t *testing.T) {
	t.Parallel()
	w := newLW(t)
	srv := w.ownedServer(nil)
	w.runs(srv)
	gen := w.gen(srv)
	w.p.Clock.Advance(10 * time.Minute)
	w.setCrashDefaults(crash(false, true, 60, 2))
	if w.sweep(); len(w.syncs(srv)) != 0 || !w.flagged(srv) || w.gen(srv) != gen {
		t.Fatal("an offline node got a sync, or the request is lost")
	}
	w.d.MustHello(t)
	w.runs(srv)
	if w.sweep(); len(w.syncs(srv)) != 1 {
		t.Fatal("no sync after the Hello")
	}
}

// A start that the node has not reported yet may still load the older spec, so
// the sync waits for it instead of taking the server for an offline one.
//
// Task: TASK-0535 AC-02
func TestSpecSyncWaitsForAStart(t *testing.T) {
	t.Parallel()
	w := newLW(t)
	srv := w.ownedServer(nil)
	gen := w.gen(srv)
	cmd := w.start(srv)
	w.setCrashDefaults(crash(false, true, 60, 2))
	if w.sweep(); !w.flagged(srv) || w.gen(srv) != gen {
		t.Fatal("the sync overtook the start")
	}
	if err := w.process(paneltest.Accepted(cmd, w.p.Clock.Now().Add(time.Minute))); err != nil {
		t.Fatal(err)
	}
	if err := w.process(paneltest.Result(cmd, "")); err != nil {
		t.Fatal(err)
	}
	w.runs(srv)
	if w.sweep(); len(w.syncs(srv)) != 1 {
		t.Fatal("no sync after the start")
	}
}

// A change that needs a restart stays marked as such after a sync, although
// the node then holds the newest generation.
//
// Task: TASK-0535 AC-02
func TestSpecSyncKeepsAPendingRestart(t *testing.T) {
	t.Parallel()
	w := newLW(t)
	srv := w.ownedServer(nil)
	w.runs(srv)
	w.exec(`UPDATE servers.servers SET generation = generation + 1 WHERE id = $1`, srv) // as a change of a variable does
	w.setCrashDefaults(crash(false, true, 60, 2))
	if s := w.server(srv); s["config_pending_restart"] != true || s["restart_required"] != false {
		t.Fatalf("before the sync: %v %v", s["config_pending_restart"], s["restart_required"])
	}
	w.sweep()
	w.settle(w.syncs(srv)[0], "")
	s := w.server(srv)
	if s["config_pending_restart"] != false || s["restart_required"] != true {
		t.Fatalf("after the sync: %v %v", s["config_pending_restart"], s["restart_required"])
	}
	res := w.do(w.ownerSession, http.MethodPost, w.clientPath(srv, "/power"), map[string]string{"action": "restart"})
	okStatus(t, "restart", res, http.StatusAccepted)
	cmd := commandID(t, res)
	for _, msg := range []*daemonv1.ConnectRequest{paneltest.Accepted(cmd, w.p.Clock.Now().Add(time.Minute)), w.startResult(cmd, srv, 1, "", "")} {
		if err := w.process(msg); err != nil {
			t.Fatal(err)
		}
	}
	if s := w.server(srv); s["restart_required"] != false {
		t.Fatal("a restart does not clear the hint")
	}
}

// An admin's own change of a server goes to the node with the change, whether
// the server runs or not, and after an open resource update, whose success must
// find the generation it started from.
//
// Task: TASK-0535 AC-02
func TestDetailsChangeReachesTheNode(t *testing.T) {
	t.Parallel()
	w := newLW(t)
	policy := map[string]any{"crash_policy": map[string]any{"enabled": false, "clean_exit_is_crash": true}}
	for _, state := range []string{"offline", "running"} {
		srv := w.ownedServer(nil)
		w.exec(`UPDATE servers.servers SET runtime_state = $2, observed_generation = generation WHERE id = $1`, srv, state)
		held, seen := w.held(srv), w.server(srv)
		okStatus(t, state, w.details(srv, policy), http.StatusOK)
		w.sweep()
		cmd := w.lastSync(state, srv, 1)
		if w.base(cmd) <= held || w.flagged(srv) {
			t.Fatalf("%s: the node keeps the spec of generation %d", state, held)
		}
		for _, step := range []func(){
			func() {},
			func() { w.settle(cmd, "") },
			func() { w.exec(`UPDATE servers.servers SET observed_generation = $2 WHERE id = $1`, srv, w.base(cmd)) }, // as the node reports it
		} {
			step()
			if s := w.server(srv); s["config_pending_restart"] != seen["config_pending_restart"] || s["restart_required"] != seen["restart_required"] {
				t.Errorf("%s: the change asks for a restart", state)
			}
		}
	}
	installing := w.ownedServer(nil)
	w.runs(installing)
	w.exec(`UPDATE servers.servers SET install_state = 'running' WHERE id = $1`, installing)
	okStatus(t, "installing", w.details(installing, policy), http.StatusOK)
	if w.sweep(); !w.flagged(installing) || len(w.syncs(installing)) != 0 {
		t.Fatal("the change does not wait for the end of the install")
	}
	// One that has no container yet gets it with the first one.
	first := w.ownedServer(nil)
	w.exec(`UPDATE servers.servers SET provisioning = 'pending', runtime_state = 'unknown' WHERE id = $1`, first)
	gen := w.gen(first)
	okStatus(t, "not provisioned", w.details(first, policy), http.StatusOK)
	if w.gen(first) != gen+1 || w.flagged(first) || len(w.syncs(first)) != 0 {
		t.Fatal("the first container does not bring the change")
	}

	live := w.ownedServer(nil)
	w.runs(live)
	gen = w.gen(live)
	okStatus(t, "OOM setting", w.details(live, map[string]any{"oom_killer": false}), http.StatusOK)
	if w.gen(live) != gen || w.flagged(live) || len(w.syncs(live)) != 0 {
		t.Fatal("the OOM setting reached the node")
	}
	res := w.update(live, map[string]any{"limits": limits(600, 50, 1024)})
	wantStatus(t, "update", res, http.StatusAccepted, "")
	okStatus(t, "during an update", w.details(live, policy), http.StatusOK)
	if w.sweep(); w.gen(live) != gen || !w.flagged(live) || len(w.syncs(live)) != 0 {
		t.Fatal("the change overtook the open update")
	}
	w.succeed(res, nil)
	w.wantMemory("after the update", live, 600)
	w.sweep()
	cmd := w.lastSync("after the update", live, 1)
	if w.spec(live).GetCrashPolicy().GetEnabled() {
		t.Fatal("the node loads the old policy")
	}
	w.settle(cmd, "")
	w.wantMemory("after the sync", live, 600)
}

func (w *lw) wantMemory(what, srv string, mib float64) {
	w.t.Helper()
	if l, _ := w.server(srv)["limits"].(map[string]any); l["memory_mib"] != mib {
		w.t.Fatalf("%s: %v MiB, want %v", what, l["memory_mib"], mib)
	}
}
