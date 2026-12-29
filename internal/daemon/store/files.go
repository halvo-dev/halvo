package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"github.com/halvo/halvo/internal/daemon/fs"
	"github.com/halvo/halvo/internal/shared/tokens"
)

// SPEC-0003 tables: the recovery-area manifest (D38, D44), file operations
// (D11, D29), the revocation watermark with its processed cursor (D42, D47),
// the revocation command journal and the data-directory layout journal (D50).
// Every table is created idempotently at Open; they are additive to the M1
// schema, so an M1 or M2 state directory upgrades in place.
const filesSchema = `CREATE TABLE IF NOT EXISTS temp_manifest (root_id TEXT NOT NULL,name TEXT NOT NULL,kind TEXT NOT NULL,identity TEXT NOT NULL DEFAULT '',parent_identity TEXT NOT NULL DEFAULT '',created INTEGER NOT NULL DEFAULT 0,owner TEXT NOT NULL DEFAULT '',PRIMARY KEY(root_id,name));
CREATE TABLE IF NOT EXISTS file_operations (id TEXT PRIMARY KEY,server_id TEXT NOT NULL,state TEXT NOT NULL,created INTEGER NOT NULL,finished INTEGER NOT NULL DEFAULT 0,data BLOB NOT NULL);
CREATE INDEX IF NOT EXISTS file_operations_server ON file_operations(server_id,created);
CREATE TABLE IF NOT EXISTS watermark_users (user_id TEXT PRIMARY KEY,auth_version INTEGER NOT NULL,changed INTEGER NOT NULL);
CREATE TABLE IF NOT EXISTS watermark_servers (server_id TEXT PRIMARY KEY,grant_generation INTEGER NOT NULL,changed INTEGER NOT NULL);
CREATE TABLE IF NOT EXISTS revocation_meta (id INTEGER PRIMARY KEY CHECK(id=1),cursor INTEGER NOT NULL,max_seen INTEGER NOT NULL,epoch INTEGER NOT NULL);
CREATE TABLE IF NOT EXISTS revocation_seen (seq INTEGER PRIMARY KEY);
CREATE TABLE IF NOT EXISTS revocation_restart (id INTEGER PRIMARY KEY CHECK(id=1));
CREATE TABLE IF NOT EXISTS revocation_commands (id TEXT PRIMARY KEY,data BLOB NOT NULL,completed INTEGER NOT NULL);
CREATE TABLE IF NOT EXISTS layouts (server_id TEXT PRIMARY KEY,state TEXT NOT NULL,staging TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS download_jtis (jti TEXT PRIMARY KEY,retain_until INTEGER NOT NULL);`

// SeenLimit bounds the "seen above cursor" set (SPEC-0003 D42).
const SeenLimit = 10000

func (s *Store) initializeFiles(ctx context.Context) error {
	if _, err := s.db.ExecContext(ctx, filesSchema); err != nil {
		return err
	}
	return s.add(ctx, "SELECT NOT EXISTS(SELECT 1 FROM revocation_meta)", "INSERT OR IGNORE INTO revocation_meta SELECT 1,0,0,epoch FROM meta")
}

// RestartRevocations drops the cursor and the versions of the revocation log,
// as a new enrollment does. A panel that was restored from an older dump goes on
// from there with both: a version that the node has from the time after the dump
// would refuse every new credential, and a cursor from there would skip the next
// entries of the panel (TASK-0713). The links go with them: without the versions
// nobody can tell which of them had been revoked. Until FinishRevocationRestart the watermark
// says that the versions are missing; this has a table of its own, because an
// older halvod writes revocation_meta without naming its columns.
func (s *Store) RestartRevocations(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err = restartRevocations(ctx, tx, s.epoch); err != nil {
		return err
	}
	return tx.Commit()
}

// FinishRevocationRestart records that the versions of the panel are applied.
func (s *Store) FinishRevocationRestart(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.db.ExecContext(ctx, "DELETE FROM revocation_restart")
	return err
}

