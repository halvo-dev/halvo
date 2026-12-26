package servers_test

import (
	"context"
	"net/http"
	"sync/atomic"
	"testing"

	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/platform/icon/icontest"
	"github.com/halvo/halvo/internal/panel/servers"
)

// pauseAtClientChecked blocks the first client operation after its pre-lock
// checks until release is closed.
func pauseAtClientChecked(w *lw) (ready, release chan struct{}) {
	ready, release = make(chan struct{}), make(chan struct{})
	var n atomic.Int64
	w.p.App.Servers.Hooks.Set(func(_ context.Context, p string) {
		if p != servers.HookClientChecked || n.Add(1) != 1 {
			return
		}
		close(ready)
		<-release
	})
	return ready, release
}

// Cross-review (S-01, D15, D30): a client write that passed its checks and
// then waits while a permission reduction, a suspension or a deletion
// commits re-decides on the locked row with fresh grants: 403, 409
// server_suspended or 404, and nothing is written.
func TestClientWritesRecheckUnderLock(t *testing.T) {
	t.Parallel()
	type op struct {
		name   string
		perms  []string
		call   func(w *lw, srv, alloc, cookie string) paneltest.Response
		wrote  func(w *lw, srv, alloc string) bool
		status int
	}
	ops := []op{
		{"settings", []string{"server.settings.rename"}, func(w *lw, srv, _, c string) paneltest.Response {
			return w.do(c, http.MethodPatch, w.clientPath(srv, "/settings"), map[string]any{"name": "raced"})
		}, func(w *lw, srv, _ string) bool {
			return str(w.text("SELECT name FROM servers.servers WHERE id = $1", srv)) == "raced"
		}, http.StatusOK},
		{"startup", []string{"server.startup.update"}, func(w *lw, srv, _, c string) paneltest.Response {
			return w.do(c, http.MethodPatch, w.clientPath(srv, "/startup"), map[string]any{"variables": map[string]string{"MOTD": "raced"}})
		}, func(w *lw, srv, _ string) bool {
			return str(w.text("SELECT value FROM servers.server_variables WHERE server_id = $1 AND env_name = 'MOTD'", srv)) == "raced"
		}, http.StatusOK},
		{"allocation notes", []string{"server.allocations.update"}, func(w *lw, srv, a, c string) paneltest.Response {
			return w.client(c, http.MethodPatch, srv, "/"+a, map[string]any{"notes": "raced"})
		}, func(w *lw, _, a string) bool { return str(w.hold(a).Notes) == "raced" }, http.StatusOK},
		{"restart", []string{"server.power.restart"}, func(w *lw, srv, _, c string) paneltest.Response {
			return w.power(c, srv, "restart")
		}, func(w *lw, srv, _ string) bool { return w.openCount(srv, "restart") > 0 }, http.StatusAccepted},
		{"icon", []string{"server.settings.change_icon"}, func(w *lw, srv, _, c string) paneltest.Response { // TASK-0571
			return w.do(c, http.MethodPut, w.clientPath(srv, "/icon"), icontest.WebP(32, 32))
		}, func(w *lw, srv, _ string) bool {
			return w.count("SELECT count(*) FROM servers.server_icons WHERE server_id = $1", srv) > 0
		}, http.StatusOK},
	}
	changes := []struct {
		name   string
		apply  func(w *lw, srv, membership string)
		status int
	}{
		{"reduction", func(w *lw, srv, m string) {
			okStatus(w.t, "reduce", w.do(w.ownerSession, http.MethodPatch, w.clientPath(srv, "/subusers/"+m), map[string]any{"permissions": []string{}}), http.StatusOK)
		}, http.StatusForbidden},
		{"suspension", func(w *lw, srv, _ string) {
			okStatus(w.t, "suspend", w.do(w.admin, http.MethodPost, w.adminPath(srv, "/suspension"), map[string]any{"suspended": true}), http.StatusOK)
		}, http.StatusConflict},
		{"deletion", func(w *lw, srv, _ string) { w.mustDelete(srv, false) }, http.StatusNotFound},
	}
	for _, o := range ops {
		for _, c := range changes {
			t.Run(o.name+"/"+c.name, func(t *testing.T) {
				t.Parallel()
				w := newLW(t)
				egg := w.p.CreateEgg(w.root, startupEgg()).ID
				w.mustAllocs("203.0.113.9", "25565")
				a := w.alloc("203.0.113.9", 25565)
				srv := w.mustCreateWith(explicit(a), map[string]any{"owner_id": w.owner.ID, "egg": "egg_id", "egg_id": egg, "skip_install": true})
				mate, cookie := w.user("mate")
				m := w.member(srv, mate, o.perms...)
				ready, release := pauseAtClientChecked(w)
				done := make(chan paneltest.Response, 1)
				go func() { done <- o.call(w, srv, a, cookie) }()
				paneltest.Wait(t, ready)
				c.apply(w, srv, m)
				close(release)
				res := <-done
				w.p.App.Servers.Hooks.Set(nil)
				if res.Status != c.status {
					t.Fatalf("after the %s: %d %s, want %d", c.name, res.Status, res.Body, c.status)
				}
				if o.wrote(w, srv, a) {
					t.Fatalf("the %s was written after the %s", o.name, c.name)
				}
			})
		}
	}
}

func (w *lw) openCount(serverID, action string) int {
	return w.count("SELECT count(*) FROM servers.commands WHERE server_id = $1 AND action = $2", serverID, action)
}

// Cross-review (D9, D68): the admin build checks the node's final
// desired-or-held union: at 4 000 counted allocations a one-for-one swap is
// allowed, an addition is 409 node_capacity_exceeded, and a removed but
// still held allocation stays counted.
func TestBuildCapacityUnion(t *testing.T) {
	t.Parallel()
	w := newLW(t)
	w.mustAllocs("203.0.113.9", "25565-25567")
	a, b, c := w.alloc("203.0.113.9", 25565), w.alloc("203.0.113.9", 25566), w.alloc("203.0.113.9", 25567)
	srv := w.mustCreateWith(explicit(a), map[string]any{"owner_id": w.owner.ID})
	filler := w.ownedServer(nil)
	// 3 999 further counted allocations: the node is at 4 000.
	w.exec(`INSERT INTO infra.allocations (id, node_id, ip, port, server_id, created_at)
		SELECT 'alloc_fill' || lpad(g::text, 22, '0'), $1, '10.99.0.1', 20000 + g, $2, now() FROM generate_series(1, 3999) g`, w.d.NodeID, filler)
	if n := w.count("SELECT count(*) FROM infra.allocations WHERE node_id = $1 AND (server_id IS NOT NULL OR hold_state IS NOT NULL)", w.d.NodeID); n != 4000 {
		t.Fatalf("counted %d", n)
	}
	wantStatus(t, "addition at 4000", w.build(srv, map[string]any{"add_ids": []string{b}}), http.StatusConflict, "node_capacity_exceeded")
	wantStatus(t, "one-for-one swap at 4000", w.build(srv, map[string]any{"add_ids": []string{b}, "remove_ids": []string{a}, "primary_id": b}), http.StatusOK, "")
	// A running container binds b: removing it keeps it counted.
	start := w.start(srv)
	w.accept(start)
	gen, hash := w.specHash(srv)
	w.mustProcess(w.startResult(start, srv, gen, hash, "c-1"))
	wantStatus(t, "swap of a held allocation", w.build(srv, map[string]any{"add_ids": []string{c}, "remove_ids": []string{b}, "primary_id": c}), http.StatusConflict, "node_capacity_exceeded")
}
