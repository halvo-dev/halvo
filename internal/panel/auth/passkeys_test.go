package auth_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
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
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/halvo/halvo/internal/shared/secret"
)

// The relying party of the passkey tests: the test panel listens on
// 127.0.0.1 (no RP ID), so the service is pointed at a public URL with a
// domain name; the software authenticator answers for it.
const (
	pkRPID   = "panel.halvo.test"
	pkOrigin = "https://panel.halvo.test"
)

// pkWorld is the factor world with passkeys available and one software
// authenticator in one browser; the response floor is recorded, not
// slept.
type pkWorld struct {
	*mfaWorld
	a       *webauthntest.Authenticator
	browser secret.Secret
	mu      sync.Mutex
	floors  []time.Duration
}

func newPkWorld(t *testing.T) *pkWorld {
	t.Helper()
	w := &pkWorld{mfaWorld: newMfaWorld(t), a: webauthntest.New(pkRPID, pkOrigin), browser: auth.NewBrowserBinding()}
	w.p.App.Auth.SetPublicURL(mustURL(t, pkOrigin))
	w.p.App.Auth.SetWait(func(_ context.Context, d time.Duration) error {
		w.mu.Lock()
		defer w.mu.Unlock()
		w.floors = append(w.floors, d)
		return nil
	})
	return w
}

func (w *pkWorld) floorCount() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return len(w.floors)
}

func mustURL(t *testing.T, s string) *url.URL {
	t.Helper()
	u, err := url.Parse(s)
	if err != nil {
		t.Fatal(err)
	}
	return u
}

func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// enrollPasskey registers a passkey (UV, backup eligible, counter 0 step 1)
// for u, whose password login is authenticated, and returns its
// credential.
func (w *pkWorld) enrollPasskey(u paneltest.User) (*webauthntest.Credential, auth.Passkey, []secret.Secret) {
	w.t.Helper()
	return w.enrollOn(w.sudo(u), true, true, 0, 1)
}

// enrollWith registers a passkey with the given flags and counter for u,
// whose password login is authenticated.
func (w *pkWorld) enrollWith(u paneltest.User, uv, be bool, counter, step uint32) (*webauthntest.Credential, auth.Passkey, []secret.Secret) {
	w.t.Helper()
	return w.enrollOn(w.sudo(u), uv, be, counter, step)
}

// enrollOn registers a passkey on the sudo session s.
func (w *pkWorld) enrollOn(s auth.Session, uv, be bool, counter, step uint32) (*webauthntest.Credential, auth.Passkey, []secret.Secret) {
	w.t.Helper()
	ctx := context.Background()
	o, err := w.p.App.Auth.BeginPasskeyRegistration(ctx, s, w.browser)
	if err != nil {
		w.t.Fatal(err)
	}
	resp, cred, err := w.a.Create(o.Creation, uv, be, false, counter, step, webauthntest.Tweak{})
	if err != nil {
		w.t.Fatal(err)
	}
	p, codes, err := w.p.App.Auth.RegisterPasskey(ctx, s, auth.PasskeyRegistrationInput{
		ChallengeID: o.ChallengeID, Credential: mustJSON(w.t, resp), Name: "Laptop", Browser: w.browser, Client: testClient,
	})
	if err != nil {
		w.t.Fatal(err)
	}
	return cred, p, codes
}

// beginLogin begins a usernameless login in w's browser.
func (w *pkWorld) beginLogin() *auth.PasskeyOptions {
	w.t.Helper()
	o, err := w.p.App.Auth.BeginPasskeyLogin(context.Background(), w.browser, testClient)
	if err != nil {
		w.t.Fatal(err)
	}
	return o
}

func (w *pkWorld) finishLogin(id string, resp map[string]any, browser secret.Secret) (*auth.LoginResult, error) {
	w.t.Helper()
	return w.p.App.Auth.FinishPasskeyLogin(context.Background(), auth.PasskeyLoginInput{
		ChallengeID: id, Credential: mustJSON(w.t, resp), Browser: browser, Client: testClient,
	})
}

// passkeyLogin runs a usernameless login with cred and tweak.
func (w *pkWorld) passkeyLogin(cred *webauthntest.Credential, tw webauthntest.Tweak) (*auth.LoginResult, error) {
	w.t.Helper()
	o := w.beginLogin()
	resp, err := w.a.Get(o.Request, cred, tw)
	if err != nil {
		w.t.Fatal(err)
	}
	return w.finishLogin(o.ChallengeID, resp, w.browser)
}

// authed is an authenticated session of u through a passkey login.
func (w *pkWorld) authed(cred *webauthntest.Credential) auth.Session {
	w.t.Helper()
	res, err := w.passkeyLogin(cred, webauthntest.Tweak{})
	if err != nil {
		w.t.Fatal(err)
	}
	return mustAuthenticate(w.t, w.p, res.Token)
}

// passkeySudo enters sudo on s with cred.
func (w *pkWorld) passkeySudo(s auth.Session, cred *webauthntest.Credential, tw webauthntest.Tweak) (*auth.SudoGrant, error) {
	w.t.Helper()
	ctx := context.Background()
	o, err := w.p.App.Auth.BeginSudoPasskey(ctx, s, w.browser, testClient)
	if err != nil {
		w.t.Fatal(err)
	}
	resp, err := w.a.Get(o.Request, cred, tw)
	if err != nil {
		w.t.Fatal(err)
	}
	return w.p.App.Auth.EnterSudoPasskey(ctx, s, o.ChallengeID, mustJSON(w.t, resp), w.browser, testClient)
}

// pending is the mfa_pending session of u's password login.
func (w *pkWorld) pending(u paneltest.User) (auth.Session, secret.Secret) {
	w.t.Helper()
	res := loginAs(w.t, w.p, u, false)
	if res.Session.State != auth.StateMfaPending {
		w.t.Fatalf("password login: %s", res.Session.State)
	}
	return mustAuthenticate(w.t, w.p, res.Token), res.Token
}

func (w *pkWorld) exec(q string, args ...any) {
	w.t.Helper()
	if _, err := w.p.Pool.Exec(context.Background(), q, args...); err != nil {
		w.t.Fatal(err)
	}
}

func (w *pkWorld) passkeyRow(id string) (count int64, suspect bool, used *time.Time) {
	w.t.Helper()
	if err := w.p.Pool.QueryRow(context.Background(), "SELECT sign_count, suspect, last_used_at FROM auth.passkeys WHERE id = $1", id).
		Scan(&count, &suspect, &used); err != nil {
		w.t.Fatal(err)
	}
	return count, suspect, used
}

func (w *pkWorld) challenges() int {
	w.t.Helper()
	var n int
	if err := w.p.Pool.QueryRow(context.Background(), "SELECT count(*) FROM auth.webauthn_challenges").Scan(&n); err != nil {
		w.t.Fatal(err)
	}
	return n
}

// pkRequest is an HTTP request carrying the session and the browser
// cookie.
func pkRequest(method, path, session string, browser secret.Secret, body any) paneltest.Request {
	cookies := []string{}
	if session != "" {
		cookies = append(cookies, "__Host-halvo_session="+session)
	}
	if !browser.IsZero() {
		cookies = append(cookies, "__Host-halvo_wa="+browser.Reveal())
	}
	r := paneltest.Request{Method: method, Path: path, Body: body, Headers: map[string]string{}}
	if len(cookies) > 0 {
		r.Headers["Cookie"] = strings.Join(cookies, "; ")
	}
	return r
}

func browserCookieOf(t *testing.T, res paneltest.Response) secret.Secret {
	t.Helper()
	for _, c := range (&http.Response{Header: res.Header}).Cookies() {
		if c.Name == "__Host-halvo_wa" {
			if !c.Secure || !c.HttpOnly || c.Path != "/" || c.SameSite != http.SameSiteStrictMode {
				t.Fatalf("browser cookie attributes %+v", c)
			}
			return secret.New(c.Value)
		}
	}
	return secret.Secret{}
}

type optionsBody struct {
	ChallengeID string          `json:"challenge_id"`
	ExpiresAt   time.Time       `json:"expires_at"`
	PublicKey   json.RawMessage `json:"public_key"`
}

