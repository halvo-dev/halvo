package servers

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/riverqueue/river"

	"github.com/halvo/halvo/internal/panel/infra"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/servers/store"
	"github.com/halvo/halvo/internal/shared/ids"
)

// Spec sync (SPEC-0017 D2): a server gets a changed crash policy or autostart
// setting without a restart. The change marks the server in its own transaction
// (spec_sync_pending), and the command sweep works the marks off, also after a
// restart of the panel. NodeLink has no command for a spec alone, so the sync is
// an UpdateResources with the values the server has: its base generation makes
// the node load the current spec.
//
// A server without a container gets the command, too: a daemon restarts a
// crashed server on its own, with the spec it holds. A start or restart that
// somebody queues before the sweep brings the current spec itself
// (raiseForStart).
//
// The panel does this on its own, so nobody sees an operation, an activity
// entry, a hint to restart or an error of a server they did not change
// (PendingResourceUpdates, OwnSpecSyncs), and an open sync holds back no change
// that raises the generation (openUpdate): its outdated result requests the sync
// again.

const (
	// specSyncBatch bounds the open syncs of one node, and so what one sweep
	// adds to the jobs and to the work of the node.
	specSyncBatch = 25
	// specSyncPriority lets every other command of the panel go first.
	specSyncPriority = 4
	// specSyncFailures are the failed syncs of a server that stay, enough for the
	// longest pause (DueSpecSyncs).
	specSyncFailures = 8
)

// requestSpecSync marks the server for the next sweep after an admin changed it;
// the caller holds its row. Only the latest failure stays, so the sync does not
// wait for the end of a long pause.
func requestSpecSync(ctx context.Context, tx pgx.Tx, serverID string) error {
	q := store.New(tx)
	if err := q.DropOldSpecSyncs(ctx, store.DropOldSpecSyncsParams{ServerID: serverID, Keep: 1}); err != nil {
		return dbErr("drop old spec syncs", err)
	}
	return dbErr2("request spec sync", q.RequestSpecSync(ctx, serverID))
}

// retrySpecSync marks the server again after the sync cmdID did not reach the
// node; any other update is left alone. The caller holds the server row.
func (s *Service) retrySpecSync(ctx context.Context, tx pgx.Tx, serverID, cmdID, reason string) error {
	n, err := store.New(tx).RetrySpecSync(ctx, cmdID)
	if err != nil {
		return dbErr("retry spec sync", err)
	}
	if n > 0 {
		s.Logger.WarnContext(ctx, "the node did not take over the current settings of a server; the panel tries again",
			"server_id", serverID, "command_id", cmdID, "reason", reason)
	}
	return nil
}

// sweepSpecSyncs starts the due syncs of every online node, at most
// specSyncBatch open ones per node. An offline node keeps its marks. A server or
// node that fails holds back no other; the first error is returned.
func (s *Service) sweepSpecSyncs(ctx context.Context) error {
	q := store.New(s.Pool)
	var first error
	failed := func(nodeID, serverID string, err error) {
		s.Logger.ErrorContext(ctx, "spec sync not started", "node_id", nodeID, "server_id", serverID, "error", err)
		if first == nil {
			first = err
		}
	}
	after := ""
	for range SweepMaxPages {
		nodes, err := q.SpecSyncNodes(ctx, store.SpecSyncNodesParams{After: after, Max: sweepPage})
		if err != nil {
			return dbErr("spec sync nodes", err)
		}
		for _, nodeID := range nodes {
			due, err := s.dueSpecSyncs(ctx, nodeID)
			if err != nil {
				failed(nodeID, "", err)
			}
			for _, id := range due {
				if err := s.syncSpec(ctx, nodeID, id); err != nil {
					failed(nodeID, id, err)
				}
			}
			if err := ctx.Err(); err != nil {
				return err
			}
		}
		if len(nodes) < sweepPage {
			break
		}
		after = nodes[len(nodes)-1]
	}
	return first
}

// dueSpecSyncs are the servers of the node whose sync the sweep starts now.
func (s *Service) dueSpecSyncs(ctx context.Context, nodeID string) ([]string, error) {
	now := s.Clock.Now()
	node, err := s.Infra.GetNode(ctx, s.Pool, nodeID)
	if err != nil || !node.Online(now) {
		return nil, err
	}
	q := store.New(s.Pool)
	open, err := q.OpenSpecSyncsOfNode(ctx, nodeID)
	if err != nil {
		return nil, dbErr("open spec syncs", err)
	}
	if open >= specSyncBatch {
		return nil, nil
	}
	due, err := q.DueSpecSyncs(ctx, store.DueSpecSyncsParams{NodeID: nodeID, Now: now, Max: specSyncBatch - int32(open)}) //nolint:gosec // 0..specSyncBatch
	return due, dbErr2("due spec syncs", err)
}

