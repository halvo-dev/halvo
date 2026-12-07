package store

import (
	"context"
	"database/sql"
	"errors"
	"strconv"
)

// AppliedSettingsRevision is the last persisted nft-verified revision.
func (s *Store) AppliedSettingsRevision(ctx context.Context) (uint64, error) {
	var value string
	err := s.db.QueryRowContext(ctx, "SELECT revision FROM node_settings_applied WHERE id=1").Scan(&value)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	return strconv.ParseUint(value, 10, 64)
}

// SetAppliedSettingsRevision journals the verified revision, including the
// closed boot baseline (zero); the desired snapshot retains the high-water mark.
func (s *Store) SetAppliedSettingsRevision(ctx context.Context, revision uint64) error {
	_, err := s.db.ExecContext(ctx, "INSERT INTO node_settings_applied VALUES (1,?) ON CONFLICT(id) DO UPDATE SET revision=excluded.revision", strconv.FormatUint(revision, 10))
	return err
}