// SPEC-0009 AC-08, D1, D3, D6, D9, D39: registration with sudo through the
// HTTP routes (the browser cookie, creation options with attestation none,
// a discoverable credential with UV required, recovery codes once), the
// list without key material, the usernameless login with UV straight to
// authenticated (method passkey), rename and the events and notices.
// AC: SPEC-0009 AC-08
func TestPasskeyRegistrationAndUsernamelessLogin(t *testing.T) {
	w := newPkWorld(t)
	u := w.p.CreateUser("pk-alice", false)
	_, tok := w.session(u)

	res := w.p.Do(pkRequest(http.MethodPost, "/api/client/account/passkeys/options", tok.Reveal(), secret.Secret{}, nil))
	if res.Status != http.StatusForbidden || res.Code() != string(apierrors.SudoRequired) {
		t.Fatalf("begin without sudo: %d %s", res.Status, res.Body)
	}
	cookie := sudoCookie(t, w.p, tok.Reveal(), u.Password)
	res = w.p.Do(pkRequest(http.MethodPost, "/api/client/account/passkeys/options", cookie, secret.Secret{}, nil))
	if res.Status != http.StatusOK || res.Header.Get("Cache-Control") != "no-store" {
		t.Fatalf("begin: %d %s", res.Status, res.Body)
	}
	browser := browserCookieOf(t, res)
	if !auth.ValidBrowserBinding(browser) {
		t.Fatal("the begin set no browser cookie")
	}
	var opts optionsBody
	res.JSON(t, &opts)
	var pub struct {
		RP struct {
			ID   string `json:"id"`
			Name string `json:"name"`
		} `json:"rp"`
		User struct {
			ID   string `json:"id"`
			Name string `json:"name"`
		} `json:"user"`
		Attestation            string `json:"attestation"`
		AuthenticatorSelection struct {
			ResidentKey      string `json:"residentKey"`
			UserVerification string `json:"userVerification"`
		} `json:"authenticatorSelection"`
		PubKeyCredParams []struct {
			Alg int `json:"alg"`
		} `json:"pubKeyCredParams"`
	}
	if err := json.Unmarshal(opts.PublicKey, &pub); err != nil {
		t.Fatal(err)
	}
	if pub.RP.ID != pkRPID || pub.RP.Name != "Halvo" || pub.Attestation != "none" || pub.AuthenticatorSelection.ResidentKey != "required" ||
		pub.AuthenticatorSelection.UserVerification != "required" || len(pub.PubKeyCredParams) != 3 || pub.User.Name != u.Username ||
		strings.Contains(string(opts.PublicKey), u.ID) || !ids.Valid(ids.WebAuthnChallenge, opts.ChallengeID) ||
		!opts.ExpiresAt.Equal(w.p.Clock.Now().Add(auth.PasskeyChallengeTTL)) {
		t.Fatalf("creation options %s %+v", opts.PublicKey, pub)
	}

	resp, cred, err := w.a.Create(opts.PublicKey, true, true, false, 0, 1, webauthntest.Tweak{})
	if err != nil {
		t.Fatal(err)
	}
	res = w.p.Do(pkRequest(http.MethodPost, "/api/client/account/passkeys", cookie, browser,
		map[string]any{"challenge_id": opts.ChallengeID, "credential": resp, "name": "Mein Laptop – Büro"}))
	if res.Status != http.StatusCreated {
		t.Fatalf("register: %d %s", res.Status, res.Body)
	}
	var reg struct {
		Passkey struct {
			ID             string     `json:"id"`
			Name           string     `json:"name"`
			LastUsedAt     *time.Time `json:"last_used_at"`
			BackupEligible bool       `json:"backup_eligible"`
			Suspect        bool       `json:"suspect"`
		} `json:"passkey"`
		RecoveryCodes *struct {
			Codes []string `json:"codes"`
		} `json:"recovery_codes"`
	}
	res.JSON(t, &reg)
	if !ids.Valid(ids.Passkey, reg.Passkey.ID) || reg.Passkey.Name != "Mein Laptop – Büro" || reg.Passkey.LastUsedAt != nil ||
		!reg.Passkey.BackupEligible || reg.Passkey.Suspect || reg.RecoveryCodes == nil || len(reg.RecoveryCodes.Codes) != auth.RecoveryCodeCount {
		t.Fatalf("registered %s", res.Body)
	}
	if ev := w.rec.Events(t, activity.AccountPasskeyAdd); len(ev) != 1 || ev[0].Subject("passkey") != reg.Passkey.ID ||
		ev[0].Subject("user") != u.ID || ev[0].Properties["name"] != "Mein Laptop – Büro" {
		t.Fatalf("passkey.add %+v", ev)
	}
	if m := w.m.Last(t, auth.TemplateFactorAdded, u.ID); m.Data["kind"] != "passkey" {
		t.Fatalf("factor_added %+v", m)
	}
	st, err := w.p.App.Auth.MfaStatus(context.Background(), mustAuthenticate(t, w.p, secret.New(cookie)))
	if err != nil || st.Passkeys != 1 || len(st.Factors) != 1 || st.Factors[0] != auth.FactorPasskey {
		t.Fatalf("mfa status %+v %v", st, err)
	}

	// The list never shows key material or the counter.
	res = w.p.Do(pkRequest(http.MethodGet, "/api/client/account/passkeys", cookie, secret.Secret{}, nil))
	if res.Status != http.StatusOK || strings.Contains(string(res.Body), "public") || strings.Contains(string(res.Body), "sign") ||
		strings.Contains(string(res.Body), "credential") || !strings.Contains(string(res.Body), reg.Passkey.ID) {
		t.Fatalf("list: %d %s", res.Status, res.Body)
	}

	// Usernameless login over HTTP in a fresh browser: the begin is the same
	// for everyone (no allowCredentials, UV required).
	res = w.p.Do(pkRequest(http.MethodPost, "/api/client/auth/passkey/options", "", secret.Secret{}, nil))
	if res.Status != http.StatusOK {
		t.Fatalf("login begin: %d %s", res.Status, res.Body)
	}
	other := browserCookieOf(t, res)
	res.JSON(t, &opts)
	if strings.Contains(string(opts.PublicKey), "allowCredentials") || !strings.Contains(string(opts.PublicKey), `"userVerification":"required"`) ||
		!strings.Contains(string(opts.PublicKey), `"rpId":"`+pkRPID+`"`) {
		t.Fatalf("request options %s", opts.PublicKey)
	}
	assertion, err := w.a.Get(opts.PublicKey, cred, webauthntest.Tweak{})
	if err != nil {
		t.Fatal(err)
	}
	res = w.p.Do(pkRequest(http.MethodPost, "/api/client/auth/passkey/verify", "", other,
		map[string]any{"challenge_id": opts.ChallengeID, "credential": assertion}))
	if res.Status != http.StatusOK {
		t.Fatalf("login: %d %s", res.Status, res.Body)
	}
	var login struct {
		State string `json:"state"`
		User  struct {
			ID string `json:"id"`
		} `json:"user"`
	}
	res.JSON(t, &login)
	if login.State != "authenticated" || login.User.ID != u.ID {
		t.Fatalf("login result %s", res.Body)
	}
	sess := mustAuthenticate(t, w.p, secret.New(sessionCookieOf(t, res)))
	if sess.Method != auth.MethodPasskey || !slicesEqual(sess.Factors, auth.FactorSet{auth.SatisfiedPasskeyUV}) {
		t.Fatalf("session %+v", sess)
	}
	if ev := w.rec.Events(t, activity.AuthLogin); ev[len(ev)-1].Properties["method"] != "passkey" {
		t.Fatalf("auth:login %+v", ev[len(ev)-1])
	}
	count, _, used := w.passkeyRow(reg.Passkey.ID)
	if count != 1 || used == nil {
		t.Fatalf("after login: count %d used %v", count, used)
	}

	// Rename needs sudo; the event carries both names.
	res = w.p.Do(pkRequest(http.MethodPatch, "/api/client/account/passkeys/"+reg.Passkey.ID, sessionCookieOf(t, res), secret.Secret{},
		map[string]string{"name": "Phone"}))
	if res.Status != http.StatusForbidden || res.Code() != string(apierrors.SudoRequired) {
		t.Fatalf("rename without sudo: %d %s", res.Status, res.Body)
	}
	res = w.p.Do(pkRequest(http.MethodPatch, "/api/client/account/passkeys/"+reg.Passkey.ID, cookie, secret.Secret{},
		map[string]string{"name": "Phone"}))
	if res.Status != http.StatusOK || !strings.Contains(string(res.Body), `"name":"Phone"`) {
		t.Fatalf("rename: %d %s", res.Status, res.Body)
	}
	if ev := w.rec.Events(t, activity.AccountPasskeyRename); len(ev) != 1 || ev[0].Properties["old_name"] != "Mein Laptop – Büro" ||
		ev[0].Properties["new_name"] != "Phone" || ev[0].Subject("passkey") != reg.Passkey.ID {
		t.Fatalf("passkey.rename %+v", ev)
	}
	for _, bad := range []any{map[string]string{"name": ""}, map[string]string{"name": strings.Repeat("ä", 65)}, map[string]any{"name": "x", "extra": 1}} {
		res = w.p.Do(pkRequest(http.MethodPatch, "/api/client/account/passkeys/"+reg.Passkey.ID, cookie, secret.Secret{}, bad))
		if res.Status != http.StatusUnprocessableEntity {
			t.Fatalf("rename %v: %d %s", bad, res.Status, res.Body)
		}
	}
	res = w.p.Do(pkRequest(http.MethodPatch, "/api/client/account/passkeys/"+ids.New(ids.Passkey), cookie, secret.Secret{},
		map[string]string{"name": "x"}))
	if res.Status != http.StatusNotFound {
		t.Fatalf("rename unknown: %d %s", res.Status, res.Body)
	}
}

func slicesEqual(a, b auth.FactorSet) bool {
	return strings.Join(a, ",") == strings.Join(b, ",")
}

