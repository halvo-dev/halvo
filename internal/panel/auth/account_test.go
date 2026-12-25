package auth_test

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"net/netip"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/halvo/halvo/gen/activity"
	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/internal/panel/auth"
	"github.com/halvo/halvo/internal/panel/auth/authfake"
	"github.com/halvo/halvo/internal/panel/auth/webauthntest"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/halvo/halvo/internal/shared/secret"
)

// SPEC-0009 AC-11, AC-25 (TASK-0085): profile, email change and account
// deletion against the real database, the authfake Recorder and mailer.

func ref[T any](v T) *T { return &v }

// SPEC-0009 AC-11, D25, D77, D96: the defaults (UTC, en, the instance's
// navigation and console font, 14 / 5000 / 5, units following the
// instance, notices on), an update of every preference that records
// account:profile.update with the changed keys only, unchanged values that
// record nothing, the stored values read back, and the mail module's
// SecurityNotices and Language.
// AC: SPEC-0009 AC-11
func TestAccountProfile(t *testing.T) {
	w := newMfaWorld(t)
	ctx := context.Background()
	u := w.p.CreateUser("profile-ann", false)
	w.p.App.Auth.SetAccountDefaults(func(context.Context) (auth.AccountDefaults, error) {
		return auth.AccountDefaults{Navigation: "top", ConsoleFont: "fira_code"}, nil
	})
	a, err := w.p.App.Auth.Account(ctx, u.ID)
	if err != nil {
		t.Fatal(err)
	}
	want := auth.Preferences{
		Navigation: "top", ConsoleFontFamily: "fira_code", ConsoleFontSize: 14, ConsoleScrollback: 5000,
		GraphPeriodMinutes: 5, InstanceUnits: "binary", ContentWidth: "default", DashboardLayout: "grid", ServersPerPage: 25,
	}
	if a.Timezone != "UTC" || a.Language != "en" || a.Preferences != want || !a.SecurityNotices || !a.SftpPasswordLogin ||
		!a.HasPassword || a.Username != u.Username || a.Email != u.Email || a.EmailVerified {
		t.Fatalf("defaults %+v", a)
	}
	s, _ := w.session(u)
	got, err := w.p.App.Auth.UpdateAccount(ctx, s, auth.AccountUpdate{
		Timezone: ref("Europe/Berlin"), Language: ref("de"), Navigation: ref("sidebar"), ConsoleFontFamily: ref("ibm_plex_mono"),
		ConsoleFontSize: ref(18), ConsoleScrollback: ref(100000), GraphPeriodMinutes: ref(60), UnitsSet: true, Units: "decimal",
		ContentWidth: ref("wide"), DashboardLayout: ref("table"), ButtonStyle: ref("icon"), ServersPerPage: ref(50), RedirectToAdmin: ref(true),
		SecurityNotices: ref(false),
	}, testClient)
	if err != nil {
		t.Fatal(err)
	}
	want = auth.Preferences{
		Navigation: "sidebar", ConsoleFontFamily: "ibm_plex_mono", ConsoleFontSize: 18, ConsoleScrollback: 100000,
		GraphPeriodMinutes: 60, Units: "decimal", InstanceUnits: "binary",
		ContentWidth: "wide", DashboardLayout: "table", ButtonStyle: "icon", ServersPerPage: 50, RedirectToAdmin: true,
	}
	if got.Timezone != "Europe/Berlin" || got.Language != "de" || got.Preferences != want || got.SecurityNotices {
		t.Fatalf("updated %+v", got)
	}
	evs := w.rec.Events(t, activity.AccountProfileUpdate)
	if len(evs) != 1 {
		t.Fatalf("%d profile events", len(evs))
	}
	if changed := strings.Join(changedKeys(evs[0]), ","); changed != "timezone,language,preferences.navigation,preferences.console_font_family,"+
		"preferences.console_font_size,preferences.console_scrollback,preferences.graph_period_minutes,"+
		"preferences.content_width,preferences.dashboard_layout,preferences.button_style,preferences.servers_per_page,"+
		"preferences.redirect_to_admin,preferences.units,security_notices" {
		t.Fatalf("changed %s", changed)
	}
	// The same values again record nothing; units null follows the instance.
	if _, err := w.p.App.Auth.UpdateAccount(ctx, s, auth.AccountUpdate{
		Timezone: ref("Europe/Berlin"), ConsoleFontSize: ref(18), ContentWidth: ref("wide"), RedirectToAdmin: ref(true),
	}, testClient); err != nil {
		t.Fatal(err)
	}
	if n := len(w.rec.Events(t, activity.AccountProfileUpdate)); n != 1 {
		t.Fatalf("an unchanged update recorded (%d events)", n)
	}
	got, err = w.p.App.Auth.UpdateAccount(ctx, s, auth.AccountUpdate{UnitsSet: true}, testClient)
	if err != nil || got.Preferences.Units != "" {
		t.Fatalf("units null: %+v %v", got.Preferences, err)
	}
	notices, err := w.p.App.Auth.SecurityNotices(ctx, nil, u.ID)
	if err != nil || notices {
		t.Fatalf("security notices %v %v", notices, err)
	}
	lang, err := w.p.App.Auth.Language(ctx, nil, u.ID)
	if err != nil || lang != "de" {
		t.Fatalf("language %q %v", lang, err)
	}
	other := w.p.CreateUser("profile-ben", false)
	if on, _ := w.p.App.Auth.SecurityNotices(ctx, nil, other.ID); !on {
		t.Fatal("security notices default off")
	}
	if l, _ := w.p.App.Auth.Language(ctx, nil, other.ID); l != "en" {
		t.Fatalf("default language %q", l)
	}
	// S-16: StoredLanguage tells a stored choice from none, so mails can
	// fall back to app.default_locale; Language keeps its "en" default.
	if l, ok, err := w.p.App.Auth.StoredLanguage(ctx, nil, u.ID); err != nil || !ok || l != "de" {
		t.Fatalf("stored language %q %v %v", l, ok, err)
	}
	if l, ok, err := w.p.App.Auth.StoredLanguage(ctx, nil, other.ID); err != nil || ok || l != "" {
		t.Fatalf("no stored language %q %v %v", l, ok, err)
	}
	if l, ok, err := w.p.App.Auth.StoredLanguage(ctx, nil, "00000000-0000-0000-0000-000000000000"); err != nil || ok || l != "" {
		t.Fatalf("unknown user %q %v %v", l, ok, err)
	}
	// A zone time.LoadLocation does not know, and "Local", are 422.
	for _, tz := range []string{"Mars/Olympus", "Local", "", "../etc/passwd"} {
		_, err := w.p.App.Auth.UpdateAccount(ctx, s, auth.AccountUpdate{Timezone: ref(tz)}, testClient)
		wantCode(t, err, apierrors.ValidationFailed)
	}
}

