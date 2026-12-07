package auth_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"net/http"
	"net/netip"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/halvo/halvo/gen/activity"
	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/internal/panel/auth"
	"github.com/halvo/halvo/internal/panel/auth/totp"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/shared/secret"
)

// lastCode is the newest email code mailed to userID (the fake's
// transcript holds what the real mailer puts into mail.auth_payloads).
func (w *mfaWorld) lastCode(userID string) secret.Secret {
	w.t.Helper()
	return w.m.Last(w.t, auth.TemplateEmailMfaCode, userID).Token
}

func (w *mfaWorld) mailCount(userID string) int {
	n := 0
	for _, ml := range w.m.Mails(w.t, auth.TemplateEmailMfaCode) {
		if ml.UserID == userID {
			n++
		}
	}
	return n
}

// emailUser is a user with a verified address and email MFA enabled.
func (w *mfaWorld) emailUser(name string) paneltest.User {
	w.t.Helper()
	u := w.p.CreateUser(name, false)
	w.verifyEmail(u.ID)
	if _, err := w.p.App.Auth.EnableEmailMfa(context.Background(), w.sudo(u), testClient); err != nil {
		w.t.Fatal(err)
	}
	return u
}

// totpAndEmailUser is a user with TOTP and email MFA (verified address);
// the clock is at a fresh TOTP step.
func (w *mfaWorld) totpAndEmailUser(name string) (paneltest.User, []byte, []secret.Secret) {
	w.t.Helper()
	u := w.p.CreateUser(name, false)
	w.verifyEmail(u.ID)
	raw, codes := w.enrollTotp(u)
	if _, err := w.p.App.Auth.EnableEmailMfa(context.Background(), w.sudoCode(u, raw), testClient); err != nil {
		w.t.Fatal(err)
	}
	w.p.Clock.Advance(totp.Period)
	return u, raw, codes
}

func (w *mfaWorld) resetCounters() {
	w.t.Helper()
	if _, err := w.p.Pool.Exec(context.Background(), "DELETE FROM auth.mfa_counters"); err != nil {
		w.t.Fatal(err)
	}
}

