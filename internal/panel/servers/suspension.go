package servers

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	genactivity "github.com/halvo/halvo/gen/activity"
	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/activity"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/panel/servers/store"
	"github.com/halvo/halvo/internal/panel/servers/transferstate"
	"github.com/halvo/halvo/internal/shared/ids"
)

// SuspensionResult is SuspensionResult (D53).
type SuspensionResult struct {
	Suspended     bool
	Generation    int64
	StopCommandID *string
}

// SetSuspension suspends or unsuspends a server (D30, admin.servers.suspend).
// Suspend, in one transaction: suspended_at, generation + 1, RevokeServer
// (S-03) and a StopServer command unless the server is offline. Unsuspend:
// suspended_at cleared, generation + 1, nothing started. install_state is
// never touched (D29). A request for the current state changes nothing.
func (s *Service) SetSuspension(ctx context.Context, subj authz.Subject, serverID string, suspended bool) (SuspensionResult, error) {
	if err := s.adminServerCheck(ctx, subj, permissions.AdminServersSuspend, serverID); err != nil {
		return SuspensionResult{}, err
	}
	if _, err := s.load(ctx, s.Pool, serverID); err != nil {
		return SuspensionResult{}, err
	}
	var out SuspensionResult
	err := db.InTx(ctx, s.Pool, func(tx pgx.Tx) error {
		cur, err := s.lockAndLoad(ctx, tx, serverID)
		if err != nil {
			return err
		}
		if err := s.recheckAdmin(ctx, tx, subj, cur, permissions.AdminServersSuspend); err != nil {
			return err
		}
		change, err := s.checkSuspension(ctx, tx, cur, suspended)
		if err != nil {
			return err
		}
		if !change {
			out = SuspensionResult{Suspended: suspended, Generation: cur.ConfigGeneration}
			return nil
		}
		if out, err = s.writeSuspension(ctx, tx, subj, cur, suspended); err != nil {
			return err
		}
		if suspended {
			if err := s.revoke(ctx, tx, serverID); err != nil {
				return err
			}
		}
		return s.runBeforeCommit(ctx, tx)
	})
	return out, err
}

// checkSuspension decides whether the locked server cur can take the state
// suspended. It writes nothing; change is false when cur has that state.
func (s *Service) checkSuspension(ctx context.Context, tx pgx.Tx, cur Server, suspended bool) (change bool, err error) {
	// SPEC-0011 D29: 409 server_transferring before any change.
	if err := transferstate.Conflict(ctx, tx, cur.ID); err != nil {
		return false, err
	}
	if cur.DeletionState != nil {
		return false, errDeleting
	}
	if (cur.SuspendedAt != nil) == suspended {
		return false, nil
	}
	// The generation bump would make an open resource update's success
	// outdated (as an egg update, SPEC-0004 D88).
	if _, open, err := s.openUpdate(ctx, tx, cur.ID); err != nil {
		return false, err
	} else if open {
		return false, problem.New(apierrors.ServerBusy, "A resource update of this server is still open; retry when it has finished.")
	}
	return true, nil
}

// writeSuspension writes the state that checkSuspension allowed for the locked
// server cur, with the stop command and the event of the server. The caller
// revokes the access to a suspended server (S-03) as its last write, because
// that takes the revocation head.
func (s *Service) writeSuspension(ctx context.Context, tx pgx.Tx, subj authz.Subject, cur Server, suspended bool) (SuspensionResult, error) {
	now := s.Clock.Now()
	var at *time.Time
	if suspended {
		at = &now
	}
	q := store.New(tx)
	gen, err := q.SetSuspended(ctx, store.SetSuspendedParams{ID: cur.ID, SuspendedAt: at})
	if err != nil {
		return SuspensionResult{}, dbErr("set suspended", err)
	}
	out := SuspensionResult{Suspended: suspended, Generation: gen.ConfigGeneration}
	if !suspended {
		return out, s.recordAdmin(ctx, tx, subj, cur.ID, genactivity.AdminServerUnsuspend, map[string]any{}, serverSubject(cur.ID))
	}
	if cur.RuntimeState != "offline" {
		cmdID := ids.New(ids.Command)
		cur.Generation = gen.Generation
		if err := s.insertCommand(ctx, tx, cmdID, cur, ActionStop, now.Add(PowerExpiry), now); err != nil {
			return SuspensionResult{}, err
		}
		if err := q.SetLastCommand(ctx, store.SetLastCommandParams{ID: cur.ID, LastCommandID: &cmdID}); err != nil {
			return SuspensionResult{}, dbErr("set last command", err)
		}
		out.StopCommandID = &cmdID
	}
	// T-P07: the suspension's stop command, if one was queued.
	p, err := activity.Properties(genactivity.AdminServerSuspendProperties{CommandId: deref(out.StopCommandID)})
	if err != nil {
		return SuspensionResult{}, err
	}
	return out, s.recordAdmin(ctx, tx, subj, cur.ID, genactivity.AdminServerSuspend, p, serverSubject(cur.ID))
}