// changedKeys is account:profile.update's changed list.
func changedKeys(ev authfake.Event) []string {
	raw, _ := ev.Properties["changed"].([]any)
	out := make([]string, 0, len(raw))
	for _, x := range raw {
		s, _ := x.(string)
		out = append(out, s)
	}
	return out
}

// SPEC-0009 AC-11, D9, D25: a username needs sudo; at most three changes
// per 30 days (429 username_change_limited with Retry-After, again
// possible once the oldest left the window); a taken name is 409; each
// change records account:username.change with the old and new name.
// AC: SPEC-0009 AC-11
func TestUsernameChange(t *testing.T) {
	w := newMfaWorld(t)
	ctx := context.Background()
	u := w.p.CreateUser("name-cleo", false)
	w.p.CreateUser("name-taken", false)
	plain, _ := w.session(u)
	_, err := w.p.App.Auth.UpdateAccount(ctx, plain, auth.AccountUpdate{Username: ref("name-new")}, testClient)
	wantCode(t, err, apierrors.SudoRequired)
	s := w.sudo(u)
	_, err = w.p.App.Auth.UpdateAccount(ctx, s, auth.AccountUpdate{Username: ref("name-taken")}, testClient)
	wantCode(t, err, apierrors.Conflict)
	_, err = w.p.App.Auth.UpdateAccount(ctx, s, auth.AccountUpdate{Username: ref("Bad Name")}, testClient)
	wantCode(t, err, apierrors.ValidationFailed)
	for i, name := range []string{"name-one", "name-two", "name-three"} {
		a, err := w.p.App.Auth.UpdateAccount(ctx, s, auth.AccountUpdate{Username: ref(name)}, testClient)
		if err != nil || a.Username != name {
			t.Fatalf("change %d: %+v %v", i, a, err)
		}
		w.p.Clock.Advance(time.Minute)
	}
	_, err = w.p.App.Auth.UpdateAccount(ctx, s, auth.AccountUpdate{Username: ref("name-four")}, testClient)
	var pe *problem.Error
	if !errors.As(err, &pe) || pe.Code != apierrors.UsernameChangeLimited || pe.RetryAfter <= 0 {
		t.Fatalf("fourth change: %v", err)
	}
	evs := w.rec.Events(t, activity.AccountUsernameChange)
	if len(evs) != 3 || evs[0].Properties["old_name"] != "name-cleo" || evs[0].Properties["new_name"] != "name-one" {
		t.Fatalf("username events %+v", evs)
	}
	w.p.Clock.Advance(auth.UsernameChangeWindow - 2*time.Minute)
	s = w.sudo(paneltest.User{ID: u.ID, Username: "name-three", Email: u.Email, Password: u.Password})
	if a, err := w.p.App.Auth.UpdateAccount(ctx, s, auth.AccountUpdate{Username: ref("name-four")}, testClient); err != nil || a.Username != "name-four" {
		t.Fatalf("after the window: %+v %v", a, err)
	}
}

// emailWorld is the factor world with a sudo session helper and the
// confirmation token of the newest email_change_confirm mail.
func (w *mfaWorld) emailToken(userID string) secret.Secret {
	w.t.Helper()
	return w.m.Last(w.t, auth.TemplateEmailChangeConfirm, userID).Token
}

