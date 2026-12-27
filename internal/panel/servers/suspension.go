package servers

import (
	"context"
	"errors"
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
			out = SuspensionResult{Suspended: suspended, Generation: cur.Generation}
			return nil
		}
		if out, err = s.writeSuspension(ctx, tx, subj, cur, suspended); err != nil {
			return err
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
	if open, err := s.openUpdate(ctx, tx, cur.ID); err != nil {
		return false, err
	} else if open {
		return false, problem.New(apierrors.ServerBusy, "A resource update of this server is still open; retry when it has finished.")
	}
	return true, nil
}

// writeSuspension writes the state that checkSuspension allowed for the locked
// server cur: the revocation, the stop command and the event of the server.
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
	out := SuspensionResult{Suspended: suspended, Generation: gen}
	if !suspended {
		return out, s.recordAdmin(ctx, tx, subj, cur.ID, genactivity.AdminServerUnsuspend, map[string]any{}, serverSubject(cur.ID))
	}
	if err := s.revoke(ctx, tx, cur.ID); err != nil {
		return SuspensionResult{}, err
	}
	if cur.RuntimeState != "offline" {
		cmdID := ids.New(ids.Command)
		cur.Generation = gen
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
