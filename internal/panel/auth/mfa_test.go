package auth_test

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"image/png"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/halvo/halvo/gen/activity"
	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/internal/panel/auth"
	"github.com/halvo/halvo/internal/panel/auth/authfake"
	"github.com/halvo/halvo/internal/panel/auth/totp"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/platform/keys"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/shared/secret"
)

// mfaWorld is a flow panel (authfake recorder and mailer, mail
// configured) for the factor tests.
type mfaWorld struct {
	t   *testing.T
	p   *paneltest.Panel
	rec *authfake.Recorder
	m   *authfake.Mailer
}

func newMfaWorld(t *testing.T) *mfaWorld {
	t.Helper()
	p, rec, m := flowPanel(t)
	m.SetConfigured(true)
	return &mfaWorld{t: t, p: p, rec: rec, m: m}
}

// policy sets auth.mfa_required (the policy source, the stored factors
// stay).
func (w *mfaWorld) policy(mfa string) {
	w.p.App.Auth.SetPolicy(func(context.Context, db.DBTX) (auth.Policy, error) {
		return auth.Policy{MfaRequired: mfa, PasswordLogin: true}, nil
	})
}

func (w *mfaWorld) verifyEmail(userID string) {
	w.t.Helper()
	if _, err := w.p.Pool.Exec(context.Background(), "UPDATE auth.users SET email_verified = true WHERE id = $1", userID); err != nil {
		w.t.Fatal(err)
	}
}

// session logs u in and returns the session and its token.
func (w *mfaWorld) session(u paneltest.User) (auth.Session, secret.Secret) {
	w.t.Helper()
	res := loginAs(w.t, w.p, u, false)
	return mustAuthenticate(w.t, w.p, res.Token), res.Token
}

// sudo returns an authenticated sudo session of u.
func (w *mfaWorld) sudo(u paneltest.User) auth.Session {
	w.t.Helper()
	s, _ := w.session(u)
	g := enterSudo(w.t, w.p, s, u.Password)
	return mustAuthenticate(w.t, w.p, g.Token)
}

func secretOf(t *testing.T, s *auth.TotpSetup) []byte {
	t.Helper()
	raw, err := totp.Encoding.DecodeString(s.Secret.Reveal())
	if err != nil || len(raw) != totp.SecretBytes {
		t.Fatalf("secret %v", err)
	}
	return raw
}

func (w *mfaWorld) code(raw []byte) secret.Secret {
	return secret.New(totp.Code(raw, totp.Step(w.p.Clock.Now())))
}

// enrollTotp enrolls TOTP for u through the account routes' services and
// returns the secret and the recovery codes; the clock then moves to the
// next step (the confirming step is used up).
func (w *mfaWorld) enrollTotp(u paneltest.User) ([]byte, []secret.Secret) {
	w.t.Helper()
	ctx := context.Background()
	s := w.sudo(u)
	setup, err := w.p.App.Auth.BeginTotpSetup(ctx, s)
	if err != nil {
		w.t.Fatal(err)
	}
	raw := secretOf(w.t, setup)
	codes, err := w.p.App.Auth.ConfirmTotpSetup(ctx, s, w.code(raw), testClient)
	if err != nil {
		w.t.Fatal(err)
	}
	w.p.Clock.Advance(totp.Period)
	return raw, codes
}

func wantCode(t *testing.T, err error, code apierrors.Code) {
	t.Helper()
	if problemCode(err) != code {
		t.Fatalf("got %v, want %s", err, code)
	}
}

