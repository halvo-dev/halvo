package linktokens

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/linktokens/store"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/halvo/halvo/internal/shared/tokens"
)

// SetWaits replaces how long Mint waits for the node.
func (s *Service) SetWaits(answer, prepare time.Duration) { s.answer, s.prepare = answer, prepare }

// ValidPath is validPath.
func ValidPath(p string) bool { return validPath(p) }

// Insert stores a link to a file that was checked with the versions.
func (s *Service) Insert(ctx context.Context, subj authz.Subject, server string, authVersion, grantGeneration int64) error {
	_, hash, err := tokens.GenerateLink()
	if err != nil {
		return err
	}
	return db.InTx(ctx, s.Pool, func(tx pgx.Tx) error {
		_, err := s.insertTx(ctx, tx, subj, server, store.InsertLinkTokenParams{
			CommandID: ids.New(ids.Command), TokenSha256: hash[:], ServerID: server, UserID: subj.UserID, Operation: string(FileDownload), Path: "a.txt",
			AuthVersion: authVersion, GrantGeneration: grantGeneration, ExpiresAt: s.Clock.Now().Add(tokens.LinkLifetime),
		})
		return err
	})
}
