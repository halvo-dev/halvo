package servers

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/riverqueue/river"

	genactivity "github.com/halvo/halvo/gen/activity"
	apierrors "github.com/halvo/halvo/gen/errors"
	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/activity"
	"github.com/halvo/halvo/internal/panel/infra"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/platform/keys"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/panel/servers/store"
	"github.com/halvo/halvo/internal/panel/servers/transferstate"
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/halvo/halvo/internal/shared/secret"
	"github.com/halvo/halvo/internal/shared/tokens"
	"github.com/halvo/halvo/internal/shared/units"
)

// The transfer engine (SPEC-0011 D1–D13, D24–D27, D30, D36, D37): every
// transition runs in Advance, one transaction that locks both node rows
// (ID order), then the server, its owner and the requester
// (lockTransferParties), then the transfer row, then whatever the step
// changes. The NodeLink side (results, acceptances, progress, Hello
// entries) only completes the command rows and wakes the engine; the
// command rows are the source of truth for each attempt, and a command that
// is not the transfer's current one never moves it (fencing, D10, SPEC-0006
// D63). Results are bound to their node by the command row (S-04, D27): a
// result of another node never finds the command.

// TransferAdvanceArgs is the River job that advances one transfer.
type TransferAdvanceArgs struct {
	TransferID string `json:"transfer_id"`
}

// Kind implements river.JobArgs.
func (TransferAdvanceArgs) Kind() string { return "servers.transfer_advance" }

// wake queues an Advance of the transfer in tx (the transactional outbox).
func (s *Service) wake(ctx context.Context, tx pgx.Tx, transferID string) error {
	return s.Inserter.InsertTx(ctx, tx, TransferAdvanceArgs{TransferID: transferID}, nil)
}

// wakeForCommand wakes the transfer of a transfer command.
func (s *Service) wakeForCommand(ctx context.Context, tx pgx.Tx, cmdID string) error {
	var id *string
	if err := tx.QueryRow(ctx, `SELECT transfer_id FROM servers.commands WHERE id=$1`, cmdID).Scan(&id); err != nil || id == nil {
		if db.IsNoRows(err) {
			return nil
		}
		return err
	}
	return s.wake(ctx, tx, *id)
}

func isTransferAction(action string) bool {
	switch action {
	case ActionTransferPrepare, ActionTransferOut, ActionTransferCommit, ActionTransferCancel, ActionTransferCleanup:
		return true
	}
	return false
}

// transferConcurrency is transfers.concurrency (D12, D41(5)).
func (s *Service) transferConcurrency(ctx context.Context, q db.DBTX) int {
	if s.TransferConcurrency == nil {
		return DefaultTransferConcurrency
	}
	n, err := s.TransferConcurrency(ctx, q)
	if err != nil || n < 1 || n > 10 {
		return DefaultTransferConcurrency
	}
	return n
}

// streamingOn counts the transfers with a running attempt (from the first
// PrepareTransferIn to verified) that use a node as source or target.
func streamingOn(ctx context.Context, q db.DBTX, nodeID, except string) (int, error) {
	var n int
	err := q.QueryRow(ctx, `SELECT count(*) FROM servers.transfers WHERE (source_node_id=$1 OR target_node_id=$1) AND id<>$2
 AND (state IN ('claimed','source_stopped','streaming','verified') OR (state='pending' AND prepare_command_id IS NOT NULL))`, nodeID, except).Scan(&n)
	return n, err
}

