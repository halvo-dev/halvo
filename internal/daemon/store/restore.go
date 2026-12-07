package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"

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

// SaveRestore writes the fence and its command together, before an effect.
func (s *Store) SaveRestore(ctx context.Context, j *RestoreJournal, c *Command) error {
	s.mu.Lock()
	defer s.mu.Unlock()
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
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.db.ExecContext(ctx, "DELETE FROM write_fences WHERE server_id=? AND json_extract(data,'$.FenceID')=?", id, fence)
	return err
}

// ClearRestoreForDelete ignores untrusted journal fields. The caller has
// joined workers and retired public roots; whole-root deletion owns cleanup.
func (s *Store) ClearRestoreForDelete(ctx context.Context, id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.db.ExecContext(ctx, "DELETE FROM write_fences WHERE server_id=?", id)
	return err
}
