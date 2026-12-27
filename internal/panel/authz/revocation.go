package authz

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"
	"google.golang.org/protobuf/types/known/timestamppb"

	apierrors "github.com/halvo/halvo/gen/errors"
	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/authz/store"
	"github.com/halvo/halvo/internal/panel/platform/clock"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/platform/hook"
	"github.com/halvo/halvo/internal/shared/ids"
)

// Revocations (S-03, SPEC-0003 D15, D27, D42, D47, § Behavior 6). A
// revocation is a version bump recorded in a commit-ordered log:
//
//   - The trigger bumps a version under the row lock of what it changes
//     (auth.users.auth_version for user-wide triggers, the caller does that;
//     servers.servers.grant_generation for server-scoped ones, RevokeServer
//     does that) and then calls RevokeUser or RevokeServer in the same
//     transaction.
//   - Both take the single head row FOR UPDATE, use head + 1 as seq, insert
//     the entry, write the new head and enqueue one RevokeSessions command
//     per affected node with its delivery job (the transactional outbox; no
//     network call in the transaction). The head lock is held until commit,
//     so seq order is commit order and a rollback consumes no seq.
//   - The commit also announces the commands to DirectDelivery, which delivers
//     them at once (revocation_direct.go); the job delivers what is left.
//   - Nodes receive entries by push while connected and by catch-up on every
//     Hello (entries and head from one REPEATABLE READ snapshot), or through
//     a paged version snapshot when the gap cannot be served.

// Limits (SPEC-0003 § Limits).
const (
	// RevocationCommandExpiry: a RevokeSessions command expires this long
	// after creation; an undelivered one is harmless (catch-up).
	RevocationCommandExpiry = 15 * time.Minute
	// RevocationRetention: log rows are kept this long.
	RevocationRetention = 7 * 24 * time.Hour
	// MaxCatchUp bounds the entries of one Hello; more need a snapshot.
	MaxCatchUp = 10_000
	// SnapshotPageSize bounds the users and servers of one snapshot page.
	SnapshotPageSize = 10_000
	// RevocationResendAfter: an unaccepted command is resent after this.
	RevocationResendAfter = 60 * time.Second
	// RevocationLostGrace: an accepted command without result this long
	// after its execution deadline becomes command_lost.
	RevocationLostGrace = 60 * time.Second
	// maxSnapshotToken bounds a page token before it is decoded.
	maxSnapshotToken = 1024
	// maxSeq bounds seq and cursor values (they fit a PostgreSQL bigint).
	maxSeq = 1 << 62
)

// Inserter enqueues River jobs inside a transaction.
type Inserter interface {
	InsertTx(ctx context.Context, tx pgx.Tx, args river.JobArgs, opts *river.InsertOpts) error
}

// CommandSender hands a command to a node's NodeLink stream; only the
// delivery calls it, never inside a transaction.
type CommandSender interface {
	Send(ctx context.Context, nodeID string, cmd *daemonv1.Command) error
}

// NodeSource lists every enrolled node (a user-wide revocation goes to
// each) and locks node rows in the panel's lock order.
type NodeSource interface {
	EnrolledNodeIDs(ctx context.Context, dbtx db.DBTX) ([]string, error)
	// LockNodesShare takes the given node rows FOR SHARE in ID order inside
	// tx (the node row comes before its command rows, doc.go).
	LockNodesShare(ctx context.Context, tx pgx.Tx, nodeIDs []string) error
}

// ServerGenerations bumps a server's grant_generation under its row lock
// (FOR UPDATE) inside the caller's transaction and returns the server's node
// and the new generation.
type ServerGenerations interface {
	BumpGrantGeneration(ctx context.Context, tx pgx.Tx, serverID string) (nodeID string, grantGeneration int64, err error)
}

// UserVersion and ServerVersion are snapshot rows.
type (
	UserVersion struct {
		UserID      string
		AuthVersion int64
	}
	ServerVersion struct {
		ServerID        string
		GrantGeneration int64
	}
)

