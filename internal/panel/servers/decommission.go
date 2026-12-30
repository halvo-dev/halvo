package servers

import (
	"context"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	genactivity "github.com/halvo/halvo/gen/activity"
	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/activity"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/infra"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/platform/nodescope"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/panel/servers/store"
	"github.com/halvo/halvo/internal/panel/servers/transferstate"
	"github.com/halvo/halvo/internal/shared/ids"
)

// Node decommission and deletion (SPEC-0006 D114, SPEC-0011 D50,
// TASK-0218, audit F-02). A node whose host is permanently gone never
// answers again, so nothing that waits for it can finish: its servers'
// deletions, its transfers' cleanup records, and therefore its owners'
// account deletions and the node row itself. The decommission ends all of
// that panel-side in one transaction; the node can be deleted afterwards.

// NodeBackups is the backup module's side of a decommission and a node
// deletion (backups.Service); without it nothing of the backups is touched.
type NodeBackups interface {
	NodeLocalRestoredServersTx(ctx context.Context, tx pgx.Tx, node string) ([]string, error)
	ForgetNodeLocalRepositoriesTx(ctx context.Context, tx pgx.Tx, node string) (int, error)
	NodeRepositoryCountTx(ctx context.Context, tx pgx.Tx, node string) (int, error)
	ForgetNodeTx(ctx context.Context, tx pgx.Tx, node string) error
}

// DecommissionResult counts what one decommission did.
type DecommissionResult struct {
	NodeID string
	// Purged servers are gone; Waiting ones are purged once another node
	// confirmed a transfer cleanup (purgeAfterCleanups); Kept ones move back
	// to their transfer's source by a revert.
	Purged, Waiting, Kept int
	// Transfers counts the node's cleanup records finished with node_lost
	// and the transfers ended or reverted.
	Transfers int
	// LocalLost counts the forgotten node-local repositories.
	LocalLost int
	// Updates counts the open resource updates ended as lost.
	Updates int
}

var (
	errDecommissionConfirm = problem.Validation(problem.Field("/confirm_name", apierrors.ValidationFailed))
	errNodeChanged         = problem.New(apierrors.Conflict, "A transfer of the node changed meanwhile; retry.")
)

func (s *Service) nodeBackups() NodeBackups {
	nb, _ := s.Backups.(NodeBackups)
	return nb
}

