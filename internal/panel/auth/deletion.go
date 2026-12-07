package auth

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/halvo/halvo/gen/activity"
	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/internal/panel/auth/store"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/shared/secret"
)

// Account deletion (SPEC-0009 D9, D26, D65, D70, D88, D92, D96; AC-11;
// S-03).
//
// DELETE /api/client/account needs sudo and, while the account can still
// log in with its password (it has one and auth.password_login is
// enabled), the password or a user-verified passkey assertion of a sudo
// challenge re-entered in the request (D26). An account without a usable
// password (none, D88, or password login switched off, D92) is authorized
// by the sudo ticket alone, which it got through a passkey, a second
// factor, an email code or its identity provider; a password in the body
// is then refused like a password sudo (D92).
//
// The deletion is a login-method removal (TASK-0083 review R1): one
// transaction takes the login-method advisory lock first (D70), then the
// servers of the user's memberships (FOR UPDATE, ascending, before the
// user row as every subuser transaction), then the user row FOR UPDATE;
// it re-validates the session and its sudo ticket, refuses the last
// usable root admin (the root guard's count without the target, 409
// last_root_admin) and an owner of servers (409 account_owns_servers),
// deletes the user's API keys, SSH keys, passkeys, identities, sessions,
// tickets and memberships, records account:delete, deletes the user row (every other
// row of the user cascades, D96) and finally revokes per membership server
// (SPEC-0005 D19) and the user (RevokeUser with auth_version + 1, so every
// data-path token, SFTP session and console of the user ends). Activity
// keeps the actor ID (append-only).

// AccountRemoval is the server side of an account deletion inside its
// transaction (authz.Subusers, wired in app.go).
type AccountRemoval interface {
	// LockMemberships locks the servers the user is a subuser of
	// (servers.servers FOR UPDATE, ascending) and returns their IDs.
	LockMemberships(ctx context.Context, tx pgx.Tx, userID string) ([]string, error)
	// Memberships returns them without locks.
	Memberships(ctx context.Context, tx pgx.Tx, userID string) ([]string, error)
	// OwnsServers reports whether the user owns a server.
	OwnsServers(ctx context.Context, tx pgx.Tx, userID string) (bool, error)
	// RemoveMemberships deletes the user's memberships on the locked
	// servers and returns the servers it removed them from.
	RemoveMemberships(ctx context.Context, tx pgx.Tx, userID string, serverIDs []string) ([]string, error)
	// RevokeServers writes the server revocation of each server (D19).
	RevokeServers(ctx context.Context, tx pgx.Tx, serverIDs []string) error
}

// SetAccountRemoval wires the server side of account deletion (set once at
// startup). Without it a deletion fails closed.
func (s *Service) SetAccountRemoval(r AccountRemoval) { s.removal = r }

// ErrAccountOwnsServers refuses deleting an account that owns servers.
var ErrAccountOwnsServers = problem.New(apierrors.AccountOwnsServers, "The account owns servers. Delete them or transfer them to another account first.")

// errMembershipsChanged: a membership was added between the server locks
// and the user row lock; the deletion starts again.
var errMembershipsChanged = errors.New("auth: memberships changed during the deletion")

// deletionAttempts bounds the restarts of errMembershipsChanged.
const deletionAttempts = 3

// DeleteAccountInput is one DELETE /api/client/account.
type DeleteAccountInput struct {
	Session Session
	// Password is the re-entered password (HasPassword), or ChallengeID
	// and Credential a passkey assertion of a sudo challenge (HasPasskey)
	// with the browser binding of its begin.
	Password    secret.Secret
	HasPassword bool
	ChallengeID string
	Credential  []byte
	HasPasskey  bool
	Browser     secret.Secret
	Client      Client
}

// DeleteAccount deletes the session user's account (see the file comment).
func (s *Service) DeleteAccount(ctx context.Context, in DeleteAccountInput) error {
	sess := in.Session
	if sess.ID == 0 || sess.User.ID == "" {
		return ErrUnauthorized
	}
	if s.revoker == nil || s.removal == nil {
		return errors.New("auth: no revoker or account removal wired; refusing a deletion without revocation")
	}
	if in.HasPassword && in.HasPasskey {
		return problem.Validation(problem.Field("/password", apierrors.ValidationFailed))
	}
	q := store.New(s.pool)
	cred, err := q.GetUserCredentials(ctx, sess.User.ID)
	if db.IsNoRows(err) {
		return ErrUnauthorized
	}
	if err != nil {
		return fmt.Errorf("auth: user: %w", err)
	}
	pol, err := s.Policy(ctx, nil)
	if err != nil {
		return err
	}
	switch {
	case in.HasPassword:
		if err := s.reenterPassword(ctx, sess, cred, pol, in.Password, in.Client); err != nil {
			return err
		}
	case in.HasPasskey:
		if err := s.reenterPasskey(ctx, sess, in.ChallengeID, in.Credential, in.Browser, in.Client); err != nil {
			return err
		}
	case cred.PasswordHash != nil && pol.PasswordLogin:
		// D26: an account that logs in with its password re-enters it (or
		// a passkey); the sudo ticket alone is not enough.
		return problem.Validation(problem.Field("/password", apierrors.ValidationFailed))
	}
	for range deletionAttempts {
		err = db.InTx(ctx, s.pool, func(tx pgx.Tx) error { return s.deleteAccount(ctx, tx, sess, in.Client) })
		if !errors.Is(err, errMembershipsChanged) {
			break
		}
	}
	var pe *problem.Error
	if errors.As(err, &pe) {
		return err
	}
	if err != nil {
		return fmt.Errorf("auth: delete account: %w", err)
	}
	s.logger.InfoContext(ctx, "account deleted; every session and credential of the user revoked", "user_id", sess.User.ID)
	return nil
}

