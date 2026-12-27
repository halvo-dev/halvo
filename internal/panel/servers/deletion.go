package servers

import (
	"context"
	"crypto/sha256"
	"errors"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	genactivity "github.com/halvo/halvo/gen/activity"
	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/activity"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/infra"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/panel/servers/store"
	"github.com/halvo/halvo/internal/panel/servers/transferstate"
	"github.com/halvo/halvo/internal/shared/ids"
)

// Deletion (SPEC-0005 D32, D44, D45, D49, D62). A normal delete marks the
// server pending, revokes and queues DeleteServer in one transaction; its
// allocations stay assigned until the daemon succeeds. A force delete
// releases the desired allocation holders and the subusers at once and
// keeps a tombstone (forced) with its running holds until the daemon
// confirms. A failed attempt is re-queued after 2^n minutes (n = failed
// attempts, at most 6 h) or at once on an admin retry; Hello and the
// command sweep queue a DeleteServer for every server in a deletion state
// without an open one, from the panel's records alone (D49).

// Deletion states as stored.
const (
	DeletionPending = "pending"
	DeletionFailed  = "failed"
	DeletionForced  = "forced"

	// DeleteExpiry is DeleteServer's expires_at (§ Limits).
	DeleteExpiry = 24 * time.Hour
	// MaxDeleteBackoff bounds the automatic re-queue (D62).
	MaxDeleteBackoff = 6 * time.Hour
	// MaxReconcilePerHello bounds the DeleteServer commands one Hello (or
	// one node of a sweep) queues (D49); the rest follow on the next sweep.
	MaxReconcilePerHello = 100
)

// DeleteBackoff is the wait before the automatic re-queue after n failed
// attempts: 2^n minutes, at most 6 hours (D62).
func DeleteBackoff(n int32) time.Duration {
	if n < 1 {
		return 0
	}
	if n > 9 { // 2^9 min > 6 h
		return MaxDeleteBackoff
	}
	return min(time.Duration(1<<n)*time.Minute, MaxDeleteBackoff)
}

