package servers_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/internal/panel/auth"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/eggs"
	"github.com/halvo/halvo/internal/panel/infra"
	"github.com/halvo/halvo/internal/panel/nodesettings"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/panel/servers"
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/halvo/halvo/internal/shared/secret"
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
	lockServer          = "-- name: LockServer "
)

// pausedService is the panel's servers service with its first query that
// contains part held back until release closes; ready closes when a
// transaction got there.
func pausedService(t *testing.T, p *paneltest.Panel, part string) (s *servers.Service, ready <-chan struct{}, release chan<- struct{}) {
	t.Helper()
	return pausedServiceAt(t, p, part, 1)
}

// pausedServiceAt is pausedService for the nth query that contains part.
func pausedServiceAt(t *testing.T, p *paneltest.Panel, part string, nth int64) (s *servers.Service, ready <-chan struct{}, release chan<- struct{}) {
	t.Helper()
	at, open := make(chan struct{}), make(chan struct{})
	var seen atomic.Int64
	deps := p.App.Servers.Deps
	deps.Pool = p.TracedPool(func(sql string) {
		if strings.Contains(sql, part) && seen.Add(1) == nth {
			close(at)
			<-open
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

// The end of a transfer removes the mounts that do not apply on the node the
// server stays on. A mount that is being restricted meanwhile keeps the row of
// a transferring server for exactly that cleanup, so one of the two must see
// the other: the restriction waits for the transfer or the cleanup reads the
// new restriction.
// Task: TASK-0632 AC-02
func TestMountRestrictionVersusTransferEnd(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		node func(*tw) string
	}{
		{"to the target node", func(w *tw) string { return w.dst.NodeID }},
		{"to a third node", func(w *tw) string { id, _ := w.p.CreateNode("third"); return id }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w := newTW(t)
			subj := authz.Subject{UserID: w.root.ID, RootAdmin: true}
			name, source, target := "shared", "/srv/halvo/mounts/shared", "/mnt/shared"
			mount, err := w.p.App.Infra.CreateMount(t.Context(), subj, infra.MountInput{Name: &name, SourcePath: &source, TargetPath: &target})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := w.p.App.Servers.SetServerMounts(t.Context(), subj, w.srv, servers.MountsInput{MountIDs: []string{mount.ID}}); err != nil {
				t.Fatal(err)
			}
			node := tc.node(w)
			id := w.mustStart()
			if _, err := w.p.App.Servers.CancelTransfer(t.Context(), subj, w.srv); err != nil {
				t.Fatal(err)
			}
			w.advance(id)
			w.exec(`UPDATE servers.transfer_cleanups SET done_at=now(), result='staging' WHERE transfer_id=$1`, id)
			w.wantState("before the end", id, servers.TransferCanceling)
			// The transfer ends: the engine read the mounts and is about to
			// read the server's rows.
			s, ready, release := pausedService(t, w.p, "SELECT mount_id, enabled_by, coalesce(skipped_reason, '') FROM servers.server_mounts")
			errAdvance, errMount := raceNodeLock(t, w.p, ready, release,
				func() error { return s.Advance(context.Background(), id) },
				func() error {
					_, err := w.p.App.Servers.UpdateMount(context.Background(), subj, mount.ID, infra.MountInput{NodeIDs: &[]string{node}})
					return err
				})
			if errAdvance != nil || errMount != nil {
				t.Fatalf("transfer: %v, mount: %v", errAdvance, errMount)
			}
			w.wantState("after the end", id, servers.TransferCanceled)
			if n := w.n(`SELECT count(*) FROM servers.server_mounts WHERE server_id=$1`, w.srv); n != 0 {
				t.Errorf("%d mounts left on a server whose node the mount excludes, want 0", n)
			}
		})
	}
}

// The deletion of a node takes the node row and then deletes the mounts that
// are restricted to it, so a change of the mount's nodes takes the node rows
// before the mount row.
// Task: TASK-0632 AC-02
func TestMountRestrictionVersusNodeDeleteLockOrder(t *testing.T) {
	t.Parallel()
	w := newMW(t)
	mount := w.mount(map[string]any{"name": "shared", "target_path": "/mnt/shared", "node_ids": []string{w.otherNode}})
	subj := authz.Subject{UserID: w.root.ID, RootAdmin: true}
	s, ready, release := pausedService(t, w.p, "DELETE FROM infra.mounts ")
	errDelete, errMount := raceNodeLock(t, w.p, ready, release,
		func() error { return s.DeleteNode(context.Background(), subj, w.otherNode) },
		func() error {
			_, err := w.p.App.Servers.UpdateMount(context.Background(), subj, mount, infra.MountInput{NodeIDs: &[]string{w.otherNode, w.d.NodeID}})
			return err
		})
	if errDelete != nil {
		t.Errorf("node deletion: %v", errDelete)
	}
	if problem.CodeOf(errMount) != apierrors.ValidationFailed {
		t.Errorf("mount: %v, want %s for the deleted node", errMount, apierrors.ValidationFailed)
	}
}

// A decommission writes every server of the node several times, and
// PostgreSQL then checks the unchanged keys to its owner and its egg again.
// It therefore holds the owners and the eggs before the first revocation, and
// in the order of their other writers: an egg update locks the egg and then
// its servers; a password change locks the user and then waits for the global
// revocation head; an account deletion locks the servers the user is a member
// of and then the user. A transfer that the decommission ends gets cleanup
// commands, which reach its server through a foreign key: that server is
// locked in ID order with the others, also when it is on the living node.
// Task: TASK-0632 AC-01
func TestDecommissionVersusOwnerAndEggLockOrder(t *testing.T) {
	t.Parallel()
	const password = "a new long password 123"
	for _, tc := range []struct {
		name  string
		pause string
		nth   int64
		run   func(w *lw, user paneltest.User, sudo string) error
	}{
		// The first revocation holds the head, the second server is next.
		{"password change", bumpGrantGeneration, 2, func(w *lw, user paneltest.User, sudo string) error {
			res := w.do(sudo, http.MethodPost, "/api/client/account/password", map[string]any{"current_password": user.Password, "new_password": password})
			if res.Status != http.StatusNoContent {
				return fmt.Errorf("%d %s", res.Status, res.Body)
			}
			return nil
		}},
		{"egg update", bumpGrantGeneration, 1, func(w *lw, _ paneltest.User, _ string) error {
			return updateServersEgg(w.p, w.root)
		}},
		// The user is a member of the first server and owns the second one,
		// so the deletion is refused, but only under all of its locks.
		{"account deletion", lockServer, 1, func(w *lw, user paneltest.User, _ string) error {
			err := w.p.App.Auth.Admin().Delete(context.Background(), auth.SystemAdmin(), user.ID)
			if problem.CodeOf(err) != apierrors.AccountOwnsServers {
				return fmt.Errorf("%w, want %s", err, apierrors.AccountOwnsServers)
			}
			return nil
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w := newLW(t)
			srvs := []string{w.ownedServer(nil), w.ownedServer(nil)}
			slices.Sort(srvs)
			user := w.p.CreateUser("second", false)
			w.exec("UPDATE servers.servers SET owner_id = $2 WHERE id = $1", srvs[1], user.ID)
			w.member(srvs[0], user)
			lose(w.p)
			sudo := w.p.SudoLogin(user)
			s, ready, release := pausedServiceAt(t, w.p, tc.pause, tc.nth)
			var res servers.DecommissionResult
			errDecommission, errOther := raceNodeLock(t, w.p, ready, release,
				func() (err error) {
					res, err = s.DecommissionNode(context.Background(), authz.Subject{UserID: w.root.ID, RootAdmin: true}, w.d.NodeID, "res", true)
					return err
				},
				func() error { return tc.run(w, user, sudo) })
			if errDecommission != nil || errOther != nil {
				t.Fatalf("decommission: %v, %s: %v (deadlock logged: %t)", errDecommission, tc.name, errOther, strings.Contains(w.p.Logs.String(), "deadlock detected"))
			}
			if res.Purged != 2 {
				t.Errorf("%d servers purged, want 2", res.Purged)
			}
		})
	}
	const cleanupQueued = "UPDATE servers.transfer_cleanups SET command_id"
	for _, side := range []string{"source", "target"} {
		for _, tc := range []struct {
			name string
			run  func(w *tw, mount string) error
		}{
			{"egg update", func(w *tw, _ string) error { return updateServersEgg(w.p, w.root) }},
			{"mount change", func(w *tw, mount string) error {
				description := "changed"
				_, err := w.p.App.Servers.UpdateMount(context.Background(), authz.Subject{UserID: w.root.ID, RootAdmin: true}, mount, infra.MountInput{Description: &description})
				return err
			}},
		} {
			t.Run(tc.name+" with the lost "+side+" of a transfer", func(t *testing.T) {
				t.Parallel()
				w := newTW(t)
				subj := authz.Subject{UserID: w.root.ID, RootAdmin: true}
				lost, on, kept := w.src.NodeID, w.srv, 0
				if side == "target" {
					lost, on, kept = w.dst.NodeID, w.server(w.dst.NodeID, w.allocID(w.dst.NodeID, 30002)), 2
				}
				// The transferring server has the highest ID.
				other := w.srv
				w.srv = w.server(w.src.NodeID, w.allocID(w.src.NodeID, 25566))
				if w.srv <= on || w.srv <= other {
					t.Fatalf("server IDs are not in the order of their creation: %s, %s, %s", other, on, w.srv)
				}
				name, source, target := "shared", "/srv/halvo/mounts/shared", "/mnt/shared"
				mount, err := w.p.App.Infra.CreateMount(t.Context(), subj, infra.MountInput{Name: &name, SourcePath: &source, TargetPath: &target})
				if err != nil {
					t.Fatal(err)
				}
				for _, id := range []string{on, w.srv} {
					if _, err := w.p.App.Servers.SetServerMounts(t.Context(), subj, id, servers.MountsInput{MountIDs: []string{mount.ID}}); err != nil {
						t.Fatal(err)
					}
				}
				id := w.mustStart()
				lose(w.p)
				// The cleanup command of the living node is inserted.
				s, ready, release := pausedService(t, w.p, cleanupQueued)
				errDecommission, errOther := raceNodeLock(t, w.p, ready, release,
					func() error { _, err := s.DecommissionNode(context.Background(), subj, lost, side, true); return err },
					func() error { return tc.run(w, mount.ID) })
				if errDecommission != nil || errOther != nil {
					t.Fatalf("decommission: %v, %s: %v (deadlock logged: %t)", errDecommission, tc.name, errOther, strings.Contains(w.p.Logs.String(), "deadlock detected"))
				}
				w.wantState("after the decommission", id, servers.TransferCanceling)
				if n := w.n("SELECT count(*) FROM servers.servers WHERE node_id = $1 AND deletion_state IS NULL", w.src.NodeID); n != kept {
					t.Errorf("%d servers of the source are kept, want %d", n, kept)
				}
			})
		}
	}
}

// updateServersEgg renames the egg of the panel's servers.
func updateServersEgg(p *paneltest.Panel, root paneltest.User) error {
	var egg string
	if err := p.Pool.QueryRow(context.Background(), `SELECT DISTINCT egg_id FROM servers.servers`).Scan(&egg); err != nil {
		return err
	}
	return updateEgg(p, root, egg)
}

// updateEgg renames an egg through the eggs service: the transaction locks
// the egg row and then every server of the egg.
func updateEgg(p *paneltest.Panel, root paneltest.User, eggID string) error {
	var version int64
	if err := p.Pool.QueryRow(context.Background(), `SELECT version FROM eggs.eggs WHERE id = $1`, eggID).Scan(&version); err != nil {
		return err
	}
	def := paneltest.EggDefinition()
	def.Name = "Renamed egg"
	_, err := p.App.Eggs.Update(context.Background(), authz.Subject{UserID: root.ID, RootAdmin: true}, eggID, version, def)
	return err
}

// A change of the PID limit and of the crash defaults of a node reaches two
// sets of servers. An egg update takes all its servers in ID order, so the
// change must not lock the second set after the first.
//
// Task: TASK-0535 AC-02
func TestNodeDefaultsVersusEggUpdateLockOrder(t *testing.T) {
	t.Parallel()
	w := newLW(t)
	srvs := []string{w.ownedServer(nil), w.ownedServer(nil)}
	slices.Sort(srvs)
	// The first one follows only the crash defaults, the second one both.
	w.exec(`UPDATE servers.servers SET pids = 700 WHERE id = $1`, srvs[0])
	s, ready, release := pausedService(t, w.p, "-- name: RequestSpecSyncOfCrashDefaults ")
	errNode, errEgg := raceNodeLock(t, w.p, ready, release, func() error {
		_, err := s.UpdateNodeSettings(context.Background(), authz.Subject{UserID: w.root.ID, RootAdmin: true}, w.d.NodeID, servers.SettingsUpdate{
			Container:     nodesettings.ContainerUpdate{Pids: ptr[int32](4096)},
			CrashDefaults: &servers.CrashPolicy{Enabled: false, CleanExitIsCrash: true, LockSeconds: 60, ExcerptLines: 2},
		})
		return err
	}, func() error { return updateServersEgg(w.p, w.root) })
	wantNoError(t, map[string]error{"node settings": errNode, "egg update": errEgg})
	for _, srv := range srvs {
		if !w.flagged(srv) {
			t.Errorf("%s does not get the crash defaults", srv)
		}
	}
}

// An egg update reaches servers of several nodes in no order of the nodes. It
// writes every server once, so it takes no node row: a transaction that locks
// several nodes in ID order (a change of the public address) would otherwise
// close a cycle with it.
// Task: TASK-0632 AC-02
func TestEggUpdateTakesNoNodeRow(t *testing.T) {
	t.Parallel()
	w := newMW(t)
	srv := w.newServer()
	same := w.newServer()
	w.exec("UPDATE servers.servers SET image_label = 'Renamed' WHERE id = $1", same)
	subj := authz.Subject{UserID: w.root.ID, RootAdmin: true}
	def := paneltest.EggDefinition()
	def.Name = "Mount egg A"
	def.Images[0].Label = "Renamed"
	generation := w.count("SELECT generation FROM servers.servers WHERE id = $1", srv)
	generationSame := w.count("SELECT generation FROM servers.servers WHERE id = $1", same)

	tx, err := w.p.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if _, err := tx.Exec(t.Context(), "SELECT id FROM infra.nodes ORDER BY id FOR UPDATE"); err != nil {
		t.Fatal(err)
	}
	updated, done := make(chan error, 1), make(chan struct{})
	go func() {
		_, err := w.p.App.Eggs.Update(context.Background(), subj, w.eggA, 1, def)
		updated <- err
		close(done)
	}()
	w.p.WaitReadyOrBlocked(t, done)
	select {
	case <-done:
	default:
		t.Error("the egg update waits for a node row")
	}
	if err := tx.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := paneltest.Outcome(t, updated); err != nil {
		t.Fatal(err)
	}
	if n := w.count("SELECT count(*) FROM servers.servers WHERE id = ANY($1) AND image_label = 'Renamed'", []string{srv, same}); n != 2 {
		t.Errorf("%d servers with the new label, want 2", n)
	}
	if n := w.count("SELECT generation FROM servers.servers WHERE id = $1", srv); n != generation+1 {
		t.Errorf("generation of the relabeled server %d, want %d", n, generation+1)
	}
	if n := w.count("SELECT generation FROM servers.servers WHERE id = $1", same); n != generationSame+1 {
		t.Errorf("generation of the unchanged server %d, want %d", n, generationSame+1)
	}
}

// Every transaction that updates a server row a second time locks the
// server's egg FOR KEY SHARE through the unchanged foreign key, and an egg
// update waits for that server row while it holds the egg. Its egg lock must
// let the foreign key through. A resource update reads the definition of the
// egg, so it takes the egg FOR SHARE before the server row.
// Task: TASK-0635 AC-01
func TestServerChangeVersusEggUpdateLockOrder(t *testing.T) {
	t.Parallel()
	const setLastCommand, lockEggForShare = "-- name: SetLastCommand ", "-- name: LockEggForShare "
	const bumpGeneration = "-- name: BumpGeneration "
	crashLock := func(w *mw, _ []string) { w.exec("UPDATE servers.servers SET crash_locked = true") }
	twoAllocations := func(w *mw, srvs []string) {
		w.mustAllocs("10.0.0.1", "25565", "25566")
		w.exec("UPDATE infra.allocations SET server_id = $1", srvs[0])
		w.exec("UPDATE servers.servers SET primary_allocation_id = $2 WHERE id = $1", srvs[0], w.alloc("10.0.0.1", 25565))
	}
	for _, tc := range []struct {
		name, pause string
		prepare     func(w *mw, srvs []string)
		run         func(w *mw, s *servers.Service, subj authz.Subject, srvs []string) error
		want        apierrors.Code // "" for success
	}{
		{"suspension", bumpGrantGeneration, nil, func(_ *mw, s *servers.Service, subj authz.Subject, srvs []string) error {
			_, err := s.SetSuspension(context.Background(), subj, srvs[0], true)
			return err
		}, ""},
		{"deletion", bumpGrantGeneration, nil, func(_ *mw, s *servers.Service, subj authz.Subject, srvs []string) error {
			_, err := s.DeleteServer(context.Background(), subj, srvs[0], false, nil, func(string) ([]byte, error) { return []byte("{}"), nil })
			return err
		}, ""},
		{"forced deletion", bumpGrantGeneration, nil, func(_ *mw, s *servers.Service, subj authz.Subject, srvs []string) error {
			return forceDelete(s, subj, srvs[0])
		}, ""},
		{"owner change", bumpGrantGeneration, nil, func(w *mw, s *servers.Service, subj authz.Subject, srvs []string) error {
			_, err := s.UpdateDetails(context.Background(), subj, srvs[0], servers.DetailsInput{OwnerID: &w.root.ID})
			return err
		}, ""},
		{"start of a crash-locked server", setLastCommand, crashLock, func(_ *mw, s *servers.Service, subj authz.Subject, srvs []string) error {
			_, err := s.Power(context.Background(), subj, srvs[0], servers.ActionStart)
			return err
		}, ""},
		{"node start with crash-locked servers", setLastCommand, crashLock, func(w *mw, s *servers.Service, subj authz.Subject, srvs []string) error {
			n, err := s.NodePower(context.Background(), subj, w.d.NodeID, servers.ActionStart)
			if err == nil && n != len(srvs) {
				err = fmt.Errorf("%d servers started, want %d", n, len(srvs))
			}
			return err
		}, ""},
		{"new primary allocation", bumpGeneration, twoAllocations, func(w *mw, s *servers.Service, subj authz.Subject, srvs []string) error {
			_, err := s.SetPrimary(context.Background(), subj, srvs[0], w.alloc("10.0.0.1", 25566))
			return err
		}, ""},
		{"allocation build with a new primary", "-- name: SetServerNetwork ", twoAllocations, func(w *mw, s *servers.Service, subj authz.Subject, srvs []string) error {
			primary := w.alloc("10.0.0.1", 25566)
			_, err := s.UpdateAllocations(context.Background(), subj, srvs[0], servers.BuildInput{ExpectedGeneration: 1, PrimarySet: true, PrimaryID: &primary})
			return err
		}, ""},
		// The result queues the first install.
		{"result of a server creation", "-- name: SetInstallAttempt ", func(w *mw, srvs []string) {
			w.exec("UPDATE servers.servers SET provisioning = 'pending', install_state = 'pending' WHERE id = $1", srvs[0])
		}, func(w *mw, s *servers.Service, _ authz.Subject, srvs []string) error {
			return db.InTx(context.Background(), s.Pool, func(tx pgx.Tx) error {
				var cmd string
				if err := tx.QueryRow(context.Background(), "SELECT id FROM servers.commands WHERE server_id = $1 AND action = $2", srvs[0], servers.ActionCreate).Scan(&cmd); err != nil {
					return err
				}
				applied, err := s.ApplyResult(context.Background(), tx, w.d.NodeID, paneltest.ResultMsg(cmd, ""))
				if err == nil && !applied {
					err = errors.New("the result was not applied")
				}
				return err
			})
		}, ""},
		// The egg update gets the egg first and changes the server.
		{"resource update", lockEggForShare, nil, func(w *mw, s *servers.Service, subj authz.Subject, srvs []string) error {
			_, err := s.UpdateResources(context.Background(), subj, srvs[0], servers.UpdateInput{ExpectedGeneration: 1})
			return err
		}, apierrors.Conflict},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w := newMW(t)
			srvs := []string{w.newServer(), w.newServer()}
			slices.Sort(srvs)
			if tc.prepare != nil {
				tc.prepare(w, srvs)
			}
			subj := authz.Subject{UserID: w.root.ID, RootAdmin: true}
			s, ready, release := pausedService(t, w.p, tc.pause)
			errServer, errEgg := raceNodeLock(t, w.p, ready, release,
				func() error { return tc.run(w, s, subj, srvs) },
				func() error { return updateEgg(w.p, w.root, w.eggA) })
			if errEgg != nil {
				t.Errorf("egg update: %v", errEgg)
			}
			if tc.want == "" && errServer != nil || tc.want != "" && problem.CodeOf(errServer) != tc.want {
				t.Errorf("%s: %v, want %q", tc.name, errServer, tc.want)
			}
		})
	}
}

