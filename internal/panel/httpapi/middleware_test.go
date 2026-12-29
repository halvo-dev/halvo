package httpapi_test

import (
	"context"
	"encoding/base64"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/app"
	"github.com/halvo/halvo/internal/panel/httpapi"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/platform/keys"
	"github.com/halvo/halvo/internal/panel/webui"
	"github.com/halvo/halvo/internal/shared/secret"
)

func concretePath(path string) string {
	path = strings.ReplaceAll(path, "{node_id}", "node_01m834d12we2e8b2v8d8353hcz")
	return strings.ReplaceAll(path, "{server_id}", "srv_01m834d12we2ev08cr3baqwge8")
}

// AC-13: http.CrossOriginProtection on every non-safe route, login
// included, with the problem+json deny handler.
// AC: SPEC-0001 AC-13
func TestCrossOriginProtectionOnEveryRoute(t *testing.T) {
	parallelPanelTest(t)
	p := paneltest.New(t, paneltest.Options{})
	admin := p.Login(p.CreateUser("admin", true))
	nonSafe := 0
	for _, r := range permissions.Rules() {
		if r.Method == http.MethodGet || r.Method == http.MethodHead {
			continue
		}
		nonSafe++
		for name, h := range map[string]map[string]string{
			"cross-site fetch metadata": {"Sec-Fetch-Site": "cross-site"},
			"same-site fetch metadata":  {"Sec-Fetch-Site": "same-site"},
			"foreign Origin":            {"Origin": "https://evil.example"},
		} {
			res := p.Do(paneltest.Request{Method: r.Method, Path: concretePath(r.Path), Cookie: admin, Body: "{}", Headers: h})
			if res.Status != http.StatusForbidden || res.Code() != "cross_origin_rejected" ||
				res.Header.Get("Content-Type") != "application/problem+json" {
				t.Errorf("%s %s with %s: %d %s", r.Method, r.Path, name, res.Status, res.Body)
			}
		}
		// Same-origin requests pass the check (whatever the handler says).
		res := p.Do(paneltest.Request{Method: r.Method, Path: concretePath(r.Path), Cookie: admin, Body: "{}",
			Headers: map[string]string{"Sec-Fetch-Site": "same-origin", "Origin": p.URL}})
		if res.Code() == "cross_origin_rejected" {
			t.Errorf("%s %s same-origin rejected", r.Method, r.Path)
		}
	}
	if nonSafe < 8 {
		t.Fatalf("only %d non-safe routes checked", nonSafe)
	}
}

