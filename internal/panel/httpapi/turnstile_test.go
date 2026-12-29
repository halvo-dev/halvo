package httpapi_test

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	genactivity "github.com/halvo/halvo/gen/activity"
	gensettings "github.com/halvo/halvo/gen/settings"
	"github.com/halvo/halvo/internal/panel/httpapi"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/settings"
	"github.com/halvo/halvo/internal/shared/ids"
)

// SPEC-0009 D94, D59: the CSP of the SPA document allows
// https://challenges.cloudflare.com in script-src and frame-src only while
// auth.captcha is turnstile; with off or pow nothing names Cloudflare. API
// responses always keep the base policy (the widget loads only in the
// document).
func TestTurnstileCSP(t *testing.T) {
	parallelPanelTest(t)
	p := paneltest.New(t, paneltest.Options{})
	csp := func() string {
		t.Helper()
		res := p.Do(paneltest.Request{Method: http.MethodGet, Path: "/login"})
		return res.Header.Get("Content-Security-Policy")
	}
	set := func(v string) {
		t.Helper()
		if _, err := p.App.Settings.Update(context.Background(), genactivity.Event{Actor: genactivity.Actor{Kind: genactivity.SystemActor}},
			map[string]settings.Change{"auth.captcha": {Value: v}}); err != nil {
			t.Fatal(err)
		}
	}
	if c := csp(); strings.Contains(c, "cloudflare") || !strings.Contains(c, "script-src 'self';") || strings.Contains(c, "frame-src") {
		t.Fatalf("default CSP %q", c)
	}
	set("turnstile")
	c := csp()
	if !strings.Contains(c, "script-src 'self' "+httpapi.TurnstileOrigin+";") || !strings.Contains(c, "frame-src 'self' "+httpapi.TurnstileOrigin+";") ||
		strings.Count(c, "cloudflare") != 2 || !strings.Contains(c, "frame-ancestors 'none'") {
		t.Fatalf("turnstile CSP %q", c)
	}
	if api := p.Do(paneltest.Request{Method: http.MethodGet, Path: "/api/client/health"}).Header.Get("Content-Security-Policy"); strings.Contains(api, "cloudflare") {
		t.Fatalf("API CSP %q", api)
	}
	set("pow")
	if c := csp(); strings.Contains(c, "cloudflare") {
		t.Fatalf("pow CSP %q", c)
	}
}

// The document's CSP for every captcha kind, each from the next page on after the
// change. Only reCAPTCHA adds the two Trusted Types policies its script needs,
// and no kind adds a source to connect-src: the requests Google's script sends
// from the page are not needed for the token. An API response keeps the base
// policy.
//
// Task: TASK-0548 AC-01
func TestCaptchaKindCSP(t *testing.T) {
	parallelPanelTest(t)
	p := paneltest.New(t, paneltest.Options{})
	csp := func(path string) string {
		t.Helper()
		return p.Do(paneltest.Request{Method: http.MethodGet, Path: path}).Header.Get("Content-Security-Policy")
	}
	set := func(values map[string]settings.Change) {
		t.Helper()
		if _, err := p.App.Settings.Update(context.Background(), genactivity.Event{Actor: genactivity.Actor{Kind: genactivity.SystemActor}}, values); err != nil {
			t.Fatal(err)
		}
	}
	policy := func(script, frame, types string) string {
		return "default-src 'self'; script-src 'self'" + script + "; style-src 'self'; img-src 'self' data:; font-src 'self'; connect-src 'self'; " + frame +
			"frame-ancestors 'none'; base-uri 'none'; form-action 'self'; require-trusted-types-for 'script'; trusted-types " + types + "; object-src 'none'"
	}
	base := policy("", "", "halvo")
	// With stored keys, which alone change nothing.
	set(map[string]settings.Change{"auth.recaptcha.site_key": {Value: "site"}, "auth.recaptcha.secret_key": {Value: "secret"}})
	want := map[string]string{
		"off":       base,
		"pow":       base,
		"turnstile": policy(" https://challenges.cloudflare.com", "frame-src 'self' https://challenges.cloudflare.com; ", "halvo"),
		"recaptcha": policy(" https://www.google.com/recaptcha/api.js https://www.gstatic.com/recaptcha/releases/", "frame-src 'self' https://www.google.com/recaptcha/; ",
			"halvo default goog#html"),
	}
	def, _ := gensettings.Describe(gensettings.AuthCaptcha)
	if len(def.Values) != len(want) {
		t.Errorf("the kinds are %v, this test has %d", def.Values, len(want))
	}
	if got := csp("/login"); got != base {
		t.Errorf("out of the box: %q, want %q", got, base)
	}
	for _, kind := range []string{"recaptcha", "pow", "turnstile", "recaptcha", "turnstile", "off", "recaptcha", "off"} {
		set(map[string]settings.Change{"auth.captcha": {Value: kind}})
		if got := csp("/login"); got != want[kind] {
			t.Errorf("%s: %q, want %q", kind, got, want[kind])
		}
		if got := csp("/api/client/health"); got != base {
			t.Errorf("%s, API: %q, want %q", kind, got, base)
		}
	}
}

