package auth

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/halvo/halvo/gen/activity"
	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/internal/panel/auth/store"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/shared/secret"
)

// Sudo mode (SPEC-0009 D9, D62, D64; T-A02).

// Sudo methods (the auth:sudo method values).
const (
	SudoMethodPassword     = "password"
	SudoMethodPasskey      = "passkey"
	SudoMethodTOTP         = "totp"
	SudoMethodRecoveryCode = "recovery_code"
	SudoMethodEmail        = "email"
	SudoMethodIdentity     = "identity"
)

// ErrSudoPasswordDisabled refuses password sudo while auth.password_login
// is disabled (D92): the user needs a second factor, a passkey or a fresh
// identity-provider authentication, and enrolls a factor or links an
// identity first if they have none.
var ErrSudoPasswordDisabled = problem.New(apierrors.MfaRequired,
	"Password confirmation is turned off. Confirm with a second factor, a passkey or your identity provider; enroll a factor or link an identity first if you have none.")

// SudoGrant is an entered sudo mode: the session on its rotated ID with
// the new cookie token, and the end of the ticket.
type SudoGrant struct {
	LoginResult
	SudoUntil time.Time
}

// EnterSudoPassword re-confirms the session's user with the password
// (POST /api/client/auth/sudo, method password). The lockout counters are
// login's (S-09) and a wrong password counts on them; an account without a
// password verifies against the dummy hash and fails the same way (T-B06).
func (s *Service) EnterSudoPassword(ctx context.Context, sess Session, password secret.Secret, c Client) (*SudoGrant, error) {
	if sess.ID == 0 || sess.User.ID == "" {
		return nil, ErrUnauthorized
	}
	// D92: sudo methods follow the login methods. With password login
	// switched off a password is no sudo method (checked before the
	// password, so nothing is verified or counted).
	pol, err := s.Policy(ctx, nil)
	if err != nil {
		return nil, err
	}
	if !pol.PasswordLogin {
		return nil, ErrSudoPasswordDisabled
	}
	q := store.New(s.pool)
	cred, err := q.GetUserCredentials(ctx, sess.User.ID)
	if db.IsNoRows(err) {
		return nil, ErrUnauthorized
	}
	if err != nil {
		return nil, fmt.Errorf("auth: user: %w", err)
	}
	identKey := counterKey("identifier", cred.Username)
	ipKey := counterKey("ip", ipSubject(c.IP))
	ok, err := s.verifyPasswordAttempt(ctx, password, s.hashOrDummy(cred.PasswordHash), cred.PasswordHash != nil, identKey, ipKey, sess.User.ID)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, ErrInvalidCredentials
	}
	var g *SudoGrant
	err = db.InTx(ctx, s.pool, func(tx pgx.Tx) error {
		var err error
		if g, err = s.GrantSudo(ctx, tx, sess, SudoMethodPassword, c, cred.AuthVersion); err != nil {
			return err
		}
		return store.New(tx).ResetLoginCounter(ctx, identKey)
	})
	if errors.Is(err, errVersionRace) {
		return nil, ErrInvalidCredentials
	}
	if err != nil {
		return nil, err
	}
	return g, nil
}

// GrantSudo enters sudo mode for sess in the caller's transaction after the
// caller verified the user with method (the factor services call it for
// TOTP, recovery codes, passkeys, email codes and IdP re-authentication,
// D64). The session must still be authenticated with the user's
// auth_version (snapshot, if not zero, is the version the credential was
// verified against: another one is errVersionRace) and the user must comply
// with auth.mfa_required (D40: sudo is never given to a non-compliant
// session). The session ID is rotated without the old ticket (D62,
// keepSudo = false), then a new ticket of SudoLifetime is written and
// auth:sudo recorded.
func (s *Service) GrantSudo(ctx context.Context, tx pgx.Tx, sess Session, method string, c Client, snapshot int64) (*SudoGrant, error) {
	q := store.New(tx)
	locked, err := q.LockUserForShare(ctx, sess.User.ID)
	if db.IsNoRows(err) {
		return nil, ErrUnauthorized
	}
	if err != nil {
		return nil, fmt.Errorf("auth: lock user: %w", err)
	}
	if snapshot != 0 && snapshot != locked.AuthVersion {
		return nil, errVersionRace
	}
	now := s.clock.Now()
	sv, err := q.ValidSessionVersion(ctx, store.ValidSessionVersionParams{ID: sess.ID, UserID: sess.User.ID, Now: now})
	if db.IsNoRows(err) || (err == nil && sv != locked.AuthVersion) {
		return nil, ErrUnauthorized
	}
	if err != nil {
		return nil, err
	}
	user := sess.User
	user.RootAdmin = locked.RootAdmin
	compliant, err := s.Compliant(ctx, tx, user)
	if err != nil {
		return nil, err
	}
	if !compliant {
		return nil, ErrMfaRequired
	}
	res, err := s.rotateSession(ctx, tx, sess.User.ID, sess.ID, locked.AuthVersion, false)
	if err != nil {
		return nil, err
	}
	until := now.Add(SudoLifetime)
	if err := s.insertSudoTicket(ctx, tx, sess.User.ID, res.Session.ID, locked.AuthVersion, until); err != nil {
		return nil, err
	}
	res.Session.SudoUntil = until
	props, err := activity.AuthSudoProperties{Method: method}.Build()
	if err != nil {
		return nil, err
	}
	ev := userEvent(activity.AuthSudo, sess.User.ID, c, props)
	ev.Actor.IsAdmin = locked.RootAdmin
	if err := s.record(ctx, tx, ev); err != nil {
		return nil, err
	}
	return &SudoGrant{LoginResult: *res, SudoUntil: until}, nil
}
