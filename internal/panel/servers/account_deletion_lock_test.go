package servers_test

import (
	"context"
	"encoding/json"
	"strings"
	"sync/atomic"
	"testing"

	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/internal/panel/auth"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/eggs"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/panel/servers"
	"github.com/halvo/halvo/internal/shared/ids"
)

// Task: TASK-0641. The deletion of an account locks the servers of its
// memberships, then the user row, and deletes that row last. Its foreign keys
// reach rows of other modules then: the import previews of the user are
// deleted with it, its transfers lose their requester. A transaction that
// holds such a row must not wait for one of these servers or for the user.

const (
	serversOfEgg    = "-- name: ServersOfEggForUpdate "
	lockPreview     = "-- name: LockPreview "
	insertPreview   = "-- name: InsertPreview "
	lockQuotaRow    = "-- name: LockQuotaRow "
	startCommitting = "UPDATE servers.transfers SET state='committing'"
)

func deleteAccount(p *paneltest.Panel, user paneltest.User) error {
	return p.App.Auth.Admin().Delete(context.Background(), auth.SystemAdmin(), user.ID)
}

// member adds user as a subuser of serverID without permissions.
func (w *tw) member(serverID string, user paneltest.User) {
	w.t.Helper()
	w.exec(`INSERT INTO authz.subusers (id, server_id, user_id, permissions, created_at, updated_at) VALUES ($1, $2, $3, '{}', now(), now())`,
		ids.New(ids.Subuser), serverID, user.ID)
}

// pausedEggs is the panel's eggs service with its first query that contains
// part held back until release closes (pausedService).
func pausedEggs(t *testing.T, p *paneltest.Panel, part string) (s *eggs.Service, ready <-chan struct{}, release chan<- struct{}) {
	t.Helper()
	at, open := make(chan struct{}), make(chan struct{})
	var seen atomic.Int64
	deps := p.App.Eggs.Deps
	deps.Pool = p.TracedPool(func(sql string) {
		if strings.Contains(sql, part) && seen.Add(1) == 1 {
			close(at)
			<-open
		}
	})
	s, err := eggs.NewService(deps)
	if err != nil {
		t.Fatal(err)
	}
	s.SetServers(p.App.Servers)
	return s, at, open
}

// The confirmation of an import replaces an egg, so it locks the servers of
// the egg. The confirming admin is a member of one of them.
// Task: TASK-0641 AC-01
func TestImportConfirmVersusAccountDeletionLockOrder(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, pause string
		gone        bool // the deletion is first, and the preview goes with the account
	}{
		{"before the servers", serversOfEgg, true},
		{"before the preview", lockPreview, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w := newMW(t)
			srvs := []string{w.newServer(), w.newServer()}
			user := w.p.CreateUser("second", true)
			w.member(srvs[1], user)
			subj := authz.Subject{UserID: user.ID, RootAdmin: true}
			p, err := w.p.App.Eggs.ImportContent(t.Context(), subj, []byte(importSource))
			if err != nil || p.Definition == nil || p.SourceUUID == nil {
				t.Fatalf("preview: %+v, %v", p, err)
			}
			s, ready, release := pausedEggs(t, w.p, tc.pause)
			version := int64(1)
			errConfirm, errDelete := raceNodeLock(t, w.p, ready, release,
				func() error {
					_, _, err := s.Confirm(context.Background(), subj, p.ID, eggs.ConfirmInput{TargetEggID: &w.eggA, ExpectedVersion: &version})
					return err
				},
				func() error { return deleteAccount(w.p, user) })
			if errDelete != nil {
				t.Fatalf("account deletion: %v (confirmation: %v)", errDelete, errConfirm)
			}
			imported := 1
			if tc.gone {
				imported = 0
				if problem.CodeOf(errConfirm) != apierrors.NotFound {
					t.Errorf("confirmation without its preview: %v, want %s", errConfirm, apierrors.NotFound)
				}
			} else if errConfirm != nil {
				t.Errorf("confirmation: %v", errConfirm)
			}
			if n := w.count("SELECT count(*) FROM eggs.eggs WHERE id = $1 AND source_uuid = $2", w.eggA, *p.SourceUUID); n != imported {
				t.Errorf("%d eggs with the source UUID of the import, want %d", n, imported)
			}
			if n := w.count("SELECT count(*) FROM eggs.import_previews"); n != 0 {
				t.Errorf("%d previews left, want 0", n)
			}
		})
	}
}