// SPEC-0009 AC-08, D1, D4, D7, D39: a password user with a passkey is
// mfa_pending; the passkey second factor (UV preferred, allowCredentials
// of the user) completes it on a new session ID; a failed assertion counts
// on the attempt gate (D4) and answers challenge_invalid; a user without a
// passkey gets no challenge.
// AC: SPEC-0009 AC-08
func TestPasskeySecondFactor(t *testing.T) {
	w := newPkWorld(t)
	ctx := context.Background()
	u := w.p.CreateUser("pk-bob", false)
	cred, _, _ := w.enrollPasskey(u)

	pending, _ := w.pending(u)
	if kinds, _ := w.p.App.Auth.UserFactors(ctx, nil, u.ID); len(kinds) != 1 || kinds[0] != auth.FactorPasskey {
		t.Fatalf("factors %v", kinds)
	}
	o, err := w.p.App.Auth.BeginMfaPasskey(ctx, pending, w.browser, testClient)
	if err != nil {
		t.Fatal(err)
	}
	if o.Request.UserVerification != "preferred" || len(o.Request.AllowedCredentials) != 1 {
		t.Fatalf("mfa options %+v", o.Request)
	}
	// UV preferred: an assertion without UV completes the second factor.
	resp, err := w.a.Get(o.Request, cred, webauthntest.Tweak{NoUV: true})
	if err != nil {
		t.Fatal(err)
	}
	res, err := w.p.App.Auth.VerifyMfaPasskey(ctx, pending, o.ChallengeID, mustJSON(t, resp), w.browser, testClient)
	if err != nil {
		t.Fatal(err)
	}
	if res.Session.State != auth.StateAuthenticated || res.Session.ID == pending.ID || res.Session.Method != auth.MethodPassword ||
		!slicesEqual(res.Session.Factors, auth.FactorSet{auth.SatisfiedPassword, auth.SatisfiedPasskey}) {
		t.Fatalf("completed %+v", res.Session)
	}
	if ev := w.rec.Events(t, activity.AuthMfaSuccess); len(ev) != 1 || ev[0].Properties["kind"] != "passkey" {
		t.Fatalf("mfa.success %+v", ev)
	}

	// Failed assertions count on the attempt gate: from 5 the account is
	// locked, also for a new begin.
	pending, _ = w.pending(u)
	for i := range auth.MfaAccountThreshold {
		o, err := w.p.App.Auth.BeginMfaPasskey(ctx, pending, w.browser, testClient)
		if err != nil {
			t.Fatalf("attempt %d: %v", i, err)
		}
		resp, err := w.a.Get(o.Request, cred, webauthntest.Tweak{CorruptSignature: true})
		if err != nil {
			t.Fatal(err)
		}
		_, err = w.p.App.Auth.VerifyMfaPasskey(ctx, pending, o.ChallengeID, mustJSON(t, resp), w.browser, testClient)
		wantCode(t, err, apierrors.ChallengeInvalid)
	}
	_, err = w.p.App.Auth.BeginMfaPasskey(ctx, pending, w.browser, testClient)
	wantCode(t, err, apierrors.MfaLocked)
	if ev := w.rec.Events(t, activity.AuthMfaFailure); len(ev) != auth.MfaAccountThreshold || ev[0].Properties["kind"] != "passkey" {
		t.Fatalf("mfa.failure %d", len(ev))
	}

	// No passkey: no challenge (D38: only the factor kinds the user has).
	v := w.p.CreateUser("pk-victor", false)
	w.enrollTotp(v)
	vp, _ := w.pending(v)
	_, err = w.p.App.Auth.BeginMfaPasskey(ctx, vp, w.browser, testClient)
	wantCode(t, err, apierrors.MfaRequired)
	// An authenticated session cannot use the MFA step.
	_, err = w.p.App.Auth.BeginMfaPasskey(ctx, res.Session, w.browser, testClient)
	wantCode(t, err, apierrors.MfaRequired)
}

// SPEC-0009 AC-08, D9, D62, D64, D92: sudo with a user-verified passkey
// rotates the session and writes the ticket (auth:sudo method passkey),
// also with password login switched off; a user without passkeys gets no
// sudo challenge.
// AC: SPEC-0009 AC-08
func TestPasskeySudo(t *testing.T) {
	w := newPkWorld(t)
	ctx := context.Background()
	u := w.p.CreateUser("pk-carol", false)
	cred, _, _ := w.enrollPasskey(u)
	s := w.authed(cred)
	g, err := w.passkeySudo(s, cred, webauthntest.Tweak{})
	if err != nil {
		t.Fatal(err)
	}
	if g.Session.ID == s.ID || !g.SudoUntil.Equal(w.p.Clock.Now().Add(auth.SudoLifetime)) {
		t.Fatalf("sudo %+v", g)
	}
	if ev := w.rec.Events(t, activity.AuthSudo); ev[len(ev)-1].Properties["method"] != "passkey" {
		t.Fatalf("auth:sudo %+v", ev)
	}

	// D92: with password login disabled a passkey still confirms.
	w.p.App.Auth.SetPolicy(func(context.Context, db.DBTX) (auth.Policy, error) {
		return auth.Policy{MfaRequired: auth.MfaRequiredNone, PasswordLogin: false}, nil
	})
	s2 := w.authed(cred)
	if _, err := w.p.App.Auth.EnterSudoPassword(ctx, s2, secret.New(u.Password), testClient); problemCode(err) != apierrors.MfaRequired {
		t.Fatalf("password sudo with password login off: %v", err)
	}
	if _, err := w.passkeySudo(s2, cred, webauthntest.Tweak{}); err != nil {
		t.Fatalf("passkey sudo with password login off: %v", err)
	}
	w.policy(auth.MfaRequiredNone)

	// Over HTTP: method passkey with the challenge and the assertion.
	res, err := w.passkeyLogin(cred, webauthntest.Tweak{})
	if err != nil {
		t.Fatal(err)
	}
	r := w.p.Do(pkRequest(http.MethodPost, "/api/client/auth/sudo/passkey/options", res.Token.Reveal(), w.browser, nil))
	if r.Status != http.StatusOK || !browserCookieOf(t, r).IsZero() {
		t.Fatalf("sudo begin: %d %s (a valid browser cookie is kept)", r.Status, r.Body)
	}
	var opts optionsBody
	r.JSON(t, &opts)
	assertion, err := w.a.Get(opts.PublicKey, cred, webauthntest.Tweak{})
	if err != nil {
		t.Fatal(err)
	}
	for _, bad := range []map[string]any{
		{"method": "passkey", "challenge_id": opts.ChallengeID, "credential": assertion, "password": "x"},
		{"method": "passkey", "challenge_id": opts.ChallengeID},
		{"method": "passkey", "challenge_id": "wac_x", "credential": assertion},
		{"method": "passkey", "challenge_id": opts.ChallengeID, "credential": map[string]any{"id": "x"}},
	} {
		r = w.p.Do(pkRequest(http.MethodPost, "/api/client/auth/sudo", res.Token.Reveal(), w.browser, bad))
		if r.Status != http.StatusUnprocessableEntity || r.Code() != string(apierrors.ValidationFailed) {
			t.Fatalf("sudo body %v: %d %s", bad, r.Status, r.Body)
		}
	}
	// A refused body leaves the challenge open; the finish uses it up.
	r = w.p.Do(pkRequest(http.MethodPost, "/api/client/auth/sudo", res.Token.Reveal(), w.browser,
		map[string]any{"method": "passkey", "challenge_id": opts.ChallengeID, "credential": assertion}))
	if r.Status != http.StatusOK || !strings.Contains(string(r.Body), "sudo_until") || sessionCookieOf(t, r) == res.Token.Reveal() {
		t.Fatalf("sudo: %d %s", r.Status, r.Body)
	}
	r = w.p.Do(pkRequest(http.MethodPost, "/api/client/auth/sudo", sessionCookieOf(t, r), w.browser,
		map[string]any{"method": "passkey", "challenge_id": opts.ChallengeID, "credential": assertion}))
	if r.Status != http.StatusUnprocessableEntity || r.Code() != string(apierrors.ChallengeInvalid) {
		t.Fatalf("second use: %d %s", r.Status, r.Body)
	}

	// A user without passkeys gets no sudo challenge.
	v := w.p.CreateUser("pk-vera", false)
	vs, _ := w.session(v)
	_, err = w.p.App.Auth.BeginSudoPasskey(ctx, vs, w.browser, testClient)
	wantCode(t, err, apierrors.MfaRequired)
}

