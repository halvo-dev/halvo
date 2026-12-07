package servers_test

import (
	"context"
	"net/http"
	"testing"
	"time"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/paneltest"
)

// guardedPanel returns panel options with a registry that checks every
// NodeLink send for an open transaction (parity D2-06, FT-R2), and a
// function that arms it with the panel's pool and proves the detector
// works (a positive control: an open transaction is reported).
func guardedPanel(t *testing.T) (*paneltest.NoTxRegistry, func(p *paneltest.Panel)) {
	t.Helper()
	reg := paneltest.NewNoTxRegistry()
	return reg, func(p *paneltest.Panel) {
		t.Helper()
		reg.Guard.Pool = p.Pool
		ctx := context.Background()
		tx, err := p.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(ctx, `SELECT 1`); err != nil {
			t.Fatal(err)
		}
		reg.Guard.Check(ctx, "positive control")
		if err := tx.Rollback(ctx); err != nil {
			t.Fatal(err)
		}
		if v := reg.Guard.Violations(); len(v) != 1 {
			t.Fatalf("the guard does not see an open transaction: %q", v)
		}
		reg.Guard.Check(ctx, "negative control")
		if v := reg.Guard.Violations(); len(v) != 0 {
			t.Fatalf("the guard reports a transaction with none open: %q", v)
		}
		t.Cleanup(func() {
			if v := reg.Guard.Violations(); len(v) != 0 {
				t.Errorf("NodeLink commands sent inside a transaction:\n%q", v)
			}
		})
	}
}

// settleAll answers every open command of node d as the daemon would
// (accepted, then a successful result), so the next action is admitted.
func settleAll(t *testing.T, p *paneltest.Panel, d *paneltest.Daemon) {
	t.Helper()
	ctx := context.Background()
	for _, id := range openCommands(t, p, `SELECT id FROM servers.commands WHERE node_id = $1 AND status IN ('pending','sent','accepted') ORDER BY created_at, id`, d.NodeID) {
		for _, msg := range []*daemonv1.ConnectRequest{paneltest.Accepted(id, p.Clock.Now().Add(time.Hour)), paneltest.Result(id, "")} {
			if _, err := p.App.NodeLink.Process(ctx, d.NodeID, int64(d.Epoch), msg); err != nil { //nolint:gosec // epoch ≥ 1
				t.Fatalf("settle %s: %v", id, err)
			}
		}
	}
}

func openCommands(t *testing.T, p *paneltest.Panel, sql string, args ...any) []string {
	t.Helper()
	rows, err := p.Pool.Query(context.Background(), sql, args...)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var cmds []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		cmds = append(cmds, id)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return cmds
}

// deliverAll runs the delivery job (Service.Deliver, what the River job
// calls) for every pending or sent command and returns how many guarded
// sends that made.
func deliverAll(t *testing.T, p *paneltest.Panel, reg *paneltest.NoTxRegistry) int {
	t.Helper()
	ctx := context.Background()
	cmds := openCommands(t, p, `SELECT id FROM servers.commands WHERE status IN ('pending','sent') ORDER BY created_at, id`)
	before := reg.Guard.Checks()
	for _, id := range cmds {
		if _, err := p.App.Servers.Deliver(ctx, id); err != nil {
			t.Fatalf("deliver %s: %v", id, err)
		}
	}
	return reg.Guard.Checks() - before
}

