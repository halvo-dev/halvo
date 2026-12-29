package servers_test

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/infra"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/panel/servers"
	"github.com/halvo/halvo/internal/shared/ids"
)

// Task: TASK-0641. The deletion of a mount and the deletion of a node reach
// servers and transfers of other nodes. The servers come first, in ID order,
// and the transfers after them (internal/panel/doc.go).

const (
	lockMounted  = "ORDER BY s.id FOR UPDATE OF s"
	movePhase    = "UPDATE servers.transfers SET state=$2"
	insertsEvent = "-- name: InsertEvent "
)

// pausedMounts is the panel's servers service whose mount transactions are held
// back at their first query that contains part until release closes. The mount
// transactions run on the pool of the infra service.
func pausedMounts(t *testing.T, p *paneltest.Panel, part string) (s *servers.Service, ready <-chan struct{}, release chan<- struct{}) {
	t.Helper()
	at, open := make(chan struct{}), make(chan struct{})
	var seen atomic.Int64
	pool := p.TracedPool(func(sql string) {
		if strings.Contains(sql, part) && seen.Add(1) == 1 {
			close(at)
			<-open
		}
	})
	inf, err := infra.NewService(pool, p.Clock, p.Logs.Logger(), infra.Config{PanelURL: &url.URL{Scheme: "https", Host: "panel.example.test"}})
	if err != nil {
		t.Fatal(err)
	}
	deps := p.App.Servers.Deps
	deps.Infra = inf
	if s, err = servers.NewService(deps); err != nil {
		t.Fatal(err)
	}
	return s, at, open
}

// mounted is a mount that is enabled on the world's server.
func (w *tw) mounted() string {
	w.t.Helper()
	id := ids.New(ids.Mount)
	w.exec(`INSERT INTO infra.mounts (id, name, description, source_path, target_path, read_only, user_mountable, created_at)
 VALUES ($1, 'shared', '', '/srv/halvo/mounts/shared', '/mnt/shared', true, false, now())`, id)
	w.exec(`INSERT INTO servers.server_mounts (server_id, mount_id, enabled_by, created_at) VALUES ($1, $2, 'admin', now())`, w.srv, id)
	return id
}

func (w *tw) mounts(id string) int {
	w.t.Helper()
	return w.n("SELECT count(*) FROM infra.mounts WHERE id = $1", id)
}

// untilBlocked starts fn and waits until it is done or n sessions of the
// panel's database wait for a lock.
func untilBlocked(t *testing.T, p *paneltest.Panel, n int, fn func() error) <-chan error {
	t.Helper()
	out, done := make(chan error, 1), make(chan struct{})
	go func() { out <- fn(); close(done) }()
	paneltest.Eventually(t, 10*time.Second, "the end or a lock wait", func() bool {
		select {
		case <-done:
			return true
		default:
		}
		var waiting int
		if err := p.Pool.QueryRow(context.Background(),
			"SELECT count(*) FROM pg_stat_activity WHERE datname = current_database() AND wait_event_type = 'Lock'").Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		return waiting >= n
	})
	return out
}

// wantNoError fails the test for every error; a deadlock is named as such.
func wantNoError(t *testing.T, outcomes map[string]error) {
	t.Helper()
	for what, err := range outcomes {
		var pe *pgconn.PgError
		if errors.As(err, &pe) && pe.Code == "40P01" {
			t.Errorf("%s: deadlock detected (%s): %s", what, pe.Where, pe.Detail)
		} else if err != nil {
			t.Errorf("%s: %v", what, err)
		}
	}
}

