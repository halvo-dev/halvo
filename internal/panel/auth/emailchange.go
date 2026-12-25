package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/halvo/halvo/gen/activity"
	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/internal/panel/auth/store"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/halvo/halvo/internal/shared/secret"
)

// Email change (SPEC-0009 D9, D33, D46, D63, D80, D93, D95; AC-25; S-03,
// S-09, S-13).
//
// The request (sudo) writes an email_change ticket bound to the user, the
// target address and the user's auth_version; the link token
// (<public URL>/account/email/confirm#token=<token>, D80) travels only
// through AuthMailer.SendEmailChange into mail.auth_payloads and the
// ticket stores its SHA-256. A newer request replaces the older open
// ticket; a request for an address another account uses answers the same
// and leaves no ticket and no mail to it (D98). The confirmation (the mail link, with or without a session)
// locks the user row FOR UPDATE, then consumes the ticket (DELETE …
// RETURNING, so of two parallel confirms one wins), requires the ticket's
// auth_version to be the user's (an old link after a password change is
// refused) and the address to be unused (else the same ErrTokenInvalid,
// D98), sets it with email_verified =
// true (the link proved exactly that mailbox, D95), bumps auth_version,
// deletes every session, open ticket, one-time token and email code of the
// user and writes RevokeUser, all in one transaction.

// Email change limits (SPEC-0009 § Limits).
const (
	EmailChangesPerWindow = 3
	EmailChangeWindow     = 24 * time.Hour
	EmailChangeTicketTTL  = 24 * time.Hour
)

// ErrEmailTaken refuses an address another account has (409 conflict;
// the admin email set, D33). The account's own email change never answers
// it (D98).
var ErrEmailTaken = problem.New(apierrors.Conflict, "The email address is already in use.")

// FlowEmailChange is the FlowWork flow of RequestEmailChange (D98).
const FlowEmailChange = "email_change"

