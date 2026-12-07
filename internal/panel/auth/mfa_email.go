package auth

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"fmt"
	"math/big"

	"github.com/jackc/pgx/v5"

	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/internal/panel/auth/store"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/shared/secret"
)

// Email MFA and email codes (SPEC-0009 D5, D53, D54, D64, D93; S-13).
//
// A code is 8 random digits, valid 10 min, single use, with at most 5
// attempts. It is stored only as HMAC-SHA256(key, user ID ‖ code), the key
// derived from the master key, and travels only as a secret.Secret into
// AuthMailer.SendEmailCode, whose implementation keeps it in
// mail.auth_payloads (envelope-encrypted, deleted after send, SPEC-0008
// D35) — never in outbox data, events, jobs, logs or errors. A code is
// bound to its purpose (mfa, sudo, setup), the requesting session (its
// public ID) and the user's auth_version; a newer code of the same purpose
// replaces it under the user row lock, and verify is DELETE … RETURNING
// (D53). At most 3 codes are sent per user and 15 min; beyond that the
// request answers the same 202 and sends nothing (D34).

// Email code purposes of auth.email_codes (EmailCodeMfa and EmailCodeSudo
// in activity.go are also the mailer's purposes).
const emailCodeSetup = "setup"

// HookEmailCodeIssued runs after a new email code row was written and
// before the mail is queued; HookEmailCodeChecked before a presented code
// is consumed (race tests, AC-24).
const (
	HookEmailCodeIssued  = "auth.email_code.issued"
	HookEmailCodeChecked = "auth.email_code.checked"
)

// Errors of email MFA.
var (
	// ErrEmailNotVerified: email MFA and the sudo email code need a
	// verified address (D5, D33, D64, D93).
	ErrEmailNotVerified = problem.New(apierrors.Conflict, "Your email address is not verified.")
	// ErrEmailMfaEnabled: email MFA is already enabled.
	ErrEmailMfaEnabled = problem.New(apierrors.Conflict, "Email codes are already enabled.")
)

// newEmailCode draws 8 uniform random digits.
func newEmailCode() secret.Secret {
	n, _ := rand.Int(rand.Reader, big.NewInt(100_000_000)) // crypto/rand.Int fails only on a broken reader
	return secret.New(fmt.Sprintf("%08d", n.Int64()))
}

// validEmailCode reports whether code is exactly 8 ASCII digits.
func validEmailCode(code secret.Secret) bool {
	c := code.RevealBytes()
	if len(c) != EmailCodeDigits {
		return false
	}
	for _, b := range c {
		if b < '0' || b > '9' {
			return false
		}
	}
	return true
}

// emailCodeMAC is the stored form of a code (D54).
func (s *Service) emailCodeMAC(userID string, code secret.Secret) ([]byte, error) {
	k, err := s.mfaKeys()
	if err != nil {
		return nil, err
	}
	m := hmac.New(sha256.New, k.codeKey)
	m.Write([]byte(userID))
	m.Write([]byte{0})
	m.Write(code.RevealBytes())
	return m.Sum(nil), nil
}

// emailCodeRequest is one code to send.
type emailCodeRequest struct {
	userID, address string
	purpose         string
	sessionPublicID string
	authVersion     int64
	ticketID        *string
}

// sendEmailCode replaces the user's open code of the purpose by a new one
// and queues its mail inside tx (the caller holds the user row FOR UPDATE
// and checked that mail is configured). Beyond EmailCodesPerWindow sends
// per EmailCodeWindow nothing is written and nothing sent.
func (s *Service) sendEmailCode(ctx context.Context, tx pgx.Tx, r emailCodeRequest) error {
	q := store.New(tx)
	now := s.clock.Now()
	spent, err := s.sendsSpent(ctx, tx, r.userID)
	if err != nil {
		return err
	}
	if spent {
		s.logger.InfoContext(ctx, "email code not sent: send limit reached", "user_id", r.userID, "purpose", r.purpose)
		return nil
	}
	code := newEmailCode()
	mac, err := s.emailCodeMAC(r.userID, code)
	if err != nil {
		return err
	}
	if _, err := q.DeleteUserEmailCodes(ctx, store.DeleteUserEmailCodesParams{UserID: r.userID, Purpose: r.purpose}); err != nil {
		return err
	}
	if err := q.InsertEmailCode(ctx, store.InsertEmailCodeParams{
		UserID: r.userID, Purpose: r.purpose, SessionPublicID: r.sessionPublicID, AuthVersion: r.authVersion,
		TicketID: r.ticketID, CodeHmac: mac, CreatedAt: now, ExpiresAt: now.Add(EmailCodeTTL),
	}); err != nil {
		return err
	}
	if err := q.InsertEmailCodeSend(ctx, store.InsertEmailCodeSendParams{UserID: r.userID, SentAt: now}); err != nil {
		return err
	}
	s.Hooks.Run(ctx, HookEmailCodeIssued)
	purpose := EmailCodeMfa
	if r.purpose == EmailCodeSudo {
		purpose = EmailCodeSudo
	}
	if err := s.mailer.SendEmailCode(ctx, tx, r.userID, r.address, purpose, code); err != nil {
		return &emailCodeEnqueueError{err: err}
	}
	return nil
}

