package auth_test

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"net/http"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/halvo/halvo/gen/activity"
	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/internal/panel/auth"
	"github.com/halvo/halvo/internal/panel/auth/authfake"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/shared/secret"
)

const (
	resetPhrase = "a fresh passphrase after the reset"
	setupPhrase = "the first passphrase of a new account"
)

var testClient = auth.Client{IP: netip.MustParseAddr("192.0.2.10"), UserAgent: "halvo-test/1"}

func clientAt(ip string) auth.Client {
	return auth.Client{IP: netip.MustParseAddr(ip), UserAgent: "halvo-test/1"}
}

func flowPanel(t *testing.T) (*paneltest.Panel, *authfake.Recorder, *authfake.Mailer) {
	t.Helper()
	p := paneltest.New(t, paneltest.Options{})
	rec, m := authfake.Install(p)
	return p, rec, m
}

func problemCode(err error) apierrors.Code {
	var pe *problem.Error
	if errors.As(err, &pe) {
		return pe.Code
	}
	return ""
}

// sudoCookie enters sudo mode with the password (SPEC-0009 D9) and returns
// the session's rotated cookie (D62).
func sudoCookie(t *testing.T, p *paneltest.Panel, cookie, password string) string {
	t.Helper()
	res := p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/client/auth/sudo", Cookie: cookie,
		Body: map[string]string{"method": "password", "password": password}})
	if res.Status != http.StatusOK {
		t.Fatalf("sudo: %d %s", res.Status, res.Body)
	}
	return sessionCookieOf(t, res)
}

func loginStatus(p *paneltest.Panel, identifier, password string) int {
	return p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/client/auth/login",
		Body: map[string]string{"identifier": identifier, "password": password}}).Status
}

type userState struct {
	authVersion int64
	pending     bool
	sessions    int
	revocations int
	openTokens  int
}

func stateOf(t *testing.T, p *paneltest.Panel, userID string) userState {
	t.Helper()
	var s userState
	if err := p.Pool.QueryRow(context.Background(), `SELECT u.auth_version, u.setup_pending,
		(SELECT count(*) FROM auth.sessions WHERE user_id = u.id),
		(SELECT count(*) FROM authz.revocation_log WHERE user_id = u.id AND kind = 'user'),
		(SELECT count(*) FROM auth.one_time_tokens WHERE user_id = u.id AND used_at IS NULL)
		FROM auth.users u WHERE u.id = $1`, userID).Scan(&s.authVersion, &s.pending, &s.sessions, &s.revocations, &s.openTokens); err != nil {
		t.Fatal(err)
	}
	return s
}

