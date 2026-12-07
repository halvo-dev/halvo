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
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/halvo/halvo/gen/activity"
	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/internal/panel/auth/store"
	"github.com/halvo/halvo/internal/panel/platform/clock"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/panel/platform/ratelimit"
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/halvo/halvo/internal/shared/secret"
)

// Account setup and password reset (SPEC-0008 D15, D16, D35, D46 (3), D47;
// P-AUTH-02, T-B06, T-M01, S-03, S-09, S-13).
//
// A one-time token is 32 random bytes (base64url, 43 characters); only its
// SHA-256 is stored in auth.one_time_tokens and the token itself goes only
// into the mail payload (AuthMailer.EnqueueAuth). Lookups are by the hash,
// an equality match on a unique index of a digest, so the comparison never
// depends on the token's characters (the constant-time requirement of D16).
//
// Lock order: the unauthenticated mail requests first take their own rate
// counter rows (platform.rate_counters, keys of their own classes, email
// before IP; mailflow.go); then auth.users FOR UPDATE, then the user's
// token rows (insert,
// delete or the consumed row FOR UPDATE), then the mail outbox (the
// mailer's insert), then the revocation of SPEC-0003 (RevokeUser) and the
// activity event (inserts only). A subuser create holds the server row
// first and takes the new account's user row after it (internal/panel/doc.go
// credential order, authz/subusers.go).

// Token lifetimes, response floor and limits (SPEC-0008 § Limits).
const (
	SetupTokenTTL = 7 * 24 * time.Hour
	ResetTokenTTL = 60 * time.Minute
	// ResponseFloor is the minimum answer time of the unauthenticated
	// reset and resend requests (D16, D47; as SPEC-0005 D52).
	ResponseFloor = 300 * time.Millisecond

	ResetPerEmail       = 3
	ResetPerIP          = 10
	ResendPerEmail      = 3
	ResendPerIP         = 10
	AdminResendPerUser  = 5
	RedeemPerIP         = 30
	flowWindow          = time.Hour
	oneTimeTokenBytes   = 32
	OneTimeTokenLen     = 43
	tokenKindSetup      = "setup"
	tokenKindReset      = "reset"
	errFieldEmail       = "/email"
	errFieldNewPassword = "/password"
)

// Sources of admin:user.create (catalog values).
const (
	SourceCLI = "cli"
	SourceAPI = "api"
)

// Hook points of the token race tests.
const (
	// HookOneTimeVerified: a confirm found its token and hashed the new
	// password, before its transaction.
	HookOneTimeVerified = "auth.token.verified"
	// HookOneTimeLocked: a confirm holds the user and token rows.
	HookOneTimeLocked = "auth.token.locked"
)

var (
	// ErrTokenInvalid answers an unknown, used, expired or replaced token.
	ErrTokenInvalid = problem.New(apierrors.TokenInvalid, "The link is invalid or has expired.")
	// ErrNotSetupPending answers an admin resend for an account that has
	// a password.
	ErrNotSetupPending = problem.New(apierrors.UserNotSetupPending, "The account is already set up.")
	// ErrMailNotConfigured answers an admin resend without SMTP.
	ErrMailNotConfigured = problem.New(apierrors.MailNotConfigured, "Mail is not configured.")
	// ErrNoSuchUser answers an admin resend for an unknown user ID.
	ErrNoSuchUser = problem.New(apierrors.NotFound, "")
)

// flowLimits are the pool-bound fixed-window limiters of the admin resend
// and the token redeem; the limits of the unauthenticated mail requests are
// charged inside the request's transaction (mailflow.go). Every key names
// an email, a client IP (IPv6 per /64) or a user, never a global key
// (S-09).
type flowLimits struct {
	adminResend, redeemIP *ratelimit.Limiter
}