func restartRevocations(ctx context.Context, tx *sql.Tx, epoch uint64) error {
	for _, q := range []string{"DELETE FROM revocation_seen", "DELETE FROM watermark_users", "DELETE FROM watermark_servers", "DELETE FROM link_tokens", "INSERT OR IGNORE INTO revocation_restart VALUES (1)"} {
		if _, err := tx.ExecContext(ctx, q); err != nil {
			return err
		}
	}
	_, err := tx.ExecContext(ctx, "UPDATE revocation_meta SET cursor=0,max_seen=0,epoch=? WHERE id=1", epoch)
	return err
}

// --- Recovery-area manifest (fs.TempManifest, D38, D44) ---

type ownerKey struct{}

// WithTempOwner tags the recovery-area entries that fs creates under ctx with
// owner (a file operation ID), so the operation's cleanup finds exactly the
// entries it caused (D48) and nothing else.
func WithTempOwner(ctx context.Context, owner string) context.Context {
	return context.WithValue(ctx, ownerKey{}, owner)
}

func tempOwner(ctx context.Context) string {
	owner, _ := ctx.Value(ownerKey{}).(string)
	return owner
}

// Manifest is the durable fs.TempManifest of every root (D44). Reserve is
// committed with synchronous=FULL before fs creates the entry.
type Manifest struct{ s *Store }

// Manifest returns the store's recovery-area manifest.
func (s *Store) Manifest() *Manifest { return &Manifest{s: s} }

var _ fs.TempManifest = (*Manifest)(nil)

func (m *Manifest) Reserve(ctx context.Context, rootID, name string, kind fs.TempKind) error {
	m.s.mu.Lock()
	defer m.s.mu.Unlock()
	res, err := m.s.db.ExecContext(ctx, "INSERT OR IGNORE INTO temp_manifest (root_id,name,kind,owner) VALUES (?,?,?,?)", rootID, name, string(kind), tempOwner(ctx))
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil {
		return err
	} else if n == 0 {
		return fs.ErrExists
	}
	return nil
}

func (m *Manifest) Confirm(ctx context.Context, rootID, name string, id, parentID fs.Identity, created time.Time) error {
	m.s.mu.Lock()
	defer m.s.mu.Unlock()
	res, err := m.s.db.ExecContext(ctx, "UPDATE temp_manifest SET identity=?,parent_identity=?,created=? WHERE root_id=? AND name=?", string(id), string(parentID), created.UnixNano(), rootID, name)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil {
		return err
	} else if n != 1 {
		return errors.New("store: confirm of an unrecorded recovery entry")
	}
	return nil
}

func (m *Manifest) Forget(ctx context.Context, rootID, name string) error {
	m.s.mu.Lock()
	defer m.s.mu.Unlock()
	_, err := m.s.db.ExecContext(ctx, "DELETE FROM temp_manifest WHERE root_id=? AND name=?", rootID, name)
	return err
}

func (m *Manifest) List(ctx context.Context, rootID string) ([]fs.TempRecord, error) {
	return m.list(ctx, "SELECT root_id,name,kind,identity,parent_identity,created FROM temp_manifest WHERE root_id=? ORDER BY name", rootID)
}

// Owned lists the records of rootID created under WithTempOwner(owner).
func (m *Manifest) Owned(ctx context.Context, rootID, owner string) ([]fs.TempRecord, error) {
	if owner == "" {
		return nil, nil
	}
	return m.list(ctx, "SELECT root_id,name,kind,identity,parent_identity,created FROM temp_manifest WHERE root_id=? AND owner=? ORDER BY name", rootID, owner)
}

func (m *Manifest) list(ctx context.Context, query string, args ...any) ([]fs.TempRecord, error) {
	m.s.mu.Lock()
	defer m.s.mu.Unlock()
	rows, err := m.s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []fs.TempRecord
	for rows.Next() {
		var rec fs.TempRecord
		var kind, id, parent string
		var created int64
		if err = rows.Scan(&rec.RootID, &rec.Name, &kind, &id, &parent, &created); err != nil {
			return nil, err
		}
		rec.Kind, rec.ID, rec.ParentID = fs.TempKind(kind), fs.Identity(id), fs.Identity(parent)
		if created != 0 {
			rec.Created = time.Unix(0, created)
		}
		out = append(out, rec)
	}
	return out, rows.Err()
}

// --- File operations (SPEC-0003 § 4, D11, D29) ---