// SPEC-0009 AC-02 (integration), D2, D36, S-10: enrollment with the
// otpauth URI, the base32 secret and a decodable QR PNG, active only after
// one correct code, the secret envelope-encrypted at rest; the MFA step
// with ±1 step and replay refusal (the confirming step, a used step and
// every older step), events, mail notice.
// AC: SPEC-0009 AC-02
func TestTotpEnrollmentAndChallenge(t *testing.T) {
	w := newMfaWorld(t)
	ctx := context.Background()
	u := w.p.CreateUser("totp-alice", false)

	// HTTP shape of the begin (sudo needed, D9).
	_, tok := w.session(u)
	res := w.p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/client/account/mfa/totp/setup", Cookie: tok.Reveal()})
	if res.Status != http.StatusForbidden || res.Code() != string(apierrors.SudoRequired) {
		t.Fatalf("begin without sudo: %d %s", res.Status, res.Body)
	}
	cookie := sudoCookie(t, w.p, tok.Reveal(), u.Password)
	res = w.p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/client/account/mfa/totp/setup", Cookie: cookie})
	if res.Status != http.StatusOK || res.Header.Get("Cache-Control") != "no-store" {
		t.Fatalf("begin: %d %s", res.Status, res.Body)
	}
	var setup struct {
		URI    string `json:"otpauth_uri"`
		Secret string `json:"secret"`
		QR     string `json:"qr_png"`
	}
	res.JSON(t, &setup)
	if !regexp.MustCompile(`^[A-Z2-7]{32}$`).MatchString(setup.Secret) || !strings.HasPrefix(setup.URI, "otpauth://totp/Halvo:totp-alice?") ||
		!strings.Contains(setup.URI, "secret="+setup.Secret) || len(setup.QR) > 16384 {
		t.Fatalf("setup %+v", setup)
	}
	pngBytes, err := base64.StdEncoding.DecodeString(setup.QR)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := png.Decode(bytes.NewReader(pngBytes)); err != nil {
		t.Fatalf("qr png: %v", err)
	}
	raw, err := totp.Encoding.DecodeString(setup.Secret)
	if err != nil {
		t.Fatal(err)
	}
	// Not active before the confirmation.
	if kinds, _ := w.p.App.Auth.UserFactors(ctx, nil, u.ID); len(kinds) != 0 {
		t.Fatalf("active before confirm: %v", kinds)
	}
	// A wrong code is mfa_invalid; the right one activates and shows codes.
	res = w.p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/client/account/mfa/totp/confirm", Cookie: cookie,
		Body: map[string]string{"code": "000000"}})
	if totp.Code(raw, totp.Step(w.p.Clock.Now())) != "000000" && (res.Status != http.StatusUnprocessableEntity || res.Code() != string(apierrors.MfaInvalid)) {
		t.Fatalf("wrong confirm: %d %s", res.Status, res.Body)
	}
	res = w.p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/client/account/mfa/totp/confirm", Cookie: cookie,
		Body: map[string]string{"code": "12345"}})
	if res.Status != http.StatusUnprocessableEntity || res.Code() != string(apierrors.ValidationFailed) {
		t.Fatalf("malformed confirm: %d %s", res.Status, res.Body)
	}
	confirmStep := totp.Step(w.p.Clock.Now())
	res = w.p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/client/account/mfa/totp/confirm", Cookie: cookie,
		Body: map[string]string{"code": totp.Code(raw, confirmStep)}})
	if res.Status != http.StatusOK {
		t.Fatalf("confirm: %d %s", res.Status, res.Body)
	}
	var enrolled struct {
		RecoveryCodes *struct {
			Codes []string `json:"codes"`
		} `json:"recovery_codes"`
	}
	res.JSON(t, &enrolled)
	if enrolled.RecoveryCodes == nil || len(enrolled.RecoveryCodes.Codes) != auth.RecoveryCodeCount {
		t.Fatalf("recovery codes %s", res.Body)
	}
	for _, c := range enrolled.RecoveryCodes.Codes {
		if !regexp.MustCompile(`^[a-z2-7]{5}-[a-z2-7]{5}$`).MatchString(c) {
			t.Fatalf("code %q", c)
		}
	}
	res = w.p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/client/account/mfa/totp/setup", Cookie: cookie})
	if res.Status != http.StatusConflict {
		t.Fatalf("second begin: %d %s", res.Status, res.Body)
	}
	if ev := w.rec.Events(t, activity.AccountMfaEnable); len(ev) != 1 || ev[0].Properties["kind"] != "totp" || ev[0].Subject("user") != u.ID {
		t.Fatalf("enable events %+v", ev)
	}
	if ml := w.m.Last(t, auth.TemplateFactorAdded, u.ID); ml.Data["kind"] != "totp" {
		t.Fatalf("notice %+v", ml)
	}
	// S-10: the secret is envelope-encrypted at rest.
	var env []byte
	if err := w.p.Pool.QueryRow(ctx, "SELECT secret_envelope FROM auth.totp_factors WHERE user_id = $1", u.ID).Scan(&env); err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(env, raw) || bytes.Contains(env, []byte(setup.Secret)) || strings.Contains(string(env), base64.StdEncoding.EncodeToString(raw)) {
		t.Fatal("the TOTP secret is stored in plain text")
	}

	// The MFA step: the confirming step is used up (replay).
	sess, _ := w.session(u)
	if sess.State != auth.StateMfaPending {
		t.Fatalf("state %s", sess.State)
	}
	_, err = w.p.App.Auth.VerifyMfaTotp(ctx, sess, secret.New(totp.Code(raw, confirmStep)), testClient)
	wantCode(t, err, apierrors.MfaInvalid)
	if ev := w.rec.Events(t, activity.AuthMfaFailure); len(ev) != 1 || ev[0].Properties["kind"] != "totp" {
		t.Fatalf("failure events %+v", ev)
	}
	// The next step (+1 of the clock's step) is accepted …
	next := secret.New(totp.Code(raw, confirmStep+1))
	done, err := w.p.App.Auth.VerifyMfaTotp(ctx, sess, next, testClient)
	if err != nil {
		t.Fatal(err)
	}
	if done.Session.State != auth.StateAuthenticated || done.Session.ID == sess.ID || done.Session.PublicID != sess.PublicID {
		t.Fatalf("result %+v", done.Session)
	}
	if _, err := authenticate(t, w.p, secret.Secret{}); err == nil {
		t.Fatal("empty token")
	}
	if ev := w.rec.Events(t, activity.AuthMfaSuccess); len(ev) != 1 || ev[0].Properties["kind"] != "totp" {
		t.Fatalf("success events %+v", ev)
	}
	if ev := w.rec.Events(t, activity.AuthLogin); len(ev) != 3 || ev[2].Properties["method"] != auth.MethodPassword {
		t.Fatalf("login events %d", len(ev))
	}
	// … once: the same code on another pending session, and every older
	// step, are replays.
	other, _ := w.session(u)
	_, err = w.p.App.Auth.VerifyMfaTotp(ctx, other, next, testClient)
	wantCode(t, err, apierrors.MfaInvalid)
	w.p.Clock.Advance(totp.Period)
	_, err = w.p.App.Auth.VerifyMfaTotp(ctx, other, secret.New(totp.Code(raw, confirmStep)), testClient)
	wantCode(t, err, apierrors.MfaInvalid)
	// The step after the clock's (+1) is in the window and newer than the
	// last accepted one: accepted.
	if _, err := w.p.App.Auth.VerifyMfaTotp(ctx, other, secret.New(totp.Code(raw, confirmStep+2)), testClient); err != nil {
		t.Fatal(err)
	}
	// A code two steps old is outside the window.
	w.p.Clock.Advance(3 * totp.Period)
	third, _ := w.session(u)
	old := totp.Code(raw, totp.Step(w.p.Clock.Now())-2)
	if old != totp.Code(raw, totp.Step(w.p.Clock.Now())) && old != totp.Code(raw, totp.Step(w.p.Clock.Now())+1) && old != totp.Code(raw, totp.Step(w.p.Clock.Now())-1) {
		_, err = w.p.App.Auth.VerifyMfaTotp(ctx, third, secret.New(old), testClient)
		wantCode(t, err, apierrors.MfaInvalid)
	}
	// The HTTP route: a login result with the rotated cookie.
	_, tok = w.session(u)
	res = w.p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/client/auth/mfa/totp", Cookie: tok.Reveal(),
		Body: map[string]string{"code": w.code(raw).Reveal()}})
	if res.Status != http.StatusOK || setCookie(t, res).Value == tok.Reveal() || !strings.Contains(string(res.Body), `"state":"authenticated"`) {
		t.Fatalf("http mfa: %d %s", res.Status, res.Body)
	}
	// A user without TOTP cannot use the TOTP challenge (factor kinds the
	// user has, § Access matrix).
	_, err = w.p.App.Auth.VerifyMfaTotp(ctx, mustAuthenticate(t, w.p, loginAs(t, w.p, w.p.CreateUser("totp-none", false), false).Token), next, testClient)
	wantCode(t, err, apierrors.MfaRequired)
}

