package servers

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	genactivity "github.com/halvo/halvo/gen/activity"
	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/gen/permissions"
	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/activity"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/infra"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/panel/servers/store"
	"github.com/halvo/halvo/internal/panel/servers/transferstate"
	"github.com/halvo/halvo/internal/shared/ids"
)

// Server transfers (SPEC-0011 D1–D13, D24–D30, D35–D37, D40–D42): the
// panel's persisted state machine, one non-terminal transfer per server
// (partial unique index), driven by the transfer engine (transfer_engine.go)
// from the NodeLink results of the four transfer commands.
//
// Lock order (internal/panel/doc.go): the node rows (the target at a start,
// both in ID order in the engine), then at a start the allocations, the
// server row and the new transfer row; in the engine the transfer row comes
// right after the node rows, then the allocations, the server row and the
// core rows. Every other transfer-row taker (cancel, revert, progress,
// results) holds no allocation or server row.

// Transfer states (D1, D24, D37).
const (
	TransferPending       = "pending"
	TransferClaimed       = "claimed"
	TransferSourceStopped = "source_stopped"
	TransferStreaming     = "streaming"
	TransferVerified      = "verified"
	TransferCommitting    = "committing"
	TransferCommitted     = "committed"
	TransferSourceCleaned = "source_cleaned"
	TransferDone          = "done"
	TransferFailed        = "failed"
	TransferCanceling     = "canceling"
	TransferCanceled      = "canceled"
	TransferCommitFailed  = "commit_failed"
	TransferReverting     = "reverting"
	TransferReverted      = "reverted"
)

// Transfer command actions (servers.commands.action): the NodeLink
// commands 40–43 and the source cleanup's DeleteServer (D7, D27).
const (
	ActionTransferPrepare = "transfer_prepare"
	ActionTransferOut     = "transfer_out"
	ActionTransferCommit  = "transfer_commit"
	ActionTransferCancel  = "transfer_cancel"
	ActionTransferCleanup = "transfer_cleanup"
)

// Cleanup record kinds (D27, D37): the classification of the node's
// reports about the server until the record is done.
const (
	CleanupPendingTransfer  = "pending_transfer_cleanup"
	CleanupRevertedTransfer = "reverted_transfer_cleanup"
	CleanupCanceledTransfer = "canceled_transfer_cleanup"
)

// Transfer limits (D10, D12, D24).
const (
	// MaxTransferAttempts is the first attempt plus up to 3 retries (D10).
	MaxTransferAttempts = 4
	// MaxBatchServers bounds one batch (D12).
	MaxBatchServers = 100
	// DefaultTransferConcurrency is transfers.concurrency's default (D41(5)).
	DefaultTransferConcurrency = 2
	// TransferCommandExpiry bounds the delivery of a transfer command.
	TransferCommandExpiry = 5 * time.Minute
	// CommitGiveUp: a commit without a terminal result this long after it
	// started is commit_failed (D24: target offline > 24 h).
	CommitGiveUp = 24 * time.Hour
	// MaxSelectedBackups bounds take_backup_ids (D51).
	MaxSelectedBackups = 1000
	// MaxTransferPage bounds listTransfers.
	MaxTransferPage = 100
)

func terminalTransfer(state string) bool {
	switch state {
	case TransferDone, TransferFailed, TransferCanceled, TransferReverted:
		return true
	}
	return false
}

// beforeCommitting reports the states in which a cancel is allowed (D9,
// D35(6)).
func beforeCommitting(state string) bool {
	switch state {
	case TransferPending, TransferClaimed, TransferSourceStopped, TransferStreaming, TransferVerified:
		return true
	}
	return false
}

// Transfer is one row of servers.transfers.
type Transfer struct {
	ID                string
	ServerID          string
	SourceNodeID      string
	TargetNodeID      string
	BatchID           *string
	State             string
	CancelOutcome     *string
	Phase             *string
	Attempt           int32
	ErrorCode         *string
	BytesDone         int64
	BytesTotal        int64
	SkippedSpecial    int64
	SkippedSymlinks   int64
	TakeRepository    bool
	TakeBackupIDs     []string // the selection of the request (D51); nil without one
	StartOnCompletion bool
	RequestedBy       *string
	TokenJTI          *string
	TokenSealed       []byte
	PrepareCommandID  *string
	OutCommandID      *string
	CommitCommandID   *string
	NextStepAt        *time.Time
	CommittingSince   *time.Time
	TargetCancelState *string
	TargetPrimaryID   *string
	SourcePrimaryID   *string
	CreatedAt         time.Time
	StartedAt         *time.Time
	FinishedAt        *time.Time
}

const transferColumns = `id, server_id, source_node_id, target_node_id, batch_id, state, cancel_outcome, phase, attempt, error_code,
 bytes_done, bytes_total, skipped_special_files, skipped_symlinks, take_node_local_repository, take_backup_ids, start_on_completion, requested_by,
 token_jti, token_sealed, prepare_command_id, out_command_id, commit_command_id, next_step_at, committing_since,
 target_cancel_state, target_primary_id, source_primary_id, created_at, started_at, finished_at`

func scanTransfer(row pgx.Row) (Transfer, error) {
	var t Transfer
	err := row.Scan(&t.ID, &t.ServerID, &t.SourceNodeID, &t.TargetNodeID, &t.BatchID, &t.State, &t.CancelOutcome, &t.Phase,
		&t.Attempt, &t.ErrorCode, &t.BytesDone, &t.BytesTotal, &t.SkippedSpecial, &t.SkippedSymlinks, &t.TakeRepository,
		&t.TakeBackupIDs, &t.StartOnCompletion, &t.RequestedBy, &t.TokenJTI, &t.TokenSealed, &t.PrepareCommandID, &t.OutCommandID,
		&t.CommitCommandID, &t.NextStepAt, &t.CommittingSince, &t.TargetCancelState, &t.TargetPrimaryID, &t.SourcePrimaryID, &t.CreatedAt,
		&t.StartedAt, &t.FinishedAt)
	return t, err
}