// DecommissionNode decommissions nodeID (decommissionNode; the route needs
// a human root admin in sudo mode, the service admin.nodes.manage on every
// node, S-01). confirmName must equal the node's name. In one transaction,
// with every node row it touches locked in ID order and then every server
// (lockForPurge): the fence (infra.FenceNodeTx: refused while online), the
// node's transfers, then every server of the node purged in the deletion
// order of D45 (revocation, databases orphaned, repositories kept or deleted
// per keepBackups), the open updates of the servers that have left the node
// ended (loseUpdatesOfMovedServers), the node-local repositories forgotten,
// and admin:node.decommission.
func (s *Service) DecommissionNode(ctx context.Context, subj authz.Subject, nodeID, confirmName string, keepBackups bool) (DecommissionResult, error) {
	if err := adminDecision(nodescope.Independent(ctx, s.Authz, subj, permissions.AdminNodesManage)); err != nil {
		return DecommissionResult{}, err
	}
	node, err := s.Infra.GetNode(ctx, nil, nodeID)
	if err != nil {
		return DecommissionResult{}, err
	}
	if confirmName != node.Name {
		return DecommissionResult{}, errDecommissionConfirm
	}
	others, err := decommissionPeers(ctx, s.Pool, nodeID)
	if err != nil {
		return DecommissionResult{}, err
	}
	res := DecommissionResult{NodeID: nodeID}
	err = db.InTx(ctx, s.Pool, func(tx pgx.Tx) error {
		res = DecommissionResult{NodeID: nodeID}
		// Lock order (doc.go): node rows in ID order, then allocations, then
		// servers; the fence re-locks the node's own row.
		locks := append(slices.Clone(others), nodeID)
		slices.Sort(locks)
		for _, id := range slices.Compact(locks) {
			if err := s.Infra.LockNode(ctx, tx, id); err != nil {
				return err
			}
		}
		peers, err := decommissionPeers(ctx, tx, nodeID)
		if err != nil {
			return err
		}
		for _, p := range peers {
			if !slices.Contains(locks, p) {
				return errNodeChanged
			}
		}
		// The fence rotates the credentials of the node's repositories, and
		// these rows come after the servers.
		if err := s.lockForPurge(ctx, tx, nodeID); err != nil {
			return err
		}
		fenced, err := s.Infra.FenceNodeTx(ctx, tx, nodeID)
		if err != nil {
			return err
		}
		if fenced.Name != confirmName {
			return errDecommissionConfirm
		}
		if err := s.finishNodeTransfers(ctx, tx, nodeID, &res); err != nil {
			return err
		}
		if err := s.purgeNodeServers(ctx, tx, nodeID, keepBackups, &res); err != nil {
			return err
		}
		if err := s.loseUpdatesOfMovedServers(ctx, tx, nodeID, &res); err != nil {
			return err
		}
		if nb := s.nodeBackups(); nb != nil {
			if res.LocalLost, err = nb.ForgetNodeLocalRepositoriesTx(ctx, tx, nodeID); err != nil {
				return err
			}
		}
		p, err := activity.Properties(genactivity.AdminNodeDecommissionProperties{ServersPurged: int64(res.Purged),
			TransfersFinished: int64(res.Transfers), NodeLocalRepositoriesLost: int64(res.LocalLost)})
		if err != nil {
			return err
		}
		return s.record(ctx, tx, activity.With(activity.Origin(ctx, subj), genactivity.AdminNodeDecommission, p, subject("node", nodeID)))
	})
	if err != nil {
		return DecommissionResult{}, err
	}
	s.Infra.AfterFence(nodeID)
	s.Logger.InfoContext(ctx, "node decommissioned", "node_id", nodeID, "servers_purged", res.Purged,
		"servers_waiting", res.Waiting, "servers_kept", res.Kept, "transfers", res.Transfers, "node_local_repositories_lost", res.LocalLost, "updates_lost", res.Updates)
	return res, nil
}

