package store

import (
	"context"
	"database/sql"
	"errors"
	"time"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/runtime"
	"github.com/halvo/halvo/internal/shared/tokens"
)

// Bounds of the link tokens the node holds (GrantLinkToken), used ones
// included until they expire.
const (
	LinkTokensPerServer = 4096
	LinkTokenLimit      = tokens.LinksPerNode
)

// LinkToken is the state of one link token (SPEC-0016 D27). Only the SHA-256 of
// the token is known here.
type LinkToken struct {
	Hash      tokens.OpaqueHash
	NodeID    string
	ServerID  string
	UserID    string
	Operation daemonv1.LinkTokenOperation
	// Path is the file of a download or the directory of an upload.
	Path string
	// Replace lets an upload replace an existing file.
	Replace bool
	// BackupID and DownloadJTI name the prepared backup download.
	BackupID    string
	DownloadJTI string
	ExpiresAt   time.Time
	// AuthVersion and GrantGeneration are the versions of the permission check.
	AuthVersion     uint64
	GrantGeneration uint64
}

// linkTokensSchema: used_at stays 0 until the token is redeemed. A row of an
// earlier enrollment is never read.
const linkTokensSchema = `CREATE TABLE IF NOT EXISTS link_tokens (hash BLOB PRIMARY KEY,epoch INTEGER NOT NULL,node_id TEXT NOT NULL,server_id TEXT NOT NULL,user_id TEXT NOT NULL,operation INTEGER NOT NULL,path TEXT NOT NULL,replace INTEGER NOT NULL,backup_id TEXT NOT NULL,download_jti TEXT NOT NULL,expires_at INTEGER NOT NULL,auth_version INTEGER NOT NULL,grant_generation INTEGER NOT NULL,used_at INTEGER NOT NULL DEFAULT 0);
CREATE INDEX IF NOT EXISTS link_tokens_server ON link_tokens(server_id);
CREATE INDEX IF NOT EXISTS link_tokens_expires ON link_tokens(expires_at);`

// AddLinkToken stores t before the node answers for it. A token that is known
// already stays as it is, also after its use. A server that is not on this node
// is not_found; a full table is rate_limited.
//
// Links that no request can open any more take no place: before it counts, it
// removes those that expired, those of an earlier enrollment, of a server that
// is gone and below the applied versions of their user or server. A repeated
// command cannot revive one of these, because its versions are as old. The
// work is bounded by LinkTokenLimit rows.
func (s *Store) AddLinkToken(ctx context.Context, t LinkToken, now time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err = tx.ExecContext(ctx, `DELETE FROM link_tokens WHERE expires_at<=? OR epoch<>? OR NOT EXISTS (SELECT 1 FROM servers s WHERE s.id=server_id)
OR EXISTS (SELECT 1 FROM watermark_servers w WHERE w.server_id=link_tokens.server_id AND w.grant_generation>link_tokens.grant_generation)
OR EXISTS (SELECT 1 FROM watermark_users w WHERE w.user_id=link_tokens.user_id AND w.auth_version>link_tokens.auth_version)`, nanos(now), s.epoch); err != nil {
		return err
	}
	var known, server bool
	var same, all int
	if err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM link_tokens WHERE hash=?),EXISTS(SELECT 1 FROM servers WHERE id=?),
(SELECT count(*) FROM link_tokens WHERE server_id=?),(SELECT count(*) FROM link_tokens)`, t.Hash[:], t.ServerID, t.ServerID).Scan(&known, &server, &same, &all); err != nil {
		return err
	}
	switch {
	case known:
		return tx.Commit()
	case !server:
		return runtime.Failure("not_found")
	case same >= LinkTokensPerServer || all >= LinkTokenLimit:
		return runtime.Failure("rate_limited")
	}
	if _, err = tx.ExecContext(ctx, "INSERT INTO link_tokens VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,0)", t.Hash[:], s.epoch, t.NodeID, t.ServerID, t.UserID, t.Operation, t.Path, t.Replace, t.BackupID, t.DownloadJTI, nanos(t.ExpiresAt), t.AuthVersion, t.GrantGeneration); err != nil {
		return err
	}
	return tx.Commit()
}

// LinkToken returns the token with hash if it is unused and has not expired,
// or nil.
func (s *Store) LinkToken(ctx context.Context, hash tokens.OpaqueHash, now time.Time) (*LinkToken, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	t := LinkToken{Hash: hash}
	var expires int64
	err := s.db.QueryRowContext(ctx, "SELECT node_id,server_id,user_id,operation,path,replace,backup_id,download_jti,expires_at,auth_version,grant_generation FROM link_tokens WHERE hash=? AND epoch=? AND used_at=0 AND expires_at>?", hash[:], s.epoch, nanos(now)).
		Scan(&t.NodeID, &t.ServerID, &t.UserID, &t.Operation, &t.Path, &t.Replace, &t.BackupID, &t.DownloadJTI, &expires, &t.AuthVersion, &t.GrantGeneration)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	t.ExpiresAt = time.Unix(0, expires)
	return &t, nil
}

// RedeemLinkToken uses the token up and reports whether this call did it. One
// conditional update decides, so of two requests at the same time one gets
// true. It matches everything the token is bound to, not only its hash.
func (s *Store) RedeemLinkToken(ctx context.Context, t LinkToken, now time.Time) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	res, err := s.db.ExecContext(ctx, `UPDATE link_tokens SET used_at=? WHERE hash=? AND epoch=? AND used_at=0 AND expires_at>?
AND node_id=? AND server_id=? AND user_id=? AND operation=? AND path=? AND replace=? AND backup_id=? AND download_jti=? AND auth_version=? AND grant_generation=?`,
		nanos(now), t.Hash[:], s.epoch, nanos(now), t.NodeID, t.ServerID, t.UserID, t.Operation, t.Path, t.Replace, t.BackupID, t.DownloadJTI, t.AuthVersion, t.GrantGeneration)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}