func passwordless(t *testing.T, p *paneltest.Panel, username string) auth.User {
	t.Helper()
	var u auth.User
	if err := inTx(t, p, func(tx pgx.Tx) error {
		var err error
		u, err = p.App.Auth.CreateUserPasswordless(context.Background(), tx, auth.PasswordlessUser{
			Username: username, Email: username + "@example.test", Source: auth.SourceCLI,
			Actor: activity.Actor{Kind: activity.SystemActor},
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return u
}

// SPEC-0008 AC-07 (D16, D35, S-03): a reset for a known account queues
// password_reset with a token (only its SHA-256 stored) and records the
// request; the confirm sets the password with auth_version + 1, ends every
// session, revokes, invalidates every open token and records
// account:password.reset with its mail fan-out (password_changed); the
// token is single-use.
// AC: SPEC-0008 AC-07
func TestPasswordReset(t *testing.T) {
	p, rec, m := flowPanel(t)
	ctx := context.Background()
	u := p.CreateUser("alice", false)
	cookie := p.Login(u)
	before := stateOf(t, p, u.ID)

	if err := p.App.Auth.RequestPasswordReset(ctx, "  ALICE@example.test ", auth.CaptchaSolution{}, testClient); err != nil {
		t.Fatal(err)
	}
	mail := m.Last(t, auth.TemplatePasswordReset, u.ID)
	if mail.Address != u.Email || mail.Token.Len() != auth.OneTimeTokenLen {
		t.Fatalf("reset mail %+v", mail)
	}
	var stored []byte
	var expires, created time.Time
	if err := p.Pool.QueryRow(ctx, `SELECT token_sha256, created_at, expires_at FROM auth.one_time_tokens WHERE user_id = $1 AND kind = 'reset'`,
		u.ID).Scan(&stored, &created, &expires); err != nil {
		t.Fatal(err)
	}
	if sum := sha256.Sum256(mail.Token.RevealBytes()); string(sum[:]) != string(stored) || expires.Sub(created) != auth.ResetTokenTTL {
		t.Fatalf("stored token %x (want SHA-256), lifetime %s", stored, expires.Sub(created))
	}
	req := rec.Events(t, activity.AccountPasswordResetRequest)
	if len(req) != 1 || req[0].Subject("user") != u.ID || req[0].Actor.ID != nil || req[0].IP == nil || *req[0].IP != "192.0.2.10" {
		t.Fatalf("reset-request events %+v", req)
	}

	if err := p.App.Auth.ConfirmPasswordReset(ctx, mail.Token, secret.New(resetPhrase), testClient); err != nil {
		t.Fatal(err)
	}
	after := stateOf(t, p, u.ID)
	if after.authVersion != before.authVersion+1 || after.sessions != 0 || after.revocations != before.revocations+1 || after.openTokens != 0 {
		t.Fatalf("after confirm %+v (before %+v)", after, before)
	}
	if st := p.Do(paneltest.Request{Method: http.MethodGet, Path: "/api/client/auth/session", Cookie: cookie}).Status; st != http.StatusUnauthorized {
		t.Fatalf("old session after reset: %d", st)
	}
	if loginStatus(p, u.Username, u.Password) != http.StatusUnauthorized || loginStatus(p, u.Username, resetPhrase) != http.StatusOK {
		t.Fatal("the old password still works or the new one does not")
	}
	done := rec.Events(t, activity.AccountPasswordReset)
	if len(done) != 1 || done[0].Actor.ID == nil || *done[0].Actor.ID != u.ID || done[0].MailSuppressed {
		t.Fatalf("reset events %+v", done)
	}
	if d, _ := activity.Describe(activity.AccountPasswordReset); d.Mail != "password_changed" {
		t.Fatalf("account:password.reset mail %q: password_changed is not queued by the fan-out", d.Mail)
	}

	// Single use.
	if err := p.App.Auth.ConfirmPasswordReset(ctx, mail.Token, secret.New(resetPhrase+" again"), testClient); !errors.Is(err, auth.ErrTokenInvalid) {
		t.Fatalf("reuse: %v", err)
	}
	// A weak password is 422 and consumes nothing; a malformed token is
	// token_invalid.
	if err := p.App.Auth.RequestPasswordReset(ctx, u.Email, auth.CaptchaSolution{}, testClient); err != nil {
		t.Fatal(err)
	}
	next := m.Last(t, auth.TemplatePasswordReset, u.ID)
	if err := p.App.Auth.ConfirmPasswordReset(ctx, next.Token, secret.New("short"), testClient); problemCode(err) != apierrors.ValidationFailed {
		t.Fatalf("weak password: %v", err)
	}
	for _, bad := range []string{"", "x", strings.Repeat("A", auth.OneTimeTokenLen+1), next.Token.Reveal()[:42] + "=", next.Token.Reveal()[:42] + "\x00"} {
		if err := p.App.Auth.ConfirmPasswordReset(ctx, secret.New(bad), secret.New(resetPhrase), testClient); !errors.Is(err, auth.ErrTokenInvalid) {
			t.Fatalf("malformed token %q: %v", bad, err)
		}
	}
	if err := p.App.Auth.ConfirmPasswordReset(ctx, next.Token, secret.New(resetPhrase+" two"), testClient); err != nil {
		t.Fatalf("the token after a weak password: %v", err)
	}
}

// SPEC-0008 AC-07, T-B06: unknown and setup-pending emails, and any email
// while mail is not configured (D46 (3)), queue nothing, record nothing
// and answer like a known one.
// AC: SPEC-0008 AC-07
func TestPasswordResetSilentCases(t *testing.T) {
	p, rec, m := flowPanel(t)
	ctx := context.Background()
	known := p.CreateUser("known", false)
	pending := passwordless(t, p, "pending")
	baseline := len(m.Mails(t, ""))
	for _, email := range []string{"nobody@example.test", pending.Email} {
		if err := p.App.Auth.RequestPasswordReset(ctx, email, auth.CaptchaSolution{}, testClient); err != nil {
			t.Fatalf("%s: %v", email, err)
		}
	}
	m.SetConfigured(false)
	if err := p.App.Auth.RequestPasswordReset(ctx, known.Email, auth.CaptchaSolution{}, testClient); err != nil {
		t.Fatal(err)
	}
	if got := len(m.Mails(t, "")); got != baseline {
		t.Fatalf("%d mails queued, want none", got-baseline)
	}
	if ev := rec.Events(t, activity.AccountPasswordResetRequest); len(ev) != 0 {
		t.Fatalf("events %+v", ev)
	}
	var n int
	_ = p.Pool.QueryRow(ctx, "SELECT count(*) FROM auth.one_time_tokens WHERE kind = 'reset'").Scan(&n)
	if n != 0 {
		t.Fatalf("%d reset tokens", n)
	}
	if err := p.App.Auth.RequestPasswordReset(ctx, "not-an-email", auth.CaptchaSolution{}, testClient); problemCode(err) != apierrors.ValidationFailed {
		t.Fatalf("invalid email: %v", err)
	}
}

// SPEC-0008 AC-07, S-09: 3 requests per email and 10 per client IP (IPv6
// per /64) per hour, counted the same for known and unknown emails; one
// spent key never limits another email or IP (no global key).
// AC: SPEC-0008 AC-07
func TestPasswordResetLimits(t *testing.T) {
	p, _, m := flowPanel(t)
	ctx := context.Background()
	known := p.CreateUser("limited", false)
	for _, email := range []string{known.Email, "ghost@example.test"} {
		for i := range auth.ResetPerEmail {
			if err := p.App.Auth.RequestPasswordReset(ctx, email, auth.CaptchaSolution{}, clientAt("198.51.100."+string(rune('1'+i)))); err != nil {
				t.Fatalf("%s #%d: %v", email, i, err)
			}
		}
		err := p.App.Auth.RequestPasswordReset(ctx, email, auth.CaptchaSolution{}, clientAt("198.51.100.9"))
		var pe *problem.Error
		if !errors.As(err, &pe) || pe.Code != apierrors.RateLimited || pe.RetryAfter <= 0 {
			t.Fatalf("%s over the email limit: %v", email, err)
		}
	}
	if got := len(m.Mails(t, auth.TemplatePasswordReset)); got != auth.ResetPerEmail {
		t.Fatalf("%d reset mails, want %d (none after the limit)", got, auth.ResetPerEmail)
	}
	// Per IP: ten distinct emails from one /64, the eleventh refused; the
	// same email from another /64 and another email from a third IP pass.
	for i := range auth.ResetPerIP {
		if err := p.App.Auth.RequestPasswordReset(ctx, "ip"+string(rune('a'+i))+"@example.test", auth.CaptchaSolution{}, clientAt("2001:db8:1:1::"+string(rune('1'+i%9)))); err != nil {
			t.Fatalf("ip #%d: %v", i, err)
		}
	}
	if err := p.App.Auth.RequestPasswordReset(ctx, "ipz@example.test", auth.CaptchaSolution{}, clientAt("2001:db8:1:1:ffff::1")); problemCode(err) != apierrors.RateLimited {
		t.Fatalf("same /64 over the IP limit: %v", err)
	}
	if err := p.App.Auth.RequestPasswordReset(ctx, "ipz@example.test", auth.CaptchaSolution{}, clientAt("2001:db8:1:2::1")); err != nil {
		t.Fatalf("another /64: %v", err)
	}
	if err := p.App.Auth.RequestPasswordReset(ctx, "other@example.test", auth.CaptchaSolution{}, clientAt("203.0.113.7")); err != nil {
		t.Fatalf("another IP and email: %v", err)
	}
	// The window ends after an hour.
	p.Clock.Advance(time.Hour)
	if err := p.App.Auth.RequestPasswordReset(ctx, known.Email, auth.CaptchaSolution{}, clientAt("198.51.100.9")); err != nil {
		t.Fatalf("after an hour: %v", err)
	}
}

// SPEC-0008 AC-07, D16, D35: a reset token expires after 60 minutes, a
// newer request invalidates the older token, and a setup token is not a
// reset token.
// AC: SPEC-0008 AC-07
func TestResetTokenLifetime(t *testing.T) {
	p, _, m := flowPanel(t)
	ctx := context.Background()
	u := p.CreateUser("lifetime", false)
	if err := p.App.Auth.RequestPasswordReset(ctx, u.Email, auth.CaptchaSolution{}, testClient); err != nil {
		t.Fatal(err)
	}
	older := m.Last(t, auth.TemplatePasswordReset, u.ID)
	if err := p.App.Auth.RequestPasswordReset(ctx, u.Email, auth.CaptchaSolution{}, testClient); err != nil {
		t.Fatal(err)
	}
	newer := m.Last(t, auth.TemplatePasswordReset, u.ID)
	if err := p.App.Auth.ConfirmPasswordReset(ctx, older.Token, secret.New(resetPhrase), testClient); !errors.Is(err, auth.ErrTokenInvalid) {
		t.Fatalf("older token after a newer request: %v", err)
	}
	p.Clock.Advance(auth.ResetTokenTTL)
	if err := p.App.Auth.ConfirmPasswordReset(ctx, newer.Token, secret.New(resetPhrase), testClient); !errors.Is(err, auth.ErrTokenInvalid) {
		t.Fatalf("token at its expiry: %v", err)
	}
	if err := p.App.Auth.RequestPasswordReset(ctx, u.Email, auth.CaptchaSolution{}, testClient); err != nil {
		t.Fatal(err)
	}
	fresh := m.Last(t, auth.TemplatePasswordReset, u.ID)
	p.Clock.Advance(auth.ResetTokenTTL - time.Second)
	if err := p.App.Auth.SetupAccount(ctx, fresh.Token, secret.New(resetPhrase), testClient); !errors.Is(err, auth.ErrTokenInvalid) {
		t.Fatalf("reset token at the setup endpoint: %v", err)
	}
	if err := p.App.Auth.ConfirmPasswordReset(ctx, fresh.Token, secret.New(resetPhrase), testClient); err != nil {
		t.Fatalf("token a second before its expiry: %v", err)
	}
	// Prune removes expired tokens.
	p.Clock.Advance(auth.ResetTokenTTL)
	if err := p.App.Auth.Prune(ctx); err != nil {
		t.Fatal(err)
	}
	var n int
	_ = p.Pool.QueryRow(ctx, "SELECT count(*) FROM auth.one_time_tokens").Scan(&n)
	if n != 0 {
		t.Fatalf("%d tokens after prune", n)
	}
}

// SPEC-0008 AC-20, D35: a password change invalidates an open reset token;
// a reset ends the session a password change would need.
// AC: SPEC-0008 AC-20
func TestResetVersusPasswordChange(t *testing.T) {
	p, _, m := flowPanel(t)
	ctx := context.Background()
	u := p.CreateUser("changer", false)
	if err := p.App.Auth.RequestPasswordReset(ctx, u.Email, auth.CaptchaSolution{}, testClient); err != nil {
		t.Fatal(err)
	}
	tok := m.Last(t, auth.TemplatePasswordReset, u.ID).Token
	cookie := sudoCookie(t, p, p.Login(u), u.Password)
	res := p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/client/account/password", Cookie: cookie,
		Body: map[string]string{"current_password": u.Password, "new_password": "a password chosen while a reset was open"}})
	if res.Status != http.StatusNoContent {
		t.Fatalf("change: %d %s", res.Status, res.Body)
	}
	if err := p.App.Auth.ConfirmPasswordReset(ctx, tok, secret.New(resetPhrase), testClient); !errors.Is(err, auth.ErrTokenInvalid) {
		t.Fatalf("reset token after a password change: %v", err)
	}
	// The other order: the reset ends the session of the password change.
	if err := p.App.Auth.RequestPasswordReset(ctx, u.Email, auth.CaptchaSolution{}, testClient); err != nil {
		t.Fatal(err)
	}
	tok = m.Last(t, auth.TemplatePasswordReset, u.ID).Token
	cookie = sessionCookieOf(t, res)
	if err := p.App.Auth.ConfirmPasswordReset(ctx, tok, secret.New(resetPhrase), testClient); err != nil {
		t.Fatal(err)
	}
	res = p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/client/account/password", Cookie: cookie,
		Body: map[string]string{"current_password": "a password chosen while a reset was open", "new_password": "yet another long password"}})
	if res.Status != http.StatusUnauthorized {
		t.Fatalf("password change with the session a reset ended: %d %s", res.Status, res.Body)
	}
}

