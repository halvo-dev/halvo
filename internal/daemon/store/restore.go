package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"sync"

	"github.com/halvo/halvo/internal/daemon/fs"
)

// RestoreJournal is both the durable write fence and the restore undo log.
// It contains no repository credentials. A retained publishing failure stays
// here even after its command becomes terminal (D34/D55).
type RestoreJournal struct {
	// Corrupt is derived from an unreadable row, never persisted over it.
	Corrupt                                                  bool `json:"-"`
	ServerID, CommandID, FenceID, BackupID, SnapshotID       string
	RootIdentity                                             string
	Mode                                                     int32
	Phase                                                    int32
	Step                                                     string
	OriginalLimit, OriginalPolicy, Window, Budget, Remaining int64
	RestoreSize                                              int64
	SealAllowance                                            int64
	OriginalHost                                             bool
	Stage                                                    fs.TempRecord
	PurgeCursor, PublishCursor                               []byte
	PurgeDone, Published, Cleaned, Failed                    bool
	KernelRestored, PolicyRestored, Released                 bool
	Blocked                                                  bool
	FailureCode                                              string
	SkippedAbsoluteSymlinks                                  uint32
	SkippedSample                                            []string
	Bytes, Files                                             uint64
}

const restoreSchema = `CREATE TABLE IF NOT EXISTS write_fences (server_id TEXT PRIMARY KEY, data BLOB NOT NULL);`

var ErrCorruptRestoreFence = errors.New("store: corrupt restore fence")

// fences are the servers with a row in write_fences, so that Restoring needs no
// database. The rows stay the truth: Open reads them, and a server is here from
// before its row is written until after it is deleted. False marks a write that
// failed: whether the row exists is unknown until Restoring has read it.
type fences struct {
	mu     sync.Mutex
	stored map[string]bool
}

func (f *fences) get(id string) (stored, known bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	stored, known = f.stored[id]
	return stored, known
}

func (f *fences) set(id string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.stored[id] = true
}

func (f *fences) remove(id string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.stored, id)
}

// failed records a failed write. A server that is not here has no row that the
// write could have deleted.
func (f *fences) failed(id string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.stored[id] {
		f.stored[id] = false
	}
}

// resolve ends the doubt of failed, unless a new write has done so.
func (f *fences) resolve(id string, stored bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if current, known := f.stored[id]; !known || current {
		return
	}
	if stored {
		f.stored[id] = true
	} else {
		delete(f.stored, id)
	}
}

func (s *Store) initializeFences(ctx context.Context) error {
	if _, err := s.db.ExecContext(ctx, restoreSchema); err != nil {
		return err
	}
	rows, err := s.db.QueryContext(ctx, "SELECT server_id FROM write_fences")
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	s.fences.stored = map[string]bool{}
	for rows.Next() {
		var id string
		if err = rows.Scan(&id); err != nil {
			return err
		}
		s.fences.set(id)
	}
	return rows.Err()
}

// Restoring says whether the server has a write fence, or gets one right now.
// It does not wait for the database, which another write holds for as long as
// the disk takes (TASK-0686). Only the first call after a failed write of the
// server's fence reads the row.
func (s *Store) Restoring(ctx context.Context, id string) (bool, error) {
	if stored, known := s.fences.get(id); stored || !known {
		return stored, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var rows int
	if err := s.db.QueryRowContext(ctx, "SELECT count(*) FROM write_fences WHERE server_id=?", id).Scan(&rows); err != nil {
		return false, err
	}
	s.fences.resolve(id, rows > 0)
	return rows > 0, nil
}

// SaveRestore writes the fence and its command together, before an effect.
func (s *Store) SaveRestore(ctx context.Context, j *RestoreJournal, c *Command) error {
	s.fences.set(j.ServerID) // before the wait for the database
	s.mu.Lock()
	defer s.mu.Unlock()
	s.fences.set(j.ServerID) // again: another write may have ended meanwhile
	err := s.saveRestore(ctx, j, c)
	if err != nil {
		s.fences.failed(j.ServerID)
	}
	return err
}

func (s *Store) saveRestore(ctx context.Context, j *RestoreJournal, c *Command) error {
	b, err := json.Marshal(j)
	if err != nil {
		return err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err = tx.ExecContext(ctx, "INSERT INTO write_fences VALUES (?,?) ON CONFLICT(server_id) DO UPDATE SET data=excluded.data", j.ServerID, b); err != nil {
		return err
	}
	if c != nil {
		if err = writeCommand(ctx, tx, c); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (s *Store) RestoreFence(ctx context.Context, id string) (*RestoreJournal, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var b []byte
	err := s.db.QueryRowContext(ctx, "SELECT data FROM write_fences WHERE server_id=?", id).Scan(&b)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var j RestoreJournal
	if err = json.Unmarshal(b, &j); err != nil {
		return nil, fmt.Errorf("%w: invalid journal", ErrCorruptRestoreFence)
	}
	if j.ServerID != id {
		return nil, fmt.Errorf("%w: identity mismatch", ErrCorruptRestoreFence)
	}
	return &j, nil
}

func (s *Store) RestoreFences(ctx context.Context) ([]*RestoreJournal, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	rows, err := s.db.QueryContext(ctx, "SELECT server_id,data FROM write_fences ORDER BY server_id")
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []*RestoreJournal
	for rows.Next() {
		var b []byte
		var id string
		if err = rows.Scan(&id, &b); err != nil {
			return nil, err
		}
		var j RestoreJournal
		if err = json.Unmarshal(b, &j); err != nil || j.ServerID != id {
			j = RestoreJournal{ServerID: id, Blocked: true, Corrupt: true, FailureCode: "backup_failed"}
		}
		out = append(out, &j)
	}
	return out, rows.Err()
}

// ClearRestore is called only after cleanup and quota restoration, or deletion.
func (s *Store) ClearRestore(ctx context.Context, id, fence string) error {
	return s.clearFence(ctx, id, "DELETE FROM write_fences WHERE server_id=? AND json_extract(data,'$.FenceID')=?", id, fence)
}

// ClearRestoreForDelete ignores untrusted journal fields. The caller has
// joined workers and retired public roots; whole-root deletion owns cleanup.
func (s *Store) ClearRestoreForDelete(ctx context.Context, id string) error {
	return s.clearFence(ctx, id, "DELETE FROM write_fences WHERE server_id=?", id)
}

// clearFence runs a DELETE of the server's row. The server stays in fences
// unless the row is gone for certain.
func (s *Store) clearFence(ctx context.Context, id, query string, args ...any) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	result, err := s.db.ExecContext(ctx, query, args...)
	if err != nil {
		s.fences.failed(id)
		return err
	}
	if n, e := result.RowsAffected(); e == nil && n > 0 {
		s.fences.remove(id)
	}
	return nil
}