// DeleteServer deletes a server (D32, admin.servers.delete) and returns the
// 202 body (stored for an Idempotency-Key replay). Normal on a server
// without a deletion state, or a failed one (the admin retry): pending and
// a new DeleteServer; on a pending one the open command is returned.
// force on any state but forced: forced, desired holders and subusers
// released at once, running holds kept; the open command is kept or a new
// one queued. A normal delete of a tombstone is 409 conflict.
func (s *Service) DeleteServer(ctx context.Context, subj authz.Subject, serverID string, force bool, idemKey *string,
	encode func(cmdID string) ([]byte, error),
	keepBackups ...bool,
) (CreateResult, error) {
	if err := s.adminServerCheck(ctx, subj, permissions.AdminServersDelete, serverID); err != nil {
		return CreateResult{}, err
	}
	ref, err := s.load(ctx, s.Pool, serverID)
	if err != nil {
		return CreateResult{}, err
	}
	keep := true
	if len(keepBackups) > 0 {
		keep = keepBackups[0]
	}
	reqHash := sha256.Sum256([]byte("deleteServer\x00" + serverID + "\x00" + map[bool]string{false: "0", true: "1"}[force] + "\x00" + map[bool]string{false: "0", true: "1"}[keep]))
	var res CreateResult
	err = db.InTx(ctx, s.Pool, func(tx pgx.Tx) error {
		// D37: node, (force) the server's allocations in ID order, server.
		var allocs []infra.Allocation
		var cur Server
		replay, err := s.withIdempotencyKey(ctx, tx, subj, idemKey, reqHash, func() (err error) {
			if force {
				if err = s.Infra.LockNode(ctx, tx, ref.NodeID); err != nil {
					return err
				}
				if allocs, err = s.lockServerAllocations(ctx, tx, ref.ID); err != nil {
					return err
				}
			} else if err = s.Infra.LockNodeShare(ctx, tx, ref.NodeID); err != nil {
				return err
			}
			if cur, err = s.lockAndLoad(ctx, tx, serverID); err != nil {
				return err
			}
			return lockUsers(ctx, tx, cur.OwnerID, subj.UserID) // the server is written more than once
		})
		if err != nil {
			return err
		}
		if replay != nil {
			res = *replay
			return errReplay
		}
		if err := s.recheckAdmin(ctx, tx, subj, cur, permissions.AdminServersDelete); err != nil {
			return err
		}
		// SPEC-0011 D29: 409 server_transferring before any change.
		if err := transferstate.Conflict(ctx, tx, cur.ID); err != nil {
			return err
		}
		if cur.NodeID != ref.NodeID {
			return problem.New(apierrors.Conflict, "The server moved; retry.")
		}
		q := store.New(tx)
		state := ""
		if cur.DeletionState != nil {
			state = *cur.DeletionState
		}
		if state == DeletionForced && !force {
			return problem.New(apierrors.Conflict, "The server is force-deleted already; repeat with force to retry.")
		}
		next := DeletionPending
		if force {
			next = DeletionForced
		}
		// D37: the subusers (authz.subusers) before the revocation head.
		if force && state != DeletionForced {
			if err := s.releaseForForce(ctx, tx, cur, allocs); err != nil {
				return err
			}
		}
		if state == "" {
			if _, err := tx.Exec(ctx, `UPDATE servers.servers SET keep_backups=$2 WHERE id=$1`, cur.ID, keep); err != nil {
				return err
			}
			// S-03, D19: the first transition into a deletion state revokes
			// every session of the server in this transaction.
			if err := s.revoke(ctx, tx, cur.ID); err != nil {
				return err
			}
		}
		open, err := q.OpenServerCommand(ctx, store.OpenServerCommandParams{ServerID: cur.ID, Action: ActionDelete})
		switch {
		case err == nil:
			// The open DeleteServer stays the attempt (D62: one window per
			// command ID).
		case db.IsNoRows(err):
			open = ids.New(ids.Command)
			now := s.Clock.Now()
			if err := s.insertCommand(ctx, tx, open, cur, ActionDelete, now.Add(DeleteExpiry), now); err != nil {
				return err
			}
		default:
			return dbErr("open delete command", err)
		}
		// SPEC-0007 D23: the databases' drops are queued with the deletion
		// (normal and force, every attempt; idempotent). They run in River,
		// outside this transaction.
		if s.Databases != nil {
			if err := s.Databases.QueueServerDropsTx(ctx, tx, cur.ID); err != nil {
				return err
			}
		}
		// An admin retry (normal or force) clears the backoff (D62); the
		// failed attempts keep counting until the deletion succeeds.
		if err := q.SetDeletion(ctx, store.SetDeletionParams{ID: cur.ID, DeletionState: &next,
			DeletionAttempts: cur.DeletionAttempts}); err != nil {
			return dbErr("set deletion", err)
		}
		p, err := activity.Properties(genactivity.AdminServerDeleteProperties{CommandId: open, Force: force})
		if err != nil {
			return err
		}
		if err := s.recordAdmin(ctx, tx, subj, cur.ID, genactivity.AdminServerDelete, p, serverSubject(cur.ID)); err != nil {
			return err
		}
		body, err := encode(open)
		if err != nil {
			return err
		}
		if err := s.storeIdempotency(ctx, tx, subj, idemKey, body); err != nil {
			return err
		}
		res = CreateResult{Body: body}
		return s.runBeforeCommit(ctx, tx)
	})
	if errors.Is(err, errReplay) {
		return res, nil
	}
	return res, err
}

// releaseForForce releases what a force delete frees at once (D32, D44,
// D45): the primary first, then every desired allocation (notes cleared; a
// pending or running hold becomes releasing and stays until the daemon
// confirms) and every subuser. allocs are the server's desired
// allocations, locked by the caller.
func (s *Service) releaseForForce(ctx context.Context, tx pgx.Tx, srv Server, allocs []infra.Allocation) error {
	remove := make([]string, 0, len(allocs))
	for _, a := range allocs {
		remove = append(remove, a.ID)
	}
	if err := s.applySet(ctx, tx, srv, nil, remove, nil); err != nil {
		return err
	}
	if s.Subusers == nil {
		return errNoSubusers
	}
	subs, err := s.Subusers.List(ctx, tx, srv.ID)
	if err != nil {
		return err
	}
	for _, sub := range subs {
		if err := s.Subusers.RemoveUser(ctx, tx, srv.ID, sub.UserID); err != nil {
			return err
		}
	}
	return nil
}