// tryStartAttempt starts the next attempt of a pending transfer when its
// backoff has passed and both nodes have a free stream slot (D10, D12): a
// fresh token (its jti in PrepareTransferIn, the sealed token for
// TransferOut) and the PrepareTransferIn on the target. The per-node slot
// locks serialize the counting.
func (s *Service) tryStartAttempt(ctx context.Context, tx pgx.Tx, t *Transfer) error {
	now := s.Clock.Now()
	if t.State != TransferPending || t.PrepareCommandID != nil || (t.NextStepAt != nil && now.Before(*t.NextStepAt)) {
		return nil
	}
	if t.Attempt >= MaxTransferAttempts {
		return s.failTransfer(ctx, tx, t, apierrors.TransferTargetUnavailable)
	}
	nodes := []string{t.SourceNodeID, t.TargetNodeID}
	slices.Sort(nodes)
	limit := s.transferConcurrency(ctx, tx)
	for _, n := range nodes {
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('servers.transfer_slots:' || $1, 0))`, n); err != nil {
			return err
		}
	}
	for _, n := range nodes {
		busy, err := streamingOn(ctx, tx, n, t.ID)
		if err != nil {
			return err
		}
		if busy >= limit {
			return nil // waits pending (D12); woken when a slot frees
		}
	}
	// Review L2: an offline target would only use up attempts through
	// command_expired; the transfer waits pending for the next sweep.
	if node, err := s.Infra.GetNode(ctx, tx, t.TargetNodeID); err != nil {
		return err
	} else if !node.Online(now) || !node.Supported() {
		return nil
	}
	srv, err := s.load(ctx, tx, t.ServerID)
	if err != nil {
		return err
	}
	tok, jti, err := s.transferToken(ctx, tx, *t, srv)
	if err != nil {
		return err
	}
	sealed, err := keys.Seal(s.Master, tokenIdentity(t.ID, jti), tok)
	if err != nil {
		return err
	}
	cmdID := ids.New(ids.Command)
	attempt := t.Attempt + 1
	if err := s.insertTransferCommand(ctx, tx, cmdID, *t, srv, t.TargetNodeID, ActionTransferPrepare, now); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `UPDATE servers.transfers SET attempt=$2, prepare_command_id=$3, out_command_id=NULL, token_jti=$4,
 token_sealed=$5, phase=NULL, bytes_done=0, next_step_at=NULL, started_at=coalesce(started_at, $6) WHERE id=$1`,
		t.ID, attempt, cmdID, jti, sealed, now); err != nil {
		return err
	}
	t.Attempt, t.PrepareCommandID, t.OutCommandID, t.TokenJTI, t.TokenSealed, t.Phase, t.NextStepAt = attempt, &cmdID, nil, &jti, sealed, nil, nil
	if t.StartedAt == nil {
		t.StartedAt = &now
	}
	return nil
}

func tokenIdentity(transferID, jti string) string { return "transfer/" + transferID + "/token/" + jti }

// transferToken signs the attempt's data-path token (D4, D41(2)): scope
// transfer, aud the target node, srv the server, sub the server's owner
// with the current auth_version and grant_generation,
// tokens.DataPathLifetime.
func (s *Service) transferToken(ctx context.Context, tx pgx.Tx, t Transfer, srv Server) (secret.Secret, string, error) {
	if s.Signer == nil {
		return secret.Secret{}, "", errors.New("servers: no signing key")
	}
	var av, gg int64
	if err := tx.QueryRow(ctx, `SELECT u.auth_version, s.grant_generation FROM servers.servers s JOIN auth.users u ON u.id=s.owner_id WHERE s.id=$1`, srv.ID).Scan(&av, &gg); err != nil {
		return secret.Secret{}, "", err
	}
	tok, claims, err := s.Signer.Sign(tokens.DataPathRequest{NodeID: t.TargetNodeID, UserID: srv.OwnerID, ServerID: srv.ID,
		Scope: tokens.ScopeTransfer, AuthVersion: uint64(av), GrantGeneration: uint64(gg)}, s.Clock.Now()) //nolint:gosec // ≥ 1 (check constraints)
	if err != nil {
		return secret.Secret{}, "", err
	}
	return tok, claims.ID, nil
}

// insertTransferCommand inserts one transfer command bound to nodeID (S-04)
// with its delivery job.
func (s *Service) insertTransferCommand(ctx context.Context, tx pgx.Tx, cmdID string, t Transfer, srv Server, nodeID, action string, now time.Time) error {
	if err := store.New(tx).InsertCommand(ctx, store.InsertCommandParams{
		ID: cmdID, ServerID: srv.ID, NodeID: nodeID, Action: action, Generation: max(srv.Generation, 1),
		ExpiresAt: now.Add(TransferCommandExpiry), CreatedAt: now,
	}); err != nil {
		return dbErr("insert transfer command", err)
	}
	if _, err := tx.Exec(ctx, `UPDATE servers.commands SET transfer_id=$2 WHERE id=$1`, cmdID, t.ID); err != nil {
		return err
	}
	return s.Inserter.InsertTx(ctx, tx, DeliverCommandArgs{CommandID: cmdID}, nil)
}

// cmdState is the state of one transfer command.
type cmdState struct {
	status string
	code   *string
	// settledAt is completed_at (always set for failed and expired), else
	// created_at.
	settledAt time.Time
}

func (c cmdState) done() bool     { return c.status == StatusSucceeded }
func (c cmdState) failed() bool   { return c.status == StatusFailed || c.status == StatusExpired }
func (c cmdState) accepted() bool { return c.status == StatusAccepted }
func (c cmdState) codeOr(d apierrors.Code) apierrors.Code {
	if c.code != nil && *c.code != "" {
		return apierrors.Code(*c.code)
	}
	return d
}

func commandState(ctx context.Context, q db.DBTX, id *string) (cmdState, bool, error) {
	if id == nil {
		return cmdState{}, false, nil
	}
	var c cmdState
	err := q.QueryRow(ctx, `SELECT status, error_code, coalesce(completed_at, created_at) FROM servers.commands WHERE id=$1`, *id).Scan(&c.status, &c.code, &c.settledAt)
	if db.IsNoRows(err) {
		return cmdState{}, false, nil
	}
	return c, err == nil, err
}

// Advance runs every possible step of one transfer (the River job).
func (s *Service) Advance(ctx context.Context, transferID string) error {
	ref, err := getTransfer(ctx, s.Pool, transferID, false)
	if errors.Is(err, errTransferNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	if terminalTransfer(ref.State) {
		return nil
	}
	var wakeNodes bool
	err = db.InTx(ctx, s.Pool, func(tx pgx.Tx) error {
		nodes := []string{ref.SourceNodeID, ref.TargetNodeID}
		slices.Sort(nodes)
		for _, n := range nodes {
			if err := s.Infra.LockNode(ctx, tx, n); err != nil {
				return err
			}
		}
		// The transfer row comes last (doc.go): the deletion of the
		// requester's account holds the servers of its memberships and the
		// user when it reaches the row.
		if err := s.lockTransferParties(ctx, tx, ref); err != nil {
			return err
		}
		// With the server's cores on both nodes (lockServerCores).
		if err := s.settleTransferCores(ctx, tx, ref); err != nil {
			return err
		}
		t, err := getTransfer(ctx, tx, transferID, true)
		if err != nil {
			return err
		}
		before, hadAttempt := t.State, t.PrepareCommandID != nil
		for range 8 {
			changed, err := s.step(ctx, tx, &t)
			if err != nil {
				return err
			}
			if !changed || terminalTransfer(t.State) {
				break
			}
		}
		// A stream slot frees when the transfer leaves the streaming states
		// or an attempt ends (review L1).
		wakeNodes = (before != t.State && !beforeCommitting(t.State)) || (hadAttempt && t.PrepareCommandID == nil)
		// SPEC-0011 D49 (TASK-0106 review F3): when the conflict state ends,
		// the mount rows the server kept that do not apply on its node now
		// are pruned (last in the transaction: no row lock follows the
		// server's).
		if transferConflict(before) && !transferConflict(t.State) {
			return s.pruneAfterTransfer(ctx, tx, t.ServerID)
		}
		return nil
	})
	if errors.Is(err, errTransferNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	if wakeNodes {
		// A stream slot may have freed: the pending transfers of both nodes.
		return s.wakePending(ctx, ref.SourceNodeID, ref.TargetNodeID)
	}
	return nil
}

// lockTransferParties locks what a step reaches from its transfer row, before
// it locks that row: the server and then, FOR KEY SHARE, its owner and the
// requester, in ID order. A step writes the server and the transfer more than
// once, so PostgreSQL checks their foreign keys to these users again. The
// requester of a transfer changes only to none, with the deletion of the
// account.
func (s *Service) lockTransferParties(ctx context.Context, tx pgx.Tx, t Transfer) error {
	if _, err := store.New(tx).LockServer(ctx, t.ServerID); db.IsNoRows(err) {
		return errTransferNotFound // deleted with its server
	} else if err != nil {
		return dbErr("lock server", err)
	}
	_, err := tx.Exec(ctx, `SELECT id FROM auth.users WHERE id=$2 OR id=(SELECT owner_id FROM servers.servers WHERE id=$1)
 ORDER BY id FOR KEY SHARE`, t.ServerID, t.RequestedBy)
	return dbErr2("lock owner and requester", err)
}

// settleTransferCores brings the server's cores on the other node of t in line
// with its values after a resource update ended. The end of the update settles
// only the cores of the node the server is on (dropPendingCores, adoptCores),
// because its transaction holds the row of the reporting node alone. It wakes the
// transfer for the others, whose steps hold both node rows. Until the update ends,
// its cores stay reserved on both nodes. The caller holds the server.
func (s *Service) settleTransferCores(ctx context.Context, tx pgx.Tx, t Transfer) error {
	srv, err := s.load(ctx, tx, t.ServerID)
	if err != nil {
		return err
	}
	_, open, err := s.withOpenUpdate(ctx, tx, srv)
	if err != nil {
		return err
	}
	other := t.TargetNodeID
	if srv.NodeID == other {
		other = t.SourceNodeID
	}
	rows, err := serverCoresOn(ctx, tx, other, srv.ID)
	if err != nil {
		return err
	}
	snap := snapshot(rows)
	var mine []*coreRow
	for _, c := range rows {
		if c.desired && (c.pending == nil || !eqPtr(c.pending, open)) {
			mine = append(mine, c)
		}
	}
	// The cores the server had before the update come first: its container on
	// the source uses them.
	slices.SortFunc(mine, func(a, b *coreRow) int {
		if (a.pending == nil) != (b.pending == nil) {
			if a.pending == nil {
				return -1
			}
			return 1
		}
		return a.index - b.index
	})
	keep := 0
	if srv.CPU.Mode == CPUDedicated {
		keep = int(*srv.CPU.DedicatedCores)
	}
	for i, c := range mine {
		c.pending, c.desired = nil, i < keep
	}
	return writeCores(ctx, tx, other, rows, snap)
}

func (s *Service) wakePending(ctx context.Context, nodes ...string) error {
	return db.InTx(ctx, s.Pool, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT id FROM servers.transfers WHERE state='pending' AND prepare_command_id IS NULL
 AND (source_node_id = ANY($1) OR target_node_id = ANY($1)) ORDER BY created_at, id LIMIT 20`, nodes)
		if err != nil {
			return err
		}
		var list []string
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				rows.Close()
				return err
			}
			list = append(list, id)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		for _, id := range list {
			if err := s.wake(ctx, tx, id); err != nil {
				return err
			}
		}
		return nil
	})
}

// transferConflict reports whether state is in the D29 conflict state
// (D49: everything before committed, and canceling, commit_failed,
// reverting; the Go form of transferstate.Settled).
func transferConflict(state string) bool {
	switch state {
	case TransferDone, TransferFailed, TransferCanceled, TransferReverted, TransferCommitted, TransferSourceCleaned:
		return false
	}
	return true
}

// setState writes a non-terminal state.
func setState(ctx context.Context, tx pgx.Tx, t *Transfer, state string) error {
	if _, err := tx.Exec(ctx, `UPDATE servers.transfers SET state=$2 WHERE id=$1`, t.ID, state); err != nil {
		return err
	}
	t.State = state
	return nil
}