// SPEC-0009 D9 (TASK-0150 part), D90, D7: sudo with a TOTP code (replay
// refused) and with a recovery code; removing TOTP needs sudo, the last
// factor under enforcement is refused with mfa_last_factor, an absent
// factor is not_found, and removing the last factor drops the recovery
// codes.
func TestTotpSudoAndRemoval(t *testing.T) {
	w := newMfaWorld(t)
	ctx := context.Background()
	u := w.p.CreateUser("totp-bob", false)
	raw, codes := w.enrollTotp(u)

	pending, _ := w.session(u)
	done, err := w.p.App.Auth.VerifyMfaTotp(ctx, pending, w.code(raw), testClient)
	if err != nil {
		t.Fatal(err)
	}
	sess := mustAuthenticate(t, w.p, done.Token)
	// The same step again is a replay, in sudo as well.
	_, err = w.p.App.Auth.EnterSudoCode(ctx, sess, auth.SudoMethodTOTP, w.code(raw), testClient)
	wantCode(t, err, apierrors.MfaInvalid)
	w.p.Clock.Advance(totp.Period)
	g, err := w.p.App.Auth.EnterSudoCode(ctx, sess, auth.SudoMethodTOTP, w.code(raw), testClient)
	if err != nil {
		t.Fatal(err)
	}
	if ev := w.rec.Events(t, activity.AuthSudo); len(ev) != 2 || ev[1].Properties["method"] != "totp" {
		t.Fatalf("sudo events %+v", ev)
	}
	// Recovery code sudo (HTTP, hyphen optional, any case).
	code := strings.ToUpper(strings.ReplaceAll(codes[0].Reveal(), "-", ""))
	res := w.p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/client/auth/sudo", Cookie: g.Token.Reveal(),
		Body: map[string]string{"method": "recovery_code", "code": code}})
	if res.Status != http.StatusOK {
		t.Fatalf("recovery sudo: %d %s", res.Status, res.Body)
	}
	cookie := setCookie(t, res).Value
	if len(w.rec.Events(t, activity.AuthRecoveryCodeUse)) != 1 || len(w.m.Mails(t, auth.TemplateRecoveryCodeUsed)) != 1 {
		t.Fatal("recovery use not recorded or mailed")
	}
	res = w.p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/client/auth/sudo", Cookie: cookie,
		Body: map[string]string{"method": "recovery_code", "code": code}})
	if res.Status != http.StatusUnprocessableEntity || res.Code() != string(apierrors.MfaInvalid) {
		t.Fatalf("reused recovery code: %d %s", res.Status, res.Body)
	}
	res = w.p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/client/auth/sudo", Cookie: cookie,
		Body: map[string]string{"method": "totp", "code": codes[1].Reveal()}})
	if res.Status != http.StatusUnprocessableEntity || res.Code() != string(apierrors.ValidationFailed) {
		t.Fatalf("recovery code as totp: %d %s", res.Status, res.Body)
	}

	// Removal: the last factor under enforcement is refused (D90).
	w.policy(auth.MfaRequiredAll)
	res = w.p.Do(paneltest.Request{Method: http.MethodDelete, Path: "/api/client/account/mfa/totp", Cookie: cookie})
	if res.Status != http.StatusConflict || res.Code() != string(apierrors.MfaLastFactor) {
		t.Fatalf("last factor: %d %s", res.Status, res.Body)
	}
	w.policy(auth.MfaRequiredNone)
	res = w.p.Do(paneltest.Request{Method: http.MethodDelete, Path: "/api/client/account/mfa/totp", Cookie: cookie})
	if res.Status != http.StatusNoContent {
		t.Fatalf("remove: %d %s", res.Status, res.Body)
	}
	res = w.p.Do(paneltest.Request{Method: http.MethodDelete, Path: "/api/client/account/mfa/totp", Cookie: cookie})
	if res.Status != http.StatusNotFound {
		t.Fatalf("remove again: %d %s", res.Status, res.Body)
	}
	if ev := w.rec.Events(t, activity.AccountMfaDisable); len(ev) != 1 || ev[0].Properties["kind"] != "totp" {
		t.Fatalf("disable events %+v", ev)
	}
	if len(w.m.Mails(t, auth.TemplateFactorRemoved)) != 1 {
		t.Fatal("no factor_removed notice")
	}
	st, err := w.p.App.Auth.MfaStatus(ctx, mustAuthenticate(t, w.p, secret.New(cookie)))
	if err != nil || len(st.Factors) != 0 || st.RecoveryCodesRemaining != 0 {
		t.Fatalf("status %+v %v", st, err)
	}
	if after, _ := w.session(u); after.State != auth.StateAuthenticated {
		t.Fatalf("login after removal: %s", after.State)
	}
}