// SnapshotSource reads one keyset page of the versions a node needs: the
// auth_version of every user with access to a server of the node, and the
// grant_generation of every server of the node.
type SnapshotSource interface {
	SnapshotUsers(ctx context.Context, dbtx db.DBTX, nodeID, after string, limit int) ([]UserVersion, error)
	SnapshotServers(ctx context.Context, dbtx db.DBTX, nodeID, after string, limit int) ([]ServerVersion, error)
}

// DeliverRevocationArgs is the River job that delivers one RevokeSessions
// command.
type DeliverRevocationArgs struct {
	CommandID string `json:"command_id"`
}

// Kind implements river.JobArgs.
func (DeliverRevocationArgs) Kind() string { return "authz.deliver_revocation" }

// RevokerDeps are the Revoker's collaborators.
type RevokerDeps struct {
	Pool      *pgxpool.Pool
	Clock     clock.Clock
	Logger    *slog.Logger
	Inserter  Inserter
	Nodes     NodeSource
	Servers   ServerGenerations
	Snapshots SnapshotSource
	Sender    CommandSender
}

// Revoker records revocations and serves them to nodes.
type Revoker struct {
	RevokerDeps
	// Hooks are the pause points of the log-order tests (AC-38).
	Hooks hook.Hooks
}

// NewRevoker returns the revoker.
func NewRevoker(d RevokerDeps) (*Revoker, error) {
	if d.Pool == nil || d.Clock == nil || d.Inserter == nil || d.Nodes == nil {
		return nil, errors.New("authz: missing revoker dependency")
	}
	if d.Logger == nil {
		d.Logger = slog.Default()
	}
	return &Revoker{RevokerDeps: d}, nil
}

// SetServers wires the server-scoped collaborators (the servers module is
// built after the revoker).
func (r *Revoker) SetServers(g ServerGenerations, s SnapshotSource) {
	r.Servers, r.Snapshots = g, s
}

// SetSender wires the connection registry (set once at startup).
func (r *Revoker) SetSender(s CommandSender) { r.Sender = s }

// RevokeUser records a user-wide revocation inside the caller's
// transaction, which has already bumped auth.users.auth_version to
// authVersion under the user row lock (FOR UPDATE). It returns the entry's
// seq.
func (r *Revoker) RevokeUser(ctx context.Context, tx pgx.Tx, userID string, authVersion int64) error {
	_, err := r.RevokeUserSeq(ctx, tx, userID, authVersion)
	return err
}

// RevokeUserSeq is RevokeUser returning the seq (tests).
func (r *Revoker) RevokeUserSeq(ctx context.Context, tx pgx.Tx, userID string, authVersion int64) (int64, error) {
	if !ids.Valid(ids.User, userID) || authVersion < 1 {
		return 0, errors.New("authz: invalid user revocation")
	}
	nodes, err := r.Nodes.EnrolledNodeIDs(ctx, tx)
	if err != nil {
		return 0, fmt.Errorf("authz: nodes: %w", err)
	}
	return r.record(ctx, tx, nodes, func(q *store.Queries, seq int64, now time.Time) error {
		return q.InsertUserEntry(ctx, store.InsertUserEntryParams{Seq: seq, UserID: &userID, AuthVersion: &authVersion, CreatedAt: now})
	})
}

// RevokeServer bumps servers.servers.grant_generation under the server row
// lock and records a server-scoped revocation for the server's node, inside
// the caller's transaction (later triggers: permission change, subuser
// removal, suspension, server deletion). It returns the entry's seq and the
// new generation.
func (r *Revoker) RevokeServer(ctx context.Context, tx pgx.Tx, serverID string) (seq, grantGeneration int64, err error) {
	if r.Servers == nil {
		return 0, 0, errors.New("authz: no server generations wired")
	}
	if !ids.Valid(ids.Server, serverID) {
		return 0, 0, errors.New("authz: invalid server revocation")
	}
	nodeID, gg, err := r.Servers.BumpGrantGeneration(ctx, tx, serverID)
	if err != nil {
		return 0, 0, err
	}
	seq, err = r.record(ctx, tx, []string{nodeID}, func(q *store.Queries, seq int64, now time.Time) error {
		return q.InsertServerEntry(ctx, store.InsertServerEntryParams{Seq: seq, ServerID: &serverID, NodeID: &nodeID, GrantGeneration: &gg, CreatedAt: now})
	})
	return seq, gg, err
}