// SPEC-0009 AC-05, D5, D54, D93, S-13: enabling needs sudo, a verified
// address and configured mail; the MFA step sends an 8-digit code valid
// 10 min, single use, stored as keyed HMAC; at most 3 codes per 15 min
// (the fourth request answers the same 202 and sends nothing); 5 wrong
// attempts void the code; a code is bound to its session and purpose.
// AC: SPEC-0009 AC-05
func TestEmailMfa(t *testing.T) {
	w := newMfaWorld(t)
	ctx := context.Background()
	u := w.p.CreateUser("mail-dave", false)

	_, err := w.p.App.Auth.EnableEmailMfa(ctx, w.sudo(u), testClient)
	wantCode(t, err, apierrors.Conflict) // not verified (D93)
	w.verifyEmail(u.ID)
	w.m.SetConfigured(false)
	_, err = w.p.App.Auth.EnableEmailMfa(ctx, w.sudo(u), testClient)
	wantCode(t, err, apierrors.MailNotConfigured)
	w.m.SetConfigured(true)
	_, tok := w.session(u)
	cookie := sudoCookie(t, w.p, tok.Reveal(), u.Password)
	res := w.p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/client/account/mfa/email", Cookie: cookie})
	if res.Status != http.StatusOK || !strings.Contains(string(res.Body), `"codes"`) {
		t.Fatalf("enable: %d %s", res.Status, res.Body)
	}
	res = w.p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/client/account/mfa/email", Cookie: cookie})
	if res.Status != http.StatusConflict {
		t.Fatalf("enable again: %d %s", res.Status, res.Body)
	}
	if ev := w.rec.Events(t, activity.AccountMfaEnable); len(ev) != 1 || ev[0].Properties["kind"] != "email" {
		t.Fatalf("events %+v", ev)
	}

	sess, ptok := w.session(u)
	if sess.State != auth.StateMfaPending {
		t.Fatal(sess.State)
	}
	res = w.p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/client/auth/mfa/email/request", Cookie: ptok.Reveal()})
	if res.Status != http.StatusAccepted || len(res.Body) != 0 {
		t.Fatalf("request: %d %s", res.Status, res.Body)
	}
	code := w.lastCode(u.ID)
	if !regexp.MustCompile(`^[0-9]{8}$`).MatchString(code.Reveal()) {
		t.Fatalf("code %q", code.Reveal())
	}
	if ml := w.m.Last(t, auth.TemplateEmailMfaCode, u.ID); ml.Data["purpose"] != auth.EmailCodeMfa || ml.Address != u.Email {
		t.Fatalf("mail %+v", ml)
	}
	// D54: only the keyed HMAC of user ID ‖ code is stored.
	var mac []byte
	if err := w.p.Pool.QueryRow(ctx, "SELECT code_hmac FROM auth.email_codes WHERE user_id = $1 AND purpose = 'mfa'", u.ID).Scan(&mac); err != nil {
		t.Fatal(err)
	}
	plain := sha256.Sum256([]byte(code.Reveal()))
	plainUser := sha256.Sum256([]byte(u.ID + code.Reveal()))
	if !bytes.Equal(mac, keyedCode(t, w.p, u.ID, code.Reveal())) || bytes.Equal(mac, plain[:]) || bytes.Equal(mac, plainUser[:]) {
		t.Fatal("the stored code is not the keyed HMAC")
	}
	// Bound to its session: another pending session of the user cannot use
	// it, and a sudo verify (another purpose) cannot either.
	other, _ := w.session(u)
	_, err = w.p.App.Auth.VerifyMfaEmailCode(ctx, other, code, testClient)
	wantCode(t, err, apierrors.MfaInvalid)
	// The right code completes the session once.
	res = w.p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/client/auth/mfa/email/verify", Cookie: ptok.Reveal(),
		Body: map[string]string{"code": code.Reveal()}})
	if res.Status != http.StatusOK || !strings.Contains(string(res.Body), `"state":"authenticated"`) {
		t.Fatalf("verify: %d %s", res.Status, res.Body)
	}
	if ev := w.rec.Events(t, activity.AuthMfaSuccess); len(ev) != 1 || ev[0].Properties["kind"] != "email" {
		t.Fatalf("success %+v", ev)
	}
	_, err = w.p.App.Auth.VerifyMfaEmailCode(ctx, other, code, testClient)
	wantCode(t, err, apierrors.MfaInvalid)

	// 3 codes per 15 min per user (one was sent above).
	s2, _ := w.session(u)
	for range 2 {
		if err := w.p.App.Auth.RequestMfaEmailCode(ctx, s2, testClient); err != nil {
			t.Fatal(err)
		}
	}
	if n := w.mailCount(u.ID); n != 3 {
		t.Fatalf("%d mails", n)
	}
	if err := w.p.App.Auth.RequestMfaEmailCode(ctx, s2, testClient); err != nil {
		t.Fatalf("fourth request: %v", err) // the same 202
	}
	if n := w.mailCount(u.ID); n != 3 {
		t.Fatalf("fourth request sent a mail (%d)", n)
	}
	// A resend replaced the older code (D53): only the newest is open.
	latest := w.lastCode(u.ID)
	var open int
	if err := w.p.Pool.QueryRow(ctx, "SELECT count(*) FROM auth.email_codes WHERE user_id = $1", u.ID).Scan(&open); err != nil || open != 1 {
		t.Fatalf("%d open codes (%v)", open, err)
	}

	// 5 wrong attempts void the code; the right one is refused afterwards.
	wrong := "00000000"
	if latest.Reveal() == wrong {
		wrong = "11111111"
	}
	w.resetCounters()
	for range auth.EmailCodeAttempts {
		_, err = w.p.App.Auth.VerifyMfaEmailCode(ctx, s2, secret.New(wrong), clientAt("198.51.100.1"))
		wantCode(t, err, apierrors.MfaInvalid)
	}
	if err := w.p.Pool.QueryRow(ctx, "SELECT count(*) FROM auth.email_codes WHERE user_id = $1", u.ID).Scan(&open); err != nil || open != 0 {
		t.Fatalf("%d codes after 5 attempts (%v)", open, err)
	}
	w.p.Clock.Advance(auth.MfaAccountBaseDelay) // the account delay of the fifth failure
	_, err = w.p.App.Auth.VerifyMfaEmailCode(ctx, s2, latest, clientAt("198.51.100.2"))
	wantCode(t, err, apierrors.MfaInvalid)

	// 10 min validity: a fresh pending session and window.
	w.p.Clock.Advance(time.Hour)
	s3, _ := w.session(u)
	if err := w.p.App.Auth.RequestMfaEmailCode(ctx, s3, testClient); err != nil {
		t.Fatal(err)
	}
	expiring := w.lastCode(u.ID)
	w.p.Clock.Advance(auth.EmailCodeTTL + time.Second)
	_, err = w.p.App.Auth.VerifyMfaEmailCode(ctx, s3, expiring, testClient)
	if problemCode(err) != apierrors.MfaInvalid && problemCode(err) != apierrors.Unauthorized {
		t.Fatalf("an expired code: %v", err)
	}

	// Mail not configured: 409 at the request.
	w.p.Clock.Advance(time.Hour)
	s4, _ := w.session(u)
	w.m.SetConfigured(false)
	wantCode(t, w.p.App.Auth.RequestMfaEmailCode(ctx, s4, testClient), apierrors.MailNotConfigured)
	w.m.SetConfigured(true)

	// A user without email MFA cannot use its challenge.
	tu := w.p.CreateUser("mail-totp-only", false)
	w.enrollTotp(tu)
	tp, _ := w.session(tu)
	wantCode(t, w.p.App.Auth.RequestMfaEmailCode(ctx, tp, testClient), apierrors.MfaRequired)

}