// decommissionPeers returns, in ID order, the other nodes whose rows a
// decommission of nodeID changes: the other node of every transfer that is not
// terminal, and the node of every server that has left with an open update,
// whose cores there become free.
func decommissionPeers(ctx context.Context, q db.DBTX, nodeID string) ([]string, error) {
	rows, err := q.Query(ctx, `SELECT CASE WHEN source_node_id=$1 THEN target_node_id ELSE source_node_id END AS peer
 FROM servers.transfers WHERE `+openNodeTransfers+`
 UNION SELECT node_id FROM servers.servers WHERE id IN (`+movedWithOpenUpdate+`) ORDER BY peer`, nodeID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// openNodeTransfers selects the transfers of the node $1 that are not terminal.
const openNodeTransfers = `(source_node_id=$1 OR target_node_id=$1) AND state NOT IN ` + transferstate.Terminal

// movedWithOpenUpdate selects the servers on another node that still have an
// open resource update of the node $1.
const movedWithOpenUpdate = `SELECT u.server_id FROM servers.resource_updates u JOIN servers.servers m ON m.id=u.server_id
 WHERE u.node_id=$1 AND u.state IN ('pending', 'uncertain') AND m.node_id<>$1`

// finishNodeTransfers is SPEC-0011 D50 inside the decommission (the node is
// fenced and decommissioned already, so every cleanup record of it created
// from now on is done at once, ensureCleanup): a transfer before its commit
// ends failed (node_offline) with both cleanup records created, so the
// living node still gets its CancelTransfer; a commit on the lost target
// (committing or commit_failed) is reverted to the source; every open
// cleanup record of the node is done with result node_lost; every affected
// transfer is woken.
//
// The caller holds the servers of the node and of these transfers
// (lockForPurge). The transfer rows come after them, because the deletion of a
// requester's account holds the servers of its memberships when it reaches
// them. No transfer of the node starts or ends meanwhile: both need the node
// row.
func (s *Service) finishNodeTransfers(ctx context.Context, tx pgx.Tx, nodeID string, res *DecommissionResult) error {
	list, err := lockTransfers(ctx, tx, openNodeTransfers, nodeID)
	if err != nil {
		return err
	}
	now := s.Clock.Now()
	code := string(apierrors.NodeOffline)
	for i := range list {
		t := &list[i]
		switch {
		case beforeCommitting(t.State):
			if err := s.beginCancel(ctx, tx, t, TransferFailed, &code); err != nil {
				return err
			}
			if err := s.ensureCleanup(ctx, tx, *t, t.TargetNodeID, CleanupCanceledTransfer, now); err != nil {
				return err
			}
			if err := s.ensureCleanup(ctx, tx, *t, t.SourceNodeID, CleanupCanceledTransfer, now); err != nil {
				return err
			}
			res.Transfers++
		case (t.State == TransferCommitting || t.State == TransferCommitFailed) && t.TargetNodeID == nodeID:
			if _, err := tx.Exec(ctx, `UPDATE servers.transfers SET state='reverting', next_step_at=NULL WHERE id=$1`, t.ID); err != nil {
				return err
			}
			t.State = TransferReverting
			if err := s.wake(ctx, tx, t.ID); err != nil {
				return err
			}
			res.Transfers++
		}
	}
	done, err := tx.Query(ctx, `UPDATE servers.transfer_cleanups SET done_at=$2, result='node_lost', retry_at=NULL
 WHERE node_id=$1 AND done_at IS NULL RETURNING transfer_id`, nodeID, now)
	if err != nil {
		return err
	}
	woken, err := pgx.CollectRows(done, pgx.RowTo[string])
	if err != nil {
		return err
	}
	res.Transfers += len(woken)
	slices.Sort(woken)
	for _, id := range slices.Compact(woken) {
		if err := s.wake(ctx, tx, id); err != nil {
			return err
		}
	}
	return nil
}

// purgeNodeServers purges every server of the node panel-side (D45 order,
// purgeServer), except one that a revert moves back to its source. The caller
// holds the locks of lockForPurge for all of them.
func (s *Service) purgeNodeServers(ctx context.Context, tx pgx.Tx, nodeID string, keepBackups bool, res *DecommissionResult) error {
	rows, err := tx.Query(ctx, `SELECT s.id, EXISTS (SELECT 1 FROM servers.transfers t WHERE t.server_id=s.id AND t.state='reverting' AND t.target_node_id=$1)
 FROM servers.servers s WHERE s.node_id=$1 ORDER BY s.id`, nodeID)
	if err != nil {
		return err
	}
	type candidate struct {
		id        string
		reverting bool
	}
	list, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (candidate, error) {
		var c candidate
		return c, r.Scan(&c.id, &c.reverting)
	})
	if err != nil {
		return err
	}
	for _, c := range list {
		if c.reverting {
			res.Kept++
			continue
		}
		gone, err := s.purgeLostServer(ctx, tx, nodeID, c.id, keepBackups)
		if err != nil {
			return fmt.Errorf("servers: purge %s: %w", c.id, err)
		}
		if gone {
			res.Purged++
		} else {
			res.Waiting++
		}
	}
	return nil
}

// loseUpdatesOfMovedServers ends every open resource update of the node whose
// server has left it, as a Hello that no longer knows the command does
// (loseUpdate): the node never answers, so the server could not be changed
// again, and what the update reserved on its new node would stay taken. An
// update of a server that is still moving stays open. The caller holds the node
// rows (decommissionPeers) and the servers (lockForPurge).
func (s *Service) loseUpdatesOfMovedServers(ctx context.Context, tx pgx.Tx, nodeID string, res *DecommissionResult) error {
	rows, err := tx.Query(ctx, `SELECT command_id FROM servers.resource_updates
 WHERE node_id=$1 AND state IN ('pending', 'uncertain') AND server_id IN (`+movedWithOpenUpdate+`)
 AND server_id NOT IN (SELECT server_id FROM servers.transfers WHERE state NOT IN `+transferstate.Settled+`) ORDER BY command_id`, nodeID)
	if err != nil {
		return dbErr("open updates of moved servers", err)
	}
	open, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return dbErr("open updates of moved servers", err)
	}
	for _, id := range open {
		if err := s.loseUpdate(ctx, tx, nodeID, id); err != nil {
			return err
		}
	}
	res.Updates = len(open)
	return nil
}