// File operation states (§ 4 state machine).
const (
	OpQueued    = "queued"
	OpRunning   = "running"
	OpCleaning  = "cleaning"
	OpSucceeded = "succeeded"
	OpFailed    = "failed"
	OpCanceled  = "canceled"
)

// Extraction modes and phases (SPEC-0003 D58).
const (
	ExtractNew      = "new"
	ExtractMerge    = "merge"
	PhaseExtracting = "extracting"
	PhasePublishing = "publishing"
)

// SkippedEntries counts the entries an extraction left out, by reason.
type SkippedEntries struct {
	Links, Specials, Conflicts, Denied int64
}

// FileOperation is one journaled compress or extract operation. It stores
// the credential it runs under (D27 (4)).
type FileOperation struct {
	ID       string
	ServerID string
	Kind     string // compress | extract | pull
	State    string
	// PendingState and ErrorType: while cleaning, the final state and code
	// the operation reaches once cleanup is verified.
	PendingState string `json:",omitempty"`
	ErrorType    string `json:",omitempty"`
	Inputs       []string
	Destination  string
	Format       string `json:",omitempty"`
	// Slow marks an operation that has to wait for one of a few places of the
	// node: MaxSlowOperations and MaxSlowPerUser bound it. A daemon without
	// these bounds ignores it (a rollback).
	Slow bool `json:",omitempty"`
	// Target is a pull's published path once its name is decided
	// (SPEC-0014 D13). A pull never journals its URL: Inputs holds only the
	// URL's host and path (S-13).
	Target string `json:",omitempty"`

	// DenylistBypass is the verified dlb claim of the submitting token
	// (SPEC-0014 D36): the operation runs without the egg file denylist.
	DenylistBypass  bool `json:",omitempty"`
	UserID          string
	AuthVersion     uint64
	GrantGeneration uint64
	JTI             string

	Entries        int64
	ProcessedBytes int64
	TotalBytes     int64 // -1 while unknown
	Skipped        int64

	// SPEC-0003 D58, extract only. All of them are absent from the records of
	// daemons that only extract into new directories, and such a daemon
	// ignores them (a rollback); it drops them when it writes the record.
	//
	// Mode is ExtractNew or ExtractMerge; empty is ExtractNew. Phase is
	// journaled as PhasePublishing before a merge publishes its first entry.
	Mode  string `json:",omitempty"`
	Phase string `json:",omitempty"`
	// Published is the cursor of a merge: what it has published so far.
	Published int64 `json:",omitempty"`
	// Partial: the merge ended failed or canceled and what it had published
	// stays. After a restart it can also mean that nothing was published yet.
	Partial bool `json:",omitempty"`
	// SkippedBy splits Skipped.
	SkippedBy *SkippedEntries `json:",omitempty"`

	CreatedAt     time.Time
	StartedAt     time.Time `json:",omitzero"`
	FinishedAt    time.Time `json:",omitzero"`
	CleanupSteps  int       `json:",omitempty"`
	LastCleanupAt time.Time `json:",omitzero"`
}

// Final reports whether the operation reached a final state.
func (o *FileOperation) Final() bool {
	return o.State == OpSucceeded || o.State == OpFailed || o.State == OpCanceled
}

// Open reports whether the operation holds its server's slot (§ Limits).
func (o *FileOperation) Open() bool {
	return o.State == OpQueued || o.State == OpRunning || o.State == OpCleaning
}

// A Slow operation waits long, so it gets only a part of the node's queue, and
// one user only a small part of that. The rest of the queue stays free for the
// operations that need no such place (S-09).
const (
	MaxSlowOperations = 16
	MaxSlowPerUser    = 4
)

// ErrOperationSlot is returned by InsertFileOperation when the server already
// has an open operation or the node queue, or its part for Slow operations, is
// full.
var ErrOperationSlot = errors.New("store: file operation slot taken")