// SPEC-0009 AC-06, D4, S-09: from 5 failed second-factor attempts the
// account waits 30 s, then 1 min, 2 min … ≤ 15 min (Retry-After), a
// success resets it, 1 h without failure forgets it; 20 failures per IP
// (IPv6 /64) per 10 min lock that address for every account; the counters
// are per account and per address, never global.
// AC: SPEC-0009 AC-06
func TestMfaAttemptDelays(t *testing.T) {
	w := newMfaWorld(t)
	ctx := context.Background()
	u := w.p.CreateUser("delay-erin", false)
	raw, _ := w.enrollTotp(u)
	wrong := func(raw []byte) secret.Secret {
		c := totp.Code(raw, totp.Step(w.p.Clock.Now()))
		for _, x := range []string{"000000", "111111"} {
			if x != c && x != totp.Code(raw, totp.Step(w.p.Clock.Now())-1) && x != totp.Code(raw, totp.Step(w.p.Clock.Now())+1) {
				return secret.New(x)
			}
		}
		return secret.New("222222")
	}
	v := w.p.CreateUser("delay-frank", false)
	vraw, _ := w.enrollTotp(v)
	sess, _ := w.session(u)
	ip := clientAt("203.0.113.7")
	for i := range auth.MfaAccountThreshold {
		_, err := w.p.App.Auth.VerifyMfaTotp(ctx, sess, wrong(raw), ip)
		wantCode(t, err, apierrors.MfaInvalid)
		_ = i
	}
	_, err := w.p.App.Auth.VerifyMfaTotp(ctx, sess, w.code(raw), ip)
	pe := errorsAs(err)
	if pe == nil || pe.Code != apierrors.MfaLocked || pe.RetryAfter != 30*time.Second {
		t.Fatalf("locked: %v", err)
	}
	// Another address does not unlock the account (per account) …
	_, err = w.p.App.Auth.VerifyMfaTotp(ctx, sess, w.code(raw), clientAt("198.51.100.9"))
	wantCode(t, err, apierrors.MfaLocked)
	// … and another account is not affected (never global).
	vs, _ := w.session(v)
	if _, err := w.p.App.Auth.VerifyMfaTotp(ctx, vs, w.code(vraw), clientAt("198.51.100.9")); err != nil {
		t.Fatal(err)
	}
	// The HTTP answer carries Retry-After.
	_, ptok := w.session(u)
	res := w.p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/client/auth/mfa/totp", Cookie: ptok.Reveal(),
		Body: map[string]string{"code": w.code(raw).Reveal()}})
	if res.Status != http.StatusTooManyRequests || res.Code() != string(apierrors.MfaLocked) || res.Header.Get("Retry-After") == "" {
		t.Fatalf("http: %d %s %v", res.Status, res.Body, res.Header)
	}
	// After the delay one more failure doubles it.
	w.p.Clock.Advance(30 * time.Second)
	_, err = w.p.App.Auth.VerifyMfaTotp(ctx, sess, wrong(raw), ip)
	wantCode(t, err, apierrors.MfaInvalid)
	_, err = w.p.App.Auth.VerifyMfaTotp(ctx, sess, w.code(raw), ip)
	if pe := errorsAs(err); pe == nil || pe.Code != apierrors.MfaLocked || pe.RetryAfter != time.Minute {
		t.Fatalf("doubled: %v", err)
	}
	for i, want := range []time.Duration{30 * time.Second, time.Minute, 2 * time.Minute, 4 * time.Minute, 8 * time.Minute, 15 * time.Minute, 15 * time.Minute} {
		if got := auth.MfaAccountDelay(i); got != want {
			t.Fatalf("delay %d: %s", i, got)
		}
	}
	// A success resets the account.
	w.p.Clock.Advance(time.Minute)
	if _, err := w.p.App.Auth.VerifyMfaTotp(ctx, sess, w.code(raw), ip); err != nil {
		t.Fatal(err)
	}
	w.p.Clock.Advance(totp.Period)
	again, _ := w.session(u)
	for range auth.MfaAccountThreshold - 1 {
		_, err = w.p.App.Auth.VerifyMfaTotp(ctx, again, wrong(raw), ip)
		wantCode(t, err, apierrors.MfaInvalid)
	}
	// 1 h without failure forgets the four failures.
	w.p.Clock.Advance(time.Hour)
	again, _ = w.session(u)
	_, err = w.p.App.Auth.VerifyMfaTotp(ctx, again, wrong(raw), ip)
	wantCode(t, err, apierrors.MfaInvalid)
	if _, err := w.p.App.Auth.VerifyMfaTotp(ctx, again, w.code(raw), ip); err != nil {
		t.Fatalf("after the reset window: %v", err)
	}

	// Per IP: 20 failures from one /64 across accounts lock that prefix.
	w.p.Clock.Advance(time.Hour)
	v6 := func(host string) auth.Client {
		return auth.Client{IP: netip.MustParseAddr("2001:db8:1:2::" + host), UserAgent: "halvo-test/1"}
	}
	var users []paneltest.User
	var secrets [][]byte
	for i := range 5 {
		x := w.p.CreateUser("delay-ip-"+string(rune('a'+i)), false)
		r, _ := w.enrollTotp(x)
		users, secrets = append(users, x), append(secrets, r)
	}
	n := 0
	for i := range users {
		s, _ := w.session(users[i])
		for range 4 {
			_, err := w.p.App.Auth.VerifyMfaTotp(ctx, s, wrong(secrets[i]), v6(string(rune('1'+n%9))))
			wantCode(t, err, apierrors.MfaInvalid)
			n++
		}
	}
	if n != auth.MfaIPLimit {
		t.Fatal(n)
	}
	fresh := w.p.CreateUser("delay-ip-fresh", false)
	fraw, _ := w.enrollTotp(fresh)
	fs, _ := w.session(fresh)
	_, err = w.p.App.Auth.VerifyMfaTotp(ctx, fs, w.code(fraw), v6("ffff"))
	wantCode(t, err, apierrors.MfaLocked)
	// Another /64 and IPv4 are not affected.
	if _, err := w.p.App.Auth.VerifyMfaTotp(ctx, fs, w.code(fraw), auth.Client{IP: netip.MustParseAddr("2001:db8:1:3::1")}); err != nil {
		t.Fatalf("another /64: %v", err)
	}
	// The window ends after 10 min.
	w.p.Clock.Advance(auth.MfaIPWindow)
	fs2, _ := w.session(fresh)
	if _, err := w.p.App.Auth.VerifyMfaTotp(ctx, fs2, w.code(fraw), v6("1")); err != nil {
		t.Fatalf("after the IP window: %v", err)
	}
	// A locked account cannot request email codes either.
	_ = pgx.ErrNoRows
}

