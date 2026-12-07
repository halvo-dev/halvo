package auth

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/halvo/halvo/gen/activity"
	"github.com/halvo/halvo/internal/panel/auth/store"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/platform/problem"
)

// The account export (TASK-0148 FT-P1, PRIV-NC: GDPR access and
// portability, §4.8). GET /api/client/account/export (sudo, D9) returns
// the caller's own data; every section reuses the service read of its own
// account route, so the export never shows more than those routes. This
// file holds the rate limit and the activity event; the HTTP handler
// (auth/http/export.go) assembles the sections.

// Bounds of one export (contracts/openapi/panel.yaml AccountExport).
const (
	// ExportsPerUser exports per ExportWindow and user (S-09: the key is
	// the user, never global).
	ExportsPerUser = 5
	ExportWindow   = time.Hour
	// ExportMaxSessions, ExportMaxServers and ExportMaxActivity bound the
	// sections; a cut section is named in truncated (newest kept).
	ExportMaxSessions = 1000
	ExportMaxServers  = 1000
	ExportMaxActivity = 5000
)

// AllowAccountExport counts one export of sess's user against
// ExportsPerUser per ExportWindow (429 rate_limited with Retry-After).
func (s *Service) AllowAccountExport(ctx context.Context, sess Session) error {
	if sess.ID == 0 || sess.User.ID == "" {
		return ErrUnauthorized
	}
	ok, retry, err := s.exportUser.Allow(ctx, sess.User.ID)
	if err != nil {
		return fmt.Errorf("auth: export limit: %w", err)
	}
	if !ok {
		return problem.RateLimited(retry)
	}
	return nil
}

// RecordAccountExport records account:data.export for sess's user after
// re-validating the session under the user row lock (a session revoked
// while the export was assembled gets no export).
func (s *Service) RecordAccountExport(ctx context.Context, sess Session, c Client) error {
	if sess.ID == 0 || sess.User.ID == "" {
		return ErrUnauthorized
	}
	err := db.InTx(ctx, s.pool, func(tx pgx.Tx) error {
		u, err := store.New(tx).LockAccountForUpdate(ctx, sess.User.ID)
		if db.IsNoRows(err) {
			return ErrUnauthorized
		}
		if err != nil {
			return err
		}
		if err := s.requireSession(ctx, tx, sess, u.AuthVersion, s.clock.Now()); err != nil {
			return err
		}
		return s.recordUser(ctx, tx, activity.AccountDataExport, u.ID, u.RootAdmin, c, nil)
	})
	var pe *problem.Error
	switch {
	case errors.As(err, &pe):
		return err
	case err != nil:
		return fmt.Errorf("auth: record account export: %w", err)
	}
	return nil
}

// ExportSessions returns at most ExportMaxSessions of the live sessions of
// sess's user (ListSessions pages) and whether more exist.
func (s *Service) ExportSessions(ctx context.Context, sess Session) ([]SessionInfo, bool, error) {
	var out []SessionInfo
	after := ""
	for {
		list, err := s.ListSessions(ctx, sess, after, 100)
		if err != nil {
			return nil, false, err
		}
		out = append(out, list...)
		if len(out) > ExportMaxSessions {
			return out[:ExportMaxSessions], true, nil
		}
		if len(list) < 100 {
			return out, false, nil
		}
		after = list[len(list)-1].PublicID
	}
}

// ExportAccountKeys returns every account API key of sess's user
// (metadata only, never the key or its hash; at most AccountKeysPerUser).
func (s *Service) ExportAccountKeys(ctx context.Context, sess Session) ([]KeyInfo, error) {
	var out []KeyInfo
	after := ""
	for {
		list, err := s.ListKeys(ctx, sess, KeyAccount, after, 100)
		if err != nil {
			return nil, err
		}
		out = append(out, list...)
		if len(list) < 100 {
			return out, nil
		}
		after = list[len(list)-1].ID
	}
}