// The commit and the revert of a transfer write the server row twice, too: its
// primary allocation and then its node.
// Task: TASK-0635 AC-01
func TestTransferVersusEggUpdateLockOrder(t *testing.T) {
	t.Parallel()
	const moveServer = "-- name: MoveServer "
	for _, name := range []string{"commit", "revert"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newTW(t)
			id := w.mustStart()
			w.exec("UPDATE servers.transfers SET state = 'verified' WHERE id = $1", id)
			state, node := servers.TransferCommitting, w.dst.NodeID
			if name == "revert" {
				w.advance(id)
				w.wantState("commit", id, servers.TransferCommitting)
				w.exec("UPDATE servers.transfers SET state = 'reverting' WHERE id = $1", id)
				lose(w.p) // the revert does not wait for the target
				state, node = servers.TransferReverting, w.src.NodeID
			}
			s, ready, release := pausedService(t, w.p, moveServer)
			errTransfer, errEgg := raceNodeLock(t, w.p, ready, release,
				func() error { return s.Advance(context.Background(), id) },
				func() error { return updateServersEgg(w.p, w.root) })
			if errTransfer != nil || errEgg != nil {
				t.Fatalf("%s: %v, egg update: %v", name, errTransfer, errEgg)
			}
			w.wantState(name, id, state)
			if n := w.nodeOf(w.srv); n != node {
				t.Errorf("the server is on %s, want %s", n, node)
			}
		})
	}
}