// A new preview refers to the user and counts under the quota row of the user,
// which the deletion of the account deletes after the user.
// Task: TASK-0641 AC-01
func TestImportPreviewVersusAccountDeletionLockOrder(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, pause string
		gone        bool // the deletion is first, so there is no user to refer to
	}{
		{"before the preview", insertPreview, true},
		{"before the quota row", lockQuotaRow, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w := newMW(t)
			user := w.p.CreateUser("second", true)
			subj := authz.Subject{UserID: user.ID, RootAdmin: true}
			// The quota row exists since the first preview.
			if _, err := w.p.App.Eggs.ImportContent(t.Context(), subj, []byte(importSource)); err != nil {
				t.Fatal(err)
			}
			s, ready, release := pausedEggs(t, w.p, tc.pause)
			errPreview, errDelete := raceNodeLock(t, w.p, ready, release,
				func() error {
					_, err := s.ImportContent(context.Background(), subj, []byte(importSource))
					return err
				},
				func() error { return deleteAccount(w.p, user) })
			if errDelete != nil || (errPreview != nil) != tc.gone {
				t.Fatalf("preview: %v, account deletion: %v", errPreview, errDelete)
			}
			if n := w.count("SELECT count(*) FROM eggs.import_previews") + w.count("SELECT count(*) FROM eggs.import_quota"); n != 0 {
				t.Errorf("%d previews and quota rows left, want 0", n)
			}
		})
	}
}

// The commit writes the transfer twice. PostgreSQL then checks its foreign
// keys again, so it needs the user who requested the transfer. It also locks
// the server.
// Task: TASK-0641 AC-01
func TestTransferVersusAccountDeletionLockOrder(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, pause string
		member      bool // the requester is a member of the server
	}{
		{"requester", startCommitting, false},
		{"server of the requester", lockServer, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w := newTW(t)
			user := w.p.CreateUser("second", true)
			if tc.member {
				w.member(w.srv, user)
			}
			id := w.mustStart()
			w.exec("UPDATE servers.transfers SET state = 'verified', requested_by = $2 WHERE id = $1", id, user.ID)
			s, ready, release := pausedService(t, w.p, tc.pause)
			errTransfer, errDelete := raceNodeLock(t, w.p, ready, release,
				func() error { return s.Advance(context.Background(), id) },
				func() error { return deleteAccount(w.p, user) })
			if errTransfer != nil || errDelete != nil {
				t.Fatalf("transfer: %v, account deletion: %v", errTransfer, errDelete)
			}
			w.wantState("commit", id, servers.TransferCommitting)
			if n := w.n("SELECT count(*) FROM servers.transfers WHERE id = $1 AND requested_by IS NULL", id); n != 1 {
				t.Error("the transfer still names the deleted requester")
			}
		})
	}
}

// A decommission ends the transfers of its node and locks their servers.
// Task: TASK-0641 AC-01
func TestDecommissionVersusTransferRequesterLockOrder(t *testing.T) {
	t.Parallel()
	w := newTW(t)
	user := w.p.CreateUser("second", true)
	w.member(w.srv, user)
	id := w.mustStart()
	w.exec("UPDATE servers.transfers SET requested_by = $2 WHERE id = $1", id, user.ID)
	lose(w.p)
	s, ready, release := pausedService(t, w.p, lockServer)
	errDecommission, errDelete := raceNodeLock(t, w.p, ready, release,
		func() error {
			_, err := s.DecommissionNode(context.Background(), authz.Subject{UserID: w.root.ID, RootAdmin: true}, w.dst.NodeID, "target", true)
			return err
		},
		func() error { return deleteAccount(w.p, user) })
	if errDecommission != nil || errDelete != nil {
		t.Fatalf("decommission: %v, account deletion: %v", errDecommission, errDelete)
	}
	w.wantState("decommission", id, servers.TransferCanceling)
	if n := w.n("SELECT count(*) FROM servers.transfers WHERE id = $1 AND requested_by IS NULL", id); n != 1 {
		t.Error("the transfer still names the deleted requester")
	}
}