func scanTransfers(rows pgx.Rows) ([]Transfer, error) {
	defer rows.Close()
	var out []Transfer
	for rows.Next() {
		t, err := scanTransfer(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// getTransfer reads a transfer; lock adds FOR UPDATE.
func getTransfer(ctx context.Context, q db.DBTX, id string, lock bool) (Transfer, error) {
	sql := `SELECT ` + transferColumns + ` FROM servers.transfers WHERE id=$1`
	if lock {
		sql += ` FOR UPDATE`
	}
	t, err := scanTransfer(q.QueryRow(ctx, sql, id))
	if db.IsNoRows(err) {
		return Transfer{}, errTransferNotFound
	}
	return t, err
}

// lockTransfers locks the transfers that match a condition, FOR UPDATE and in
// ID order, after their requesters FOR KEY SHARE: the deletion of an account
// holds the user when it reaches the transfers that name it, in no order.
func lockTransfers(ctx context.Context, tx pgx.Tx, where string, args ...any) ([]Transfer, error) {
	if _, err := tx.Exec(ctx, `SELECT id FROM auth.users WHERE id IN (SELECT requested_by FROM servers.transfers WHERE `+where+`)
 ORDER BY id FOR KEY SHARE`, args...); err != nil {
		return nil, dbErr("lock requesters", err)
	}
	rows, err := tx.Query(ctx, `SELECT `+transferColumns+` FROM servers.transfers WHERE `+where+` ORDER BY id FOR UPDATE`, args...)
	if err != nil {
		return nil, dbErr("lock transfers", err)
	}
	return scanTransfers(rows)
}

// LockCommandTransfers locks the transfers of the given commands of the node
// (lockTransfers), for a message that applies several of them in the daemon's
// order. Commands of other nodes and final ones are ignored (S-04).
func (s *Service) LockCommandTransfers(ctx context.Context, tx pgx.Tx, nodeID string, commandIDs []string) error {
	_, err := lockTransfers(ctx, tx, `id IN (SELECT transfer_id FROM servers.commands WHERE node_id=$1 AND id = ANY($2) AND `+commandOpen+`)`, nodeID, commandIDs)
	return err
}

// currentTransfer is the server's non-terminal transfer, else its latest
// (getServerTransfer, D1).
func currentTransfer(ctx context.Context, q db.DBTX, serverID string) (Transfer, error) {
	t, err := scanTransfer(q.QueryRow(ctx, `SELECT `+transferColumns+` FROM servers.transfers WHERE server_id=$1
 ORDER BY (state NOT IN `+transferstate.Terminal+`) DESC, created_at DESC, id DESC LIMIT 1`, serverID))
	if db.IsNoRows(err) {
		return Transfer{}, errTransferNotFound
	}
	return t, err
}

// activeTransfer is the server's transfer in the conflict state (ok false
// without): not terminal and not yet committed (D49).
func activeTransfer(ctx context.Context, q db.DBTX, serverID string, lock bool) (Transfer, bool, error) {
	sql := `SELECT ` + transferColumns + ` FROM servers.transfers WHERE server_id=$1 AND state NOT IN ` + transferstate.Settled
	if lock {
		sql += ` FOR UPDATE`
	}
	t, err := scanTransfer(q.QueryRow(ctx, sql, serverID))
	if db.IsNoRows(err) {
		return Transfer{}, false, nil
	}
	return t, err == nil, err
}

var (
	errTransferNotFound  = problem.New(apierrors.NotFound, "The transfer does not exist.")
	errTransferCommitted = problem.New(apierrors.TransferCommitting, "The transfer is committing or committed; it can no longer be canceled.")
	errTargetUnavailable = problem.New(apierrors.TransferTargetUnavailable, "The target node is offline, has an outdated daemon or has no data-path certificate.")
	errTransferExists    = problem.New(apierrors.TransferExists, "A listed server already has a transfer in progress.")
	errRevertState       = problem.New(apierrors.Conflict, "Only a transfer in commit_failed can be reverted.")
	errRepositoryBudget  = problem.New(apierrors.DiskAllocationExceeded, "The node-local backup repository exceeds the target's backup_local_max_bytes.")
)

// TransferBackups is the backup module's side of a transfer (D25, D26,
// D47(1)); every method but the two Access ones and StopDigestBuild runs in
// the caller's transaction without network I/O.
type TransferBackups interface {
	// TransferAdmissionTx refuses a transfer while a backup, restore,
	// prune or download of the server runs or is admitted (server_busy) or
	// an exclusive repository operation runs (backup_repository_busy). With
	// takeLocal it returns TransferRepository.
	TransferAdmissionTx(ctx context.Context, tx pgx.Tx, serverID, node string, takeLocal bool) (localRepository string, localBytes int64, err error)
	// StopDigestBuild runs after the transaction that TransferAdmissionTx
	// refused. If only a checksum that nobody waits for was in the way, it is
	// stopped and the next start succeeds.
	StopDigestBuild(ctx context.Context, refusal error)
	// TransferRepository is the node-local repository on node that travels
	// (empty without one) with its size bound for the target admission; an
	// error if the server has backups in several (TASK-0654).
	TransferRepository(ctx context.Context, q db.DBTX, serverID, node string) (localRepository string, localBytes int64, err error)
	// TransferSelectionTx checks the selection of a start against the
	// node-local repository of TransferAdmissionTx and returns the backups
	// to delete after the commit (D51).
	TransferSelectionTx(ctx context.Context, tx pgx.Tx, serverID, localRepository string, take []string) (drop []string, err error)
	// TransferDropTx marks these backups for deletion and queues the job,
	// in the transaction that makes the transfer committed (D51).
	TransferDropTx(ctx context.Context, tx pgx.Tx, transferID, serverID string, drop []string) error
	// TransferPrepareAccess is PrepareTransferIn.repository (D47(1)).
	TransferPrepareAccess(ctx context.Context, repositoryID string) (*daemonv1.RepositoryAccess, error)
	// TransferCommitTx rebinds the server's repositories to the target and
	// stores a fresh pending credential for every gateway repository (D25,
	// D26).
	TransferCommitTx(ctx context.Context, tx pgx.Tx, serverID, targetNode string, takeLocal bool) error
	// TransferCommitCredentials is CommitTransferIn.repository_credentials.
	TransferCommitCredentials(ctx context.Context, serverID string) ([]*daemonv1.RepositoryAccess, error)
	// TransferCommittedTx queues the gateway write, reload and probe of the
	// pending credentials (D25).
	TransferCommittedTx(ctx context.Context, tx pgx.Tx, serverID string) error
	// TransferCredentialsReady reports whether every gateway repository of
	// the server passed its probe (D25).
	TransferCredentialsReady(ctx context.Context, q db.DBTX, serverID string) (bool, error)
	// TransferRevertTx binds the repositories back to the source with a
	// fresh credential (D24).
	TransferRevertTx(ctx context.Context, tx pgx.Tx, serverID, sourceNode, targetNode string) error
	// TransferSourceCleanedTx deletes the records of the node-local
	// repositories that stayed on the source (D7, D26).
	TransferSourceCleanedTx(ctx context.Context, tx pgx.Tx, serverID, sourceNode string) error
}

// TransferInput is a validated TransferCreate (D2, D26, D51).
type TransferInput struct {
	TargetNodeID      string
	Allocations       AllocationSelection
	TakeRepository    bool
	StartOnCompletion bool
	// TakeBackupIDs, if not nil, are the node-local backups that survive the
	// transfer; it implies TakeRepository. The request hash omits it without
	// a selection, so a key of the previous version still replays.
	TakeBackupIDs []string `json:",omitzero"`
}

// TransferEncoder renders the 202 body of a start; the bytes are stored for
// Idempotency-Key replays.
type TransferEncoder func(Transfer) ([]byte, error)

// TransferResult is the response of a start or a batch create.
type TransferResult struct {
	Body     []byte
	Replayed bool
}

// transferCheck checks admin.servers.transfer on both nodes of a transfer
// (D2, SPEC-0010 D4): 403 otherwise.
func (s *Service) transferCheck(ctx context.Context, subj authz.Subject, nodes ...string) error {
	for _, n := range nodes {
		if err := s.Authz.Check(ctx, subj, permissions.AdminServersTransfer, authz.AdminNode(n)); err != nil {
			return denied(err)
		}
	}
	return nil
}

// transferVisible reports whether a transfer record is visible to subj:
// admin.servers.read on its source or its target node (D47(6)).
func (s *Service) transferVisible(ctx context.Context, subj authz.Subject, t Transfer) bool {
	return s.Authz.Has(ctx, subj, permissions.AdminServersRead, authz.AdminNode(t.SourceNodeID)) ||
		s.Authz.Has(ctx, subj, permissions.AdminServersRead, authz.AdminNode(t.TargetNodeID))
}

// GetTransfer returns the server's non-terminal transfer, else its latest
// (getServerTransfer, D1, D47(6)).
func (s *Service) GetTransfer(ctx context.Context, subj authz.Subject, serverID string) (Transfer, error) {
	if err := s.adminReadAny(ctx, subj); err != nil {
		return Transfer{}, err
	}
	if !ids.Valid(ids.Server, serverID) {
		return Transfer{}, errTransferNotFound
	}
	t, err := currentTransfer(ctx, s.Pool, serverID)
	if err != nil {
		return Transfer{}, err
	}
	if !s.transferVisible(ctx, subj, t) {
		return Transfer{}, errTransferNotFound
	}
	return t, nil
}

// adminReadAny is the operation check of the read routes: admin.servers.read
// on some node (403 without it anywhere).
func (s *Service) adminReadAny(ctx context.Context, subj authz.Subject) error {
	return s.adminAny(ctx, subj, permissions.AdminServersRead)
}

// adminAny is 403 unless subj holds p on some node.
func (s *Service) adminAny(ctx context.Context, subj authz.Subject, p permissions.Permission) error {
	g, err := s.Authz.AdminGrants(ctx, subj)
	if err != nil {
		return err
	}
	if g.Nodes(p).Empty() {
		return problem.New(apierrors.Forbidden, "You lack the permission for this action.")
	}
	return nil
}

// transferWritable is the visibility of a record for its cancel and revert
// (review L5): readable (D47(6)) or transferable on one of its nodes
// (admin.servers.transfer implies admin.servers.read, SPEC-0010).
func (s *Service) transferWritable(ctx context.Context, subj authz.Subject, t Transfer) bool {
	return s.transferVisible(ctx, subj, t) ||
		s.Authz.Has(ctx, subj, permissions.AdminServersTransfer, authz.AdminNode(t.SourceNodeID)) ||
		s.Authz.Has(ctx, subj, permissions.AdminServersTransfer, authz.AdminNode(t.TargetNodeID))
}

// TransferFilter is listTransfers' query (D1, D12).
type TransferFilter struct {
	State    string // "", "active" or a state
	ServerID string
	NodeID   string
	BatchID  string
	// AfterID is the previous page's last transfer (its cursor).
	AfterID string
	Limit   int
}

// ListTransfers returns one page of the transfers visible to subj, newest
// first (D47(6)); more reports whether another page follows.
func (s *Service) ListTransfers(ctx context.Context, subj authz.Subject, f TransferFilter) (list []Transfer, more bool, err error) {
	if err := s.adminReadAny(ctx, subj); err != nil {
		return nil, false, err
	}
	g, err := s.Authz.AdminGrants(ctx, subj)
	if err != nil {
		return nil, false, err
	}
	scope := g.Nodes(permissions.AdminServersRead)
	limit := min(max(f.Limit, 1), MaxTransferPage)
	// Review M3: the node scope is part of the query (as TASK-0092's admin
	// server list); one bounded page, limit+1 rows.
	nodes := scope.NodeIDs
	if nodes == nil {
		nodes = []string{}
	}
	scoped := `($7 OR source_node_id = ANY($8) OR target_node_id = ANY($8))`
	var afterAt *time.Time
	if f.AfterID != "" {
		// An unknown or invisible cursor is the same 422 (no existence leak).
		var at time.Time
		if err := s.Pool.QueryRow(ctx, `SELECT created_at FROM servers.transfers WHERE id=$1 AND `+
			strings.NewReplacer("$7", "$2", "$8", "$3").Replace(scoped), f.AfterID, scope.All, nodes).Scan(&at); err != nil {
			if db.IsNoRows(err) {
				return nil, false, problem.Validation(problem.Field("/cursor", apierrors.ValidationFailed))
			}
			return nil, false, err
		}
		afterAt = &at
	}
	rows, err := s.Pool.Query(ctx, `SELECT `+transferColumns+` FROM servers.transfers WHERE
 ($1 = '' OR ($1 = 'active' AND state NOT IN `+transferstate.Terminal+`) OR state = $1)
 AND ($2 = '' OR server_id = $2) AND ($3 = '' OR source_node_id = $3 OR target_node_id = $3) AND ($4 = '' OR batch_id = $4)
 AND ($5::timestamptz IS NULL OR (created_at, id) < ($5::timestamptz, $6)) AND `+scoped+`
 ORDER BY created_at DESC, id DESC LIMIT $9`, f.State, f.ServerID, f.NodeID, f.BatchID, afterAt, f.AfterID, scope.All, nodes, limit+1)
	if err != nil {
		return nil, false, dbErr("list transfers", err)
	}
	if list, err = scanTransfers(rows); err != nil {
		return nil, false, dbErr("list transfers", err)
	}
	if len(list) > limit {
		return list[:limit], true, nil
	}
	return list, false, nil
}

// lockTransferStart takes the node rows of a start in ID order and then the
// servers (doc.go), every node with LockNode:
//
//   - the target, because the admission counts and inserts under its row (S-11);
//   - the sources, because the transfer row references them: a forced delete or a
//     decommission that holds the source would not see a start that is about to
//     commit;
//   - the nodes with an open resource update of one of the servers: a server may
//     have left that node. The start inserts cores that name the command of the
//     update. Whoever ends the update holds that command and waits for the
//     server, and some hold the node row only FOR SHARE. A new update opens on
//     the source, whose row is locked by then.
//
// A node other than the target that is gone is skipped: its servers moved or are
// gone, too (admitTransfer), and its updates have ended.
func (s *Service) lockTransferStart(ctx context.Context, tx pgx.Tx, target string, sources []string, serverIDs ...string) error {
	rows, err := tx.Query(ctx, `SELECT node_id FROM servers.resource_updates WHERE server_id = ANY($1) AND state IN ('pending', 'uncertain')`, serverIDs)
	if err != nil {
		return dbErr("nodes of open updates", err)
	}
	updating, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return dbErr("nodes of open updates", err)
	}
	nodes := slices.Concat(sources, updating, []string{target})
	slices.Sort(nodes)
	for _, id := range slices.Compact(nodes) {
		if err := s.Infra.LockNode(ctx, tx, id); err != nil && (id == target || !errors.Is(err, infra.ErrNodeNotFound)) {
			return err
		}
	}
	return lockServers(ctx, tx, serverIDs...)
}

// lockServers locks servers in ID order. One that is gone is skipped: the
// caller finds that out when it reads the server.
func lockServers(ctx context.Context, tx pgx.Tx, serverIDs ...string) error {
	order := slices.Clone(serverIDs)
	slices.Sort(order)
	for _, id := range order {
		if _, err := store.New(tx).LockServer(ctx, id); err != nil && !db.IsNoRows(err) {
			return dbErr("lock server", err)
		}
	}
	return nil
}

// StartTransfer starts a transfer of a server (startServerTransfer, D2):
// in one transaction under the node rows (lockTransferStart) the target
// admission, the pending target holds, the transfer row and, when a stream
// slot is free, the first PrepareTransferIn.
func (s *Service) StartTransfer(ctx context.Context, subj authz.Subject, serverID string, in TransferInput, idemKey *string, encode TransferEncoder) (TransferResult, error) {
	if err := s.Authz.Check(ctx, subj, permissions.AdminServersTransfer, authz.AdminNode(in.TargetNodeID)); err != nil {
		return TransferResult{}, denied(err)
	}
	srv, err := s.load(ctx, s.Pool, serverID)
	if err != nil {
		return TransferResult{}, err
	}
	if err := s.transferCheck(ctx, subj, srv.NodeID); err != nil {
		return TransferResult{}, err
	}
	if !ids.Valid(ids.Node, in.TargetNodeID) || in.TargetNodeID == srv.NodeID {
		return TransferResult{}, problem.Validation(problem.Field("/target_node_id", apierrors.ValidationFailed))
	}
	s.Hooks.Run(ctx, HookAdminChecked)
	reqHash := hashTransfer(serverID, in)
	var res TransferResult
	err = db.InTx(ctx, s.Pool, func(tx pgx.Tx) error {
		if replay, err := s.withIdempotencyKey(ctx, tx, subj, idemKey, reqHash, func() error {
			return s.lockTransferStart(ctx, tx, in.TargetNodeID, []string{srv.NodeID}, serverID)
		}); err != nil || replay != nil {
			if replay != nil {
				res = TransferResult{Body: replay.Body, Replayed: true}
				return errReplay
			}
			return err
		}
		t, err := s.admitTransfer(ctx, tx, subj, serverID, srv.NodeID, in, nil, apierrors.ServerTransferring)
		if err != nil {
			return err
		}
		if err := s.tryStartAttempt(ctx, tx, &t); err != nil {
			return err
		}
		body, err := encode(t)
		if err != nil {
			return err
		}
		if err := s.storeIdempotency(ctx, tx, subj, idemKey, body); err != nil {
			return err
		}
		res = TransferResult{Body: body}
		return nil
	})
	if errors.Is(err, errReplay) {
		return res, nil
	}
	if err != nil {
		if transferUniqueViolation(err) {
			return TransferResult{}, transferstate.ErrTransferring // a concurrent start won (D1)
		}
		s.stopDigestBuild(ctx, err)
		return TransferResult{}, err
	}
	return res, nil
}

func (s *Service) stopDigestBuild(ctx context.Context, refusal error) {
	if s.TransferBackups != nil {
		s.TransferBackups.StopDigestBuild(ctx, refusal)
	}
}

func hashTransfer(serverID string, in any) [32]byte {
	b, _ := json.Marshal(struct { //nolint:errchkjson // plain structs
		Op     string
		Server string
		In     any
	}{"transfer", serverID, in})
	return sha256.Sum256(b)
}

func transferUniqueViolation(err error) bool {
	var pg *pgconn.PgError
	return errors.As(err, &pg) && pg.Code == "23505" && pg.ConstraintName == "transfers_active"
}

// admitTransfer is the part of a start that runs under the node rows and the
// server row (lockTransferStart; D2, D26, S-11): the target checks,
// the target allocations, the server's state, the admission of
// memory, disk, cores and the node-local repository, the transfer row, the
// pending target holds and the start event. activeCode is the refusal for
// a server that already has a non-terminal transfer (server_transferring
// for a start, transfer_exists in a batch).
func (s *Service) admitTransfer(ctx context.Context, tx pgx.Tx, subj authz.Subject, serverID, sourceNode string, in TransferInput, batchID *string, activeCode apierrors.Code) (Transfer, error) {
	now := s.Clock.Now()
	node, err := s.Infra.GetNode(ctx, tx, in.TargetNodeID)
	if err != nil {
		if errors.Is(err, infra.ErrNodeNotFound) {
			return Transfer{}, problem.Validation(problem.Field("/target_node_id", apierrors.ValidationFailed))
		}
		return Transfer{}, err
	}
	spki, err := s.Infra.DataTLSSPKI(ctx, tx, in.TargetNodeID)
	if err != nil {
		return Transfer{}, err
	}
	// SPEC-0012 D41: a node before v1.9 does not know the transfer
	// commands, so it is no target; both supported minors (v1.10, v1.9)
	// know them (SPEC-0014 D55).
	if !node.Online(now) || !node.Supported() || len(spki) != infra.DataTLSSPKISize {
		return Transfer{}, errTargetUnavailable
	}
	r, err := s.Infra.NodeResources(ctx, tx, in.TargetNodeID)
	if err != nil {
		return Transfer{}, err
	}
	pre, err := s.load(ctx, tx, serverID)
	if err != nil {
		return Transfer{}, err
	}
	if pre.NodeID == in.TargetNodeID {
		return Transfer{}, problem.Validation(problem.Field("/target_node_id", apierrors.ValidationFailed))
	}
	if !containerSupported(node, pre) {
		return Transfer{}, errTargetUnavailable
	}
	// Checked before the allocations are selected, so a second transfer is
	// refused as such and not by the target allocations its first one holds.
	if _, active, err := activeTransfer(ctx, tx, serverID, false); err != nil {
		return Transfer{}, err
	} else if active {
		if activeCode == apierrors.TransferExists {
			return Transfer{}, errTransferExists
		}
		return Transfer{}, transferstate.ErrTransferring
	}
	network, err := s.networkForTransfer(ctx, tx, subj, pre, node)
	if err != nil {
		return Transfer{}, err
	}
	sel := in.Allocations
	var allocs []infra.Allocation
	if network.pool != nil {
		// SPEC-0013 D3, D32(3): one free address of the target network as a
		// pending kind=macvlan allocation, under the target node row.
		if allocs, err = s.admitOwnAddress(ctx, tx, pre, in.TargetNodeID, network, sel, batchID != nil); err != nil {
			return Transfer{}, err
		}
	} else {
		if sel.Auto != nil && sel.Auto.Count == 0 {
			// As many allocations as the server has, primary first (D2, D12).
			have, err := s.Infra.ServerAllocations(ctx, tx, serverID)
			if err != nil {
				return Transfer{}, err
			}
			auto := *sel.Auto
			auto.Count = max(len(have), 1)
			sel.Auto = &auto
		}
		if allocs, err = s.selectForCreate(ctx, tx, serverID, in.TargetNodeID, r, &sel); err != nil {
			return Transfer{}, err
		}
	}
	if len(allocs) == 0 {
		return Transfer{}, problem.Validation(problem.Field("/allocations", apierrors.ValidationFailed))
	}
	srv, err := s.lockAndLoad(ctx, tx, serverID)
	if err != nil {
		return Transfer{}, err
	}
	if err := s.recheckAdmin(ctx, tx, subj, srv, permissions.AdminServersTransfer); err != nil {
		return Transfer{}, err
	}
	c := s.lockedCheck(ctx, tx)
	if err := c.check(subj, permissions.AdminServersTransfer, authz.AdminNode(in.TargetNodeID)); err != nil {
		return Transfer{}, denied(err)
	}
	// Again with an open resource update, which may succeed during the transfer.
	next, updateID, err := s.withOpenUpdate(ctx, tx, srv)
	if err != nil {
		return Transfer{}, err
	}
	def, err := s.eggOf(ctx, tx, srv.EggID)
	if err != nil {
		return Transfer{}, err
	}
	life, err := lifecycleOf(ctx, tx, srv.ID)
	if err != nil {
		return Transfer{}, err
	}
	if !containerSupported(node, srv) || !containerSupported(node, next) || !eggSupported(node, def) ||
		requireLifecycleSupport(node, DefaultLifecycle(), life) != nil {
		return Transfer{}, errTargetUnavailable
	}
	if srv.ForceOutgoingIP && !hasForcedEgress(node) {
		return Transfer{}, errForceRootless("Server " + srv.ID + " has a forced outgoing IP, which the target node does not have, because its Docker runs without root rights. " +
			"Switch the forced outgoing IP off, or choose another node.")
	}
	if err := s.checkTransferMounts(ctx, tx, srv, in.TargetNodeID); err != nil {
		return Transfer{}, err
	}
	// Review L6: the caller was authorized on the node it read without a
	// lock; a server that moved since then is a retry. The same holds for a
	// network-mode switch since the unlocked read (SPEC-0013 D32(3)).
	if srv.NodeID != sourceNode || srv.NetworkMode != pre.NetworkMode || !eqPtr(srv.NetworkName, pre.NetworkName) {
		return Transfer{}, problem.New(apierrors.Conflict, "The server moved to another node; retry.")
	}
	if _, active, err := activeTransfer(ctx, tx, srv.ID, false); err != nil {
		return Transfer{}, err
	} else if active {
		if activeCode == apierrors.TransferExists {
			return Transfer{}, errTransferExists
		}
		return Transfer{}, transferstate.ErrTransferring
	}
	switch {
	case srv.DeletionState != nil:
		return Transfer{}, errDeleting
	case srv.Provisioning != ProvisioningReady:
		return Transfer{}, problem.New(apierrors.ServerBusy, "The server is not provisioned.")
	case srv.InstallState == InstallPending || srv.InstallState == InstallRunning:
		return Transfer{}, problem.New(apierrors.ServerInstalling, "The server is being installed.")
	}
	var restoring *string
	if err := tx.QueryRow(ctx, `SELECT restore_state FROM servers.servers WHERE id=$1`, srv.ID).Scan(&restoring); err != nil {
		return Transfer{}, err
	}
	if restoring != nil {
		return Transfer{}, problem.New(apierrors.ServerBusy, "A restore of the server is running.")
	}
	// D26: no transfer while a lease of the server's repositories runs.
	var localRepo string
	var localBytes int64
	if s.TransferBackups != nil {
		if localRepo, localBytes, err = s.TransferBackups.TransferAdmissionTx(ctx, tx, srv.ID, srv.NodeID, in.TakeRepository); err != nil {
			return Transfer{}, err
		}
	}
	var drop []string
	if in.TakeBackupIDs != nil {
		if s.TransferBackups == nil {
			return Transfer{}, problem.Validation(problem.Field("/take_backup_ids", apierrors.ValidationFailed))
		}
		if drop, err = s.TransferBackups.TransferSelectionTx(ctx, tx, srv.ID, localRepo, in.TakeBackupIDs); err != nil {
			return Transfer{}, err
		}
	}
	take := localRepo != ""
	if take && r.Settings.BackupLocalMaxBytes > 0 && localBytes > r.Settings.BackupLocalMaxBytes {
		return Transfer{}, errRepositoryBudget
	}
	n, err := store.New(tx).CountServersOnNode(ctx, in.TargetNodeID)
	if err != nil {
		return Transfer{}, dbErr("count servers", err)
	}
	if n >= MaxServersPerNode {
		return Transfer{}, problem.New(apierrors.NodeFull, "The node already has the maximum number of servers.")
	}
	if err := s.Infra.CheckCapacity(ctx, tx, in.TargetNodeID, portCount(allocs)); err != nil {
		return Transfer{}, err
	}
	t := Transfer{
		ID: ids.New(ids.Transfer), ServerID: srv.ID, SourceNodeID: srv.NodeID, TargetNodeID: in.TargetNodeID, BatchID: batchID,
		State: TransferPending, TakeRepository: take, TakeBackupIDs: in.TakeBackupIDs, StartOnCompletion: in.StartOnCompletion, CreatedAt: now,
		TargetPrimaryID: &allocs[0].ID,
	}
	if subj.UserID != "" {
		t.RequestedBy = &subj.UserID
	}
	if _, err := tx.Exec(ctx, `INSERT INTO servers.transfers (id, server_id, source_node_id, target_node_id, batch_id, state,
 take_node_local_repository, start_on_completion, requested_by, target_primary_id, created_at, take_backup_ids, drop_backup_ids)
 VALUES ($1,$2,$3,$4,$5,'pending',$6,$7,$8,$9,$10,$11,$12)`, t.ID, t.ServerID, t.SourceNodeID, t.TargetNodeID, t.BatchID,
		t.TakeRepository, t.StartOnCompletion, t.RequestedBy, t.TargetPrimaryID, now, t.TakeBackupIDs, drop); err != nil {
		return Transfer{}, err
	}
	// D2, S-11: memory, disk and cores on the target, the transfer counted
	// as pending (NodeClaims counts the server on the target from now on,
	// also with an open update; the admission adds it with these values).
	if err := s.admitTransferTarget(ctx, tx, r, in.TargetNodeID, srv, next, updateID); err != nil {
		return Transfer{}, err
	}
	if _, err := tx.Exec(ctx, `UPDATE servers.dedicated_cores SET transfer_id=$3, transfer_role='target'
 WHERE node_id=$1 AND server_id=$2 AND transfer_role IS NULL`, in.TargetNodeID, srv.ID, t.ID); err != nil {
		return Transfer{}, err
	}
	for _, a := range allocs {
		if err := s.Infra.SetHold(ctx, tx, a.ID, &infra.Hold{ServerID: srv.ID, State: infra.HoldTransfer, TransferID: &t.ID}); err != nil {
			return Transfer{}, dbErr("transfer hold", err)
		}
	}
	props := genactivity.AdminServerTransferStartProperties{SourceNodeId: t.SourceNodeID, TargetNodeId: t.TargetNodeID,
		TakeNodeLocalRepository: t.TakeRepository, StartOnCompletion: t.StartOnCompletion}
	p, err := activity.Properties(props)
	if err != nil {
		return Transfer{}, err
	}
	subjects := []genactivity.Subject{serverSubject(srv.ID), subject("transfer", t.ID)}
	// D12, D42 (catalog amendment of TASK-0111): batch_id only on a batch
	// start; a single transfer has no batch.
	if batchID != nil {
		p["batch_id"] = *batchID
	} else {
		delete(p, "batch_id")
	}
	if err := s.recordAdmin(ctx, tx, subj, srv.ID, genactivity.AdminServerTransferStart, p, subjects...); err != nil {
		return Transfer{}, err
	}
	return t, s.wake(ctx, tx, t.ID)
}

// CancelTransfer cancels the server's transfer before committing (D9,
// D35(6)): canceling, and the engine purges both sides and releases the
// target holds; at or after committing 409 transfer_committing.
func (s *Service) CancelTransfer(ctx context.Context, subj authz.Subject, serverID string) (Transfer, error) {
	if !ids.Valid(ids.Server, serverID) {
		return Transfer{}, errTransferNotFound
	}
	if err := s.adminAny(ctx, subj, permissions.AdminServersTransfer); err != nil {
		return Transfer{}, err
	}
	cur, err := currentTransfer(ctx, s.Pool, serverID)
	if err != nil {
		return Transfer{}, err
	}
	// Review L5: an invisible record is the same 404 as none (D47(6)).
	if terminalTransfer(cur.State) || !s.transferWritable(ctx, subj, cur) {
		return Transfer{}, errTransferNotFound
	}
	if err := s.transferCheck(ctx, subj, cur.SourceNodeID, cur.TargetNodeID); err != nil {
		return Transfer{}, err
	}
	var out Transfer
	err = db.InTx(ctx, s.Pool, func(tx pgx.Tx) error {
		t, err := getTransfer(ctx, tx, cur.ID, true)
		if err != nil {
			return err
		}
		out = t
		switch {
		case t.State == TransferCanceling || t.State == TransferCanceled:
			return nil // already canceling or canceled
		case terminalTransfer(t.State):
			return errTransferNotFound
		case !beforeCommitting(t.State):
			return errTransferCommitted
		}
		if err := s.beginCancel(ctx, tx, &t, TransferCanceled, nil); err != nil {
			return err
		}
		out = t
		p, err := activity.Properties(genactivity.AdminServerTransferCancelProperties{State: TransferCanceling})
		if err != nil {
			return err
		}
		return s.recordAdmin(ctx, tx, subj, t.ServerID, genactivity.AdminServerTransferCancel, p, serverSubject(t.ServerID), subject("transfer", t.ID))
	})
	return out, err
}

// beginCancel moves a transfer before committing to canceling (D9, D30):
// outcome is the terminal state the cleanup ends in (canceled, or failed
// with code). The caller holds the transfer row.
func (s *Service) beginCancel(ctx context.Context, tx pgx.Tx, t *Transfer, outcome string, code *string) error {
	t.State, t.CancelOutcome = TransferCanceling, &outcome
	if code != nil {
		t.ErrorCode = code
	}
	// Review H1: the attempt's commands are no longer current, so a pending
	// PrepareTransferIn or TransferOut is never delivered after the cancel.
	if _, err := tx.Exec(ctx, `UPDATE servers.transfers SET state='canceling', cancel_outcome=$2, error_code=coalesce($3, error_code),
 next_step_at=NULL, prepare_command_id=NULL, out_command_id=NULL WHERE id=$1`, t.ID, outcome, code); err != nil {
		return err
	}
	t.PrepareCommandID, t.OutCommandID = nil, nil
	return s.wake(ctx, tx, t.ID)
}

// RevertTransfer starts the revert of a commit_failed transfer (D24, D37):
// reverting; the engine asks the target (or records a target deletion
// record when it is offline) before it moves the server back.
func (s *Service) RevertTransfer(ctx context.Context, subj authz.Subject, serverID string) (Transfer, error) {
	if !ids.Valid(ids.Server, serverID) {
		return Transfer{}, errTransferNotFound
	}
	if err := s.adminAny(ctx, subj, permissions.AdminServersTransfer); err != nil {
		return Transfer{}, err
	}
	cur, err := currentTransfer(ctx, s.Pool, serverID)
	if err != nil {
		return Transfer{}, err
	}
	if !s.transferWritable(ctx, subj, cur) {
		return Transfer{}, errTransferNotFound // review L5
	}
	if err := s.transferCheck(ctx, subj, cur.SourceNodeID, cur.TargetNodeID); err != nil {
		return Transfer{}, err
	}
	var out Transfer
	err = db.InTx(ctx, s.Pool, func(tx pgx.Tx) error {
		t, err := getTransfer(ctx, tx, cur.ID, true)
		if err != nil {
			return err
		}
		out = t
		switch t.State {
		case TransferReverting, TransferReverted:
			return nil
		case TransferCommitFailed:
		default:
			return errRevertState
		}
		// SPEC-0011 D50: never move a server back onto a decommissioned
		// source; it stays on the target.
		if lost, err := s.Infra.Decommissioned(ctx, tx, t.SourceNodeID); err != nil {
			return err
		} else if lost {
			return problem.New(apierrors.Conflict, "The source node is decommissioned; the server cannot move back to it.")
		}
		if _, err := tx.Exec(ctx, `UPDATE servers.transfers SET state='reverting', next_step_at=NULL WHERE id=$1`, t.ID); err != nil {
			return err
		}
		t.State = TransferReverting
		out = t
		// D13, D42: the admin's revert; target_state tells which D37 path
		// it takes: online (CancelTransfer confirmed first) or offline (a
		// target deletion record).
		node, err := s.Infra.GetNode(ctx, tx, t.TargetNodeID)
		if err != nil {
			return err
		}
		targetState := "offline"
		if node.Online(s.Clock.Now()) {
			targetState = "online"
		}
		p, err := activity.Properties(genactivity.AdminServerTransferRevertProperties{SourceNodeId: t.SourceNodeID,
			TargetNodeId: t.TargetNodeID, TargetState: targetState})
		if err != nil {
			return err
		}
		if err := s.recordAdmin(ctx, tx, subj, t.ServerID, genactivity.AdminServerTransferRevert, p, serverSubject(t.ServerID), subject("transfer", t.ID)); err != nil {
			return err
		}
		return s.wake(ctx, tx, t.ID)
	})
	return out, err
}

// Batch is a transfer batch with its entries (D12).
type Batch struct {
	ID           string
	TargetNodeID string
	RequestedBy  *string
	CreatedAt    time.Time
	Transfers    []Transfer // every transfer of the batch, oldest first
}

// BatchInput is a validated TransferBatchCreate (D12).
type BatchInput struct {
	ServerIDs         []string
	TargetNodeID      string
	Auto              AutoSelection
	TakeRepository    bool
	StartOnCompletion bool
}

// BatchEncoder renders the 202 body of a batch create.
type BatchEncoder func(Batch) ([]byte, error)

// CreateBatch creates one pending transfer per server in one transaction
// under the node rows (lockTransferStart, D12): any refusal refuses the whole
// batch; a server with a non-terminal transfer is 409 transfer_exists.
func (s *Service) CreateBatch(ctx context.Context, subj authz.Subject, in BatchInput, idemKey *string, encode BatchEncoder) (TransferResult, error) {
	if err := s.Authz.Check(ctx, subj, permissions.AdminServersTransfer, authz.AdminNode(in.TargetNodeID)); err != nil {
		return TransferResult{}, denied(err)
	}
	if len(in.ServerIDs) == 0 || len(in.ServerIDs) > MaxBatchServers {
		return TransferResult{}, problem.Validation(problem.Field("/server_ids", apierrors.ValidationFailed))
	}
	seen := map[string]bool{}
	for i, id := range in.ServerIDs {
		if !ids.Valid(ids.Server, id) || seen[id] {
			return TransferResult{}, problem.Validation(problem.Field("/server_ids/"+itoa(i), apierrors.ValidationFailed))
		}
		seen[id] = true
	}
	// The servers' nodes, checked before any lock (403 for an unheld node).
	sources := map[string]string{}
	for i, id := range in.ServerIDs {
		srv, err := s.load(ctx, s.Pool, id)
		if errors.Is(err, errNotFound) {
			return TransferResult{}, problem.Validation(problem.Field("/server_ids/"+itoa(i), apierrors.ValidationFailed))
		}
		if err != nil {
			return TransferResult{}, err
		}
		if srv.NodeID == in.TargetNodeID {
			return TransferResult{}, problem.Validation(problem.Field("/server_ids/"+itoa(i), apierrors.ValidationFailed))
		}
		if err := s.transferCheck(ctx, subj, srv.NodeID); err != nil {
			return TransferResult{}, err
		}
		sources[id] = srv.NodeID
	}
	reqHash := hashTransfer("batch", in)
	var res TransferResult
	err := db.InTx(ctx, s.Pool, func(tx pgx.Tx) error {
		// Every server before the first row that names the requester: the
		// key, the batch, a transfer.
		if replay, err := s.withIdempotencyKey(ctx, tx, subj, idemKey, reqHash, func() error {
			return s.lockTransferStart(ctx, tx, in.TargetNodeID, slices.Collect(maps.Values(sources)), in.ServerIDs...)
		}); err != nil || replay != nil {
			if replay != nil {
				res = TransferResult{Body: replay.Body, Replayed: true}
				return errReplay
			}
			return err
		}
		b := Batch{TargetNodeID: in.TargetNodeID, CreatedAt: s.Clock.Now()}
		if subj.UserID != "" {
			b.RequestedBy = &subj.UserID
		}
		var err error
		if b.ID, err = s.insertBatch(ctx, tx, subj, in.TargetNodeID); err != nil {
			return err
		}
		order := slices.Clone(in.ServerIDs)
		slices.Sort(order)
		for _, id := range order {
			auto := in.Auto
			auto.Count = 0
			t, err := s.admitTransfer(ctx, tx, subj, id, sources[id], TransferInput{TargetNodeID: in.TargetNodeID, Allocations: AllocationSelection{Auto: &auto},
				TakeRepository: in.TakeRepository, StartOnCompletion: in.StartOnCompletion}, &b.ID, apierrors.TransferExists)
			if err != nil {
				return err
			}
			b.Transfers = append(b.Transfers, t)
		}
		for i := range b.Transfers {
			if err := s.tryStartAttempt(ctx, tx, &b.Transfers[i]); err != nil {
				return err
			}
		}
		body, err := encode(b)
		if err != nil {
			return err
		}
		if err := s.storeIdempotency(ctx, tx, subj, idemKey, body); err != nil {
			return err
		}
		res = TransferResult{Body: body}
		return nil
	})
	if errors.Is(err, errReplay) {
		return res, nil
	}
	if err != nil {
		if transferUniqueViolation(err) {
			return TransferResult{}, errTransferExists
		}
		s.stopDigestBuild(ctx, err)
		return TransferResult{}, err
	}
	return res, nil
}

// insertBatch stores a batch row (D12).
func (s *Service) insertBatch(ctx context.Context, tx pgx.Tx, subj authz.Subject, targetNode string) (string, error) {
	id := ids.New(ids.TransferBatch)
	var by *string
	if subj.UserID != "" {
		by = &subj.UserID
	}
	_, err := tx.Exec(ctx, `INSERT INTO servers.transfer_batches (id, target_node_id, requested_by, created_at) VALUES ($1,$2,$3,$4)`,
		id, targetNode, by, s.Clock.Now())
	return id, err
}

func itoa(i int) string {
	b, _ := json.Marshal(i) //nolint:errchkjson // an int
	return string(b)
}

var errBatchNotFound = problem.New(apierrors.NotFound, "The transfer batch does not exist.")

// loadBatch reads a batch and all its transfers.
func loadBatch(ctx context.Context, q db.DBTX, batchID string) (Batch, error) {
	if !ids.Valid(ids.TransferBatch, batchID) {
		return Batch{}, errBatchNotFound
	}
	var b Batch
	err := q.QueryRow(ctx, `SELECT id, target_node_id, requested_by, created_at FROM servers.transfer_batches WHERE id=$1`, batchID).
		Scan(&b.ID, &b.TargetNodeID, &b.RequestedBy, &b.CreatedAt)
	if db.IsNoRows(err) {
		return Batch{}, errBatchNotFound
	}
	if err != nil {
		return Batch{}, err
	}
	rows, err := q.Query(ctx, `SELECT `+transferColumns+` FROM servers.transfers WHERE batch_id=$1 ORDER BY created_at, id`, batchID)
	if err != nil {
		return Batch{}, err
	}
	if b.Transfers, err = scanTransfers(rows); err != nil {
		return Batch{}, err
	}
	return b, nil
}

// GetBatch returns a batch (getTransferBatch, D12, D47(6)): admin.servers.read
// on its target node; the caller filters the listed entries with
// TransferVisible.
func (s *Service) GetBatch(ctx context.Context, subj authz.Subject, batchID string) (Batch, error) {
	if err := s.adminReadAny(ctx, subj); err != nil {
		return Batch{}, err
	}
	b, err := loadBatch(ctx, s.Pool, batchID)
	if err != nil {
		return Batch{}, err
	}
	if !s.Authz.Has(ctx, subj, permissions.AdminServersRead, authz.AdminNode(b.TargetNodeID)) {
		return Batch{}, errBatchNotFound
	}
	return b, nil
}

// TransferVisible is transferVisible for the HTTP layer (batch entries).
func (s *Service) TransferVisible(ctx context.Context, subj authz.Subject, t Transfer) bool {
	return s.transferVisible(ctx, subj, t)
}

// CancelBatch cancels every transfer of the batch before committing
// (cancelTransferBatch, D35(8)); later ones continue.
func (s *Service) CancelBatch(ctx context.Context, subj authz.Subject, batchID string) (Batch, error) {
	if err := s.adminAny(ctx, subj, permissions.AdminServersTransfer); err != nil {
		return Batch{}, err
	}
	b, err := loadBatch(ctx, s.Pool, batchID)
	if err != nil {
		return Batch{}, err
	}
	if !s.Authz.Has(ctx, subj, permissions.AdminServersRead, authz.AdminNode(b.TargetNodeID)) &&
		!s.Authz.Has(ctx, subj, permissions.AdminServersTransfer, authz.AdminNode(b.TargetNodeID)) {
		return Batch{}, errBatchNotFound // review L5
	}
	if err := s.transferCheck(ctx, subj, b.TargetNodeID); err != nil {
		return Batch{}, err
	}
	for _, t := range b.Transfers {
		if beforeCommitting(t.State) {
			if err := s.transferCheck(ctx, subj, t.SourceNodeID); err != nil {
				return Batch{}, err
			}
		}
	}
	err = db.InTx(ctx, s.Pool, func(tx pgx.Tx) error {
		list, err := lockTransfers(ctx, tx, `batch_id=$1`, batchID)
		if err != nil {
			return err
		}
		for i := range list {
			t := &list[i]
			if !beforeCommitting(t.State) {
				continue
			}
			if err := s.beginCancel(ctx, tx, t, TransferCanceled, nil); err != nil {
				return err
			}
			p, err := activity.Properties(genactivity.AdminServerTransferCancelProperties{State: TransferCanceling})
			if err != nil {
				return err
			}
			if err := s.recordAdmin(ctx, tx, subj, t.ServerID, genactivity.AdminServerTransferCancel, p, serverSubject(t.ServerID),
				subject("transfer", t.ID)); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return Batch{}, err
	}
	return loadBatch(ctx, s.Pool, batchID)
}

// networkForTransfer resolves the network of srv on the node target (SPEC-0013
// D3, SPEC-0017 D3, D4). It runs there in the mode it has: host and custom need
// admin.servers.allocations on the target and the consent of its operator, and
// custom a network of the same name and driver. The caller holds the target
// node row (LockNode).
func (s *Service) networkForTransfer(ctx context.Context, tx pgx.Tx, subj authz.Subject, srv Server, target infra.Node) (networkChoice, error) {
	if err := s.checkNetworkPermission(ctx, tx, subj, target.ID, srv.NetworkMode); err != nil {
		return networkChoice{}, err
	}
	c, err := s.resolveNetwork(ctx, tx, target, srv.NetworkMode, deref(srv.NetworkName))
	if err != nil || c.Mode != NetworkCustom {
		return c, err
	}
	source, err := s.Infra.GetNode(ctx, tx, srv.NodeID)
	if err != nil {
		return c, err
	}
	consent, err := s.Infra.Consent(ctx, tx, source)
	if err != nil {
		return c, err
	}
	if n, ok := consent.Network(c.Name); !ok || n.Driver != c.driver {
		return c, errCustomDriver
	}
	return c, nil
}

// checkTransferMounts refuses the move of srv to a node that does not accept
// the targets of its mounts there (SPEC-0017 D6): the daemon would start the
// server without them, and one below v1.13 refuses the whole transfer.
func (s *Service) checkTransferMounts(ctx context.Context, tx pgx.Tx, srv Server, target string) error {
	mounts, err := s.effectiveMounts(ctx, tx, srv.ID, target, srv.EggID)
	if err != nil || len(mounts) == 0 {
		return err
	}
	targets, err := s.mountTargetsOf(ctx, tx, target)
	if err != nil {
		return err
	}
	for _, m := range mounts {
		if inDataDir(m.TargetPath) {
			if err := targets.check(m); err != nil {
				return err
			}
		} else if !targets.accept(m.TargetPath) {
			return errTargetUnavailable
		}
	}
	return nil
}

// admitOwnAddress takes the target address of the transfer of a server with
// its own address (SPEC-0013 D3, D32(3); SPEC-0017 D4): only automatic selection
// (an explicit selection is 422 at /allocations); auto.ip, if set on a single
// transfer, must be a free usable address of the target network's ip_range
// (else 409 allocation_unavailable), the port fields are ignored, and a batch
// takes the lowest free address. The caller holds the target node row
// (LockNode); the new row is held for the transfer by the caller
// (HoldTransfer).
func (s *Service) admitOwnAddress(ctx context.Context, tx pgx.Tx, srv Server, target string, c networkChoice, sel AllocationSelection, batch bool) ([]infra.Allocation, error) {
	if sel.Auto == nil {
		return nil, problem.Validation(problem.Field("/allocations", apierrors.ValidationFailed))
	}
	want := sel.Auto.IP
	if batch {
		want = nil
	}
	a, err := s.takeAddress(ctx, tx, target, c, want, srv.ContainerPort)
	if err != nil {
		return nil, err
	}
	return []infra.Allocation{a}, nil
}