// RequestEmailChange is POST /api/client/account/email in sudo mode: the
// new address (trimmed, lowercased; 422 at /email when invalid or the
// current one), mail configured (409 mail_not_configured), then one
// transaction with the user row FOR UPDATE, the session and its sudo
// ticket re-validated, at most EmailChangesPerWindow requests per
// EmailChangeWindow (429 email_change_limited), then the deletion of the
// older open ticket; inside a savepoint, the new ticket and the confirmation
// mail to the new address; then the notice to the old one and
// account:email.change-request.
//
// D98 (G1 walk-through T-B06): the answer is the same 202 whether or not
// another account uses the new address, and so is the work: for a taken
// address the savepoint runs the same statements and is rolled back, so no
// ticket and no mail to that address persist, while the older ticket's
// deletion, the charged request, the notice to the current address and the
// event commit as usual.
// ConfirmEmailChange enforces uniqueness again.
func (s *Service) RequestEmailChange(ctx context.Context, sess Session, email string, c Client) error {
	if sess.ID == 0 || sess.User.ID == "" {
		return ErrUnauthorized
	}
	email = NormalizeIdentifier(email)
	if ValidateEmail(email) != nil || len(email) < 3 {
		return problem.Validation(problem.Field(errFieldEmail, apierrors.ValidationFailed))
	}
	configured, err := s.mailConfigured(ctx)
	if err != nil {
		return err
	}
	work := FlowWork{Flow: FlowEmailChange}
	tok, h := newTicketToken()
	work.Tokens++
	err = db.InTx(ctx, s.pool, func(raw pgx.Tx) error {
		tx := countingTx{Tx: raw, n: &work.Statements}
		q := store.New(tx)
		u, err := q.LockAccountForUpdate(ctx, sess.User.ID)
		if db.IsNoRows(err) {
			return ErrUnauthorized
		}
		if err != nil {
			return err
		}
		now := s.clock.Now()
		if u.IsManagedExternally {
			if err := s.requireSession(ctx, tx, sess, u.AuthVersion, now); err != nil {
				return err
			}
			return errManagedAccount
		}
		if !configured {
			return ErrMailNotConfigured
		}
		if err := s.requireSudo(ctx, tx, sess, u.AuthVersion, now); err != nil {
			return err
		}
		if email == u.Email {
			return problem.Validation(problem.Field(errFieldEmail, apierrors.ValidationFailed))
		}
		if err := s.spendChange(ctx, tx, u.ID, changeEmailRequest, EmailChangesPerWindow, EmailChangeWindow, apierrors.EmailChangeLimited, now,
			"Too many email change requests. Please try again later."); err != nil {
			return err
		}
		taken, err := q.EmailTaken(ctx, store.EmailTakenParams{Email: email, ID: u.ID})
		if err != nil {
			return err
		}
		// T-B06: invalidate the older link even when the new target is taken.
		// Its validity must not reveal whether the savepoint was rolled back.
		if _, err := q.DeleteUserTickets(ctx, store.DeleteUserTicketsParams{UserID: &u.ID, Purpose: PurposeEmailChange}); err != nil {
			return err
		}
		sp, err := tx.Begin(ctx)
		if err != nil {
			return err
		}
		if err := s.issueEmailChange(ctx, sp, u.ID, u.AuthVersion, email, tok, h, now, &work); err != nil {
			return errors.Join(err, sp.Rollback(ctx))
		}
		if taken {
			// D98: nothing for the taken address persists.
			err = sp.Rollback(ctx)
		} else {
			err = sp.Commit(ctx)
		}
		if err != nil {
			return err
		}
		old := u.Email
		if err := s.noticeMail(ctx, tx, "email_change_notice", u.ID, func(ctx context.Context, tx pgx.Tx) error {
			work.Enqueues++
			return s.mailer.SendEmailChangeNotice(ctx, tx, u.ID, old, email)
		}); err != nil {
			return err
		}
		work.Records++
		return s.recordUser(ctx, tx, activity.AccountEmailChangeRequest, u.ID, u.RootAdmin, c, nil)
	})
	if s.observeFlow != nil {
		s.observeFlow(work)
	}
	var pe *problem.Error
	if errors.As(err, &pe) {
		return err
	}
	if err != nil {
		return fmt.Errorf("auth: request email change: %w", err)
	}
	return nil
}

// issueEmailChange runs the statements of one email change issue inside tx
// (a savepoint): insert the new ticket and queue the confirmation mail to
// email. The caller deletes older tickets before entering the savepoint.
func (s *Service) issueEmailChange(ctx context.Context, tx pgx.Tx, userID string, authVersion int64, email string, tok secret.Secret, h []byte, now time.Time, w *FlowWork) error {
	q := store.New(tx)
	if err := q.InsertEmailChangeTicket(ctx, store.InsertEmailChangeTicketParams{
		ID: ids.New(ids.Ticket), UserID: &userID, AuthVersion: &authVersion, TokenSha256: h, TargetEmail: &email,
		CreatedAt: now, ExpiresAt: now.Add(EmailChangeTicketTTL),
	}); err != nil {
		return fmt.Errorf("auth: email change ticket: %w", err)
	}
	w.Enqueues++
	if err := s.mailer.SendEmailChange(ctx, tx, userID, email, tok); err != nil {
		return fmt.Errorf("auth: queue email change mail: %w", err)
	}
	return nil
}

