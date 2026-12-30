package servers_test

import (
	"context"
	"net/http"
	"testing"

	"github.com/jackc/pgx/v5"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/servers"
	"github.com/halvo/halvo/internal/shared/secret"
)

// change sends new limits of the server.
func (w *tw) change(serverID string, to size) paneltest.Response {
	w.t.Helper()
	body := to.body()
	body["expected_generation"], body["jvm"], body["confirm_unlimited_cpu_contention"] = configGeneration(w.t, w.p, serverID), nil, false
	return w.p.Do(paneltest.Request{Method: http.MethodPatch, Path: "/api/application/servers/" + serverID + "/resources", Cookie: w.admin, Body: body})
}

// accepted sends new limits that the node accepts and does not answer yet.
func (w *tw) accepted(d *paneltest.Daemon, serverID string, to size) string {
	w.t.Helper()
	res := w.change(serverID, to)
	wantStatus(w.t, "update", res, http.StatusAccepted, "")
	w.accept(d, commandID(w.t, res))
	return commandID(w.t, res)
}

func (w *tw) wantUpdate(what, cmd, want string) {
	w.t.Helper()
	if got := w.str(`SELECT concat_ws(' ', state, error_code) FROM servers.resource_updates WHERE command_id = $1`, cmd); got != want {
		w.t.Errorf("%s: update %q, want %q", what, got, want)
	}
}

func (w *tw) wantLimits(what, serverID string, want size) {
	w.t.Helper()
	var got size
	if err := w.p.Pool.QueryRow(context.Background(), `SELECT memory_mib, cpu_percent, disk_mib, coalesce(dedicated_cores, 0) FROM servers.servers WHERE id = $1`, serverID).
		Scan(&got.memory, &got.cpu, &got.disk, &got.cores); err != nil {
		w.t.Fatal(err)
	}
	if got != want {
		w.t.Errorf("%s: the server has %v, want %v", what, got, want)
	}
}

// wantTaken checks what servers take on the target: memory and disk of all of
// them, and the cores of one (coreRows).
func (w *tw) wantTaken(what string, memory, disk int, serverID, cores string) {
	w.t.Helper()
	if m, d := w.used(w.dst.NodeID); m != memory || d != disk {
		w.t.Errorf("%s: %d MiB of memory and %d MiB of disk are taken, want %d and %d", what, m, d, memory, disk)
	}
	if got := w.coreRows(w.dst.NodeID, serverID); got != cores {
		w.t.Errorf("%s: cores %q, want %q", what, got, cores)
	}
}

// decommissionSource decommissions the source, which has not been seen for a
// while. The target stays online.
func (w *tw) decommissionSource() decommissionResult {
	w.t.Helper()
	lose(w.p)
	res := mustDecommission(w.t, w.p, w.p.SudoLogin(w.root), w.src.NodeID, "source")
	w.exec(`UPDATE infra.nodes SET last_seen_at = $2 WHERE id = $1`, w.dst.NodeID, w.p.Clock.Now())
	return res
}

// moveAway moves the world's server to the target. The source does not answer
// the cleanup.
func (w *tw) moveAway() string {
	w.t.Helper()
	id := w.mustStart()
	w.toVerified(id)
	w.advance(id)
	w.result(w.dst, w.cmd(id, "commit_command_id"), "", nil)
	w.advance(id)
	w.wantState("moved", id, servers.TransferCommitted)
	return id
}

// The node never answered an update, the server has moved to another node, and
// the old one is decommissioned: the update is lost, the server can be changed
// again, and what only the update had reserved is free. It does not matter how
// far the update came, or whether the old node still confirmed that it has
// removed the server's files.
//
// Task: TASK-0737 AC-01
func TestDecommissionEndsTheOpenUpdateOfAMovedServer(t *testing.T) {
	t.Parallel()
	present, open := size{512, 100, 1024, 1}, size{1024, 300, 2048, 3}
	for state, update := range map[string]func(w *tw) string{
		"not delivered": func(w *tw) string {
			res := w.change(w.srv, open)
			wantStatus(w.t, "update", res, http.StatusAccepted, "")
			return commandID(w.t, res)
		},
		"accepted":  func(w *tw) string { return w.accepted(w.src, w.srv, open) },
		"uncertain": func(w *tw) string { return w.resize(w.srv, open) },
	} {
		for _, cleaned := range []bool{true, false} {
			name := state + "/source did not clean up"
			if cleaned {
				name = state + "/source cleaned up"
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				w := openUpdateWorld(t)
				w.srv = w.placed(w.src.NodeID, present)
				cmd := update(w)
				id := w.moveAway()
				if cleaned {
					w.result(w.src, w.cleanupCmd(id, w.src.NodeID), "", nil)
					w.advance(id)
					w.wantState("cleaned", id, servers.TransferDone)
				}
				w.wantTaken("before", open.memory, open.disk, w.srv, "0 1+ 2+")
				wantStatus(t, "change before", w.change(w.srv, present), http.StatusConflict, "server_busy")

				w.decommissionSource()
				w.wantUpdate("after", cmd, "failed command_lost")
				if got := w.str(`SELECT concat_ws(' ', status, error_code) FROM servers.commands WHERE id = $1`, cmd); got != "failed command_lost" {
					t.Errorf("the command is %q", got)
				}
				w.wantLimits("after", w.srv, present)
				w.wantTaken("after", present.memory, present.disk, w.srv, "0")

				next := size{512, 200, 1024, 2}
				w.mustAs(w.dst, outcome(w.accepted(w.dst, w.srv, next), "", nil))
				w.wantLimits("changed again", w.srv, next)
				// The rest of the target: 3072 MiB, 9216 MiB and three cores in all.
				wantStatus(t, "new server", w.create(w.dst.NodeID, size{2560, 100, 8192, 1}), http.StatusCreated, "")
			})
		}
	}
}