// InsertFileOperation inserts a queued operation unless its server already has
// an open one, maxQueued operations are queued node-wide or, for a Slow one,
// MaxSlowOperations or MaxSlowPerUser are open; the checks and the insert
// share one transaction.
func (s *Store) InsertFileOperation(ctx context.Context, op *FileOperation, maxQueued int) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	var open, queued int
	// SPEC-0014 D13: pulls have their own slots (InsertPullOperation).
	if open, err = openOperations(ctx, tx, op.ServerID, false); err != nil {
		return err
	}
	if err = tx.QueryRowContext(ctx, "SELECT count(*) FROM file_operations WHERE state='queued'").Scan(&queued); err != nil {
		return err
	}
	if open > 0 || queued >= maxQueued {
		return ErrOperationSlot
	}
	if op.Slow {
		node, user, err := slowOperations(ctx, tx, op.UserID)
		if err != nil {
			return err
		}
		if node >= MaxSlowOperations || user >= MaxSlowPerUser {
			return ErrOperationSlot
		}
	}
	if err = writeOperation(ctx, tx, op); err != nil {
		return err
	}
	return tx.Commit()
}

// InsertPullOperation journals a running pull (SPEC-0014 D13): at most
// perServer open pulls of the server and at most maxQueued queued
// operations of the node, checked in one transaction so concurrent pulls
// can never pass the bound together.
func (s *Store) InsertPullOperation(ctx context.Context, op *FileOperation, perServer int) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	open, err := openOperations(ctx, tx, op.ServerID, true)
	if err != nil {
		return err
	}
	if open >= perServer {
		return ErrOperationSlot
	}
	if err = writeOperation(ctx, tx, op); err != nil {
		return err
	}
	return tx.Commit()
}

// openOperations counts the server's open operations: pulls or the others.
func openOperations(ctx context.Context, tx *sql.Tx, serverID string, pulls bool) (n int, err error) {
	err = eachOpen(ctx, tx, serverID, func(op *FileOperation) {
		if (op.Kind == "pull") == pulls {
			n++
		}
	})
	return n, err
}

// slowOperations counts the open Slow operations of the node and of userID.
// One that is cleaning up still has its place, so it counts too.
func slowOperations(ctx context.Context, tx *sql.Tx, userID string) (node, user int, err error) {
	err = eachOpen(ctx, tx, "", func(op *FileOperation) {
		if !op.Slow {
			return
		}
		node++
		if op.UserID == userID {
			user++
		}
	})
	return node, user, err
}

// eachOpen calls f with every open operation of serverID, or of the node when
// it is empty.
func eachOpen(ctx context.Context, tx *sql.Tx, serverID string, f func(*FileOperation)) error {
	rows, err := tx.QueryContext(ctx, "SELECT data FROM file_operations WHERE (?='' OR server_id=?) AND state IN ('queued','running','cleaning')", serverID, serverID)
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var b []byte
		if err = rows.Scan(&b); err != nil {
			return err
		}
		var op FileOperation
		if err = json.Unmarshal(b, &op); err != nil {
			return err
		}
		f(&op)
	}
	return rows.Err()
}

func writeOperation(ctx context.Context, tx *sql.Tx, op *FileOperation) error {
	b, err := json.Marshal(op)
	if err != nil {
		return err
	}
	finished := int64(0)
	if !op.FinishedAt.IsZero() {
		finished = op.FinishedAt.Unix()
	}
	_, err = tx.ExecContext(ctx, "INSERT INTO file_operations VALUES (?,?,?,?,?,?) ON CONFLICT(id) DO UPDATE SET state=excluded.state,finished=excluded.finished,data=excluded.data", op.ID, op.ServerID, op.State, op.CreatedAt.UnixNano(), finished, b)
	return err
}

// UpdateFileOperation writes op.
func (s *Store) UpdateFileOperation(ctx context.Context, op *FileOperation) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err = writeOperation(ctx, tx, op); err != nil {
		return err
	}
	return tx.Commit()
}

// FileOperation returns one operation, or nil.
func (s *Store) FileOperation(ctx context.Context, id string) (*FileOperation, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var b []byte
	err := s.db.QueryRowContext(ctx, "SELECT data FROM file_operations WHERE id=?", id).Scan(&b)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var op FileOperation
	return &op, json.Unmarshal(b, &op)
}