// record reserves seq = head + 1 under the head row lock, writes the entry
// and the new head, and enqueues one command per node.
func (r *Revoker) record(ctx context.Context, tx pgx.Tx, nodes []string, insert func(q *store.Queries, seq int64, now time.Time) error) (int64, error) {
	q := store.New(tx)
	head, err := q.LockHead(ctx)
	if err != nil {
		return 0, fmt.Errorf("authz: lock revocation head: %w", err)
	}
	seq := head + 1
	r.Hooks.Run(ctx, hook.RevocationReserved)
	now := r.Clock.Now()
	if err := insert(q, seq, now); err != nil {
		return 0, fmt.Errorf("authz: insert revocation: %w", err)
	}
	if err := q.SetHead(ctx, seq); err != nil {
		return 0, fmt.Errorf("authz: set revocation head: %w", err)
	}
	commands := make([]string, 0, len(nodes))
	for _, nodeID := range nodes {
		id := ids.New(ids.Command)
		commands = append(commands, id)
		if err := q.InsertRevocationCommand(ctx, store.InsertRevocationCommandParams{
			ID: id, NodeID: nodeID, Seq: seq, ExpiresAt: now.Add(RevocationCommandExpiry), CreatedAt: now,
		}); err != nil {
			return 0, fmt.Errorf("authz: insert revocation command: %w", err)
		}
		if err := r.Inserter.InsertTx(ctx, tx, DeliverRevocationArgs{CommandID: id}, &river.InsertOpts{Queue: RevocationQueue}); err != nil {
			return 0, fmt.Errorf("authz: enqueue revocation delivery: %w", err)
		}
	}
	if err := notifyCommands(ctx, tx, commands); err != nil {
		return 0, err
	}
	r.Hooks.Run(ctx, hook.RevocationWritten)
	return seq, nil
}

// CatchUp is the revocation part of a HelloResponse.
type CatchUp struct {
	Entries          []*daemonv1.RevocationEntry
	Head             uint64
	SnapshotRequired bool
}

// CatchUp returns every entry cursor < seq ≤ head that concerns the node
// (every user entry, the server entries of the node's servers), ascending,
// with head, all from one REPEATABLE READ snapshot: every seq ≤ head in it
// is committed and visible. More than MaxCatchUp entries, a cursor below the
// oldest retained seq or above head set SnapshotRequired.
func (r *Revoker) CatchUp(ctx context.Context, nodeID string, cursor uint64) (CatchUp, error) {
	var out CatchUp
	if cursor > maxSeq {
		return CatchUp{}, errors.New("authz: cursor out of range")
	}
	cur := int64(cursor)
	err := db.InReadSnapshot(ctx, r.Pool, func(tx pgx.Tx) error {
		q := store.New(tx)
		head, err := q.GetHead(ctx)
		if err != nil {
			return err
		}
		out.Head = uint64(head) //nolint:gosec // head >= 0 (check constraint)
		switch {
		case cur == head:
			return nil
		case cur > head:
			out.SnapshotRequired = true
			return nil
		}
		oldest, err := q.OldestSeq(ctx)
		if err != nil {
			return err
		}
		if oldest == 0 || cur+1 < oldest {
			out.SnapshotRequired = true
			return nil
		}
		rows, err := q.NodeEntries(ctx, store.NodeEntriesParams{Cursor: cur, Head: head, NodeID: &nodeID, Max: MaxCatchUp + 1})
		if err != nil {
			return err
		}
		if len(rows) > MaxCatchUp {
			out.SnapshotRequired = true
			return nil
		}
		out.Entries = make([]*daemonv1.RevocationEntry, 0, len(rows))
		for _, e := range rows {
			out.Entries = append(out.Entries, entryProto(e.Seq, e.Kind, e.UserID, e.AuthVersion, e.ServerID, e.GrantGeneration))
		}
		return nil
	})
	if err != nil {
		return CatchUp{}, fmt.Errorf("authz: catch-up: %w", err)
	}
	if out.SnapshotRequired {
		out.Entries = nil
	}
	return out, nil
}

