package servers_test

import (
	"context"
	"net/http"
	"testing"
	"time"

	genactivity "github.com/halvo/halvo/gen/activity"
	"github.com/halvo/halvo/internal/panel/activity/activitytest"
	"github.com/halvo/halvo/internal/panel/paneltest"
)

func (w *lw) power(cookie, serverID, action string) paneltest.Response {
	return w.do(cookie, http.MethodPost, w.clientPath(serverID, "/power"), map[string]string{"action": action})
}

// SPEC-0005 AC-22 (D31, D50): restart needs server.power.restart, kill
// server.power.stop; both queue their command under the power rules and
// are delivered as RestartServer (with the generation) and KillServer;
// restart of a starting server is server_busy, of a stopping one allowed.
// AC: SPEC-0005 AC-22
func TestRestartAndKill(t *testing.T) {
	t.Parallel()
	w := newLW(t)
	rec := &recordingSender{}
	w.p.App.Servers.SetSender(rec)
	srv := w.ownedServer(nil)
	starter, starterSession := w.user("starter")
	w.member(srv, starter, "server.power.start", "server.power.stop")
	restarter, restarterSession := w.user("restarter")
	w.member(srv, restarter, "server.power.restart")

	wantStatus(t, "restart without server.power.restart", w.power(starterSession, srv, "restart"), http.StatusForbidden, "forbidden")
	wantStatus(t, "kill without server.power.stop", w.power(restarterSession, srv, "kill"), http.StatusForbidden, "forbidden")
	res := w.power(restarterSession, srv, "restart")
	okStatus(t, "restart", res, http.StatusAccepted)
	restart := commandID(t, res)
	res = w.power(starterSession, srv, "kill")
	okStatus(t, "kill", res, http.StatusAccepted)
	kill := commandID(t, res)
	for _, c := range []struct{ id, action string }{{restart, "restart"}, {kill, "kill"}} {
		if a := w.text("SELECT action FROM servers.commands WHERE id = $1", c.id); *a != c.action {
			t.Fatalf("%s queued %s", c.action, *a)
		}
		if _, err := w.p.App.Servers.Deliver(context.Background(), c.id); err != nil {
			t.Fatal(err)
		}
		s := rec.last()
		switch {
		case s.node != w.d.NodeID:
			t.Fatalf("%s delivered to %s", c.action, s.node)
		case c.action == "restart" && (s.cmd.GetRestartServer().GetServerId() != srv || s.cmd.GetRestartServer().GetGeneration() != uint64(w.gen(srv))): //nolint:gosec // ≥ 1
			t.Fatalf("restart message %v", s.cmd)
		case c.action == "kill" && s.cmd.GetKillServer().GetServerId() != srv:
			t.Fatalf("kill message %v", s.cmd)
		}
	}
	activitytest.AssertOne(t, w.p.Pool, genactivity.ServerPowerRestart, activitytest.Server(srv), activitytest.Actor(genactivity.UserActor, restarter.ID), activitytest.Prop("source", "api"))
	activitytest.AssertOne(t, w.p.Pool, genactivity.ServerPowerKill, activitytest.Server(srv), activitytest.Actor(genactivity.UserActor, starter.ID), activitytest.Prop("source", "api"))
	var view struct {
		LastCommand struct {
			Action string `json:"action"`
		} `json:"last_command"`
	}
	w.do(w.ownerSession, http.MethodGet, w.clientPath(srv, ""), nil).JSON(t, &view)
	if view.LastCommand.Action != "kill" {
		t.Fatalf("last_command %s", view.LastCommand.Action)
	}
	w.exec("UPDATE servers.servers SET runtime_state = 'starting' WHERE id = $1", srv)
	wantStatus(t, "restart while starting", w.power(w.ownerSession, srv, "restart"), http.StatusConflict, "server_busy")
	w.mustProcess(paneltest.Result(restart, "start_canceled")) // the first restart is resolved
	w.exec("UPDATE servers.servers SET runtime_state = 'stopping' WHERE id = $1", srv)
	wantStatus(t, "restart while stopping", w.power(w.ownerSession, srv, "restart"), http.StatusAccepted, "")
	wantStatus(t, "kill while stopping", w.power(w.ownerSession, srv, "kill"), http.StatusAccepted, "")
	w.exec("UPDATE servers.servers SET runtime_state = 'offline', install_state = 'running' WHERE id = $1", srv)
	wantStatus(t, "restart while installing", w.power(w.ownerSession, srv, "restart"), http.StatusConflict, "server_installing")
	wantStatus(t, "kill while installing", w.power(w.ownerSession, srv, "kill"), http.StatusAccepted, "")
	wantStatus(t, "unknown action", w.power(w.ownerSession, srv, "pause"), http.StatusUnprocessableEntity, "validation_failed")
}