// emailCodeEnqueueError is a failure of the code mail's enqueue (the mail
// module), as opposed to an auth, policy, configuration or limit refusal.
type emailCodeEnqueueError struct{ err error }

func (e *emailCodeEnqueueError) Error() string { return "auth: queue email code: " + e.err.Error() }
func (e *emailCodeEnqueueError) Unwrap() error { return e.err }

// sendEmailCodeOrAnswer runs sendEmailCode in a savepoint of tx: a failing
// mail enqueue is rolled back (no code, send or mail row survives), logged
// without its message and answered as if no code was due (D34: the same
// 202 as for an unverified address, SPEC-0008 D61 precedent); every other
// error is returned.
func (s *Service) sendEmailCodeOrAnswer(ctx context.Context, tx pgx.Tx, r emailCodeRequest) error {
	sp, err := tx.Begin(ctx)
	if err != nil {
		return err
	}
	err = s.sendEmailCode(ctx, sp, r)
	if enq, ok := errors.AsType[*emailCodeEnqueueError](err); ok {
		if rerr := sp.Rollback(ctx); rerr != nil {
			return errors.Join(err, rerr)
		}
		s.logger.WarnContext(ctx, "email code mail could not be queued and was rolled back; answered as usual",
			"user_id", r.userID, "purpose", r.purpose, "error_type", fmt.Sprintf("%T", enq.err))
		return nil
	}
	if err != nil {
		_ = sp.Rollback(ctx)
		return err
	}
	return sp.Commit(ctx)
}

// sendsSpent reports whether the user's send limit of the window is
// reached (the caller holds the user row FOR UPDATE).
func (s *Service) sendsSpent(ctx context.Context, tx pgx.Tx, userID string) (bool, error) {
	n, err := store.New(tx).CountEmailCodeSends(ctx, store.CountEmailCodeSendsParams{UserID: userID, Since: s.clock.Now().Add(-EmailCodeWindow)})
	return n >= EmailCodesPerWindow, err
}

// requireMail answers mail_not_configured without a configured mailer.
func (s *Service) requireMail(ctx context.Context) error {
	ok, err := s.mailConfigured(ctx)
	if err != nil {
		return err
	}
	if !ok {
		return ErrMailNotConfigured
	}
	return nil
}

// emailCheck consumes the user's open code of purpose for the session and
// auth_version; a wrong code spends one of its attempts and voids it after
// the fifth (D5).
func (s *Service) emailCheck(userID, purpose, sessionPublicID string, authVersion int64, code secret.Secret, ticketID *string) codeCheck {
	return func(ctx context.Context, tx pgx.Tx) (bool, error) {
		if !validEmailCode(code) {
			return false, nil
		}
		mac, err := s.emailCodeMAC(userID, code)
		if err != nil {
			return false, err
		}
		s.Hooks.Run(ctx, HookEmailCodeChecked)
		q := store.New(tx)
		row, err := q.ConsumeEmailCode(ctx, store.ConsumeEmailCodeParams{
			UserID: userID, Purpose: purpose, SessionPublicID: sessionPublicID, AuthVersion: authVersion, CodeHmac: mac, Now: s.clock.Now(),
		})
		switch {
		case err == nil:
			return ticketID == nil || deref(row.TicketID) == *ticketID, nil
		case !db.IsNoRows(err):
			return false, err
		}
		if _, err := q.FailEmailCode(ctx, store.FailEmailCodeParams{UserID: userID, Purpose: purpose, SessionPublicID: sessionPublicID}); err != nil && !db.IsNoRows(err) {
			return false, err
		}
		if _, err := q.DeleteSpentEmailCode(ctx, store.DeleteSpentEmailCodeParams{UserID: userID, Purpose: purpose}); err != nil {
			return false, err
		}
		return false, nil
	}
}