func sessionCookieOf(t *testing.T, res paneltest.Response) string {
	t.Helper()
	for _, c := range (&http.Response{Header: res.Header}).Cookies() {
		if c.Name == "__Host-halvo_session" {
			return c.Value
		}
	}
	t.Fatal("no session cookie")
	return ""
}

// SPEC-0008 AC-20, D35: two concurrent confirms of one token; the user row
// lock serializes them and exactly one wins.
// AC: SPEC-0008 AC-20
func TestConcurrentConfirms(t *testing.T) {
	p, rec, m := flowPanel(t)
	ctx := context.Background()
	u := p.CreateUser("racer", false)
	if err := p.App.Auth.RequestPasswordReset(ctx, u.Email, auth.CaptchaSolution{}, testClient); err != nil {
		t.Fatal(err)
	}
	tok := m.Last(t, auth.TemplatePasswordReset, u.ID).Token
	locked, release := make(chan struct{}), make(chan struct{})
	verified := make(chan struct{}, 2)
	var once sync.Once
	p.App.Auth.Hooks.Set(func(_ context.Context, point string) {
		switch point {
		case auth.HookOneTimeVerified:
			verified <- struct{}{}
		case auth.HookOneTimeLocked:
			once.Do(func() {
				close(locked)
				<-release
			})
		}
	})
	defer p.App.Auth.Hooks.Set(nil)
	errs := make(chan error, 2)
	go func() {
		errs <- p.App.Auth.ConfirmPasswordReset(ctx, tok, secret.New(resetPhrase+" one"), testClient)
	}()
	<-locked
	go func() {
		errs <- p.App.Auth.ConfirmPasswordReset(ctx, tok, secret.New(resetPhrase+" two"), testClient)
	}()
	<-verified
	<-verified // the second passed the unlocked pre-check and now waits for the user row
	close(release)
	var ok, invalid int
	for range 2 {
		switch err := <-errs; {
		case err == nil:
			ok++
		case errors.Is(err, auth.ErrTokenInvalid):
			invalid++
		default:
			t.Fatal(err)
		}
	}
	if ok != 1 || invalid != 1 {
		t.Fatalf("%d confirms won, %d refused", ok, invalid)
	}
	if s := stateOf(t, p, u.ID); s.authVersion != 2 || s.revocations != 1 {
		t.Fatalf("state %+v", s)
	}
	if ev := rec.Events(t, activity.AccountPasswordReset); len(ev) != 1 {
		t.Fatalf("%d reset events", len(ev))
	}
}