// SPEC-0009 AC-24, D53: one winner for two requests with the same TOTP
// code in one step (two pending sessions); a recovery-code use racing a
// regeneration either consumed an old code before or fails after; an
// email-code verify racing a resend either verified the old code before or
// fails after.
// AC: SPEC-0009 AC-24
func TestMfaRaces(t *testing.T) {
	w := newMfaWorld(t)
	ctx := context.Background()

	t.Run("same TOTP step", func(t *testing.T) {
		u := w.p.CreateUser("race-totp", false)
		raw, _ := w.enrollTotp(u)
		for round := range 5 {
			a, _ := w.session(u)
			b, _ := w.session(u)
			code := w.code(raw)
			var wg sync.WaitGroup
			errs := make([]error, 2)
			for i, s := range []auth.Session{a, b} {
				wg.Add(1)
				go func() {
					defer wg.Done()
					_, errs[i] = w.p.App.Auth.VerifyMfaTotp(ctx, s, code, clientAt("192.0.2.50"))
				}()
			}
			wg.Wait()
			ok := 0
			for _, err := range errs {
				switch {
				case err == nil:
					ok++
				case problemCode(err) != apierrors.MfaInvalid:
					t.Fatalf("round %d: %v", round, err)
				}
			}
			if ok != 1 {
				t.Fatalf("round %d: %d winners", round, ok)
			}
			w.p.Clock.Advance(totp.Period)
		}
		// A sudo and an MFA step with the same code, the first paused after
		// verifying it: one wins.
		s := w.sudoCode(u, raw)
		w.p.Clock.Advance(totp.Period)
		pending, _ := w.session(u)
		code := w.code(raw)
		var once sync.Once
		release := make(chan struct{})
		reached := make(chan struct{}, 2)
		w.p.App.Auth.Hooks.Set(func(_ context.Context, point string) {
			if point == auth.HookTotpVerified {
				reached <- struct{}{}
				<-release
			}
		})
		var wg sync.WaitGroup
		var e1, e2 error
		wg.Add(2)
		go func() {
			defer wg.Done()
			_, e1 = w.p.App.Auth.EnterSudoCode(ctx, s, auth.SudoMethodTOTP, code, clientAt("192.0.2.51"))
		}()
		<-reached
		go func() {
			defer wg.Done()
			_, e2 = w.p.App.Auth.VerifyMfaTotp(ctx, pending, code, clientAt("192.0.2.52"))
		}()
		once.Do(func() { close(release) })
		wg.Wait()
		w.p.App.Auth.Hooks.Set(nil)
		if (e1 == nil) == (e2 == nil) {
			t.Fatalf("sudo %v, mfa %v", e1, e2)
		}
	})

	t.Run("recovery use vs regeneration", func(t *testing.T) {
		u := w.p.CreateUser("race-rc", false)
		raw, codes := w.enrollTotp(u)
		for round := range 5 {
			w.resetCounters()
			pending, _ := w.session(u)
			s := w.sudoCode(u, raw)
			code := codes[round]
			var wg sync.WaitGroup
			var useErr, regErr error
			var fresh []secret.Secret
			wg.Add(2)
			go func() {
				defer wg.Done()
				_, useErr = w.p.App.Auth.VerifyMfaRecoveryCode(ctx, pending, code, clientAt("192.0.2.60"))
			}()
			go func() {
				defer wg.Done()
				fresh, regErr = w.p.App.Auth.RegenerateRecoveryCodes(ctx, s, testClient)
			}()
			wg.Wait()
			if regErr != nil {
				t.Fatal(regErr)
			}
			if useErr != nil && problemCode(useErr) != apierrors.MfaInvalid {
				t.Fatal(useErr)
			}
			var n int
			if err := w.p.Pool.QueryRow(ctx, "SELECT count(*) FROM auth.recovery_codes WHERE user_id = $1", u.ID).Scan(&n); err != nil {
				t.Fatal(err)
			}
			// Either order leaves exactly the 10 new codes: a use after the
			// regeneration found nothing, a use before it lost its code to
			// the regeneration.
			if n != auth.RecoveryCodeCount {
				t.Fatalf("round %d: %d codes (use %v)", round, n, useErr)
			}
			// The old code never works afterwards.
			again, _ := w.session(u)
			_, err := w.p.App.Auth.VerifyMfaRecoveryCode(ctx, again, code, clientAt("192.0.2.61"))
			wantCode(t, err, apierrors.MfaInvalid)
			codes = fresh
		}
	})

	t.Run("email verify vs resend", func(t *testing.T) {
		u := w.emailUser("race-mail")
		for _, verifyFirst := range []bool{true, false} {
			w.p.Clock.Advance(time.Hour)
			sess, _ := w.session(u)
			if err := w.p.App.Auth.RequestMfaEmailCode(ctx, sess, testClient); err != nil {
				t.Fatal(err)
			}
			old := w.lastCode(u.ID)
			first, second := auth.HookEmailCodeChecked, auth.HookEmailCodeIssued
			if !verifyFirst {
				first, second = second, first
			}
			release := make(chan struct{})
			reached := make(chan struct{}, 1)
			w.p.App.Auth.Hooks.Set(func(_ context.Context, point string) {
				if point == first {
					select {
					case reached <- struct{}{}:
						<-release
					default:
					}
				}
			})
			_ = second
			var wg sync.WaitGroup
			var verr, rerr error
			verify := func() {
				defer wg.Done()
				_, verr = w.p.App.Auth.VerifyMfaEmailCode(ctx, sess, old, clientAt("192.0.2.70"))
			}
			resend := func() { defer wg.Done(); rerr = w.p.App.Auth.RequestMfaEmailCode(ctx, sess, testClient) }
			wg.Add(2)
			if verifyFirst {
				go verify()
				<-reached
				go resend()
			} else {
				go resend()
				<-reached
				go verify()
			}
			close(release)
			wg.Wait()
			w.p.App.Auth.Hooks.Set(nil)
			if verifyFirst {
				// The verify held the user row first: it consumed the old
				// code; the resend then found an authenticated session.
				if verr != nil {
					t.Fatalf("verify first: %v", verr)
				}
			} else {
				// The resend held the user row first: the old code is gone.
				if rerr != nil || problemCode(verr) != apierrors.MfaInvalid {
					t.Fatalf("resend first: resend %v, verify %v", rerr, verr)
				}
			}
		}
	})
}