// lockForPurge locks everything a decommission waits for on the servers of the
// node and of its open transfers, each kind in ID order (D37): their
// allocations (desired and held), the server rows, then their owners together
// with the requesters of the open transfers (lockTransfers), and at last the
// dedicated cores of these servers on every node. Among the server
// rows are those on another node that the decommission writes as well: with an
// open update of the node (loseUpdatesOfMovedServers), or restored from a
// node-local repository of the node (forgetting the repository).
//
// All of it comes before the first repository (the fence), before the first
// write that reaches a server through a foreign key (a cleanup command), and
// before the first purge, because that one takes the global revocation head,
// for which other holders of these rows wait: a suspension with its server
// row, a password change with its user row. The purge needs the owners FOR KEY SHARE (it
// updates a server row twice, doc.go). They come after the servers, because an
// account deletion locks the servers of its memberships before the user. The purge
// reaches the eggs the same way, but nobody holds an egg against a foreign key
// and waits for a server; an egg locked here, before the servers, would close
// a cycle with an import that changes the egg's source UUID.
func (s *Service) lockForPurge(ctx context.Context, tx pgx.Tx, nodeID string) error {
	rows, err := tx.Query(ctx, `SELECT id FROM servers.servers WHERE node_id=$1 OR id IN (SELECT server_id FROM servers.transfers WHERE `+openNodeTransfers+`) ORDER BY id`, nodeID)
	if err != nil {
		return err
	}
	serverIDs, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return err
	}
	if rows, err = tx.Query(ctx, movedWithOpenUpdate, nodeID); err != nil {
		return err
	}
	updated, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return err
	}
	var restored []string
	if nb := s.nodeBackups(); nb != nil {
		if restored, err = nb.NodeLocalRestoredServersTx(ctx, tx, nodeID); err != nil {
			return err
		}
	}
	var allocs []string
	for _, id := range serverIDs {
		desired, err := s.Infra.ServerAllocations(ctx, tx, id)
		if err != nil {
			return err
		}
		held, err := s.Infra.HeldBy(ctx, tx, id)
		if err != nil {
			return err
		}
		for _, a := range slices.Concat(desired, held) {
			allocs = append(allocs, a.ID)
		}
	}
	if _, err := s.Infra.LockAllocations(ctx, tx, allocs); err != nil {
		return err
	}
	q := store.New(tx)
	locks := slices.Concat(serverIDs, updated, restored)
	slices.Sort(locks)
	for _, id := range slices.Compact(locks) {
		if !slices.Contains(serverIDs, id) && !slices.Contains(updated, id) {
			// Its node row is not held, so it may be gone by now.
			if _, err := tx.Exec(ctx, `SELECT id FROM servers.servers WHERE id=$1 FOR NO KEY UPDATE`, id); err != nil {
				return dbErr("lock restored server", err)
			}
			continue
		}
		if _, err := q.LockServer(ctx, id); err != nil {
			return dbErr("lock server", err)
		}
	}
	if _, err := tx.Exec(ctx, `SELECT id FROM auth.users WHERE id IN (SELECT owner_id FROM servers.servers WHERE id = ANY($1)
 UNION ALL SELECT requested_by FROM servers.transfers WHERE server_id = ANY($1) AND state NOT IN `+transferstate.Terminal+`)
 ORDER BY id FOR KEY SHARE`, serverIDs); err != nil {
		return dbErr("lock owners and requesters", err)
	}
	_, err = lockServerCores(ctx, tx, slices.Concat(serverIDs, updated)...)
	return err
}

