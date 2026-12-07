package http_test

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/halvo/halvo/gen/activity"
	"github.com/halvo/halvo/internal/panel/auth"
	"github.com/halvo/halvo/internal/panel/auth/authfake"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/settings"
)

const flowPassword = "a passphrase set through a mailed link"

func pendingUser(t *testing.T, p *paneltest.Panel, name string) auth.User {
	t.Helper()
	var u auth.User
	if err := db.InTx(context.Background(), p.Pool, func(tx pgx.Tx) error {
		var err error
		u, err = p.App.Auth.CreateUserPasswordless(context.Background(), tx, auth.PasswordlessUser{
			Username: name, Email: name + "@example.test", Source: auth.SourceCLI, Actor: activity.Actor{Kind: activity.SystemActor},
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return u
}

func post(p *paneltest.Panel, path string, body any, cookie string) paneltest.Response {
	return p.Do(paneltest.Request{Method: http.MethodPost, Path: path, Body: body, Cookie: cookie})
}

// shape is what an observer of an answer sees: status, body and every
// header except Date.
func shape(r paneltest.Response) string {
	var keys []string
	for k, v := range r.Header {
		if k != "Date" {
			keys = append(keys, k+"="+strings.Join(v, ","))
		}
	}
	slices.Sort(keys)
	return strconv.Itoa(r.Status) + "|" + string(r.Body) + "|" + strings.Join(keys, ";")
}

// SPEC-0008 AC-07, AC-20, S-09 / T-B06: reset and setup resend answer a
// known, an unknown, a setup-pending and a set-up email with the identical
// empty 202 after the same 300 ms floor (timing seam: the recorded floor
// wait), also while mail is not configured; a malformed body and a spent
// limit wait for the floor too.
// AC: SPEC-0008 AC-07
// AC: SPEC-0008 AC-20
func TestAttackMailRequestsIdentical(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	_, m := authfake.Install(p)
	known := p.CreateUser("known", false)
	pending := pendingUser(t, p, "pending")
	for _, path := range []string{"/api/client/auth/password-reset", "/api/client/auth/account-setup/resend"} {
		var want string
		for i, email := range []string{known.Email, "nobody@example.test", pending.Email, "ANOTHER.one@example.test"} {
			if i == 3 {
				m.SetConfigured(false)
			}
			_ = p.Waits.Take()
			res := post(p, path, map[string]string{"email": email}, "")
			if res.Status != http.StatusAccepted || len(res.Body) != 0 {
				t.Fatalf("%s %s: %d %s", path, email, res.Status, res.Body)
			}
			if waits := p.Waits.Take(); len(waits) != 1 || waits[0] != auth.ResponseFloor {
				t.Fatalf("%s %s: floor waits %v", path, email, waits)
			}
			if want == "" {
				want = shape(res)
			} else if got := shape(res); got != want {
				t.Fatalf("%s %s answers %q, want %q", path, email, got, want)
			}
		}
		m.SetConfigured(true)
		for _, body := range []any{"{", map[string]any{"email": 7}, map[string]string{"email": "x", "extra": "y"}, map[string]string{"email": "no-at-sign"}} {
			_ = p.Waits.Take()
			res := post(p, path, body, "")
			if res.Status != http.StatusBadRequest && res.Status != http.StatusUnprocessableEntity {
				t.Fatalf("%s %v: %d %s", path, body, res.Status, res.Body)
			}
			if waits := p.Waits.Take(); len(waits) != 1 {
				t.Fatalf("%s %v: floor waits %v", path, body, waits)
			}
		}
	}
	// A spent per-email limit is 429 with Retry-After for a known and an
	// unknown email alike, after the floor.
	for _, email := range []string{known.Email, "nobody@example.test"} {
		for range auth.ResetPerEmail {
			post(p, "/api/client/auth/password-reset", map[string]string{"email": email}, "")
		}
	}
	_ = p.Waits.Take()
	a := post(p, "/api/client/auth/password-reset", map[string]string{"email": known.Email}, "")
	b := post(p, "/api/client/auth/password-reset", map[string]string{"email": "nobody@example.test"}, "")
	if a.Status != http.StatusTooManyRequests || a.Code() != "rate_limited" || a.Header.Get("Retry-After") == "" || shape(a) != shape(b) {
		t.Fatalf("spent limit: %d %s / %d %s", a.Status, a.Body, b.Status, b.Body)
	}
	if waits := p.Waits.Take(); len(waits) != 2 {
		t.Fatalf("floor waits of limited answers %v", waits)
	}
}

// SPEC-0008 AC-07, AC-08 (HTTP): confirm and setup answer 204 and set the
// password; an invalid token is 401 token_invalid, a weak password 422.
// AC: SPEC-0008 AC-07
// AC: SPEC-0008 AC-08
func TestTokenEndpoints(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	_, m := authfake.Install(p)
	u := p.CreateUser("resetter", false)
	if res := post(p, "/api/client/auth/password-reset", map[string]string{"email": u.Email}, ""); res.Status != http.StatusAccepted {
		t.Fatal(res.Status)
	}
	tok := m.Last(t, auth.TemplatePasswordReset, u.ID).Token.Reveal()
	if res := post(p, "/api/client/auth/password-reset/confirm", map[string]string{"token": tok, "password": "short"}, ""); res.Status != http.StatusUnprocessableEntity {
		t.Fatalf("weak password: %d %s", res.Status, res.Body)
	}
	res := post(p, "/api/client/auth/password-reset/confirm", map[string]string{"token": tok, "password": flowPassword}, "")
	if res.Status != http.StatusNoContent || res.Header.Get("Cache-Control") != "no-store" {
		t.Fatalf("confirm: %d %s", res.Status, res.Body)
	}
	u.Password = flowPassword
	p.Login(u)
	if res := post(p, "/api/client/auth/password-reset/confirm", map[string]string{"token": tok, "password": flowPassword}, ""); res.Status != http.StatusUnauthorized || res.Code() != "token_invalid" {
		t.Fatalf("reuse: %d %s", res.Status, res.Body)
	}
	n := pendingUser(t, p, "setupper")
	stok := m.Last(t, auth.TemplateAccountSetup, n.ID).Token.Reveal()
	if res := post(p, "/api/client/auth/account-setup", map[string]string{"token": stok, "password": flowPassword}, ""); res.Status != http.StatusNoContent {
		t.Fatalf("setup: %d %s", res.Status, res.Body)
	}
	p.Login(paneltest.User{Username: n.Username, Password: flowPassword})
}

// SPEC-0008 AC-20, T-M01: forged, truncated, padded, kind-swapped and
// oversized tokens are refused without side effects and without a 5xx; no
// token reaches a log line.
// AC: SPEC-0008 AC-20
func TestAttackOneTimeTokenForgery(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	_, m := authfake.Install(p)
	u := p.CreateUser("target", false)
	post(p, "/api/client/auth/password-reset", map[string]string{"email": u.Email}, "")
	real := m.Last(t, auth.TemplatePasswordReset, u.ID).Token.Reveal()
	var random [32]byte
	_, _ = rand.Read(random[:])
	forged := []string{
		base64.RawURLEncoding.EncodeToString(random[:]),
		real[:42], real + "A", real[:42] + "=", strings.ToUpper(real), real[:42] + "é",
		strings.Repeat("A", 128), "../../etc/passwd", "' OR 1=1 --",
	}
	for _, path := range []string{"/api/client/auth/password-reset/confirm", "/api/client/auth/account-setup"} {
		for _, tok := range append(forged, real) {
			if path == "/api/client/auth/password-reset/confirm" && tok == real {
				continue
			}
			res := post(p, path, map[string]string{"token": tok, "password": flowPassword}, "")
			if res.Status != http.StatusUnauthorized || res.Code() != "token_invalid" {
				t.Fatalf("%s %q: %d %s", path, tok, res.Status, res.Body)
			}
		}
		for _, body := range []any{map[string]string{"token": "", "password": flowPassword}, map[string]string{"token": strings.Repeat("A", 129), "password": flowPassword},
			map[string]string{"token": "a\x00b", "password": flowPassword}, map[string]string{"token": real}, map[string]any{"token": real, "password": flowPassword, "user_id": u.ID}} {
			if res := post(p, path, body, ""); res.Status != http.StatusUnprocessableEntity && res.Status != http.StatusBadRequest {
				t.Fatalf("%s %v: %d %s", path, body, res.Status, res.Body)
			}
		}
	}
	if st := stateFor(t, p, u.ID); st.authVersion != 1 {
		t.Fatalf("a forged token changed the account: %+v", st)
	}
	if res := post(p, "/api/client/auth/password-reset/confirm", map[string]string{"token": real, "password": flowPassword}, ""); res.Status != http.StatusNoContent {
		t.Fatalf("the real token after the forgeries: %d %s", res.Status, res.Body)
	}
	if strings.Contains(p.Logs.String(), real) || strings.Contains(p.Logs.String(), flowPassword) {
		t.Fatal("a token or password reached the log")
	}
}

func stateFor(t *testing.T, p *paneltest.Panel, userID string) revState {
	t.Helper()
	return state(t, p, userID)
}

// SPEC-0008 AC-20 (D47 admin route): admin.users.setup required; 404 for
// an unknown user, 409 user_not_setup_pending, 409 mail_not_configured,
// 5 per user per hour; success is 202 {} with a new account_setup mail
// (the older token invalidated) and admin:user.setup-resend recorded.
// AC: SPEC-0008 AC-20
func TestAdminResendAccountSetup(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	rec, m := authfake.Install(p)
	root := p.CreateUser("root", true)
	plain := p.CreateUser("plain", false)
	rootCookie, plainCookie := p.Login(root), p.Login(plain)
	n := pendingUser(t, p, "invitee")
	path := "/api/application/users/" + n.ID + "/account-setup/resend"
	first := m.Last(t, auth.TemplateAccountSetup, n.ID)

	if res := post(p, path, nil, plainCookie); res.Status != http.StatusForbidden {
		t.Fatalf("non-admin: %d %s", res.Status, res.Body)
	}
	if res := post(p, path, nil, ""); res.Status != http.StatusUnauthorized {
		t.Fatalf("anonymous: %d", res.Status)
	}
	res := post(p, path, nil, rootCookie)
	if res.Status != http.StatusAccepted || strings.TrimSpace(string(res.Body)) != "{}" {
		t.Fatalf("resend: %d %s", res.Status, res.Body)
	}
	second := m.Last(t, auth.TemplateAccountSetup, n.ID)
	if second.Token.Reveal() == first.Token.Reveal() {
		t.Fatal("no new token")
	}
	if res := post(p, "/api/client/auth/account-setup", map[string]string{"token": first.Token.Reveal(), "password": flowPassword}, ""); res.Code() != "token_invalid" {
		t.Fatalf("older token after the admin resend: %d %s", res.Status, res.Body)
	}
	ev := rec.Events(t, activity.AdminUserSetupResend)
	if len(ev) != 1 || ev[0].Subject("user") != n.ID || ev[0].Actor.ID == nil || *ev[0].Actor.ID != root.ID || !ev[0].Actor.IsAdmin {
		t.Fatalf("admin:user.setup-resend %+v", ev)
	}
	if res := post(p, "/api/application/users/"+plain.ID+"/account-setup/resend", nil, rootCookie); res.Status != http.StatusConflict || res.Code() != "user_not_setup_pending" {
		t.Fatalf("set-up account: %d %s", res.Status, res.Body)
	}
	if res := post(p, "/api/application/users/usr_00000000000000000000000000/account-setup/resend", nil, rootCookie); res.Status != http.StatusNotFound {
		t.Fatalf("unknown user: %d %s", res.Status, res.Body)
	}
	m.SetConfigured(false)
	if res := post(p, path, nil, rootCookie); res.Status != http.StatusConflict || res.Code() != "mail_not_configured" {
		t.Fatalf("mail not configured: %d %s", res.Status, res.Body)
	}
	m.SetConfigured(true)
	for i := 1; i < auth.AdminResendPerUser; i++ {
		if res := post(p, path, nil, rootCookie); res.Status != http.StatusAccepted {
			t.Fatalf("resend #%d: %d %s", i+1, res.Status, res.Body)
		}
	}
	if res := post(p, path, nil, rootCookie); res.Status != http.StatusTooManyRequests || res.Code() != "rate_limited" {
		t.Fatalf("over the limit: %d %s", res.Status, res.Body)
	}
	if got := len(rec.Events(t, activity.AdminUserSetupResend)); got != auth.AdminResendPerUser {
		t.Fatalf("%d resend events, want %d", got, auth.AdminResendPerUser)
	}
	// The newest token sets the account up.
	if res := post(p, "/api/client/auth/account-setup", map[string]string{"token": m.Last(t, auth.TemplateAccountSetup, n.ID).Token.Reveal(), "password": flowPassword}, ""); res.Status != http.StatusNoContent {
		t.Fatalf("setup with the newest token: %d %s", res.Status, res.Body)
	}
}

// SPEC-0008 D61, S-09 / T-B06 (review F1): a known account and an unknown
// one do equal work, so the response floor hides it. The fake mailer
// spends 40 ms of the test clock per enqueue; every case (eligible,
// unknown, wrong state, mail not configured) must wait exactly the floor
// minus that work, and report the same counted work: tokens, statements
// on the request's transaction (mailer and Recorder included), enqueues
// and records. A path that skips the decoy work waits longer or counts
// fewer statements and fails here. Work longer than the floor leaves no
// wait at all on either path: the floor then hides nothing, and only the
// equal work does. The mails and events go through the real outbox and
// Recorder (authfake wraps them). The real EnqueueAuth cancels the
// recipient's older pending mail of the template, which costs one more
// statement for an eligible account that still has one (a decoy never
// does): the measured requests start with every older mail delivered, and
// the residual is pinned at exactly one statement and an unchanged answer.
func TestAttackMailRequestsEqualWork(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	_, m := authfake.Install(p)
	var works []auth.FlowWork
	p.App.Auth.SetFlowObserver(func(w auth.FlowWork) { works = append(works, w) })
	known := p.CreateUser("known", false)
	pending := pendingUser(t, p, "pending")
	const work = 40 * time.Millisecond
	type tcase struct {
		name, email string
		configured  bool
	}
	flows := []struct {
		path, flow string
		cases      []tcase
	}{
		{"/api/client/auth/password-reset", auth.FlowPasswordReset, []tcase{
			{"eligible (set up)", known.Email, true}, {"unknown", "nobody@example.test", true},
			{"setup pending", pending.Email, true}, {"eligible, mail not configured", known.Email, false},
		}},
		{"/api/client/auth/account-setup/resend", auth.FlowSetupResend, []tcase{
			{"eligible (setup pending)", pending.Email, true}, {"unknown", "nobody@example.test", true},
			{"set up", known.Email, true}, {"eligible, mail not configured", pending.Email, false},
		}},
	}
	for _, f := range flows {
		var want *auth.FlowWork
		for _, c := range f.cases {
			clearRates(t, p)
			deliverMails(t, p)
			m.SetConfigured(c.configured)
			m.SetWork(work)
			_ = p.Waits.Take()
			works = nil
			if res := post(p, f.path, map[string]string{"email": c.email}, ""); res.Status != http.StatusAccepted {
				t.Fatalf("%s %s: %d %s", f.path, c.name, res.Status, res.Body)
			}
			if waits := p.Waits.Take(); len(waits) != 1 || waits[0] != auth.ResponseFloor-work {
				t.Fatalf("%s %s: floor waits %v, want [%v]: the work is not equal", f.path, c.name, waits, auth.ResponseFloor-work)
			}
			if len(works) != 1 || works[0].Flow != f.flow || works[0].Tokens != 1 || works[0].Enqueues != 1 || works[0].Statements == 0 {
				t.Fatalf("%s %s: work %+v", f.path, c.name, works)
			}
			if want == nil {
				want = &works[0]
			} else if works[0] != *want {
				t.Fatalf("%s %s: work %+v, want %+v (the eligible account's)", f.path, c.name, works[0], *want)
			}
			// Work longer than the floor: no wait on any path.
			clearRates(t, p)
			m.SetWork(auth.ResponseFloor + work)
			_ = p.Waits.Take()
			post(p, f.path, map[string]string{"email": c.email}, "")
			if waits := p.Waits.Take(); len(waits) != 0 {
				t.Fatalf("%s %s: work beyond the floor still waits %v", f.path, c.name, waits)
			}
		}
		if f.flow == auth.FlowPasswordReset && want.Records != 1 || f.flow == auth.FlowSetupResend && want.Records != 0 {
			t.Fatalf("%s: records %+v", f.path, want)
		}
		// Residual: the eligible account with an older pending mail.
		clearRates(t, p)
		deliverMails(t, p)
		m.SetConfigured(true)
		m.SetWork(work)
		post(p, f.path, map[string]string{"email": f.cases[0].email}, "")
		_ = p.Waits.Take()
		works = nil
		if res := post(p, f.path, map[string]string{"email": f.cases[0].email}, ""); res.Status != http.StatusAccepted || len(res.Body) != 0 {
			t.Fatalf("%s with an older pending mail: %d %s", f.path, res.Status, res.Body)
		}
		if waits := p.Waits.Take(); len(waits) != 1 || waits[0] != auth.ResponseFloor-work {
			t.Fatalf("%s with an older pending mail: floor waits %v", f.path, waits)
		}
		residual := *want
		residual.Statements++
		if len(works) != 1 || works[0] != residual {
			t.Fatalf("%s with an older pending mail: work %+v, want %+v (one cancel statement more)", f.path, works, residual)
		}
	}
	m.SetConfigured(true)
	m.SetWork(0)
}

// SPEC-0008 D61 (review F3): a failing mail enqueue for a known account
// answers exactly like an unknown email (identical empty 202 after the
// floor), is logged, and leaves no token, mail or event behind.
func TestMailEnqueueFailureAnswersLikeUnknown(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	rec, m := authfake.Install(p)
	known := p.CreateUser("known", false)
	pending := pendingUser(t, p, "pending")
	for _, c := range []struct{ path, email, unknown string }{
		{"/api/client/auth/password-reset", known.Email, "nobody@example.test"},
		{"/api/client/auth/account-setup/resend", pending.Email, "nobody-else@example.test"},
	} {
		clearRates(t, p)
		_ = p.Waits.Take()
		mails, events := len(m.Mails(t, "")), len(rec.Events(t, ""))
		unknown := post(p, c.path, map[string]string{"email": c.unknown}, "")
		m.FailNext()
		failed := post(p, c.path, map[string]string{"email": c.email}, "")
		if failed.Status != http.StatusAccepted || shape(failed) != shape(unknown) {
			t.Fatalf("%s with a failing enqueue: %d %s, want the unknown email's %d %s", c.path, failed.Status, failed.Body, unknown.Status, unknown.Body)
		}
		if waits := p.Waits.Take(); len(waits) != 2 || waits[0] != waits[1] {
			t.Fatalf("%s: floor waits %v", c.path, waits)
		}
		if len(m.Mails(t, "")) != mails || len(rec.Events(t, "")) != events {
			t.Fatalf("%s: a failed enqueue left a mail or an event", c.path)
		}
		if !strings.Contains(p.Logs.String(), "mail request failed and was rolled back") {
			t.Fatalf("%s: the failure was not logged", c.path)
		}
	}
	var open int
	if err := p.Pool.QueryRow(context.Background(), `SELECT count(*) FROM auth.one_time_tokens
		WHERE used_at IS NULL AND user_id = $1`, known.ID).Scan(&open); err != nil || open != 0 {
		t.Fatalf("a failed reset left %d open tokens (%v)", open, err)
	}
	// The next request works.
	if res := post(p, "/api/client/auth/password-reset", map[string]string{"email": known.Email}, ""); res.Status != http.StatusAccepted {
		t.Fatal(res.Status)
	}
	m.Last(t, auth.TemplatePasswordReset, known.ID)
}

// deliverMails marks every pending outbox mail as sent, as the delivery
// job would.
func deliverMails(t *testing.T, p *paneltest.Panel) {
	t.Helper()
	if _, err := p.Pool.Exec(context.Background(), "UPDATE mail.outbox SET state = 'sent', sent_at = now() WHERE state = 'pending'"); err != nil {
		t.Fatal(err)
	}
}

// clearRates empties the rate counters (the limits have their own tests).
func clearRates(t *testing.T, p *paneltest.Panel) {
	t.Helper()
	if _, err := p.Pool.Exec(context.Background(), "DELETE FROM platform.rate_counters"); err != nil {
		t.Fatal(err)
	}
}

// SPEC-0008 D57, AC-07, AC-20: the panel's own wiring, without authfake. A
// reset with mail not configured queues nothing; once SMTP host and sender
// are set, the reset writes a pending password_reset outbox row whose
// token exists only encrypted in mail.auth_payloads (not in the row's data
// or the event), records account:password.reset-request in
// activity.events, and the decrypted token sets the password; the confirm
// records account:password.reset. A request for an unknown email leaves no
// outbox row and no event.
// AC: SPEC-0008 AC-07
// AC: SPEC-0008 AC-20
func TestRealMailAndRecorderWiring(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	ctx := context.Background()
	u := p.CreateUser("wired", false)
	count := func(q string, args ...any) int {
		t.Helper()
		var n int
		if err := p.Pool.QueryRow(ctx, q, args...).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	outbox := func() int { return count("SELECT count(*) FROM mail.outbox") }
	events := func(name string) int { return count("SELECT count(*) FROM activity.events WHERE event = $1", name) }
	if res := post(p, "/api/client/auth/password-reset", map[string]string{"email": u.Email}, ""); res.Status != http.StatusAccepted {
		t.Fatal(res.Status)
	}
	if outbox() != 0 || events(string(activity.AccountPasswordResetRequest)) != 0 {
		t.Fatal("a reset without configured mail queued or recorded something")
	}
	if _, err := p.App.Settings.Update(ctx, activity.Event{Actor: activity.Actor{Kind: activity.SystemActor}}, map[string]settings.Change{
		"mail.host": {Value: "smtp.example.test"}, "mail.from_address": {Value: "panel@example.test"},
	}); err != nil {
		t.Fatal(err)
	}
	for _, email := range []string{"nobody@example.test", u.Email} {
		if res := post(p, "/api/client/auth/password-reset", map[string]string{"email": email}, ""); res.Status != http.StatusAccepted || len(res.Body) != 0 {
			t.Fatalf("%s: %d %s", email, res.Status, res.Body)
		}
	}
	var id int64
	var template, state, data string
	var recipient *string
	if err := p.Pool.QueryRow(ctx, "SELECT id, template, state, recipient_user_id, data::text FROM mail.outbox").Scan(&id, &template, &state, &recipient, &data); err != nil {
		t.Fatalf("exactly one outbox row expected: %v", err)
	}
	if template != auth.TemplatePasswordReset || state != "pending" || recipient == nil || *recipient != u.ID {
		t.Fatalf("outbox row %d %s %s %v", id, template, state, recipient)
	}
	var sealed []byte
	if err := p.Pool.QueryRow(ctx, "SELECT ciphertext FROM mail.auth_payloads WHERE outbox_id = $1", id).Scan(&sealed); err != nil {
		t.Fatal(err)
	}
	tok, err := p.App.Mail.OpenPayload(id, sealed)
	if err != nil || tok.Len() != auth.OneTimeTokenLen {
		t.Fatalf("payload: %v", err)
	}
	if events(string(activity.AccountPasswordResetRequest)) != 1 {
		t.Fatal("account:password.reset-request not in activity.events")
	}
	var leaked int
	if err := p.Pool.QueryRow(ctx, `SELECT count(*) FROM activity.events e WHERE e::text LIKE '%' || $1 || '%'`, tok.Reveal()).Scan(&leaked); err != nil || leaked != 0 || strings.Contains(data, tok.Reveal()) {
		t.Fatalf("the token reached an event or the outbox data (%d, %v)", leaked, err)
	}
	if res := post(p, "/api/client/auth/password-reset/confirm", map[string]string{"token": tok.Reveal(), "password": flowPassword}, ""); res.Status != http.StatusNoContent {
		t.Fatalf("confirm with the decrypted token: %d %s", res.Status, res.Body)
	}
	if events(string(activity.AccountPasswordReset)) != 1 {
		t.Fatal("account:password.reset not in activity.events")
	}
	u.Password = flowPassword
	p.Login(u)
}