// reenterPassword verifies the re-entered password as EnterSudoPassword
// does: refused while password login is off (D92, checked first so
// nothing is verified or counted), login's lockout counters, the dummy
// hash for an account without a password (T-B06).
func (s *Service) reenterPassword(ctx context.Context, sess Session, cred store.GetUserCredentialsRow, pol Policy, password secret.Secret, c Client) error {
	if !pol.PasswordLogin {
		return ErrSudoPasswordDisabled
	}
	q := store.New(s.pool)
	identKey := counterKey("identifier", cred.Username)
	ipKey := counterKey("ip", ipSubject(c.IP))
	ok, err := s.verifyPasswordAttempt(ctx, password, s.hashOrDummy(cred.PasswordHash), cred.PasswordHash != nil, identKey, ipKey, sess.User.ID)
	if err != nil {
		return err
	}
	if !ok {
		return ErrInvalidCredentials
	}
	return q.ResetLoginCounter(ctx, identKey)
}

// reenterPasskey verifies a user-verified passkey assertion of a sudo
// challenge of this session and browser (D9, D47): the challenge is used
// up; a failed assertion counts on the attempt gate (D4) and answers
// ErrChallengeInvalid; a suspect credential is marked and refused.
func (s *Service) reenterPasskey(ctx context.Context, sess Session, challengeID string, credential []byte, browser secret.Secret, c Client) error {
	rp, err := s.relyingParty()
	if err != nil {
		return err
	}
	row, sd, err := s.consumeChallenge(ctx, rp, challengeID, passkeySudo, browser)
	if err != nil {
		return err
	}
	if err := boundTo(row, sess); err != nil {
		return err
	}
	parsed, _ := parseAssertion(credential) // nil: a failed attempt
	check := s.assertionCheck(rp, row, sd, sess, parsed)
	err = s.inTxKeeping(ctx, func(tx pgx.Tx) error {
		if _, err := store.New(tx).LockUserForShare(ctx, sess.User.ID); err != nil {
			if db.IsNoRows(err) {
				return ErrUnauthorized
			}
			return err
		}
		gate, err := s.beginAttempt(ctx, tx, sess.User.ID, c.IP)
		if err != nil {
			return err
		}
		ok, err := check(ctx, tx)
		if err != nil {
			return err
		}
		if !ok {
			if err := s.attemptFailed(ctx, tx, gate); err != nil {
				return err
			}
			return errAttemptFailed
		}
		return s.attemptSucceeded(ctx, tx, gate)
	})
	if errors.Is(err, errAttemptFailed) {
		return ErrChallengeInvalid
	}
	if err != nil {
		return s.suspectErr(ctx, unwrapSuspect(mfaErr(err)), sess.User.ID, c)
	}
	return nil
}

// deleteAccount is the deletion transaction (lock order in the file
// comment and next to keepUsableRoot, rootguard.go).
func (s *Service) deleteAccount(ctx context.Context, tx pgx.Tx, sess Session, c Client) error {
	userID := sess.User.ID
	if err := lockLoginMethods(ctx, tx); err != nil {
		return err
	}
	locked, err := s.removal.LockMemberships(ctx, tx, userID)
	if err != nil {
		return err
	}
	q := store.New(tx)
	u, err := q.LockAccountForUpdate(ctx, userID)
	if db.IsNoRows(err) {
		return ErrUnauthorized
	}
	if err != nil {
		return err
	}
	if err := s.requireSudo(ctx, tx, sess, u.AuthVersion, s.clock.Now()); err != nil {
		return err
	}
	// Under the user row lock no membership can be added (its insert needs
	// the row FOR KEY SHARE); one added before it was granted but after the
	// server locks restarts the deletion.
	members, err := s.removal.Memberships(ctx, tx, userID)
	if err != nil {
		return err
	}
	for _, id := range members {
		if !slices.Contains(locked, id) {
			return errMembershipsChanged
		}
	}
	if u.RootAdmin {
		ok, err := s.RootGuard().usableRoot(ctx, tx, userID)
		if err != nil {
			return err
		}
		if !ok {
			return ErrLastRootAdmin
		}
	}
	owns, err := s.removal.OwnsServers(ctx, tx, userID)
	if err != nil {
		return err
	}
	if owns {
		return ErrAccountOwnsServers
	}
	if _, err := q.DeleteUserSessions(ctx, userID); err != nil {
		return err
	}
	if _, err := q.DeleteAllUserTickets(ctx, &userID); err != nil {
		return err
	}
	if _, err := q.DeleteUserIdentities(ctx, userID); err != nil {
		return err
	}
	if _, err := q.DeleteUserPasskeys(ctx, userID); err != nil {
		return err
	}
	if _, err := q.DeleteUserApiKeys(ctx, userID); err != nil {
		return err
	}
	if _, err := q.DeleteUserSshKeys(ctx, userID); err != nil {
		return err
	}
	removed, err := s.removal.RemoveMemberships(ctx, tx, userID, members)
	if err != nil {
		return err
	}
	if err := s.recordUser(ctx, tx, activity.AccountDelete, userID, u.RootAdmin, c, nil); err != nil {
		return err
	}
	if n, err := q.DeleteAccount(ctx, userID); err != nil || n != 1 {
		return errors.Join(err, errors.New("auth: account row not deleted"))
	}
	// The revocation log head last (D58).
	if err := s.removal.RevokeServers(ctx, tx, removed); err != nil {
		return err
	}
	return s.revoker.RevokeUser(ctx, tx, userID, u.AuthVersion+1)
}