// SPEC-0009 AC-25, D33, D46, D93, D95, S-03, S-13: the request needs sudo
// and configured mail; the link token is only in the mail (the ticket
// stores its SHA-256, bound to target and auth_version); the old address
// gets a notice; the confirmation sets the address verified, bumps
// auth_version, ends every session, deletes every other open ticket,
// one-time token and email code and writes RevokeUser; the link works once.
// AC: SPEC-0009 AC-25
func TestAttackEmailChange(t *testing.T) {
	w := newMfaWorld(t)
	ctx := context.Background()
	u := w.p.CreateUser("mail-dana", false)
	plain, _ := w.session(u)
	wantCode(t, w.p.App.Auth.RequestEmailChange(ctx, plain, "dana@new.test", testClient), apierrors.SudoRequired)
	s := w.sudo(u)
	w.m.SetConfigured(false)
	wantCode(t, w.p.App.Auth.RequestEmailChange(ctx, s, "dana@new.test", testClient), apierrors.MailNotConfigured)
	w.m.SetConfigured(true)
	for _, bad := range []string{"no-at-sign", u.Email, strings.ToUpper(u.Email)} {
		wantCode(t, w.p.App.Auth.RequestEmailChange(ctx, s, bad, testClient), apierrors.ValidationFailed)
	}
	if err := w.p.App.Auth.RequestEmailChange(ctx, s, " Dana@New.TEST ", testClient); err != nil {
		t.Fatal(err)
	}
	tok := w.emailToken(u.ID)
	confirm := w.m.Last(t, auth.TemplateEmailChangeConfirm, u.ID)
	notice := w.m.Last(t, auth.TemplateEmailChangeNotice, u.ID)
	if confirm.Address != "dana@new.test" || notice.Address != u.Email || notice.Data["new_address"] != "dana@new.test" || notice.Token.Len() != 0 {
		t.Fatalf("mails %+v / %+v", confirm, notice)
	}
	sum := sha256.Sum256(tok.RevealBytes())
	var target string
	var av int64
	if err := w.p.Pool.QueryRow(ctx, `SELECT target_email, auth_version FROM auth.tickets WHERE purpose = 'email_change' AND user_id = $1 AND token_sha256 = $2`,
		u.ID, sum[:]).Scan(&target, &av); err != nil || target != "dana@new.test" || av != 1 {
		t.Fatalf("ticket %q %d %v", target, av, err)
	}
	if n := countRows(t, w.p, `SELECT (SELECT count(*) FROM auth.tickets t WHERE strpos(t::text, $1) > 0)
		+ (SELECT count(*) FROM activity.events e WHERE strpos(e::text, $1) > 0)
		+ (SELECT count(*) FROM authfake.events e WHERE strpos(e::text, $1) > 0)`, tok.Reveal()); n != 0 {
		t.Fatal("the link token is stored outside the mail payload")
	}
	if n := len(w.rec.Events(t, activity.AccountEmailChangeRequest)); n != 1 {
		t.Fatalf("%d change-request events", n)
	}
	// Open state the confirmation must remove: another session, a reset
	// token, an email code and another ticket.
	other, otherTok := w.session(u)
	if err := w.p.App.Auth.RequestPasswordReset(ctx, u.Email, auth.CaptchaSolution{}, testClient); err != nil {
		t.Fatal(err)
	}
	if _, err := w.p.Pool.Exec(ctx, `INSERT INTO auth.email_codes (user_id, purpose, session_public_id, auth_version, code_hmac, created_at, expires_at)
		VALUES ($1, 'sudo', $2, 1, $3, now(), now() + interval '10 minutes')`, u.ID, other.PublicID, make([]byte, 32)); err != nil {
		t.Fatal(err)
	}
	if err := w.p.App.Auth.ConfirmEmailChange(ctx, secret.New("garbage"), testClient); problemCode(err) != apierrors.TokenInvalid {
		t.Fatalf("garbage token: %v", err)
	}
	seqBefore := revocationHead(t, w.p)
	if err := w.p.App.Auth.ConfirmEmailChange(ctx, tok, testClient); err != nil {
		t.Fatal(err)
	}
	a, err := w.p.App.Auth.Account(ctx, u.ID)
	if err != nil || a.Email != "dana@new.test" || !a.EmailVerified {
		t.Fatalf("after confirm %+v %v", a, err)
	}
	var version int64
	var left int
	if err := w.p.Pool.QueryRow(ctx, `SELECT auth_version, (SELECT count(*) FROM auth.sessions WHERE user_id = $1)
		+ (SELECT count(*) FROM auth.tickets WHERE user_id = $1) + (SELECT count(*) FROM auth.one_time_tokens WHERE user_id = $1 AND used_at IS NULL)
		+ (SELECT count(*) FROM auth.email_codes WHERE user_id = $1) FROM auth.users WHERE id = $1`, u.ID).Scan(&version, &left); err != nil || version != 2 || left != 0 {
		t.Fatalf("auth_version %d, %d open rows left (%v)", version, left, err)
	}
	if _, err := authenticate(t, w.p, otherTok); err == nil {
		t.Fatal("a running session survived the email change")
	}
	if !userRevoked(t, w.p, u.ID, 2, seqBefore) {
		t.Fatal("no RevokeUser entry for the new auth_version")
	}
	if n := len(w.rec.Events(t, activity.AccountEmailChange)); n != 1 {
		t.Fatalf("%d email change events", n)
	}
	// Single use.
	wantCode(t, w.p.App.Auth.ConfirmEmailChange(ctx, tok, testClient), apierrors.TokenInvalid)
}

func revocationHead(t *testing.T, p *paneltest.Panel) int64 {
	t.Helper()
	var head int64
	if err := p.Pool.QueryRow(context.Background(), "SELECT head FROM authz.revocation_log_head").Scan(&head); err != nil {
		t.Fatal(err)
	}
	return head
}

func userRevoked(t *testing.T, p *paneltest.Panel, userID string, av, after int64) bool {
	t.Helper()
	var n int
	if err := p.Pool.QueryRow(context.Background(), `SELECT count(*) FROM authz.revocation_log WHERE kind = 'user' AND user_id = $1 AND auth_version = $2 AND seq > $3`,
		userID, av, after).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n == 1
}