// Parity D2-06 (FT-R2; SPEC-0005 D2): every command-producing server
// handler (create, reinstall, power, suspension, delete) only writes the
// outbox in its transaction; the command reaches the node stream from the
// delivery job, with no transaction open. A handler or job that called the
// registry's Send while its transaction is open fails here.
func TestServerCommandsAreNeverSentInsideATransaction(t *testing.T) {
	t.Parallel()
	reg, arm := guardedPanel(t)
	w := &lw{aw: &aw{rw: newRW(t, paneltest.System(), paneltest.Options{Registry: reg})}}
	arm(w.p)
	w.owner, w.ownerSession = w.user("owner")
	w.mustAllocs("203.0.113.9", "25565")
	a := w.alloc("203.0.113.9", 25565)
	srv := w.mustCreateWith(explicit(a), map[string]any{"owner_id": w.owner.ID})
	if n := deliverAll(t, w.p, reg); n == 0 {
		t.Fatal("create: no command reached the registry")
	}
	settleAll(t, w.p, w.d)
	steps := []struct {
		name, cookie, method, path string
		body                       any
		status                     int
	}{
		{"client reinstall", w.ownerSession, http.MethodPost, w.clientPath(srv, "/reinstall"), nil, http.StatusAccepted},
		{"admin reinstall", w.admin, http.MethodPost, w.adminPath(srv, "/reinstall"), nil, http.StatusAccepted},
		{"start", w.ownerSession, http.MethodPost, w.clientPath(srv, "/power"), map[string]string{"action": "start"}, http.StatusAccepted},
		{"restart", w.ownerSession, http.MethodPost, w.clientPath(srv, "/power"), map[string]string{"action": "restart"}, http.StatusAccepted},
		{"stop", w.ownerSession, http.MethodPost, w.clientPath(srv, "/power"), map[string]string{"action": "stop"}, http.StatusAccepted},
		{"kill", w.ownerSession, http.MethodPost, w.clientPath(srv, "/power"), map[string]string{"action": "kill"}, http.StatusAccepted},
		{"suspend", w.admin, http.MethodPost, w.adminPath(srv, "/suspension"), map[string]any{"suspended": true}, http.StatusOK},
		{"unsuspend", w.admin, http.MethodPost, w.adminPath(srv, "/suspension"), map[string]any{"suspended": false}, http.StatusOK},
		{"delete", w.admin, http.MethodDelete, w.adminPath(srv, "?force=false"), nil, http.StatusAccepted},
	}
	for _, s := range steps {
		w.exec("UPDATE servers.servers SET provisioning = 'ready', install_state = 'succeeded' WHERE id = $1", srv)
		if s.name == "suspend" {
			// A suspension stops a running server (its stop command).
			w.exec("UPDATE servers.servers SET runtime_state = 'running' WHERE id = $1", srv)
		}
		okStatus(t, s.name, w.do(s.cookie, s.method, s.path, s.body), s.status)
		if v := reg.Guard.Violations(); len(v) != 0 {
			t.Fatalf("%s sent inside a transaction: %q", s.name, v)
		}
		if n := deliverAll(t, w.p, reg); n == 0 && s.name != "unsuspend" {
			t.Fatalf("%s: no command reached the registry", s.name)
		}
		if v := reg.Guard.Violations(); len(v) != 0 {
			t.Fatalf("delivery after %s inside a transaction: %q", s.name, v)
		}
		settleAll(t, w.p, w.d)
	}
}

// Parity D2-06 (FT-R2; SPEC-0011 D11): the transfer engine's commands
// (prepare, out, commit) are outbox rows as well; Advance and the delivery
// job never send inside a transaction.
func TestTransferCommandsAreNeverSentInsideATransaction(t *testing.T) {
	t.Parallel()
	reg, arm := guardedPanel(t)
	w := newTWWith(t, paneltest.Options{Registry: reg})
	arm(w.p)
	id := w.mustStart()
	if n := deliverAll(t, w.p, reg); n == 0 {
		t.Fatal("prepare: no command reached the registry")
	}
	w.advance(id)
	w.toVerified(id)
	deliverAll(t, w.p, reg)
	w.advance(id)
	if n := deliverAll(t, w.p, reg); n == 0 {
		t.Fatal("commit: no command reached the registry")
	}
	if v := reg.Guard.Violations(); len(v) != 0 {
		t.Fatalf("transfer commands sent inside a transaction: %q", v)
	}
}
