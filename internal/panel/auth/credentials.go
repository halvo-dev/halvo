package auth

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/halvo/halvo/gen/activity"
	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/internal/panel/auth/store"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/platform/hook"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/shared/secret"
)

// Credential issuance and the S-03 trigger of M3 (SPEC-0003 D28, D33, D43,
// D47, § Behavior 5.3 and 6.1). The rules:
//
//   - The expensive password check runs outside any transaction against a
//     snapshot of auth_version; the transaction that creates the session,
//     signs the token or grants SFTP then takes the user row FOR SHARE and
//     fails if auth_version moved since the snapshot.
//   - A credential issued for a session (files and console tokens) is
//     signed only after the session row was re-validated under that lock and
//     its auth_version equals the user's (D43).
//   - A password change takes the user row FOR UPDATE, so it waits for every
//     issuing transaction and they wait for it; it bumps auth_version and
//     records the revocation in the same transaction (S-03, D47).

// UserRevoker records a user-wide revocation inside the caller's
// transaction (authz.Revoker.RevokeUser, SPEC-0003 § Behavior 6.2). The
// caller has already bumped auth_version under the user row lock and passes
// the new value.
type UserRevoker interface {
	RevokeUser(ctx context.Context, tx pgx.Tx, userID string, authVersion int64) error
}

// SetRevoker wires the revocation log (set once at startup). Without it a
// password change fails closed.
func (s *Service) SetRevoker(r UserRevoker) { s.revoker = r }

// ErrPasswordConflict answers a password change that lost against a
// concurrent one: nothing was changed.
var ErrPasswordConflict = problem.New(apierrors.Conflict, "The password was changed concurrently; nothing was changed.")

// LockForIssue takes the user row FOR SHARE inside the caller's transaction,
// re-validates the session that authenticated the request and returns the
// user's auth_version, the av of the credential to sign (D43). A session that
// is gone, expired, not authenticated or carries another auth_version than
// the user is ErrUnauthorized; a user who does not comply with
// auth.mfa_required is ErrMfaRequired (SPEC-0009 D40).
func (s *Service) LockForIssue(ctx context.Context, tx pgx.Tx, sess Session) (int64, error) {
	if sess.ID == 0 || sess.User.ID == "" {
		return 0, ErrUnauthorized
	}
	q := store.New(tx)
	u, err := q.LockUserForShare(ctx, sess.User.ID)
	if db.IsNoRows(err) {
		return 0, ErrUnauthorized
	}
	if err != nil {
		return 0, fmt.Errorf("auth: lock user: %w", err)
	}
	sv, err := q.ValidSessionVersion(ctx, store.ValidSessionVersionParams{ID: sess.ID, UserID: sess.User.ID, Now: s.clock.Now()})
	if db.IsNoRows(err) {
		return 0, ErrUnauthorized
	}
	if err != nil {
		return 0, fmt.Errorf("auth: session: %w", err)
	}
	if sv != u.AuthVersion || sess.AuthVersion != u.AuthVersion {
		return 0, ErrUnauthorized
	}
	// SPEC-0009 D51 (TASK-0155): no credential for a suspended user.
	if u.Suspended {
		return 0, ErrAccountSuspended
	}
	// SPEC-0009 D40: no credential for a user who does not comply with
	// auth.mfa_required, whatever the session's stamp says.
	user := sess.User
	user.RootAdmin = u.RootAdmin
	ok, err := s.Compliant(ctx, tx, user)
	if err != nil {
		return 0, err
	}
	if !ok {
		return 0, ErrMfaRequired
	}
	return u.AuthVersion, nil
}

// ChangePasswordInput is one password change of the caller's own account.
type ChangePasswordInput struct {
	Session Session
	// Current is the current password; it is required exactly when the
	// user has one (SPEC-0009 D88).
	Current    secret.Secret
	HasCurrent bool
	New        secret.Secret
	ClientIP   netip.Addr
	UserAgent  string
}