// FileOperations lists a server's operations created since, newest first.
// An empty serverID lists every open operation of the node (restart).
func (s *Store) FileOperations(ctx context.Context, serverID string, since time.Time, limit int) ([]*FileOperation, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var rows *sql.Rows
	var err error
	if serverID == "" {
		rows, err = s.db.QueryContext(ctx, "SELECT data FROM file_operations WHERE state IN ('queued','running','cleaning') ORDER BY created,id LIMIT ?", limit)
	} else {
		rows, err = s.db.QueryContext(ctx, "SELECT data FROM file_operations WHERE server_id=? AND created>=? ORDER BY created DESC,id DESC LIMIT ?", serverID, since.UnixNano(), limit)
	}
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []*FileOperation
	for rows.Next() {
		var b []byte
		var op FileOperation
		if err = rows.Scan(&b); err != nil {
			return nil, err
		}
		if err = json.Unmarshal(b, &op); err != nil {
			return nil, err
		}
		out = append(out, &op)
	}
	return out, rows.Err()
}

// --- Revocation watermark (SPEC-0003 § 6, D42, D47) ---

// RevocationEntry is one entry of the panel's revocation log, or (Seq 0) one
// version of a snapshot page. Exactly one of UserID and ServerID is set.
type RevocationEntry struct {
	Seq             uint64
	UserID          string
	AuthVersion     uint64
	ServerID        string
	GrantGeneration uint64
}

// Watermark is the durable revocation state.
type Watermark struct {
	Users   map[string]uint64
	Servers map[string]uint64
	// Cursor is the processed cursor: every seq ≤ Cursor is applied.
	Cursor uint64
	// MaxSeen is the highest seq applied; Seen are applied seqs above Cursor.
	MaxSeen uint64
	Seen    []uint64
	// Restarted: the log started again, and the versions of the panel are not
	// applied yet (RestartRevocations).
	Restarted bool
}

// Watermark loads the revocation state.
func (s *Store) Watermark(ctx context.Context) (Watermark, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	w := Watermark{Users: map[string]uint64{}, Servers: map[string]uint64{}}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return w, err
	}
	defer func() { _ = tx.Rollback() }()
	if err = tx.QueryRowContext(ctx, "SELECT cursor,max_seen,EXISTS(SELECT 1 FROM revocation_restart) FROM revocation_meta WHERE id=1").Scan(&w.Cursor, &w.MaxSeen, &w.Restarted); err != nil {
		return w, err
	}
	for _, q := range []struct {
		sql string
		m   map[string]uint64
	}{{"SELECT user_id,auth_version FROM watermark_users", w.Users}, {"SELECT server_id,grant_generation FROM watermark_servers", w.Servers}} {
		if err = readVersions(ctx, tx, q.sql, q.m); err != nil {
			return w, err
		}
	}
	rows, err := tx.QueryContext(ctx, "SELECT seq FROM revocation_seen ORDER BY seq")
	if err != nil {
		return w, err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var seq uint64
		if err = rows.Scan(&seq); err != nil {
			return w, err
		}
		w.Seen = append(w.Seen, seq)
	}
	return w, rows.Err()
}

func readVersions(ctx context.Context, tx *sql.Tx, query string, into map[string]uint64) error {
	rows, err := tx.QueryContext(ctx, query)
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var id string
		var v uint64
		if err = rows.Scan(&id, &v); err != nil {
			return err
		}
		into[id] = v
	}
	return rows.Err()
}

// ApplyRevocations raises the watermark to the maximum per user and per
// server, records every entry's seq as seen, raises the processed cursor to
// head (a catch-up or the last snapshot page: every relevant seq ≤ head is in
// entries) and over contiguous seen seqs, and writes done for a revocation
// command, all in one transaction (D42, § 6.5). It returns the new cursor
// and max seen.
func (s *Store) ApplyRevocations(ctx context.Context, entries []RevocationEntry, head uint64, done *Command, now time.Time) (cursor, maxSeen uint64, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, 0, err
	}
	defer func() { _ = tx.Rollback() }()
	if cursor, maxSeen, err = applyRevocationsTx(ctx, tx, entries, head, now); err != nil {
		return 0, 0, err
	}
	if done != nil {
		if err = writeRevocationCommand(ctx, tx, done); err != nil {
			return 0, 0, err
		}
	}
	return cursor, maxSeen, tx.Commit()
}