// SPEC-0008 AC-08, AC-09 (D15): the tx-based create path makes a
// setup-pending account, queues account_setup with a 7-day token and
// records admin:user.create (source, setup_pending true); setup sets the
// password, clears setup_pending, revokes and records account:setup; the
// token is single-use and expires after 7 days. A failure later in the
// transaction leaves no account, token, mail or event.
// AC: SPEC-0008 AC-08
// AC: SPEC-0008 AC-09
func TestAccountSetup(t *testing.T) {
	p, rec, m := flowPanel(t)
	ctx := context.Background()
	u := passwordless(t, p, "newcomer")
	if s := stateOf(t, p, u.ID); !s.pending || s.openTokens != 1 {
		t.Fatalf("new account %+v", s)
	}
	created := rec.Events(t, activity.AdminUserCreate)
	last := created[len(created)-1]
	if last.Subject("user") != u.ID || last.Properties["source"] != "cli" || last.Properties["setup_pending"] != true || last.Actor.Kind != "system" {
		t.Fatalf("admin:user.create %+v", last)
	}
	mail := m.Last(t, auth.TemplateAccountSetup, u.ID)
	var lifetime time.Duration
	if err := p.Pool.QueryRow(ctx, `SELECT expires_at - created_at FROM auth.one_time_tokens WHERE user_id = $1 AND kind = 'setup'`, u.ID).Scan(&lifetime); err != nil || lifetime != auth.SetupTokenTTL {
		t.Fatalf("setup token lifetime %s %v", lifetime, err)
	}
	if loginStatus(p, u.Username, setupPhrase) != http.StatusUnauthorized {
		t.Fatal("a passwordless account logs in")
	}
	if err := p.App.Auth.ConfirmPasswordReset(ctx, mail.Token, secret.New(setupPhrase), testClient); !errors.Is(err, auth.ErrTokenInvalid) {
		t.Fatalf("setup token at the reset endpoint: %v", err)
	}
	if err := p.App.Auth.SetupAccount(ctx, mail.Token, secret.New(setupPhrase), testClient); err != nil {
		t.Fatal(err)
	}
	if s := stateOf(t, p, u.ID); s.pending || s.authVersion != 2 || s.revocations != 1 || s.openTokens != 0 {
		t.Fatalf("after setup %+v", s)
	}
	if loginStatus(p, u.Username, setupPhrase) != http.StatusOK {
		t.Fatal("login after setup failed")
	}
	if ev := rec.Events(t, activity.AccountSetup); len(ev) != 1 || ev[0].Subject("user") != u.ID {
		t.Fatalf("account:setup events %+v", ev)
	}
	if err := p.App.Auth.SetupAccount(ctx, mail.Token, secret.New(setupPhrase+" again"), testClient); !errors.Is(err, auth.ErrTokenInvalid) {
		t.Fatalf("setup reuse: %v", err)
	}

	// Expiry after 7 days.
	late := passwordless(t, p, "latecomer")
	lateMail := m.Last(t, auth.TemplateAccountSetup, late.ID)
	p.Clock.Advance(auth.SetupTokenTTL)
	if err := p.App.Auth.SetupAccount(ctx, lateMail.Token, secret.New(setupPhrase), testClient); !errors.Is(err, auth.ErrTokenInvalid) {
		t.Fatalf("setup token after 7 days: %v", err)
	}

	// Rollback: the mail queue fails, nothing of the create remains.
	events := len(rec.Events(t, ""))
	m.FailNext()
	err := inTx(t, p, func(tx pgx.Tx) error {
		_, err := p.App.Auth.CreateUserPasswordless(ctx, tx, auth.PasswordlessUser{
			Username: "rolledback", Email: "rolledback@example.test", Source: auth.SourceAPI,
			Actor: activity.Actor{Kind: activity.SystemActor},
		})
		return err
	})
	if !errors.Is(err, authfake.ErrInjected) {
		t.Fatalf("create with a failing mail queue: %v", err)
	}
	var users int
	_ = p.Pool.QueryRow(ctx, "SELECT count(*) FROM auth.users WHERE username = 'rolledback'").Scan(&users)
	if users != 0 || len(rec.Events(t, "")) != events {
		t.Fatalf("rollback left %d users and %d events", users, len(rec.Events(t, ""))-events)
	}
	// Duplicates and bad input are refused.
	for _, in := range []auth.PasswordlessUser{
		{Username: "newcomer", Email: "other@example.test", Source: auth.SourceCLI},
		{Username: "fresh-one", Email: "newcomer@example.test", Source: auth.SourceCLI},
		{Username: "x", Email: "x@example.test", Source: auth.SourceCLI},
		{Username: "fresh-two", Email: "fresh-two@example.test", Source: "web"},
	} {
		if err := inTx(t, p, func(tx pgx.Tx) error {
			in.Actor = activity.Actor{Kind: activity.SystemActor}
			_, err := p.App.Auth.CreateUserPasswordless(ctx, tx, in)
			return err
		}); err == nil {
			t.Fatalf("%+v accepted", in)
		}
	}
}