// SPEC-0009 AC-25, D46, D98: an old link after a password change is
// refused; a newer request replaces the older ticket; a target taken
// meanwhile is the generic token_invalid; a request for a taken address
// answers as usual, sends nothing to it and counts on the 3-per-24-h
// window (429 email_change_limited); an unknown token is token_invalid
// without charging the per-IP redeem limit (D80).
// AC: SPEC-0009 AC-25
func TestAttackEmailChangeRefusals(t *testing.T) {
	w := newMfaWorld(t)
	ctx := context.Background()
	u := w.p.CreateUser("mail-eve", false)
	taken := w.p.CreateUser("mail-taken", false)
	s := w.sudo(u)
	if err := w.p.App.Auth.RequestEmailChange(ctx, s, "eve@old-link.test", testClient); err != nil {
		t.Fatal(err)
	}
	old := w.emailToken(u.ID)
	res, err := w.p.App.Auth.ChangePassword(ctx, auth.ChangePasswordInput{
		Session: s, Current: secret.New(u.Password), HasCurrent: true, New: secret.New(u.Password + " anew"), ClientIP: testClient.IP,
	})
	if err != nil {
		t.Fatal(err)
	}
	wantCode(t, w.p.App.Auth.ConfirmEmailChange(ctx, old, testClient), apierrors.TokenInvalid)
	s = mustAuthenticate(t, w.p, res.Token)
	// A newer request replaces the older ticket.
	if err := w.p.App.Auth.RequestEmailChange(ctx, s, "eve@first.test", testClient); err != nil {
		t.Fatal(err)
	}
	first := w.emailToken(u.ID)
	w.p.Clock.Advance(time.Minute)
	if err := w.p.App.Auth.RequestEmailChange(ctx, s, "eve@second.test", testClient); err != nil {
		t.Fatal(err)
	}
	second := w.emailToken(u.ID)
	wantCode(t, w.p.App.Auth.ConfirmEmailChange(ctx, first, testClient), apierrors.TokenInvalid)
	// The target taken meanwhile: the generic token_invalid (D98), the
	// account keeps its address.
	if _, err := w.p.Pool.Exec(ctx, "UPDATE auth.users SET email = 'eve@second.test' WHERE id = $1", taken.ID); err != nil {
		t.Fatal(err)
	}
	wantCode(t, w.p.App.Auth.ConfirmEmailChange(ctx, second, testClient), apierrors.TokenInvalid)
	if a, _ := w.p.App.Auth.Account(ctx, u.ID); a.Email != u.Email {
		t.Fatalf("address changed to %s", a.Email)
	}
	// A request for a taken address answers as usual, mails nothing to it
	// and is counted (D98).
	if _, err := w.p.Pool.Exec(ctx, "DELETE FROM auth.account_changes WHERE user_id = $1", u.ID); err != nil {
		t.Fatal(err)
	}
	confirms := len(w.m.Mails(t, auth.TemplateEmailChangeConfirm))
	for range auth.EmailChangesPerWindow {
		if err := w.p.App.Auth.RequestEmailChange(ctx, s, "eve@second.test", testClient); err != nil {
			t.Fatalf("request for a taken address: %v", err)
		}
	}
	if n := len(w.m.Mails(t, auth.TemplateEmailChangeConfirm)); n != confirms {
		t.Fatalf("%d confirmation mails for a taken address", n-confirms)
	}
	err = w.p.App.Auth.RequestEmailChange(ctx, s, "eve@third.test", testClient)
	var pe *problem.Error
	if !errors.As(err, &pe) || pe.Code != apierrors.EmailChangeLimited || pe.RetryAfter <= 0 {
		t.Fatalf("limit after taken addresses: %v", err)
	}
	// Garbage tokens never spend the per-IP budget.
	for range auth.RedeemPerIP + 5 {
		wantCode(t, w.p.App.Auth.ConfirmEmailChange(ctx, secret.New(strings.Repeat("A", 43)), testClient), apierrors.TokenInvalid)
	}
}