func newFlowLimits(pool *pgxpool.Pool, clk clock.Clock) (flowLimits, error) {
	var l flowLimits
	for _, c := range []struct {
		dst   **ratelimit.Limiter
		class string
		limit int
	}{
		{&l.adminResend, "auth.setup_resend.user", AdminResendPerUser},
		{&l.redeemIP, "auth.token_redeem.ip", RedeemPerIP},
	} {
		lim, err := ratelimit.New(pool, clk, c.class, c.limit, flowWindow)
		if err != nil {
			return flowLimits{}, err
		}
		*c.dst = lim
	}
	return l, nil
}

type limitKey struct {
	l       *ratelimit.Limiter
	subject string
}

// limit charges one hit on every key (all of them, so the counts do not
// depend on which one is spent) and answers rate_limited with the longest
// retry when any is over its limit.
func limit(ctx context.Context, keys ...limitKey) error {
	var retry time.Duration
	spent := false
	for _, k := range keys {
		ok, r, err := k.l.Allow(ctx, k.subject)
		if err != nil {
			return fmt.Errorf("auth: rate limit: %w", err)
		}
		if !ok {
			spent = true
			retry = max(retry, r)
		}
	}
	if spent {
		return problem.RateLimited(retry)
	}
	return nil
}

// SetWait replaces the response-floor wait (tests record it instead of
// sleeping); nil uses a timer.
func (s *Service) SetWait(fn func(ctx context.Context, d time.Duration) error) { s.wait = fn }

// Now is the service clock (the start of a response floor).
func (s *Service) Now() time.Time { return s.clock.Now() }