// SPEC-0008 AC-20 (D47 client route, D35): a resend for a setup-pending
// account queues a new account_setup mail and invalidates the older token;
// unknown and set-up accounts get nothing; the limits are 3 per email and
// 10 per IP per hour.
// AC: SPEC-0008 AC-20
func TestResendAccountSetup(t *testing.T) {
	p, rec, m := flowPanel(t)
	ctx := context.Background()
	u := passwordless(t, p, "resender")
	first := m.Last(t, auth.TemplateAccountSetup, u.ID)
	events := len(rec.Events(t, ""))
	if err := p.App.Auth.ResendAccountSetup(ctx, " Resender@Example.test", auth.CaptchaSolution{}, testClient); err != nil {
		t.Fatal(err)
	}
	second := m.Last(t, auth.TemplateAccountSetup, u.ID)
	if second.Token.Reveal() == first.Token.Reveal() {
		t.Fatal("resend reused the token")
	}
	if len(rec.Events(t, "")) != events {
		t.Fatal("the anonymous resend was recorded (D59 not_recorded)")
	}
	if err := p.App.Auth.SetupAccount(ctx, first.Token, secret.New(setupPhrase), testClient); !errors.Is(err, auth.ErrTokenInvalid) {
		t.Fatalf("older setup token after a resend: %v", err)
	}
	mails := len(m.Mails(t, ""))
	done := p.CreateUser("finished", false)
	for _, email := range []string{"nobody@example.test", done.Email} {
		if err := p.App.Auth.ResendAccountSetup(ctx, email, auth.CaptchaSolution{}, testClient); err != nil {
			t.Fatal(err)
		}
	}
	if got := len(m.Mails(t, "")); got != mails {
		t.Fatalf("%d mails for unknown or set-up accounts", got-mails)
	}
	// u has had one resend; two more pass, the fourth request is refused.
	for i := range 2 {
		if err := p.App.Auth.ResendAccountSetup(ctx, u.Email, auth.CaptchaSolution{}, clientAt("198.51.100.20")); err != nil {
			t.Fatalf("resend #%d: %v", i, err)
		}
	}
	if err := p.App.Auth.ResendAccountSetup(ctx, u.Email, auth.CaptchaSolution{}, clientAt("198.51.100.21")); problemCode(err) != apierrors.RateLimited {
		t.Fatalf("resend over the email limit: %v", err)
	}
	if err := p.App.Auth.SetupAccount(ctx, m.Last(t, auth.TemplateAccountSetup, u.ID).Token, secret.New(setupPhrase), testClient); err != nil {
		t.Fatalf("newest token: %v", err)
	}
}

