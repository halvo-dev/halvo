package servers_test

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/servers"
)

// Tasks: TASK-0730, TASK-0737. A server whose resource update never got an
// answer can have cores on several nodes, and one transaction can reach several
// such servers. The core rows are locked by node ID, then core index, all of them
// before the first change (internal/panel/doc.go).

const (
	insertCore  = "-- name: InsertCore "
	commitCores = "SET transfer_id=$3, transfer_role='source'"
)

// threeNodes is a world with a third node. The ID of the target is lower than
// that of the third node, and all three have room for every server of a test.
func threeNodes(t *testing.T) (w *tw, third *paneltest.Daemon) {
	t.Helper()
	w = newTW(t)
	third = w.p.EnrollNode("third")
	third.SPKI = pinA
	if third.NodeID < w.dst.NodeID {
		third, w.dst = w.dst, third
	}
	for _, d := range []*paneltest.Daemon{w.src, w.dst, third} {
		d.SystemInfo = system(65536, 16, 1)
		d.MustHello(t)
		w.allocs(d.NodeID, "31000", "31001", "31002", "31003", "31004", "31005")
	}
	return w, third
}

// bring moves a server from one node to another. Every command of the transfer
// is answered.
func (w *tw) bring(serverID string, from, to *paneltest.Daemon) {
	w.t.Helper()
	srv, src, dst := w.srv, w.src, w.dst
	defer func() { w.srv, w.src, w.dst = srv, src, dst }()
	w.srv, w.src, w.dst = serverID, from, to
	id := w.moveAway()
	w.result(from, w.cleanupCmd(id, from.NodeID), "", nil)
	w.advance(id)
	w.wantState("moved", id, servers.TransferDone)
}

// updatesLeftBehind are open updates of two servers from one core to two. The
// servers have left the source since, the one with the earlier update for the
// node first, the other one for the node second. On the same node the earlier
// one has the higher cores.
func (w *tw) updatesLeftBehind(first, second *paneltest.Daemon) {
	w.t.Helper()
	one, two := w.placed(w.src.NodeID, size{512, 100, 1024, 1}), w.placed(w.src.NodeID, size{512, 100, 1024, 1})
	c1, c2 := w.resize(one, size{512, 200, 1024, 2}), w.resize(two, size{512, 200, 1024, 2})
	if one >= two || c1 >= c2 {
		w.t.Fatalf("the IDs are not in the order of their creation: %s, %s and %s, %s", one, two, c1, c2)
	}
	w.bring(two, w.src, second)
	w.bring(one, w.src, first)
}

// emptySource takes the world's server from the source, which can then be
// deleted.
func (w *tw) emptySource(to *paneltest.Daemon) {
	w.t.Helper()
	w.exec(`UPDATE servers.servers SET node_id = $2, primary_allocation_id = NULL WHERE node_id = $1`, w.src.NodeID, to.NodeID)
	w.exec(`UPDATE infra.allocations SET server_id = NULL WHERE node_id = $1`, w.src.NodeID)
}

func (w *tw) rootSubject() authz.Subject { return authz.Subject{UserID: w.root.ID, RootAdmin: true} }

func (w *tw) deleteSource() error {
	return w.p.App.Servers.DeleteNode(context.Background(), w.rootSubject(), w.src.NodeID)
}