// ConfirmEmailChange is POST /api/client/account/email/confirm (the mail
// link; D46, D63, D80): a token that is not an open email_change ticket is
// ErrTokenInvalid without charging the limit; then the per-IP redeem limit
// (RedeemPerIP per hour, as SPEC-0008 D61); then one transaction as the
// file comment describes. It creates no session and changes none; it
// deletes every session of the user, the presenting one included.
func (s *Service) ConfirmEmailChange(ctx context.Context, token secret.Secret, c Client) error {
	if s.revoker == nil {
		return errors.New("auth: no revoker wired; refusing an email change without revocation")
	}
	h, ok := hashTicket(token)
	if !ok {
		return ErrTokenInvalid
	}
	pre, err := store.New(s.pool).FindOpenEmailChange(ctx, store.FindOpenEmailChangeParams{TokenSha256: h, Now: s.clock.Now()})
	if db.IsNoRows(err) || (err == nil && pre == nil) {
		return ErrTokenInvalid
	}
	if err != nil {
		return fmt.Errorf("auth: find email change: %w", err)
	}
	if err := limit(ctx, limitKey{s.emailConfirmIP, ipSubject(c.IP)}); err != nil {
		return err
	}
	userID := *pre
	var next int64
	err = db.InTx(ctx, s.pool, func(tx pgx.Tx) error {
		q := store.New(tx)
		u, err := q.LockAccountForUpdate(ctx, userID)
		if db.IsNoRows(err) {
			return ErrTokenInvalid
		}
		if err != nil {
			return err
		}
		if u.IsManagedExternally {
			return ErrTokenInvalid
		}
		t, err := q.ConsumeEmailChange(ctx, h)
		if db.IsNoRows(err) {
			return ErrTokenInvalid
		}
		if err != nil {
			return err
		}
		s.Hooks.Run(ctx, HookEmailChangeLocked)
		if t.Purpose != PurposeEmailChange || deref(t.UserID) != u.ID || derefInt(t.AuthVersion) != u.AuthVersion ||
			t.TargetEmail == nil || !t.ExpiresAt.After(s.clock.Now()) {
			return ErrTokenInvalid
		}
		taken, err := q.EmailTaken(ctx, store.EmailTakenParams{Email: *t.TargetEmail, ID: u.ID})
		if err != nil {
			return err
		}
		// D98: an address taken meanwhile ends like any dead link, so the
		// confirmation leaks nothing either.
		if taken {
			return ErrTokenInvalid
		}
		next, err = q.ApplyEmailChange(ctx, store.ApplyEmailChangeParams{Email: *t.TargetEmail, ID: u.ID, AuthVersion: u.AuthVersion})
		if db.IsUniqueViolation(err) {
			return ErrTokenInvalid
		}
		if err != nil {
			return err
		}
		if _, err := q.DeleteUserSessions(ctx, u.ID); err != nil {
			return err
		}
		if _, err := q.DeleteAllUserTickets(ctx, &u.ID); err != nil {
			return err
		}
		if _, err := q.DeleteOpenTokens(ctx, u.ID); err != nil {
			return err
		}
		if _, err := q.DeleteAllEmailCodes(ctx, u.ID); err != nil {
			return err
		}
		if err := s.revoker.RevokeUser(ctx, tx, u.ID, next); err != nil {
			return err
		}
		return s.recordUser(ctx, tx, activity.AccountEmailChange, u.ID, u.RootAdmin, c, nil)
	})
	switch {
	case errors.Is(err, ErrTokenInvalid):
		return err
	case err != nil:
		return fmt.Errorf("auth: confirm email change: %w", err)
	}
	s.logger.InfoContext(ctx, "email address changed through the mailed link; every session and credential of the user revoked",
		"user_id", userID, "auth_version", next)
	return nil
}

// HookEmailChangeLocked: a confirmation holds the user row and consumed its
// ticket (the parallel-confirm test).
const HookEmailChangeLocked = "auth.email_change.locked"

// newTicketToken returns a fresh ticket token and its SHA-256.
func newTicketToken() (secret.Secret, []byte) {
	var raw [ticketBytes]byte
	_, _ = rand.Read(raw[:]) // crypto/rand.Read never returns an error
	tok := secret.New(base64.RawURLEncoding.EncodeToString(raw[:]))
	sum := sha256.Sum256(tok.RevealBytes())
	return tok, sum[:]
}