// ChangePassword is the M3 revocation trigger (SPEC-0003 § Behavior 6.1)
// in sudo mode (SPEC-0009 D9; the access matrix checked the ticket): the
// lockout counters as login, the current password verified outside the
// transaction against a snapshot of auth_version (a wrong one counts as a
// failure; an account without a password sets its first one with the sudo
// ticket alone, D88), then one transaction: the user row FOR UPDATE,
// auth_version unchanged since the snapshot (else ErrPasswordConflict), the
// caller's session still valid with the user's auth_version and its sudo
// ticket valid (else ErrUnauthorized, ErrSudoRequired), the new hash with
// auth_version + 1, every other session of the user deleted, the caller's
// session rotated with its state, factors and sudo ticket (rotateSession,
// keepSudo, D62), and the revocation log entry with its per-node commands;
// every open one-time token of the user is deleted and
// account:password.change is recorded (its mail fan-out queues
// password_changed, SPEC-0008 D35, AC-09). The result is the caller's
// rotated session.
func (s *Service) ChangePassword(ctx context.Context, in ChangePasswordInput) (*LoginResult, error) {
	if in.Session.ID == 0 || in.Session.User.ID == "" {
		return nil, ErrUnauthorized
	}
	if s.revoker == nil {
		return nil, errors.New("auth: no revoker wired; refusing a password change without revocation")
	}
	if err := ValidatePassword(in.New); err != nil {
		return nil, problem.Validation(problem.Field("/new_password", apierrors.ValidationFailed))
	}
	userID := in.Session.User.ID
	q := store.New(s.pool)
	cred, err := q.GetUserCredentials(ctx, userID)
	if db.IsNoRows(err) {
		return nil, ErrUnauthorized
	}
	if err != nil {
		return nil, fmt.Errorf("auth: user: %w", err)
	}
	// D88: current_password exactly when the account has a password.
	if (cred.PasswordHash != nil) != in.HasCurrent {
		return nil, problem.Validation(problem.Field("/current_password", apierrors.ValidationFailed))
	}
	identKey := counterKey("identifier", cred.Username)
	ipKey := counterKey("ip", ipSubject(in.ClientIP))
	if cred.PasswordHash != nil {
		ok, err := s.verifyPasswordAttempt(ctx, in.Current, *cred.PasswordHash, true, identKey, ipKey, in.Session.User.ID)
		if err != nil {
			return nil, err
		}
		if !ok {
			return nil, ErrInvalidCredentials
		}
	}
	newHash, err := s.hashPassword(ctx, in.New)
	if err != nil {
		return nil, err
	}
	s.Hooks.Run(ctx, hook.PasswordVerified)

	var res *LoginResult
	err = db.InTx(ctx, s.pool, func(tx pgx.Tx) error {
		tq := store.New(tx)
		av, err := tq.LockUserForUpdate(ctx, userID)
		if db.IsNoRows(err) {
			return ErrUnauthorized
		}
		if err != nil {
			return err
		}
		if av != cred.AuthVersion {
			return ErrPasswordConflict
		}
		// A fresh time under the lock: the password check, the hash and the
		// lock wait may have outlived the session or its sudo ticket (D43).
		now := s.clock.Now()
		if err := s.requireSudo(ctx, tx, in.Session, av, now); err != nil {
			return err
		}
		next, err := tq.SetPassword(ctx, store.SetPasswordParams{PasswordHash: &newHash, Now: &now, ID: userID, AuthVersion: av})
		if db.IsNoRows(err) {
			return ErrPasswordConflict
		}
		if err != nil {
			return err
		}
		if _, err := tq.DeleteOtherUserSessions(ctx, store.DeleteOtherUserSessionsParams{UserID: userID, Keep: in.Session.ID}); err != nil {
			return err
		}
		if err := tq.ResetLoginCounter(ctx, identKey); err != nil {
			return err
		}
		if res, err = s.rotateSession(ctx, tx, userID, in.Session.ID, next, true); err != nil {
			return err
		}
		// SPEC-0008 D35: a password change invalidates every open setup
		// and reset token of the user.
		if _, err := tq.DeleteOpenTokens(ctx, userID); err != nil {
			return err
		}
		if err := s.revoker.RevokeUser(ctx, tx, userID, next); err != nil {
			return err
		}
		ev := userEvent(activity.AccountPasswordChange, userID, Client{IP: in.ClientIP, UserAgent: in.UserAgent}, noProps())
		ev.Actor.IsAdmin = res.Session.User.RootAdmin
		if err := s.record(ctx, tx, ev); err != nil {
			return err
		}
		s.Hooks.Run(ctx, hook.PasswordBumped)
		return nil
	})
	switch {
	case errors.Is(err, ErrPasswordConflict), errors.Is(err, ErrUnauthorized), errors.Is(err, ErrSudoRequired):
		return nil, err
	case err != nil:
		return nil, fmt.Errorf("auth: change password: %w", err)
	}
	s.logger.InfoContext(ctx, "password changed; every other session and credential of the user revoked", "user_id", userID, "auth_version", res.Session.AuthVersion)
	return res, nil
}

// SftpInput is one SFTP password attempt as the daemon reports it.
type SftpInput struct {
	Username string
	Password secret.Secret
	ClientIP netip.Addr
	// Fence runs first in the grant transaction, before the user row is
	// locked: the caller binds the grant to the asserted node and epoch
	// there (node row FOR SHARE, lock order in internal/panel/doc.go). Its
	// error is returned as is and not counted as a failure.
	Fence func(ctx context.Context, tx pgx.Tx) error
	// LockTarget is the grant's pre-user phase: it runs after Fence and
	// before the user row is locked and takes the rows that every account
	// transaction locks before auth.users — the target server FOR SHARE
	// (account deletion and subuser changes lock servers before users;
	// lock order next to keepUsableRoot, rootguard.go; rv0151 F1). The
	// authorize callback then revalidates the grant under these locks and
	// must not take a row lock to the left of auth.users for the first
	// time. ErrInvalidCredentials refuses (counted), ErrGrantUnavailable
	// refuses without counting; another error fails. nil takes nothing.
	LockTarget func(ctx context.Context, tx pgx.Tx) error
}