// syncSpec starts the sync of one marked server. The server may have changed
// since the sweep read it: one that has moved, that got a start or an update, or
// that is being suspended, installed, restored or moved keeps its mark.
func (s *Service) syncSpec(ctx context.Context, nodeID, serverID string) error {
	return db.InTx(ctx, s.Pool, func(tx pgx.Tx) error {
		if err := s.Infra.LockNodeShare(ctx, tx, nodeID); err != nil {
			return err
		}
		srv, err := s.lockAndLoad(ctx, tx, serverID)
		if err != nil {
			if errors.Is(err, errNotFound) {
				return nil // deleted since the sweep read it
			}
			return err
		}
		q := store.New(tx)
		now := s.Clock.Now()
		due, err := q.DueSpecSyncs(ctx, store.DueSpecSyncsParams{NodeID: nodeID, ID: &serverID, Now: now, Max: 1})
		if err != nil {
			return dbErr("due spec sync", err)
		}
		if len(due) == 0 {
			return nil
		}
		own, err := q.OwnSpecSyncs(ctx, []string{srv.ID})
		if err != nil {
			return dbErr("own spec syncs", err)
		}
		srv.specSyncOnly = len(own) > 0
		if srv.Generation, err = q.TakeSpecSync(ctx, store.TakeSpecSyncParams{ID: srv.ID, RestartPending: ConfigPendingRestart(srv)}); err != nil {
			return dbErr("take spec sync", err)
		}
		if err := q.DropOldSpecSyncs(ctx, store.DropOldSpecSyncsParams{ServerID: srv.ID, Keep: specSyncFailures}); err != nil {
			return dbErr("drop old spec syncs", err)
		}
		cmdID := ids.New(ids.Command)
		if err := q.InsertCommand(ctx, store.InsertCommandParams{ID: cmdID, ServerID: srv.ID, NodeID: srv.NodeID,
			Action: ActionUpdateResources, Generation: srv.Generation + 1, ExpiresAt: now.Add(UpdateExpiry), CreatedAt: now}); err != nil {
			return dbErr("insert spec sync command", err)
		}
		if err := insertResourceUpdate(ctx, tx, cmdID, srv, srv, now); err != nil {
			return err
		}
		if err := q.MarkSpecSync(ctx, cmdID); err != nil {
			return dbErr("mark spec sync", err)
		}
		if err := s.Inserter.InsertTx(ctx, tx, DeliverCommandArgs{CommandID: cmdID}, &river.InsertOpts{Priority: specSyncPriority}); err != nil {
			return err
		}
		return s.runBeforeCommit(ctx, tx)
	})
}

// raiseForStart raises the generation of srv, which the caller starts and whose
// row it holds, if the node may lack a change: the start then loads the current
// spec. The mark stays, because the start may fail. The success of an open
// update needs the generation, so the change follows after it. The start
// of a server that runs already loads no spec, so a higher generation would only
// show a hint to restart that no change needs; the sync follows there, too.
func (s *Service) raiseForStart(ctx context.Context, tx pgx.Tx, srv Server, action string) (Server, error) {
	if action == ActionStart && runningState(srv.RuntimeState) {
		return srv, nil
	}
	if _, requested, err := s.openUpdate(ctx, tx, srv.ID); err != nil || requested {
		return srv, err
	}
	gen, err := store.New(tx).TakeSpecSync(ctx, store.TakeSpecSyncParams{ID: srv.ID, Keep: true})
	if err != nil {
		if db.IsNoRows(err) {
			return srv, nil // not marked
		}
		return srv, dbErr("raise the generation for a start", err)
	}
	srv.Generation = gen
	return srv, nil
}

// runningState reports whether a container runs or is about to.
func runningState(state string) bool { return state == "starting" || state == "running" }

// crashDefaultsChanged marks the servers of the node that follow a value which
// differs between cur and next; the caller holds the node row and the servers
// (LockServersOfNodeDefaults).
func crashDefaultsChanged(ctx context.Context, tx pgx.Tx, nodeID string, cur, next infra.CrashPolicy) error {
	return dbErr2("request spec sync of crash defaults", store.New(tx).RequestSpecSyncOfCrashDefaults(ctx, store.RequestSpecSyncOfCrashDefaultsParams{
		NodeID: nodeID, Enabled: cur.Enabled != next.Enabled, CleanExit: cur.CleanExitIsCrash != next.CleanExitIsCrash,
		LockSeconds: cur.LockSeconds != next.LockSeconds, ExcerptLines: cur.ExcerptLines != next.ExcerptLines,
	}))
}