// ApplyRevocationCommands journals a batch of RevokeSessions commands and
// raises the watermark for their entries in one transaction (SPEC-0003
// § 6.5): a command already in the journal is answered from it (dedup), every
// other one is written as done together with the coalesced raise (the
// highest version per user and per server wins). It returns the journal
// record of every command, in input order, and the new cursor and max seen.
// A revocation is never refused: versions only grow, so applying one late or
// twice is always safe.
func (s *Store) ApplyRevocationCommands(ctx context.Context, commands []*Command, now time.Time) (records []*Command, cursor, maxSeen uint64, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, 0, 0, err
	}
	defer func() { _ = tx.Rollback() }()
	var entries []RevocationEntry
	written := map[string]*Command{}
	for _, c := range commands {
		if old := written[c.ID]; old != nil {
			records = append(records, old)
			continue
		}
		var b []byte
		e := tx.QueryRowContext(ctx, "SELECT data FROM revocation_commands WHERE id=?", c.ID).Scan(&b)
		switch {
		case e == nil:
			var old Command
			if e = json.Unmarshal(b, &old); e != nil {
				return nil, 0, 0, e
			}
			if old.Phase == "done" || old.Revocation == nil {
				records = append(records, &old)
				written[c.ID] = &old
				continue
			}
			c = &old // accepted before a crash: applied now
		case !errors.Is(e, sql.ErrNoRows):
			return nil, 0, 0, e
		}
		if c.Revocation == nil {
			return nil, 0, 0, errors.New("store: revocation command without an entry")
		}
		c.Phase, c.CompletedAt = "done", now
		if e = writeRevocationCommand(ctx, tx, c); e != nil {
			return nil, 0, 0, e
		}
		entries = append(entries, *c.Revocation)
		records = append(records, c)
		written[c.ID] = c
	}
	if cursor, maxSeen, err = applyRevocationsTx(ctx, tx, entries, 0, now); err != nil {
		return nil, 0, 0, err
	}
	return records, cursor, maxSeen, tx.Commit()
}

// applyRevocationsTx raises the watermark (coalesced: one write per user and
// per server with the highest version), records the seqs as seen and
// advances the cursor; the caller commits.
func applyRevocationsTx(ctx context.Context, tx *sql.Tx, entries []RevocationEntry, head uint64, now time.Time) (cursor, maxSeen uint64, err error) {
	if err = tx.QueryRowContext(ctx, "SELECT cursor,max_seen FROM revocation_meta WHERE id=1").Scan(&cursor, &maxSeen); err != nil {
		return 0, 0, err
	}
	users, servers := map[string]uint64{}, map[string]uint64{}
	for _, e := range entries {
		if e.UserID != "" {
			users[e.UserID] = max(users[e.UserID], e.AuthVersion)
		} else {
			servers[e.ServerID] = max(servers[e.ServerID], e.GrantGeneration)
		}
	}
	for id, v := range users {
		if _, err = tx.ExecContext(ctx, "INSERT INTO watermark_users VALUES (?,?,?) ON CONFLICT(user_id) DO UPDATE SET auth_version=excluded.auth_version,changed=excluded.changed WHERE excluded.auth_version>watermark_users.auth_version", id, v, now.Unix()); err != nil {
			return 0, 0, err
		}
	}
	for id, v := range servers {
		if _, err = tx.ExecContext(ctx, "INSERT INTO watermark_servers VALUES (?,?,?) ON CONFLICT(server_id) DO UPDATE SET grant_generation=excluded.grant_generation,changed=excluded.changed WHERE excluded.grant_generation>watermark_servers.grant_generation", id, v, now.Unix()); err != nil {
			return 0, 0, err
		}
	}
	var seen int
	if err = tx.QueryRowContext(ctx, "SELECT count(*) FROM revocation_seen").Scan(&seen); err != nil {
		return 0, 0, err
	}
	for _, e := range entries {
		if e.Seq == 0 {
			continue
		}
		maxSeen = max(maxSeen, e.Seq)
		// Beyond the bound the entry stays applied but unrecorded; the next
		// Hello resends it (idempotent) and the cursor waits for it.
		if e.Seq <= cursor || seen >= SeenLimit {
			continue
		}
		res, e2 := tx.ExecContext(ctx, "INSERT OR IGNORE INTO revocation_seen VALUES (?)", e.Seq)
		if e2 != nil {
			return 0, 0, e2
		}
		if n, _ := res.RowsAffected(); n > 0 {
			seen++
		}
	}
	cursor = max(cursor, head)
	maxSeen = max(maxSeen, cursor)
	if _, err = tx.ExecContext(ctx, "DELETE FROM revocation_seen WHERE seq<=?", cursor); err != nil {
		return 0, 0, err
	}
	for {
		res, e := tx.ExecContext(ctx, "DELETE FROM revocation_seen WHERE seq=?", cursor+1)
		if e != nil {
			return 0, 0, e
		}
		if n, e := res.RowsAffected(); e != nil {
			return 0, 0, e
		} else if n == 0 {
			break
		}
		cursor++
	}
	if _, err = tx.ExecContext(ctx, "UPDATE revocation_meta SET cursor=?,max_seen=? WHERE id=1", cursor, maxSeen); err != nil {
		return 0, 0, err
	}
	return cursor, maxSeen, nil
}