// SPEC-0009 AC-08, D47 negatives: a challenge is consumed by every finish
// (single use) and refused when presented for another user, another
// session, from another browser, for another purpose (an MFA challenge at
// login or sudo, a sudo challenge as second factor), after its expiry,
// with another auth_version, under another RP ID or origin, and for client
// data of another origin, RP, type or a broken signature.
// AC: SPEC-0009 AC-08
func TestPasskeyChallengeBinding(t *testing.T) {
	w := newPkWorld(t)
	ctx := context.Background()
	alice := w.p.CreateUser("pk-dora", false)
	bob := w.p.CreateUser("pk-emil", false)
	ca, _, _ := w.enrollPasskey(alice)
	cb, _, _ := w.enrollPasskey(bob)

	sudoOptions := func(s auth.Session) *auth.PasskeyOptions {
		t.Helper()
		o, err := w.p.App.Auth.BeginSudoPasskey(ctx, s, w.browser, testClient)
		if err != nil {
			t.Fatal(err)
		}
		return o
	}
	finishSudo := func(s auth.Session, o *auth.PasskeyOptions, cred *webauthntest.Credential, browser secret.Secret) error {
		t.Helper()
		resp, err := w.a.Get(o.Request, cred, webauthntest.Tweak{})
		if err != nil {
			t.Fatal(err)
		}
		_, err = w.p.App.Auth.EnterSudoPasskey(ctx, s, o.ChallengeID, mustJSON(t, resp), browser, testClient)
		return err
	}
	sa, sb := w.authed(ca), w.authed(cb)

	// Cross-user: bob's session presents alice's challenge (and bob's own
	// assertion, which is valid for bob).
	o := sudoOptions(sa)
	if err := finishSudo(sb, o, cb, w.browser); problemCode(err) != apierrors.ChallengeInvalid {
		t.Fatalf("cross-user: %v", err)
	}
	if err := finishSudo(sa, o, ca, w.browser); problemCode(err) != apierrors.ChallengeInvalid {
		t.Fatalf("a refused challenge stays usable: %v", err)
	}
	// Cross-session: another session of alice.
	sa2 := w.authed(ca)
	o = sudoOptions(sa)
	if err := finishSudo(sa2, o, ca, w.browser); problemCode(err) != apierrors.ChallengeInvalid {
		t.Fatalf("cross-session: %v", err)
	}
	// Cross-browser: the same session from another browser (and from none).
	for _, b := range []secret.Secret{auth.NewBrowserBinding(), {}} {
		o = sudoOptions(sa)
		if err := finishSudo(sa, o, ca, b); problemCode(err) != apierrors.ChallengeInvalid {
			t.Fatalf("cross-browser: %v", err)
		}
	}
	// Single use: a successful finish, then the same challenge again.
	o = sudoOptions(sa)
	if err := finishSudo(sa, o, ca, w.browser); err != nil {
		t.Fatal(err)
	}
	sa = w.authed(ca)
	login := w.beginLogin()
	resp, _ := w.a.Get(login.Request, ca, webauthntest.Tweak{})
	if _, err := w.finishLogin(login.ChallengeID, resp, w.browser); err != nil {
		t.Fatal(err)
	}
	resp, _ = w.a.Get(login.Request, ca, webauthntest.Tweak{})
	if _, err := w.finishLogin(login.ChallengeID, resp, w.browser); problemCode(err) != apierrors.ChallengeInvalid {
		t.Fatalf("second finish: %v", err)
	}

	// An MFA challenge at login and at sudo, a sudo challenge as second
	// factor and at login.
	pwUser := w.p.CreateUser("pk-fritz", false)
	cf, _, _ := w.enrollPasskey(pwUser)
	pending, _ := w.pending(pwUser)
	mfa, err := w.p.App.Auth.BeginMfaPasskey(ctx, pending, w.browser, testClient)
	if err != nil {
		t.Fatal(err)
	}
	resp, _ = w.a.Get(mfa.Request, cf, webauthntest.Tweak{})
	if _, err := w.finishLogin(mfa.ChallengeID, resp, w.browser); problemCode(err) != apierrors.ChallengeInvalid {
		t.Fatalf("MFA challenge at login: %v", err)
	}
	sf := w.authed(cf)
	mfa, _ = w.p.App.Auth.BeginMfaPasskey(ctx, pending, w.browser, testClient)
	resp, _ = w.a.Get(mfa.Request, cf, webauthntest.Tweak{})
	if _, err := w.p.App.Auth.EnterSudoPasskey(ctx, sf, mfa.ChallengeID, mustJSON(t, resp), w.browser, testClient); problemCode(err) != apierrors.ChallengeInvalid {
		t.Fatalf("MFA challenge at sudo: %v", err)
	}
	so := sudoOptions(sf)
	resp, _ = w.a.Get(so.Request, cf, webauthntest.Tweak{})
	if _, err := w.p.App.Auth.VerifyMfaPasskey(ctx, pending, so.ChallengeID, mustJSON(t, resp), w.browser, testClient); problemCode(err) != apierrors.ChallengeInvalid {
		t.Fatalf("sudo challenge as second factor: %v", err)
	}
	so = sudoOptions(sf)
	resp, _ = w.a.Get(so.Request, cf, webauthntest.Tweak{})
	if _, err := w.finishLogin(so.ChallengeID, resp, w.browser); problemCode(err) != apierrors.ChallengeInvalid {
		t.Fatalf("sudo challenge at login: %v", err)
	}

	// Expiry (5 min).
	o = sudoOptions(sa)
	w.p.Clock.Advance(auth.PasskeyChallengeTTL)
	if err := finishSudo(sa, o, ca, w.browser); problemCode(err) != apierrors.ChallengeInvalid {
		t.Fatalf("expired: %v", err)
	}
	sa = w.authed(ca)
	// Another auth_version on the challenge row.
	o = sudoOptions(sa)
	w.exec("UPDATE auth.webauthn_challenges SET auth_version = auth_version + 1 WHERE id = $1", o.ChallengeID)
	if err := finishSudo(sa, o, ca, w.browser); problemCode(err) != apierrors.ChallengeInvalid {
		t.Fatalf("auth_version: %v", err)
	}
	// Another relying party between begin and finish.
	o = sudoOptions(sa)
	w.p.App.Auth.SetPublicURL(mustURL(t, "https://other.halvo.test"))
	if err := finishSudo(sa, o, ca, w.browser); problemCode(err) != apierrors.ChallengeInvalid {
		t.Fatalf("other RP: %v", err)
	}
	w.p.App.Auth.SetPublicURL(mustURL(t, pkOrigin))

	// Client data and authenticator data of another origin, RP, ceremony
	// type, challenge or with a broken signature: a failed login.
	before := w.floorCount()
	for name, tw := range map[string]webauthntest.Tweak{
		"origin": {Origin: "https://evil.halvo.test"}, "rp": {RPID: "evil.halvo.test"}, "type": {Type: "webauthn.create"},
		"signature": {CorruptSignature: true}, "challenge": {Challenge: strings.Repeat("A", 43)},
		"user handle": {UserHandle: make([]byte, 32)},
	} {
		if _, err := w.passkeyLogin(ca, tw); problemCode(err) != apierrors.InvalidCredentials {
			t.Fatalf("%s: %v", name, err)
		}
	}
	if w.floorCount() != before+6 {
		t.Fatalf("failed logins took the response floor %d times", w.floorCount()-before)
	}
	failed := w.rec.Events(t, activity.AuthLoginFailed)
	known, unknown := 0, 0
	for _, e := range failed[len(failed)-6:] {
		switch e.Subject("user") {
		case alice.ID:
			known++
		case "":
			unknown++
		}
	}
	if known != 5 || unknown != 1 {
		t.Fatalf("login.failed: %d with the account, %d without", known, unknown)
	}
	// An unknown credential (another authenticator) answers the same way.
	stranger := webauthntest.New(pkRPID, pkOrigin)
	other := w.p.CreateUser("pk-gustav", false)
	so2 := w.sudo(other)
	ropts, err := w.p.App.Auth.BeginPasskeyRegistration(ctx, so2, w.browser)
	if err != nil {
		t.Fatal(err)
	}
	_, ghost, _ := stranger.Create(ropts.Creation, true, true, false, 0, 1, webauthntest.Tweak{}) // never registered
	login = w.beginLogin()
	resp, _ = stranger.Get(login.Request, ghost, webauthntest.Tweak{})
	if _, err := w.finishLogin(login.ChallengeID, resp, w.browser); problemCode(err) != apierrors.InvalidCredentials {
		t.Fatalf("unknown credential: %v", err)
	}
	// A malformed challenge ID.
	if _, err := w.finishLogin("wac_nope", resp, w.browser); problemCode(err) != apierrors.ChallengeInvalid {
		t.Fatalf("malformed id: %v", err)
	}
}

// SPEC-0009 AC-08, D47: the user-verification requirement never weakens
// between begin and finish — a response without UV is refused at login,
// sudo, registration and setup even when the stored session state claims
// "preferred", and the table refuses a weaker requirement for those
// purposes.
// AC: SPEC-0009 AC-08
func TestPasskeyUVDowngrade(t *testing.T) {
	w := newPkWorld(t)
	ctx := context.Background()
	u := w.p.CreateUser("pk-hanna", false)
	cred, _, _ := w.enrollPasskey(u)

	weaken := func(id string) {
		t.Helper()
		w.exec(`UPDATE auth.webauthn_challenges SET session_data = convert_to(replace(convert_from(session_data, 'UTF8'),
			'"userVerification":"required"', '"userVerification":"preferred"'), 'UTF8') WHERE id = $1`, id)
		var data string
		if err := w.p.Pool.QueryRow(ctx, "SELECT convert_from(session_data, 'UTF8') FROM auth.webauthn_challenges WHERE id = $1", id).Scan(&data); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(data, `"userVerification":"preferred"`) {
			t.Fatalf("session data not weakened: %s", data)
		}
	}
	// Login.
	o := w.beginLogin()
	weaken(o.ChallengeID)
	resp, _ := w.a.Get(o.Request, cred, webauthntest.Tweak{NoUV: true})
	if _, err := w.finishLogin(o.ChallengeID, resp, w.browser); problemCode(err) != apierrors.InvalidCredentials {
		t.Fatalf("login without UV: %v", err)
	}
	// Sudo.
	s := w.authed(cred)
	so, err := w.p.App.Auth.BeginSudoPasskey(ctx, s, w.browser, testClient)
	if err != nil {
		t.Fatal(err)
	}
	weaken(so.ChallengeID)
	resp, _ = w.a.Get(so.Request, cred, webauthntest.Tweak{NoUV: true})
	if _, err := w.p.App.Auth.EnterSudoPasskey(ctx, s, so.ChallengeID, mustJSON(t, resp), w.browser, testClient); problemCode(err) != apierrors.ChallengeInvalid {
		t.Fatalf("sudo without UV: %v", err)
	}
	// Registration.
	s = w.authed(cred)
	g, err := w.passkeySudo(s, cred, webauthntest.Tweak{})
	if err != nil {
		t.Fatal(err)
	}
	ro, err := w.p.App.Auth.BeginPasskeyRegistration(ctx, g.Session, w.browser)
	if err != nil {
		t.Fatal(err)
	}
	weaken(ro.ChallengeID)
	cresp, _, _ := w.a.Create(ro.Creation, false, true, false, 0, 1, webauthntest.Tweak{})
	if _, _, err := w.p.App.Auth.RegisterPasskey(ctx, g.Session, auth.PasskeyRegistrationInput{
		ChallengeID: ro.ChallengeID, Credential: mustJSON(t, cresp), Name: "No UV", Browser: w.browser, Client: testClient,
	}); problemCode(err) != apierrors.ChallengeInvalid {
		t.Fatalf("registration without UV: %v", err)
	}
	// The table refuses a weaker requirement for login, sudo and register.
	so, _ = w.p.App.Auth.BeginSudoPasskey(ctx, g.Session, w.browser, testClient)
	if _, err := w.p.Pool.Exec(ctx, "UPDATE auth.webauthn_challenges SET user_verification = 'preferred' WHERE id = $1", so.ChallengeID); err == nil {
		t.Fatal("a sudo challenge with UV preferred was stored")
	}
}

