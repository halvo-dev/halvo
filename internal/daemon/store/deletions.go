package store

import (
	"context"
	"database/sql"
	"errors"
)

// deletionsSchema holds the SPEC-0005 D47/D62 deletion records: one per
// server, kept after done (with the revocation watermark it is the only
// local trace of a deleted server).
const deletionsSchema = `CREATE TABLE IF NOT EXISTS deletions (server_id TEXT PRIMARY KEY, data BLOB NOT NULL);`

// Deletion is the durable cursor of a server's deletion (SPEC-0005 D47,
// D62, D64, D69). Phase is the last phase reached; a resumed attempt
// continues there and never re-enters an earlier one.
type Deletion struct {
	ServerID string `json:"server_id"`
	Phase    string `json:"phase"`
	// PurgeCursor is the marshaled fs.PurgeCursor of data_removed, persisted
	// after every purge step.
	PurgeCursor []byte `json:"purge_cursor,omitempty"`
	// StagingCursor is the purge cursor of a loop-volume migration's staging
	// directory (a migration leftover).
	StagingCursor []byte `json:"staging_cursor,omitempty"`
	StagingDone   bool   `json:"staging_done,omitempty"`
	// ContentsDone is persisted before quota.Deprovision runs (D69).
	ContentsDone bool `json:"contents_done,omitempty"`
	// Attempts counts the DeleteServer commands (attempt windows) so far.
	Attempts  int    `json:"attempts"`
	LastError string `json:"last_error,omitempty"`
}

// Deletion returns the deletion record of a server, or nil.
func (s *Store) Deletion(ctx context.Context, id string) (*Deletion, error) {
	var d Deletion
	ok, err := s.getJSON(ctx, "deletions", id, &d)
	if err != nil || !ok {
		return nil, err
	}
	return &d, nil
}

// SetDeletion writes a deletion record.
func (s *Store) SetDeletion(ctx context.Context, d *Deletion) error {
	if d == nil || d.ServerID == "" {
		return errors.New("store: invalid deletion record")
	}
	return s.putJSON(ctx, "deletions", d.ServerID, d)
}

// Deletions lists every deletion record by server ID.
func (s *Store) Deletions(ctx context.Context) (map[string]*Deletion, error) {
	return listJSON[Deletion](ctx, s, "deletions")
}

// ClearServer is the store_cleared phase (SPEC-0005 D47 (6)): it deletes
// every local row of the server in one transaction except the deletion
// record, the revocation watermark and the command journal (finished
// results stay for Hello and are pruned as usual). The quota project row is
// quota.Deprovision's (D69).
func (s *Store) ClearServer(ctx context.Context, id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	for _, q := range []string{
		"DELETE FROM servers WHERE id=?",
		"DELETE FROM running_plans WHERE server_id=?",
		"DELETE FROM quota_repairs WHERE server_id=?",
		"DELETE FROM oom_observations WHERE server_id=?",
		"DELETE FROM volume_migrations WHERE server_id=?",
		"DELETE FROM layouts WHERE server_id=?",
		"DELETE FROM file_operations WHERE server_id=?",
		"DELETE FROM temp_manifest WHERE root_id=?",
		"DELETE FROM transfers WHERE server_id=?",
	} {
		if _, err = tx.ExecContext(ctx, q, id); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// ServerRows reports whether any local row of the server other than its
// deletion record, watermark and journal exists (tests and the unknown-
// server check).
func (s *Store) ServerRows(ctx context.Context, id string) (bool, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM servers WHERE id=?1)+(SELECT count(*) FROM running_plans WHERE server_id=?1)+
(SELECT count(*) FROM quota_repairs WHERE server_id=?1)+(SELECT count(*) FROM oom_observations WHERE server_id=?1)+(SELECT count(*) FROM volume_migrations WHERE server_id=?1)+
(SELECT count(*) FROM layouts WHERE server_id=?1)+(SELECT count(*) FROM file_operations WHERE server_id=?1)+(SELECT count(*) FROM temp_manifest WHERE root_id=?1)`, id).Scan(&n)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return n > 0, err
}

// DeleteProject removes a server's quota project row (quota.Deprovision,
// only after the kernel reports neither usage nor a limit for the ID).
func (s *Store) DeleteProject(ctx context.Context, key string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.db.ExecContext(ctx, "DELETE FROM quota_projects WHERE server_id=?", key)
	return err
}