// AC-14: every response carries the security headers; connect-src is
// 'self' plus the enrolled nodes' origins; there are no CORS headers.
// AC: SPEC-0001 AC-14
// AC: SPEC-0003 AC-39
func TestSecurityHeadersOnEveryResponse(t *testing.T) {
	parallelPanelTest(t)
	p := paneltest.New(t, paneltest.Options{})
	admin := p.Login(p.CreateUser("admin", true))
	d := p.EnrollNode("csp")
	node, _ := p.App.Infra.GetNode(context.Background(), nil, d.NodeID)
	_, _ = p.CreateNode("not-enrolled")

	var reqs []paneltest.Request
	for _, r := range permissions.Rules() {
		reqs = append(reqs, paneltest.Request{Method: r.Method, Path: concretePath(r.Path), Cookie: admin, Body: "{}"})
	}
	reqs = append(reqs,
		paneltest.Request{Method: http.MethodGet, Path: "/"},
		paneltest.Request{Method: http.MethodGet, Path: "/servers/abc"},
		paneltest.Request{Method: http.MethodGet, Path: "/api/unknown"},
		paneltest.Request{Method: http.MethodPost, Path: "/api/client/auth/login", Headers: map[string]string{"Sec-Fetch-Site": "cross-site"}},
		paneltest.Request{Method: http.MethodPost, Path: "/halvo.daemon.v1.NodeLink/Hello", Body: "x"},
	)
	enrolled := node.PublicURL
	ws := "ws://" + strings.TrimPrefix(enrolled, "http://")
	for _, r := range reqs {
		res := p.Do(r)
		csp := res.Header.Get("Content-Security-Policy")
		what := r.Method + " " + r.Path
		if csp == "" || strings.Contains(csp, "unsafe-inline") || strings.Contains(csp, "unsafe-eval") {
			t.Errorf("%s: CSP %q", what, csp)
		}
		// SPEC-0003 AC-39: form-action is 'self' plus exactly the enrolled
		// node origins (the File API download form, D8).
		if !strings.Contains(csp, "form-action 'self' "+enrolled+";") {
			t.Errorf("%s: CSP %q has no form-action with the node origin", what, csp)
		}
		if !strings.Contains(csp, "connect-src 'self' "+enrolled+" "+ws+";") || !strings.Contains(csp, "frame-ancestors 'none'") ||
			!strings.Contains(csp, "script-src 'self'") || strings.Contains(csp, "18000") {
			t.Errorf("%s: CSP %q lacks a directive or lists a node that is not enrolled", what, csp)
		}
		if res.Header.Get("X-Content-Type-Options") != "nosniff" || res.Header.Get("Referrer-Policy") != "same-origin" {
			t.Errorf("%s: headers %v", what, res.Header)
		}
		// Audit WEB-07 (TASK-0230): Trusted Types is enforced, with the
		// SPA's one policy.
		if !strings.Contains(csp, "require-trusted-types-for 'script'; trusted-types halvo;") {
			t.Errorf("%s: CSP %q does not enforce Trusted Types", what, csp)
		}
		// Audit WEB-18 (TASK-0230): powerful features the panel never uses
		// are off for the page and every frame.
		if pp := res.Header.Get("Permissions-Policy"); !strings.Contains(pp, "camera=()") || !strings.Contains(pp, "microphone=()") ||
			!strings.Contains(pp, "geolocation=()") || !strings.Contains(pp, "usb=()") || !strings.Contains(pp, "payment=()") {
			t.Errorf("%s: Permissions-Policy %q", what, pp)
		}
		for k := range res.Header {
			if strings.HasPrefix(strings.ToLower(k), "access-control-") {
				t.Errorf("%s: CORS header %s", what, k)
			}
		}
		if res.Header.Get("Strict-Transport-Security") != "" {
			t.Errorf("%s: HSTS on an http public URL", what)
		}
	}

	// HSTS when the public URL is https.
	// This is a real public-origin transition; advertise the upgraded
	// daemon capability before starting the panel at its new origin.
	d.MustHello(t)
	u, _ := url.Parse("https://panel.example")
	a, err := app.New(app.Options{Pool: p.Pool, Clock: p.Clock, PublicURL: u, Signing: p.Signing})
	if err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	a.Handler.ServeHTTP(rec, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/", nil))
	if !strings.HasPrefix(rec.Header().Get("Strict-Transport-Security"), "max-age=") {
		t.Fatalf("no HSTS with an https public URL: %v", rec.Header())
	}
}

// AC: SPEC-0003 AC-39
func TestContentSecurityPolicyFiltersOrigins(t *testing.T) {
	t.Parallel()
	csp := httpapi.ContentSecurityPolicy([]string{"https://a.example:8443", "https://evil.example; script-src *", "https://a.example:8443", "http://127.0.0.1:1"})
	want := "connect-src 'self' https://a.example:8443 wss://a.example:8443 http://127.0.0.1:1 ws://127.0.0.1:1;"
	if !strings.Contains(csp, want) || strings.Contains(csp, "evil") {
		t.Fatalf("CSP %q", csp)
	}
	// SPEC-0003 AC-39: form-action has exactly the node origins, no
	// WebSocket origin and nothing injected.
	if wantForm := "form-action 'self' https://a.example:8443 http://127.0.0.1:1;"; !strings.Contains(csp, wantForm) {
		t.Fatalf("CSP %q, want %q", csp, wantForm)
	}
	if none := httpapi.ContentSecurityPolicy(nil); !strings.Contains(none, "form-action 'self';") {
		t.Fatalf("CSP without nodes %q", none)
	}
}

// Audit WEB-07 (TASK-0230): every policy, with and without a captcha service,
// makes the browser refuse strings at the DOM XSS sinks; only the SPA's policy
// "halvo" (web/app/src/lib/trusted-types.ts) may create the values, and a
// second policy of that name is refused. Only while the captcha is reCAPTCHA
// the names that Google's script needs are allowed too (TASK-0548).
func TestContentSecurityPolicyRequiresTrustedTypes(t *testing.T) {
	t.Parallel()
	for captcha, policies := range map[string]string{"": "halvo", "off": "halvo", "pow": "halvo", "turnstile": "halvo", "recaptcha": "halvo default goog#html"} {
		csp := httpapi.ContentSecurityPolicyWith([]string{"https://a.example:8443"}, captcha)
		directives := map[string]string{}
		for d := range strings.SplitSeq(csp, ";") {
			name, value, _ := strings.Cut(strings.TrimSpace(d), " ")
			directives[name] = value
		}
		if got := directives["require-trusted-types-for"]; got != "'script'" {
			t.Errorf("%s: require-trusted-types-for %q in %q", captcha, got, csp)
		}
		if got := directives["trusted-types"]; got != policies {
			t.Errorf("%s: trusted-types %q in %q", captcha, got, csp)
		}
	}
}

// The SPA: files from the embedded build, client routes fall back to
// index.html, the placeholder serves when no build exists (SPEC-0001
// § Setup).
func TestWebUI(t *testing.T) {
	t.Parallel()
	build := fstest.MapFS{
		"index.html":    {Data: []byte("<!doctype html><script src=/assets/app.js></script>")},
		"assets/app.js": {Data: []byte("console.log(1)")},
	}
	h := webui.Handler(build)
	get := func(fsys http.Handler, method, path string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		fsys.ServeHTTP(rec, httptest.NewRequestWithContext(context.Background(), method, path, nil))
		return rec
	}
	for path, want := range map[string]string{"/": "<!doctype", "/servers/srv_x": "<!doctype", "/assets/app.js": "console.log"} {
		if rec := get(h, http.MethodGet, path); rec.Code != http.StatusOK || !strings.HasPrefix(rec.Body.String(), want) {
			t.Errorf("%s: %d %q", path, rec.Code, rec.Body.String())
		}
	}
	if rec := get(h, http.MethodGet, "/assets/missing.js"); rec.Code != http.StatusNotFound {
		t.Errorf("missing asset: %d", rec.Code)
	}
	if rec := get(h, http.MethodPost, "/"); rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("POST: %d", rec.Code)
	}
	if rec := get(h, http.MethodGet, "/../../etc/passwd"); rec.Code != http.StatusOK || !strings.HasPrefix(rec.Body.String(), "<!doctype") {
		t.Errorf("traversal: %d %q", rec.Code, rec.Body.String())
	}
	placeholderOnly := webui.Handler(fstest.MapFS{"placeholder.html": {Data: []byte("placeholder")}})
	if rec := get(placeholderOnly, http.MethodGet, "/nodes"); rec.Body.String() != "placeholder" {
		t.Errorf("placeholder: %q", rec.Body.String())
	}
	// The committed embed works without a web build.
	if rec := get(webui.Handler(webui.FS()), http.MethodGet, "/"); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "Halvo") {
		t.Errorf("embedded: %d", rec.Code)
	}
}