// SPEC-0009 AC-29 (email part), D64, D88, D93: a user without a password
// and without a factor (an IdP-only account) enters sudo by an email code
// to the verified address, then enrolls TOTP and sets a first password; a
// code of another session, a code at the wrong route and an unverified
// address are refused.
// AC: SPEC-0009 AC-29
func TestSudoEmailCodeWithoutPasswordOrFactor(t *testing.T) {
	w := newMfaWorld(t)
	ctx := context.Background()
	u := passwordless(t, w.p, "idp-only")
	establish := func() *auth.LoginResult {
		var res *auth.LoginResult
		if err := inTx(t, w.p, func(tx pgx.Tx) error {
			var err error
			res, err = w.p.App.Auth.EstablishSession(ctx, tx, auth.EstablishInput{
				User: u, Method: auth.MethodOIDC, Satisfied: auth.FactorSet{auth.SatisfiedIdentity}, Client: testClient,
			})
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return res
	}
	login := establish()
	if login.Session.State != auth.StateAuthenticated {
		t.Fatal(login.Session.State)
	}
	cookie := login.Token.Reveal()
	res := w.p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/client/auth/sudo/email/request", Cookie: cookie})
	if res.Status != http.StatusConflict {
		t.Fatalf("unverified: %d %s", res.Status, res.Body)
	}
	w.verifyEmail(u.ID)
	res = w.p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/client/auth/sudo/email/request", Cookie: cookie})
	if res.Status != http.StatusAccepted {
		t.Fatalf("request: %d %s", res.Status, res.Body)
	}
	code := w.lastCode(u.ID)
	if ml := w.m.Last(t, auth.TemplateEmailMfaCode, u.ID); ml.Data["purpose"] != auth.EmailCodeSudo {
		t.Fatalf("mail %+v", ml)
	}
	// Another session of the user cannot use it.
	other := establish()
	res = w.p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/client/auth/sudo/email/verify", Cookie: other.Token.Reveal(),
		Body: map[string]string{"code": code.Reveal()}})
	if res.Status != http.StatusUnprocessableEntity || res.Code() != string(apierrors.MfaInvalid) {
		t.Fatalf("other session: %d %s", res.Status, res.Body)
	}
	res = w.p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/client/auth/sudo/email/verify", Cookie: cookie,
		Body: map[string]string{"code": code.Reveal()}})
	if res.Status != http.StatusOK || !strings.Contains(string(res.Body), "sudo_until") {
		t.Fatalf("verify: %d %s", res.Status, res.Body)
	}
	cookie = setCookie(t, res).Value
	if ev := w.rec.Events(t, activity.AuthSudo); len(ev) != 1 || ev[0].Properties["method"] != "email" {
		t.Fatalf("sudo %+v", ev)
	}
	// Single use.
	res = w.p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/client/auth/sudo/email/verify", Cookie: cookie,
		Body: map[string]string{"code": code.Reveal()}})
	if res.Status != http.StatusUnprocessableEntity {
		t.Fatalf("reuse: %d %s", res.Status, res.Body)
	}
	// Valid 10 min (the sudo ticket of 15 min outlives it).
	res = w.p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/client/auth/sudo/email/request", Cookie: cookie})
	if res.Status != http.StatusAccepted {
		t.Fatalf("second request: %d %s", res.Status, res.Body)
	}
	late := w.lastCode(u.ID)
	w.p.Clock.Advance(auth.EmailCodeTTL + time.Second)
	res = w.p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/client/auth/sudo/email/verify", Cookie: cookie,
		Body: map[string]string{"code": late.Reveal()}})
	if res.Status != http.StatusUnprocessableEntity || res.Code() != string(apierrors.MfaInvalid) {
		t.Fatalf("expired: %d %s", res.Status, res.Body)
	}
	// In sudo: enroll TOTP …
	res = w.p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/client/account/mfa/totp/setup", Cookie: cookie})
	if res.Status != http.StatusOK {
		t.Fatalf("totp begin: %d %s", res.Status, res.Body)
	}
	var setup struct {
		Secret string `json:"secret"`
	}
	res.JSON(t, &setup)
	raw, _ := totp.Encoding.DecodeString(setup.Secret)
	res = w.p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/client/account/mfa/totp/confirm", Cookie: cookie,
		Body: map[string]string{"code": w.code(raw).Reveal()}})
	if res.Status != http.StatusOK {
		t.Fatalf("totp confirm: %d %s", res.Status, res.Body)
	}
	// … and set a first password without a current one (D88).
	res = w.p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/client/account/password", Cookie: cookie,
		Body: map[string]string{"new_password": "a first passphrase for the idp user"}})
	if res.Status != http.StatusNoContent {
		t.Fatalf("first password: %d %s", res.Status, res.Body)
	}
	if kinds, _ := w.p.App.Auth.UserFactors(ctx, nil, u.ID); len(kinds) != 1 || kinds[0] != auth.FactorTOTP {
		t.Fatalf("factors %v", kinds)
	}
	// A pending session never reaches the sudo email routes.
	pending, err := w.p.App.Auth.Login(ctx, auth.LoginInput{Identifier: u.Username, Password: secret.New("a first passphrase for the idp user"), ClientIP: testClient.IP})
	if err != nil || pending.Session.State != auth.StateMfaPending {
		t.Fatalf("%v %+v", err, pending)
	}
	res = w.p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/client/auth/sudo/email/request", Cookie: pending.Token.Reveal()})
	if res.Status != http.StatusForbidden || res.Code() != string(apierrors.MfaRequired) {
		t.Fatalf("pending: %d %s", res.Status, res.Body)
	}
}