// The sweeps queue the open cleanups of a node, oldest first, and the
// deletions of its servers. A command reaches its server through a foreign key.
// Task: TASK-0641 AC-01
func TestCleanupSweepVersusEggUpdateLockOrder(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		deleted bool // the higher server is deleted, only the lower one has a cleanup
		sweep   func(s *servers.Service) error
	}{
		{"transfers", false, func(s *servers.Service) error { return s.SweepTransfers(context.Background()) }},
		{"deletions", true, func(s *servers.Service) error { return s.SweepDeletions(context.Background()) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w := newTW(t)
			higher := w.server(w.src.NodeID, w.allocID(w.src.NodeID, 25566))
			if higher <= w.srv {
				t.Fatalf("server IDs are not in the order of their creation: %s, %s", w.srv, higher)
			}
			now := w.p.Clock.Now()
			for i, srv := range []string{higher, w.srv} {
				if tc.deleted && srv == higher {
					w.exec(`UPDATE servers.servers SET deletion_state = 'pending' WHERE id = $1`, srv)
					continue
				}
				id := ids.New(ids.Transfer)
				w.exec(`INSERT INTO servers.transfers(id,server_id,source_node_id,target_node_id,state,take_node_local_repository,start_on_completion,created_at,next_step_at)
 VALUES($1,$2,$3,$4,'committed',false,false,$5,$6)`, id, srv, w.src.NodeID, w.dst.NodeID, now, now.Add(time.Hour))
				w.exec(`INSERT INTO servers.transfer_cleanups(transfer_id,node_id,server_id,kind,created_at) VALUES($1,$2,$3,'pending_transfer_cleanup',$4)`,
					id, w.src.NodeID, srv, now.Add(time.Duration(i)*time.Second))
			}
			before := w.n("SELECT count(*) FROM servers.commands")
			s, ready, release := pausedServiceAt(t, w.p, insertCommand, 2)
			errSweep, errEgg := raceNodeLock(t, w.p, ready, release,
				func() error { return tc.sweep(s) },
				func() error { return updateServersEgg(w.p, w.root) })
			if errSweep != nil || errEgg != nil {
				t.Fatalf("sweep: %v, egg update: %v", errSweep, errEgg)
			}
			if n := w.n("SELECT count(*) FROM servers.commands") - before; n != 2 {
				t.Errorf("%d commands queued, want 2 (deadlock logged: %t)", n, strings.Contains(w.p.Logs.String(), "deadlock detected"))
			}
		})
	}
}