// SPEC-0009 AC-08, D47: two parallel finishes of one challenge — one wins,
// the other is challenge_invalid.
// AC: SPEC-0009 AC-08
func TestPasskeyParallelFinish(t *testing.T) {
	w := newPkWorld(t)
	u := w.p.CreateUser("pk-ida", false)
	cred, _, _ := w.enrollWith(u, true, true, 0, 0) // no counter: both responses carry 0
	for round := range 3 {
		o := w.beginLogin()
		a1, _ := w.a.Get(o.Request, cred, webauthntest.Tweak{})
		a2, _ := w.a.Get(o.Request, cred, webauthntest.Tweak{})
		var wg sync.WaitGroup
		errs := make([]error, 2)
		for i, a := range []map[string]any{a1, a2} {
			wg.Add(1)
			go func() {
				defer wg.Done()
				_, errs[i] = w.finishLogin(o.ChallengeID, a, w.browser)
			}()
		}
		wg.Wait()
		ok, invalid := 0, 0
		for _, err := range errs {
			switch {
			case err == nil:
				ok++
			case problemCode(err) == apierrors.ChallengeInvalid:
				invalid++
			default:
				t.Fatalf("round %d: %v", round, err)
			}
		}
		if ok != 1 || invalid != 1 {
			t.Fatalf("round %d: %d won, %d refused", round, ok, invalid)
		}
	}
	if w.challenges() != 0 {
		t.Fatalf("%d challenges left", w.challenges())
	}
}

// SPEC-0009 AC-08, D6, D47: the counter policy — a count above the stored
// one is accepted, 0 after 0 is accepted, a regression and an equal
// non-zero count mark the credential suspect (event, mail, refused, also
// afterwards with a valid count), and a response that loses the
// compare-and-set is refused.
// AC: SPEC-0009 AC-08
func TestPasskeyCounterPolicy(t *testing.T) {
	for _, c := range []struct {
		stored int64
		count  uint32
		ok     bool
	}{{0, 0, true}, {0, 1, true}, {5, 6, true}, {5, 5, false}, {5, 4, false}, {5, 0, false}, {1<<32 - 2, 1<<32 - 1, true}} {
		if auth.CounterAccepted(c.stored, c.count) != c.ok {
			t.Errorf("stored %d, new %d: want %v", c.stored, c.count, c.ok)
		}
	}
	w := newPkWorld(t)
	ctx := context.Background()

	// 0 → 0: an authenticator without a counter logs in again and again.
	zero := w.p.CreateUser("pk-jan", false)
	cz, pz, _ := w.enrollWith(zero, true, true, 0, 0)
	for range 3 {
		if _, err := w.passkeyLogin(cz, webauthntest.Tweak{}); err != nil {
			t.Fatalf("0 → 0: %v", err)
		}
	}
	if count, suspect, _ := w.passkeyRow(pz.ID); count != 0 || suspect {
		t.Fatalf("0 → 0: count %d suspect %v", count, suspect)
	}

	for name, set := range map[string]func(*webauthntest.Credential){
		"regression": func(c *webauthntest.Credential) { c.Counter, c.Step = 1, 0 },
		"equal":      func(c *webauthntest.Credential) { c.Step = 0 },
		"to zero":    func(c *webauthntest.Credential) { c.Counter, c.Step = 0, 0 },
	} {
		u := w.p.CreateUser("pk-k-"+strings.ReplaceAll(name, " ", "-"), false)
		c, p, _ := w.enrollWith(u, true, true, 3, 1)
		if _, err := w.passkeyLogin(c, webauthntest.Tweak{}); err != nil { // 4 > 3
			t.Fatal(err)
		}
		set(c)
		if _, err := w.passkeyLogin(c, webauthntest.Tweak{}); problemCode(err) != apierrors.PasskeySuspect {
			t.Fatalf("%s: %v", name, err)
		}
		count, suspect, _ := w.passkeyRow(p.ID)
		if !suspect || count != 4 {
			t.Fatalf("%s: count %d suspect %v", name, count, suspect)
		}
		ev := w.rec.Events(t, activity.AccountPasskeySuspect)
		if last := lastEvent(ev); last.Subject("passkey") != p.ID || last.Subject("user") != u.ID || last.Properties["name"] != "Laptop" {
			t.Fatalf("%s: passkey.suspect %+v", name, last)
		}
		if m := w.m.Last(t, auth.TemplatePasskeySuspect, u.ID); m.Data["passkey_id"] != p.ID {
			t.Fatalf("%s: mail %+v", name, m)
		}
		// Refused afterwards, also with a count that advances; the list
		// shows it; the factor stays (the account is not downgraded).
		c.Counter, c.Step = 100, 1
		if _, err := w.passkeyLogin(c, webauthntest.Tweak{}); problemCode(err) != apierrors.PasskeySuspect {
			t.Fatalf("%s: suspect reused: %v", name, err)
		}
		if n := len(w.rec.Events(t, activity.AccountPasskeySuspect)); n != len(ev) {
			t.Fatalf("%s: suspect recorded again", name)
		}
		list, err := w.p.App.Auth.ListPasskeys(ctx, auth.Session{User: auth.User{ID: u.ID}})
		if err != nil || len(list) != 1 || !list[0].Suspect {
			t.Fatalf("%s: list %+v %v", name, list, err)
		}
		if kinds, _ := w.p.App.Auth.UserFactors(ctx, nil, u.ID); len(kinds) != 1 || kinds[0] != auth.FactorPasskey {
			t.Fatalf("%s: factors %v", name, kinds)
		}
		if res := loginAs(t, w.p, u, false); res.Session.State != auth.StateMfaPending {
			t.Fatalf("%s: password login %s", name, res.Session.State)
		}
	}

	// A suspect second factor and a suspect sudo passkey are refused too.
	v := w.p.CreateUser("pk-lena", false)
	cv, pv, _ := w.enrollWith(v, true, true, 0, 1)
	sv := w.authed(cv)
	cv.Step = 0
	if _, err := w.passkeySudo(sv, cv, webauthntest.Tweak{}); problemCode(err) != apierrors.PasskeySuspect {
		t.Fatalf("sudo regression: %v", err)
	}
	if _, suspect, _ := w.passkeyRow(pv.ID); !suspect {
		t.Fatal("sudo regression not marked")
	}
	cv.Step = 1
	pending, _ := w.pending(v)
	mo, _ := w.p.App.Auth.BeginMfaPasskey(ctx, pending, w.browser, testClient)
	resp, _ := w.a.Get(mo.Request, cv, webauthntest.Tweak{})
	if _, err := w.p.App.Auth.VerifyMfaPasskey(ctx, pending, mo.ChallengeID, mustJSON(t, resp), w.browser, testClient); problemCode(err) != apierrors.PasskeySuspect {
		t.Fatalf("suspect second factor: %v", err)
	}

	// A lost compare-and-set: while one login is paused after verifying,
	// another login of the same credential stores a higher count.
	x := w.p.CreateUser("pk-max", false)
	cx, px, _ := w.enrollWith(x, true, true, 0, 1)
	slow := w.beginLogin()
	slowResp, _ := w.a.Get(slow.Request, cx, webauthntest.Tweak{}) // count 1
	fast := w.beginLogin()
	fastResp, _ := w.a.Get(fast.Request, cx, webauthntest.Tweak{}) // count 2
	paused, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	w.p.App.Auth.Hooks.Set(func(_ context.Context, point string) {
		if point != auth.HookWebAuthnVerified {
			return
		}
		first := false
		once.Do(func() { first = true })
		if first {
			close(paused)
			<-release
		}
	})
	var slowErr error
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		_, slowErr = w.finishLogin(slow.ChallengeID, slowResp, w.browser)
	}()
	<-paused
	if _, err := w.finishLogin(fast.ChallengeID, fastResp, w.browser); err != nil {
		t.Fatal(err)
	}
	close(release)
	wg.Wait()
	w.p.App.Auth.Hooks.Set(nil)
	if problemCode(slowErr) != apierrors.ChallengeInvalid {
		t.Fatalf("lost compare-and-set: %v", slowErr)
	}
	if count, suspect, _ := w.passkeyRow(px.ID); count != 2 || suspect {
		t.Fatalf("after the race: count %d suspect %v", count, suspect)
	}
}

