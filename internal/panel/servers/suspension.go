package servers

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"

	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/servers/store"
	"github.com/halvo/halvo/internal/shared/ids"
)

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
				// Like Hello's non-key UPDATE, this serializes reconcilers
				// while allowing the node FK KEY SHARE of a manual stop/kill
				// already holding the server row to finish. FOR UPDATE here
				// would form a node -> server -> node lock cycle.
				var lockedNode string
				if err := tx.QueryRow(ctx, `SELECT id FROM infra.nodes WHERE id = $1 FOR NO KEY UPDATE`, nodeID).Scan(&lockedNode); err != nil {
					return dbErr("lock suspension node", err)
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