// importSource is an egg file with a source UUID.
const importSource = `{"meta":{"version":"PLCN_v3"},"uuid":"0f3c1b8e-6f0b-4c43-9d5c-2f1f5a7e9b10","name":"Imported egg","author":"a@example.test",
 "docker_images":{"Java 21":"ghcr.io/pterodactyl/yolks:java_21"},"startup_commands":{"Default":"java -jar server.jar"},
 "config":{"files":{},"startup":{"done":"Done"},"stop":"stop"},
 "scripts":{"installation":{"script":"echo hi","container":"ghcr.io/pterodactyl/installers:alpine","entrypoint":"ash"}},"variables":[]}`

// The confirmation of an import can give the egg another source UUID. That is
// a unique key, so PostgreSQL takes the egg FOR UPDATE for the statement, when
// the transaction holds every server of the egg: nobody may hold the egg and
// wait for one of these servers.
// Task: TASK-0635 AC-01
func TestServerChangeVersusEggImportLockOrder(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, pause string
		run         func(w *mw, s *servers.Service, subj authz.Subject, srvs []string) error
	}{
		{"suspension", bumpGrantGeneration, func(_ *mw, s *servers.Service, subj authz.Subject, srvs []string) error {
			_, err := s.SetSuspension(context.Background(), subj, srvs[0], true)
			return err
		}},
		{"decommission", lockServer, func(w *mw, s *servers.Service, subj authz.Subject, _ []string) error {
			_, err := s.DecommissionNode(context.Background(), subj, w.d.NodeID, "res", true)
			return err
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w := newMW(t)
			srvs := []string{w.newServer(), w.newServer()}
			slices.Sort(srvs)
			subj := authz.Subject{UserID: w.root.ID, RootAdmin: true}
			p, err := w.p.App.Eggs.ImportContent(t.Context(), subj, []byte(importSource))
			if err != nil || p.Definition == nil || p.SourceUUID == nil || p.Match != nil {
				t.Fatalf("preview: %+v, %v", p, err)
			}
			if tc.name == "decommission" {
				lose(w.p)
			}
			s, ready, release := pausedService(t, w.p, tc.pause)
			version := int64(1)
			errServer, errImport := raceNodeLock(t, w.p, ready, release,
				func() error { return tc.run(w, s, subj, srvs) },
				func() error {
					_, _, err := w.p.App.Eggs.Confirm(context.Background(), subj, p.ID, eggs.ConfirmInput{TargetEggID: &w.eggA, ExpectedVersion: &version})
					return err
				})
			if errServer != nil || errImport != nil {
				t.Fatalf("%s: %v, import: %v", tc.name, errServer, errImport)
			}
			if n := w.count("SELECT count(*) FROM eggs.eggs WHERE id = $1 AND source_uuid = $2", w.eggA, *p.SourceUUID); n != 1 {
				t.Error("the egg has not got the source UUID of the import")
			}
		})
	}
}