// WaitFloor blocks until ResponseFloor has passed since start on the
// service clock (D16, D47).
func (s *Service) WaitFloor(ctx context.Context, start time.Time) error {
	rest := ResponseFloor - s.clock.Now().Sub(start)
	if rest <= 0 {
		return nil
	}
	if s.wait != nil {
		return s.wait(ctx, rest)
	}
	t := time.NewTimer(rest)
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// newOneTimeToken returns a fresh token and its SHA-256.
func newOneTimeToken() (secret.Secret, []byte) {
	var b [oneTimeTokenBytes]byte
	_, _ = rand.Read(b[:]) // crypto/rand.Read never returns an error
	t := secret.New(base64.RawURLEncoding.EncodeToString(b[:]))
	h := sha256.Sum256(t.RevealBytes())
	return t, h[:]
}

// hashOneTime returns the SHA-256 of a well-formed one-time token.
func hashOneTime(t secret.Secret) ([]byte, bool) {
	if t.Len() != OneTimeTokenLen {
		return nil, false
	}
	if _, err := base64.RawURLEncoding.Strict().DecodeString(t.Reveal()); err != nil {
		return nil, false
	}
	h := sha256.Sum256(t.RevealBytes())
	return h[:], true
}

// issueToken replaces the user's open tokens of kind with a new one, mailed
// to address (SPEC-0009 D95: its redeem verifies only that address). The
// caller holds the user row FOR UPDATE.
func (s *Service) issueToken(ctx context.Context, tx pgx.Tx, kind, userID, address string, ttl time.Duration) (secret.Secret, error) {
	q := store.New(tx)
	if _, err := q.DeleteOpenTokensOfKind(ctx, store.DeleteOpenTokensOfKindParams{UserID: userID, Kind: kind}); err != nil {
		return secret.Secret{}, fmt.Errorf("auth: replace tokens: %w", err)
	}
	tok, h := newOneTimeToken()
	now := s.clock.Now()
	if err := q.InsertOneTimeToken(ctx, store.InsertOneTimeTokenParams{
		Kind: kind, UserID: userID, TokenSha256: h, CreatedAt: now, ExpiresAt: now.Add(ttl), MailedTo: &address,
	}); err != nil {
		return secret.Secret{}, fmt.Errorf("auth: insert token: %w", err)
	}
	return tok, nil
}

// issueSetup locks a setup-pending account, replaces its setup token and
// queues the account_setup mail with the new token (D15, D35). The mailer
// must be wired.
func (s *Service) issueSetup(ctx context.Context, tx pgx.Tx, userID string, data map[string]any) error {
	u, err := store.New(tx).LockUserForToken(ctx, userID)
	if db.IsNoRows(err) {
		return ErrNoSuchUser
	}
	if err != nil {
		return fmt.Errorf("auth: lock user: %w", err)
	}
	if !u.SetupPending {
		return ErrNotSetupPending
	}
	tok, err := s.issueToken(ctx, tx, tokenKindSetup, userID, u.Email, SetupTokenTTL)
	if err != nil {
		return err
	}
	if data == nil {
		data = map[string]any{}
	}
	m := AuthMail{Template: TemplateAccountSetup, RecipientUserID: userID, RecipientAddress: u.Email, Data: data}
	if err := s.mailer.EnqueueAuth(ctx, tx, m, tok); err != nil {
		return fmt.Errorf("auth: queue account setup mail: %w", err)
	}
	return nil
}

// IssueAccountSetup queues the account_setup mail of a passwordless
// account created inside tx (subuser add for an unknown email, D17, D57):
// a new setup token, valid 7 days, replacing any older one. data is the
// allowlisted template data (D13; never a token). Without a wired mailer
// nothing is queued; the account stays setup_pending and can be resent
// later (D46 (3)).
func (s *Service) IssueAccountSetup(ctx context.Context, tx pgx.Tx, userID string, data map[string]any) error {
	if s.mailer == nil {
		return nil
	}
	return s.issueSetup(ctx, tx, userID, data)
}

// PasswordlessUser is one passwordless account of the tx-based create path.
type PasswordlessUser struct {
	Username  string
	Email     string
	RootAdmin bool
	// Source is admin:user.create's source (SourceCLI, SourceAPI).
	Source string
	// Actor is who creates it (the system actor for the CLI).
	Actor activity.Actor
}

// CreateUserPasswordless creates a setup_pending account without a password
// inside the caller's transaction, queues its account_setup mail (when a
// mailer is wired) and records admin:user.create with setup_pending true
// (SPEC-0008 D15, AC-08, AC-09; `halvo user create --no-password` is wired
// on top of it by TASK-0072). A taken username or email fails and aborts
// tx; the caller rolls back.
func (s *Service) CreateUserPasswordless(ctx context.Context, tx pgx.Tx, in PasswordlessUser) (User, error) {
	username := NormalizeIdentifier(in.Username)
	email := NormalizeIdentifier(in.Email)
	if err := ValidateUsername(username); err != nil {
		return User{}, err
	}
	if err := ValidateEmail(email); err != nil || len(email) < 3 {
		return User{}, errors.New("auth: invalid email address")
	}
	if in.Source != SourceCLI && in.Source != SourceAPI {
		return User{}, errors.New("auth: unknown account source")
	}
	u := User{ID: ids.New(ids.User), Username: username, Email: email, RootAdmin: in.RootAdmin}
	err := store.New(tx).InsertPasswordlessAccount(ctx, store.InsertPasswordlessAccountParams{
		ID: u.ID, Username: username, Email: email, RootAdmin: in.RootAdmin, CreatedAt: s.clock.Now(),
	})
	if db.IsUniqueViolation(err) {
		return User{}, errors.New("auth: the username or email is already taken")
	}
	if err != nil {
		return User{}, fmt.Errorf("auth: create passwordless user: %w", err)
	}
	if err := s.IssueAccountSetup(ctx, tx, u.ID, nil); err != nil {
		return User{}, err
	}
	if err := s.recordUserCreate(ctx, tx, u.ID, in.Source, in.Actor, true); err != nil {
		return User{}, err
	}
	return u, nil
}

// recordUserCreate records admin:user.create.
func (s *Service) recordUserCreate(ctx context.Context, tx pgx.Tx, userID, source string, actor activity.Actor, pending bool) error {
	props, err := activity.AdminUserCreateProperties{Source: source, SetupPending: pending}.Build()
	if err != nil {
		return err
	}
	return s.record(ctx, tx, activity.Event{
		Name: activity.AdminUserCreate, Actor: actor,
		Subjects: []activity.Subject{{Type: "user", ID: userID}}, Properties: props,
	})
}

// recordLoginFailed records auth:login.failed in its own transaction (the
// failed attempt changes nothing else).
func (s *Service) recordLoginFailed(ctx context.Context, userID string, c Client) error {
	if s.recorder == nil {
		return nil
	}
	props, err := activity.AuthLoginFailedProperties{Reason: "invalid_credentials"}.Build()
	if err != nil {
		return err
	}
	return db.InTx(ctx, s.pool, func(tx pgx.Tx) error {
		return s.record(ctx, tx, anonymousEvent(activity.AuthLoginFailed, userID, c, props))
	})
}

// validEmail normalizes an email of a reset or resend request; an invalid
// one is 422 at /email.
func validEmail(email string) (string, error) {
	email = NormalizeIdentifier(email)
	if ValidateEmail(email) != nil || len(email) < 3 {
		return "", problem.Validation(problem.Field(errFieldEmail, apierrors.ValidationFailed))
	}
	return email, nil
}

// AdminResendAccountSetup is POST /api/application/users/{user_id}/
// account-setup/resend after the admin.users.setup check (D47): 404 for an
// unknown user, user_not_setup_pending, mail_not_configured, then 5 per
// user per hour; a new account_setup mail replaces the older token and
// admin:user.setup-resend is recorded in the same transaction.
func (s *Service) AdminResendAccountSetup(ctx context.Context, actor activity.Actor, userID string, c Client) error {
	if !ids.Valid(ids.User, userID) {
		return ErrNoSuchUser
	}
	u, err := store.New(s.pool).GetUserForSetup(ctx, userID)
	if db.IsNoRows(err) {
		return ErrNoSuchUser
	}
	if err != nil {
		return fmt.Errorf("auth: look up user: %w", err)
	}
	if !u.SetupPending {
		return ErrNotSetupPending
	}
	configured, err := s.mailConfigured(ctx)
	if err != nil {
		return err
	}
	if !configured {
		return ErrMailNotConfigured
	}
	if err := limit(ctx, limitKey{s.limits.adminResend, userID}); err != nil {
		return err
	}
	err = db.InTx(ctx, s.pool, func(tx pgx.Tx) error {
		if err := s.issueSetup(ctx, tx, userID, nil); err != nil {
			return err
		}
		ev := activity.Event{
			Name: activity.AdminUserSetupResend, Actor: actor,
			Subjects: []activity.Subject{{Type: "user", ID: userID}}, Properties: noProps(),
			IP: c.IP, UserAgent: eventUserAgent(c.UserAgent),
		}
		return s.record(ctx, tx, ev)
	})
	var pe *problem.Error
	if errors.As(err, &pe) {
		return err
	}
	if err != nil {
		return fmt.Errorf("auth: resend account setup: %w", err)
	}
	return nil
}

// ConfirmPasswordReset is POST /api/client/auth/password-reset/confirm: it
// consumes a reset token, sets the password with auth_version + 1, ends
// every session, invalidates every open token, revokes (SPEC-0003 password
// change path, S-03) and records account:password.reset, whose mail
// fan-out queues password_changed (D16).
func (s *Service) ConfirmPasswordReset(ctx context.Context, token, password secret.Secret, c Client) error {
	return s.redeem(ctx, tokenKindReset, token, password, c, activity.AccountPasswordReset)
}

// SetupAccount is POST /api/client/auth/account-setup: as
// ConfirmPasswordReset with a setup token of a setup-pending account; it
// clears setup_pending and records account:setup (D15).
func (s *Service) SetupAccount(ctx context.Context, token, password secret.Secret, c Client) error {
	return s.redeem(ctx, tokenKindSetup, token, password, c, activity.AccountSetup)
}

// redeem consumes a one-time token of kind and sets password. Every
// refusal of the token itself is ErrTokenInvalid; the redeem limit is
// charged after the token was found open (D61).
func (s *Service) redeem(ctx context.Context, kind string, token, password secret.Secret, c Client, event activity.Name) error {
	if s.revoker == nil {
		return errors.New("auth: no revoker wired; refusing to set a password without revocation")
	}
	h, ok := hashOneTime(token)
	if !ok {
		return ErrTokenInvalid
	}
	if err := ValidatePassword(password); err != nil {
		return problem.Validation(problem.Field(errFieldNewPassword, apierrors.ValidationFailed))
	}
	pre, err := store.New(s.pool).FindOpenToken(ctx, store.FindOpenTokenParams{TokenSha256: h, Kind: kind, Now: s.clock.Now()})
	if db.IsNoRows(err) {
		return ErrTokenInvalid
	}
	if err != nil {
		return fmt.Errorf("auth: find token: %w", err)
	}
	// SPEC-0008 D61: the per-IP limit is charged only for an open token,
	// so it bounds the Argon2id work below and garbage tokens never spend
	// a shared address's budget.
	if err := limit(ctx, limitKey{s.limits.redeemIP, ipSubject(c.IP)}); err != nil {
		return err
	}
	hash, err := s.hashPassword(ctx, password)
	if err != nil {
		return err
	}
	s.Hooks.Run(ctx, HookOneTimeVerified)
	var next int64
	err = db.InTx(ctx, s.pool, func(tx pgx.Tx) error {
		q := store.New(tx)
		u, err := q.LockUserForToken(ctx, pre.UserID)
		if db.IsNoRows(err) {
			return ErrTokenInvalid
		}
		if err != nil {
			return err
		}
		t, err := q.LockOneTimeToken(ctx, pre.ID)
		if db.IsNoRows(err) {
			return ErrTokenInvalid
		}
		if err != nil {
			return err
		}
		now := s.clock.Now()
		if t.UsedAt != nil || !t.ExpiresAt.After(now) || t.UserID != pre.UserID || t.Kind != kind ||
			(kind == tokenKindSetup && !u.SetupPending) {
			return ErrTokenInvalid
		}
		s.Hooks.Run(ctx, HookOneTimeLocked)
		next, err = q.SetPassword(ctx, store.SetPasswordParams{PasswordHash: &hash, Now: &now, ID: pre.UserID, AuthVersion: u.AuthVersion})
		if err != nil {
			return err
		}
		if n, err := q.ConsumeOneTimeToken(ctx, store.ConsumeOneTimeTokenParams{Now: &now, ID: pre.ID}); err != nil || n != 1 {
			return errors.Join(err, errors.New("auth: token not consumed"))
		}
		// SPEC-0009 D93, D95: the mailed link proved the mailbox it was
		// mailed to, and only that one (a changed address stays as it is).
		if t.MailedTo != nil {
			if _, err := q.MarkEmailVerified(ctx, store.MarkEmailVerifiedParams{ID: pre.UserID, MailedTo: *t.MailedTo}); err != nil {
				return err
			}
		}
		if _, err := q.DeleteOpenTokens(ctx, pre.UserID); err != nil {
			return err
		}
		if _, err := q.DeleteUserSessions(ctx, pre.UserID); err != nil {
			return err
		}
		if err := s.revoker.RevokeUser(ctx, tx, pre.UserID, next); err != nil {
			return err
		}
		return s.record(ctx, tx, userEvent(event, pre.UserID, c, noProps()))
	})
	if errors.Is(err, ErrTokenInvalid) {
		return ErrTokenInvalid
	}
	if err != nil {
		return fmt.Errorf("auth: redeem token: %w", err)
	}
	s.logger.InfoContext(ctx, "password set through a one-time link; every session and credential of the user revoked",
		"user_id", pre.UserID, "kind", kind, "auth_version", next)
	return nil
}