// The deletion of a mount waits while a transfer of the mount's server is being
// committed, and the next step of the transfer follows at once. A transfer that
// has left the conflict state meanwhile must not stay locked by the deletion,
// which still needs the server: a step holds the server first.
// Task: TASK-0641 AC-01
func TestMountDeletionVersusTransferLockOrder(t *testing.T) {
	t.Parallel()
	w := newTW(t)
	mount, id := w.mounted(), w.mustStart()
	w.toVerified(id)
	w.advance(id)
	w.wantState("commit", id, servers.TransferCommitting)
	w.result(w.dst, w.cmd(id, "commit_command_id"), "", nil)
	stepper, stepReady, stepRelease := pausedService(t, w.p, movePhase)
	mounts, mountReady, mountRelease := pausedMounts(t, w.p, lockMounted)
	step, deletion, next := make(chan error, 1), make(chan error, 1), make(chan struct{})
	go func() { step <- stepper.Advance(context.Background(), id) }()
	paneltest.Wait(t, stepReady)
	go func() {
		deletion <- mounts.DeleteMount(context.Background(), authz.Subject{UserID: w.root.ID, RootAdmin: true}, mount)
	}()
	w.p.WaitReadyOrBlocked(t, mountReady)
	close(stepRelease)
	errStep := paneltest.Outcome(t, step)
	paneltest.Wait(t, mountReady)
	w.wantState("after the commit", id, servers.TransferCommitted)
	second := make(chan error, 1)
	go func() { second <- w.p.App.Servers.Advance(context.Background(), id); close(next) }()
	w.p.WaitReadyOrBlocked(t, next)
	close(mountRelease)
	wantNoError(t, map[string]error{"commit": errStep, "mount deletion": paneltest.Outcome(t, deletion), "next step": paneltest.Outcome(t, second)})
	if n := w.mounts(mount); n != 0 {
		t.Error("the mount is still there")
	}
}

// The state of the transfers is read under the locks of the servers. A transfer
// that starts first is seen, also when the deletion has begun before the start
// is committed; one that starts later finds the mount gone.
// Task: TASK-0641 AC-01
func TestMountDeletionVersusTransferStart(t *testing.T) {
	t.Parallel()
	start := func(w *tw, s *servers.Service) error {
		_, err := s.StartTransfer(context.Background(), authz.Subject{UserID: w.root.ID, RootAdmin: true}, w.srv,
			servers.TransferInput{TargetNodeID: w.dst.NodeID, Allocations: servers.AllocationSelection{Auto: &servers.AutoSelection{}}}, nil,
			func(servers.Transfer) ([]byte, error) { return []byte("{}"), nil })
		return err
	}
	remove := func(w *tw, s *servers.Service, mount string) error {
		return s.DeleteMount(context.Background(), authz.Subject{UserID: w.root.ID, RootAdmin: true}, mount)
	}
	t.Run("the start is first", func(t *testing.T) {
		t.Parallel()
		w := newTW(t)
		mount := w.mounted()
		s, ready, release := pausedService(t, w.p, insertsEvent)
		errStart, errDelete := raceNodeLock(t, w.p, ready, release,
			func() error { return start(w, s) },
			func() error { return remove(w, w.p.App.Servers, mount) })
		if errStart != nil || problem.CodeOf(errDelete) != apierrors.ServerTransferring {
			t.Errorf("start: %v, mount deletion: %v, want %s", errStart, errDelete, apierrors.ServerTransferring)
		}
		if n := w.mounts(mount); n != 1 {
			t.Error("the mount of a transferring server is gone")
		}
	})
	t.Run("the deletion is first", func(t *testing.T) {
		t.Parallel()
		w := newTW(t)
		mount := w.mounted()
		s, ready, release := pausedMounts(t, w.p, "-- name: BumpNodeGeneration ")
		errDelete, errStart := raceNodeLock(t, w.p, ready, release,
			func() error { return remove(w, s, mount) },
			func() error { return start(w, w.p.App.Servers) })
		wantNoError(t, map[string]error{"mount deletion": errDelete, "start": errStart})
		if n := w.mounts(mount); n != 0 {
			t.Error("the mount is still there")
		}
	})
}