func entryProto(seq int64, kind string, userID *string, av *int64, serverID *string, gg *int64) *daemonv1.RevocationEntry {
	e := &daemonv1.RevocationEntry{Seq: uint64(seq)} //nolint:gosec // seq >= 1
	switch {
	case kind == "user" && userID != nil && av != nil:
		e.Target = &daemonv1.RevocationEntry_User{User: &daemonv1.UserVersion{UserId: *userID, AuthVersion: uint64(*av)}} //nolint:gosec // >= 1
	case kind == "server" && serverID != nil && gg != nil:
		e.Target = &daemonv1.RevocationEntry_Server{Server: &daemonv1.ServerVersion{ServerId: *serverID, GrantGeneration: uint64(*gg)}} //nolint:gosec // >= 1
	}
	return e
}

// keysetID bounds the keyset position of a page token: empty or an ID-like
// string (it is only ever a query parameter).
var keysetID = regexp.MustCompile(`^([a-z]{3,4}_[0-9a-z]{26})?$`)

// ErrSnapshotToken is a malformed, foreign or stale snapshot page token.
var ErrSnapshotToken = errors.New("authz: invalid snapshot page token")

// snapshotToken continues a snapshot: the node it belongs to, the head of
// its first page, the phase (users, then servers) and the last ID served.
type snapshotToken struct {
	Version int    `json:"v"`
	Node    string `json:"n"`
	Head    int64  `json:"h"`
	Phase   string `json:"p"`
	After   string `json:"a"`
}

func (t snapshotToken) encode() string {
	b, _ := json.Marshal(t) //nolint:errchkjson // plain struct
	return base64.RawURLEncoding.EncodeToString(b)
}

