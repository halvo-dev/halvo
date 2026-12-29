package http_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"maps"
	"net/http"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/halvo/halvo/gen/activity"
	"github.com/halvo/halvo/internal/panel/auth"
	"github.com/halvo/halvo/internal/panel/auth/authfake"
	authhttp "github.com/halvo/halvo/internal/panel/auth/http"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/settings"
)

// SPEC-0009 AC-26 (TASK-0152; D15, D48, D59, D94): the challenge route and
// the captcha member of login, reset and setup resend through the real
// settings wiring of app.go: off by default, pow with a challenge bound to
// its purpose and the browser cookie, turnstile with the site key only;
// a refused captcha answers 422 captcha_failed after the response floor.

type challengeBody struct {
	Kind       string     `json:"kind"`
	Challenge  *string    `json:"challenge"`
	Difficulty *int       `json:"difficulty"`
	ExpiresAt  *time.Time `json:"expires_at"`
	SiteKey    *string    `json:"site_key"`
}

func setCaptcha(t *testing.T, p *paneltest.Panel, values map[string]any) {
	t.Helper()
	changes := map[string]settings.Change{}
	for k, v := range values {
		changes[k] = settings.Change{Value: v}
	}
	if _, err := p.App.Settings.Update(context.Background(), activity.Event{Actor: activity.Actor{Kind: activity.SystemActor}}, changes); err != nil {
		t.Fatal(err)
	}
}

func getChallenge(t *testing.T, p *paneltest.Panel, purpose, browser string) (paneltest.Response, challengeBody) {
	t.Helper()
	req := paneltest.Request{Method: http.MethodGet, Path: "/api/client/auth/captcha?purpose=" + purpose}
	if browser != "" {
		req.Headers = map[string]string{"Cookie": authhttp.CaptchaCookieName + "=" + browser}
	}
	res := p.Do(req)
	var body challengeBody
	if res.Status == http.StatusOK {
		res.JSON(t, &body)
	}
	return res, body
}

func captchaCookie(res paneltest.Response) *http.Cookie {
	for _, c := range (&http.Response{Header: res.Header}).Cookies() {
		if c.Name == authhttp.CaptchaCookieName {
			return c
		}
	}
	return nil
}

func solveWire(t *testing.T, wire string, difficulty int) map[string]string {
	t.Helper()
	raw, err := base64.RawURLEncoding.DecodeString(wire)
	if err != nil || len(raw) != 70 {
		t.Fatalf("challenge %q", wire)
	}
	n := auth.SolvePow(raw[:auth.PowChallengeLen], difficulty)
	return map[string]string{"kind": "pow", "challenge": wire, "nonce": base64.RawURLEncoding.EncodeToString(n)}
}