// A change of a server locks the egg it read before its transaction, so a
// server that got another egg meanwhile is a conflict, even for a request that
// names the new generation: the definition would be the one of the old egg. The
// old egg can be deleted by then; the answer stays the conflict.
// Task: TASK-0635 AC-01
func TestServerChangeRefusesAnotherEgg(t *testing.T) {
	t.Parallel()
	const lockNode, lockNodeShare = "FROM infra.nodes WHERE id = $1 FOR NO KEY UPDATE", "-- name: NodeEpochForShare "
	for _, tc := range []struct {
		name, pause string // the pause is before the first lock of the change
		run         func(s *servers.Service, subj authz.Subject, srv string, generation int64) error
	}{
		{"resource update", lockNode, func(s *servers.Service, subj authz.Subject, srv string, generation int64) error {
			_, err := s.UpdateResources(context.Background(), subj, srv, servers.UpdateInput{ExpectedGeneration: generation})
			return err
		}},
		{"admin startup", lockNodeShare, func(s *servers.Service, subj authz.Subject, srv string, generation int64) error {
			_, err := s.UpdateAdminStartup(context.Background(), subj, srv, servers.AdminStartupInput{ExpectedGeneration: generation})
			return err
		}},
		{"client startup", "-- name: LockEggForShare ", func(s *servers.Service, subj authz.Subject, srv string, _ int64) error {
			_, err := s.UpdateClientStartup(context.Background(), subj, srv, servers.ClientStartupInput{Variables: map[string]secret.Secret{}})
			return err
		}},
	} {
		for _, deleted := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, old egg deleted: %t", tc.name, deleted), func(t *testing.T) {
				t.Parallel()
				w := newMW(t)
				srv := w.newServer()
				subj := authz.Subject{UserID: w.root.ID, RootAdmin: true}
				generation := int64(w.count("SELECT config_generation FROM servers.servers WHERE id = $1", srv))
				s, ready, release := pausedService(t, w.p, tc.pause)
				errChange, errEgg := raceNodeLock(t, w.p, ready, release,
					func() error { return tc.run(s, subj, srv, generation+1) },
					func() error {
						if _, err := w.p.App.Servers.UpdateAdminStartup(context.Background(), subj, srv, servers.AdminStartupInput{ExpectedGeneration: generation, EggID: &w.eggB}); err != nil || !deleted {
							return err
						}
						return w.p.App.Eggs.Delete(context.Background(), subj, w.eggA)
					})
				if errEgg != nil {
					t.Fatalf("egg change: %v", errEgg)
				}
				if n := int64(w.count("SELECT config_generation FROM servers.servers WHERE id = $1", srv)); n != generation+1 {
					t.Fatalf("generation %d after the egg change, want %d", n, generation+1)
				}
				if problem.CodeOf(errChange) != apierrors.Conflict {
					t.Errorf("%s: %v, want %s", tc.name, errChange, apierrors.Conflict)
				}
			})
		}
	}
}