// SPEC-0009 AC-08, D6: passkeys only over HTTPS with a domain name or on
// localhost (passkey_unavailable otherwise, also over HTTP routes).
// AC: SPEC-0009 AC-08
func TestPasskeyHTTPSOnly(t *testing.T) {
	w := newPkWorld(t)
	ctx := context.Background()
	for _, c := range []struct {
		url, rp, origin string
	}{
		{"https://panel.example.com", "panel.example.com", "https://panel.example.com"},
		{"https://panel.example.com:443/", "panel.example.com", "https://panel.example.com"},
		{"https://Panel.Example.com:8443/halvo", "panel.example.com", "https://panel.example.com:8443"},
		{"http://localhost:8080", "localhost", "http://localhost:8080"},
		{"http://dev.localhost", "dev.localhost", "http://dev.localhost"},
		{"http://panel.example.com", "", ""},
		{"http://127.0.0.1:8080", "", ""},
		{"https://10.0.0.1", "", ""},
		{"https://[2001:db8::1]", "", ""},
		{"ftp://panel.example.com", "", ""},
	} {
		w.p.App.Auth.SetPublicURL(mustURL(t, c.url))
		rp, origin, ok := w.p.App.Auth.PasskeyRP()
		if rp != c.rp || origin != c.origin || ok != (c.rp != "") {
			t.Errorf("%s: %q %q %v", c.url, rp, origin, ok)
		}
		_, err := w.p.App.Auth.BeginPasskeyLogin(ctx, w.browser, testClient)
		if (err == nil) != ok || (!ok && problemCode(err) != apierrors.PasskeyUnavailable) {
			t.Errorf("%s: begin %v", c.url, err)
		}
	}
	w.p.App.Auth.SetPublicURL(nil)
	res := w.p.Do(pkRequest(http.MethodPost, "/api/client/auth/passkey/options", "", secret.Secret{}, nil))
	if res.Status != http.StatusConflict || res.Code() != string(apierrors.PasskeyUnavailable) {
		t.Fatalf("http begin: %d %s", res.Status, res.Body)
	}
	// The default test panel (http://127.0.0.1) has none either.
	p := paneltest.New(t, paneltest.Options{})
	if _, _, ok := p.App.Auth.PasskeyRP(); ok {
		t.Fatal("an http://127.0.0.1 panel offers passkeys")
	}
}

// SPEC-0009 AC-08, D6, S-09: at most 20 passkeys per user (begin and
// finish), a credential registered twice is a conflict, and at most
// PasskeyLoginBeginsPerIP usernameless begins per client IP and minute.
// AC: SPEC-0009 AC-08
func TestPasskeyLimits(t *testing.T) {
	w := newPkWorld(t)
	ctx := context.Background()
	u := w.p.CreateUser("pk-nora", false)
	s := w.sudo(u)
	o, err := w.p.App.Auth.BeginPasskeyRegistration(ctx, s, w.browser)
	if err != nil {
		t.Fatal(err)
	}
	// A duplicate credential: register, then present the same credential ID
	// in a second registration.
	resp, cred, _ := w.a.Create(o.Creation, true, true, false, 0, 1, webauthntest.Tweak{})
	if _, _, err := w.p.App.Auth.RegisterPasskey(ctx, s, auth.PasskeyRegistrationInput{
		ChallengeID: o.ChallengeID, Credential: mustJSON(t, resp), Name: "One", Browser: w.browser, Client: testClient,
	}); err != nil {
		t.Fatal(err)
	}
	_ = cred
	o, _ = w.p.App.Auth.BeginPasskeyRegistration(ctx, s, w.browser)
	if len(o.Creation.CredentialExcludeList) != 1 {
		t.Fatalf("exclude list %+v", o.Creation.CredentialExcludeList)
	}
	resp2, _, _ := w.a.Create(o.Creation, true, true, false, 0, 1, webauthntest.Tweak{})
	w.exec("UPDATE auth.passkeys SET credential_id = $1 WHERE user_id = $2", decodeB64(t, resp2["rawId"].(string)), u.ID)
	if _, _, err := w.p.App.Auth.RegisterPasskey(ctx, s, auth.PasskeyRegistrationInput{
		ChallengeID: o.ChallengeID, Credential: mustJSON(t, resp2), Name: "Twice", Browser: w.browser, Client: testClient,
	}); problemCode(err) != apierrors.Conflict {
		t.Fatalf("duplicate: %v", err)
	}
	// 20 passkeys: no begin; a begun registration cannot finish as the 21st.
	o, _ = w.p.App.Auth.BeginPasskeyRegistration(ctx, s, w.browser)
	for i := 1; i < auth.PasskeyLimit; i++ {
		w.exec(`INSERT INTO auth.passkeys (id, user_id, credential_id, public_key, sign_count, backup_eligible, backup_state, aaguid, name, created_at)
			VALUES ($1, $2, $3, '\x01', 0, false, false, $4, $5, now())`,
			ids.New(ids.Passkey), u.ID, []byte(fmt.Sprintf("filler-%02d", i)), make([]byte, 16), fmt.Sprintf("Filler %d", i))
	}
	if _, err := w.p.App.Auth.BeginPasskeyRegistration(ctx, s, w.browser); problemCode(err) != apierrors.PasskeyLimitReached {
		t.Fatalf("begin at 20: %v", err)
	}
	resp3, _, _ := w.a.Create(o.Creation, true, true, false, 0, 1, webauthntest.Tweak{})
	if _, _, err := w.p.App.Auth.RegisterPasskey(ctx, s, auth.PasskeyRegistrationInput{
		ChallengeID: o.ChallengeID, Credential: mustJSON(t, resp3), Name: "21st", Browser: w.browser, Client: testClient,
	}); problemCode(err) != apierrors.PasskeyLimitReached {
		t.Fatalf("finish at 20: %v", err)
	}
	// Names: 1–64 characters.
	for _, name := range []string{"", strings.Repeat("x", 65), "a\x00b"} {
		if _, _, err := w.p.App.Auth.RegisterPasskey(ctx, s, auth.PasskeyRegistrationInput{Name: name}); problemCode(err) != apierrors.ValidationFailed {
			t.Fatalf("name %q: %v", name, err)
		}
	}
	// Usernameless begins per IP and minute, never global.
	for i := range auth.PasskeyLoginBeginsPerIP - 1 { // the world's logins used none yet
		if _, err := w.p.App.Auth.BeginPasskeyLogin(ctx, w.browser, testClient); err != nil {
			t.Fatalf("begin %d: %v", i, err)
		}
	}
	if _, err := w.p.App.Auth.BeginPasskeyLogin(ctx, w.browser, testClient); err != nil {
		t.Fatal(err)
	}
	if _, err := w.p.App.Auth.BeginPasskeyLogin(ctx, w.browser, testClient); problemCode(err) != apierrors.RateLimited {
		t.Fatalf("over the limit: %v", err)
	}
	if _, err := w.p.App.Auth.BeginPasskeyLogin(ctx, w.browser, clientAt("192.0.2.77")); err != nil {
		t.Fatalf("another IP: %v", err)
	}
	w.p.Clock.Advance(auth.PasskeyLoginBeginWindow)
	if _, err := w.p.App.Auth.BeginPasskeyLogin(ctx, w.browser, testClient); err != nil {
		t.Fatalf("next window: %v", err)
	}
	// Expired challenges are pruned.
	w.p.Clock.Advance(auth.PasskeyChallengeTTL)
	if err := w.p.App.Auth.Prune(ctx); err != nil {
		t.Fatal(err)
	}
	if n := w.challenges(); n != 0 {
		t.Fatalf("%d challenges after prune", n)
	}
}