// Whoever waits for the first of its core rows holds none of the others, so two
// of them cannot wait for each other.
//
// Tasks: TASK-0730 AC-02, TASK-0737 AC-01
func TestCoreRowsLockOrder(t *testing.T) {
	t.Parallel()
	commit := func(w *tw, from, to *paneltest.Daemon) func() error {
		w.src, w.dst = from, to
		w.srv = w.placed(from.NodeID, size{512, 100, 1024, 1})
		id := w.mustStart()
		w.toVerified(id)
		return func() error { return w.p.App.Servers.Advance(context.Background(), id) }
	}
	hello := func(w *tw) func() error {
		return func() error { _, err := w.src.Hello(nil, nil); return err }
	}
	decommission := func(w *tw) func() error {
		lose(w.p)
		return func() error {
			_, err := w.p.App.Servers.DecommissionNode(context.Background(), w.rootSubject(), w.src.NodeID, "source", true)
			return err
		}
	}
	for name, prepare := range map[string]func(w *tw, low, high *paneltest.Daemon) func() error{
		"commit to a higher node": func(w *tw, low, high *paneltest.Daemon) func() error { return commit(w, low, high) },
		"commit to a lower node":  func(w *tw, low, high *paneltest.Daemon) func() error { return commit(w, high, low) },
		"Hello, two nodes": func(w *tw, low, high *paneltest.Daemon) func() error {
			w.updatesLeftBehind(high, low)
			return hello(w)
		},
		"Hello, one node": func(w *tw, low, _ *paneltest.Daemon) func() error {
			w.updatesLeftBehind(low, low)
			return hello(w)
		},
		"decommission, two nodes": func(w *tw, low, high *paneltest.Daemon) func() error {
			w.updatesLeftBehind(high, low)
			return decommission(w)
		},
		"decommission, one node": func(w *tw, low, _ *paneltest.Daemon) func() error {
			w.updatesLeftBehind(low, low)
			return decommission(w)
		},
		"node deletion": func(w *tw, low, high *paneltest.Daemon) func() error {
			w.updatesLeftBehind(high, low)
			w.emptySource(high)
			lose(w.p)
			// Locks the pending cores alone.
			w.exec(`DELETE FROM servers.dedicated_cores WHERE pending_command_id IS NULL`)
			return w.deleteSource
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w, high := threeNodes(t)
			run := prepare(w, w.dst, high)
			var done <-chan error
			if err := db.InTx(t.Context(), w.p.Pool, func(tx pgx.Tx) error {
				if _, err := tx.Exec(t.Context(), `SELECT 1 FROM servers.dedicated_cores ORDER BY node_id, core_index LIMIT 1 FOR UPDATE`); err != nil {
					return err
				}
				done = untilBlocked(t, w.p, 1, run)
				select {
				case err := <-done:
					t.Fatalf("it did not wait for the first core: %v", err)
				default:
				}
				_, err := tx.Exec(t.Context(), `SELECT 1 FROM servers.dedicated_cores ORDER BY node_id, core_index FOR UPDATE NOWAIT`)
				return err
			}); err != nil {
				t.Errorf("it holds another core while it waits for the first one: %v", err)
			}
			if err := paneltest.Outcome(t, done); err != nil {
				t.Error(err)
			}
			if n := w.n(`SELECT count(*) FROM servers.dedicated_cores WHERE pending_command_id IS NOT NULL`); n != 0 {
				t.Errorf("%d cores are still reserved for an update", n)
			}
		})
	}
}

// A step of a transfer needs only the cores of its server. Those of the others
// on its nodes do not hold it back.
//
// Task: TASK-0730 AC-02
func TestTransferStepLeavesOtherCoresAlone(t *testing.T) {
	t.Parallel()
	w, _ := threeNodes(t)
	one := size{512, 100, 1024, 1}
	w.placed(w.src.NodeID, one)
	w.placed(w.dst.NodeID, one)
	w.srv = w.placed(w.src.NodeID, one)
	id := w.mustStart()
	w.toVerified(id)
	if err := db.InTx(t.Context(), w.p.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(t.Context(), `SELECT 1 FROM servers.dedicated_cores WHERE server_id <> $1 FOR UPDATE`, w.srv); err != nil {
			return err
		}
		done := untilBlocked(t, w.p, 1, func() error { return w.p.App.Servers.Advance(context.Background(), id) })
		select {
		case err := <-done:
			return err
		default:
			t.Error("the commit waits for the cores of another server")
			return nil
		}
	}); err != nil {
		t.Fatal(err)
	}
}