// A batch holds several transfers of one requester. The deletion of the
// account reaches them in no order.
// Task: TASK-0641 AC-01
func TestTransferBatchVersusAccountDeletionLockOrder(t *testing.T) {
	t.Parallel()
	w := newTW(t)
	user := w.p.CreateUser("second", true)
	batch, now := ids.New(ids.TransferBatch), w.p.Clock.Now()
	w.exec(`INSERT INTO servers.transfer_batches(id,target_node_id,requested_by,created_at) VALUES($1,$2,$3,$4)`, batch, w.dst.NodeID, user.ID, now)
	var first string
	for _, srv := range []string{w.srv, w.server(w.src.NodeID, w.allocID(w.src.NodeID, 25566))} {
		id := ids.New(ids.Transfer)
		w.exec(`INSERT INTO servers.transfers(id,server_id,source_node_id,target_node_id,batch_id,requested_by,state,take_node_local_repository,start_on_completion,created_at)
 VALUES($1,$2,$3,$4,$5,$6,'pending',false,false,$7)`, id, srv, w.src.NodeID, w.dst.NodeID, batch, user.ID, now)
		if first == "" {
			first = id
		}
	}
	// The new version of the first row is behind the second row.
	w.exec(`UPDATE servers.transfers SET phase = NULL WHERE id = $1`, first)
	// The event of the first cancel, before the second transfer is reached.
	s, ready, release := pausedService(t, w.p, "-- name: InsertEvent ")
	errCancel, errDelete := raceNodeLock(t, w.p, ready, release,
		func() error {
			_, err := s.CancelBatch(context.Background(), authz.Subject{UserID: w.root.ID, RootAdmin: true}, batch)
			return err
		},
		func() error { return deleteAccount(w.p, user) })
	if errCancel != nil || errDelete != nil {
		t.Fatalf("batch cancel: %v, account deletion: %v", errCancel, errDelete)
	}
	if n := w.n("SELECT count(*) FROM servers.transfers WHERE batch_id = $1 AND state = 'canceling' AND requested_by IS NULL", batch); n != 2 {
		t.Errorf("%d canceled transfers without a requester, want 2", n)
	}
}

// startBatch moves every server to the target; the IDs are in descending order.
func startBatch(ctx context.Context, w *tw, s *servers.Service, subj authz.Subject, key *string) (servers.CreateResult, error) {
	in := servers.BatchInput{TargetNodeID: w.dst.NodeID}
	rows, err := w.p.Pool.Query(ctx, "SELECT id FROM servers.servers ORDER BY id DESC")
	if err != nil {
		return servers.CreateResult{}, err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return servers.CreateResult{}, err
		}
		in.ServerIDs = append(in.ServerIDs, id)
	}
	if err := rows.Err(); err != nil {
		return servers.CreateResult{}, err
	}
	res, err := s.CreateBatch(ctx, subj, in, key, func(b servers.Batch) ([]byte, error) { return json.Marshal(b.ID) })
	return servers.CreateResult(res), err
}

// The rows of a batch name the requester, so its creation locks the user. The
// requester is a member of one of the servers.
// Task: TASK-0641 AC-01
func TestTransferBatchCreateVersusAccountDeletionLockOrder(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, pause string
		nth         int64
		gone        bool // the deletion is first, so there is no requester to refer to
	}{
		{"before the servers", lockServer, 1, true},
		{"before the second server", lockServer, 2, true},
		{"with the transfers", "INSERT INTO servers.transfers ", 2, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w := newTW(t)
			second := w.server(w.src.NodeID, w.allocID(w.src.NodeID, 25566))
			user := w.p.CreateUser("second", true)
			w.member(second, user)
			s, ready, release := pausedServiceAt(t, w.p, tc.pause, tc.nth)
			errBatch, errDelete := raceNodeLock(t, w.p, ready, release,
				func() error {
					_, err := startBatch(context.Background(), w, s, authz.Subject{UserID: user.ID, RootAdmin: true}, nil)
					return err
				},
				func() error { return deleteAccount(w.p, user) })
			if errDelete != nil {
				t.Fatalf("account deletion: %v (batch: %v)", errDelete, errBatch)
			}
			want := 2
			if tc.gone {
				want = 0
			}
			if (errBatch != nil) != tc.gone {
				t.Errorf("batch: %v", errBatch)
			}
			if n := w.n("SELECT count(*) FROM servers.transfers WHERE requested_by IS NULL"); n != want {
				t.Errorf("%d transfers without a requester, want %d", n, want)
			}
		})
	}
}