// SPEC-0009 AC-08, D7, D9, D14, D90: deletion needs sudo; the last factor
// under enforcement (mfa_last_factor) and the last login method of an
// account without a password (identity_last_login_method) are refused; the
// recovery codes go with the last factor; events and notices.
// AC: SPEC-0009 AC-08
func TestPasskeyDelete(t *testing.T) {
	w := newPkWorld(t)
	ctx := context.Background()
	u := w.p.CreateUser("pk-otto", false)
	cred, p, _ := w.enrollPasskey(u)
	s := w.authed(cred)
	if err := w.p.App.Auth.DeletePasskey(ctx, s, p.ID, testClient); problemCode(err) != apierrors.SudoRequired {
		t.Fatalf("delete without sudo: %v", err)
	}
	g, err := w.passkeySudo(s, cred, webauthntest.Tweak{})
	if err != nil {
		t.Fatal(err)
	}
	s = g.Session
	if err := w.p.App.Auth.DeletePasskey(ctx, s, ids.New(ids.Passkey), testClient); problemCode(err) != apierrors.NotFound {
		t.Fatalf("unknown: %v", err)
	}
	w.policy(auth.MfaRequiredAll)
	if err := w.p.App.Auth.DeletePasskey(ctx, s, p.ID, testClient); problemCode(err) != apierrors.MfaLastFactor {
		t.Fatalf("last factor under enforcement: %v", err)
	}
	w.policy(auth.MfaRequiredNone)
	if err := w.p.App.Auth.DeletePasskey(ctx, s, p.ID, testClient); err != nil {
		t.Fatal(err)
	}
	if st, _ := w.p.App.Auth.MfaStatus(ctx, s); st.Passkeys != 0 || st.RecoveryCodesRemaining != 0 || len(st.Factors) != 0 {
		t.Fatalf("after delete %+v", st)
	}
	if ev := w.rec.Events(t, activity.AccountPasskeyRemove); len(ev) != 1 || ev[0].Subject("passkey") != p.ID || ev[0].Properties["name"] != "Laptop" {
		t.Fatalf("passkey.remove %+v", ev)
	}
	if m := w.m.Last(t, auth.TemplateFactorRemoved, u.ID); m.Data["kind"] != "passkey" {
		t.Fatalf("factor_removed %+v", m)
	}
	if _, err := w.passkeyLogin(cred, webauthntest.Tweak{}); problemCode(err) != apierrors.InvalidCredentials {
		t.Fatalf("deleted passkey logs in: %v", err)
	}

	// With TOTP as well, the recovery codes stay.
	v := w.p.CreateUser("pk-paula", false)
	raw, _ := w.enrollTotp(v)
	sv := w.sudoCode(v, raw)
	_, pv, codes := w.enrollOn(sv, true, true, 0, 1)
	if codes != nil {
		t.Fatal("recovery codes shown again")
	}
	if err := w.p.App.Auth.DeletePasskey(ctx, sv, pv.ID, testClient); err != nil {
		t.Fatal(err)
	}
	if st, _ := w.p.App.Auth.MfaStatus(ctx, sv); st.RecoveryCodesRemaining != auth.RecoveryCodeCount {
		t.Fatalf("recovery codes %d", st.RecoveryCodesRemaining)
	}

	// An account without a password keeps its last passkey.
	x := w.p.CreateUser("pk-quentin", false)
	cx, px, _ := w.enrollPasskey(x)
	cx2, px2, _ := w.enrollOn(w.sudoPasskey(cx), true, true, 0, 1)
	w.exec("UPDATE auth.users SET password_hash = NULL, setup_pending = true WHERE id = $1", x.ID)
	sx := w.sudoPasskey(cx2)
	if err := w.p.App.Auth.DeletePasskey(ctx, sx, px.ID, testClient); err != nil {
		t.Fatalf("one of two: %v", err)
	}
	sx = w.sudoPasskey(cx2)
	if err := w.p.App.Auth.DeletePasskey(ctx, sx, px2.ID, testClient); problemCode(err) != apierrors.IdentityLastLoginMethod {
		t.Fatalf("last login method: %v", err)
	}
}

// sudoPasskey is a sudo session through a passkey login and passkey sudo.
func (w *pkWorld) sudoPasskey(cred *webauthntest.Credential) auth.Session {
	w.t.Helper()
	g, err := w.passkeySudo(w.authed(cred), cred, webauthntest.Tweak{})
	if err != nil {
		w.t.Fatal(err)
	}
	return g.Session
}

// SPEC-0009 AC-08, D38, D39: the first-factor passkey setup of an
// mfa_setup_required session on its setup ticket: authenticated on a new
// ID with ten recovery codes; an account registration challenge cannot
// finish a setup and vice versa; a newer setup begin voids the older
// challenge.
// AC: SPEC-0009 AC-08
func TestPasskeyFirstFactorSetup(t *testing.T) {
	w := newPkWorld(t)
	ctx := context.Background()
	w.policy(auth.MfaRequiredAll)
	u := w.p.CreateUser("pk-rosa", false)
	res := loginAs(t, w.p, u, false)
	if res.Session.State != auth.StateMfaSetupRequired {
		t.Fatalf("state %s", res.Session.State)
	}
	setup := mustAuthenticate(t, w.p, res.Token)

	old, err := w.p.App.Auth.BeginSetupPasskey(ctx, setup, w.browser)
	if err != nil {
		t.Fatal(err)
	}
	o, err := w.p.App.Auth.BeginSetupPasskey(ctx, setup, w.browser)
	if err != nil {
		t.Fatal(err)
	}
	oldResp, _, _ := w.a.Create(old.Creation, true, true, false, 0, 1, webauthntest.Tweak{})
	if _, err := w.p.App.Auth.FinishSetupPasskey(ctx, setup, auth.PasskeyRegistrationInput{
		ChallengeID: old.ChallengeID, Credential: mustJSON(t, oldResp), Name: "Old", Browser: w.browser, Client: testClient,
	}); problemCode(err) != apierrors.ChallengeInvalid {
		t.Fatalf("an older setup challenge: %v", err)
	}
	resp, _, _ := w.a.Create(o.Creation, true, true, false, 0, 1, webauthntest.Tweak{})
	// The setup challenge cannot finish an account registration.
	if _, _, err := w.p.App.Auth.RegisterPasskey(ctx, setup, auth.PasskeyRegistrationInput{
		ChallengeID: o.ChallengeID, Credential: mustJSON(t, resp), Name: "Key", Browser: w.browser, Client: testClient,
	}); err == nil {
		t.Fatal("a setup challenge finished an account registration")
	}
	o, _ = w.p.App.Auth.BeginSetupPasskey(ctx, setup, w.browser)
	resp, cred, _ := w.a.Create(o.Creation, true, true, false, 0, 1, webauthntest.Tweak{})
	done, err := w.p.App.Auth.FinishSetupPasskey(ctx, setup, auth.PasskeyRegistrationInput{
		ChallengeID: o.ChallengeID, Credential: mustJSON(t, resp), Name: "Key", Browser: w.browser, Client: testClient,
	})
	if err != nil {
		t.Fatal(err)
	}
	if done.Session.State != auth.StateAuthenticated || done.Session.ID == setup.ID || len(done.RecoveryCodes) != auth.RecoveryCodeCount {
		t.Fatalf("setup %+v %d", done.Session, len(done.RecoveryCodes))
	}
	var tickets int
	if err := w.p.Pool.QueryRow(ctx, "SELECT count(*) FROM auth.tickets WHERE user_id = $1 AND purpose = 'first_factor'", u.ID).Scan(&tickets); err != nil || tickets != 0 {
		t.Fatalf("setup tickets %d %v", tickets, err)
	}
	if ev := w.rec.Events(t, activity.AccountPasskeyAdd); len(ev) != 1 || ev[0].Subject("user") != u.ID {
		t.Fatalf("passkey.add %+v", ev)
	}
	// The passkey logs in usernameless, even under enforcement (both
	// factors).
	if r, err := w.passkeyLogin(cred, webauthntest.Tweak{}); err != nil || r.Session.State != auth.StateAuthenticated {
		t.Fatalf("login after setup: %v", err)
	}
	// An account registration challenge cannot finish a setup.
	v := w.p.CreateUser("pk-sven", false)
	w.policy(auth.MfaRequiredNone)
	sv := w.sudo(v)
	ro, _ := w.p.App.Auth.BeginPasskeyRegistration(ctx, sv, w.browser)
	w.policy(auth.MfaRequiredAll)
	vres := loginAs(t, w.p, v, false)
	vsetup := mustAuthenticate(t, w.p, vres.Token)
	rresp, _, _ := w.a.Create(ro.Creation, true, true, false, 0, 1, webauthntest.Tweak{})
	if _, err := w.p.App.Auth.FinishSetupPasskey(ctx, vsetup, auth.PasskeyRegistrationInput{
		ChallengeID: ro.ChallengeID, Credential: mustJSON(t, rresp), Name: "Key", Browser: w.browser, Client: testClient,
	}); problemCode(err) != apierrors.ChallengeInvalid {
		t.Fatalf("account challenge at setup: %v", err)
	}
	// Once the user has a factor, the setup begin is refused.
	if _, err := w.p.App.Auth.BeginSetupPasskey(ctx, setup, w.browser); err == nil {
		t.Fatal("setup begin on a completed session")
	}
}