// SPEC-0005 AC-47, AC-43 restart part (D50, D59, D66): RestartServer creates
// pending holds with its command ID; a removal during the restart makes the
// hold releasing; a successful result with a matching port set adopts the
// StartOutcome exactly like a start (effective startup, applied resources,
// running holds, restart_required cleared); a stale restart result is
// ignored; a failed or expired restart frees its pending holds.
// AC: SPEC-0005 AC-43
// AC: SPEC-0005 AC-47
func TestRestartAdoption(t *testing.T) {
	t.Parallel()
	w := newLW(t)
	w.mustAllocs("203.0.113.9", "25565-25566")
	a1, a2 := w.alloc("203.0.113.9", 25565), w.alloc("203.0.113.9", 25566)
	srv := w.mustCreateWith(explicit(a1, a2), map[string]any{"owner_id": w.owner.ID})
	w.exec("UPDATE servers.servers SET restart_required = true, restart_required_fields = '{memory}', restart_required_generation = generation WHERE id = $1", srv)

	res := w.power(w.ownerSession, srv, "restart")
	okStatus(t, "restart", res, http.StatusAccepted)
	restart := commandID(t, res)
	for _, id := range []string{a1, a2} {
		if h := w.hold(id); str(h.State) != "pending" || str(h.Command) != restart {
			t.Fatalf("hold of %s after restart: %+v", id, h)
		}
	}
	w.accept(restart)
	gen, hash := w.specHash(srv)
	// Remove a2 while the restart is open: releasing, not free.
	wantStatus(t, "remove a2", w.client(w.ownerSession, http.MethodDelete, srv, "/"+a2, nil), http.StatusNoContent, "")
	w.wantHold("a2 during the restart", a2, srv, "releasing")

	r := w.startResult(restart, srv, gen, hash, "c-restart")
	r.GetCommandResult().Start.EffectiveArgv = []string{"/halvo-test-server", "restarted"}
	w.mustProcess(r)
	w.wantHold("a1 after the restart", a1, srv, "running")
	s := w.server(srv)
	if es, _ := s["effective_startup"].(map[string]any); es == nil || es["argv"].([]any)[1] != "restarted" {
		t.Fatalf("effective_startup after restart: %v", s["effective_startup"])
	}
	if s["restart_required"] != false {
		t.Fatalf("restart_required after restart: %v", s["restart_required"])
	}
	if c, _ := s["applied_resources"].(map[string]any)["container"].(map[string]any); c == nil {
		t.Fatalf("applied resources after restart: %v", s["applied_resources"])
	}

	// A second restart takes over the holds of the finished one; a third
	// while it is open is refused (one unresolved start at a time); a late
	// duplicate of the first result changes nothing.
	third := commandID(t, w.power(w.ownerSession, srv, "restart"))
	wantStatus(t, "restart while one is open", w.power(w.ownerSession, srv, "restart"), http.StatusConflict, "server_busy")
	w.mustProcess(w.startResult(restart, srv, gen, hash, "c-stale"))
	if h := w.hold(a1); str(h.Command) != third || str(h.Container) == "c-stale" {
		t.Fatalf("a stale restart result changed the hold: %+v", h)
	}
	// A failed restart reverts to the previous container's running hold.
	w.mustProcess(paneltest.Result(third, "start_canceled"))
	if h := w.hold(a1); str(h.State) != "running" || str(h.Container) != "c-restart" || h.Command != nil {
		t.Fatalf("a1 after a failed restart: %+v", h)
	}
	w.offline(srv)
	w.wantHold("a1 offline", a1, "", "")

	// An expired restart (never accepted) frees its pending holds.
	exp := commandID(t, w.power(w.ownerSession, srv, "restart"))
	w.wantHold("pending", a1, srv, "pending")
	w.p.Clock.Advance(2 * time.Minute)
	if err := w.p.App.Servers.Sweep(context.Background()); err != nil {
		t.Fatal(err)
	}
	if st, code := w.p.Command(exp); st != "expired" || str(code) != "command_expired" {
		t.Fatalf("restart after its expiry: %s %s", st, str(code))
	}
	w.wantHold("after the expiry", a1, "", "")
}

// Cross-review (D59, D66): a second start or restart while the first is
// executable is 409 server_busy and the first command keeps its holds; a
// start lost locally keeps its holds and blocks another start until a
// Hello shows no binding; then a new start takes the holds.
func TestOneUnresolvedStartAtATime(t *testing.T) {
	t.Parallel()
	w := newLW(t)
	w.mustAllocs("203.0.113.9", "25565")
	a := w.alloc("203.0.113.9", 25565)
	srv := w.mustCreateWith(explicit(a), map[string]any{"owner_id": w.owner.ID})
	first := commandID(t, w.power(w.ownerSession, srv, "start"))
	for _, action := range []string{"start", "restart"} {
		wantStatus(t, "second "+action, w.power(w.ownerSession, srv, action), http.StatusConflict, "server_busy")
	}
	if h := w.hold(a); str(h.Command) != first || str(h.State) != "pending" {
		t.Fatalf("the first start lost its hold: %+v", h)
	}
	wantStatus(t, "kill is not a start", w.power(w.ownerSession, srv, "kill"), http.StatusAccepted, "")
	// The first start is accepted and then lost locally (no result, past
	// its deadline and the grace).
	w.accept(first)
	w.p.Clock.Advance(time.Minute + 61*time.Second)
	if err := w.p.App.Servers.Sweep(context.Background()); err != nil {
		t.Fatal(err)
	}
	if st, code := w.p.Command(first); st != "failed" || str(code) != "command_lost" {
		t.Fatalf("first start: %s %s", st, str(code))
	}
	w.wantHold("lost start keeps its hold", a, srv, "pending")
	w.mustHello(nil) // online again; the Hello lists no binding and no open command
	w.wantHold("absence confirmed", a, "", "")
	second := commandID(t, w.power(w.ownerSession, srv, "restart"))
	if h := w.hold(a); str(h.Command) != second {
		t.Fatalf("the new restart does not hold A: %+v", h)
	}
	// With the lost start's hold still in place (node back, Hello not yet
	// sent), another start is refused.
	w.accept(second)
	w.p.Clock.Advance(time.Minute + 61*time.Second)
	if err := w.p.App.Servers.Sweep(context.Background()); err != nil {
		t.Fatal(err)
	}
	w.exec("UPDATE infra.nodes SET last_seen_at = $2 WHERE id = $1", w.d.NodeID, w.p.Clock.Now())
	wantStatus(t, "start over a lost start's hold", w.power(w.ownerSession, srv, "start"), http.StatusConflict, "server_busy")
}