// runPreUser runs the grant transaction's phases before the user row: the
// fence (its error is recorded in fenced and returned as is) and the
// target lock (LockTarget).
func runPreUser(ctx context.Context, tx pgx.Tx, fence, lockTarget func(context.Context, pgx.Tx) error, fenced *error) error {
	if fence != nil {
		if err := fence(ctx, tx); err != nil {
			*fenced = err
			return err
		}
	}
	if lockTarget != nil {
		return lockTarget(ctx, tx)
	}
	return nil
}

// sftpRefusal answers a refused SFTP credential (err is
// ErrInvalidCredentials or the failure count's error) after ResponseFloor
// since start, so every refusal of a password or key login costs the same
// (rv0151 F2). The wait's own error (a canceled request) does not change
// the answer.
func (s *Service) sftpRefusal(ctx context.Context, start time.Time, err error) error {
	if errors.Is(err, ErrInvalidCredentials) {
		_ = s.WaitFloor(ctx, start)
	}
	return err
}

// SftpUser is the user an SFTP grant is for, with the auth_version read
// under the user row lock. A key grant (AuthenticateSftpKey) also carries
// the key's ID and fingerprint (D42); both are empty for a password grant.
type SftpUser struct {
	User           User
	AuthVersion    int64
	SSHKeyID       string
	KeyFingerprint string
}

// SftpAuthorize runs inside the grant transaction after the user row was
// locked FOR SHARE and found unchanged. It returns ErrInvalidCredentials to
// refuse (the attempt counts as a failure), ErrGrantUnavailable to refuse
// without counting (SPEC-0014 D73) or another error to fail.
type SftpAuthorize func(ctx context.Context, tx pgx.Tx, u SftpUser) error

// AuthenticateSftp checks an SFTP password (SPEC-0003 § Behavior 5.3): the
// lockout counters shared with login (S-09), Argon2id with the dummy hash
// for unknown users (T-B06), against an unlocked snapshot of auth_version
// (a separate counter transaction reserves the attempt);
// then the grant transaction with the fence, the pre-user phase
// (SftpInput.LockTarget), the user row FOR SHARE, auth_version unchanged,
// password SFTP not switched off by the user (SPEC-0009 D23, key-only
// mode), no second factor (D33) and authorize. Every refusal is
// ErrInvalidCredentials (or a rate limit), counts on both counters and
// answers after ResponseFloor (sftpRefusal); success resets the
// identifier counter.
func (s *Service) AuthenticateSftp(ctx context.Context, in SftpInput, authorize SftpAuthorize) (SftpUser, error) {
	start := s.clock.Now()
	name := NormalizeIdentifier(in.Username)
	identKey := counterKey("identifier", name)
	ipKey := counterKey("ip", ipSubject(in.ClientIP))
	q := store.New(s.pool)
	row, err := q.GetUserByUsername(ctx, name)
	found := err == nil
	if err != nil && !db.IsNoRows(err) {
		return SftpUser{}, fmt.Errorf("auth: look up user: %w", err)
	}
	// A passwordless account takes the unknown-user path (SPEC-0005 D17).
	hash := s.dummyHash
	if found && row.PasswordHash != nil {
		hash = *row.PasswordHash
	} else {
		found = false
	}
	ok, err := s.verifyPasswordAttempt(ctx, in.Password, hash, found, identKey, ipKey, row.ID)
	if err != nil {
		return SftpUser{}, err
	}
	if !ok {
		return SftpUser{}, s.sftpRefusal(ctx, start, ErrInvalidCredentials)
	}
	s.Hooks.Run(ctx, hook.SftpVerified)
	u := SftpUser{User: User{ID: row.ID, Username: row.Username, Email: row.Email, RootAdmin: row.RootAdmin}, AuthVersion: row.AuthVersion}
	var fenced error
	err = db.InTx(ctx, s.pool, func(tx pgx.Tx) error {
		if err := runPreUser(ctx, tx, in.Fence, in.LockTarget, &fenced); err != nil {
			return err
		}
		tq := store.New(tx)
		locked, err := tq.LockUserForShare(ctx, row.ID)
		if db.IsNoRows(err) || (err == nil && locked.AuthVersion != row.AuthVersion) {
			return errVersionRace
		}
		if err != nil {
			return err
		}
		// SPEC-0009 D51 (TASK-0155): a suspended user gets no SFTP grant;
		// refused like a wrong password (the same answer and floor).
		if locked.Suspended {
			return ErrInvalidCredentials
		}
		// SPEC-0009 D23: key-only SFTP refuses every password like a
		// wrong one.
		allowed, err := s.SftpPasswordLogin(ctx, tx, row.ID)
		if err != nil {
			return err
		}
		if !allowed {
			return ErrInvalidCredentials
		}
		second, err := s.HasSecondFactor(ctx, tx, row.ID)
		if err != nil {
			return err
		}
		if second {
			return ErrInvalidCredentials
		}
		// SPEC-0009 D40: a user who must have a second factor and has none
		// gets no SFTP grant (no factor here means non-compliant when
		// covered).
		user := u.User
		user.RootAdmin = locked.RootAdmin
		compliant, err := s.Compliant(ctx, tx, user)
		if err != nil {
			return err
		}
		if !compliant {
			return ErrInvalidCredentials
		}
		if err := authorize(ctx, tx, u); err != nil {
			return err
		}
		return tq.ResetLoginCounter(ctx, identKey)
	})
	switch {
	case fenced != nil:
		return SftpUser{}, fenced
	case errors.Is(err, errVersionRace), errors.Is(err, ErrGrantUnavailable):
		return SftpUser{}, s.sftpRefusal(ctx, start, ErrInvalidCredentials)
	case errors.Is(err, ErrInvalidCredentials):
		return SftpUser{}, s.sftpRefusal(ctx, start, s.fail(ctx, q, identKey, ipKey))
	case err != nil:
		return SftpUser{}, fmt.Errorf("auth: sftp grant: %w", err)
	}
	return u, nil
}