// --- Single-use download tokens (SPEC-0003 D49, D51) ---

// SingleUse is the durable jti replay store of downloadFile: a used jti is
// kept until its token can no longer verify, so a daemon restart cannot
// reopen a replay.
type SingleUse struct{ s *Store }

// SingleUse returns the store's download replay store.
func (s *Store) SingleUse() *SingleUse { return &SingleUse{s: s} }

// Record inserts jti atomically; a jti already recorded and not yet expired
// is a replay. Expired entries are pruned on the way.
func (u *SingleUse) Record(ctx context.Context, jti string, retainUntil time.Time) error {
	u.s.mu.Lock()
	defer u.s.mu.Unlock()
	tx, err := u.s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	now := time.Now()
	if _, err = tx.ExecContext(ctx, "DELETE FROM download_jtis WHERE retain_until<?", now.UnixNano()); err != nil {
		return err
	}
	res, err := tx.ExecContext(ctx, "INSERT OR IGNORE INTO download_jtis VALUES (?,?)", jti, retainUntil.UnixNano())
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil {
		return err
	} else if n == 0 {
		return tokens.ErrReplay
	}
	return tx.Commit()
}

// RevocationCommand returns a journaled RevokeSessions command, or nil.
func (s *Store) RevocationCommand(ctx context.Context, id string) (*Command, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var b []byte
	err := s.db.QueryRowContext(ctx, "SELECT data FROM revocation_commands WHERE id=?", id).Scan(&b)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var c Command
	return &c, json.Unmarshal(b, &c)
}

// AcceptRevocation journals a RevokeSessions command as accepted; a
// duplicate is returned unchanged (journal dedup before expiry, § 6.5).
// Revocations take no event-buffer admission.
func (s *Store) AcceptRevocation(ctx context.Context, c *Command, expires time.Time) (*Command, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, false, err
	}
	defer func() { _ = tx.Rollback() }()
	var b []byte
	err = tx.QueryRowContext(ctx, "SELECT data FROM revocation_commands WHERE id=?", c.ID).Scan(&b)
	if err == nil {
		var old Command
		return &old, false, json.Unmarshal(b, &old)
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return nil, false, err
	}
	if !c.ReceivedAt.Before(expires) {
		return nil, false, errExpired
	}
	c.Phase = "accepted"
	if err = writeRevocationCommand(ctx, tx, c); err != nil {
		return nil, false, err
	}
	return c, true, tx.Commit()
}

// OpenRevocations returns the accepted, not yet applied revocation commands.
func (s *Store) OpenRevocations(ctx context.Context) ([]*Command, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	rows, err := s.db.QueryContext(ctx, "SELECT data FROM revocation_commands WHERE completed=0 ORDER BY id")
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []*Command
	for rows.Next() {
		var b []byte
		var c Command
		if err = rows.Scan(&b); err != nil {
			return nil, err
		}
		if err = json.Unmarshal(b, &c); err != nil {
			return nil, err
		}
		out = append(out, &c)
	}
	return out, rows.Err()
}

func writeRevocationCommand(ctx context.Context, tx *sql.Tx, c *Command) error {
	b, err := json.Marshal(c)
	if err != nil {
		return err
	}
	completed := int64(0)
	if !c.CompletedAt.IsZero() {
		completed = c.CompletedAt.Unix()
	}
	_, err = tx.ExecContext(ctx, "INSERT INTO revocation_commands VALUES (?,?,?) ON CONFLICT(id) DO UPDATE SET data=excluded.data,completed=excluded.completed", c.ID, b, completed)
	return err
}