// MaxOwnerSuspension bounds one suspension of all servers of a user: its
// transaction holds the revocation head while it revokes each of them.
const MaxOwnerSuspension = 1000

// errOwnedChanged: the servers of the user changed between the read that named
// the locks and the lock of the user row; the transaction starts again.
var errOwnedChanged = errors.New("servers: servers of the owner changed")

// errOwnedForbidden names no server: the caller may not see the one it is about.
var errOwnedForbidden = problem.New(apierrors.Forbidden, "You lack the permission to suspend servers on every node of this user's servers.")

// ownedAttempts bounds the restarts of errOwnedChanged.
const ownedAttempts = 3

// SetOwnerSuspension suspends or unsuspends every server that ownerID owns
// (TASK-0545, setAdminUserServersSuspension) by the rules of SetSuspension. One
// transaction decides and writes: every check of every server comes before the
// first write, so one refused server (in a transfer, in a deletion or with an
// open resource update) refuses the call, and the answer names it. A server
// that has the requested state is not touched and refuses nothing, so a repeated
// call succeeds and changes nothing. Each changed server records its own event,
// and admin:user.servers-suspension counts them.
//
// authorize is the decision of the auth module about the caller and the owner
// (auth.Admin.ServersSuspension); it locks both accounts. admin.servers.suspend
// is checked here, on the locked node of every server.
//
// Lock order (internal/panel/doc.go): the nodes FOR SHARE, the install and last
// commands and the primary allocations of the servers FOR KEY SHARE, the
// servers FOR UPDATE, each kind in ID order, then the accounts, and the
// revocation head last. The commands and the allocations are rows that the
// second update of a server reaches through its foreign keys, and their holder
// can wait for one of these servers (a command result, a node power action).
// Who holds a server and then waits for a command or an allocation (Hello, a
// transfer step, a client's new allocation) holds the node with LockNode, so
// the shared node rows keep it out: those of the servers and those of their
// commands, because a server keeps the install command of a node it has left.
// The update reaches the eggs too, but an egg update does not exclude that key
// share, and an egg must not be locked before its servers. A server is created
// for the owner, or given to them, only with their user row FOR KEY SHARE: one
// that committed before the lock is found by the second read and starts the
// transaction again, a later one waits and keeps its own state.
func (s *Service) SetOwnerSuspension(ctx context.Context, subj authz.Subject, ownerID string, suspended bool, authorize func(ctx context.Context, tx pgx.Tx) error) error {
	if authorize == nil {
		return errors.New("servers: no account decision; refusing a suspension of all servers of a user")
	}
	for range ownedAttempts {
		err := db.InTx(ctx, s.Pool, func(tx pgx.Tx) error {
			return s.setOwnerSuspension(ctx, tx, subj, ownerID, suspended, authorize)
		})
		if !errors.Is(err, errOwnedChanged) {
			return err
		}
	}
	return problem.New(apierrors.Conflict, "The servers of the user changed meanwhile; retry.")
}