// SPEC-0009 D13, D34 (TASK-0083 Results): a repeated or malformed OAuth
// callback query parameter answers the same neutral 302 as any other
// failed callback, never the router's 422.
func TestOAuthCallbackRepeatedParameter(t *testing.T) {
	parallelPanelTest(t)
	p := paneltest.New(t, paneltest.Options{})
	p.HTTP.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	base := "/api/client/auth/oauth/" + ids.New(ids.IdentityProvider) + "/callback"
	single := p.Do(paneltest.Request{Method: http.MethodGet, Path: base + "?state=a&code=b"})
	if single.Status != http.StatusFound {
		t.Fatalf("single parameters: %d %s", single.Status, single.Body)
	}
	for _, q := range []string{"?state=a&state=b&code=c", "?state=a&code=b&code=c", "?state=a&code=b&iss=x&iss=y", "?state=%zz"} {
		res := p.Do(paneltest.Request{Method: http.MethodGet, Path: base + q})
		if res.Status != http.StatusFound || res.Header.Get("Location") != single.Header.Get("Location") {
			t.Errorf("%s: %d %q %s, want 302 %q", q, res.Status, res.Header.Get("Location"), res.Body, single.Header.Get("Location"))
		}
	}
}

// SPEC-0009 D19 (S-09): session requests are limited per user and minute
// by api.rate_limit.session: beyond it 429 rate_limited with Retry-After,
// another user's bucket is untouched, the next minute allows again, and
// API-key requests are not counted in the session bucket.
func TestSessionRateLimit(t *testing.T) {
	parallelPanelTest(t)
	var p *paneltest.Panel
	p = paneltest.New(t, paneltest.Options{SessionRate: func(ctx context.Context) (int, error) {
		n, err := p.App.Settings.Int(ctx, nil, "api.rate_limit.session")
		return int(n), err
	}})
	if _, err := p.App.Settings.Update(context.Background(), genactivity.Event{Actor: genactivity.Actor{Kind: genactivity.SystemActor}},
		map[string]settings.Change{"api.rate_limit.session": {Value: json.Number("3")}}); err != nil {
		t.Fatal(err)
	}
	a, b := p.CreateUser("limited", false), p.CreateUser("other", false)
	_, bearer := accountKey(t, p, a)
	ca, cb := p.Login(a), p.Login(b)
	get := func(cookie string, h map[string]string) paneltest.Response {
		return p.Do(paneltest.Request{Method: http.MethodGet, Path: "/api/client/account", Cookie: cookie, Headers: h})
	}
	p.Clock.Advance(time.Minute) // a fresh window after the setup requests
	for i := range 3 {
		if res := get(ca, nil); res.Status != http.StatusOK {
			t.Fatalf("request %d: %d %s", i, res.Status, res.Body)
		}
	}
	res := get(ca, nil)
	if res.Status != http.StatusTooManyRequests || res.Code() != "rate_limited" || res.Header.Get("Retry-After") == "" {
		t.Fatalf("fourth request: %d %v %s", res.Status, res.Header, res.Body)
	}
	if res := get(cb, nil); res.Status != http.StatusOK {
		t.Fatalf("another user: %d %s", res.Status, res.Body)
	}
	if res := p.Do(paneltest.Request{Method: http.MethodGet, Path: "/api/client/servers", Headers: bearer}); res.Status != http.StatusOK {
		t.Fatalf("an API key request of the limited user: %d %s", res.Status, res.Body)
	}
	p.Clock.Advance(time.Minute)
	if res := get(ca, nil); res.Status != http.StatusOK {
		t.Fatalf("next minute: %d %s", res.Status, res.Body)
	}
}
