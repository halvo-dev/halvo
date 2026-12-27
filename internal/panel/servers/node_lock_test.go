package servers_test

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"

	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/infra"
	"github.com/halvo/halvo/internal/panel/nodesettings"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/panel/servers"
)

// Task: TASK-0632. A stop, a kill, a reinstall and a suspension lock their
// server row first; the node row follows FOR KEY SHARE, through a foreign
// key: of the command they insert, or of the server row itself when they
// update it a second time (PostgreSQL then checks unchanged keys again). A
// transaction that takes the node row first and then waits for the server
// row closes a cycle when its node lock conflicts with KEY SHARE: one of the
// two fails with 40P01.

const (
	insertCommand       = "-- name: InsertCommand "
	bumpGrantGeneration = "-- name: BumpGrantGeneration "
	lockRevocationHead  = "-- name: LockHead "
)

// pausedService is the panel's servers service with its first query that
// contains part held back until release closes; ready closes when a
// transaction got there.
func pausedService(t *testing.T, p *paneltest.Panel, part string) (s *servers.Service, ready <-chan struct{}, release chan<- struct{}) {
	t.Helper()
	at, open := make(chan struct{}), make(chan struct{})
	var once sync.Once
	deps := p.App.Servers.Deps
	deps.Pool = p.TracedPool(func(sql string) {
		if strings.Contains(sql, part) {
			once.Do(func() { close(at); <-open })
		}
	})
	s, err := servers.NewService(deps)
	if err != nil {
		t.Fatal(err)
	}
	return s, at, open
}

// raceNodeLock runs first until its pause, then second until it waits for a
// lock or is done, then releases first. It returns both outcomes; a
// deadlock fails the test.
func raceNodeLock(t *testing.T, p *paneltest.Panel, ready <-chan struct{}, release chan<- struct{}, first, second func() error) (errFirst, errSecond error) {
	t.Helper()
	firstDone, secondDone, done := make(chan error, 1), make(chan error, 1), make(chan struct{})
	go func() { firstDone <- first() }()
	paneltest.Wait(t, ready)
	go func() { secondDone <- second(); close(done) }()
	p.WaitReadyOrBlocked(t, done)
	close(release)
	errFirst, errSecond = paneltest.Outcome(t, firstDone), paneltest.Outcome(t, secondDone)
	for what, err := range map[string]error{"first": errFirst, "second": errSecond} {
		var pe *pgconn.PgError
		if errors.As(err, &pe) && pe.Code == "40P01" {
			t.Errorf("%s transaction: deadlock detected (%s): %s", what, pe.Where, pe.Detail)
		}
	}
	return errFirst, errSecond
}

func forceDelete(s *servers.Service, subj authz.Subject, serverID string) error {
	_, err := s.DeleteServer(context.Background(), subj, serverID, true, nil, func(string) ([]byte, error) { return []byte("{}"), nil })
	return err
}

// Task: TASK-0632 AC-01
func TestServerCommandVersusForcedDeleteLockOrder(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, action string // action of the queued command
		pause        string // the first query that locks the node row
		run          func(s *servers.Service, subj authz.Subject, serverID string) error
	}{
		{"stop", servers.ActionStop, insertCommand, func(s *servers.Service, subj authz.Subject, id string) error {
			_, err := s.Power(context.Background(), subj, id, servers.ActionStop)
			return err
		}},
		{"kill", servers.ActionKill, insertCommand, func(s *servers.Service, subj authz.Subject, id string) error {
			_, err := s.Power(context.Background(), subj, id, servers.ActionKill)
			return err
		}},
		{"reinstall", servers.ActionReinstall, insertCommand, func(s *servers.Service, subj authz.Subject, id string) error {
			_, err := s.Reinstall(context.Background(), subj, id)
			return err
		}},
		{"suspension", servers.ActionStop, bumpGrantGeneration, func(s *servers.Service, subj authz.Subject, id string) error {
			_, err := s.SetSuspension(context.Background(), subj, id, true)
			return err
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w := newLW(t)
			srv := w.ownedServer(nil)
			w.exec("UPDATE servers.servers SET runtime_state = 'running' WHERE id = $1", srv)
			subj := authz.Subject{UserID: w.root.ID, RootAdmin: true}
			// The operation holds the server row and is about to reach the
			// node; the delete holds the node row and waits for the server.
			s, ready, release := pausedService(t, w.p, tc.pause)
			errCmd, errDelete := raceNodeLock(t, w.p, ready, release,
				func() error { return tc.run(s, subj, srv) },
				func() error { return forceDelete(w.p.App.Servers, subj, srv) })
			if errCmd != nil || errDelete != nil {
				t.Fatalf("%s: %v, forced delete: %v", tc.name, errCmd, errDelete)
			}
			if n := w.count("SELECT count(*) FROM servers.commands WHERE server_id = $1 AND action = $2", srv, tc.action); n != 1 {
				t.Errorf("%d %s commands, want 1", n, tc.action)
			}
			if state, _, _, _ := w.deletion(srv); state != servers.DeletionForced {
				t.Errorf("deletion state %q, want forced", state)
			}
		})
	}
}