// Snapshot serves one page of GetRevocationSnapshot for the node (S-04: a
// token of another node is refused). The first page (empty token) reads the
// log head and the versions in one REPEATABLE READ snapshot; that head
// becomes the node's cursor after the last page. A later page reads its
// own snapshot: versions only grow, so every version it returns is at least
// the one current at head, and applying them (max) is safe. With the M1
// quota of 100 servers per node a snapshot fits one page.
//
// fence runs first in each page's transaction and binds it to the asserted
// node and epoch (node row FOR SHARE).
func (r *Revoker) Snapshot(ctx context.Context, nodeID, pageToken string, fence func(ctx context.Context, tx pgx.Tx) error) (*daemonv1.GetRevocationSnapshotResponse, error) {
	if r.Snapshots == nil {
		return nil, errors.New("authz: no snapshot source wired")
	}
	tok := snapshotToken{Version: 1, Node: nodeID, Head: -1, Phase: "u"}
	if pageToken != "" {
		var err error
		if tok, err = decodeSnapshotToken(pageToken, nodeID); err != nil {
			return nil, err
		}
	}
	var res *daemonv1.GetRevocationSnapshotResponse
	start := tok
	err := db.InSnapshotTx(ctx, r.Pool, func(tx pgx.Tx) error {
		res, tok = &daemonv1.GetRevocationSnapshotResponse{}, start
		if err := fence(ctx, tx); err != nil {
			return err
		}
		head, err := store.New(tx).GetHead(ctx)
		if err != nil {
			return err
		}
		if tok.Head < 0 {
			tok.Head = head
		} else if tok.Head > head {
			return ErrSnapshotToken
		}
		room := SnapshotPageSize
		if tok.Phase == "u" {
			users, err := r.Snapshots.SnapshotUsers(ctx, tx, nodeID, tok.After, room+1)
			if err != nil {
				return err
			}
			if len(users) > room {
				users = users[:room]
				res.NextPageToken = snapshotToken{Version: 1, Node: nodeID, Head: tok.Head, Phase: "u", After: users[room-1].UserID}.encode()
			}
			for _, u := range users {
				res.Users = append(res.Users, &daemonv1.UserVersion{UserId: u.UserID, AuthVersion: uint64(u.AuthVersion)}) //nolint:gosec // >= 1
			}
			if res.NextPageToken != "" {
				return nil
			}
			room -= len(users)
			tok.Phase, tok.After = "s", ""
			if room == 0 {
				res.NextPageToken = snapshotToken{Version: 1, Node: nodeID, Head: tok.Head, Phase: "s"}.encode()
				return nil
			}
		}
		servers, err := r.Snapshots.SnapshotServers(ctx, tx, nodeID, tok.After, room+1)
		if err != nil {
			return err
		}
		if len(servers) > room {
			servers = servers[:room]
			res.NextPageToken = snapshotToken{Version: 1, Node: nodeID, Head: tok.Head, Phase: "s", After: servers[room-1].ServerID}.encode()
		}
		for _, s := range servers {
			res.Servers = append(res.Servers, &daemonv1.ServerVersion{ServerId: s.ServerID, GrantGeneration: uint64(s.GrantGeneration)}) //nolint:gosec // >= 1
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("authz: snapshot: %w", err)
	}
	res.Head = uint64(tok.Head) //nolint:gosec // head >= 0
	return res, nil
}

func decodeSnapshotToken(s, nodeID string) (snapshotToken, error) {
	if len(s) > maxSnapshotToken {
		return snapshotToken{}, ErrSnapshotToken
	}
	b, err := base64.RawURLEncoding.Strict().DecodeString(s)
	if err != nil {
		return snapshotToken{}, ErrSnapshotToken
	}
	var t snapshotToken
	if err := json.Unmarshal(b, &t); err != nil {
		return snapshotToken{}, ErrSnapshotToken
	}
	switch {
	case t.Version != 1, t.Node != nodeID, t.Head < 0, t.Head > maxSeq:
		return snapshotToken{}, ErrSnapshotToken
	case (t.Phase == "u" || t.Phase == "s") && keysetID.MatchString(t.After):
	default:
		return snapshotToken{}, ErrSnapshotToken
	}
	return t, nil
}

// Command statuses (as servers.commands; § Behavior 6, revocation command
// state machine).
const (
	statusPending   = "pending"
	statusSent      = "sent"
	statusAccepted  = "accepted"
	statusSucceeded = "succeeded"
	statusFailed    = "failed"
)

// DeliveryOutcome tells the delivery job what to do next.
type DeliveryOutcome struct {
	Done  bool
	Retry time.Duration
}

// Deliver runs one delivery attempt of a RevokeSessions command, outside any
// transaction: it expires the command at expires_at, sends it otherwise and
// asks to be run again after RevocationResendAfter until it is accepted.
// Attempts may overlap: the node applies a command once and answers a second
// one from its journal.
func (r *Revoker) Deliver(ctx context.Context, cmdID string) (DeliveryOutcome, error) {
	return r.deliver(ctx, cmdID, r.send)
}

// send hands a command to the node's stream within revocationSendTimeout.
func (r *Revoker) send(ctx context.Context, nodeID string, cmd *daemonv1.Command) error {
	ctx, cancel := context.WithTimeout(ctx, revocationSendTimeout)
	defer cancel()
	return r.Sender.Send(ctx, nodeID, cmd)
}

func (r *Revoker) deliver(ctx context.Context, cmdID string, send func(context.Context, string, *daemonv1.Command) error) (DeliveryOutcome, error) {
	q := store.New(r.Pool)
	cmd, err := q.GetRevocationCommand(ctx, cmdID)
	if db.IsNoRows(err) {
		return DeliveryOutcome{Done: true}, nil
	}
	if err != nil {
		return DeliveryOutcome{}, fmt.Errorf("authz: get revocation command: %w", err)
	}
	if cmd.Status != statusPending && cmd.Status != statusSent {
		return DeliveryOutcome{Done: true}, nil
	}
	now := r.Clock.Now()
	if !now.Before(cmd.ExpiresAt) {
		if _, err := q.ExpireRevocation(ctx, store.ExpireRevocationParams{ID: cmdID, Now: &now}); err != nil {
			return DeliveryOutcome{}, fmt.Errorf("authz: expire revocation command: %w", err)
		}
		return DeliveryOutcome{Done: true}, nil
	}
	remaining := cmd.ExpiresAt.Sub(now)
	if cmd.Status == statusSent && cmd.SentAt != nil {
		// The direct attempt or the job was first: give the node its time.
		if left := cmd.SentAt.Add(RevocationResendAfter).Sub(now); left > 0 {
			return DeliveryOutcome{Retry: min(left, remaining)}, nil
		}
	}
	backoff := min(min(max(now.Sub(cmd.CreatedAt)/10, time.Second), RevocationResendAfter), remaining)
	msg := &daemonv1.Command{CommandId: cmd.ID, ExpiresAt: timestamppb.New(cmd.ExpiresAt), Action: &daemonv1.Command_RevokeSessions{
		RevokeSessions: &daemonv1.RevokeSessions{Revocation: entryProto(cmd.Seq, cmd.Kind, cmd.UserID, cmd.AuthVersion, cmd.ServerID, cmd.GrantGeneration)},
	}}
	if r.Sender == nil {
		return DeliveryOutcome{Retry: backoff}, nil
	}
	if sendErr := send(ctx, cmd.NodeID, msg); sendErr != nil {
		r.Logger.DebugContext(ctx, "revocation not delivered yet", "command_id", cmd.ID, "node_id", cmd.NodeID, "reason", sendErr.Error())
		return DeliveryOutcome{Retry: backoff}, nil
	}
	if _, err := q.MarkRevocationSent(ctx, store.MarkRevocationSentParams{ID: cmd.ID, Now: &now}); err != nil {
		return DeliveryOutcome{}, fmt.Errorf("authz: mark revocation sent: %w", err)
	}
	return DeliveryOutcome{Retry: min(RevocationResendAfter, remaining)}, nil
}

// lockOwn locks a revocation command of the node inside the caller's
// NodeLink transaction (node row first). found is false for an unknown
// command or one of another node: the caller then tries the servers module.
func lockOwn(ctx context.Context, tx pgx.Tx, nodeID, cmdID string) (store.LockRevocationCommandRow, bool, error) {
	if !ids.Valid(ids.Command, cmdID) {
		return store.LockRevocationCommandRow{}, false, nil
	}
	row, err := store.New(tx).LockRevocationCommand(ctx, store.LockRevocationCommandParams{ID: cmdID, NodeID: nodeID})
	if db.IsNoRows(err) {
		return store.LockRevocationCommandRow{}, false, nil
	}
	if err != nil {
		return store.LockRevocationCommandRow{}, false, fmt.Errorf("authz: lock revocation command: %w", err)
	}
	return row, true, nil
}

func open(status string) bool {
	return status == statusPending || status == statusSent || status == statusAccepted
}

// ApplyAccepted applies a CommandAccepted (or an open Hello entry) to a
// revocation command of the node; a final command is unchanged.
func (r *Revoker) ApplyAccepted(ctx context.Context, tx pgx.Tx, nodeID, cmdID string, deadline *time.Time) (bool, error) {
	row, found, err := lockOwn(ctx, tx, nodeID, cmdID)
	if !found || err != nil {
		return found, err
	}
	if !open(row.Status) {
		return true, nil
	}
	now := r.Clock.Now()
	if err := store.New(tx).MarkRevocationAccepted(ctx, store.MarkRevocationAcceptedParams{ID: cmdID, ExecutionDeadline: deadline, Now: &now}); err != nil {
		return true, fmt.Errorf("authz: accept revocation command: %w", err)
	}
	return true, nil
}

// ApplyResult applies a final CommandResult to a revocation command of the
// node; errorCode is nil for success. A late result replaces command_lost
// only; every other final state is unchanged.
func (r *Revoker) ApplyResult(ctx context.Context, tx pgx.Tx, nodeID, cmdID string, errorCode *string) (bool, error) {
	row, found, err := lockOwn(ctx, tx, nodeID, cmdID)
	if !found || err != nil {
		return found, err
	}
	lost := row.Status == statusFailed && row.ErrorCode != nil && *row.ErrorCode == string(apierrors.CommandLost)
	if !open(row.Status) && !lost {
		return true, nil
	}
	status := statusSucceeded
	if errorCode != nil {
		status = statusFailed
	}
	now := r.Clock.Now()
	if err := store.New(tx).CompleteRevocation(ctx, store.CompleteRevocationParams{ID: cmdID, Status: status, ErrorCode: errorCode, CompletedAt: &now}); err != nil {
		return true, fmt.Errorf("authz: complete revocation command: %w", err)
	}
	return true, nil
}

const sweepPage = 500

// sweepMaxPages bounds one sweep per scan (as the servers command sweep).
const sweepMaxPages = 200

// Sweep expires undelivered revocation commands and marks accepted ones
// without a result command_lost 60 s after their execution deadline. Both
// are single-row conditional updates.
func (r *Revoker) Sweep(ctx context.Context) error {
	now := r.Clock.Now()
	q := store.New(r.Pool)
	after := ""
	for range sweepMaxPages {
		page, err := q.ExpirableRevocations(ctx, store.ExpirableRevocationsParams{Now: now, After: after, Max: sweepPage})
		if err != nil {
			return fmt.Errorf("authz: expirable revocations: %w", err)
		}
		for _, id := range page {
			if _, err := q.ExpireRevocation(ctx, store.ExpireRevocationParams{ID: id, Now: &now}); err != nil {
				return fmt.Errorf("authz: expire revocation command: %w", err)
			}
		}
		if len(page) < sweepPage {
			break
		}
		after = page[len(page)-1]
	}
	after = ""
	cutoff := now.Add(-RevocationLostGrace)
	for range sweepMaxPages {
		page, err := q.LostRevocations(ctx, store.LostRevocationsParams{Cutoff: &cutoff, After: after, Max: sweepPage})
		if err != nil {
			return fmt.Errorf("authz: lost revocations: %w", err)
		}
		for _, id := range page {
			if _, err := q.LoseRevocation(ctx, store.LoseRevocationParams{ID: id, Now: &now, Cutoff: &cutoff}); err != nil {
				return fmt.Errorf("authz: lose revocation command: %w", err)
			}
		}
		if len(page) < sweepPage {
			break
		}
		after = page[len(page)-1]
	}
	return nil
}

// pruneBatch bounds the log rows of one prune transaction.
const pruneBatch = 1000

// Prune deletes log rows and their commands older than
// RevocationRetention, in batches. Each batch first locks the nodes of its
// commands FOR SHARE in ID order, then deletes the command rows and then the
// log rows: the lock order of Hello and message processing (node row, then
// command rows; doc.go), so pruning cannot deadlock against them. A node
// whose cursor is older than the oldest kept seq gets snapshot_required on
// its next Hello.
func (r *Revoker) Prune(ctx context.Context) error {
	before := r.Clock.Now().Add(-RevocationRetention)
	for {
		n := 0
		err := db.InTx(ctx, r.Pool, func(tx pgx.Tx) error {
			q := store.New(tx)
			seqs, err := q.PrunableSeqs(ctx, store.PrunableSeqsParams{Before: before, Max: pruneBatch})
			if err != nil || len(seqs) == 0 {
				return err
			}
			n = len(seqs)
			nodes, err := q.NodesOfSeqs(ctx, seqs)
			if err != nil {
				return err
			}
			if err := r.Nodes.LockNodesShare(ctx, tx, nodes); err != nil {
				return err
			}
			if _, err := q.DeleteCommandsOfSeqs(ctx, seqs); err != nil {
				return err
			}
			_, err = q.DeleteEntries(ctx, seqs)
			return err
		})
		if err != nil {
			return fmt.Errorf("authz: prune: %w", err)
		}
		if n < pruneBatch {
			return nil
		}
	}
}