// SPEC-0009 D98 (G1 walk-through T-B06): a request for an address another
// account uses is indistinguishable from one for a free address: the same
// answer, the same work (statements, token, mailer calls, event), the
// same notice to the current address and the same event; only the
// confirmation mail and the ticket of the taken address do not persist.
func TestAttackEmailChangeTakenIdentical(t *testing.T) {
	w := newMfaWorld(t)
	ctx := context.Background()
	u := w.p.CreateUser("mail-gus", false)
	other := w.p.CreateUser("mail-other", false)
	var works []auth.FlowWork
	w.p.App.Auth.SetFlowObserver(func(fw auth.FlowWork) { works = append(works, fw) })
	defer w.p.App.Auth.SetFlowObserver(nil)
	s := w.sudo(u)
	type outcome struct {
		err                      error
		work                     auth.FlowWork
		confirms, notices, evs   int
		tickets                  int
		noticeAddress, noticeNew string
	}
	request := func(address string) outcome {
		t.Helper()
		works = nil
		confirms := len(w.m.Mails(t, auth.TemplateEmailChangeConfirm))
		notices := len(w.m.Mails(t, auth.TemplateEmailChangeNotice))
		evs := len(w.rec.Events(t, activity.AccountEmailChangeRequest))
		err := w.p.App.Auth.RequestEmailChange(ctx, s, address, testClient)
		if len(works) != 1 {
			t.Fatalf("%s: %d observed requests", address, len(works))
		}
		o := outcome{err: err, work: works[0],
			confirms: len(w.m.Mails(t, auth.TemplateEmailChangeConfirm)) - confirms,
			notices:  len(w.m.Mails(t, auth.TemplateEmailChangeNotice)) - notices,
			evs:      len(w.rec.Events(t, activity.AccountEmailChangeRequest)) - evs,
			tickets:  countRows(t, w.p, `SELECT count(*) FROM auth.tickets WHERE purpose = 'email_change' AND user_id = $1 AND target_email = $2`, u.ID, address),
		}
		if o.notices == 1 {
			n := w.m.Last(t, auth.TemplateEmailChangeNotice, u.ID)
			o.noticeAddress, o.noticeNew = n.Address, fmt.Sprint(n.Data["new_address"])
		}
		return o
	}
	free := request("gus@free.test")
	taken := request(other.Email)
	if free.err != nil || taken.err != nil {
		t.Fatalf("answers differ: free %v, taken %v", free.err, taken.err)
	}
	if free.work != taken.work || free.work.Tokens != 1 || free.work.Enqueues != 2 || free.work.Records != 1 || free.work.Statements == 0 {
		t.Fatalf("work differs: free %+v, taken %+v", free.work, taken.work)
	}
	if free.notices != 1 || taken.notices != 1 || free.noticeAddress != u.Email || taken.noticeAddress != u.Email || taken.noticeNew != other.Email {
		t.Fatalf("notices: free %+v, taken %+v", free, taken)
	}
	if free.evs != 1 || taken.evs != 1 {
		t.Fatalf("events: free %d, taken %d", free.evs, taken.evs)
	}
	if free.confirms != 1 || free.tickets != 1 || taken.confirms != 0 || taken.tickets != 0 {
		t.Fatalf("the taken address got a confirmation (%d) or ticket (%d); free %d/%d", taken.confirms, taken.tickets, free.confirms, free.tickets)
	}
	// The taken request also invalidates the older link (T-B06).
	wantCode(t, w.p.App.Auth.ConfirmEmailChange(ctx, w.emailToken(u.ID), testClient), apierrors.TokenInvalid)
	if a, _ := w.p.App.Auth.Account(ctx, u.ID); a.Email != u.Email {
		t.Fatalf("address %s", a.Email)
	}
}

// SPEC-0009 AC-25, D98, T-B06: neither a free nor a taken target may
// preserve the older link as an account-membership oracle.
// AC: SPEC-0009 AC-25
func TestAttackEmailChangeNewRequestInvalidatesOlderLink(t *testing.T) {
	for _, taken := range []bool{false, true} {
		name := "free"
		if taken {
			name = "taken"
		}
		t.Run(name, func(t *testing.T) {
			w := newMfaWorld(t)
			ctx := context.Background()
			u := w.p.CreateUser("mail-probe", false)
			s := w.sudo(u)
			if err := w.p.App.Auth.RequestEmailChange(ctx, s, "probe@owned.test", testClient); err != nil {
				t.Fatal(err)
			}
			old := w.emailToken(u.ID)
			target := "probe@free.test"
			if taken {
				target = w.p.CreateUser("mail-victim", false).Email
			}
			if err := w.p.App.Auth.RequestEmailChange(ctx, s, target, testClient); err != nil {
				t.Fatal(err)
			}
			wantCode(t, w.p.App.Auth.ConfirmEmailChange(ctx, old, testClient), apierrors.TokenInvalid)
			a, err := w.p.App.Auth.Account(ctx, u.ID)
			if err != nil || a.Email != u.Email {
				t.Fatalf("older link changed the account: %+v, %v", a, err)
			}
			wantTickets := 1
			if taken {
				wantTickets = 0
			}
			if n := countRows(t, w.p, `SELECT count(*) FROM auth.tickets WHERE purpose = 'email_change' AND user_id = $1`, u.ID); n != wantTickets {
				t.Fatalf("%d email-change tickets, want %d", n, wantTickets)
			}
			if !taken {
				if err := w.p.App.Auth.ConfirmEmailChange(ctx, w.emailToken(u.ID), testClient); err != nil {
					t.Fatalf("replacement link: %v", err)
				}
				a, err := w.p.App.Auth.Account(ctx, u.ID)
				if err != nil || a.Email != target {
					t.Fatalf("replacement link did not change the account: %+v, %v", a, err)
				}
			}
		})
	}
}

// SPEC-0009 AC-25, D46: two parallel confirmations of one link — exactly
// one changes the address, the other is token_invalid.
// AC: SPEC-0009 AC-25
func TestAttackEmailChangeParallelConfirms(t *testing.T) {
	w := newMfaWorld(t)
	ctx := context.Background()
	u := w.p.CreateUser("mail-finn", false)
	if err := w.p.App.Auth.RequestEmailChange(ctx, w.sudo(u), "finn@parallel.test", testClient); err != nil {
		t.Fatal(err)
	}
	tok := w.emailToken(u.ID)
	fn, ready, release := pauseHook(auth.HookEmailChangeLocked)
	w.p.App.Auth.Hooks.Set(fn)
	errs := make(chan error, 2)
	go func() { errs <- w.p.App.Auth.ConfirmEmailChange(ctx, tok, testClient) }()
	paneltest.Wait(t, ready)
	go func() { errs <- w.p.App.Auth.ConfirmEmailChange(ctx, tok, testClient) }()
	w.p.WaitReadyOrBlocked(t, nil)
	close(release)
	var ok, invalid int
	for range 2 {
		switch err := <-errs; {
		case err == nil:
			ok++
		case problemCode(err) == apierrors.TokenInvalid:
			invalid++
		default:
			t.Fatal(err)
		}
	}
	if ok != 1 || invalid != 1 {
		t.Fatalf("%d succeeded, %d refused", ok, invalid)
	}
}