// purgeLostServer marks one server of a decommissioned node forced (its
// first deletion state revokes every session, S-03, and stores
// keepBackups; a server already deleting keeps its choice), queues its
// database drops and purges it at once. The caller holds the node row, the
// server's allocations and its row (lockForPurge). gone is false when the
// purge waits for another node's transfer cleanup.
func (s *Service) purgeLostServer(ctx context.Context, tx pgx.Tx, nodeID, serverID string, keepBackups bool) (bool, error) {
	cur, err := s.load(ctx, tx, serverID)
	if err != nil {
		return false, err
	}
	if cur.NodeID != nodeID {
		return true, nil
	}
	if cur.DeletionState == nil {
		if _, err := tx.Exec(ctx, `UPDATE servers.servers SET keep_backups=$2 WHERE id=$1`, cur.ID, keepBackups); err != nil {
			return false, err
		}
		if err := s.revoke(ctx, tx, cur.ID); err != nil {
			return false, err
		}
	}
	forced := DeletionForced
	if err := store.New(tx).SetDeletion(ctx, store.SetDeletionParams{ID: cur.ID, DeletionState: &forced, DeletionAttempts: cur.DeletionAttempts}); err != nil {
		return false, dbErr("set deletion", err)
	}
	if s.Databases != nil {
		if err := s.Databases.QueueServerDropsTx(ctx, tx, cur.ID); err != nil {
			return false, err
		}
	}
	if err := s.purgeServer(ctx, tx, nodeID, cur.ID); err != nil {
		return false, err
	}
	var exists bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM servers.servers WHERE id=$1)`, cur.ID).Scan(&exists); err != nil {
		return false, err
	}
	return !exists, nil
}

// forgetCommandsOfMovedServers clears the last and the install command of every
// server that has left the node but still names a command of it. The servers are
// locked in ID order first, like those of an egg, and each is written once, so
// its foreign keys are not checked again (doc.go).
func (s *Service) forgetCommandsOfMovedServers(ctx context.Context, tx pgx.Tx, nodeID string) error {
	rows, err := tx.Query(ctx, `SELECT id FROM servers.servers
 WHERE last_command_id IN (SELECT id FROM servers.commands WHERE node_id=$1)
    OR install_command_id IN (SELECT id FROM servers.commands WHERE node_id=$1)
 ORDER BY id FOR NO KEY UPDATE`, nodeID)
	if err != nil {
		return dbErr("lock moved servers", err)
	}
	moved, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return dbErr("lock moved servers", err)
	}
	_, err = tx.Exec(ctx, `UPDATE servers.servers s
 SET last_command_id=(SELECT id FROM servers.commands WHERE id=s.last_command_id AND node_id<>$1),
     install_command_id=(SELECT id FROM servers.commands WHERE id=s.install_command_id AND node_id<>$1)
 WHERE id=ANY($2)`, nodeID, moved)
	return dbErr2("forget commands", err)
}

// DeleteNode deletes nodeID (deleteNode; human root admin in sudo mode on
// the route, admin.nodes.manage on every node in the service, S-01). In one
// transaction under the node row: refused while the node is online and not
// decommissioned, while a server (a tombstone included) is on it, while a
// transfer that is not terminal names it, or while a backup repository is
// still bound to it; otherwise the node's commands, terminal transfers and
// transfer batches, its backup records and its own rows go
// (infra.DeleteNodeTx), and admin:node.delete is recorded.
func (s *Service) DeleteNode(ctx context.Context, subj authz.Subject, nodeID string) error {
	if err := adminDecision(nodescope.Independent(ctx, s.Authz, subj, permissions.AdminNodesManage)); err != nil {
		return err
	}
	if !ids.Valid(ids.Node, nodeID) {
		return infra.ErrNodeNotFound
	}
	err := db.InTx(ctx, s.Pool, func(tx pgx.Tx) error {
		node, err := s.Infra.LockNodeForDeleteTx(ctx, tx, nodeID)
		if err != nil {
			return err
		}
		var servers, transfers int
		if err := tx.QueryRow(ctx, `SELECT (SELECT count(*) FROM servers.servers WHERE node_id=$1),
 (SELECT count(*) FROM servers.transfers WHERE (source_node_id=$1 OR target_node_id=$1) AND state NOT IN ('done','failed','canceled','reverted'))`,
			nodeID).Scan(&servers, &transfers); err != nil {
			return err
		}
		if servers > 0 {
			return problem.New(apierrors.Conflict, fmt.Sprintf("%d servers are still on the node; decommission it first.", servers))
		}
		if transfers > 0 {
			return problem.New(apierrors.Conflict, fmt.Sprintf("%d transfers of the node are not finished yet; retry when they are.", transfers))
		}
		nb := s.nodeBackups()
		if nb != nil {
			n, err := nb.NodeRepositoryCountTx(ctx, tx, nodeID)
			if err != nil {
				return err
			}
			if n > 0 {
				return problem.New(apierrors.Conflict, fmt.Sprintf("%d backup repositories are still bound to the node; create servers from their backups or delete them first.", n))
			}
		}
		if err := s.Infra.LockNodeMountsTx(ctx, tx, nodeID); err != nil {
			return err
		}
		if err := s.forgetCommandsOfMovedServers(ctx, tx, nodeID); err != nil {
			return err
		}
		if _, err := lockTransfers(ctx, tx, `source_node_id=$1 OR target_node_id=$1`, nodeID); err != nil {
			return err
		}
		for _, stmt := range []string{
			`DELETE FROM servers.resource_updates WHERE node_id=$1 OR command_id IN (SELECT id FROM servers.commands WHERE node_id=$1)`,
			// The cores on this node and those on other nodes that one of its updates
			// reserved, locked at once in the order of doc.go. The update ended
			// without an answer, so its cores go like those of a failed one.
			`SELECT 1 FROM servers.dedicated_cores WHERE node_id=$1 OR pending_command_id IN (SELECT id FROM servers.commands WHERE node_id=$1) ORDER BY node_id, core_index FOR UPDATE`,
			`DELETE FROM servers.dedicated_cores WHERE node_id=$1`,
			`DELETE FROM servers.dedicated_cores WHERE NOT running AND pending_command_id IN (SELECT id FROM servers.commands WHERE node_id=$1)`,
			`UPDATE servers.dedicated_cores SET desired=false, pending_command_id=NULL WHERE pending_command_id IN (SELECT id FROM servers.commands WHERE node_id=$1)`,
			`DELETE FROM servers.commands WHERE node_id=$1`,
			`DELETE FROM servers.transfers WHERE source_node_id=$1 OR target_node_id=$1`,
			`DELETE FROM servers.transfer_batches WHERE target_node_id=$1`,
		} {
			if _, err := tx.Exec(ctx, stmt, nodeID); err != nil {
				return fmt.Errorf("servers: delete node rows: %w", err)
			}
		}
		if nb != nil {
			if err := nb.ForgetNodeTx(ctx, tx, nodeID); err != nil {
				return err
			}
		}
		return s.Infra.DeleteNodeTx(ctx, tx, subj, node)
	})
	if err != nil {
		return err
	}
	s.Infra.AfterFence(nodeID)
	return nil
}