// A decommission revokes its first server, which takes the global revocation
// head, and goes on to the next one. A suspension of that one holds its
// server row and still needs the node row and the head, so the decommission
// locks every server of the node before its first revocation.
// Task: TASK-0632 AC-01
func TestSuspensionVersusDecommissionLockOrder(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, pause string }{
		{"before the node row", bumpGrantGeneration},
		{"before the revocation head", lockRevocationHead},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w := newLW(t)
			srvs := []string{w.ownedServer(nil), w.ownedServer(nil)}
			slices.Sort(srvs)
			w.exec("UPDATE servers.servers SET runtime_state = 'running' WHERE node_id = $1", w.d.NodeID)
			subj := authz.Subject{UserID: w.root.ID, RootAdmin: true}
			lose(w.p)
			s, ready, release := pausedService(t, w.p, tc.pause)
			var res servers.DecommissionResult
			errSuspend, errDecommission := raceNodeLock(t, w.p, ready, release,
				func() error {
					_, err := s.SetSuspension(context.Background(), subj, srvs[1], true)
					return err
				},
				func() (err error) {
					res, err = w.p.App.Servers.DecommissionNode(context.Background(), subj, w.d.NodeID, "res", true)
					return err
				})
			if errSuspend != nil || errDecommission != nil {
				t.Fatalf("suspension: %v, decommission: %v", errSuspend, errDecommission)
			}
			if res.Purged != 2 {
				t.Errorf("%d servers purged, want 2", res.Purged)
			}
		})
	}
}

// A transfer start holds the source node row before the server row, so a
// transaction that holds the source node decides after the start committed:
// a forced delete sees the transfer, and a decommission of the source never
// misses it.
// Task: TASK-0632 AC-02
func TestTransferStartVersusSourceNodeLockOrder(t *testing.T) {
	t.Parallel()
	in := func(w *tw) servers.TransferInput {
		return servers.TransferInput{TargetNodeID: w.dst.NodeID, Allocations: servers.AllocationSelection{Auto: &servers.AutoSelection{}}}
	}
	start := func(w *tw, s *servers.Service) error {
		_, err := s.StartTransfer(context.Background(), authz.Subject{UserID: w.root.ID, RootAdmin: true}, w.srv, in(w), nil,
			func(servers.Transfer) ([]byte, error) { return []byte("{}"), nil })
		return err
	}
	batch := func(w *tw, s *servers.Service) error {
		_, err := s.CreateBatch(context.Background(), authz.Subject{UserID: w.root.ID, RootAdmin: true},
			servers.BatchInput{ServerIDs: []string{w.srv}, TargetNodeID: w.dst.NodeID}, nil,
			func(servers.Batch) ([]byte, error) { return []byte("{}"), nil })
		return err
	}
	for _, st := range []struct {
		name string
		run  func(*tw, *servers.Service) error
	}{{"start", start}, {"batch", batch}} {
		for _, tc := range []struct {
			name string
			run  func(*tw) error
			want apierrors.Code
		}{
			{"forced delete", func(w *tw) error {
				return forceDelete(w.p.App.Servers, authz.Subject{UserID: w.root.ID, RootAdmin: true}, w.srv)
			}, apierrors.ServerTransferring},
			{"decommission", func(w *tw) error {
				lose(w.p)
				_, err := w.p.App.Servers.DecommissionNode(context.Background(), authz.Subject{UserID: w.root.ID, RootAdmin: true}, w.src.NodeID, "source", true)
				return err
			}, apierrors.Conflict},
		} {
			t.Run(st.name+" versus "+tc.name, func(t *testing.T) {
				t.Parallel()
				w := newTW(t)
				s, ready, release := pausedService(t, w.p, "INSERT INTO servers.transfers ")
				errStart, errOther := raceNodeLock(t, w.p, ready, release,
					func() error { return st.run(w, s) }, func() error { return tc.run(w) })
				if errStart != nil {
					t.Fatalf("%s: %v", st.name, errStart)
				}
				if problem.CodeOf(errOther) != tc.want {
					t.Fatalf("%s: %v, want %s", tc.name, errOther, tc.want)
				}
				if n := w.n("SELECT count(*) FROM servers.transfers WHERE server_id=$1 AND state='pending'", w.srv); n != 1 {
					t.Errorf("%d pending transfers, want 1", n)
				}
			})
		}
	}
}

