package auth

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/halvo/halvo/gen/activity"
	"github.com/halvo/halvo/internal/panel/auth/store"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/panel/platform/ratelimit"
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/halvo/halvo/internal/shared/secret"
)

// Unauthenticated mail requests: POST /api/client/auth/password-reset and
// POST /api/client/auth/account-setup/resend (SPEC-0008 D16, D47, D61;
// T-B06, S-09).
//
// Every well-formed request does the same work, whether the email names an
// eligible account or not:
//
//  1. one token is generated and hashed;
//  2. one transaction charges the per-email and per-IP limits (so both
//     paths commit a write), locks the account by email, and then, inside
//     a savepoint, runs the statements of a real issue: delete the older
//     open tokens of the kind, insert the new token, enqueue the mail
//     (AuthMailer.EnqueueAuth) and, for a reset, record the event.
//
// For a known account in the right state (reset: set up; resend:
// setup-pending) with mail configured the savepoint is released. In every
// other case the same statements run against a decoy (a random user ID and
// the requested address) and the savepoint is rolled back, so nothing of it
// persists (the token's user reference is checked only at commit, 00067).
// A failure inside the savepoint is logged and rolled back like a decoy:
// the answer is the same nil (202) as for an unknown email, never a 500
// (D61); nothing was queued, and the user may ask again. Only a malformed
// email (422) and a spent limit (429) answer otherwise, both decided before
// the account is looked up.

// Flow names of FlowWork.
const (
	FlowPasswordReset = "password_reset"
	FlowSetupResend   = "setup_resend"
)

type limitClass struct {
	class string
	limit int
}

type mailRequest struct {
	flow                string
	kind                string
	ttl                 time.Duration
	template            string
	emailLimit, ipLimit limitClass
	// pending is the setup_pending state of an eligible account.
	pending bool
	// event is recorded for an eligible account; "" records nothing (the
	// anonymous resend is not recorded, D59).
	event activity.Name
	// purpose binds the request's captcha (SPEC-0009 D48, D94).
	purpose CaptchaPurpose
}

var (
	resetRequest = mailRequest{
		flow: FlowPasswordReset, kind: tokenKindReset, ttl: ResetTokenTTL, template: TemplatePasswordReset,
		emailLimit: limitClass{"auth.reset.email", ResetPerEmail}, ipLimit: limitClass{"auth.reset.ip", ResetPerIP},
		pending: false, event: activity.AccountPasswordResetRequest, purpose: PurposeReset,
	}
	resendRequest = mailRequest{
		flow: FlowSetupResend, kind: tokenKindSetup, ttl: SetupTokenTTL, template: TemplateAccountSetup,
		emailLimit: limitClass{"auth.setup_resend.email", ResendPerEmail}, ipLimit: limitClass{"auth.setup_resend.ip", ResendPerIP},
		pending: true, purpose: PurposeSetup,
	}
)

// FlowWork is the work one unauthenticated mail request did after its
// validation: the T-B06 test seam (SetFlowObserver). Equal work for a known
// and an unknown email means equal values.
type FlowWork struct {
	Flow string
	// Tokens is the number of tokens generated and hashed.
	Tokens int
	// Statements counts every statement sent on the request's transaction,
	// those of the mailer and the Recorder included, and the savepoint's
	// begin and end.
	Statements int
	// Enqueues and Records count the mailer and Recorder calls.
	Enqueues, Records int
}

// SetFlowObserver sets a function that receives the FlowWork of every
// unauthenticated mail request (tests); nil observes nothing.
func (s *Service) SetFlowObserver(fn func(FlowWork)) { s.observeFlow = fn }

// RequestPasswordReset is POST /api/client/auth/password-reset without the
// floor (the handler's): a known, set-up account with mail configured gets
// a new reset token valid 60 minutes, replacing the older ones, the
// password_reset mail and account:password.reset-request, all in one
// transaction; every other well-formed request does the same work against
// a decoy and answers the same (D16, D61). While auth.captcha is on, the
// captcha of purpose reset is verified before anything else (SPEC-0009
// D15, D48: no work, no limit charge and no outbox write without it).
func (s *Service) RequestPasswordReset(ctx context.Context, email string, captcha CaptchaSolution, c Client) error {
	return s.mailRequest(ctx, resetRequest, email, captcha, c)
}

// ResendAccountSetup is POST /api/client/auth/account-setup/resend without
// the floor: as RequestPasswordReset for a known, setup-pending account,
// with an account_setup mail and its own limits; not recorded (D47, D59);
// the captcha has the purpose setup.
func (s *Service) ResendAccountSetup(ctx context.Context, email string, captcha CaptchaSolution, c Client) error {
	return s.mailRequest(ctx, resendRequest, email, captcha, c)
}