// Every other open update is left alone: a server that is still on the node goes
// with its update, one of another node keeps its own, and so does a server whose
// transfer is not finished. Once that one has moved, a repeated decommission
// ends its update.
//
// Task: TASK-0737 AC-02
func TestDecommissionLeavesOtherOpenUpdates(t *testing.T) {
	t.Parallel()
	w := openUpdateWorld(t)
	stays := w.srv
	other := w.placed(w.dst.NodeID, size{512, 50, 1024, 0})
	w.srv = w.placed(w.src.NodeID, size{512, 100, 1024, 1})
	onNode, onOther := w.resize(stays, size{1024, 50, 1024, 0}), w.accepted(w.dst, other, size{1024, 50, 1024, 0})
	cmd := w.resize(w.srv, size{1024, 300, 2048, 3})
	id := w.mustStart()
	w.toVerified(id)
	w.advance(id)
	w.wantState("on its way", id, servers.TransferCommitting)

	if res := w.decommissionSource(); res.ServersPurged != 1 {
		t.Errorf("%d servers purged, want 1", res.ServersPurged)
	}
	if n := w.n(`SELECT (SELECT count(*) FROM servers.servers WHERE id = $1) + (SELECT count(*) FROM servers.resource_updates WHERE command_id = $2)`, stays, onNode); n != 0 {
		t.Error("the server of the node or its update is still there")
	}
	w.wantUpdate("another node", onOther, "pending")
	w.wantUpdate("transfer not finished", cmd, "uncertain")
	w.wantState("not finished", id, servers.TransferCommitting)
	w.wantTaken("transfer not finished", 2048, 3072, w.srv, "0 1+ 2+")

	w.result(w.dst, w.cmd(id, "commit_command_id"), "", nil)
	w.advance(id)
	w.wantState("finished", id, servers.TransferDone)
	w.wantUpdate("finished", cmd, "uncertain")
	w.decommissionSource()
	w.wantUpdate("repeated", cmd, "failed command_lost")
	w.wantUpdate("repeated, another node", onOther, "pending")
	w.wantTaken("repeated", 1536, 2048, w.srv, "0")
}

// A daemon that comes back is refused. After it is enrolled again, its answer to
// the update changes nothing at the server, which has an update of its new node
// by then, and the node works like any other.
//
// Task: TASK-0737 AC-03
func TestDecommissionedNodeInServiceAgain(t *testing.T) {
	t.Parallel()
	status := func(cmd, code string) *daemonv1.CommandStatus {
		return &daemonv1.CommandStatus{CommandId: cmd, Result: outcome(cmd, code, nil).GetCommandResult()}
	}
	for name, c := range map[string]struct {
		answer func(w *tw, d *paneltest.Daemon, cmd string) error
		update string
	}{
		"succeeded": {func(_ *tw, d *paneltest.Daemon, cmd string) error {
			_, err := d.Hello(nil, []*daemonv1.CommandStatus{status(cmd, "")})
			return err
		}, "applied"},
		"failed": {func(_ *tw, d *paneltest.Daemon, cmd string) error {
			_, err := d.Hello(nil, []*daemonv1.CommandStatus{status(cmd, "internal")})
			return err
		}, "failed internal"},
		"still open, then succeeded": {func(w *tw, d *paneltest.Daemon, cmd string) error {
			if _, err := d.Hello(nil, []*daemonv1.CommandStatus{{CommandId: cmd, Open: true}}); err != nil {
				return err
			}
			return w.as(d, outcome(cmd, "", nil))
		}, "applied"},
		"forgotten": {func(_ *tw, d *paneltest.Daemon, _ string) error {
			_, err := d.Hello(nil, nil)
			return err
		}, "failed command_lost"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := openUpdateWorld(t)
			present := size{512, 100, 1024, 1}
			w.srv = w.placed(w.src.NodeID, present)
			cmd := w.resize(w.srv, size{1024, 300, 2048, 3})
			w.moveAway()
			w.decommissionSource()
			next := size{768, 200, 1024, 2}
			nextCmd := w.accepted(w.dst, w.srv, next)

			if err := w.as(w.src, outcome(cmd, "", nil)); err == nil {
				t.Error("the answer of the decommissioned node was accepted")
			}
			res := w.p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/application/nodes/" + w.src.NodeID + "/enrollment-token", Cookie: w.p.SudoLogin(w.root)})
			wantStatus(t, "token", res, http.StatusCreated, "")
			var enr struct {
				Token string `json:"token"`
			}
			res.JSON(t, &enr)
			d, _, err := w.p.EnrollWith(secret.New(enr.Token))
			if err != nil {
				t.Fatal(err)
			}
			d.SPKI, d.SystemInfo = pinB, w.src.SystemInfo
			if err := c.answer(w, d, cmd); err != nil {
				t.Fatal(err)
			}

			w.wantUpdate("answered", cmd, c.update)
			w.wantUpdate("answered, new node", nextCmd, "pending")
			w.wantLimits("answered", w.srv, present)
			w.wantTaken("answered", next.memory, next.disk, w.srv, "0 1+")
			if got := w.coreRows(d.NodeID, w.srv); got != "" {
				t.Errorf("the server has cores %q on the node it left", got)
			}
			w.mustAs(w.dst, outcome(nextCmd, "", nil))
			w.wantLimits("new node answered", w.srv, next)
			w.wantTaken("new node answered", next.memory, next.disk, w.srv, "0 1")

			// All cores that the node has for servers, and an update.
			srv := w.placed(d.NodeID, size{512, 1500, 1024, 15})
			more := size{1024, 1400, 1024, 14}
			w.mustAs(d, outcome(w.accepted(d, srv, more), "", nil))
			w.wantLimits("on the node", srv, more)
		})
	}
}

