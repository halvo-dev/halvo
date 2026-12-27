package store

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

// BackupExport is one complete export file of a backup (SPEC-0006 D124). The
// journal is the only proof that a file in the export area is complete and
// whose it is: a file it does not list is removed at start.
type BackupExport struct {
	ID, ServerID, BackupID, RepositoryID, SnapshotID string
	Size                                             int64
	SHA256                                           string // 64 lowercase hex characters
	CreatedAt                                        time.Time
	// LastUsedAt is zero until a download was prepared with this export.
	LastUsedAt time.Time
}

// backupExportsSchema: backup_export_downloads links the downloads an export
// was built or reused for, so the token that follows finds the same export,
// also after a restart. Rows of an earlier enrollment are never read.
const backupExportsSchema = `CREATE TABLE IF NOT EXISTS backup_exports (id TEXT PRIMARY KEY,epoch INTEGER NOT NULL,server_id TEXT NOT NULL,backup_id TEXT NOT NULL,repository_id TEXT NOT NULL,snapshot_id TEXT NOT NULL,size INTEGER NOT NULL,sha256 TEXT NOT NULL,created_at INTEGER NOT NULL,last_used_at INTEGER NOT NULL);
CREATE TABLE IF NOT EXISTS backup_export_downloads (download_id TEXT PRIMARY KEY,export_id TEXT NOT NULL,created_at INTEGER NOT NULL);`

// AddBackupExport journals a published export file.
func (s *Store) AddBackupExport(ctx context.Context, e BackupExport) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.db.ExecContext(ctx, "INSERT INTO backup_exports VALUES (?,?,?,?,?,?,?,?,?,?)", e.ID, s.epoch, e.ServerID, e.BackupID, e.RepositoryID, e.SnapshotID, e.Size, e.SHA256, nanos(e.CreatedAt), nanos(e.LastUsedAt))
	return err
}

// exportLinkRetention outlives every token that can still arrive for a link.
const exportLinkRetention = 24 * time.Hour

// LinkBackupExport records that download is served from export. It also
// forgets old links whose export is gone.
func (s *Store) LinkBackupExport(ctx context.Context, download, export string, at time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, err := s.db.ExecContext(ctx, "DELETE FROM backup_export_downloads WHERE created_at<? AND export_id NOT IN (SELECT id FROM backup_exports)", nanos(at.Add(-exportLinkRetention))); err != nil {
		return err
	}
	_, err := s.db.ExecContext(ctx, "INSERT OR REPLACE INTO backup_export_downloads VALUES (?,?,?)", download, export, nanos(at))
	return err
}

// LinkedBackupExport returns the export of download, or "" without one.
func (s *Store) LinkedBackupExport(ctx context.Context, download string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var id string
	err := s.db.QueryRowContext(ctx, "SELECT export_id FROM backup_export_downloads WHERE download_id=?", download).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return id, err
}

// UseBackupExport moves the retention of an export that is still listed.
func (s *Store) UseBackupExport(ctx context.Context, id string, at time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.db.ExecContext(ctx, "UPDATE backup_exports SET last_used_at=? WHERE id=?", nanos(at), id)
	return err
}

// RemoveBackupExport forgets an export. The links of its downloads stay for a
// while, so a token that arrives late is refused instead of starting a build
// without a lease.
func (s *Store) RemoveBackupExport(ctx context.Context, id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.db.ExecContext(ctx, "DELETE FROM backup_exports WHERE id=?", id)
	return err
}

// BackupExports lists the exports of this enrollment and first forgets those
// of an earlier one.
func (s *Store) BackupExports(ctx context.Context) ([]BackupExport, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, err := s.db.ExecContext(ctx, "DELETE FROM backup_exports WHERE epoch<>?", s.epoch); err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, "SELECT id,server_id,backup_id,repository_id,snapshot_id,size,sha256,created_at,last_used_at FROM backup_exports ORDER BY id")
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []BackupExport
	for rows.Next() {
		var e BackupExport
		var created, used int64
		if err = rows.Scan(&e.ID, &e.ServerID, &e.BackupID, &e.RepositoryID, &e.SnapshotID, &e.Size, &e.SHA256, &created, &used); err != nil {
			return nil, err
		}
		e.CreatedAt = time.Unix(0, created)
		if used != 0 {
			e.LastUsedAt = time.Unix(0, used)
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

func nanos(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	return t.UnixNano()
}