// SPEC-0009 AC-04, D3: recovery codes at the MFA step are single use, the
// use is recorded and mailed, regeneration (sudo, needs a factor) replaces
// every code, and the status counts the remaining ones.
// AC: SPEC-0009 AC-04
func TestRecoveryCodes(t *testing.T) {
	w := newMfaWorld(t)
	ctx := context.Background()
	u := w.p.CreateUser("rc-carol", false)
	_, codes := w.enrollTotp(u)
	if len(codes) != auth.RecoveryCodeCount {
		t.Fatalf("%d codes", len(codes))
	}
	seen := map[string]bool{}
	for _, c := range codes {
		if seen[c.Reveal()] {
			t.Fatal("duplicate code")
		}
		seen[c.Reveal()] = true
	}
	// Only SHA-256 of each code is stored.
	var stored [][]byte
	rows, err := w.p.Pool.Query(ctx, "SELECT code_hmac FROM auth.recovery_codes WHERE user_id = $1", u.ID)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var h []byte
		if err := rows.Scan(&h); err != nil {
			t.Fatal(err)
		}
		stored = append(stored, h)
	}
	rows.Close()
	// D95: stored as HMAC-SHA256(recovery key, user ID ‖ 0 ‖ code), the key
	// derived from the master key; never the plain SHA-256 of the code.
	plainCode := strings.ReplaceAll(codes[0].Reveal(), "-", "")
	want := keyedWith(t, w.p, "halvo/auth/recovery-code/v1", u.ID, plainCode)
	plainHash := sha256.Sum256([]byte(plainCode))
	found := false
	for _, h := range stored {
		found = found || bytes.Equal(h, want)
		if bytes.Equal(h, plainHash[:]) {
			t.Fatal("a recovery code is stored as plain SHA-256")
		}
	}
	if len(stored) != auth.RecoveryCodeCount || !found {
		t.Fatal("stored recovery codes are not the keyed HMAC")
	}

	pending, tok := w.session(u)
	res := w.p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/client/auth/mfa/recovery", Cookie: tok.Reveal(),
		Body: map[string]string{"code": codes[0].Reveal()}})
	if res.Status != http.StatusOK || !strings.Contains(string(res.Body), `"state":"authenticated"`) {
		t.Fatalf("recovery login: %d %s", res.Status, res.Body)
	}
	if _, err := authenticate(t, w.p, tok); err == nil {
		t.Fatal("the pending cookie survived")
	}
	if len(w.rec.Events(t, activity.AuthRecoveryCodeUse)) != 1 || len(w.m.Mails(t, auth.TemplateRecoveryCodeUsed)) != 1 {
		t.Fatal("use not recorded or mailed")
	}
	if ev := w.rec.Events(t, activity.AuthMfaSuccess); len(ev) != 1 || ev[0].Properties["kind"] != "recovery_code" {
		t.Fatalf("success events %+v", ev)
	}
	again, _ := w.session(u)
	_, err = w.p.App.Auth.VerifyMfaRecoveryCode(ctx, again, codes[0], testClient)
	wantCode(t, err, apierrors.MfaInvalid)
	_ = pending

	cookie := setCookie(t, res).Value
	st, err := w.p.App.Auth.MfaStatus(ctx, mustAuthenticate(t, w.p, secret.New(cookie)))
	if err != nil || st.RecoveryCodesRemaining != auth.RecoveryCodeCount-1 || len(st.Factors) != 1 || st.Required {
		t.Fatalf("status %+v %v", st, err)
	}
	// Regeneration needs sudo, replaces every code and records the event.
	res = w.p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/client/account/mfa/recovery-codes", Cookie: cookie})
	if res.Status != http.StatusForbidden || res.Code() != string(apierrors.SudoRequired) {
		t.Fatalf("regenerate without sudo: %d %s", res.Status, res.Body)
	}
	cookie = sudoCookie(t, w.p, cookie, u.Password)
	res = w.p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/client/account/mfa/recovery-codes", Cookie: cookie})
	if res.Status != http.StatusOK {
		t.Fatalf("regenerate: %d %s", res.Status, res.Body)
	}
	var fresh struct {
		Codes []string `json:"codes"`
	}
	res.JSON(t, &fresh)
	if len(fresh.Codes) != auth.RecoveryCodeCount || len(w.rec.Events(t, activity.AccountRecoveryCodesRegenerate)) != 1 {
		t.Fatalf("regenerated %v", fresh.Codes)
	}
	again, _ = w.session(u)
	_, err = w.p.App.Auth.VerifyMfaRecoveryCode(ctx, again, codes[1], testClient)
	wantCode(t, err, apierrors.MfaInvalid)
	if _, err := w.p.App.Auth.VerifyMfaRecoveryCode(ctx, again, secret.New(fresh.Codes[3]), testClient); err != nil {
		t.Fatal(err)
	}
	// Without a second factor there is nothing to regenerate.
	plain := w.p.CreateUser("rc-plain", false)
	_, err = w.p.App.Auth.RegenerateRecoveryCodes(ctx, w.sudo(plain), testClient)
	wantCode(t, err, apierrors.Conflict)
	// Garbage never reaches the store.
	for _, bad := range []string{"", "abcde-fghi1", "abcdefghij-", "abcdefghijk", "abcde--fghij"} {
		_, err = w.p.App.Auth.VerifyMfaRecoveryCode(ctx, again, secret.New(bad), testClient)
		if err == nil {
			t.Fatalf("%q accepted", bad)
		}
	}
}