// RequestMfaEmailCode sends an email MFA code to the pending session's
// user (POST /api/client/auth/mfa/email/request, D5): the user must have
// email MFA (403 mfa_required), mail must be configured (409
// mail_not_configured), the attempt gate must be open (429 mfa_locked).
// The answer is the same whether or not a code was sent (D34).
func (s *Service) RequestMfaEmailCode(ctx context.Context, sess Session, c Client) error {
	if sess.ID == 0 || sess.State != StateMfaPending {
		return ErrMfaRequired
	}
	err := db.InTx(ctx, s.pool, func(tx pgx.Tx) error {
		q := store.New(tx)
		u, err := q.LockMfaUserForUpdate(ctx, sess.User.ID)
		if db.IsNoRows(err) {
			return ErrUnauthorized
		}
		if err != nil {
			return err
		}
		row, err := q.LockSessionForUpdate(ctx, store.LockSessionForUpdateParams{ID: sess.ID, UserID: u.ID, Now: s.clock.Now()})
		if db.IsNoRows(err) || (err == nil && row.AuthVersion != u.AuthVersion) {
			return ErrUnauthorized
		}
		if err != nil {
			return err
		}
		if row.State != StateMfaPending {
			return ErrMfaRequired
		}
		kinds, err := s.UserFactors(ctx, tx, u.ID)
		if err != nil {
			return err
		}
		if !containsKind(kinds, FactorEmail) {
			return ErrMfaRequired
		}
		if err := s.requireMail(ctx); err != nil {
			return err
		}
		if err := s.mfaLockedCheck(ctx, tx, u.ID, c.IP); err != nil {
			return err
		}
		if !u.EmailVerified {
			return nil // D34: the same 202, nothing sent
		}
		return s.sendEmailCodeOrAnswer(ctx, tx, emailCodeRequest{
			userID: u.ID, address: u.Email, purpose: EmailCodeMfa, sessionPublicID: row.PublicID, authVersion: u.AuthVersion,
		})
	})
	return mfaErr(err)
}

// VerifyMfaEmailCode completes the pending session with an email code
// (POST /api/client/auth/mfa/email/verify).
func (s *Service) VerifyMfaEmailCode(ctx context.Context, sess Session, code secret.Secret, c Client) (*LoginResult, error) {
	return s.mfaStep(ctx, sess, FactorEmail, SatisfiedEmail, string(FactorEmail), c,
		s.emailCheck(sess.User.ID, EmailCodeMfa, sess.PublicID, sess.AuthVersion, code, nil), nil)
}

// RequestSudoEmailCode sends a sudo email code to the authenticated
// session's user (POST /api/client/auth/sudo/email/request, D64): offered
// to every user with a verified address (409 conflict otherwise), also
// without a password or a factor.
func (s *Service) RequestSudoEmailCode(ctx context.Context, sess Session, c Client) error {
	if sess.ID == 0 || sess.State != StateAuthenticated {
		return ErrMfaRequired
	}
	err := db.InTx(ctx, s.pool, func(tx pgx.Tx) error {
		q := store.New(tx)
		u, err := q.LockMfaUserForUpdate(ctx, sess.User.ID)
		if db.IsNoRows(err) {
			return ErrUnauthorized
		}
		if err != nil {
			return err
		}
		sv, err := q.ValidSessionVersion(ctx, store.ValidSessionVersionParams{ID: sess.ID, UserID: u.ID, Now: s.clock.Now()})
		if db.IsNoRows(err) || (err == nil && sv != u.AuthVersion) {
			return ErrUnauthorized
		}
		if err != nil {
			return err
		}
		if !u.EmailVerified {
			return ErrEmailNotVerified
		}
		if err := s.requireMail(ctx); err != nil {
			return err
		}
		if err := s.mfaLockedCheck(ctx, tx, u.ID, c.IP); err != nil {
			return err
		}
		return s.sendEmailCode(ctx, tx, emailCodeRequest{
			userID: u.ID, address: u.Email, purpose: EmailCodeSudo, sessionPublicID: sess.PublicID, authVersion: u.AuthVersion,
		})
	})
	return mfaErr(err)
}

// VerifySudoEmailCode enters sudo mode with a sudo email code
// (POST /api/client/auth/sudo/email/verify, D64): the code is consumed,
// the session ID rotated, the sudo ticket written and auth:sudo recorded
// with method email.
func (s *Service) VerifySudoEmailCode(ctx context.Context, sess Session, code secret.Secret, c Client) (*SudoGrant, error) {
	return s.sudoStep(ctx, sess, FactorEmail, SudoMethodEmail, c,
		s.emailCheck(sess.User.ID, EmailCodeSudo, sess.PublicID, sess.AuthVersion, code, nil), nil)
}