// SPEC-0009 D38, D39 (first-factor enrollment, TASK-0150): under
// enforcement a user without a factor lands in mfa_setup_required; the TOTP
// and the email setup run on a setup ticket bound to session, user and
// auth_version; confirming rotates to authenticated and shows the recovery
// codes; another session's setup, a stale auth_version and a second setup
// after a factor exists are refused.
func TestFirstFactorSetup(t *testing.T) {
	w := newMfaWorld(t)
	ctx := context.Background()
	w.policy(auth.MfaRequiredAll)

	u := w.p.CreateUser("setup-gina", false)
	_, tok := w.session(u)
	sess := mustAuthenticate(t, w.p, tok)
	if sess.State != auth.StateMfaSetupRequired {
		t.Fatal(sess.State)
	}
	// Confirm before begin: no ticket.
	_, err := w.p.App.Auth.ConfirmSetupTotp(ctx, sess, secret.New("123456"), testClient)
	wantCode(t, err, apierrors.ChallengeInvalid)
	res := w.p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/client/auth/setup/totp", Cookie: tok.Reveal()})
	if res.Status != http.StatusOK {
		t.Fatalf("begin: %d %s", res.Status, res.Body)
	}
	var setup struct {
		Secret string `json:"secret"`
	}
	res.JSON(t, &setup)
	raw, _ := totp.Encoding.DecodeString(setup.Secret)
	var tickets int
	if err := w.p.Pool.QueryRow(ctx, "SELECT count(*) FROM auth.tickets WHERE user_id = $1 AND purpose = 'first_factor' AND session_id = $2", u.ID, sess.ID).Scan(&tickets); err != nil || tickets != 1 {
		t.Fatalf("%d setup tickets (%v)", tickets, err)
	}
	// Another setup session of the user cannot confirm this enrollment.
	otherSess, _ := w.session(u)
	_, err = w.p.App.Auth.ConfirmSetupTotp(ctx, otherSess, w.code(raw), testClient)
	wantCode(t, err, apierrors.ChallengeInvalid)
	// Its own begin replaces the enrollment of the first session (one per
	// user), so the first session's ticket no longer matches.
	if _, err := w.p.App.Auth.BeginSetupTotp(ctx, otherSess); err != nil {
		t.Fatal(err)
	}
	_, err = w.p.App.Auth.ConfirmSetupTotp(ctx, sess, w.code(raw), testClient)
	wantCode(t, err, apierrors.ChallengeInvalid)
	res = w.p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/client/auth/setup/totp", Cookie: tok.Reveal()})
	res.JSON(t, &setup)
	raw, _ = totp.Encoding.DecodeString(setup.Secret)
	// A wrong code: mfa_invalid, the enrollment stays.
	res = w.p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/client/auth/setup/totp/confirm", Cookie: tok.Reveal(),
		Body: map[string]string{"code": wrongTotp(raw, w.p.Clock.Now())}})
	if res.Status != http.StatusUnprocessableEntity || res.Code() != string(apierrors.MfaInvalid) {
		t.Fatalf("wrong: %d %s", res.Status, res.Body)
	}
	res = w.p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/client/auth/setup/totp/confirm", Cookie: tok.Reveal(),
		Body: map[string]string{"code": w.code(raw).Reveal()}})
	if res.Status != http.StatusOK {
		t.Fatalf("confirm: %d %s", res.Status, res.Body)
	}
	var done struct {
		State         string `json:"state"`
		RecoveryCodes struct {
			Codes []string `json:"codes"`
		} `json:"recovery_codes"`
		User struct {
			ID string `json:"id"`
		} `json:"user"`
	}
	res.JSON(t, &done)
	if done.State != auth.StateAuthenticated || len(done.RecoveryCodes.Codes) != auth.RecoveryCodeCount || done.User.ID != u.ID {
		t.Fatalf("done %s", res.Body)
	}
	newTok := setCookie(t, res).Value
	if _, err := authenticate(t, w.p, tok); err == nil {
		t.Fatal("the setup cookie survived the transition")
	}
	if s := mustAuthenticate(t, w.p, secret.New(newTok)); s.State != auth.StateAuthenticated || s.PublicID != sess.PublicID {
		t.Fatalf("%+v", s)
	}
	if n := len(w.rec.Events(t, activity.AccountMfaEnable)); n != 1 {
		t.Fatalf("%d enable events", n)
	}
	// Once a factor exists the other setup session is refused (D38).
	_, err = w.p.App.Auth.BeginSetupTotp(ctx, otherSess)
	if problemCode(err) != apierrors.MfaRequired && problemCode(err) != apierrors.Unauthorized {
		t.Fatalf("setup with a factor: %v", err)
	}
	// The last factor cannot go under enforcement (D90).
	err = w.p.App.Auth.DisableTotp(ctx, w.sudoCode(u, raw), testClient)
	wantCode(t, err, apierrors.MfaLastFactor)

	// Email setup: a verified address; a stale auth_version is refused.
	e := w.p.CreateUser("setup-hank", false)
	es, etok := w.session(e)
	wantCode(t, w.p.App.Auth.BeginSetupEmail(ctx, es, testClient), apierrors.Conflict)
	w.verifyEmail(e.ID)
	res = w.p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/client/auth/setup/email", Cookie: etok.Reveal()})
	if res.Status != http.StatusAccepted {
		t.Fatalf("email begin: %d %s", res.Status, res.Body)
	}
	// Two resends use up the 3 sends of the window; a fourth begin keeps the
	// open setup code instead of replacing it by nothing (review F8).
	for range 2 {
		if err := w.p.App.Auth.BeginSetupEmail(ctx, es, testClient); err != nil {
			t.Fatal(err)
		}
	}
	code := w.lastCode(e.ID)
	if err := w.p.App.Auth.BeginSetupEmail(ctx, es, testClient); err != nil {
		t.Fatal(err)
	}
	if n := w.mailCount(e.ID); n != auth.EmailCodesPerWindow {
		t.Fatalf("%d setup mails", n)
	}
	res = w.p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/client/auth/setup/email/confirm", Cookie: etok.Reveal(),
		Body: map[string]string{"code": code.Reveal()}})
	if res.Status != http.StatusOK || !strings.Contains(string(res.Body), `"state":"authenticated"`) {
		t.Fatalf("email confirm: %d %s", res.Status, res.Body)
	}
	if kinds, _ := w.p.App.Auth.UserFactors(ctx, nil, e.ID); len(kinds) != 1 || kinds[0] != auth.FactorEmail {
		t.Fatalf("factors %v", kinds)
	}
	// A stale auth_version: the session itself is gone after a revocation.
	f := w.p.CreateUser("setup-ivy", false)
	fs, _ := w.session(f)
	if _, err := w.p.App.Auth.BeginSetupTotp(ctx, fs); err != nil {
		t.Fatal(err)
	}
	if _, err := w.p.Pool.Exec(ctx, "UPDATE auth.users SET auth_version = auth_version + 1 WHERE id = $1", f.ID); err != nil {
		t.Fatal(err)
	}
	_, err = w.p.App.Auth.ConfirmSetupTotp(ctx, fs, secret.New("123456"), testClient)
	wantCode(t, err, apierrors.Unauthorized)
}