func (s *Service) setOwnerSuspension(ctx context.Context, tx pgx.Tx, subj authz.Subject, ownerID string, suspended bool, authorize func(ctx context.Context, tx pgx.Tx) error) error {
	owned, err := ownedServers(ctx, tx, ownerID)
	if err != nil {
		return err
	}
	tooMany := len(owned) > MaxOwnerSuspension
	if !tooMany {
		if err := s.lockOwnedServers(ctx, tx, owned); err != nil {
			return err
		}
	}
	// Decided after the last wait for a lock.
	if err := authorize(ctx, tx); err != nil {
		return err
	}
	if tooMany {
		return problem.New(apierrors.Conflict, fmt.Sprintf("The user owns more than %d servers.", MaxOwnerSuspension))
	}
	if now, err := ownedServers(ctx, tx, ownerID); err != nil {
		return err
	} else if !slices.Equal(owned, now) {
		return errOwnedChanged
	}
	list := make([]Server, 0, len(owned))
	for _, o := range owned {
		cur, err := s.load(ctx, tx, o.ID)
		if err != nil {
			return err
		}
		if err := s.recheckAdmin(ctx, tx, subj, cur, permissions.AdminServersSuspend); err != nil {
			if code := problem.CodeOf(err); code == apierrors.Forbidden || code == apierrors.NotFound {
				return errOwnedForbidden
			}
			return err
		}
		list = append(list, cur)
	}
	list = slices.DeleteFunc(list, func(cur Server) bool { return (cur.SuspendedAt != nil) == suspended })
	for _, cur := range list {
		if _, err := s.checkSuspension(ctx, tx, cur, suspended); err != nil {
			return refusedTarget(cur.ID, true, err)
		}
	}
	if len(list) == 0 {
		return nil
	}
	for _, cur := range list {
		if _, err := s.writeSuspension(ctx, tx, subj, cur, suspended); err != nil {
			return err
		}
	}
	p, err := activity.Properties(genactivity.AdminUserServersSuspensionProperties{Suspended: suspended, Count: int64(len(list))})
	if err != nil {
		return err
	}
	if err := s.recordAdmin(ctx, tx, subj, "", genactivity.AdminUserServersSuspension, p, subject("user", ownerID)); err != nil {
		return err
	}
	if suspended {
		// After every other write: each sign-out and password change of the
		// panel waits for the head from the first revocation to the commit.
		for _, cur := range list {
			if err := s.revoke(ctx, tx, cur.ID); err != nil {
				return err
			}
		}
	}
	return s.runBeforeCommit(ctx, tx)
}

// ownedServer is a server of a user with the rows that its second update
// reaches through foreign keys, and the nodes of its commands ("" for none).
type ownedServer struct {
	ID, NodeID, InstallCommandID, InstallNodeID, LastCommandID, LastNodeID, AllocationID string
}

func ownedServers(ctx context.Context, tx pgx.Tx, ownerID string) ([]ownedServer, error) {
	rows, err := tx.Query(ctx, `SELECT s.id, s.node_id, coalesce(i.id, ''), coalesce(i.node_id, ''), coalesce(l.id, ''), coalesce(l.node_id, ''), coalesce(s.primary_allocation_id, '')
 FROM servers.servers s
 LEFT JOIN servers.commands i ON i.id = s.install_command_id
 LEFT JOIN servers.commands l ON l.id = s.last_command_id
 WHERE s.owner_id = $1 ORDER BY s.id LIMIT $2`, ownerID, MaxOwnerSuspension+1)
	if err != nil {
		return nil, dbErr("servers of owner", err)
	}
	list, err := pgx.CollectRows(rows, pgx.RowToStructByPos[ownedServer])
	if err != nil {
		return nil, dbErr("servers of owner", err)
	}
	return list, nil
}

func (s *Service) lockOwnedServers(ctx context.Context, tx pgx.Tx, list []ownedServer) error {
	nodes := make([]string, 0, len(list))
	for _, o := range list {
		for _, id := range []string{o.NodeID, o.InstallNodeID, o.LastNodeID} {
			if id != "" {
				nodes = append(nodes, id)
			}
		}
	}
	if err := s.Infra.LockNodesShare(ctx, tx, nodes); err != nil {
		return dbErr("lock nodes of owner", err)
	}
	for _, l := range []struct {
		sql string
		ids func(o ownedServer) []string
	}{
		{`SELECT id FROM servers.commands WHERE id = ANY ($1) ORDER BY id FOR KEY SHARE`, func(o ownedServer) []string { return []string{o.InstallCommandID, o.LastCommandID} }},
		{`SELECT id FROM infra.allocations WHERE id = ANY ($1) ORDER BY id FOR KEY SHARE`, func(o ownedServer) []string { return []string{o.AllocationID} }},
		{`SELECT id FROM servers.servers WHERE id = ANY ($1) ORDER BY id FOR UPDATE`, func(o ownedServer) []string { return []string{o.ID} }},
	} {
		keys := make([]string, 0, len(list))
		for _, o := range list {
			keys = append(keys, l.ids(o)...)
		}
		if _, err := tx.Exec(ctx, l.sql, keys); err != nil {
			return dbErr("lock servers of owner", err)
		}
	}
	return nil
}