// EnableEmailMfa enables email MFA for the sudo session's user
// (POST /api/client/account/mfa/email, D5): a verified address (409
// conflict) and configured mail (409 mail_not_configured) are required.
// It returns the new recovery codes when the user had none and records
// account:mfa.enable (kind email).
func (s *Service) EnableEmailMfa(ctx context.Context, sess Session, c Client) ([]secret.Secret, error) {
	var codes []secret.Secret
	err := db.InTx(ctx, s.pool, func(tx pgx.Tx) error {
		u, err := s.lockForAccountChange(ctx, tx, sess)
		if err != nil {
			return err
		}
		if !u.EmailVerified {
			return ErrEmailNotVerified
		}
		if err := s.requireMail(ctx); err != nil {
			return err
		}
		n, err := store.New(tx).InsertEmailMfa(ctx, store.InsertEmailMfaParams{UserID: u.ID, CreatedAt: s.clock.Now()})
		if err != nil {
			return err
		}
		if n != 1 {
			return ErrEmailMfaEnabled
		}
		if codes, err = s.recoveryCodesIfNone(ctx, tx, u.ID); err != nil {
			return err
		}
		return s.factorChanged(ctx, tx, u.ID, u.RootAdmin, c, FactorEmail, true)
	})
	if err != nil {
		return nil, mfaErr(err)
	}
	return codes, nil
}

// BeginSetupEmail sends the first-factor email code of an
// mfa_setup_required session (POST /api/client/auth/setup/email, D38): a
// verified address (409 conflict) and configured mail are required; the
// code hangs on a new setup ticket.
func (s *Service) BeginSetupEmail(ctx context.Context, sess Session, c Client) error {
	err := db.InTx(ctx, s.pool, func(tx pgx.Tx) error {
		u, row, err := s.lockSetupSession(ctx, tx, sess)
		if err != nil {
			return err
		}
		if !u.EmailVerified {
			return ErrEmailNotVerified
		}
		if err := s.requireMail(ctx); err != nil {
			return err
		}
		if err := s.mfaLockedCheck(ctx, tx, u.ID, c.IP); err != nil {
			return err
		}
		// Over the send limit the open setup ticket and its code stay
		// (a fourth resend must not destroy the code the user has).
		spent, err := s.sendsSpent(ctx, tx, u.ID)
		if err != nil || spent {
			return err
		}
		t, err := s.newSetupTicket(ctx, tx, u.ID, row.ID, u.AuthVersion)
		if err != nil {
			return err
		}
		return s.sendEmailCode(ctx, tx, emailCodeRequest{
			userID: u.ID, address: u.Email, purpose: emailCodeSetup, sessionPublicID: row.PublicID, authVersion: u.AuthVersion, ticketID: &t.ID,
		})
	})
	return mfaErr(err)
}

// ConfirmSetupEmail completes the first-factor email enrollment
// (POST /api/client/auth/setup/email/confirm, D38, D39): a correct code
// enables email MFA, consumes the setup ticket, issues the recovery codes
// and moves the session to authenticated.
func (s *Service) ConfirmSetupEmail(ctx context.Context, sess Session, code secret.Secret, c Client) (*SetupResult, error) {
	var out *SetupResult
	err := s.inTxKeeping(ctx, func(tx pgx.Tx) error {
		u, row, err := s.lockSetupSession(ctx, tx, sess)
		if err != nil {
			return err
		}
		ticketID, err := s.setupTicket(ctx, tx, u.ID, row.ID, u.AuthVersion)
		if err != nil {
			return err
		}
		if !u.EmailVerified {
			return ErrEmailNotVerified
		}
		g, err := s.beginAttempt(ctx, tx, u.ID, c.IP)
		if err != nil {
			return err
		}
		ok, err := s.emailCheck(u.ID, emailCodeSetup, row.PublicID, u.AuthVersion, code, &ticketID)(ctx, tx)
		if err != nil {
			return err
		}
		if !ok {
			if err := s.attemptFailed(ctx, tx, g); err != nil {
				return err
			}
			return errAttemptFailed
		}
		if err := s.attemptSucceeded(ctx, tx, g); err != nil {
			return err
		}
		n, err := store.New(tx).InsertEmailMfa(ctx, store.InsertEmailMfaParams{UserID: u.ID, CreatedAt: s.clock.Now()})
		if err != nil {
			return err
		}
		if n != 1 {
			return ErrMfaRequired
		}
		out, err = s.completeSetup(ctx, tx, sess, u, ticketID, FactorEmail, SatisfiedEmail, c)
		return err
	})
	if errors.Is(err, errAttemptFailed) {
		return nil, ErrMfaInvalid
	}
	if err != nil {
		return nil, mfaErr(err)
	}
	return out, nil
}

func containsKind(kinds []FactorKind, k FactorKind) bool {
	for _, x := range kinds {
		if x == k {
			return true
		}
	}
	return false
}