// The decommission writes a server of another node, too. It locks it in ID order
// with the servers of the node, like an egg update does.
//
// Task: TASK-0737 AC-01
func TestDecommissionVersusMovedServerLockOrder(t *testing.T) {
	t.Parallel()
	w := openUpdateWorld(t)
	cmd := w.resize(w.srv, size{1024, 50, 1024, 0})
	id := w.moveAway()
	w.result(w.src, w.cleanupCmd(id, w.src.NodeID), "", nil)
	w.advance(id)
	w.wantState("cleaned", id, servers.TransferDone)
	if lost := w.placed(w.src.NodeID, size{512, 50, 1024, 0}); lost <= w.srv {
		t.Fatalf("server IDs are not in the order of their creation: %s, %s", w.srv, lost)
	}
	lose(w.p)
	s, ready, release := pausedService(t, w.p, "SELECT command_id FROM servers.resource_updates")
	errDecommission, errEgg := raceNodeLock(t, w.p, ready, release,
		func() error {
			_, err := s.DecommissionNode(context.Background(), authz.Subject{UserID: w.root.ID, RootAdmin: true}, w.src.NodeID, "source", true)
			return err
		},
		func() error { return updateServersEgg(w.p, w.root) })
	wantNoError(t, map[string]error{"decommission": errDecommission, "egg update": errEgg})
	w.wantUpdate("after", cmd, "failed command_lost")
}

// The decommission frees cores of the node to which the server has moved, so it
// waits for that node's row before it locks a server: a transaction of that node
// holds the row when it comes to its servers and cores.
//
// Task: TASK-0737 AC-01
func TestDecommissionWaitsForTheNodeOfAMovedServer(t *testing.T) {
	t.Parallel()
	w := openUpdateWorld(t)
	w.srv = w.placed(w.src.NodeID, size{512, 100, 1024, 1})
	cmd := w.resize(w.srv, size{512, 300, 1024, 3})
	id := w.moveAway()
	w.result(w.src, w.cleanupCmd(id, w.src.NodeID), "", nil)
	w.advance(id)
	w.wantState("cleaned", id, servers.TransferDone)
	lose(w.p)
	var decommissioned <-chan error
	if err := db.InTx(t.Context(), w.p.Pool, func(tx pgx.Tx) error {
		if err := w.p.App.Infra.LockNode(t.Context(), tx, w.dst.NodeID); err != nil {
			return err
		}
		decommissioned = untilBlocked(t, w.p, 1, func() error {
			_, err := w.p.App.Servers.DecommissionNode(context.Background(), authz.Subject{UserID: w.root.ID, RootAdmin: true}, w.src.NodeID, "source", true)
			return err
		})
		select {
		case err := <-decommissioned:
			t.Fatalf("the decommission did not wait for the node: %v", err)
		default:
		}
		_, err := tx.Exec(t.Context(), `SELECT id FROM servers.servers WHERE id = $1 FOR UPDATE NOWAIT`, w.srv)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := paneltest.Outcome(t, decommissioned); err != nil {
		t.Fatal(err)
	}
	w.wantUpdate("after", cmd, "failed command_lost")
	if got := w.coreRows(w.dst.NodeID, w.srv); got != "0" {
		t.Errorf("cores %q, want the one of the server", got)
	}
}