// hashOrDummy returns the stored hash, or the dummy hash for a passwordless
// account (SPEC-0005 D17), so a verification always costs the same.
func (s *Service) hashOrDummy(h *string) string {
	if h == nil {
		return s.dummyHash
	}
	return *h
}

// checkLockout answers rate_limited while either counter is locked.
func (s *Service) checkLockout(ctx context.Context, q *store.Queries, identKey, ipKey []byte) error {
	now := s.clock.Now()
	locked, err := q.LockedUntil(ctx, store.LockedUntilParams{
		Keys: [][]byte{identKey, ipKey}, WindowStart: now.Add(-LockoutWindow), Now: now,
	})
	switch {
	case err == nil && locked != nil:
		return problem.RateLimited(locked.Sub(now))
	case err != nil && !db.IsNoRows(err):
		return fmt.Errorf("auth: lockout check: %w", err)
	}
	return nil
}

// fail counts one failure on both counters and returns ErrInvalidCredentials.
func (s *Service) fail(ctx context.Context, q *store.Queries, identKey, ipKey []byte) error {
	now := s.clock.Now()
	if err := s.recordFailure(ctx, q, identKey, "identifier", IdentifierThreshold, now); err != nil {
		return err
	}
	if err := s.recordFailure(ctx, q, ipKey, "ip", IPThreshold, now); err != nil {
		return err
	}
	return ErrInvalidCredentials
}

// UserVersion is the current auth_version of a user.
type UserVersion struct {
	UserID      string
	AuthVersion int64
	RootAdmin   bool
}

// UserVersions returns the current auth_version of each existing user of
// ids, by ID, read through dbtx (SFTP renewals).
func (s *Service) UserVersions(ctx context.Context, dbtx db.DBTX, ids []string) (map[string]UserVersion, error) {
	rows, err := store.New(dbtx).UserVersions(ctx, ids)
	if err != nil {
		return nil, fmt.Errorf("auth: user versions: %w", err)
	}
	out := make(map[string]UserVersion, len(rows))
	for _, r := range rows {
		out[r.ID] = UserVersion{UserID: r.ID, AuthVersion: r.AuthVersion, RootAdmin: r.RootAdmin}
	}
	return out, nil
}

// SnapshotUserVersions returns one keyset page (IDs after after, at most
// limit) of the auth_version of the given owners and every root admin, read
// through dbtx (revocation snapshots, SPEC-0003 § Behavior 6.4).
func (s *Service) SnapshotUserVersions(ctx context.Context, dbtx db.DBTX, owners []string, after string, limit int) ([]UserVersion, error) {
	rows, err := store.New(dbtx).SnapshotUserVersions(ctx, store.SnapshotUserVersionsParams{
		Owners: owners, After: after, Max: int32(limit), //nolint:gosec // limit ≤ 10 001
	})
	if err != nil {
		return nil, fmt.Errorf("auth: snapshot users: %w", err)
	}
	out := make([]UserVersion, 0, len(rows))
	for _, r := range rows {
		out = append(out, UserVersion{UserID: r.ID, AuthVersion: r.AuthVersion})
	}
	return out, nil
}