// pauseHook blocks the first run of point until release closes.
func pauseHook(point string) (fn func(context.Context, string), ready, release chan struct{}) {
	ready, release = make(chan struct{}), make(chan struct{})
	var once sync.Once
	return func(_ context.Context, p string) {
		if p != point {
			return
		}
		first := false
		once.Do(func() { first = true })
		if first {
			close(ready)
			<-release
		}
	}, ready, release
}

// deletionFixtures gives u an API key, a passkey, an identity, a
// membership on serverID, an idempotency key and a backup download row
// (the two D96 foreign keys).
func deletionFixtures(t *testing.T, p *paneltest.Panel, u paneltest.User, serverID string) {
	t.Helper()
	ctx := context.Background()
	idp := ids.New(ids.IdentityProvider)
	for _, q := range []struct {
		sql  string
		args []any
	}{
		{`INSERT INTO auth.api_keys (id, kind, user_id, prefix, key_sha256, description, created_at)
			VALUES ($1, 'account', $2, 'abcdefgh', sha256('k'::bytea), 'deletion', now())`, []any{ids.New(ids.Key), u.ID}},
		{`INSERT INTO auth.passkeys (id, user_id, credential_id, public_key, sign_count, backup_eligible, backup_state, aaguid, name, created_at)
			VALUES ($1, $2, '\x0102', '\x01', 0, false, false, $3, 'Key', now())`, []any{ids.New(ids.Passkey), u.ID, make([]byte, 16)}},
		{`INSERT INTO auth.identity_providers (id, kind, name, created_at, updated_at) VALUES ($1, 'github', 'GitHub', now(), now())`, []any{idp}},
		{`INSERT INTO auth.identities (id, user_id, idp_id, issuer, subject, created_at) VALUES ($1, $2, $3, 'github.com', '42', now())`, []any{ids.New(ids.Identity), u.ID, idp}},
		{`INSERT INTO authz.subusers (id, server_id, user_id, permissions, created_at, updated_at) VALUES ($1, $2, $3, '{server.console.read}', now(), now())`,
			[]any{ids.New(ids.Subuser), serverID, u.ID}},
		{`INSERT INTO servers.idempotency_keys (caller_id, key, request_sha256, created_at) VALUES ($1, 'k1', sha256('r'::bytea), now())`, []any{u.ID}},
	} {
		if _, err := p.Pool.Exec(ctx, q.sql, q.args...); err != nil {
			t.Fatal(err)
		}
	}
	// A download row needs a backup, a repository and a target; the row
	// only has to reference the user, so its other foreign keys are not
	// checked for this one insert (superuser, replica role).
	conn, err := p.Pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	if _, err := conn.Exec(ctx, "SET session_replication_role = replica"); err != nil {
		t.Fatal(err)
	}
	_, err = conn.Exec(ctx, `INSERT INTO backups.downloads (id, backup_id, user_id, token_jti, expires_at, state, created_at)
		VALUES ('bdl_deletion', 'bkp_none', $1, 'jti-deletion', now() + interval '1 hour', 'ready', now())`, u.ID)
	if _, rerr := conn.Exec(ctx, "RESET session_replication_role"); rerr != nil {
		t.Fatal(rerr)
	}
	if err != nil {
		t.Fatal(err)
	}
}