// --- Data directory layout journal (SPEC-0003 D50) ---

// Layout states.
const (
	LayoutMoving = "moving"
	LayoutDone   = "done"
)

// Layout returns the layout journal of a server ("" when none).
func (s *Store) Layout(ctx context.Context, serverID string) (state, staging string, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	err = s.db.QueryRowContext(ctx, "SELECT state,staging FROM layouts WHERE server_id=?", serverID).Scan(&state, &staging)
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", nil
	}
	return state, staging, err
}

// SetLayout writes the layout journal of a server.
func (s *Store) SetLayout(ctx context.Context, serverID, state, staging string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.db.ExecContext(ctx, "INSERT INTO layouts VALUES (?,?,?) ON CONFLICT(server_id) DO UPDATE SET state=excluded.state,staging=excluded.staging", serverID, state, staging)
	return err
}

// Server returns one server record, or nil.
func (s *Store) Server(ctx context.Context, id string) (*Server, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var b []byte
	err := s.db.QueryRowContext(ctx, "SELECT data FROM servers WHERE id=?", id).Scan(&b)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var server Server
	return &server, json.Unmarshal(b, &server)
}

// pruneFiles deletes file operations 24 h after they finished, revocation
// commands after 7 days and watermark rows 30 days after their last change.
func pruneFiles(ctx context.Context, tx *sql.Tx, now time.Time) error {
	for _, q := range []struct {
		sql string
		arg int64
	}{
		{"DELETE FROM file_operations WHERE finished>0 AND finished<?", now.Add(-24 * time.Hour).Unix()},
		{"DELETE FROM revocation_commands WHERE completed>0 AND completed<?", now.Add(-7 * 24 * time.Hour).Unix()},
		{"DELETE FROM watermark_users WHERE changed<?", now.Add(-30 * 24 * time.Hour).Unix()},
		{"DELETE FROM watermark_servers WHERE changed<?", now.Add(-30 * 24 * time.Hour).Unix()},
	} {
		if _, err := tx.ExecContext(ctx, q.sql, q.arg); err != nil {
			return err
		}
	}
	return nil
}

// StaleOperationTemps lists the recovery-area records created before
// before by a file operation (owner fop_…) that is final or no longer
// journaled (SPEC-0014 D24: the daemon's hourly sweep removes them through
// its root registry). Records of open operations are never listed.
func (m *Manifest) StaleOperationTemps(ctx context.Context, before time.Time) ([]fs.TempRecord, error) {
	m.s.mu.Lock()
	defer m.s.mu.Unlock()
	rows, err := m.s.db.QueryContext(ctx, `SELECT t.root_id,t.name,t.kind,t.identity,t.parent_identity,t.created FROM temp_manifest t
LEFT JOIN file_operations o ON o.id=t.owner
WHERE t.owner LIKE 'fop\_%' ESCAPE '\' AND t.created>0 AND t.created<? AND (o.id IS NULL OR o.state IN ('succeeded','failed','canceled'))
ORDER BY t.root_id,t.name LIMIT 1000`, before.UnixNano())
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []fs.TempRecord
	for rows.Next() {
		var rec fs.TempRecord
		var kind, id, parent string
		var created int64
		if err = rows.Scan(&rec.RootID, &rec.Name, &kind, &id, &parent, &created); err != nil {
			return nil, err
		}
		rec.Kind, rec.ID, rec.ParentID, rec.Created = fs.TempKind(kind), fs.Identity(id), fs.Identity(parent), time.Unix(0, created)
		out = append(out, rec)
	}
	return out, rows.Err()
}

// DeleteFinalFileOperations removes the journals of final file operations
// that finished before before (SPEC-0014 D24, halvod maintenance cleanup);
// it returns how many it removed. The File API lists only the last 24 h.
func (s *Store) DeleteFinalFileOperations(ctx context.Context, before time.Time) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	res, err := s.db.ExecContext(ctx, "DELETE FROM file_operations WHERE state IN ('succeeded','failed','canceled') AND finished>0 AND finished<? AND NOT EXISTS (SELECT 1 FROM temp_manifest t WHERE t.owner=file_operations.id)", before.Unix())
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}