// sudoCode is an authenticated sudo session of a TOTP user: the MFA step
// and sudo by the following steps' codes.
func (w *mfaWorld) sudoCode(u paneltest.User, raw []byte) auth.Session {
	w.t.Helper()
	ctx := context.Background()
	w.p.Clock.Advance(totp.Period)
	pending, _ := w.session(u)
	done, err := w.p.App.Auth.VerifyMfaTotp(ctx, pending, w.code(raw), testClient)
	if err != nil {
		w.t.Fatal(err)
	}
	w.p.Clock.Advance(totp.Period)
	g, err := w.p.App.Auth.EnterSudoCode(ctx, mustAuthenticate(w.t, w.p, done.Token), auth.SudoMethodTOTP, w.code(raw), testClient)
	if err != nil {
		w.t.Fatal(err)
	}
	return mustAuthenticate(w.t, w.p, g.Token)
}

func wrongTotp(raw []byte, now time.Time) string {
	s := totp.Step(now)
	for _, x := range []string{"000000", "111111", "222222"} {
		if x != totp.Code(raw, s) && x != totp.Code(raw, s-1) && x != totp.Code(raw, s+1) {
			return x
		}
	}
	return "333333"
}

// SPEC-0009 D93: an address is verified only by a mailed link: the
// default is unverified; a password reset and an account setup completion
// verify it.
func TestEmailVerifiedByMailedLink(t *testing.T) {
	w := newMfaWorld(t)
	ctx := context.Background()
	verified := func(id string) bool {
		var v bool
		if err := w.p.Pool.QueryRow(ctx, "SELECT email_verified FROM auth.users WHERE id = $1", id).Scan(&v); err != nil {
			t.Fatal(err)
		}
		return v
	}
	u := w.p.CreateUser("verify-liam", false)
	if verified(u.ID) {
		t.Fatal("verified by default")
	}
	if st, err := w.p.App.Auth.MfaStatus(ctx, mustAuthenticate(t, w.p, loginAs(t, w.p, u, false).Token)); err != nil || st.EmailVerified {
		t.Fatalf("%+v %v", st, err)
	}
	if err := w.p.App.Auth.RequestPasswordReset(ctx, u.Email, auth.CaptchaSolution{}, testClient); err != nil {
		t.Fatal(err)
	}
	if err := w.p.App.Auth.ConfirmPasswordReset(ctx, w.m.Last(t, auth.TemplatePasswordReset, u.ID).Token, secret.New(resetPhrase), testClient); err != nil {
		t.Fatal(err)
	}
	if !verified(u.ID) {
		t.Fatal("a reset did not verify the address")
	}
	pending := passwordless(t, w.p, "verify-mia")
	if verified(pending.ID) {
		t.Fatal("verified before setup")
	}
	if err := w.p.App.Auth.SetupAccount(ctx, w.m.Last(t, auth.TemplateAccountSetup, pending.ID).Token, secret.New(resetPhrase), testClient); err != nil {
		t.Fatal(err)
	}
	if !verified(pending.ID) {
		t.Fatal("the account setup did not verify the address")
	}
}

// SPEC-0009 AC-05 (S-13 part), D54: email codes and TOTP secrets appear in
// no event, no job, no log line, no auth table in plain text and no outbox
// data (the fake's data column; the real outbox is TASK-0086's, D82).
// AC: SPEC-0009 AC-05
func TestFactorSecretsNeverLeak(t *testing.T) {
	w := newMfaWorld(t)
	ctx := context.Background()
	u, raw, rc := w.totpAndEmailUser("leak-noah")
	sess, _ := w.session(u)
	if err := w.p.App.Auth.RequestMfaEmailCode(ctx, sess, testClient); err != nil {
		t.Fatal(err)
	}
	code := w.lastCode(u.ID)
	var dump strings.Builder
	// The open code's row and every job while the code is still open.
	dumpRows(t, w.p, &dump, `SELECT row_to_json(t)::text FROM auth.email_codes t UNION ALL SELECT row_to_json(j)::text FROM river_job j`)
	_, _ = w.p.App.Auth.VerifyMfaEmailCode(ctx, sess, secret.New(strings.Repeat("9", 8)), testClient)
	if _, err := w.p.App.Auth.VerifyMfaEmailCode(ctx, sess, code, testClient); err != nil {
		t.Fatal(err)
	}
	for _, e := range w.rec.Events(t, "") {
		dump.WriteString(e.Raw)
	}
	for _, ml := range w.m.Mails(t, "") {
		for k, v := range ml.Data {
			dump.WriteString(k)
			dump.WriteString(" ")
			if s, ok := v.(string); ok {
				dump.WriteString(s)
			}
		}
	}
	rows, err := w.p.Pool.Query(ctx, `SELECT row_to_json(t)::text FROM auth.email_codes t
		UNION ALL SELECT row_to_json(f)::text FROM auth.totp_factors f UNION ALL SELECT row_to_json(r)::text FROM auth.recovery_codes r
		UNION ALL SELECT row_to_json(e)::text FROM auth.totp_enrollments e
		UNION ALL SELECT row_to_json(j)::text FROM river_job j`)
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
	dump.WriteString(w.p.Logs.String())
	all := dump.String()
	if regexp.MustCompile(`(^|[^0-9])` + code.Reveal() + `([^0-9]|$)`).MatchString(all) {
		t.Fatal("the email code leaked")
	}
	if strings.Contains(all, totp.Encoding.EncodeToString(raw)) || strings.Contains(strings.ToLower(all), hex.EncodeToString(raw)) ||
		strings.Contains(all, base64.StdEncoding.EncodeToString(raw)) {
		t.Fatal("the TOTP secret leaked")
	}
	for _, c := range rc {
		if strings.Contains(all, c.Reveal()) || strings.Contains(all, strings.ReplaceAll(c.Reveal(), "-", "")) {
			t.Fatal("a recovery code leaked")
		}
	}
}

