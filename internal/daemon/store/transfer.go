package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"github.com/halvo/halvo/internal/daemon/fs"
)

// transfersSchema holds one SPEC-0011 transfer journal per server on each
// side (D10, D24, D35(5)): the target's claim with its staging and publish
// cursor, the source's write fence. A row survives a daemon restart until
// CommitTransferIn registered the server and cleaned up (target),
// CancelTransfer or DeleteServer (both sides).
const transfersSchema = `CREATE TABLE IF NOT EXISTS transfers (server_id TEXT PRIMARY KEY, data BLOB NOT NULL);
CREATE TABLE IF NOT EXISTS transfer_tombstones (transfer_id TEXT PRIMARY KEY, server_id TEXT NOT NULL, created INTEGER NOT NULL);
CREATE INDEX IF NOT EXISTS transfer_tombstones_created ON transfer_tombstones (created);`

// Transfer tombstones (TASK-0105 H1 follow-up): a CancelTransfer of a
// transfer this node holds no journal for, or whose source fence it
// released, records its transfer ID, so a later, stale TransferOut or
// PrepareTransferIn of that transfer is refused instead of stopping and
// fencing the server. Bounded: at most TransferTombstoneLimit rows (the
// oldest go first) and TransferTombstoneTTL old.
const (
	TransferTombstoneLimit = 10000
	TransferTombstoneTTL   = 7 * 24 * time.Hour
)

// transferTombstoneLimit is TransferTombstoneLimit; tests lower it so the
// bound is checked without ten thousand inserts under the race detector.
var transferTombstoneLimit = TransferTombstoneLimit

// Transfer sides.
const (
	TransferSource = "source"
	TransferTarget = "target"
)

// Target transfer phases (TransferJournal.Phase). Each is written before
// the effect it names starts; only verified and later survive a restart
// unchanged (D10: a crash fails a running attempt, D24: a verified staging
// tree and a publication resume).
const (
	TransferClaimed    = "claimed"    // data directory provisioned, staging open
	TransferStreaming  = "streaming"  // the attempt's one stream request runs
	TransferFailed     = "failed"     // the attempt failed; staging discarded
	TransferVerified   = "verified"   // every section extracted and verified
	TransferPublishing = "publishing" // CommitTransferIn publishes (cursor)
	TransferPublished  = "published"  // live tree published, server registered
	TransferFenced     = "fenced"     // source: stopped and write-fenced
)

// TransferJournal is one side of one transfer. It holds no secret: the
// stream token and the repository password live only in memory for the
// attempt (a restart fails the attempt, D10, so they are never persisted;
// SPEC-0011 D47(1)).
type TransferJournal struct {
	TransferID string `json:"transfer_id"`
	ServerID   string `json:"server_id"`
	Side       string `json:"side"`
	Attempt    uint32 `json:"attempt"`
	Phase      string `json:"phase"`
	// CommandID is the command of the current attempt (PrepareTransferIn on
	// the target, TransferOut on the source).
	CommandID string `json:"command_id,omitempty"`
	// Deadline is the absolute deadline of the current phase, set at its
	// acceptance and never extended (D10).
	Deadline time.Time `json:"deadline,omitzero"`
	// FailureCode is the catalog code of a failed attempt.
	FailureCode string `json:"failure_code,omitempty"`

	// Target: the claim (D3, D26, D30).
	SourceNodeID    string        `json:"source_node_id,omitempty"`
	TokenJTI        string        `json:"token_jti,omitempty"`
	Spec            []byte        `json:"spec,omitempty"`
	DiskLimit       int64         `json:"disk_limit,omitempty"`
	AdmittedBytes   int64         `json:"admitted_bytes,omitempty"`
	StreamStarted   bool          `json:"stream_started,omitempty"`
	Stage           fs.TempRecord `json:"stage,omitzero"`
	PublishCursor   []byte        `json:"publish_cursor,omitempty"`
	Published       bool          `json:"published,omitempty"`
	Registered      bool          `json:"registered,omitempty"`
	ReceivedBytes   uint64        `json:"received_bytes,omitempty"`
	ReceivedFiles   uint64        `json:"received_files,omitempty"`
	ReceivedTotal   uint64        `json:"received_entries,omitempty"`
	CommitAttempt   uint32        `json:"commit_attempt,omitempty"`
	CommitCommand   string        `json:"commit_command,omitempty"`
	DataProvisioned bool          `json:"data_provisioned,omitempty"`

	// Target: a taken node-local repository (D26, D47).
	RepositoryID            string        `json:"repository_id,omitempty"`
	AdmittedRepositoryBytes int64         `json:"admitted_repository_bytes,omitempty"`
	RepositoryStage         fs.TempRecord `json:"repository_stage,omitzero"`
	RepositoryProvisioned   bool          `json:"repository_provisioned,omitempty"`
	RepositoryPublished     bool          `json:"repository_published,omitempty"`
	RepositoryCursor        []byte        `json:"repository_cursor,omitempty"`

	// Reverted marks a published target that a CancelTransfer (D37
	// revert) removes: its repository goes with it.
	Reverted bool `json:"reverted,omitempty"`

	// Source: the write fence (D35(5)) and the last attempt's measurement.
	TargetNodeID string `json:"target_node_id,omitempty"`
	DataBytes    int64  `json:"data_bytes,omitempty"`
}