// deleteOutcome applies the terminal result of a DeleteServer command in
// the NodeLink transaction (node row held, the command row locked): success
// deletes the server (D32, D45 order: primary NULL, desired and running
// holders cleared, dependent rows, the server), a failure records the code
// and the backoff of the next automatic attempt (D62). Only a server of the
// node is touched (S-04).
func (s *Service) deleteOutcome(ctx context.Context, tx pgx.Tx, nodeID string, cmd store.LockCommandRow, code *string) error {
	q := store.New(tx)
	if code != nil {
		if _, err := q.LockServerOfNode(ctx, store.LockServerOfNodeParams{ID: cmd.ServerID, NodeID: nodeID}); err != nil {
			if db.IsNoRows(err) {
				return nil
			}
			return dbErr("lock server", err)
		}
		cur, err := s.load(ctx, tx, cmd.ServerID)
		if err != nil || cur.DeletionState == nil {
			return nil //nolint:nilerr // gone meanwhile or not deleting: nothing to record
		}
		attempts := cur.DeletionAttempts + 1
		retry := s.Clock.Now().Add(DeleteBackoff(attempts))
		state, errCode := *cur.DeletionState, (*string)(nil)
		if state != DeletionForced {
			state, errCode = DeletionFailed, code
		}
		if err := q.SetDeletion(ctx, store.SetDeletionParams{ID: cur.ID, DeletionState: &state, DeletionErrorCode: errCode,
			DeletionAttempts: attempts, DeletionRetryAt: &retry}); err != nil {
			return dbErr("set deletion", err)
		}
		return nil
	}
	return s.purgeServer(ctx, tx, nodeID, cmd.ServerID)
}