// The deletion of an account locks the servers of its memberships and then
// the user row, so the issue of a data-path token takes them in that order.
// Task: TASK-0635 AC-01
func TestTokenIssuanceVersusAccountDeletionLockOrder(t *testing.T) {
	t.Parallel()
	w := newLW(t)
	srv := w.ownedServer(nil)
	user, cookie := w.user("member")
	w.member(srv, user, "server.files.read")
	sess, _, err := w.p.App.Auth.Authenticate(t.Context(), secret.New(cookie))
	if err != nil {
		t.Fatal(err)
	}
	ctx := auth.WithSession(context.Background(), sess)
	// The second of the two rows is about to be locked.
	at, open := make(chan struct{}), make(chan struct{})
	var seen atomic.Int64
	deps := w.p.App.Servers.Deps
	deps.Pool = w.p.TracedPool(func(sql string) {
		if (strings.Contains(sql, "-- name: LockServerForShare ") || strings.Contains(sql, "-- name: LockUserForShare ")) && seen.Add(1) == 2 {
			close(at)
			<-open
		}
	})
	s, err := servers.NewService(deps)
	if err != nil {
		t.Fatal(err)
	}
	errToken, errDelete := raceNodeLock(t, w.p, at, open,
		func() error {
			_, err := s.IssueFilesToken(ctx, authz.Subject{UserID: user.ID}, srv, servers.AccessRead)
			return err
		},
		func() error {
			return w.p.App.Auth.Admin().Delete(context.Background(), auth.SystemAdmin(), user.ID)
		})
	if errToken != nil || errDelete != nil {
		t.Fatalf("token: %v, account deletion: %v", errToken, errDelete)
	}
}