func countRows(t *testing.T, p *paneltest.Panel, sql string, args ...any) int {
	t.Helper()
	var n int
	if err := p.Pool.QueryRow(context.Background(), sql, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func deleteWith(w *mfaWorld, s auth.Session, password string) error {
	in := auth.DeleteAccountInput{Session: s, Client: testClient}
	if password != "" {
		in.Password, in.HasPassword = secret.New(password), true
	}
	return w.p.App.Auth.DeleteAccount(context.Background(), in)
}

// SPEC-0009 AC-11, D26, D96, S-03: deletion needs sudo and the password
// re-entered (422 without it, invalid_credentials when wrong); an owner of
// servers is refused (409 account_owns_servers); a deletion removes the
// API keys, passkeys, identities, sessions, tickets and memberships, also
// with idempotency and download rows (D96), records account:delete,
// revokes per membership server and the user (RevokeUser), and keeps the
// activity rows with the actor ID.
// AC: SPEC-0009 AC-11
func TestAttackAccountDeletion(t *testing.T) {
	w := newMfaWorld(t)
	ctx := context.Background()
	root := w.p.CreateUser("del-root", true)
	owner := w.p.CreateUser("del-owner", false)
	u := w.p.CreateUser("del-gina", false)
	node := w.p.EnrollNode("deletion")
	node.MustHello(t)
	serverID, _ := w.p.CreateServer(w.p.Login(root), node.NodeID, owner.ID)
	// The sessions first: the fixture passkey makes later password logins
	// mfa_pending.
	plain, _ := w.session(u)
	_, otherTok := w.session(u)
	s := w.sudo(u)
	deletionFixtures(t, w.p, u, serverID)

	wantCode(t, deleteWith(w, plain, u.Password), apierrors.SudoRequired)
	wantCode(t, deleteWith(w, s, ""), apierrors.ValidationFailed)
	wantCode(t, deleteWith(w, s, "not the password"), apierrors.InvalidCredentials)
	wantCode(t, deleteWith(w, w.sudo(owner), owner.Password), apierrors.AccountOwnsServers)

	var generation int64
	if err := w.p.Pool.QueryRow(ctx, "SELECT grant_generation FROM servers.servers WHERE id = $1", serverID).Scan(&generation); err != nil {
		t.Fatal(err)
	}
	head := revocationHead(t, w.p)
	if err := deleteWith(w, s, u.Password); err != nil {
		t.Fatal(err)
	}
	for _, table := range []string{"auth.users WHERE id", "auth.sessions WHERE user_id", "auth.api_keys WHERE user_id", "auth.passkeys WHERE user_id",
		"auth.identities WHERE user_id", "auth.tickets WHERE user_id", "authz.subusers WHERE user_id", "servers.idempotency_keys WHERE caller_id",
		"backups.downloads WHERE user_id"} {
		if n := countRows(t, w.p, "SELECT count(*) FROM "+table+" = $1", u.ID); n != 0 {
			t.Errorf("%s: %d rows left", table, n)
		}
	}
	if _, err := authenticate(t, w.p, otherTok); err == nil {
		t.Fatal("a session survived the deletion")
	}
	if !userRevoked(t, w.p, u.ID, 2, head) {
		t.Fatal("no RevokeUser entry")
	}
	var after int64
	if err := w.p.Pool.QueryRow(ctx, "SELECT grant_generation FROM servers.servers WHERE id = $1", serverID).Scan(&after); err != nil || after <= generation {
		t.Fatalf("grant generation %d -> %d (%v): no server revocation for the membership", generation, after, err)
	}
	if n := countRows(t, w.p, "SELECT count(*) FROM authz.revocation_log WHERE kind = 'server' AND server_id = $1 AND seq > $2", serverID, head); n != 1 {
		t.Fatalf("%d server revocations", n)
	}
	evs := w.rec.Events(t, activity.AccountDelete)
	if len(evs) != 1 || evs[0].Actor.ID == nil || *evs[0].Actor.ID != u.ID {
		t.Fatalf("delete events %+v", evs)
	}
	if n := countRows(t, w.p, "SELECT count(*) FROM activity.events WHERE actor_id = $1", u.ID); n == 0 {
		t.Fatal("the activity rows of the deleted user are gone")
	}
	// The owner and the root are untouched.
	if n := countRows(t, w.p, "SELECT count(*) FROM auth.users WHERE id IN ($1, $2)", owner.ID, root.ID); n != 2 {
		t.Fatalf("%d other users left", n)
	}
}

// SPEC-0009 AC-11, D65, D70, coordinator requirement: the last usable root
// admin cannot delete itself (409 last_root_admin); with a second usable
// root one of two concurrent self-deletions of the two roots wins and the
// other is refused, so exactly one root survives.
// AC: SPEC-0009 AC-11
func TestAttackAccountDeletionRootGuard(t *testing.T) {
	w := newMfaWorld(t)
	a := w.p.CreateUser("del-root-a", true)
	wantCode(t, deleteWith(w, w.sudo(a), a.Password), apierrors.LastRootAdmin)
	b := w.p.CreateUser("del-root-b", true)
	sa, sb := w.sudo(a), w.sudo(b)
	errs := make(chan error, 2)
	// Independent sources reach the root guard concurrently; a shared
	// source is separately refused by password admission (TASK-0185).
	remove := func(s auth.Session, password, ip string) error {
		client := testClient
		client.IP = netip.MustParseAddr(ip)
		return w.p.App.Auth.DeleteAccount(context.Background(), auth.DeleteAccountInput{
			Session: s, Client: client, Password: secret.New(password), HasPassword: true,
		})
	}
	go func() { errs <- remove(sa, a.Password, "192.0.2.230") }()
	go func() { errs <- remove(sb, b.Password, "192.0.2.231") }()
	var ok, refused int
	for range 2 {
		switch err := <-errs; {
		case err == nil:
			ok++
		case problemCode(err) == apierrors.LastRootAdmin:
			refused++
		default:
			t.Fatal(err)
		}
	}
	if ok != 1 || refused != 1 {
		t.Fatalf("%d deleted, %d refused", ok, refused)
	}
	if n := countRows(t, w.p, "SELECT count(*) FROM auth.users WHERE root_admin"); n != 1 {
		t.Fatalf("%d roots left", n)
	}
}

// SPEC-0009 D88, D92, coordinator requirement: with auth.password_login
// disabled the password is refused as a re-entry (403 mfa_required, as a
// password sudo) and the sudo ticket alone authorizes (it came from a
// non-password method); a passwordless account deletes with the sudo
// ticket alone under both values, and a password in its body is
// invalid_credentials (enabled) or refused (disabled).
func TestAttackAccountDeletionWithoutPasswordLogin(t *testing.T) {
	for _, passwordLogin := range []bool{true, false} {
		w := newMfaWorld(t)
		ctx := context.Background()
		policy := func(on bool) {
			w.p.App.Auth.SetPolicy(func(context.Context, db.DBTX) (auth.Policy, error) {
				return auth.Policy{MfaRequired: auth.MfaRequiredNone, PasswordLogin: on}, nil
			})
		}
		// A passwordless account (D88): a session and a sudo ticket through
		// the sudo entry of a non-password method (GrantSudo, as the IdP,
		// passkey and email-code methods do).
		idpOnly := passwordlessSudo(t, w.p, "del-idp-only")
		policy(passwordLogin)
		if passwordLogin {
			wantCode(t, deleteWith(w, idpOnly, "anything"), apierrors.InvalidCredentials)
		} else {
			wantCode(t, deleteWith(w, idpOnly, "anything"), apierrors.MfaRequired)
		}
		if err := deleteWith(w, idpOnly, ""); err != nil {
			t.Fatalf("password_login=%v: passwordless deletion: %v", passwordLogin, err)
		}
		if n := countRows(t, w.p, "SELECT count(*) FROM auth.users WHERE id = $1", idpOnly.User.ID); n != 0 {
			t.Fatal("passwordless account not deleted")
		}
		if passwordLogin {
			continue
		}
		// A user with a password while password login is off.
		u := w.p.CreateUser("del-hanna", false)
		policy(true)
		s := w.sudo(u)
		policy(false)
		wantCode(t, deleteWith(w, s, u.Password), apierrors.MfaRequired)
		if _, err := w.p.App.Auth.EnterSudoPassword(ctx, s, secret.New(u.Password), testClient); problemCode(err) != apierrors.MfaRequired {
			t.Fatalf("password sudo with password login off: %v", err)
		}
		if err := deleteWith(w, s, ""); err != nil {
			t.Fatalf("sudo-only deletion with password login off: %v", err)
		}
	}
}

// passwordlessSudo creates a passwordless account with an authenticated
// session in sudo mode (the identity-provider path of D64: no password).
func passwordlessSudo(t *testing.T, p *paneltest.Panel, name string) auth.Session {
	t.Helper()
	ctx := context.Background()
	var token secret.Secret
	if err := db.InTx(ctx, p.Pool, func(tx pgx.Tx) error {
		u, err := p.App.Auth.CreateUserPasswordless(ctx, tx, auth.PasswordlessUser{
			Username: name, Email: name + "@example.test", Source: auth.SourceCLI, Actor: activity.Actor{Kind: activity.SystemActor},
		})
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, "UPDATE auth.users SET setup_pending = false WHERE id = $1", u.ID); err != nil {
			return err
		}
		res, err := p.App.Auth.EstablishSession(ctx, tx, auth.EstablishInput{
			User: u, Method: auth.MethodGitHub, Satisfied: auth.FactorSet{auth.SatisfiedIdentity}, Client: testClient, AuthVersion: 1,
		})
		if err != nil {
			return err
		}
		token = res.Token
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	// Sudo through a non-password method (GrantSudo, as the IdP, passkey
	// and email-code sudo methods call it).
	sess := mustAuthenticate(t, p, token)
	if err := db.InTx(ctx, p.Pool, func(tx pgx.Tx) error {
		g, err := p.App.Auth.GrantSudo(ctx, tx, sess, auth.MethodGitHub, testClient, 0)
		if err != nil {
			return err
		}
		token = g.Token
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return mustAuthenticate(t, p, token)
}

// SPEC-0009 D26, D47, D92, coordinator requirement: a user-verified passkey
// assertion of a sudo challenge re-enters for a deletion while password
// login is switched off (the password is refused): a corrupt assertion is
// challenge_invalid and spends the challenge, a challenge of another
// session is refused, a valid one deletes the account and its passkey.
func TestAttackAccountDeletionPasskeyReentry(t *testing.T) {
	w := newPkWorld(t)
	ctx := context.Background()
	u := w.p.CreateUser("del-ivo", false)
	cred, _, _ := w.enrollPasskey(u)
	g, err := w.passkeySudo(w.authed(cred), cred, webauthntest.Tweak{})
	if err != nil {
		t.Fatal(err)
	}
	s := mustAuthenticate(t, w.p, g.Token)
	w.p.App.Auth.SetPolicy(func(context.Context, db.DBTX) (auth.Policy, error) {
		return auth.Policy{MfaRequired: auth.MfaRequiredNone, PasswordLogin: false}, nil
	})
	wantCode(t, deleteWith(w.mfaWorld, s, u.Password), apierrors.MfaRequired)
	assertion := func(on auth.Session, tw webauthntest.Tweak) (string, []byte) {
		t.Helper()
		o, err := w.p.App.Auth.BeginSudoPasskey(ctx, on, w.browser, testClient)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := w.a.Get(o.Request, cred, tw)
		if err != nil {
			t.Fatal(err)
		}
		return o.ChallengeID, mustJSON(t, resp)
	}
	del := func(id string, raw []byte) error {
		return w.p.App.Auth.DeleteAccount(ctx, auth.DeleteAccountInput{
			Session: s, HasPasskey: true, ChallengeID: id, Credential: raw, Browser: w.browser, Client: testClient,
		})
	}
	id, raw := assertion(s, webauthntest.Tweak{CorruptSignature: true})
	wantCode(t, del(id, raw), apierrors.ChallengeInvalid)
	wantCode(t, del(id, raw), apierrors.ChallengeInvalid) // spent
	otherSess := w.authed(cred)
	id, raw = assertion(otherSess, webauthntest.Tweak{})
	wantCode(t, del(id, raw), apierrors.ChallengeInvalid)
	id, raw = assertion(s, webauthntest.Tweak{})
	if err := del(id, raw); err != nil {
		t.Fatal(err)
	}
	if n := countRows(t, w.p, "SELECT count(*) FROM auth.users WHERE id = $1", u.ID) + countRows(t, w.p, "SELECT count(*) FROM auth.passkeys WHERE user_id = $1", u.ID); n != 0 {
		t.Fatal("account or passkey left")
	}
}