// purgeServer deletes a confirmed deleted server in the order of D45: its
// allocations (desired and held, ID order) are locked before the server
// row; the primary goes first, the desired holders and notes and every
// hold are cleared, then the dependent rows and the server row (variables,
// subusers and samples cascade).
func (s *Service) purgeServer(ctx context.Context, tx pgx.Tx, nodeID, serverID string) error {
	desired, err := s.Infra.ServerAllocations(ctx, tx, serverID)
	if err != nil {
		return err
	}
	held, err := s.Infra.HeldBy(ctx, tx, serverID)
	if err != nil {
		return err
	}
	lockIDs := make([]string, 0, len(desired)+len(held))
	for _, a := range slices.Concat(desired, held) {
		lockIDs = append(lockIDs, a.ID)
	}
	locked, err := s.Infra.LockAllocations(ctx, tx, lockIDs)
	if err != nil {
		return err
	}
	q := store.New(tx)
	if _, err := q.LockServerOfNode(ctx, store.LockServerOfNodeParams{ID: serverID, NodeID: nodeID}); err != nil {
		if db.IsNoRows(err) {
			return nil
		}
		return dbErr("lock server", err)
	}
	cur, err := s.load(ctx, tx, serverID)
	if err != nil {
		return err
	}
	if cur.DeletionState == nil {
		s.Logger.WarnContext(ctx, "DeleteServer success for a server without a deletion state ignored", "node_id", nodeID, "server_id", serverID)
		return nil
	}
	// SPEC-0011 review M2: an open transfer cleanup record of another node
	// (a reverted or canceled transfer's target) still needs the server's
	// rows to deliver its CancelTransfer; the purge waits for it
	// (purgeAfterCleanups) and no further DeleteServer is queued meanwhile.
	var waits bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM servers.transfer_cleanups WHERE server_id=$1 AND done_at IS NULL)`, serverID).Scan(&waits); err != nil {
		return err
	}
	if waits {
		_, err := tx.Exec(ctx, `UPDATE servers.servers SET purge_after_cleanup=true WHERE id=$1`, serverID)
		return err
	}
	if s.Backups != nil {
		var keep bool
		if err := tx.QueryRow(ctx, `SELECT keep_backups FROM servers.servers WHERE id=$1`, serverID).Scan(&keep); err != nil {
			return err
		}
		if err := s.Backups.DeleteServerBackupsTx(ctx, tx, serverID, keep); err != nil {
			return err
		}
	}
	// SPEC-0007 D23, D55: databases whose drop is not verified yet become
	// orphans with database_cleanup_failed; their cleanup continues.
	if s.Databases != nil {
		if err := s.Databases.OrphanServerDatabasesTx(ctx, tx, serverID); err != nil {
			return err
		}
	}
	if err := q.ClearServerReferences(ctx, serverID); err != nil {
		return dbErr("clear references", err)
	}
	for _, id := range lockIDs {
		a, ok := locked[id]
		if !ok {
			continue
		}
		delete(locked, id)
		if a.ServerID != nil && *a.ServerID == serverID {
			if err := s.Infra.Release(ctx, tx, a.ID, serverID); err != nil {
				return dbErr("release allocation", err)
			}
		}
		if (a.Hold != nil && a.Hold.ServerID == serverID) || (a.ServerID != nil && *a.ServerID == serverID) {
			if err := s.Infra.SetHold(ctx, tx, a.ID, nil); err != nil {
				return dbErr("clear hold", err)
			}
		}
	}
	for _, del := range []func(context.Context, string) error{q.DeleteServerResourceUpdates, q.DeleteServerCores, q.DeleteServerCommands} {
		if err := del(ctx, serverID); err != nil {
			return dbErr("delete server rows", err)
		}
	}
	if _, err := q.DeleteServerRow(ctx, serverID); err != nil {
		return dbErr("delete server", err)
	}
	return nil
}

// ReconcileDeletions queues a DeleteServer for every server of the node in
// a deletion state without an open one (at most 100; a failed or forced
// one only after its backoff), from the panel's records alone (D49): it
// runs inside Hello after the command entries and in the sweep, with the
// node row held (LockNode), so two runs never queue twice, and the servers
// locked (LockNodeServers). Only the node's own servers are considered (S-04).
func (s *Service) ReconcileDeletions(ctx context.Context, tx pgx.Tx, nodeID string) (int, error) {
	// SPEC-0006 D114: a decommissioned node gets no DeleteServer; its
	// servers were purged panel-side and its cleanup records are done.
	if lost, err := s.Infra.Decommissioned(ctx, tx, nodeID); err != nil || lost {
		return 0, err
	}
	now := s.Clock.Now()
	rows, err := store.New(tx).DeletionCandidates(ctx, store.DeletionCandidatesParams{NodeID: nodeID, Now: &now, Max: MaxReconcilePerHello})
	if err != nil {
		return 0, dbErr("deletion candidates", err)
	}
	for _, r := range rows {
		srv := Server{ID: r.ID, NodeID: nodeID, Generation: r.Generation}
		if err := s.insertCommand(ctx, tx, ids.New(ids.Command), srv, ActionDelete, now.Add(DeleteExpiry), now); err != nil {
			return 0, err
		}
	}
	// SPEC-0011 D27, D37: the node's transfer cleanup records, the same way.
	if err := s.reconcileTransferCleanups(ctx, tx, nodeID); err != nil {
		return 0, err
	}
	return len(rows), nil
}

// SweepDeletions runs ReconcileDeletions for every node with a server in a
// deletion state (the sweep side of D49), each under its node row
// (LockNode).
func (s *Service) SweepDeletions(ctx context.Context) error {
	q := store.New(s.Pool)
	after := ""
	for range SweepMaxPages {
		nodes, err := q.DeletingNodes(ctx, store.DeletingNodesParams{After: after, Max: sweepPage})
		if err != nil {
			return dbErr("deleting nodes", err)
		}
		for _, nodeID := range nodes {
			if err := db.InTx(ctx, s.Pool, func(tx pgx.Tx) error {
				if err := s.Infra.LockNode(ctx, tx, nodeID); err != nil {
					return err
				}
				if err := s.LockNodeServers(ctx, tx, nodeID, nil); err != nil {
					return err
				}
				_, err := s.ReconcileDeletions(ctx, tx, nodeID)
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

// purgeAfterCleanups purges the deleted servers whose purge waited for
// their transfer cleanup records (review M2), each under its node row.
func (s *Service) purgeAfterCleanups(ctx context.Context) error {
	rows, err := s.Pool.Query(ctx, `SELECT s.id, s.node_id FROM servers.servers s WHERE s.purge_after_cleanup
 AND NOT EXISTS (SELECT 1 FROM servers.transfer_cleanups c WHERE c.server_id=s.id AND c.done_at IS NULL) ORDER BY s.id LIMIT 100`)
	if err != nil {
		return err
	}
	type due struct{ id, node string }
	var list []due
	for rows.Next() {
		var d due
		if err := rows.Scan(&d.id, &d.node); err != nil {
			rows.Close()
			return err
		}
		list = append(list, d)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for _, d := range list {
		if err := db.InTx(ctx, s.Pool, func(tx pgx.Tx) error {
			if err := s.Infra.LockNode(ctx, tx, d.node); err != nil {
				return err
			}
			return s.purgeServer(ctx, tx, d.node, d.id)
		}); err != nil {
			s.Logger.ErrorContext(ctx, "deferred purge failed", "server_id", d.id, "error", err.Error())
		}
	}
	return nil
}