// moved makes the world's servers, one more included, servers of the target
// that still name commands of the source, and lets the source go offline. It
// returns them in ID order. The row of the first one is behind the other one's,
// so a statement without an order reaches it last.
func (w *tw) moved() []string {
	w.t.Helper()
	srvs := []string{w.srv, w.server(w.src.NodeID, w.allocID(w.src.NodeID, 25566))}
	slices.Sort(srvs)
	for _, id := range []string{srvs[1], srvs[0]} {
		w.exec("UPDATE servers.servers SET node_id = $2, primary_allocation_id = NULL WHERE id = $1", id, w.dst.NodeID)
	}
	w.exec("UPDATE infra.allocations SET server_id = NULL WHERE node_id = $1", w.src.NodeID)
	if n := w.n("SELECT count(*) FROM servers.servers s JOIN servers.commands c ON c.id = s.last_command_id WHERE c.node_id = $1", w.src.NodeID); n != 2 {
		w.t.Fatalf("%d servers name a command of the source, want 2", n)
	}
	lose(w.p)
	return srvs
}

// The deletion of a node clears the commands that servers on other nodes still
// name. An egg update locks the same servers in ID order. Both wait for the
// first server here; the egg update gets it first.
// Task: TASK-0641 AC-01
func TestNodeDeletionVersusEggUpdateLockOrder(t *testing.T) {
	t.Parallel()
	w := newTW(t)
	srvs := w.moved()
	tx, err := w.p.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if _, err := tx.Exec(t.Context(), "SELECT id FROM servers.servers WHERE id = $1 FOR UPDATE", srvs[0]); err != nil {
		t.Fatal(err)
	}
	update := untilBlocked(t, w.p, 1, func() error { return updateServersEgg(w.p, w.root) })
	deletion := untilBlocked(t, w.p, 2, func() error {
		return w.p.App.Servers.DeleteNode(context.Background(), authz.Subject{UserID: w.root.ID, RootAdmin: true}, w.src.NodeID)
	})
	if err := tx.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	wantNoError(t, map[string]error{"egg update": paneltest.Outcome(t, update), "node deletion": paneltest.Outcome(t, deletion)})
	if n := w.n("SELECT count(*) FROM servers.servers WHERE last_command_id IS NULL AND install_command_id IS NULL"); n != 2 {
		t.Errorf("%d servers without a command of the deleted node, want 2", n)
	}
}

// A server that has left the node still names a command of it and has a mount
// that is restricted to both nodes. The deletion of the node and a change of
// the mount both reach the server through the mount.
//
// Task: TASK-0529 (S-01)
func TestNodeDeletionVersusMountChangeLockOrder(t *testing.T) {
	t.Parallel()
	w := newTW(t)
	mount := w.mounted()
	w.moved()
	w.exec("INSERT INTO infra.mount_nodes (mount_id, node_id) VALUES ($1, $2), ($1, $3)", mount, w.src.NodeID, w.dst.NodeID)
	root, description := authz.Subject{UserID: w.root.ID, RootAdmin: true}, "changed"
	s, ready, release := pausedMounts(t, w.p, lockMounted)
	errChange, errDelete := raceNodeLock(t, w.p, ready, release,
		func() error {
			_, err := s.UpdateMount(context.Background(), root, mount, infra.MountInput{Description: &description})
			return err
		},
		func() error { return w.p.App.Servers.DeleteNode(context.Background(), root, w.src.NodeID) })
	wantNoError(t, map[string]error{"mount change": errChange, "node deletion": errDelete})
	if got := w.str("SELECT string_agg(node_id, ',') FROM infra.mount_nodes WHERE mount_id = $1", mount); got != w.dst.NodeID {
		t.Errorf("nodes of the mount: %q, want %q", got, w.dst.NodeID)
	}
}