// SPEC-0008 AC-09, AC-08 (D5): login, failed login, logout and password
// change record their events; auth:login.failed has no actor, names the
// account only when it exists and never carries the identifier;
// CreateUser records admin:user.create with source cli.
// AC: SPEC-0008 AC-08
// AC: SPEC-0008 AC-09
func TestAuthEvents(t *testing.T) {
	p, rec, _ := flowPanel(t)
	u := p.CreateUser("eventful", true)
	pending := passwordless(t, p, "nopassword")
	created := rec.Events(t, activity.AdminUserCreate)
	if len(created) != 2 || created[0].Subject("user") != u.ID || created[0].Properties["setup_pending"] != false || created[0].Properties["source"] != "cli" {
		t.Fatalf("admin:user.create %+v", created)
	}
	cookie := p.Login(u)
	login := rec.Events(t, activity.AuthLogin)
	if len(login) != 1 || login[0].Subject("user") != u.ID || *login[0].Actor.ID != u.ID || !login[0].Actor.IsAdmin ||
		login[0].Properties["method"] != "password" || login[0].IP == nil || *login[0].IP != "127.0.0.1" {
		t.Fatalf("auth:login %+v", login)
	}
	for _, id := range []string{u.Username, "unknown-person", pending.Username} {
		if st := loginStatus(p, id, "definitely not the password"); st != http.StatusUnauthorized {
			t.Fatalf("failed login %s: %d", id, st)
		}
	}
	failed := rec.Events(t, activity.AuthLoginFailed)
	if len(failed) != 3 {
		t.Fatalf("%d auth:login.failed events", len(failed))
	}
	for i, want := range []string{u.ID, "", pending.ID} {
		e := failed[i]
		if e.Actor.ID != nil || e.Subject("user") != want || e.Properties["reason"] != "invalid_credentials" ||
			strings.Contains(e.Raw, "unknown-person") || strings.Contains(e.Raw, "definitely") {
			t.Fatalf("auth:login.failed #%d %s", i, e.Raw)
		}
	}
	cookie = sudoCookie(t, p, cookie, u.Password)
	res := p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/client/account/password", Cookie: cookie,
		Body: map[string]string{"current_password": u.Password, "new_password": "the changed password of eventful"}})
	if res.Status != http.StatusNoContent {
		t.Fatalf("change: %d %s", res.Status, res.Body)
	}
	change := rec.Events(t, activity.AccountPasswordChange)
	if len(change) != 1 || *change[0].Actor.ID != u.ID || change[0].MailSuppressed {
		t.Fatalf("account:password.change %+v", change)
	}
	if st := p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/client/auth/logout", Cookie: sessionCookieOf(t, res)}).Status; st != http.StatusNoContent {
		t.Fatalf("logout: %d", st)
	}
	logout := rec.Events(t, activity.AuthLogout)
	if len(logout) != 1 || *logout[0].Actor.ID != u.ID || logout[0].Subject("user") != u.ID {
		t.Fatalf("auth:logout %+v", logout)
	}
	// A logout of an unknown session records nothing.
	if st := p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/client/auth/logout", Cookie: sessionCookieOf(t, res)}).Status; st != http.StatusUnauthorized {
		t.Fatalf("second logout: %d", st)
	}
	if n := len(rec.Events(t, activity.AuthLogout)); n != 1 {
		t.Fatalf("%d logout events", n)
	}
}