// A settings change that reaches the servers without their own PID limit
// waits for a server row while it holds the node row.
// Task: TASK-0632 AC-01
func TestStopVersusNodeSettingsLockOrder(t *testing.T) {
	t.Parallel()
	w := newLW(t)
	srv := w.ownedServer(nil)
	w.exec("UPDATE servers.servers SET runtime_state = 'running' WHERE id = $1", srv)
	s, ready, release := pausedService(t, w.p, insertCommand)
	errStop, errSettings := raceNodeLock(t, w.p, ready, release,
		func() error {
			_, err := s.Power(context.Background(), authz.Subject{UserID: w.root.ID, RootAdmin: true}, srv, servers.ActionStop)
			return err
		},
		func() error {
			res := w.p.Do(paneltest.Request{Method: http.MethodPatch, Path: "/api/application/nodes/" + w.d.NodeID, Cookie: w.admin,
				Body: tagBody(map[string]any{"pids": 4096, "sftp_read_only": true})})
			if res.Status != http.StatusOK {
				return errors.New(string(res.Body))
			}
			return nil
		})
	if errStop != nil || errSettings != nil {
		t.Fatalf("stop: %v, settings: %v (deadlock logged: %t)", errStop, errSettings, strings.Contains(w.p.Logs.String(), "deadlock detected"))
	}
}

// A settings change never takes a stronger node lock after it locked server
// rows: a mount that is being restricted to the node holds the node row FOR
// KEY SHARE and waits for the servers it is enabled on.
// Task: TASK-0632 AC-02
func TestNodeSettingsVersusMountRestrictionLockOrder(t *testing.T) {
	t.Parallel()
	w := newMW(t)
	srv := w.newServer()
	mount := w.mount(map[string]any{"name": "shared", "target_path": "/mnt/shared"})
	subj := authz.Subject{UserID: w.root.ID, RootAdmin: true}
	if _, err := w.p.App.Servers.SetServerMounts(context.Background(), subj, srv, servers.MountsInput{MountIDs: []string{mount}}); err != nil {
		t.Fatal(err)
	}
	pids, readOnly := int32(4096), true
	s, ready, release := pausedService(t, w.p, "SELECT sftp_read_only FROM infra.nodes")
	errSettings, errMount := raceNodeLock(t, w.p, ready, release,
		func() error {
			_, err := s.UpdateNodeSettings(context.Background(), subj, w.d.NodeID,
				servers.SettingsUpdate{Container: nodesettings.ContainerUpdate{Pids: &pids}, SftpReadOnly: &readOnly})
			return err
		},
		func() error {
			_, err := w.p.App.Servers.UpdateMount(context.Background(), subj, mount, infra.MountInput{NodeIDs: &[]string{w.d.NodeID}})
			return err
		})
	if errSettings != nil || errMount != nil {
		t.Fatalf("settings: %v, mount: %v", errSettings, errMount)
	}
}