// The maintenance mode is a column of the node, which the issue of a token does
// not lock. It can be switched on while the transaction holds the server and
// waits for the user row, so it is decided after that wait.
// Task: TASK-0635 AC-01
func TestTokenIssuanceVersusMaintenanceMode(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		issue func(ctx context.Context, s *servers.Service, subj authz.Subject, srv string) error
	}{
		{"files", func(ctx context.Context, s *servers.Service, subj authz.Subject, srv string) error {
			_, err := s.IssueFilesToken(ctx, subj, srv, servers.AccessRead)
			return err
		}},
		{"console", func(ctx context.Context, s *servers.Service, subj authz.Subject, srv string) error {
			_, err := s.IssueConsoleToken(ctx, subj, srv)
			return err
		}},
		{"install log", func(ctx context.Context, s *servers.Service, subj authz.Subject, srv string) error {
			_, err := s.IssueInstallLogToken(ctx, subj, srv)
			return err
		}},
		{"console log", func(ctx context.Context, s *servers.Service, subj authz.Subject, srv string) error {
			_, err := s.IssueConsoleLogToken(ctx, subj, srv)
			return err
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w := newLW(t)
			srv := w.ownedServer(nil)
			sess, _, err := w.p.App.Auth.Authenticate(t.Context(), secret.New(w.admin))
			if err != nil {
				t.Fatal(err)
			}
			ctx, subj := auth.WithSession(context.Background(), sess), authz.Subject{UserID: w.root.ID, RootAdmin: true}
			// The server row is locked, the user row is next.
			s, ready, release := pausedService(t, w.p, "-- name: LockUserForShare ")
			errToken, errMode := raceNodeLock(t, w.p, ready, release,
				func() error { return tc.issue(ctx, s, subj, srv) },
				func() error {
					changed, err := w.p.App.Infra.SetNodeMaintenance(context.Background(), w.d.NodeID, true)
					if err == nil && !changed {
						err = errors.New("the maintenance mode did not change")
					}
					return err
				})
			if errMode != nil {
				t.Fatalf("maintenance mode: %v", errMode)
			}
			if problem.CodeOf(errToken) != apierrors.NodeMaintenance {
				t.Errorf("token: %v, want %s", errToken, apierrors.NodeMaintenance)
			}
		})
	}
}