// SPEC-0008 AC-20, S-13, D35: no token appears in an event, an auth
// table, an error or a log line through the whole flow.
// AC: SPEC-0008 AC-20
func TestTokensNeverLeak(t *testing.T) {
	p, rec, m := flowPanel(t)
	ctx := context.Background()
	u := p.CreateUser("leaky", false)
	pending := passwordless(t, p, "leaky-new")
	if err := p.App.Auth.RequestPasswordReset(ctx, u.Email, auth.CaptchaSolution{}, testClient); err != nil {
		t.Fatal(err)
	}
	var tokens []string
	for _, ml := range m.Mails(t, "") {
		tokens = append(tokens, ml.Token.Reveal())
	}
	errs := []error{
		p.App.Auth.ConfirmPasswordReset(ctx, m.Last(t, auth.TemplatePasswordReset, u.ID).Token, secret.New(resetPhrase), testClient),
		p.App.Auth.ConfirmPasswordReset(ctx, m.Last(t, auth.TemplatePasswordReset, u.ID).Token, secret.New(resetPhrase), testClient),
		p.App.Auth.SetupAccount(ctx, m.Last(t, auth.TemplateAccountSetup, pending.ID).Token, secret.New("short"), testClient),
	}
	var dump strings.Builder
	for _, e := range rec.Events(t, "") {
		dump.WriteString(e.Raw)
	}
	rows, err := p.Pool.Query(ctx, `SELECT row_to_json(t)::text FROM auth.one_time_tokens t
		UNION ALL SELECT row_to_json(s)::text FROM auth.sessions s UNION ALL SELECT row_to_json(r)::text FROM authz.revocation_log r`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			t.Fatal(err)
		}
		dump.WriteString(s)
	}
	rows.Close()
	for _, e := range errs {
		if e != nil {
			dump.WriteString(e.Error())
		}
	}
	dump.WriteString(p.Logs.String())
	for _, tok := range tokens {
		if strings.Contains(dump.String(), tok) {
			t.Fatalf("token %s… leaked", tok[:6])
		}
	}
	if strings.Contains(dump.String(), resetPhrase) {
		t.Fatal("the new password leaked")
	}
}