// recheckPower preserves the suspended resource for authz.Check. D76 permits
// only manual root-admin stop/kill to pass the suspension gate; fresh grants
// and the deletion/visibility gates still apply on the locked server.
func (s *Service) recheckPower(ctx context.Context, tx pgx.Tx, subj authz.Subject, cur Server, perm permissions.Permission, suspendedStop bool) error {
	c := s.lockedCheck(ctx, tx)
	res := cur.resource()
	switch err := c.check(subj, permissions.ServerDetailsRead, res); {
	case errors.Is(err, authz.ErrDenied):
		return errNotFound
	case err != nil:
		return err
	}
	if cur.DeletionState != nil {
		return errNotFound
	}
	if cur.SuspendedAt != nil && !suspendedStop {
		return errSuspended
	}
	return denied(c.check(subj, perm, res))
}

// reconcileSuspensions runs after the Hello observations, or under an exclusive
// node lock in Sweep. Only a confirmed offline state settles the desired stop:
// unknown/stopping can otherwise hide a live container after a partition. As
// with deletions, retries use new command IDs and the transactional outbox.
func (s *Service) reconcileSuspensions(ctx context.Context, tx pgx.Tx, nodeID string) (int, error) {
	now := s.Clock.Now()
	rows, err := tx.Query(ctx, `SELECT s.id FROM servers.servers s
 WHERE s.node_id = $1 AND s.suspended_at IS NOT NULL
 AND s.deletion_state IS NULL AND s.runtime_state <> 'offline'
 AND NOT EXISTS (SELECT 1 FROM servers.commands c WHERE c.server_id = s.id
   AND c.action IN ('stop', 'kill') AND (c.status = 'accepted'
     OR (c.status IN ('pending', 'sent') AND c.expires_at > $2)))
 ORDER BY s.id LIMIT $3`, nodeID, now, MaxReconcilePerHello)
	if err != nil {
		return 0, dbErr("suspension candidates", err)
	}
	candidates, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return 0, dbErr("suspension candidates", err)
	}
	n := 0
	for _, id := range candidates {
		// Power and suspension take the server lock too. Re-read both the
		// desired state and open commands after waiting, so unsuspension or a
		// concurrent manual stop/kill cannot race the candidate scan.
		if _, err := store.New(tx).LockServerOfNode(ctx, store.LockServerOfNodeParams{ID: id, NodeID: nodeID}); err != nil {
			if db.IsNoRows(err) {
				continue
			}
			return 0, dbErr("lock suspended server", err)
		}
		srv, err := s.load(ctx, tx, id)
		if err != nil {
			return 0, err
		}
		if srv.SuspendedAt == nil || srv.DeletionState != nil || srv.RuntimeState == "offline" {
			continue
		}
		var open bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM servers.commands
 WHERE server_id = $1 AND action IN ('stop', 'kill') AND (status = 'accepted'
   OR (status IN ('pending', 'sent') AND expires_at > $2)))`, id, now).Scan(&open); err != nil {
			return 0, dbErr("open suspension stop", err)
		}
		if open {
			continue
		}
		cmdID := ids.New(ids.Command)
		if err := s.insertCommand(ctx, tx, cmdID, srv, ActionStop, now.Add(PowerExpiry), now); err != nil {
			return 0, err
		}
		if err := store.New(tx).SetLastCommand(ctx, store.SetLastCommandParams{ID: id, LastCommandID: &cmdID}); err != nil {
			return 0, dbErr("set suspension stop", err)
		}
		n++
	}
	return n, nil
}

// sweepSuspensions pages through nodes with suspended servers. Taking the same
// exclusive node lock as Hello serializes retries from both entry points.
func (s *Service) sweepSuspensions(ctx context.Context) error {
	after := ""
	for range SweepMaxPages {
		rows, err := s.Pool.Query(ctx, `SELECT DISTINCT node_id FROM servers.servers
 WHERE suspended_at IS NOT NULL AND deletion_state IS NULL
 AND runtime_state <> 'offline' AND node_id > $1 ORDER BY node_id LIMIT $2`, after, sweepPage)
		if err != nil {
			return dbErr("suspended nodes", err)
		}
		nodes, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return dbErr("suspended nodes", err)
		}
		for _, nodeID := range nodes {
			if err := db.InTx(ctx, s.Pool, func(tx pgx.Tx) error {
				if err := s.Infra.LockNode(ctx, tx, nodeID); err != nil {
					return err
				}
				_, err := s.reconcileSuspensions(ctx, tx, nodeID)
				return err
			}); err != nil {
				return err
			}
		}
		if len(nodes) < sweepPage {
			return nil
		}
		after = nodes[len(nodes)-1]
	}
	return nil
}