// The start of a transfer reserves cores for an open update, and they name its
// command. Whoever ends the update at that moment holds the command and waits for
// the server. The server may have left the node of the update.
//
// Task: TASK-0730 AC-03
func TestTransferStartVersusEndOfAnUpdateLockOrder(t *testing.T) {
	t.Parallel()
	target := servers.AllocationSelection{Auto: &servers.AutoSelection{}}
	starts := map[string]func(w *tw, s *servers.Service, to string) error{
		"start": func(w *tw, s *servers.Service, to string) error {
			_, err := s.StartTransfer(context.Background(), w.rootSubject(), w.srv, servers.TransferInput{TargetNodeID: to, Allocations: target}, nil,
				func(servers.Transfer) ([]byte, error) { return []byte("{}"), nil })
			return err
		},
		"batch": func(w *tw, s *servers.Service, to string) error {
			_, err := s.CreateBatch(context.Background(), w.rootSubject(), servers.BatchInput{ServerIDs: []string{w.srv}, TargetNodeID: to}, nil,
				func(servers.Batch) ([]byte, error) { return []byte("{}"), nil })
			return err
		},
	}
	present, open := size{512, 100, 1024, 1}, size{512, 300, 1024, 3}
	for name, c := range map[string]struct {
		prepare func(w *tw) (cmd string, end func() error)
		update  string // after it
		cores   string // on the target
	}{
		"answer of a node that the server has left": {func(w *tw) (string, func() error) {
			cmd := w.resize(w.srv, open)
			w.bring(w.srv, w.src, w.dst)
			return cmd, func() error { return w.as(w.src, outcome(cmd, "", nil)) }
		}, "applied", "0 1 2"},
		"deletion of a node that the server has left": {func(w *tw) (string, func() error) {
			cmd := w.resize(w.srv, open)
			w.bring(w.srv, w.src, w.dst)
			w.exec(`UPDATE servers.servers SET last_command_id = NULL, install_command_id = NULL WHERE id = $1`, w.srv)
			w.emptySource(w.dst)
			return cmd, func() error {
				w.exec(`UPDATE infra.nodes SET last_seen_at = last_seen_at - interval '1 hour' WHERE id = $1`, w.src.NodeID)
				return w.deleteSource()
			}
		}, "", "0"},
		"expiry on the source": {func(w *tw) (string, func() error) {
			res := w.change(w.srv, open)
			w.p.Clock.Advance(servers.UpdateExpiry + time.Second)
			w.exec(`UPDATE infra.nodes SET last_seen_at = $1`, w.p.Clock.Now())
			return commandID(w.t, res), func() error { return w.p.App.Servers.Sweep(context.Background()) }
		}, "failed command_expired", "0"},
	} {
		for kind, start := range starts {
			t.Run(kind+"/"+name, func(t *testing.T) {
				t.Parallel()
				w, third := threeNodes(t)
				w.srv = w.placed(w.src.NodeID, present)
				cmd, end := c.prepare(w)
				s, ready, release := pausedService(t, w.p, insertCore)
				errStart, errEnd := raceNodeLock(t, w.p, ready, release, func() error { return start(w, s, third.NodeID) }, end)
				wantNoError(t, map[string]error{"start": errStart, "end of the update": errEnd})
				if got := w.str(`SELECT max(concat_ws(' ', state, error_code)) FROM servers.resource_updates WHERE command_id = $1`, cmd); got != c.update {
					t.Errorf("update %q, want %q", got, c.update)
				}
				w.advance(w.str(`SELECT id FROM servers.transfers WHERE server_id = $1 AND target_node_id = $2`, w.srv, third.NodeID))
				if got := w.coreRows(third.NodeID, w.srv); got != c.cores {
					t.Errorf("cores on the target %q, want %q", got, c.cores)
				}
			})
		}
	}
}

// The node of an open update is deleted while the server, which has left it,
// is committed to the next node: both change the cores of the server.
//
// Task: TASK-0730 AC-02
func TestNodeDeletionVersusTransferCommitLockOrder(t *testing.T) {
	t.Parallel()
	w, third := threeNodes(t)
	w.srv = w.placed(w.src.NodeID, size{512, 100, 1024, 1})
	w.resize(w.srv, size{512, 300, 1024, 3})
	w.bring(w.srv, w.src, w.dst)
	left := w.src
	w.src, w.dst = w.dst, third
	id := w.mustStart()
	w.toVerified(id)
	w.src, w.dst = left, w.src
	// The server names no command of that node any more.
	w.exec(`UPDATE servers.servers SET last_command_id = NULL, install_command_id = NULL WHERE id = $1`, w.srv)
	w.emptySource(third)
	w.exec(`UPDATE infra.nodes SET last_seen_at = last_seen_at - interval '1 hour' WHERE id = $1`, left.NodeID)
	s, ready, release := pausedService(t, w.p, commitCores)
	errCommit, errDelete := raceNodeLock(t, w.p, ready, release,
		func() error { return s.Advance(context.Background(), id) }, w.deleteSource)
	wantNoError(t, map[string]error{"commit": errCommit, "node deletion": errDelete})
	if got := w.coreRows(third.NodeID, w.srv); got != "0" {
		t.Errorf("cores on the new node %q, want the one of the server", got)
	}
}

// A node returns and no longer knows the updates of two servers that have left
// it, while another server is committed from the one new node to the other.
//
// Task: TASK-0730 AC-02
func TestHelloVersusTransferCommitLockOrder(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"to the higher node", "to the lower node"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w, third := threeNodes(t)
			w.updatesLeftBehind(w.dst, third)
			returns := w.src
			w.src, w.dst = w.dst, third
			if name == "to the lower node" {
				w.src, w.dst = w.dst, w.src
			}
			w.srv = w.placed(w.src.NodeID, size{512, 100, 1024, 1})
			id := w.mustStart()
			w.toVerified(id)
			s, ready, release := pausedService(t, w.p, commitCores)
			errCommit, errHello := raceNodeLock(t, w.p, ready, release,
				func() error { return s.Advance(context.Background(), id) },
				func() error { _, err := returns.Hello(nil, nil); return err })
			wantNoError(t, map[string]error{"commit": errCommit, "Hello": errHello})
		})
	}
}