// SPEC-0009 D27, D45, D65 (TASK-0081 L5): disable-mfa and the recovery CLI
// remove passkeys and their challenges; the root guard counts a root who
// can log in with a passkey (not a suspect one, only while passkeys are
// available), also with password login switched off.
func TestPasskeyResetAndRootGuard(t *testing.T) {
	w := newPkWorld(t)
	ctx := context.Background()
	u := w.p.CreateUser("pk-tina", false)
	cred, _, _ := w.enrollPasskey(u)
	w.beginLogin()
	s := w.authed(cred)
	if _, err := w.p.App.Auth.BeginSudoPasskey(ctx, s, w.browser, testClient); err != nil {
		t.Fatal(err)
	}
	if err := w.p.App.Auth.DisableMfa(ctx, u.Email); err != nil {
		t.Fatal(err)
	}
	var keys, open int
	if err := w.p.Pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM auth.passkeys WHERE user_id = $1),
		(SELECT count(*) FROM auth.webauthn_challenges WHERE user_id = $1)`, u.ID).Scan(&keys, &open); err != nil || keys != 0 || open != 0 {
		t.Fatalf("after disable-mfa: %d passkeys, %d challenges %v", keys, open, err)
	}
	if _, err := w.passkeyLogin(cred, webauthntest.Tweak{}); problemCode(err) != apierrors.InvalidCredentials {
		t.Fatalf("login after disable-mfa: %v", err)
	}

	// The root guard.
	a := w.p.CreateUser("pk-root-a", true)
	b := w.p.CreateUser("pk-root-b", true)
	ca, pa, _ := w.enrollPasskey(a)
	_ = ca
	w.exec("UPDATE auth.users SET password_hash = NULL, setup_pending = true WHERE id = $1", a.ID)
	w.exec("UPDATE auth.users SET root_admin = false WHERE id NOT IN ($1, $2)", a.ID, b.ID)
	guard := func() error {
		return db.InTx(ctx, w.p.Pool, func(tx pgx.Tx) error { return w.p.App.Auth.RootGuard().Remove(ctx, tx, b.ID) })
	}
	if err := guard(); err != nil {
		t.Fatalf("a passkey root remains: %v", err)
	}
	w.p.App.Auth.SetPolicy(func(context.Context, db.DBTX) (auth.Policy, error) {
		return auth.Policy{MfaRequired: auth.MfaRequiredNone, PasswordLogin: false}, nil
	})
	if err := guard(); err != nil {
		t.Fatalf("a passkey root with password login off: %v", err)
	}
	w.p.App.Auth.SetPublicURL(mustURL(t, "http://panel.example.com"))
	if err := guard(); problemCode(err) != apierrors.LastRootAdmin {
		t.Fatalf("passkeys unavailable: %v", err)
	}
	w.p.App.Auth.SetPublicURL(mustURL(t, pkOrigin))
	w.exec("UPDATE auth.passkeys SET suspect = true WHERE id = $1", pa.ID)
	if err := guard(); problemCode(err) != apierrors.LastRootAdmin {
		t.Fatalf("a suspect passkey counted: %v", err)
	}
}

func decodeB64(t *testing.T, s string) []byte {
	t.Helper()
	raw, err := base64.RawURLEncoding.DecodeString(s)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// lastEvent is the newest event of an authfake transcript.
func lastEvent(ev []authfake.Event) authfake.Event { return ev[len(ev)-1] }

// Cross-review rv0082 F1, SPEC-0009 D12, D47, D65: the root guard counts a
// remaining root only when it can complete a login. A root whose only
// second factor is a suspect passkey (no TOTP, email MFA or recovery code)
// cannot — its password login is mfa_pending and the passkey is refused —
// with password login on and off; so is a root whose only factor is a
// passkey while passkeys are unavailable. A usable factor next to the
// suspect passkey (TOTP, a recovery code, verified email MFA with mail
// configured) keeps the other root removable.
func TestPasskeyRootGuardUsableFactor(t *testing.T) {
	w := newPkWorld(t)
	ctx := context.Background()
	a := w.p.CreateUser("pk-guard-a", true)
	b := w.p.CreateUser("pk-guard-b", true)
	w.exec("UPDATE auth.users SET root_admin = false WHERE id NOT IN ($1, $2)", a.ID, b.ID)
	cred, key, _ := w.enrollPasskey(a)
	w.exec("UPDATE auth.passkeys SET suspect = true WHERE id = $1", key.ID)
	w.exec("DELETE FROM auth.recovery_codes WHERE user_id = $1", a.ID)
	guard := func() error {
		t.Helper()
		var err error
		_ = db.InTx(ctx, w.p.Pool, func(tx pgx.Tx) error {
			err = w.p.App.Auth.RootGuard().Remove(ctx, tx, b.ID)
			return errRollback // only the decision is tested
		})
		return err
	}
	setPassword := func(on bool) {
		w.p.App.Auth.SetPolicy(func(context.Context, db.DBTX) (auth.Policy, error) {
			return auth.Policy{MfaRequired: auth.MfaRequiredNone, PasswordLogin: on}, nil
		})
	}
	for _, on := range []bool{true, false} {
		setPassword(on)
		pending, _ := w.pending(a)
		o, err := w.p.App.Auth.BeginMfaPasskey(ctx, pending, w.browser, testClient)
		if err != nil {
			t.Fatal(err)
		}
		resp, _ := w.a.Get(o.Request, cred, webauthntest.Tweak{})
		if _, err := w.p.App.Auth.VerifyMfaPasskey(ctx, pending, o.ChallengeID, mustJSON(t, resp), w.browser, testClient); problemCode(err) != apierrors.PasskeySuspect {
			t.Fatalf("password_login=%v: the suspect passkey completed the MFA step: %v", on, err)
		}
		if err := guard(); problemCode(err) != apierrors.LastRootAdmin {
			t.Errorf("password_login=%v: a root with only a suspect passkey counted: %v", on, err)
		}
	}

	// A recovery code next to the suspect passkey.
	w.exec("INSERT INTO auth.recovery_codes (user_id, code_hmac, created_at) VALUES ($1, $2, now())", a.ID, make([]byte, 32))
	for _, on := range []bool{true, false} {
		setPassword(on)
		if err := guard(); err != nil {
			t.Errorf("password_login=%v, suspect passkey + recovery code: %v", on, err)
		}
	}
	w.exec("DELETE FROM auth.recovery_codes WHERE user_id = $1", a.ID)

	// Verified email MFA counts only while mail is configured.
	w.exec("UPDATE auth.users SET email_verified = true WHERE id = $1", a.ID)
	w.exec("INSERT INTO auth.email_mfa (user_id, created_at) VALUES ($1, now())", a.ID)
	w.m.SetConfigured(false)
	if err := guard(); problemCode(err) != apierrors.LastRootAdmin {
		t.Errorf("suspect passkey + email MFA without mail: %v", err)
	}
	w.m.SetConfigured(true)
	if err := guard(); err != nil {
		t.Errorf("suspect passkey + email MFA with mail: %v", err)
	}
	w.exec("UPDATE auth.users SET email_verified = false WHERE id = $1", a.ID)
	if err := guard(); problemCode(err) != apierrors.LastRootAdmin {
		t.Errorf("suspect passkey + email MFA on an unverified address: %v", err)
	}
	w.exec("DELETE FROM auth.email_mfa WHERE user_id = $1", a.ID)

	// TOTP next to the suspect passkey.
	w.exec("INSERT INTO auth.totp_factors (user_id, secret_envelope, last_step, created_at) VALUES ($1, '\\x00', 0, now())", a.ID)
	for _, on := range []bool{true, false} {
		setPassword(on)
		if err := guard(); err != nil {
			t.Errorf("password_login=%v, suspect passkey + TOTP: %v", on, err)
		}
	}
	w.exec("DELETE FROM auth.totp_factors WHERE user_id = $1", a.ID)
	w.exec("DELETE FROM auth.recovery_codes WHERE user_id = $1", a.ID)

	// A usable passkey, but passkeys unavailable: neither the usernameless
	// login nor the passkey MFA step works.
	w.exec("UPDATE auth.passkeys SET suspect = false WHERE id = $1", key.ID)
	setPassword(true)
	if err := guard(); err != nil {
		t.Errorf("a usable passkey: %v", err)
	}
	w.p.App.Auth.SetPublicURL(mustURL(t, "http://panel.example.com"))
	if err := guard(); problemCode(err) != apierrors.LastRootAdmin {
		t.Errorf("passkeys unavailable, passkey as the only factor: %v", err)
	}
	w.p.App.Auth.SetPublicURL(mustURL(t, pkOrigin))
}

var errRollback = errors.New("roll back")

// Cross-review rv0082 F2, SPEC-0009 D47: concurrent sudo begins of one
// session serialize on the session row; each replaces the previous
// challenge, so exactly one stays open (and only the newest one finishes).
func TestPasskeyConcurrentSudoBegin(t *testing.T) {
	w := newPkWorld(t)
	ctx := context.Background()
	u := w.p.CreateUser("pk-burst", false)
	cred, _, _ := w.enrollPasskey(u)
	s := w.authed(cred)
	const n = 8
	opts := make([]*auth.PasskeyOptions, n)
	errs := make([]error, n)
	var wg sync.WaitGroup
	for i := range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			opts[i], errs[i] = w.p.App.Auth.BeginSudoPasskey(ctx, s, w.browser, testClient)
		}()
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Fatalf("begin %d: %v", i, err)
		}
	}
	var open int
	var id string
	if err := w.p.Pool.QueryRow(ctx, "SELECT count(*), max(id) FROM auth.webauthn_challenges WHERE session_id = $1 AND purpose = 'sudo'", s.ID).Scan(&open, &id); err != nil {
		t.Fatal(err)
	}
	if open != 1 {
		t.Fatalf("%d open sudo challenges for one session", open)
	}
	for _, o := range opts {
		resp, _ := w.a.Get(o.Request, cred, webauthntest.Tweak{})
		_, err := w.p.App.Auth.EnterSudoPasskey(ctx, s, o.ChallengeID, mustJSON(t, resp), w.browser, testClient)
		if o.ChallengeID == id {
			if err != nil {
				t.Fatalf("the open challenge: %v", err)
			}
			continue
		}
		if problemCode(err) != apierrors.ChallengeInvalid {
			t.Fatalf("a replaced challenge: %v", err)
		}
	}
	// The table refuses a second open challenge of the session and purpose.
	o, err := w.p.App.Auth.BeginSudoPasskey(ctx, w.authed(cred), w.browser, testClient)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.p.Pool.Exec(ctx, `INSERT INTO auth.webauthn_challenges (id, purpose, user_id, session_id, browser_binding, auth_version,
		rp_id, origin, user_verification, session_data, created_at, expires_at)
		SELECT $2, purpose, user_id, session_id, browser_binding, auth_version, rp_id, origin, user_verification, session_data, created_at, expires_at
		FROM auth.webauthn_challenges WHERE id = $1`, o.ChallengeID, ids.New(ids.WebAuthnChallenge)); err == nil {
		t.Fatal("a second open challenge of one session and purpose was stored")
	}
}