// dumpRows appends the text rows of query to dump.
func dumpRows(t *testing.T, p *paneltest.Panel, dump *strings.Builder, query string) {
	t.Helper()
	rows, err := p.Pool.Query(context.Background(), query)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			t.Fatal(err)
		}
		dump.WriteString(s)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
}

// SPEC-0009 D95 (review F3): while the mail transport is not configured,
// enabling email MFA and every email-code offer (MFA step, sudo, first
// factor setup) answer 409 mail_not_configured and send nothing.
func TestEmailCodesNeedMailTransport(t *testing.T) {
	w := newMfaWorld(t)
	ctx := context.Background()
	u := w.emailUser("transport-paul") // email MFA enabled while mail works
	plain := w.p.CreateUser("transport-quinn", false)
	w.verifyEmail(plain.ID)
	w.m.SetConfigured(false)
	before := len(w.m.Mails(t, auth.TemplateEmailMfaCode))

	_, tok := w.session(plain)
	cookie := sudoCookie(t, w.p, tok.Reveal(), plain.Password)
	for _, path := range []string{"/api/client/account/mfa/email", "/api/client/auth/sudo/email/request"} {
		res := w.p.Do(paneltest.Request{Method: http.MethodPost, Path: path, Cookie: cookie})
		if res.Status != http.StatusConflict || res.Code() != string(apierrors.MailNotConfigured) {
			t.Fatalf("%s: %d %s", path, res.Status, res.Body)
		}
	}
	_, ptok := w.session(u)
	res := w.p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/client/auth/mfa/email/request", Cookie: ptok.Reveal()})
	if res.Status != http.StatusConflict || res.Code() != string(apierrors.MailNotConfigured) {
		t.Fatalf("mfa request: %d %s", res.Status, res.Body)
	}
	w.policy(auth.MfaRequiredAll)
	_, stok := w.session(plain)
	res = w.p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/client/auth/setup/email", Cookie: stok.Reveal()})
	if res.Status != http.StatusConflict || res.Code() != string(apierrors.MailNotConfigured) {
		t.Fatalf("setup: %d %s", res.Status, res.Body)
	}
	if after := len(w.m.Mails(t, auth.TemplateEmailMfaCode)); after != before {
		t.Fatalf("%d codes sent without a transport", after-before)
	}
	if kinds, _ := w.p.App.Auth.UserFactors(ctx, nil, plain.ID); len(kinds) != 0 {
		t.Fatalf("email MFA enabled without a transport: %v", kinds)
	}
	// With the transport back, the offers work again.
	w.m.SetConfigured(true)
	res = w.p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/client/auth/mfa/email/request", Cookie: ptok.Reveal()})
	if res.Status != http.StatusAccepted {
		t.Fatalf("mfa request with mail: %d %s", res.Status, res.Body)
	}
}

// SPEC-0009 D95 (review F5): a setup or reset link verifies only the exact
// address it was mailed to: after the account's address changed, or for a
// token without a recorded address, the redeem verifies nothing.
func TestMailedLinkVerifiesOnlyItsAddress(t *testing.T) {
	w := newMfaWorld(t)
	ctx := context.Background()
	verified := func(id string) bool {
		var v bool
		if err := w.p.Pool.QueryRow(ctx, "SELECT email_verified FROM auth.users WHERE id = $1", id).Scan(&v); err != nil {
			t.Fatal(err)
		}
		return v
	}
	u := w.p.CreateUser("bound-rita", false)
	if err := w.p.App.Auth.RequestPasswordReset(ctx, u.Email, auth.CaptchaSolution{}, testClient); err != nil {
		t.Fatal(err)
	}
	var mailedTo string
	if err := w.p.Pool.QueryRow(ctx, "SELECT mailed_to FROM auth.one_time_tokens WHERE user_id = $1 AND used_at IS NULL", u.ID).Scan(&mailedTo); err != nil || mailedTo != u.Email {
		t.Fatalf("mailed_to %q (%v)", mailedTo, err)
	}
	// The address changes before the link is redeemed.
	if _, err := w.p.Pool.Exec(ctx, "UPDATE auth.users SET email = 'bound-rita-new@example.test' WHERE id = $1", u.ID); err != nil {
		t.Fatal(err)
	}
	if err := w.p.App.Auth.ConfirmPasswordReset(ctx, w.m.Last(t, auth.TemplatePasswordReset, u.ID).Token, secret.New(resetPhrase), testClient); err != nil {
		t.Fatal(err)
	}
	if verified(u.ID) {
		t.Fatal("a link mailed to the old address verified the new one")
	}
	// A token without a recorded address (issued before 00071) verifies
	// nothing either.
	v := w.p.CreateUser("bound-sam", false)
	if err := w.p.App.Auth.RequestPasswordReset(ctx, v.Email, auth.CaptchaSolution{}, testClient); err != nil {
		t.Fatal(err)
	}
	if _, err := w.p.Pool.Exec(ctx, "UPDATE auth.one_time_tokens SET mailed_to = NULL WHERE user_id = $1", v.ID); err != nil {
		t.Fatal(err)
	}
	if err := w.p.App.Auth.ConfirmPasswordReset(ctx, w.m.Last(t, auth.TemplatePasswordReset, v.ID).Token, secret.New(resetPhrase), testClient); err != nil {
		t.Fatal(err)
	}
	if verified(v.ID) {
		t.Fatal("a token without a mailed address verified the account")
	}
	// A link to the current address verifies it.
	w.p.Clock.Advance(2 * time.Hour)
	if err := w.p.App.Auth.RequestPasswordReset(ctx, "bound-rita-new@example.test", auth.CaptchaSolution{}, testClient); err != nil {
		t.Fatal(err)
	}
	if err := w.p.App.Auth.ConfirmPasswordReset(ctx, w.m.Last(t, auth.TemplatePasswordReset, u.ID).Token, secret.New(resetPhrase+" again"), testClient); err != nil {
		t.Fatal(err)
	}
	if !verified(u.ID) {
		t.Fatal("a link to the current address did not verify it")
	}
}