func TestCaptchaRoutes(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	_, m := authfake.Install(p)
	m.SetConfigured(true)
	u := p.CreateUser("captcha", false)

	// The product default is off: no challenge, no cookie, no captcha
	// needed (D59).
	res, body := getChallenge(t, p, "login", "")
	if res.Status != http.StatusOK || body.Kind != "off" || body.Challenge != nil || body.SiteKey != nil || captchaCookie(res) != nil ||
		res.Header.Get("Cache-Control") != "no-store" {
		t.Fatalf("off: %d %s", res.Status, res.Body)
	}
	if post(p, "/api/client/auth/login", map[string]any{"identifier": u.Username, "password": u.Password}, "").Status != http.StatusOK {
		t.Fatal("login without captcha while off")
	}
	if res, _ := getChallenge(t, p, "admin", ""); res.Status != http.StatusUnprocessableEntity && res.Status != http.StatusBadRequest {
		t.Fatalf("unknown purpose: %d %s", res.Status, res.Body)
	}

	// pow through the settings store.
	setCaptcha(t, p, map[string]any{"auth.captcha": "pow", "auth.captcha.pow_difficulty": json.Number("16")})
	res, body = getChallenge(t, p, "login", "")
	c := captchaCookie(res)
	if res.Status != http.StatusOK || body.Kind != "pow" || body.Challenge == nil || !regexp.MustCompile(`^[A-Za-z0-9_-]{94}$`).MatchString(*body.Challenge) ||
		body.Difficulty == nil || *body.Difficulty != 16 || body.ExpiresAt == nil || !body.ExpiresAt.Equal(p.Clock.Now().Add(auth.PowTTL).Truncate(time.Second)) ||
		body.SiteKey != nil || c == nil || !c.HttpOnly || !c.Secure || c.Path != "/" || c.SameSite != http.SameSiteStrictMode {
		t.Fatalf("pow: %d %s %+v", res.Status, res.Body, c)
	}
	// A well-formed cookie is kept, not replaced.
	if again, _ := getChallenge(t, p, "login", c.Value); captchaCookie(again) != nil {
		t.Fatal("a valid captcha cookie was replaced")
	}

	// Login: missing and malformed captchas, then a solved one.
	_ = p.Waits.Take()
	noCaptcha := post(p, "/api/client/auth/login", map[string]any{"identifier": u.Username, "password": u.Password}, "")
	if noCaptcha.Status != http.StatusUnprocessableEntity || noCaptcha.Code() != "captcha_failed" {
		t.Fatalf("login without captcha: %d %s", noCaptcha.Status, noCaptcha.Body)
	}
	if waits := p.Waits.Take(); len(waits) != 1 || waits[0] != auth.ResponseFloor {
		t.Fatalf("captcha_failed floor waits %v", waits)
	}
	for _, bad := range []any{
		map[string]any{"kind": "pow", "challenge": "short", "nonce": "AAAAAAAAAAA"},
		map[string]any{"kind": "pow", "challenge": *body.Challenge, "nonce": "AAAAAAAAAAAA"},
		map[string]any{"kind": "pow", "challenge": *body.Challenge, "nonce": "AAAAAAAAAAA", "extra": 1},
		map[string]any{"kind": "magic"},
		map[string]any{"kind": "turnstile", "token": strings.Repeat("a", auth.TurnstileMaxToken+1)},
		map[string]any{"kind": "turnstile", "token": "with space"},
		map[string]any{"kind": "recaptcha", "token": strings.Repeat("a", auth.RecaptchaMaxToken+1)},
		map[string]any{"kind": "recaptcha", "token": "with space"},
		"pow",
	} {
		r := post(p, "/api/client/auth/login", map[string]any{"identifier": u.Username, "password": u.Password, "captcha": bad}, "")
		if r.Status != http.StatusUnprocessableEntity || r.Code() != "validation_failed" {
			t.Fatalf("malformed captcha %v: %d %s", bad, r.Status, r.Body)
		}
	}
	sol := solveWire(t, *body.Challenge, *body.Difficulty)
	ok := post(p, "/api/client/auth/login", map[string]any{"identifier": u.Username, "password": u.Password, "captcha": sol}, "")
	if ok.Status != http.StatusOK {
		t.Fatalf("solved login: %d %s", ok.Status, ok.Body)
	}
	replay := post(p, "/api/client/auth/login", map[string]any{"identifier": u.Username, "password": u.Password, "captcha": sol}, "")
	if replay.Code() != "captcha_failed" {
		t.Fatalf("replayed login: %d %s", replay.Status, replay.Body)
	}
	// A wrong password with a valid captcha is still invalid_credentials.
	_, body = getChallenge(t, p, "login", c.Value)
	wrong := post(p, "/api/client/auth/login", map[string]any{"identifier": u.Username, "password": "wrong password", "captcha": solveWire(t, *body.Challenge, 16)}, "")
	if wrong.Code() != "invalid_credentials" {
		t.Fatalf("wrong password: %d %s", wrong.Status, wrong.Body)
	}

	// Reset and setup resend: the purpose decides; refusals after the floor.
	for _, tc := range []struct{ path, purpose, other string }{
		{"/api/client/auth/password-reset", "reset", "setup"},
		{"/api/client/auth/account-setup/resend", "setup", "reset"},
	} {
		_ = p.Waits.Take()
		if r := post(p, tc.path, map[string]any{"email": u.Email}, ""); r.Code() != "captcha_failed" {
			t.Fatalf("%s without captcha: %d %s", tc.path, r.Status, r.Body)
		}
		if waits := p.Waits.Take(); len(waits) != 1 || waits[0] != auth.ResponseFloor {
			t.Fatalf("%s floor %v", tc.path, waits)
		}
		_, other := getChallenge(t, p, tc.other, c.Value)
		if r := post(p, tc.path, map[string]any{"email": u.Email, "captcha": solveWire(t, *other.Challenge, 16)}, ""); r.Code() != "captcha_failed" {
			t.Fatalf("%s with a %s challenge: %d %s", tc.path, tc.other, r.Status, r.Body)
		}
		_, own := getChallenge(t, p, tc.purpose, c.Value)
		if r := post(p, tc.path, map[string]any{"email": u.Email, "captcha": solveWire(t, *own.Challenge, 16)}, ""); r.Status != http.StatusAccepted || len(r.Body) != 0 {
			t.Fatalf("%s solved: %d %s", tc.path, r.Status, r.Body)
		}
	}
	if len(m.Mails(t, auth.TemplatePasswordReset)) != 1 {
		t.Fatal("the solved reset did not mail exactly once")
	}

	// turnstile: the site key only, never the secret key; no cookie.
	const siteKey, secretKey = "0x4AAAAAAAsite", "0x4AAAAAAA-secret-value" //nolint:gosec // fake test values
	setCaptcha(t, p, map[string]any{"auth.captcha": "turnstile", "auth.turnstile.site_key": siteKey, "auth.turnstile.secret_key": secretKey})
	res, body = getChallenge(t, p, "setup", "")
	if res.Status != http.StatusOK || body.Kind != "turnstile" || body.SiteKey == nil || *body.SiteKey != siteKey || body.Challenge != nil ||
		strings.Contains(string(res.Body), secretKey) || captchaCookie(res) != nil {
		t.Fatalf("turnstile: %d %s", res.Status, res.Body)
	}
	if kind, err := p.App.Auth.CaptchaProvider(context.Background()); err != nil || kind != auth.CaptchaTurnstile {
		t.Fatalf("provider %s %v", kind, err)
	}
	if strings.Contains(p.Logs.String(), secretKey) {
		t.Fatal("the secret key was logged")
	}
}