// step performs at most one transition; changed reports one happened.
func (s *Service) step(ctx context.Context, tx pgx.Tx, t *Transfer) (bool, error) {
	now := s.Clock.Now()
	if t.TakeRepository && s.TransferBackups != nil && beforeCommitting(t.State) {
		// A panel before TASK-0654 started transfers of servers with backups
		// in several repositories. One would be lost: end it on the source.
		if _, _, err := s.TransferBackups.TransferRepository(ctx, tx, t.ServerID, t.SourceNodeID); problem.CodeOf(err) == apierrors.ValidationFailed {
			return true, s.failTransfer(ctx, tx, t, apierrors.Conflict)
		} else if err != nil {
			return false, err
		}
	}
	switch t.State {
	case TransferPending, TransferClaimed, TransferSourceStopped, TransferStreaming:
		return s.stepAttempt(ctx, tx, t, now)
	case TransferVerified:
		return true, s.commit(ctx, tx, t, now)
	case TransferCommitting:
		return s.stepCommitting(ctx, tx, t, now)
	case TransferCommitted:
		// D49: the source's record, reconciled whenever the source returns;
		// a dropped record (its node deleted) counts as done.
		var open bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM servers.transfer_cleanups WHERE transfer_id=$1 AND node_id=$2 AND done_at IS NULL)`,
			t.ID, t.SourceNodeID).Scan(&open); err != nil || open {
			return false, err
		}
		if s.TransferBackups != nil {
			if err := s.TransferBackups.TransferSourceCleanedTx(ctx, tx, t.ServerID, t.SourceNodeID); err != nil {
				return false, err
			}
		}
		return true, setState(ctx, tx, t, TransferSourceCleaned)
	case TransferSourceCleaned:
		if s.TransferBackups != nil {
			ready, err := s.TransferBackups.TransferCredentialsReady(ctx, tx, t.ServerID)
			if err != nil || !ready {
				return false, err
			}
		}
		return true, s.finishDone(ctx, tx, t, now)
	case TransferCanceling:
		return s.stepCanceling(ctx, tx, t, now)
	case TransferReverting:
		return s.stepReverting(ctx, tx, t, now)
	}
	return false, nil // commit_failed waits for the admin; terminal
}

// stepAttempt drives one attempt from its PrepareTransferIn to verified.
func (s *Service) stepAttempt(ctx context.Context, tx pgx.Tx, t *Transfer, now time.Time) (bool, error) {
	if t.PrepareCommandID == nil {
		before := t.Attempt
		if err := s.tryStartAttempt(ctx, tx, t); err != nil {
			return false, err
		}
		return t.Attempt != before || t.State != TransferPending, nil
	}
	prep, _, err := commandState(ctx, tx, t.PrepareCommandID)
	if err != nil {
		return false, err
	}
	out, hasOut, err := commandState(ctx, tx, t.OutCommandID)
	if err != nil {
		return false, err
	}
	switch {
	case prep.done():
		// D5: only the receiver says the data arrived intact.
		return true, setState(ctx, tx, t, TransferVerified)
	case prep.failed():
		return true, s.attemptFailed(ctx, tx, t, prep.codeOr(apierrors.CommandLost), now)
	case hasOut && out.failed() && out.codeOr("") == apierrors.ServerBusy:
		// Review L3: the previous attempt's stream still winds down on the
		// source; the same attempt sends its TransferOut again after a
		// backoff instead of using up an attempt (the claim deadline bounds
		// it).
		next := now.Add(30 * time.Second)
		if _, err := tx.Exec(ctx, `UPDATE servers.transfers SET out_command_id=NULL, next_step_at=$2 WHERE id=$1`, t.ID, next); err != nil {
			return false, err
		}
		t.OutCommandID, t.NextStepAt = nil, &next
		return true, nil
	case hasOut && out.failed():
		return true, s.attemptFailed(ctx, tx, t, out.codeOr(apierrors.CommandLost), now)
	case prep.accepted() && t.OutCommandID == nil && (t.NextStepAt == nil || !now.Before(*t.NextStepAt)):
		// CommandAccepted of PrepareTransferIn is the journaled claim (D3):
		// only now the source stops and streams.
		srv, err := s.load(ctx, tx, t.ServerID)
		if err != nil {
			return false, err
		}
		cmdID := ids.New(ids.Command)
		if err := s.insertTransferCommand(ctx, tx, cmdID, *t, srv, t.SourceNodeID, ActionTransferOut, now); err != nil {
			return false, err
		}
		if _, err := tx.Exec(ctx, `UPDATE servers.transfers SET out_command_id=$2, state=CASE WHEN state='pending' THEN 'claimed' ELSE state END,
 phase=coalesce(phase,'claimed'), next_step_at=NULL WHERE id=$1`, t.ID, cmdID); err != nil {
			return false, err
		}
		t.OutCommandID, t.NextStepAt = &cmdID, nil
		if t.State == TransferPending {
			t.State = TransferClaimed
		}
		return true, nil
	}
	return false, nil
}

// transientAttemptCodes may succeed on another attempt; every other code
// fails the transfer at once (D30: transfer_target_insufficient never
// retries).
func retryable(code apierrors.Code) bool {
	switch code {
	case apierrors.TransferTargetInsufficient, apierrors.TransferTargetConflict, apierrors.TransferTargetStaleData,
		apierrors.ServerDeleting, apierrors.NotFound, apierrors.ValidationFailed:
		return false
	}
	return true
}

// attemptFailed retries a failed attempt with backoff (D10) or fails the
// transfer (D30). A retry is a whole new attempt with a fresh token and the
// target's current pin (D40).
func (s *Service) attemptFailed(ctx context.Context, tx pgx.Tx, t *Transfer, code apierrors.Code, now time.Time) error {
	if !retryable(code) || t.Attempt >= MaxTransferAttempts {
		return s.failTransfer(ctx, tx, t, code)
	}
	next := now.Add(attemptBackoff(t.Attempt))
	c := string(code)
	if _, err := tx.Exec(ctx, `UPDATE servers.transfers SET state='pending', prepare_command_id=NULL, out_command_id=NULL,
 error_code=$2, next_step_at=$3, phase=NULL WHERE id=$1`, t.ID, c, next); err != nil {
		return err
	}
	t.State, t.PrepareCommandID, t.OutCommandID, t.ErrorCode, t.NextStepAt, t.Phase = TransferPending, nil, nil, &c, &next, nil
	return nil
}

// attemptBackoff is 30 s, 60 s, 120 s after attempts 1, 2, 3.
func attemptBackoff(attempt int32) time.Duration {
	return 30 * time.Second << max(attempt-1, 0)
}

// failTransfer runs the cancel cleanup of D9 and ends the transfer failed
// (D30).
func (s *Service) failTransfer(ctx context.Context, tx pgx.Tx, t *Transfer, code apierrors.Code) error {
	c := string(code)
	return s.beginCancel(ctx, tx, t, TransferFailed, &c)
}

// stepCanceling purges both sides (D9, D30): CancelTransfer to the target
// and the source through cleanup records; once the source confirmed (its
// fence is released, the server usable there) the target holds and cores
// are released and the transfer ends. A target that is offline keeps its
// record, reconciled from its next Hello (canceled_transfer_cleanup).
func (s *Service) stepCanceling(ctx context.Context, tx pgx.Tx, t *Transfer, now time.Time) (bool, error) {
	if err := s.ensureCleanup(ctx, tx, *t, t.TargetNodeID, CleanupCanceledTransfer, now); err != nil {
		return false, err
	}
	if err := s.ensureCleanup(ctx, tx, *t, t.SourceNodeID, CleanupCanceledTransfer, now); err != nil {
		return false, err
	}
	done, err := cleanupDone(ctx, tx, t.ID, t.SourceNodeID)
	if err != nil || !done {
		return false, err
	}
	if err := s.releaseTarget(ctx, tx, *t); err != nil {
		return false, err
	}
	outcome := TransferCanceled
	if t.CancelOutcome != nil {
		outcome = *t.CancelOutcome
	}
	if err := s.finish(ctx, tx, t, outcome, now); err != nil {
		return false, err
	}
	if outcome == TransferFailed {
		return true, s.recordFail(ctx, tx, *t, false)
	}
	return true, nil
}

// releaseTarget drops the transfer's target holds and core reservations.
func (s *Service) releaseTarget(ctx context.Context, tx pgx.Tx, t Transfer) error {
	holds, err := s.Infra.TransferHolds(ctx, tx, t.ID)
	if err != nil {
		return err
	}
	idList := make([]string, 0, len(holds))
	for _, a := range holds {
		idList = append(idList, a.ID)
	}
	locked, err := s.Infra.LockAllocations(ctx, tx, idList)
	if err != nil {
		return err
	}
	for _, id := range idList {
		if a, ok := locked[id]; ok && a.Hold != nil && a.Hold.State == infra.HoldTransfer {
			if err := s.Infra.SetHold(ctx, tx, a.ID, nil); err != nil {
				return dbErr("release transfer hold", err)
			}
		}
	}
	_, err = tx.Exec(ctx, `DELETE FROM servers.dedicated_cores WHERE transfer_id=$1 AND transfer_role='target'`, t.ID)
	return err
}

// finish writes a terminal state.
func (s *Service) finish(ctx context.Context, tx pgx.Tx, t *Transfer, state string, now time.Time) error {
	if _, err := tx.Exec(ctx, `UPDATE servers.transfers SET state=$2, cancel_outcome=NULL, finished_at=$3, next_step_at=NULL,
 token_jti=NULL, token_sealed=NULL WHERE id=$1`, t.ID, state, now); err != nil {
		return err
	}
	t.State, t.CancelOutcome, t.FinishedAt, t.TokenJTI, t.TokenSealed = state, nil, &now, nil, nil
	return nil
}

var systemActor = genactivity.Actor{Kind: genactivity.SystemActor}

func (s *Service) recordFail(ctx context.Context, tx pgx.Tx, t Transfer, commitFailed bool) error {
	code := ""
	if t.ErrorCode != nil {
		code = *t.ErrorCode
	}
	p, err := activity.Properties(genactivity.AdminServerTransferFailProperties{SourceNodeId: t.SourceNodeID, TargetNodeId: t.TargetNodeID,
		ErrorCode: code, Attempt: int64(t.Attempt), CommitFailed: commitFailed})
	if err != nil {
		return err
	}
	return s.record(ctx, tx, genactivity.Event{Name: genactivity.AdminServerTransferFail, Actor: systemActor, ServerID: t.ServerID,
		Properties: p, Subjects: []genactivity.Subject{serverSubject(t.ServerID), subject("transfer", t.ID)}})
}

// commit is the commit transaction of D6, D25, D26, D36 on verified: the
// server's node becomes the target, the target holds become its desired
// allocations (the transfer primary its primary), the source allocations
// and cores turn into transfer_source reservations, the target core
// reservations become the server's cores, the repositories are rebound with
// pending credentials, and CommitTransferIn goes to the target.
func (s *Service) commit(ctx context.Context, tx pgx.Tx, t *Transfer, now time.Time) error {
	source, err := s.Infra.ServerAllocations(ctx, tx, t.ServerID)
	if err != nil {
		return err
	}
	target, err := s.Infra.TransferHolds(ctx, tx, t.ID)
	if err != nil {
		return err
	}
	lockIDs := make([]string, 0, len(source)+len(target))
	for _, a := range slices.Concat(source, target) {
		lockIDs = append(lockIDs, a.ID)
	}
	locked, err := s.Infra.LockAllocations(ctx, tx, lockIDs)
	if err != nil {
		return err
	}
	srv, err := s.lockAndLoad(ctx, tx, t.ServerID)
	if err != nil {
		return err
	}
	for _, a := range target {
		cur, ok := locked[a.ID]
		if !ok || cur.Hold == nil || cur.Hold.State != infra.HoldTransfer || cur.Hold.ServerID != srv.ID {
			// Unreachable (held rows cannot be deleted); never commit with a
			// primary that is not the server's own.
			return dbErr("commit", errors.New("a target allocation lost its transfer hold"))
		}
		// Assigned before the hold is cleared: a macvlan address without
		// holder and hold is deleted at once (SPEC-0013 D31(1)).
		if err := s.Infra.Assign(ctx, tx, a.ID, srv.ID); err != nil {
			return dbErr("assign target allocation", err)
		}
		if err := s.Infra.SetHold(ctx, tx, a.ID, nil); err != nil {
			return dbErr("adopt transfer hold", err)
		}
	}
	q := store.New(tx)
	if err := q.SetPrimaryAllocation(ctx, store.SetPrimaryAllocationParams{ID: srv.ID, PrimaryAllocationID: t.TargetPrimaryID}); err != nil {
		return dbErr("set target primary", err)
	}
	for _, a := range source {
		// D36: the source allocation stays taken until the transfer is
		// final. The hold comes first, so a macvlan source address is never
		// without holder and hold (SPEC-0013 D31(1), D32(3)); Release keeps
		// a transfer_source hold as it is.
		if err := s.Infra.SetHold(ctx, tx, a.ID, &infra.Hold{ServerID: srv.ID, State: infra.HoldTransferSource, TransferID: &t.ID}); err != nil {
			return dbErr("transfer source hold", err)
		}
		if err := s.Infra.Release(ctx, tx, a.ID, srv.ID); err != nil {
			return dbErr("release source allocation", err)
		}
	}
	if err := q.MoveServer(ctx, store.MoveServerParams{ID: srv.ID, NodeID: t.TargetNodeID}); err != nil {
		return dbErr("move server", err)
	}
	if err := forgetSkippedMounts(ctx, tx, srv.ID); err != nil {
		return err
	}
	// Review M1: the revert restores exactly this primary.
	if _, err := tx.Exec(ctx, `UPDATE servers.transfers SET source_primary_id=$2 WHERE id=$1`, t.ID, srv.PrimaryAllocationID); err != nil {
		return err
	}
	t.SourcePrimaryID = srv.PrimaryAllocationID
	if _, err := tx.Exec(ctx, `UPDATE servers.dedicated_cores SET transfer_id=$3, transfer_role='source'
 WHERE node_id=$1 AND server_id=$2 AND transfer_role IS NULL`, t.SourceNodeID, srv.ID, t.ID); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `UPDATE servers.dedicated_cores SET transfer_id=NULL, transfer_role=NULL
 WHERE node_id=$1 AND server_id=$2 AND transfer_id=$3 AND transfer_role='target'`, t.TargetNodeID, srv.ID, t.ID); err != nil {
		return err
	}
	if s.TransferBackups != nil {
		if err := s.TransferBackups.TransferCommitTx(ctx, tx, srv.ID, t.TargetNodeID, t.TakeRepository); err != nil {
			return err
		}
	}
	srv.NodeID = t.TargetNodeID
	cmdID := ids.New(ids.Command)
	if err := s.insertTransferCommand(ctx, tx, cmdID, *t, srv, t.TargetNodeID, ActionTransferCommit, now); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `UPDATE servers.transfers SET state='committing', commit_command_id=$2, committing_since=$3,
 token_jti=NULL, token_sealed=NULL WHERE id=$1`, t.ID, cmdID, now); err != nil {
		return err
	}
	t.State, t.CommitCommandID, t.CommittingSince, t.TokenJTI, t.TokenSealed = TransferCommitting, &cmdID, &now, nil, nil
	return nil
}

// terminalCommitCodes end a commit as commit_failed at once (D24: staging
// lost, disk error); others retry until CommitGiveUp.
func terminalCommit(code apierrors.Code) bool {
	switch code {
	case apierrors.NotFound, apierrors.TransferVerificationFailed, apierrors.TransferTargetInsufficient,
		apierrors.TransferTargetConflict, apierrors.TransferTargetStaleData, apierrors.ValidationFailed, apierrors.Internal:
		return true
	}
	return false
}

// stepCommitting waits for CommitTransferIn: committed on success; a
// terminal failure or CommitGiveUp is commit_failed; otherwise a new
// CommitTransferIn of the same attempt after a backoff (idempotent per
// (transfer_id, attempt), D24).
func (s *Service) stepCommitting(ctx context.Context, tx pgx.Tx, t *Transfer, now time.Time) (bool, error) {
	c, _, err := commandState(ctx, tx, t.CommitCommandID)
	if err != nil {
		return false, err
	}
	switch {
	case c.done():
		return true, s.committed(ctx, tx, t, now)
	case !c.failed():
		return false, nil
	}
	code := c.codeOr(apierrors.CommandLost)
	if terminalCommit(code) || (t.CommittingSince != nil && now.Sub(*t.CommittingSince) >= CommitGiveUp) {
		cs := string(code)
		if _, err := tx.Exec(ctx, `UPDATE servers.transfers SET state='commit_failed', error_code=$2, next_step_at=NULL WHERE id=$1`, t.ID, cs); err != nil {
			return false, err
		}
		t.State, t.ErrorCode = TransferCommitFailed, &cs
		return true, s.recordFail(ctx, tx, *t, true)
	}
	// The backoff is anchored to the failed command, not to next_step_at
	// being NULL: the sweep's fairness rotation also writes next_step_at.
	if due := c.settledAt.Add(time.Minute); now.Before(due) {
		if t.NextStepAt != nil && t.NextStepAt.Equal(due) {
			return false, nil
		}
		_, err := tx.Exec(ctx, `UPDATE servers.transfers SET next_step_at=$2 WHERE id=$1`, t.ID, due)
		t.NextStepAt = &due
		return false, err
	}
	srv, err := s.load(ctx, tx, t.ServerID)
	if err != nil {
		return false, err
	}
	cmdID := ids.New(ids.Command)
	if err := s.insertTransferCommand(ctx, tx, cmdID, *t, srv, t.TargetNodeID, ActionTransferCommit, now); err != nil {
		return false, err
	}
	if _, err := tx.Exec(ctx, `UPDATE servers.transfers SET commit_command_id=$2, next_step_at=NULL WHERE id=$1`, t.ID, cmdID); err != nil {
		return false, err
	}
	t.CommitCommandID, t.NextStepAt = &cmdID, nil
	return true, nil
}

// committed applies the target's committed result (D6, D7, D25, D36): the
// transfer_source reservations end in the transaction that queues the
// source cleanup, and the gateway credentials are written and probed by
// an outbox job.
func (s *Service) committed(ctx context.Context, tx pgx.Tx, t *Transfer, now time.Time) error {
	if err := s.releaseSource(ctx, tx, *t); err != nil {
		return err
	}
	if err := s.ensureCleanup(ctx, tx, *t, t.SourceNodeID, CleanupPendingTransfer, now); err != nil {
		return err
	}
	if s.TransferBackups != nil {
		if err := s.TransferBackups.TransferCommittedTx(ctx, tx, t.ServerID); err != nil {
			return err
		}
		if err := s.dropUnselected(ctx, tx, *t); err != nil {
			return err
		}
	}
	if err := setState(ctx, tx, t, TransferCommitted); err != nil {
		return err
	}
	// D49: the server is live on the target; the conflict state ends here,
	// the complete event (and its mail) and start_on_completion fire now.
	return s.completed(ctx, tx, t, now)
}

// dropUnselected hands the backups the start wrote down as not selected to
// their deletion (D51). A committed transfer cannot be reverted anymore, so
// this is the first moment at which a deletion is safe.
func (s *Service) dropUnselected(ctx context.Context, tx pgx.Tx, t Transfer) error {
	if t.TakeBackupIDs == nil {
		return nil
	}
	var drop []string
	if err := tx.QueryRow(ctx, `SELECT drop_backup_ids FROM servers.transfers WHERE id=$1`, t.ID).Scan(&drop); err != nil {
		return dbErr("read the backup selection", err)
	}
	return s.TransferBackups.TransferDropTx(ctx, tx, t.ID, t.ServerID, drop)
}

// releaseSource drops the transfer_source holds and core reservations.
func (s *Service) releaseSource(ctx context.Context, tx pgx.Tx, t Transfer) error {
	holds, err := s.Infra.TransferHolds(ctx, tx, t.ID)
	if err != nil {
		return err
	}
	idList := make([]string, 0, len(holds))
	for _, a := range holds {
		idList = append(idList, a.ID)
	}
	locked, err := s.Infra.LockAllocations(ctx, tx, idList)
	if err != nil {
		return err
	}
	for _, id := range idList {
		if a, ok := locked[id]; ok && a.Hold != nil && a.Hold.State == infra.HoldTransferSource {
			if err := s.Infra.SetHold(ctx, tx, a.ID, nil); err != nil {
				return dbErr("release transfer_source hold", err)
			}
		}
	}
	_, err = tx.Exec(ctx, `DELETE FROM servers.dedicated_cores WHERE transfer_id=$1 AND transfer_role='source'`, t.ID)
	return err
}

// finishDone ends a transfer done once its source is cleaned and the
// repository credentials are probed (D1, D25, D49).
func (s *Service) finishDone(ctx context.Context, tx pgx.Tx, t *Transfer, now time.Time) error {
	return s.finish(ctx, tx, t, TransferDone, now)
}

// completed records the complete event (D13) and queues the
// start_on_completion start on the target (D9) when a transfer is
// committed (D49).
func (s *Service) completed(ctx context.Context, tx pgx.Tx, t *Transfer, now time.Time) error {
	p, err := activity.Properties(genactivity.AdminServerTransferCompleteProperties{SourceNodeId: t.SourceNodeID,
		TargetNodeId: t.TargetNodeID, Bytes: t.BytesTotal})
	if err != nil {
		return err
	}
	if err := s.record(ctx, tx, genactivity.Event{Name: genactivity.AdminServerTransferComplete, Actor: systemActor, ServerID: t.ServerID,
		Properties: p, Subjects: []genactivity.Subject{serverSubject(t.ServerID), subject("transfer", t.ID)}}); err != nil {
		return err
	}
	if !t.StartOnCompletion {
		return nil
	}
	allocs, err := s.lockServerAllocations(ctx, tx, t.ServerID)
	if err != nil {
		return err
	}
	srv, err := s.lockAndLoad(ctx, tx, t.ServerID)
	if err != nil {
		return err
	}
	if srv.DeletionState != nil || srv.SuspendedAt != nil || srv.NodeID != t.TargetNodeID {
		return nil
	}
	node, err := s.Infra.GetNode(ctx, tx, t.TargetNodeID)
	if err != nil {
		return err
	}
	// SPEC-0013 review F2: no macvlan start on a previous-minor target.
	if srv.NetworkMode == NetworkMacvlan && !node.Supported() {
		s.Logger.WarnContext(ctx, "Transfer start_on_completion skipped: macvlan needs NodeLink v1.9 or later", "server_id", srv.ID)
		return nil
	}
	if needsNetworkConsent(srv.NetworkMode) && !node.SupportsNetworkModes() {
		s.Logger.WarnContext(ctx, "Transfer start_on_completion skipped: the network mode of the server needs NodeLink "+
			infra.DeleteFilesContractVersion+" or later", "server_id", srv.ID)
		return nil
	}
	// SPEC-0002 D72: the target can go back to an older daemon after its
	// admission.
	if !limitsSupported(node, srv.Limits) {
		s.Logger.WarnContext(ctx, "Transfer start_on_completion skipped: more than "+units.Bound(legacyMaxMiB*units.MiB)+" of memory or swap needs NodeLink "+
			infra.DeleteFilesContractVersion+" or later", "server_id", srv.ID)
		return nil
	}
	def, err := s.eggOf(ctx, tx, srv.EggID)
	if err != nil {
		return err
	}
	if !eggSupported(node, def) {
		s.Logger.WarnContext(ctx, "Transfer start_on_completion skipped: the egg's shell mode or writable installer needs NodeLink "+
			infra.DeleteFilesContractVersion+" or later", "server_id", srv.ID)
		return nil
	}
	if srv, err = s.raiseForStart(ctx, tx, srv, ActionStart); err != nil {
		return err
	}
	cmdID := ids.New(ids.Command)
	if err := s.insertCommand(ctx, tx, cmdID, srv, ActionStart, now.Add(PowerExpiry), now); err != nil {
		return err
	}
	if err := s.holdsForStart(ctx, tx, srv, allocs, cmdID); err != nil {
		return err
	}
	return store.New(tx).SetLastCommand(ctx, store.SetLastCommandParams{ID: srv.ID, LastCommandID: &cmdID})
}

// stepReverting runs the revert of D24, D37: with an online target only
// after its CancelTransfer confirmed (staging, published or unknown); with
// an offline target under its deletion record (reverted_transfer_cleanup),
// reconciled from its next Hello. The revert transaction queues the
// source's CancelTransfer (its cleanup record); the transfer becomes
// reverted only once the source confirmed it (D24: the source released its
// fence). Until then the server stays in the conflict state (D29), so a
// power command never reaches the source ahead of its CancelTransfer and is
// refused there with server_transferring (TASK-0110 E2E). A source that is
// offline keeps the record, reconciled from its next Hello.
func (s *Service) stepReverting(ctx context.Context, tx pgx.Tx, t *Transfer, now time.Time) (bool, error) {
	var applied, sourceDone bool
	err := tx.QueryRow(ctx, `SELECT true, done_at IS NOT NULL FROM servers.transfer_cleanups WHERE transfer_id=$1 AND node_id=$2`,
		t.ID, t.SourceNodeID).Scan(&applied, &sourceDone)
	if err != nil && !db.IsNoRows(err) {
		return false, err
	}
	if applied {
		if !sourceDone {
			return false, nil // D24: wait for the source's fence release
		}
		// The revert event is the admin's request (RevertTransfer, D42).
		return true, s.finish(ctx, tx, t, TransferReverted, now)
	}
	if err := s.ensureCleanup(ctx, tx, *t, t.TargetNodeID, CleanupRevertedTransfer, now); err != nil {
		return false, err
	}
	done, err := cleanupDone(ctx, tx, t.ID, t.TargetNodeID)
	if err != nil {
		return false, err
	}
	if !done {
		node, err := s.Infra.GetNode(ctx, tx, t.TargetNodeID)
		if err != nil {
			return false, err
		}
		if node.Online(now) {
			return false, nil // D37: wait for the target's answer
		}
	}
	return true, s.revert(ctx, tx, t, now)
}

// revert moves the server back to the source in one transaction (D24, D36,
// D37): node_id, the target allocations released, the transfer_source
// reservations back to desired holds (the source primary its primary), the
// cores back, a fresh source credential, and CancelTransfer to the source
// (fence release). The transfer stays reverting until the source confirmed
// (stepReverting).
func (s *Service) revert(ctx context.Context, tx pgx.Tx, t *Transfer, now time.Time) error {
	target, err := s.Infra.ServerAllocations(ctx, tx, t.ServerID)
	if err != nil {
		return err
	}
	source, err := s.Infra.TransferHolds(ctx, tx, t.ID)
	if err != nil {
		return err
	}
	lockIDs := make([]string, 0, len(source)+len(target))
	for _, a := range slices.Concat(source, target) {
		lockIDs = append(lockIDs, a.ID)
	}
	locked, err := s.Infra.LockAllocations(ctx, tx, lockIDs)
	if err != nil {
		return err
	}
	srv, err := s.lockAndLoad(ctx, tx, t.ServerID)
	if err != nil {
		return err
	}
	var primary *string
	var restored []string
	for _, a := range source {
		cur, ok := locked[a.ID]
		if !ok || cur.Hold == nil || cur.Hold.State != infra.HoldTransferSource {
			continue
		}
		// Assigned before the hold is cleared (SPEC-0013 D31(1): a
		// macvlan address without holder and hold is deleted).
		if err := s.Infra.Assign(ctx, tx, a.ID, srv.ID); err != nil {
			return dbErr("restore source allocation", err)
		}
		if err := s.Infra.SetHold(ctx, tx, a.ID, nil); err != nil {
			return dbErr("restore source hold", err)
		}
		restored = append(restored, a.ID)
	}
	switch {
	case t.SourcePrimaryID != nil && slices.Contains(restored, *t.SourcePrimaryID):
		primary = t.SourcePrimaryID // review M1: the primary the commit replaced
	case len(restored) > 0:
		// Only when the previous primary is unknown: the lowest one.
		var prev *string
		if err := tx.QueryRow(ctx, `SELECT a.id FROM infra.allocations a WHERE a.id = ANY($1) ORDER BY a.ip::inet, a.port LIMIT 1`, restored).Scan(&prev); err != nil {
			return err
		}
		primary = prev
	}
	q := store.New(tx)
	if err := q.SetPrimaryAllocation(ctx, store.SetPrimaryAllocationParams{ID: srv.ID, PrimaryAllocationID: primary}); err != nil {
		return dbErr("restore primary", err)
	}
	for _, a := range target {
		if err := s.Infra.Release(ctx, tx, a.ID, srv.ID); err != nil {
			return dbErr("release target allocation", err)
		}
	}
	if err := q.MoveServer(ctx, store.MoveServerParams{ID: srv.ID, NodeID: t.SourceNodeID}); err != nil {
		return dbErr("move server back", err)
	}
	if err := forgetSkippedMounts(ctx, tx, srv.ID); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `DELETE FROM servers.dedicated_cores WHERE node_id=$1 AND server_id=$2 AND transfer_role IS NULL`, t.TargetNodeID, srv.ID); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `UPDATE servers.dedicated_cores SET transfer_id=NULL, transfer_role=NULL WHERE transfer_id=$1 AND transfer_role='source'`, t.ID); err != nil {
		return err
	}
	if s.TransferBackups != nil {
		if err := s.TransferBackups.TransferRevertTx(ctx, tx, srv.ID, t.SourceNodeID, t.TargetNodeID); err != nil {
			return err
		}
	}
	if err := s.ensureCleanup(ctx, tx, *t, t.SourceNodeID, CleanupCanceledTransfer, now); err != nil {
		return err
	}
	var targetState *string
	if err := tx.QueryRow(ctx, `SELECT result FROM servers.transfer_cleanups WHERE transfer_id=$1 AND node_id=$2`, t.ID, t.TargetNodeID).Scan(&targetState); err != nil {
		return err
	}
	if targetState != nil && *targetState == "node_lost" {
		targetState = ptr("unknown") // D50: nothing was observed on the lost target
	}
	if _, err := tx.Exec(ctx, `UPDATE servers.transfers SET target_cancel_state=$2 WHERE id=$1`, t.ID, targetState); err != nil {
		return err
	}
	t.TargetCancelState = targetState
	return nil // reverted once the source confirmed (stepReverting)
}

// ensureCleanup creates the cleanup record of (transfer, node) once and
// queues its first command (D27, D37).
func (s *Service) ensureCleanup(ctx context.Context, tx pgx.Tx, t Transfer, nodeID, kind string, now time.Time) error {
	// D50: a decommissioned node never answers; its record is done at once
	// with result node_lost and no command is queued.
	lost, err := s.Infra.Decommissioned(ctx, tx, nodeID)
	if err != nil {
		return err
	}
	if lost {
		_, err := tx.Exec(ctx, `INSERT INTO servers.transfer_cleanups (transfer_id, node_id, server_id, kind, created_at, done_at, result)
 VALUES ($1,$2,$3,$4,$5,$5,'node_lost') ON CONFLICT (transfer_id, node_id) DO NOTHING`, t.ID, nodeID, t.ServerID, kind, now)
		return err
	}
	tag, err := tx.Exec(ctx, `INSERT INTO servers.transfer_cleanups (transfer_id, node_id, server_id, kind, created_at)
 VALUES ($1,$2,$3,$4,$5) ON CONFLICT (transfer_id, node_id) DO NOTHING`, t.ID, nodeID, t.ServerID, kind, now)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return nil
	}
	return s.queueCleanup(ctx, tx, t.ID, nodeID, t.ServerID, kind, now)
}

func (s *Service) queueCleanup(ctx context.Context, tx pgx.Tx, transferID, nodeID, serverID, kind string, now time.Time) error {
	srv, err := s.load(ctx, tx, serverID)
	if err != nil {
		return err
	}
	action := ActionTransferCancel
	if kind == CleanupPendingTransfer {
		action = ActionTransferCleanup
	}
	cmdID := ids.New(ids.Command)
	if err := s.insertTransferCommand(ctx, tx, cmdID, Transfer{ID: transferID}, srv, nodeID, action, now); err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `UPDATE servers.transfer_cleanups SET command_id=$3, retry_at=NULL WHERE transfer_id=$1 AND node_id=$2`, transferID, nodeID, cmdID)
	return err
}

func cleanupDone(ctx context.Context, q db.DBTX, transferID, nodeID string) (bool, error) {
	var done bool
	err := q.QueryRow(ctx, `SELECT done_at IS NOT NULL FROM servers.transfer_cleanups WHERE transfer_id=$1 AND node_id=$2`, transferID, nodeID).Scan(&done)
	if db.IsNoRows(err) {
		return false, nil
	}
	return done, err
}

// reconcileTransferCleanups re-queues the open cleanup records of a node
// whose command ended without success, after their backoff (D27, D37,
// SPEC-0005 D49); it runs in Hello and in the sweep under the node row and
// the server rows (LockNodeServers).
func (s *Service) reconcileTransferCleanups(ctx context.Context, tx pgx.Tx, nodeID string) error {
	now := s.Clock.Now()
	rows, err := tx.Query(ctx, `SELECT c.transfer_id, c.server_id, c.kind FROM servers.transfer_cleanups c
 LEFT JOIN servers.commands m ON m.id = c.command_id
 WHERE c.node_id=$1 AND c.done_at IS NULL AND (c.retry_at IS NULL OR c.retry_at <= $2)
   AND (m.id IS NULL OR m.status IN ('failed','expired'))
 ORDER BY c.created_at LIMIT 100`, nodeID, now)
	if err != nil {
		return err
	}
	type rec struct{ transfer, server, kind string }
	var list []rec
	for rows.Next() {
		var r rec
		if err := rows.Scan(&r.transfer, &r.server, &r.kind); err != nil {
			rows.Close()
			return err
		}
		list = append(list, r)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for _, r := range list {
		if err := s.queueCleanup(ctx, tx, r.transfer, nodeID, r.server, r.kind, now); err != nil {
			return err
		}
	}
	return nil
}

// cleanupResult applies a cleanup command's terminal result to its record:
// success marks it done (with the target's cancel state, D37); a failure
// sets the backoff of the next reconcile.
func (s *Service) cleanupResult(ctx context.Context, tx pgx.Tx, cmd store.LockCommandRow, code *string, out *daemonv1.CancelTransferOutcome) error {
	now := s.Clock.Now()
	if code != nil {
		_, err := tx.Exec(ctx, `UPDATE servers.transfer_cleanups SET attempts=attempts+1,
 retry_at=$3::timestamptz + make_interval(secs => least(3600, 30 * power(2, least(attempts, 7)))::double precision)
 WHERE command_id=$1 AND node_id=$2 AND done_at IS NULL`, cmd.ID, cmd.NodeID, now)
		return err
	}
	var result *string
	switch out.GetState() {
	case daemonv1.CancelTransferState_CANCEL_TRANSFER_STATE_STAGING:
		result = ptr("staging")
	case daemonv1.CancelTransferState_CANCEL_TRANSFER_STATE_PUBLISHED:
		result = ptr("published")
	case daemonv1.CancelTransferState_CANCEL_TRANSFER_STATE_UNKNOWN:
		result = ptr("unknown")
	}
	if _, err := tx.Exec(ctx, `UPDATE servers.transfer_cleanups SET done_at=$3, result=$4 WHERE command_id=$1 AND node_id=$2 AND done_at IS NULL`,
		cmd.ID, cmd.NodeID, now, result); err != nil {
		return err
	}
	if !out.GetFenceReleased() {
		return nil
	}
	// D9, D24, D35(5): the source released its fence and keeps the server
	// stopped. The unknown that the commit and the revert wrote (no
	// observation of the server's node) becomes offline, so a reverted
	// server is not left unknown until the source's next Hello: the source
	// emits no event because its own state did not change. Bound to the
	// node (S-04); an observed state is never overwritten.
	_, err := tx.Exec(ctx, `UPDATE servers.servers SET runtime_state='offline' WHERE id=$1 AND node_id=$2 AND runtime_state='unknown'`,
		cmd.ServerID, cmd.NodeID)
	return err
}

// reopenSourceCancel answers a TransferOut that a source accepted or
// finished although it is no longer the transfer's current one (review H1:
// it was in flight when the transfer was canceled or failed, so the source
// may hold a fence for it): the source's cancel record is opened again, so
// another CancelTransfer releases the fence (D35(5)).
func (s *Service) reopenSourceCancel(ctx context.Context, tx pgx.Tx, cmdID string) error {
	_, err := tx.Exec(ctx, `UPDATE servers.transfer_cleanups c SET done_at=NULL, retry_at=NULL, result=NULL
 FROM servers.commands m, servers.transfers t
 WHERE m.id=$1 AND t.id=m.transfer_id AND c.transfer_id=t.id AND c.node_id=t.source_node_id AND c.kind=$2
   AND c.done_at IS NOT NULL AND t.out_command_id IS DISTINCT FROM m.id`, cmdID, CleanupCanceledTransfer)
	return err
}

// applyTransferResult is the transfer part of applyResult in the NodeLink
// transaction: the result's details on the current attempt, the cleanup
// record, and a wake of the engine. The command row is bound to the node
// (lockOwnCommand), so another node's result never gets here (S-04, D27).
func (s *Service) applyTransferResult(ctx context.Context, tx pgx.Tx, cmd store.LockCommandRow, code *string, res *daemonv1.CommandResult) error {
	switch cmd.Action {
	case ActionTransferCancel, ActionTransferCleanup:
		if err := s.cleanupResult(ctx, tx, cmd, code, res.GetCancelTransfer()); err != nil {
			return err
		}
	case ActionTransferOut:
		if err := s.reopenSourceCancel(ctx, tx, cmd.ID); err != nil {
			return err
		}
		if o := res.GetTransferOut(); o != nil {
			if _, err := tx.Exec(ctx, `UPDATE servers.transfers SET bytes_total=$2, skipped_special_files=$3, skipped_symlinks=$4
 WHERE out_command_id=$1`, cmd.ID, clampU(o.GetDataBytes()+o.GetRepositoryBytes()), int64(o.GetSkippedSpecialFiles()), int64(o.GetSkippedSymlinks())); err != nil {
				return err
			}
		}
	case ActionTransferPrepare:
		if o := res.GetPrepareTransferIn(); o != nil && code == nil {
			if _, err := tx.Exec(ctx, `UPDATE servers.transfers SET bytes_done=$2, phase='verified' WHERE prepare_command_id=$1`, cmd.ID, clampU(o.GetBytes())); err != nil {
				return err
			}
		}
	}
	return s.wakeForCommand(ctx, tx, cmd.ID)
}

func clampU(v uint64) int64 {
	if v > 1<<62 {
		return 1 << 62
	}
	return int64(v)
}

// validTransferOutcome checks that a result carries at most the outcome of
// its command (S-07).
func validTransferOutcome(action string, res *daemonv1.CommandResult) bool {
	has := map[string]bool{
		ActionTransferPrepare: res.GetPrepareTransferIn() != nil,
		ActionTransferCommit:  res.GetCommitTransferIn() != nil,
		ActionTransferOut:     res.GetTransferOut() != nil,
		ActionTransferCancel:  res.GetCancelTransfer() != nil,
	}
	for a, set := range has {
		if set && a != action {
			return false
		}
	}
	if o := res.GetTransferOut(); o != nil && len(o.GetSkippedSample()) > 16 {
		return false
	}
	return true
}

// ApplyTransferProgress applies one TransferProgress sample of nodeID (D22,
// D27): only for a transfer whose side the node is and only for its current
// attempt; samples never move the state past streaming.
func (s *Service) ApplyTransferProgress(ctx context.Context, tx pgx.Tx, nodeID string, p *daemonv1.TransferProgress) error {
	if !ids.Valid(ids.Transfer, p.GetTransferId()) {
		return nil
	}
	t, err := getTransfer(ctx, tx, p.GetTransferId(), true)
	if errors.Is(err, errTransferNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	side := p.GetSide()
	switch {
	case side == daemonv1.TransferSide_TRANSFER_SIDE_SOURCE && nodeID == t.SourceNodeID,
		side == daemonv1.TransferSide_TRANSFER_SIDE_TARGET && nodeID == t.TargetNodeID:
	default:
		s.Logger.WarnContext(ctx, "TransferProgress of a node that is not that side dropped", "node_id", nodeID, "transfer_id", t.ID)
		return nil
	}
	if int64(p.GetAttempt()) != int64(t.Attempt) || !beforeCommitting(t.State) || t.State == TransferVerified {
		return nil // an older attempt's sample, or a verified or finished stream
	}
	phase, ok := map[daemonv1.TransferPhase]string{
		daemonv1.TransferPhase_TRANSFER_PHASE_CLAIMED:        "claimed",
		daemonv1.TransferPhase_TRANSFER_PHASE_SOURCE_STOPPED: "source_stopped",
		daemonv1.TransferPhase_TRANSFER_PHASE_STREAMING:      "streaming",
		daemonv1.TransferPhase_TRANSFER_PHASE_VERIFYING:      "verifying",
		daemonv1.TransferPhase_TRANSFER_PHASE_VERIFIED:       "verified",
		daemonv1.TransferPhase_TRANSFER_PHASE_PUBLISHING:     "publishing",
		daemonv1.TransferPhase_TRANSFER_PHASE_PUBLISHED:      "published",
	}[p.GetPhase()]
	if !ok {
		return nil
	}
	state := t.State
	switch {
	case phase == "source_stopped" && t.State == TransferClaimed:
		state = TransferSourceStopped
	case phase == "streaming" && (t.State == TransferClaimed || t.State == TransferSourceStopped):
		state = TransferStreaming
	}
	// D30: bytes_total is the measured size of the data directory and the
	// taken repository, set by the TransferOut result. A sample carries the
	// size of the section it streams only, so once that result is applied
	// samples never change bytes_total, and before it they only raise it.
	// bytes_done is monotonic within the attempt and capped at bytes_total.
	total := t.BytesTotal
	var settled bool
	if t.OutCommandID != nil {
		if err = tx.QueryRow(ctx, `SELECT status IN ('succeeded', 'failed', 'expired') FROM servers.commands WHERE id=$1`, *t.OutCommandID).Scan(&settled); err != nil && !db.IsNoRows(err) {
			return err
		}
	}
	if !settled {
		total = max(total, clampU(p.GetBytesTotal()))
	}
	done := min(max(t.BytesDone, clampU(p.GetBytesDone())), total)
	_, err = tx.Exec(ctx, `UPDATE servers.transfers SET phase=$2, state=$3, bytes_done=$4, bytes_total=$5 WHERE id=$1`, t.ID, phase, state, done, total)
	return err
}

// transferMessage builds the NodeLink command of a transfer command at
// delivery (outside any transaction). ok is false for a command that is no
// longer the transfer's current one: it is not delivered and expires.
func (s *Service) transferMessage(ctx context.Context, cmd store.GetCommandRow, msg *daemonv1.Command) (bool, error) {
	var transferID *string
	if err := s.Pool.QueryRow(ctx, `SELECT transfer_id FROM servers.commands WHERE id=$1`, cmd.ID).Scan(&transferID); err != nil {
		return false, err
	}
	if transferID == nil {
		return false, nil
	}
	t, err := getTransfer(ctx, s.Pool, *transferID, false)
	if errors.Is(err, errTransferNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	attempt := uint32(max(t.Attempt, 0))
	// Review H1: a stream command goes out only while its attempt can still
	// stream; after a cancel, a failure or the commit it is stale.
	streaming := t.State == TransferPending || t.State == TransferClaimed || t.State == TransferSourceStopped || t.State == TransferStreaming
	switch cmd.Action {
	case ActionTransferPrepare:
		if !streaming || t.PrepareCommandID == nil || *t.PrepareCommandID != cmd.ID || t.TokenJTI == nil {
			return false, nil
		}
		in, err := s.prepareMessage(ctx, t)
		if err != nil {
			return false, err
		}
		in.Attempt, in.TokenJti = attempt, *t.TokenJTI
		msg.Action = &daemonv1.Command_PrepareTransferIn{PrepareTransferIn: in}
	case ActionTransferOut:
		if !streaming || t.OutCommandID == nil || *t.OutCommandID != cmd.ID || t.TokenJTI == nil {
			return false, nil
		}
		out, err := s.outMessage(ctx, t)
		if err != nil {
			return false, err
		}
		out.Attempt = attempt
		msg.Action = &daemonv1.Command_TransferOut{TransferOut: out}
	case ActionTransferCommit:
		if t.State != TransferCommitting || t.CommitCommandID == nil || *t.CommitCommandID != cmd.ID {
			return false, nil
		}
		in := &daemonv1.CommitTransferIn{TransferId: t.ID, Attempt: attempt, ServerId: t.ServerID}
		if s.TransferBackups != nil {
			creds, err := s.TransferBackups.TransferCommitCredentials(ctx, t.ServerID)
			if err != nil {
				return false, err
			}
			in.RepositoryCredentials = creds
		}
		msg.Action = &daemonv1.Command_CommitTransferIn{CommitTransferIn: in}
	case ActionTransferCancel:
		msg.Action = &daemonv1.Command_CancelTransfer{CancelTransfer: &daemonv1.CancelTransfer{TransferId: t.ID, ServerId: t.ServerID}}
	case ActionTransferCleanup:
		msg.Action = &daemonv1.Command_DeleteServer{DeleteServer: &daemonv1.DeleteServer{ServerId: t.ServerID}}
	default:
		return false, nil
	}
	return true, nil
}

// prepareMessage is PrepareTransferIn without attempt and jti: the server
// as it will run on the target (its target allocations and cores) and the
// node-local repository when it is taken (D3, D26, D47(1)).
func (s *Service) prepareMessage(ctx context.Context, t Transfer) (*daemonv1.PrepareTransferIn, error) {
	var spec *daemonv1.ServerSpec
	var repo string
	var repoBytes int64
	var expected uint64
	err := db.InTx(ctx, s.Pool, func(tx pgx.Tx) error {
		srv, err := s.load(ctx, tx, t.ServerID)
		if err != nil {
			return err
		}
		samples, err := store.New(tx).Samples(ctx, []string{t.ServerID})
		if err != nil {
			return dbErr("samples", err)
		}
		var sample json.RawMessage
		if len(samples) > 0 {
			sample = samples[0].Sample
		}
		expected = expectedBytes(t.BytesTotal, sample, srv.Limits)
		def, err := s.lockedDefinition(ctx, tx, srv)
		if err != nil {
			return err
		}
		values, err := s.variableValues(ctx, tx, srv, def)
		if err != nil {
			return err
		}
		srv.NodeID = t.TargetNodeID
		srv.PrimaryAllocationID = t.TargetPrimaryID
		if spec, err = BuildSpec(srv, def, values); err != nil {
			return err
		}
		if err := s.addRuntimeSpec(ctx, tx, spec, srv); err != nil {
			return err
		}
		r, err := s.Infra.NodeResources(ctx, tx, t.TargetNodeID)
		if err != nil {
			return err
		}
		var cores []int
		if srv.CPU.Mode == CPUDedicated {
			// The cores of an open update come last, and committedCores leaves them out.
			rows, err := tx.Query(ctx, `SELECT core_index FROM servers.dedicated_cores WHERE transfer_id=$1 AND transfer_role='target'
 ORDER BY pending_command_id IS NOT NULL, core_index`, t.ID)
			if err != nil {
				return err
			}
			for rows.Next() {
				var c int32
				if err := rows.Scan(&c); err != nil {
					rows.Close()
					return err
				}
				cores = append(cores, int(c))
			}
			rows.Close()
			if err := rows.Err(); err != nil {
				return err
			}
			cores = committedCores(cores, srv.CPU)
		}
		addResources(spec, srv, def, cores, r)
		held, err := s.Infra.TransferHolds(ctx, tx, t.ID)
		if err != nil {
			return err
		}
		var allocs []infra.Allocation
		for _, a := range held {
			if a.Hold.State == infra.HoldTransfer {
				allocs = append(allocs, a)
			}
		}
		spec.Ports = Bindings(srv, allocs)
		spec.Suspended = srv.SuspendedAt != nil
		if srv.ForceOutgoingIP && checkForcedEgress(srv.NetworkMode) == nil {
			for _, a := range allocs {
				if t.TargetPrimaryID != nil && a.ID == *t.TargetPrimaryID {
					spec.EgressIp = a.IP
				}
			}
		}
		// SPEC-0013 D3, D32(3), SPEC-0017 D4: a server with its own address
		// runs on its pending target address with the gateway of the target.
		if err := s.addServerNetwork(ctx, tx, spec, srv, t.TargetNodeID, allocs); err != nil {
			return err
		}
		// SPEC-0011 D19 (TASK-0106): the mounts that fit the target node.
		if err := s.addMounts(ctx, tx, spec, srv); err != nil {
			return err
		}
		if t.TakeRepository && s.TransferBackups != nil {
			repo, repoBytes, err = s.TransferBackups.TransferRepository(ctx, tx, t.ServerID, t.SourceNodeID)
		}
		return err
	})
	if err != nil {
		return nil, err
	}
	in := &daemonv1.PrepareTransferIn{TransferId: t.ID, ServerSpec: spec, ExpectedBytes: expected,
		SourceNodeId: t.SourceNodeID}
	if repo != "" {
		access, err := s.TransferBackups.TransferPrepareAccess(ctx, repo)
		if err != nil {
			return nil, err
		}
		in.TakeNodeLocalRepository, in.RepositoryId, in.ExpectedRepositoryBytes, in.Repository = true, repo, uint64(max(repoBytes, 0)), access
	}
	return in, nil
}

// expectedBytes is the claim's size estimate (D3): the exact size an earlier
// attempt measured, else the last measured disk usage, else the disk limit;
// never above a finite limit (the stream re-admits the exact size, D30).
// Unlimited disk keeps its stored number as the fallback.
func expectedBytes(measured int64, sample json.RawMessage, l Limits) uint64 {
	limit := uint64(max(l.DiskMiB, 0)) * mib
	got := limit
	var smp SampleJSON
	if measured > 0 {
		got = uint64(measured)
	} else if len(sample) > 0 && json.Unmarshal(sample, &smp) == nil && smp.DiskUsedBytes != nil {
		got = *smp.DiskUsedBytes
	}
	if !l.UnlimitedDisk {
		got = min(got, limit)
	}
	return got
}

// outMessage is TransferOut without attempt: the target's data-path URL
// and its current pin (D28, D40) and the attempt's token (S-13).
func (s *Service) outMessage(ctx context.Context, t Transfer) (*daemonv1.TransferOut, error) {
	node, err := s.Infra.GetNode(ctx, nil, t.TargetNodeID)
	if err != nil {
		return nil, err
	}
	spki, err := s.Infra.DataTLSSPKI(ctx, nil, t.TargetNodeID)
	if err != nil {
		return nil, err
	}
	tok, err := keys.Open(s.Master, tokenIdentity(t.ID, *t.TokenJTI), t.TokenSealed)
	if err != nil {
		return nil, err
	}
	out := &daemonv1.TransferOut{TransferId: t.ID, ServerId: t.ServerID, TargetNodeId: t.TargetNodeID,
		TargetUrl: node.PublicURL, TargetSpkiSha256: spki, Token: tok.Reveal(), TakeNodeLocalRepository: t.TakeRepository}
	if t.TakeRepository && s.TransferBackups != nil {
		repo, _, err := s.TransferBackups.TransferRepository(ctx, s.Pool, t.ServerID, t.SourceNodeID)
		if err != nil {
			return nil, err
		}
		if repo == "" {
			out.TakeNodeLocalRepository = false
		}
		out.RepositoryId = repo
	}
	return out, nil
}

// SweepTransfers advances the transfers that wait for a backoff or a
// missed wake, and re-queues the cleanup records of nodes with open ones
// (the sweep side of D10, D24, D27).
func (s *Service) SweepTransfers(ctx context.Context) error {
	now := s.Clock.Now()
	// Claim the batch in one statement/transaction and rotate it durably.
	// Use now (not a future deadline): Advance must still act on due steps.
	// Existing future retry backoffs are excluded and never shortened.
	rows, err := s.Pool.Query(ctx, `WITH due AS (
 SELECT id FROM servers.transfers WHERE state NOT IN `+transferstate.Terminal+`
 AND state <> 'commit_failed' AND (next_step_at IS NULL OR next_step_at <= $1)
 ORDER BY coalesce(next_step_at,created_at),id LIMIT 500 FOR UPDATE SKIP LOCKED
 ) UPDATE servers.transfers t SET next_step_at=$1 FROM due WHERE t.id=due.id RETURNING t.id`, now)
	if err != nil {
		return dbErr("due transfers", err)
	}
	var due []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return err
		}
		due = append(due, id)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	// Review L4: one failing transfer never stops the others.
	for _, id := range due {
		if err := s.Advance(ctx, id); err != nil {
			s.Logger.ErrorContext(ctx, "transfer advance failed", "transfer_id", id, "error", err.Error())
		}
	}
	nrows, err := s.Pool.Query(ctx, `SELECT DISTINCT node_id FROM servers.transfer_cleanups WHERE done_at IS NULL ORDER BY node_id LIMIT 500`)
	if err != nil {
		return err
	}
	var nodes []string
	for nrows.Next() {
		var id string
		if err := nrows.Scan(&id); err != nil {
			nrows.Close()
			return err
		}
		nodes = append(nodes, id)
	}
	nrows.Close()
	if err := nrows.Err(); err != nil {
		return err
	}
	for _, n := range nodes {
		if err := db.InTx(ctx, s.Pool, func(tx pgx.Tx) error {
			if err := s.Infra.LockNode(ctx, tx, n); err != nil {
				return err
			}
			if err := s.LockNodeServers(ctx, tx, n, nil); err != nil {
				return err
			}
			return s.reconcileTransferCleanups(ctx, tx, n)
		}); err != nil {
			s.Logger.ErrorContext(ctx, "transfer cleanup reconcile failed", "node_id", n, "error", err.Error())
		}
	}
	return s.purgeAfterCleanups(ctx)
}

// TransferClassification classifies a node's report about a server that
// is not the node's (D27, D37): pending_transfer_cleanup (the source before
// its cleanup), reverted_transfer_cleanup or canceled_transfer_cleanup (a
// target with an open cleanup record), incoming_transfer (the target before
// committed); "" for anything else. Such a report is never adopted.
func TransferClassification(ctx context.Context, q db.DBTX, nodeID, serverID string) (string, error) {
	var kind string
	err := q.QueryRow(ctx, `SELECT kind FROM servers.transfer_cleanups WHERE node_id=$1 AND server_id=$2 AND done_at IS NULL
 ORDER BY created_at DESC LIMIT 1`, nodeID, serverID).Scan(&kind)
	if err == nil {
		return kind, nil
	}
	if !db.IsNoRows(err) {
		return "", err
	}
	var incoming bool
	if err := q.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM servers.transfers WHERE server_id=$2 AND target_node_id=$1
 AND state IN ('pending','claimed','source_stopped','streaming','verified','committing','canceling'))`, nodeID, serverID).Scan(&incoming); err != nil {
		return "", err
	}
	if incoming {
		return "incoming_transfer", nil
	}
	return "", nil
}

// logForeign logs a dropped report about another node's server with its
// transfer classification (D27) instead of the generic warning.
func (s *Service) logForeign(ctx context.Context, q db.DBTX, what, nodeID, serverID string) {
	class, err := TransferClassification(ctx, q, nodeID, serverID)
	if err == nil && class != "" {
		s.Logger.InfoContext(ctx, what+" for a transferring server not adopted", "node_id", nodeID, "server_id", serverID, "classification", class)
		return
	}
	s.Logger.WarnContext(ctx, what+" for a server of another node dropped", "node_id", nodeID, "server_id", serverID)
}

var _ river.JobArgs = TransferAdvanceArgs{}