// AC-15: logs captured over login, enrollment, Hello/Connect and console
// token issuance contain no password, session token, enrollment token,
// private key or data-path token.
// AC: SPEC-0001 AC-15
func TestLogsContainNoSecrets(t *testing.T) {
	parallelPanelTest(t)
	p := paneltest.New(t, paneltest.Options{})
	u := p.CreateUser("logger", true)
	// Failed and successful logins.
	p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/client/auth/login", Body: map[string]string{"identifier": u.Username, "password": "wrong but long enough"}})
	session := p.Login(u)
	// Node creation and enrollment through the API.
	res := p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/application/nodes", Cookie: session,
		Body: map[string]string{"name": "logs", "public_url": "http://127.0.0.1:9"}})
	var created struct {
		Enrollment struct {
			Token string `json:"token"`
		} `json:"enrollment"`
	}
	res.JSON(t, &created)
	d, _, err := p.EnrollWith(secret.New(created.Enrollment.Token))
	if err != nil {
		t.Fatal(err)
	}
	// A rejected enrollment with the used token, too.
	_, _, _ = p.EnrollWith(secret.New(created.Enrollment.Token))
	d.MustHello(t)
	s := d.Connect(t)
	_ = s.Send(paneltest.Heartbeat())
	srv, _ := p.CreateServer(session, d.NodeID, "")
	tok := p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/client/servers/" + srv + "/console-token", Cookie: session})
	var ct struct {
		Token string `json:"token"`
	}
	tok.JSON(t, &ct)
	// A replayed assertion is logged as a failure, never with its value.
	assertion := d.SignAssertion()
	d.Assertion = func() string { return assertion }
	_, _ = d.Hello(nil, nil)
	_, _ = d.Hello(nil, nil)
	s.Close()

	master, err := keys.LoadMasterKey(p.KeyPath)
	if err != nil {
		t.Fatal(err)
	}
	logs := p.Logs.String()
	if !strings.Contains(logs, "node enrolled") {
		t.Fatalf("the capture saw no enrollment log:\n%s", logs)
	}
	secrets := map[string]string{
		"password":         u.Password,
		"session token":    session,
		"enrollment token": created.Enrollment.Token,
		"console token":    ct.Token,
		"node assertion":   assertion,
		"node private key": base64.StdEncoding.EncodeToString(d.Key.Seed()),
		"node key hex":     hex.EncodeToString(d.Key.Seed()),
		"signing key":      base64.StdEncoding.EncodeToString(p.Signing.Private.RevealBytes()),
		"signing key hex":  hex.EncodeToString(p.Signing.Private.RevealBytes()),
		"master key":       base64.StdEncoding.EncodeToString(master.RevealBytes()),
		"master key hex":   hex.EncodeToString(master.RevealBytes()),
	}
	for name, v := range secrets {
		if v == "" {
			t.Fatalf("%s is empty", name)
		}
		if strings.Contains(logs, v) {
			t.Errorf("the logs contain the %s", name)
		}
	}
	if strings.Contains(logs, "halvo_enroll_") {
		t.Error("the logs contain an enrollment token prefix")
	}
}
