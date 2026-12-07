package auth

import (
	"context"
	"fmt"
	"net/netip"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/halvo/halvo/gen/activity"
	"github.com/halvo/halvo/internal/shared/secret"
)

// Activity and auth mails (SPEC-0008 D5, D6, D15–D17, D35, D57).
//
// Every auth event is recorded through the activity Recorder in the
// transaction of the change it describes, so a rolled-back change leaves
// no event. Mails that carry a link token (account_setup, password_reset)
// go through AuthMailer.EnqueueAuth in the same transaction; the token is
// passed as a secret.Secret and never appears in an event, an error or a
// log line (S-13). Mails derived from events (password_changed) are the
// Recorder's mail fan-out (the catalog's mail column).

// Mail templates of the auth flows (SPEC-0008 D14) and of SPEC-0009 (D68,
// D77; the templates themselves are TASK-0086's).
const (
	TemplateAccountSetup  = "account_setup"
	TemplatePasswordReset = "password_reset"

	TemplateEmailMfaCode       = "email_mfa_code"
	TemplateRecoveryCodeUsed   = "recovery_code_used"
	TemplatePasskeySuspect     = "passkey_suspect"
	TemplateFactorAdded        = "factor_added"
	TemplateFactorRemoved      = "factor_removed"
	TemplateEmailChangeConfirm = "email_change_confirm"
	TemplateEmailChangeNotice  = "email_change_notice"
)

// Purposes of an emailed code (SPEC-0009 D5, D64).
const (
	EmailCodeMfa  = "mfa"
	EmailCodeSudo = "sudo"
)

// AuthMail is one auth mail for the mail outbox (the mail.Message of
// D57 without the link token). Data holds only allowlisted template values
// (D13); it never holds the token.
type AuthMail struct {
	Template         string
	RecipientUserID  string
	RecipientAddress string
	Data             map[string]any
}

// AuthMailer is the mail module's auth enqueue API (SPEC-0008 D35, D57:
// mail.EnqueueAuth, which encrypts the token into mail.auth_payloads and
// cancels older pending mails of the same template and user). auth never
// queries mail.* itself.
type AuthMailer interface {
	// EnqueueAuth writes the mail and its token payload inside tx.
	EnqueueAuth(ctx context.Context, tx pgx.Tx, m AuthMail, token secret.Secret) error
	// Configured reports whether an SMTP server is configured
	// (mail_not_configured, D46 (3), D47).
	Configured(ctx context.Context) (bool, error)

	// The SPEC-0009 D68 mails (D85: methods of this interface; the mail
	// module implements them in app.go, TASK-0086). Each writes inside tx;
	// a code or link token travels only as a secret.Secret into
	// mail.auth_payloads (D54), never into outbox data, events or logs.

	// SendEmailCode mails an email MFA or sudo code (purpose EmailCode*)
	// to address (email_mfa_code; the mail never contains a link, D5).
	SendEmailCode(ctx context.Context, tx pgx.Tx, userID, address, purpose string, code secret.Secret) error
	// SendRecoveryCodeUsed tells the user a recovery code was used (D3).
	SendRecoveryCodeUsed(ctx context.Context, tx pgx.Tx, userID string) error
	// SendPasskeySuspect tells the user a passkey was refused as a
	// possible clone (D6, D47).
	SendPasskeySuspect(ctx context.Context, tx pgx.Tx, userID, passkeyID string) error
	// SendFactorChanged tells the user a second factor was added or
	// removed (factor_added, factor_removed).
	SendFactorChanged(ctx context.Context, tx pgx.Tx, userID string, kind FactorKind, added bool) error
	// SendEmailChange mails the confirmation link of an email change to
	// the new address (email_change_confirm, D46).
	SendEmailChange(ctx context.Context, tx pgx.Tx, userID, newAddress string, token secret.Secret) error
	// SendEmailChangeNotice tells the old address about a requested
	// change (email_change_notice, D33).
	SendEmailChangeNotice(ctx context.Context, tx pgx.Tx, userID, oldAddress, newAddress string) error
}

// Client is the network origin of a request, stored on user-actor events
// (SPEC-0008 D1, D4).
type Client struct {
	IP        netip.Addr
	UserAgent string
}

// SetRecorder wires the activity Recorder (set once at startup). nil
// records nothing: the state before the activity module is wired.
func (s *Service) SetRecorder(r activity.Recorder) { s.recorder = r }

// SetMailer wires the auth mail queue (set once at startup). nil means mail
// is not configured: reset and resend answer as usual and queue nothing,
// new passwordless accounts get no setup mail (D46 (3)).
func (s *Service) SetMailer(m AuthMailer) { s.mailer = m }

// record appends ev inside tx through the wired Recorder.
func (s *Service) record(ctx context.Context, tx pgx.Tx, ev activity.Event, opts ...activity.RecordOption) error {
	if s.recorder == nil {
		return nil
	}
	if err := s.recorder.Record(ctx, tx, ev, opts...); err != nil {
		return fmt.Errorf("auth: record %s: %w", ev.Name, err)
	}
	return nil
}

// mailConfigured reports whether auth mails can be sent.
func (s *Service) mailConfigured(ctx context.Context) (bool, error) {
	if s.mailer == nil {
		return false, nil
	}
	ok, err := s.mailer.Configured(ctx)
	if err != nil {
		return false, fmt.Errorf("auth: mail configured: %w", err)
	}
	return ok, nil
}

// userEvent is an event of the user's own account (actor and subject the
// user).
func userEvent(name activity.Name, userID string, c Client, props map[string]any) activity.Event {
	return activity.Event{
		Name:       name,
		Actor:      activity.Actor{Kind: activity.UserActor, ID: userID},
		Subjects:   []activity.Subject{{Type: "user", ID: userID}},
		Properties: props,
		IP:         c.IP,
		UserAgent:  eventUserAgent(c.UserAgent),
	}
}

// anonymousEvent is an event caused by an unauthenticated request about a
// user (actor unknown, subject the user if known; D5).
func anonymousEvent(name activity.Name, userID string, c Client, props map[string]any) activity.Event {
	ev := activity.Event{
		Name:       name,
		Actor:      activity.Actor{Kind: activity.UserActor},
		Properties: props,
		IP:         c.IP,
		UserAgent:  eventUserAgent(c.UserAgent),
	}
	if userID != "" {
		ev.Subjects = []activity.Subject{{Type: "user", ID: userID}}
	}
	return ev
}

// noProps is the property object of an event without properties.
func noProps() map[string]any { return map[string]any{} }

// eventUserAgent is the stored form of a User-Agent: control characters
// other than HTAB and U+0000 dropped (D59), at most MaxUserAgentBytes of
// valid UTF-8 (D1).
func eventUserAgent(ua string) string {
	ua = strings.Map(func(r rune) rune {
		if (r < 0x20 && r != '\t') || r == 0x7f {
			return -1
		}
		return r
	}, ua)
	return truncate(ua, activity.MaxUserAgentBytes)
}