// ErrTransferConflict refuses a journal for a server that already has one of
// another transfer.
var ErrTransferConflict = errors.New("store: another transfer journal exists")

// ErrTransferStale refuses a write of an attempt older than the journaled
// one (compare-and-set on the attempt, D10: late results of an old attempt
// are ignored).
var ErrTransferStale = errors.New("store: stale transfer attempt")

// Transfer returns the transfer journal of a server, or nil.
func (s *Store) Transfer(ctx context.Context, serverID string) (*TransferJournal, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var j TransferJournal
	ok, err := s.getJSON(ctx, "transfers", serverID, &j)
	if err != nil || !ok {
		return nil, err
	}
	return &j, nil
}

// Transfers lists every transfer journal by server ID.
func (s *Store) Transfers(ctx context.Context) (map[string]*TransferJournal, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return listJSON[TransferJournal](ctx, s, "transfers")
}

// SaveTransfer writes a journal, and c in the same transaction when set. A
// journal of another transfer for the same server is refused.
func (s *Store) SaveTransfer(ctx context.Context, j *TransferJournal, c *Command) error {
	if j == nil || j.ServerID == "" || j.TransferID == "" {
		return errors.New("store: invalid transfer journal")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var old TransferJournal
	ok, err := s.getJSON(ctx, "transfers", j.ServerID, &old)
	if err != nil {
		return err
	}
	if ok && old.TransferID != j.TransferID {
		return ErrTransferConflict
	}
	if ok && old.Attempt > j.Attempt {
		// D10: an older attempt never writes over a newer one.
		return ErrTransferStale
	}
	if c == nil {
		return s.putJSON(ctx, "transfers", j.ServerID, j)
	}
	return s.commitWith(ctx, nil, []*Command{c}, nil, false, func(tx *sql.Tx) error {
		b, e := json.Marshal(j)
		if e != nil {
			return e
		}
		_, e = tx.ExecContext(ctx, "INSERT INTO transfers VALUES (?,?) ON CONFLICT(server_id) DO UPDATE SET data=excluded.data", j.ServerID, b)
		return e
	})
}

// ClearTransfer deletes the journal of transferID for serverID.
func (s *Store) ClearTransfer(ctx context.Context, serverID, transferID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.db.ExecContext(ctx, "DELETE FROM transfers WHERE server_id=? AND json_extract(data,'$.transfer_id')=?", serverID, transferID)
	return err
}

// ClearTransferForDelete deletes every transfer journal of serverID (the
// deletion protocol owns the cleanup of its effects).
func (s *Store) ClearTransferForDelete(ctx context.Context, serverID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.db.ExecContext(ctx, "DELETE FROM transfers WHERE server_id=?", serverID)
	return err
}

// ClearDeletionTombstone removes a done deletion record so a transfer can
// claim the server again (SPEC-0011 D35(4): a tombstone allows a transfer
// back). A record that is not done is never removed.
func (s *Store) ClearDeletionTombstone(ctx context.Context, serverID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.db.ExecContext(ctx, "DELETE FROM deletions WHERE server_id=? AND json_extract(data,'$.phase')='done'", serverID)
	return err
}

// ClearManifest forgets every recovery-area record of rootID (a removed
// repository root of a transfer).
func (s *Store) ClearManifest(ctx context.Context, rootID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.db.ExecContext(ctx, "DELETE FROM temp_manifest WHERE root_id=?", rootID)
	return err
}

// AddTransferTombstone records that transferID was canceled on this node.
func (s *Store) AddTransferTombstone(ctx context.Context, transferID, serverID string, now time.Time) error {
	if transferID == "" || serverID == "" {
		return errors.New("store: invalid transfer tombstone")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err = tx.ExecContext(ctx, "INSERT INTO transfer_tombstones VALUES (?,?,?) ON CONFLICT(transfer_id) DO NOTHING", transferID, serverID, now.Unix()); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, "DELETE FROM transfer_tombstones WHERE transfer_id IN (SELECT transfer_id FROM transfer_tombstones ORDER BY created DESC, transfer_id LIMIT -1 OFFSET ?)", transferTombstoneLimit); err != nil {
		return err
	}
	return tx.Commit()
}

// TransferTombstoned reports whether transferID was canceled on this node.
func (s *Store) TransferTombstoned(ctx context.Context, transferID string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var n int
	err := s.db.QueryRowContext(ctx, "SELECT count(*) FROM transfer_tombstones WHERE transfer_id=?", transferID).Scan(&n)
	return n > 0, err
}

// pruneTransferTombstones drops tombstones older than TransferTombstoneTTL
// (no stale command outlives its 7-day journal retention).
func pruneTransferTombstones(ctx context.Context, tx *sql.Tx, now time.Time) error {
	_, err := tx.ExecContext(ctx, "DELETE FROM transfer_tombstones WHERE created<?", now.Add(-TransferTombstoneTTL).Unix())
	return err
}