func (s *Service) mailRequest(ctx context.Context, r mailRequest, email string, captcha CaptchaSolution, c Client) error {
	if err := s.VerifyCaptcha(ctx, r.purpose, captcha, c.IP); err != nil {
		return err
	}
	email, err := validEmail(email)
	if err != nil {
		return err
	}
	configured, err := s.mailConfigured(ctx)
	if err != nil {
		s.logger.ErrorContext(ctx, "mail state unknown; the request is answered as usual and queues nothing",
			"flow", r.flow, "error", err)
		configured = false
	}
	work := FlowWork{Flow: r.flow}
	tok, h := newOneTimeToken()
	work.Tokens++
	var limited error
	err = db.InTx(ctx, s.pool, func(raw pgx.Tx) error {
		tx := countingTx{Tx: raw, n: &work.Statements}
		if err := s.limitIn(ctx, tx, limitIn{r.emailLimit, email}, limitIn{r.ipLimit, ipSubject(c.IP)}); err != nil {
			var pe *problem.Error
			if errors.As(err, &pe) {
				limited = err
				return nil // commit the counters
			}
			return err
		}
		u, err := store.New(tx).LockUserByEmailForToken(ctx, email)
		if err != nil && !db.IsNoRows(err) {
			return fmt.Errorf("auth: lock account: %w", err)
		}
		eligible := err == nil && u.SetupPending == r.pending && configured
		userID, address := u.ID, u.Email
		if !eligible {
			userID, address = ids.New(ids.User), email
		}
		sp, err := tx.Begin(ctx)
		if err != nil {
			return err
		}
		werr := s.issueRequested(ctx, sp, r, userID, address, tok, h, c, &work)
		if werr == nil && eligible {
			return sp.Commit(ctx)
		}
		if err := sp.Rollback(ctx); err != nil {
			return errors.Join(werr, err)
		}
		if werr != nil {
			s.logger.ErrorContext(ctx, "mail request failed and was rolled back; answered as usual", "flow", r.flow, "error", werr)
		}
		return nil
	})
	if s.observeFlow != nil {
		s.observeFlow(work)
	}
	if limited != nil {
		return limited
	}
	if err != nil {
		s.logger.ErrorContext(ctx, "mail request failed; answered as usual", "flow", r.flow, "error", err)
	}
	return nil
}

// issueRequested runs the statements of one issue inside tx (a savepoint)
// for userID, a real account or a decoy.
func (s *Service) issueRequested(ctx context.Context, tx pgx.Tx, r mailRequest, userID, address string, tok secret.Secret, h []byte, c Client, w *FlowWork) error {
	q := store.New(tx)
	if _, err := q.DeleteOpenTokensOfKind(ctx, store.DeleteOpenTokensOfKindParams{UserID: userID, Kind: r.kind}); err != nil {
		return fmt.Errorf("auth: replace tokens: %w", err)
	}
	now := s.clock.Now()
	if err := q.InsertOneTimeToken(ctx, store.InsertOneTimeTokenParams{
		Kind: r.kind, UserID: userID, TokenSha256: h, CreatedAt: now, ExpiresAt: now.Add(r.ttl), MailedTo: &address,
	}); err != nil {
		return fmt.Errorf("auth: insert token: %w", err)
	}
	if s.mailer != nil {
		w.Enqueues++
		m := AuthMail{Template: r.template, RecipientUserID: userID, RecipientAddress: address, Data: map[string]any{}}
		if err := s.mailer.EnqueueAuth(ctx, tx, m, tok); err != nil {
			return fmt.Errorf("auth: queue %s mail: %w", r.template, err)
		}
	}
	if r.event != "" && s.recorder != nil {
		w.Records++
		if err := s.record(ctx, tx, anonymousEvent(r.event, userID, c, noProps())); err != nil {
			return err
		}
	}
	return nil
}

type limitIn struct {
	c       limitClass
	subject string
}

// limitIn charges the limits on tx (the request's transaction).
func (s *Service) limitIn(ctx context.Context, tx db.DBTX, keys ...limitIn) error {
	lk := make([]limitKey, len(keys))
	for i, k := range keys {
		l, err := ratelimit.New(tx, s.clock, k.c.class, k.c.limit, flowWindow)
		if err != nil {
			return err
		}
		lk[i] = limitKey{l, k.subject}
	}
	return limit(ctx, lk...)
}

// countingTx counts the statements sent on a transaction and its
// savepoints (FlowWork.Statements).
type countingTx struct {
	pgx.Tx
	n *int
}

func (c countingTx) Begin(ctx context.Context) (pgx.Tx, error) {
	*c.n++
	t, err := c.Tx.Begin(ctx)
	if err != nil {
		return nil, err
	}
	return countingTx{Tx: t, n: c.n}, nil
}

func (c countingTx) Commit(ctx context.Context) error {
	*c.n++
	return c.Tx.Commit(ctx)
}

func (c countingTx) Rollback(ctx context.Context) error {
	*c.n++
	return c.Tx.Rollback(ctx)
}

func (c countingTx) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	*c.n++
	return c.Tx.Exec(ctx, sql, args...)
}

func (c countingTx) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	*c.n++
	return c.Tx.Query(ctx, sql, args...)
}

func (c countingTx) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	*c.n++
	return c.Tx.QueryRow(ctx, sql, args...)
}

func (c countingTx) SendBatch(ctx context.Context, b *pgx.Batch) pgx.BatchResults {
	*c.n += b.Len()
	return c.Tx.SendBatch(ctx, b)
}

func (c countingTx) CopyFrom(ctx context.Context, table pgx.Identifier, columns []string, src pgx.CopyFromSource) (int64, error) {
	*c.n++
	return c.Tx.CopyFrom(ctx, table, columns, src)
}
