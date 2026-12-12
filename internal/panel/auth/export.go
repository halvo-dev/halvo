package auth

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/halvo/halvo/gen/activity"
	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/auth/store"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/shared/ids"
)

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

// AllowAccountExport charges the acting user for either export operation
// (429 rate_limited with Retry-After after ExportsPerUser per ExportWindow).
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

// AdminExportTarget identifies the user whose account data may be read.
type AdminExportTarget struct {
	UserID      string
	RootAdmin   bool
	authVersion int64
}

// PrepareAccountExport checks the target using deletion's dominance rule.
// The HTTP handler has already checked sudo and permission and charged the
// acting user's export budget. readServers runs under the target's row
// lock, so the memberships read are covered by the same dominance check.
func (a Admin) PrepareAccountExport(ctx context.Context, actor AdminActor, targetID string, readServers func(db.DBTX) error) (AdminExportTarget, error) {
	var out AdminExportTarget
	if err := actorForm(actor, adminRule{humanOnly: true}); err != nil {
		return out, err
	}
	if actor.System {
		return out, ErrUnauthorized
	}
	if !ids.Valid(ids.User, targetID) {
		return out, ErrNoSuchUser
	}
	err := db.InTx(ctx, a.s.pool, func(tx pgx.Tx) error {
		target, _, err := a.checkAccountExport(ctx, tx, actor, targetID)
		if err != nil {
			return err
		}
		out = AdminExportTarget{UserID: target.ID, RootAdmin: target.RootAdmin, authVersion: target.AuthVersion}
		return readServers(tx)
	})
	return out, adminErr(err)
}

// RecordAccountExport rechecks access and records the export before any
// document is sent. Its result says whether the actor may receive IPs.
func (a Admin) RecordAccountExport(ctx context.Context, actor AdminActor, target AdminExportTarget) (bool, error) {
	var showIPs bool
	if err := actorForm(actor, adminRule{humanOnly: true}); err != nil {
		return false, err
	}
	if actor.System {
		return false, ErrUnauthorized
	}
	err := db.InTx(ctx, a.s.pool, func(tx pgx.Tx) error {
		locked, grants, err := a.checkAccountExport(ctx, tx, actor, target.UserID)
		if err != nil {
			return err
		}
		// Role changes bump auth_version. The activity projection must
		// still reflect the target's grants when the export is recorded.
		if locked.AuthVersion != target.authVersion {
			return problem.New(apierrors.Forbidden, "The target's account access changed during the export. Try again.")
		}
		showIPs = grants.HasAll(permissions.AdminActivityIps)
		c := adminTx{target: locked, actor: actor.eventActor()}
		return a.s.record(ctx, tx, c.event(activity.AdminUserDataExport, nil, actor.Client))
	})
	return showIPs, adminErr(err)
}

func (a Admin) checkAccountExport(ctx context.Context, tx pgx.Tx, actor AdminActor, targetID string) (store.LockAdminTargetRow, AdminGrants, error) {
	target, locked, err := lockAdminUsers(ctx, store.New(tx), actor.userID(), targetID)
	if err != nil {
		return target, AdminGrants{}, err
	}
	if err := a.s.requireSudo(ctx, tx, *actor.Session, locked.AuthVersion, a.s.clock.Now()); err != nil {
		return target, AdminGrants{}, err
	}
	grants, err := a.authorize(ctx, tx, actor, locked, permissions.AdminUsersExport)
	if err != nil {
		return target, AdminGrants{}, err
	}
	return target, grants, a.dominate(ctx, tx, grants, locked.RootAdmin, target, ClassDeletion)
}

// AccountExportDetails holds the account-route projections owned by auth.
type AccountExportDetails struct {
	Account           Account
	Mfa               MfaStatus
	Passkeys          []Passkey
	Identities        []Identity
	Sessions          []SessionInfo
	SessionsTruncated bool
	Keys              []KeyInfo
	SSHKeys           []SSHKey
}

// ReadAccountExport returns the auth sections for an already authorized
// export. currentSessionID is zero when exporting another user's data.
func (s *Service) ReadAccountExport(ctx context.Context, userID string, currentSessionID int64) (AccountExportDetails, error) {
	var out AccountExportDetails
	var err error
	if out.Account, err = s.Account(ctx, userID); err != nil {
		return out, err
	}
	if out.Mfa, err = s.mfaStatus(ctx, userID); err != nil {
		return out, err
	}
	if out.Passkeys, err = s.listPasskeys(ctx, userID); err != nil {
		return out, err
	}
	if out.Identities, err = s.listIdentities(ctx, userID); err != nil {
		return out, err
	}
	if out.Sessions, out.SessionsTruncated, err = s.exportSessions(ctx, userID, currentSessionID); err != nil {
		return out, err
	}
	if out.Keys, err = s.exportAccountKeys(ctx, userID); err != nil {
		return out, err
	}
	out.SSHKeys, err = s.listSSHKeys(ctx, userID)
	return out, err
}

// exportSessions reads at most ExportMaxSessions of the live sessions.
func (s *Service) exportSessions(ctx context.Context, userID string, currentSessionID int64) ([]SessionInfo, bool, error) {
	var out []SessionInfo
	after := ""
	for {
		list, err := s.listSessions(ctx, userID, currentSessionID, after, 100)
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

// exportAccountKeys returns every account API key of the user
// (metadata only, never the key or its hash; at most AccountKeysPerUser).
func (s *Service) exportAccountKeys(ctx context.Context, userID string) ([]KeyInfo, error) {
	var out []KeyInfo
	after := ""
	for {
		list, err := s.listKeys(ctx, userID, KeyAccount, after, 100)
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
