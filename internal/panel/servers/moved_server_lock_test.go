package servers_test

import (
	"context"
	"errors"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"

	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/infra"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/panel/servers"
	"github.com/halvo/halvo/internal/shared/ids"
)

// Task: TASK-0641. The deletion of a mount reaches servers and their transfers.
// The servers come first, in ID order (internal/panel/doc.go).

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
		s, ready, release := pausedMounts(t, w.p, "-- name: BumpGeneration ")
		errDelete, errStart := raceNodeLock(t, w.p, ready, release,
			func() error { return remove(w, s, mount) },
			func() error { return start(w, w.p.App.Servers) })
		wantNoError(t, map[string]error{"mount deletion": errDelete, "start": errStart})
		if n := w.mounts(mount); n != 0 {
			t.Error("the mount is still there")
		}
	})
}