// A mount is restricted to two nodes and both are deleted at the same time. It
// goes with the second one: without a node it would be allowed on every node.
//
// Task: TASK-0529 (S-01)
func TestAttackTwoNodeDeletionsOpenNoMount(t *testing.T) {
	t.Parallel()
	w := newMW(t)
	srv := w.newServer()
	third, _ := w.p.CreateNode("third")
	mount := w.mount(map[string]any{"name": "shared", "target_path": "/mnt/shared", "user_mountable": true, "node_ids": []string{w.otherNode, third}})
	root := paneltest.Subject(w.root)
	s, ready, release := pausedService(t, w.p, "DELETE FROM infra.mount_nodes WHERE node_id")
	errFirst, errSecond := raceNodeLock(t, w.p, ready, release,
		func() error { return s.DeleteNode(context.Background(), root, w.otherNode) },
		func() error { return w.p.App.Servers.DeleteNode(context.Background(), root, third) })
	wantNoError(t, map[string]error{"first deletion": errFirst, "second deletion": errSecond})
	if _, err := w.p.App.Infra.GetMount(t.Context(), nil, mount, ""); problem.CodeOf(err) != apierrors.NotFound {
		t.Errorf("the mount without a node: %v, want %s", err, apierrors.NotFound)
	}
	if res := w.toggle(w.ownerSession, srv, mount, true); res.Status == http.StatusOK {
		t.Errorf("the owner of a server on another node enables the mount: %s", res.Body)
	}
}

// A command of the node a server is on now stays when its former node is
// deleted.
// Task: TASK-0641 AC-01
func TestNodeDeletionKeepsCommandsOfOtherNodes(t *testing.T) {
	t.Parallel()
	w := newTW(t)
	srvs := w.moved()
	current := ids.New(ids.Command)
	w.exec(`INSERT INTO servers.commands (id, server_id, node_id, action, generation, status, expires_at, created_at)
 VALUES ($1, $2, $3, 'install', 1, 'succeeded', now(), now())`, current, srvs[0], w.dst.NodeID)
	w.exec("UPDATE servers.servers SET install_command_id = $2 WHERE id = $1", srvs[0], current)
	if err := w.p.App.Servers.DeleteNode(t.Context(), authz.Subject{UserID: w.root.ID, RootAdmin: true}, w.src.NodeID); err != nil {
		t.Fatal(err)
	}
	if last, install := w.str("SELECT last_command_id FROM servers.servers WHERE id = $1", srvs[0]),
		w.str("SELECT install_command_id FROM servers.servers WHERE id = $1", srvs[0]); last != "" || install != current {
		t.Errorf("last command %q, install command %q, want none and %q", last, install, current)
	}
}

// The deletion of an account takes itself out of its transfer batches and then
// out of its transfers; the deletion of a node deletes them the other way round.
// Task: TASK-0641 AC-01
func TestNodeDeletionVersusAccountDeletionLockOrder(t *testing.T) {
	t.Parallel()
	w := newTW(t)
	user := w.p.CreateUser("second", true)
	srvs, batch := w.moved(), ids.New(ids.TransferBatch)
	w.exec("INSERT INTO servers.transfer_batches (id, target_node_id, requested_by, created_at) VALUES ($1, $2, $3, now())", batch, w.src.NodeID, user.ID)
	w.exec(`INSERT INTO servers.transfers (id, server_id, source_node_id, target_node_id, batch_id, requested_by, state, take_node_local_repository, start_on_completion, created_at, finished_at)
 VALUES ($1, $2, $3, $4, $5, $6, 'failed', false, false, now(), now())`, ids.New(ids.Transfer), srvs[0], w.dst.NodeID, w.src.NodeID, batch, user.ID)
	s, ready, release := pausedService(t, w.p, "DELETE FROM servers.transfer_batches ")
	errNode, errAccount := raceNodeLock(t, w.p, ready, release,
		func() error {
			return s.DeleteNode(context.Background(), authz.Subject{UserID: w.root.ID, RootAdmin: true}, w.src.NodeID)
		},
		func() error { return deleteAccount(w.p, user) })
	wantNoError(t, map[string]error{"node deletion": errNode, "account deletion": errAccount})
	if n := w.n("SELECT (SELECT count(*) FROM servers.transfers) + (SELECT count(*) FROM servers.transfer_batches)"); n != 0 {
		t.Errorf("%d transfers and batches of the deleted node left", n)
	}
}