// SPEC-0008 D61 (review F2): the 30-per-IP redeem limit is charged only
// after the token lookup found an open token. Garbage (malformed, random,
// used) tokens from one address never spend its budget; 30 open tokens
// redeem, the 31st from the same address is rate_limited and leaves its
// account and token untouched; another address is not limited.
func TestRedeemLimitChargesOpenTokensOnly(t *testing.T) {
	p, _, _ := flowPanel(t)
	ctx := context.Background()
	shared := clientAt("198.51.100.7")
	for i := range 3 * auth.RedeemPerIP {
		var raw [32]byte
		_, _ = rand.Read(raw[:])
		for _, tok := range []string{base64.RawURLEncoding.EncodeToString(raw[:]), "garbage", strings.Repeat("A", 43)} {
			err := p.App.Auth.ConfirmPasswordReset(ctx, secret.New(tok), secret.New(resetPhrase), shared)
			if !errors.Is(err, auth.ErrTokenInvalid) {
				t.Fatalf("garbage #%d %q: %v", i, tok, err)
			}
		}
	}
	type account struct {
		id  string
		tok string
	}
	accounts := make([]account, auth.RedeemPerIP+2)
	for i := range accounts {
		u := p.CreateUser("redeemer"+strconv.Itoa(i), false)
		var raw [32]byte
		_, _ = rand.Read(raw[:])
		tok := base64.RawURLEncoding.EncodeToString(raw[:])
		h := sha256.Sum256([]byte(tok))
		if _, err := p.Pool.Exec(ctx, `INSERT INTO auth.one_time_tokens (kind, user_id, token_sha256, created_at, expires_at)
			VALUES ('reset', $1, $2, $3, $4)`, u.ID, h[:], p.Clock.Now(), p.Clock.Now().Add(auth.ResetTokenTTL)); err != nil {
			t.Fatal(err)
		}
		accounts[i] = account{u.ID, tok}
	}
	for i, a := range accounts[:auth.RedeemPerIP] {
		if err := p.App.Auth.ConfirmPasswordReset(ctx, secret.New(a.tok), secret.New(resetPhrase), shared); err != nil {
			t.Fatalf("open token #%d after the garbage: %v", i+1, err)
		}
		// A replay of a used token is garbage too.
		if err := p.App.Auth.ConfirmPasswordReset(ctx, secret.New(a.tok), secret.New(resetPhrase), shared); !errors.Is(err, auth.ErrTokenInvalid) {
			t.Fatalf("replay #%d: %v", i+1, err)
		}
	}
	over := accounts[auth.RedeemPerIP]
	before := stateOf(t, p, over.id)
	err := p.App.Auth.ConfirmPasswordReset(ctx, secret.New(over.tok), secret.New(resetPhrase), shared)
	if problemCode(err) != apierrors.RateLimited {
		t.Fatalf("open token #%d: %v, want rate_limited", auth.RedeemPerIP+1, err)
	}
	if after := stateOf(t, p, over.id); after != before || after.openTokens != 1 {
		t.Fatalf("a limited redeem changed the account: %+v -> %+v", before, after)
	}
	if err := p.App.Auth.ConfirmPasswordReset(ctx, secret.New(accounts[auth.RedeemPerIP+1].tok), secret.New(resetPhrase), clientAt("203.0.113.9")); err != nil {
		t.Fatalf("another address: %v", err)
	}
}