// S-09: the 11th challenge of a client IP within a minute is 429 with
// Retry-After.
func TestCaptchaChallengeRateLimit(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	setCaptcha(t, p, map[string]any{"auth.captcha": "pow"})
	for i := range auth.CaptchaIssuesPerIP {
		if res, _ := getChallenge(t, p, "login", ""); res.Status != http.StatusOK {
			t.Fatalf("issue %d: %d", i, res.Status)
		}
	}
	res, _ := getChallenge(t, p, "login", "")
	if res.Status != http.StatusTooManyRequests || res.Code() != "rate_limited" || res.Header.Get("Retry-After") == "" {
		t.Fatalf("11th: %d %s", res.Status, res.Body)
	}
}

// siteverifyStub answers every siteverify request with body.
type siteverifyStub struct{ body string }

func (s siteverifyStub) Do(*http.Request) (*http.Response, error) {
	return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(s.body))}, nil
}

// With reCAPTCHA selected in the settings the challenge is the site key alone,
// and all three forms need a token that Google accepts. A refused one answers
// like Turnstile's: captcha_failed after the time a wrong password takes.
//
// Task: TASK-0548 AC-01
func TestRecaptchaRoutes(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	_, m := authfake.Install(p)
	m.SetConfigured(true)
	u := p.CreateUser("captcha", false)
	const siteKey, secretKey = "6LeAAAAA-site", "6LeAAAAA-secret-value"
	setCaptcha(t, p, map[string]any{"auth.captcha": "recaptcha", "auth.recaptcha.site_key": siteKey, "auth.recaptcha.secret_key": secretKey})

	res, body := getChallenge(t, p, "login", "")
	if res.Status != http.StatusOK || body.Kind != "recaptcha" || body.SiteKey == nil || *body.SiteKey != siteKey || body.Challenge != nil ||
		strings.Contains(string(res.Body), secretKey) || captchaCookie(res) != nil {
		t.Fatalf("challenge: %d %s, want the site key alone", res.Status, res.Body)
	}
	forms := []struct {
		path string
		body map[string]any
		ok   int
	}{
		{"/api/client/auth/login", map[string]any{"identifier": u.Username, "password": u.Password}, http.StatusOK},
		{"/api/client/auth/password-reset", map[string]any{"email": u.Email}, http.StatusAccepted},
		{"/api/client/auth/account-setup/resend", map[string]any{"email": u.Email}, http.StatusAccepted},
	}
	for _, form := range forms {
		send := func(captcha any) paneltest.Response {
			body := maps.Clone(form.body)
			if captcha != nil {
				body["captcha"] = captcha
			}
			_ = p.Waits.Take()
			return post(p, form.path, body, "")
		}
		p.App.Auth.SetCaptchaClient(siteverifyStub{`{"success": false, "error-codes": ["timeout-or-duplicate"]}`})
		for name, captcha := range map[string]any{
			"none": nil, "no token": map[string]any{"kind": "recaptcha"}, "a refused token": map[string]any{"kind": "recaptcha", "token": "token"},
		} {
			if got := send(captcha); got.Status != http.StatusUnprocessableEntity || got.Code() != "captcha_failed" {
				t.Errorf("%s with %s: %d %s, want captcha_failed", form.path, name, got.Status, got.Body)
			}
			if waits := p.Waits.Take(); len(waits) != 1 || waits[0] != auth.ResponseFloor {
				t.Errorf("%s with %s waited %v, want %s", form.path, name, waits, auth.ResponseFloor)
			}
		}
		p.App.Auth.SetCaptchaClient(siteverifyStub{`{"success": true, "challenge_ts": "2026-12-27T18:55:39Z", "hostname": "127.0.0.1"}`})
		if got := send(map[string]any{"kind": "recaptcha", "token": strings.Repeat("t", auth.RecaptchaMaxToken)}); got.Status != form.ok {
			t.Errorf("%s with an accepted token: %d %s, want %d", form.path, got.Status, got.Body, form.ok)
		}
	}
	if strings.Contains(p.Logs.String(), secretKey) {
		t.Error("the secret key was logged")
	}
}