// errorsAs is problem.Error extraction for the race tests.
func errorsAs(err error) *problem.Error {
	var p *problem.Error
	if errors.As(err, &p) {
		return p
	}
	return nil
}

// keyedCode is the stored form of an email code (D54).
func keyedCode(t *testing.T, p *paneltest.Panel, userID, code string) []byte {
	t.Helper()
	return keyedWith(t, p, "halvo/auth/email-code/v1", userID, code)
}

// keyedWith is HMAC-SHA256(HMAC-SHA256(master, label), user ID ‖ 0 ‖ code).
func keyedWith(t *testing.T, p *paneltest.Panel, label, userID, code string) []byte {
	t.Helper()
	master, err := keys.LoadMasterKey(p.KeyPath)
	if err != nil {
		t.Fatal(err)
	}
	k := hmac.New(sha256.New, master.RevealBytes())
	k.Write([]byte(label))
	m := hmac.New(sha256.New, k.Sum(nil))
	m.Write([]byte(userID + "\x00" + code))
	return m.Sum(nil)
}

// SPEC-0009 D27 (service part; the CLI binding is TASK-0086's): `halvo
// user disable-mfa` removes TOTP, email MFA and the recovery codes,
// revokes every session and credential and records admin:user.mfa-disabled
// with actor system; the recovery CLI (D45) removes the stored factors too.
func TestDisableMfaService(t *testing.T) {
	w := newMfaWorld(t)
	ctx := context.Background()
	u, _, _ := w.totpAndEmailUser("cli-jack")
	before := stateOf(t, w.p, u.ID)
	if err := w.p.App.Auth.DisableMfa(ctx, "  CLI-JACK@example.test "); err != nil {
		t.Fatal(err)
	}
	after := stateOf(t, w.p, u.ID)
	if after.authVersion != before.authVersion+1 || after.sessions != 0 || after.revocations != before.revocations+1 {
		t.Fatalf("%+v → %+v", before, after)
	}
	var left int
	if err := w.p.Pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM auth.totp_factors WHERE user_id = $1)
		+ (SELECT count(*) FROM auth.email_mfa WHERE user_id = $1) + (SELECT count(*) FROM auth.recovery_codes WHERE user_id = $1)`, u.ID).Scan(&left); err != nil || left != 0 {
		t.Fatalf("%d factor rows left (%v)", left, err)
	}
	ev := w.rec.Events(t, activity.AdminUserMfaDisabled)
	if len(ev) != 1 || ev[0].Actor.Kind != string(activity.SystemActor) || ev[0].Subject("user") != u.ID {
		t.Fatalf("events %+v", ev)
	}
	if s, _ := w.session(u); s.State != auth.StateAuthenticated {
		t.Fatalf("login after disable-mfa: %s", s.State)
	}
	if err := w.p.App.Auth.DisableMfa(ctx, "nobody@example.test"); !errors.Is(err, auth.ErrNoSuchAccount) {
		t.Fatalf("unknown: %v", err)
	}
	// Recovery (D45) removes the stored factors as well.
	v := w.p.CreateUser("cli-kate", false)
	w.enrollTotp(v)
	if _, err := w.p.App.Auth.Recover(ctx, v.Username, "ops"); err != nil {
		t.Fatal(err)
	}
	if kinds, _ := w.p.App.Auth.UserFactors(ctx, nil, v.ID); len(kinds) != 0 {
		t.Fatalf("factors after recovery: %v", kinds)
	}
}

// SPEC-0009 AC-24, D53 (review F1): the compare-and-set on the last
// accepted step itself, without the attempt gate. Two checks of the same
// code both read the factor and verify the code; the first pauses before
// its compare-and-set while the second commits the step; the first must
// then lose. Without the "last_step < step" condition both would win.
// AC: SPEC-0009 AC-24
func TestTotpCompareAndSet(t *testing.T) {
	w := newMfaWorld(t)
	ctx := context.Background()
	u := w.p.CreateUser("cas-olivia", false)
	raw, _ := w.enrollTotp(u)
	for round := range 3 {
		code := w.code(raw)
		paused, release := make(chan struct{}), make(chan struct{})
		var once sync.Once
		w.p.App.Auth.Hooks.Set(func(_ context.Context, point string) {
			if point != auth.HookTotpVerified {
				return
			}
			first := false
			once.Do(func() { first = true })
			if first {
				close(paused)
				<-release
			}
		})
		var wg sync.WaitGroup
		var okA bool
		var errA error
		wg.Add(1)
		go func() {
			defer wg.Done()
			errA = inTx(t, w.p, func(tx pgx.Tx) error {
				var err error
				okA, err = auth.TotpCheck(ctx, w.p.App.Auth, tx, u.ID, code)
				return err
			})
		}()
		<-paused
		var okB bool
		if err := inTx(t, w.p, func(tx pgx.Tx) error {
			var err error
			okB, err = auth.TotpCheck(ctx, w.p.App.Auth, tx, u.ID, code)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		close(release)
		wg.Wait()
		w.p.App.Auth.Hooks.Set(nil)
		if errA != nil {
			t.Fatal(errA)
		}
		if !okB || okA {
			t.Fatalf("round %d: the committed check %v, the stale check %v (want exactly the committed one)", round, okB, okA)
		}
		var last int64
		if err := w.p.Pool.QueryRow(ctx, "SELECT last_step FROM auth.totp_factors WHERE user_id = $1", u.ID).Scan(&last); err != nil {
			t.Fatal(err)
		}
		if uint64(last) != totp.Step(w.p.Clock.Now()) && uint64(last) != totp.Step(w.p.Clock.Now())+1 && uint64(last) != totp.Step(w.p.Clock.Now())-1 { //nolint:gosec // test value
			t.Fatalf("last step %d", last)
		}
		w.p.Clock.Advance(totp.Period)
	}
}
