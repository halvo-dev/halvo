package http_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	genactivity "github.com/halvo/halvo/gen/activity"
	apierrors "github.com/halvo/halvo/gen/errors"
	gensettings "github.com/halvo/halvo/gen/settings"
	"github.com/halvo/halvo/internal/panel/activity/activitytest"
	"github.com/halvo/halvo/internal/panel/httpapi"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/platform/config"
	"github.com/halvo/halvo/internal/panel/settings"
	"github.com/halvo/halvo/internal/panel/setup"
	"github.com/halvo/halvo/internal/shared/secret"
)

// setupEnv is a test panel whose handler also listens on a TLS test server,
// so the setup routes see a TLS request (D35).
type setupEnv struct {
	t  *testing.T
	p  *paneltest.Panel
	ts *httptest.Server
	c  *http.Client
}

func newSetupEnv(t *testing.T, o paneltest.Options) *setupEnv {
	t.Helper()
	p := paneltest.New(t, o)
	ts := httptest.NewUnstartedServer(p.App.Handler)
	ts.Config.ErrorLog = log.New(io.Discard, "", 0)
	ts.StartTLS()
	t.Cleanup(ts.Close)
	c := ts.Client()
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &setupEnv{t: t, p: p, ts: ts, c: c}
}

type setupRes struct {
	status  int
	body    []byte
	cookies []*http.Cookie
}

func (r setupRes) code() string {
	var p struct {
		Code string `json:"code"`
	}
	_ = json.Unmarshal(r.body, &p)
	return p.Code
}

func (r setupRes) state(t *testing.T) setupState {
	t.Helper()
	var s setupState
	if err := json.Unmarshal(r.body, &s); err != nil {
		t.Fatalf("state: %v %s", err, r.body)
	}
	return s
}

func (r setupRes) cookie() *http.Cookie {
	for _, c := range r.cookies {
		if c.Name == setup.CookieName {
			return c
		}
	}
	return nil
}

type setupState struct {
	Initialized bool   `json:"initialized"`
	Session     bool   `json:"session"`
	CurrentStep string `json:"current_step"`
	Steps       []struct {
		Step     string `json:"step"`
		State    string `json:"state"`
		Required bool   `json:"required"`
	} `json:"steps"`
	SessionExpiresAt *time.Time `json:"session_expires_at"`
	HandoverURL      *string    `json:"handover_url"`
}

func (s setupState) stepState(name string) string {
	for _, st := range s.Steps {
		if st.Step == name {
			return st.State
		}
	}
	return ""
}

func (e *setupEnv) do(method, path string, body any, cookie string) setupRes {
	e.t.Helper()
	var rd io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			e.t.Fatal(err)
		}
		rd = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(context.Background(), method, e.ts.URL+path, rd)
	if err != nil {
		e.t.Fatal(err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if cookie != "" {
		req.AddCookie(&http.Cookie{Name: setup.CookieName, Value: cookie, Secure: true, HttpOnly: true, SameSite: http.SameSiteStrictMode})
	}
	res, err := e.c.Do(req)
	if err != nil {
		e.t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	data, _ := io.ReadAll(res.Body)
	return setupRes{status: res.StatusCode, body: data, cookies: res.Cookies()}
}

func (e *setupEnv) issue(regenerate bool) string {
	e.t.Helper()
	code, _, err := e.p.App.Setup.IssueCode(context.Background(), regenerate)
	if err != nil {
		e.t.Fatal(err)
	}
	return code.Reveal()
}

func (e *setupEnv) session(code string) string {
	e.t.Helper()
	res := e.do(http.MethodPost, "/api/setup/session", map[string]string{"code": code}, "")
	if res.status != http.StatusCreated || res.cookie() == nil {
		e.t.Fatalf("session: %d %s", res.status, res.body)
	}
	return res.cookie().Value
}

func (e *setupEnv) step(cookie, step string, body map[string]any) setupRes {
	e.t.Helper()
	return e.do(http.MethodPut, "/api/setup/steps/"+step, body, cookie)
}

func want(t *testing.T, r setupRes, status int, code apierrors.Code) {
	t.Helper()
	if r.status != status || (code != "" && r.code() != string(code)) {
		t.Fatalf("got %d %s, want %d %s", r.status, r.body, status, code)
	}
}

// fakeACME records the domains the instance step obtains certificates for;
// with hold set it blocks until hold is closed and records whether its
// context ended meanwhile.
type fakeACME struct {
	mu       sync.Mutex
	domains  []string
	err      error
	hold     chan struct{}
	entered  chan struct{}
	budget   time.Duration
	canceled bool
}

func (f *fakeACME) Obtain(ctx context.Context, domain string) error {
	f.mu.Lock()
	f.domains = append(f.domains, domain)
	if d, ok := ctx.Deadline(); ok {
		f.budget = time.Until(d)
	}
	hold, err := f.hold, f.err
	f.mu.Unlock()
	if hold != nil {
		f.entered <- struct{}{}
		<-hold
		f.mu.Lock()
		f.canceled = ctx.Err() != nil
		f.mu.Unlock()
	}
	return err
}

func (f *fakeACME) seen() ([]string, time.Duration, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.domains...), f.budget, f.canceled
}

func (f *fakeACME) fail(err error) {
	f.mu.Lock()
	f.err = err
	f.mu.Unlock()
}

const adminPassword = "correct horse battery staple"

// SPEC-0012 AC-06, D19, D20, D33, D35, D45(7), D45(8), D49(3): the whole
// wizard over TLS: setup_not_initialized before the code, the code session
// and its cookie, ordered one-shot steps with the settings writes, the
// handover through the fragment token, the admin step through the account
// service and the normal login, the terminal-only recovery and master-key
// steps, completion closing setup with admin:setup.complete, and no secret
// in the log.
// AC: SPEC-0012 AC-06
func TestSetupWizardEndToEnd(t *testing.T) {
	e := newSetupEnv(t, paneltest.Options{})
	acme := &fakeACME{}
	e.p.App.Setup.SetACME(acme)

	// Before `halvo setup code`.
	st := e.do(http.MethodGet, "/api/setup/state", nil, "")
	if st.status != http.StatusOK || st.state(t).Initialized || st.state(t).Session || len(st.state(t).Steps) != 0 {
		t.Fatalf("state before the code: %d %s", st.status, st.body)
	}
	want(t, e.do(http.MethodPost, "/api/setup/session", map[string]string{"code": "AAAA-BBBB-CCCC"}, ""), http.StatusConflict, apierrors.SetupNotInitialized)

	// Plain HTTP is refused (D35).
	plain := e.p.Do(paneltest.Request{Method: http.MethodGet, Path: "/api/setup/state"})
	if plain.Status != http.StatusForbidden || plain.Code() != string(apierrors.Forbidden) {
		t.Fatalf("plain HTTP: %d %s", plain.Status, plain.Body)
	}

	code := e.issue(false)
	if _, _, err := e.p.App.Setup.IssueCode(context.Background(), false); !errors.Is(err, setup.ErrCodeExists) {
		t.Fatalf("second code without --regenerate: %v", err)
	}
	want(t, e.do(http.MethodPost, "/api/setup/session", map[string]string{"code": "AAAA-BBBB-CCCC"}, ""), http.StatusUnauthorized, apierrors.SetupCodeInvalid)
	// Lower case and spaces instead of hyphens are the same code.
	res := e.do(http.MethodPost, "/api/setup/session", map[string]string{"code": strings.ToLower(strings.ReplaceAll(code, "-", " "))}, "")
	if res.status != http.StatusCreated {
		t.Fatalf("session: %d %s", res.status, res.body)
	}
	ck := res.cookie()
	if ck == nil || !ck.HttpOnly || !ck.Secure || ck.SameSite != http.SameSiteStrictMode || ck.Path != "/" || ck.MaxAge != int(setup.SessionValidity/time.Second) {
		t.Fatalf("setup cookie: %+v", ck)
	}
	cookie := ck.Value
	s := res.state(t)
	if !s.Session || s.CurrentStep != "language" || len(s.Steps) != 9 || s.SessionExpiresAt == nil {
		t.Fatalf("state after the code: %s", res.body)
	}
	// The setup cookie never authenticates a panel session.
	if r := e.p.Do(paneltest.Request{Method: http.MethodGet, Path: "/api/client/account", Headers: map[string]string{"Cookie": "__Host-halvo_setup=" + cookie}}); r.Status != http.StatusUnauthorized {
		t.Fatalf("setup cookie on a panel route: %d", r.Status)
	}

	// Without a session, and out of order.
	want(t, e.step("", "language", map[string]any{"action": "complete", "language": "de"}), http.StatusUnauthorized, apierrors.TokenInvalid)
	want(t, e.step(cookie, "admin", map[string]any{"action": "complete", "username": "boss", "email": "boss@example.com", "password": adminPassword}), http.StatusConflict, apierrors.Conflict)
	// A field of another step.
	want(t, e.step(cookie, "language", map[string]any{"action": "complete", "language": "de", "name": "x"}), http.StatusUnprocessableEntity, apierrors.ValidationFailed)
	want(t, e.step(cookie, "language", map[string]any{"action": "skip"}), http.StatusConflict, apierrors.Conflict)

	// Step 2: language writes app.default_locale; one-shot.
	r := e.step(cookie, "language", map[string]any{"action": "complete", "language": "de"})
	want(t, r, http.StatusOK, "")
	if got := r.state(t).stepState("language"); got != "done" {
		t.Fatalf("language state %q", got)
	}
	if v, err := e.p.App.Settings.String(context.Background(), nil, gensettings.AppDefaultLocale); err != nil || v != "de" {
		t.Fatalf("app.default_locale = %q, %v", v, err)
	}
	want(t, e.step(cookie, "language", map[string]any{"action": "complete", "language": "en"}), http.StatusConflict, apierrors.SetupStepDone)
	if v, _ := e.p.App.Settings.String(context.Background(), nil, gensettings.AppDefaultLocale); v != "de" {
		t.Fatalf("a done step changed app.default_locale to %q", v)
	}

	// Step 3: instance writes app.name, obtains the certificate and hands
	// the session over with the token only in the fragment.
	want(t, e.step(cookie, "instance", map[string]any{"action": "complete", "name": "Netzwerk", "domain": "not a domain"}), http.StatusUnprocessableEntity, apierrors.ValidationFailed)
	// An ACME failure is the /domain field error the wizard shows as the
	// certificate failure (review F10); the step stays pending.
	acme.fail(errors.New("no DNS"))
	failed := e.step(cookie, "instance", map[string]any{"action": "complete", "name": "Netzwerk", "domain": "panel.example.com"})
	want(t, failed, http.StatusUnprocessableEntity, apierrors.ValidationFailed)
	if !strings.Contains(string(failed.body), `"/domain"`) {
		t.Fatalf("ACME failure without the /domain pointer: %s", failed.body)
	}
	if got, err := e.p.App.Settings.String(context.Background(), nil, gensettings.AppPublicUrl); err != nil || got != "" {
		t.Fatalf("failed ACME changed public URL: %q, %v", got, err)
	}
	acme.fail(nil)
	r = e.step(cookie, "instance", map[string]any{"action": "complete", "name": "Netzwerk", "domain": "Panel.Example.com"})
	want(t, r, http.StatusOK, "")
	hs := r.state(t)
	if hs.HandoverURL == nil || !strings.HasPrefix(*hs.HandoverURL, "https://panel.example.com/setup#token=") {
		t.Fatalf("handover_url: %s", r.body)
	}
	hu, err := url.Parse(*hs.HandoverURL)
	if err != nil || hu.RawQuery != "" {
		t.Fatalf("handover URL with a query: %v", *hs.HandoverURL)
	}
	token := strings.TrimPrefix(hu.Fragment, "token=")
	if v, _ := e.p.App.Settings.String(context.Background(), nil, gensettings.AppName); v != "Netzwerk" {
		t.Fatalf("app.name = %q", v)
	}
	if d, _ := e.p.App.Setup.Domain(context.Background()); d != "panel.example.com" {
		t.Fatalf("domain %q", d)
	}
	assertPublicURLConsumers(t, e.p, "https://panel.example.com")
	if domains, _, _ := acme.seen(); len(domains) != 2 {
		t.Fatalf("ACME calls %v", domains)
	}

	// Handover: a query token is refused, the body token moves the session,
	// the old session ends and the token is single use.
	want(t, e.do(http.MethodPost, "/api/setup/handover?token="+url.QueryEscape(token), map[string]string{"token": token}, ""), http.StatusBadRequest, apierrors.BadRequest)
	hr := e.do(http.MethodPost, "/api/setup/handover", map[string]string{"token": token}, "")
	want(t, hr, http.StatusOK, "")
	if hr.cookie() == nil || hr.cookie().Value == cookie {
		t.Fatal("handover set no new session cookie")
	}
	old := cookie
	cookie = hr.cookie().Value
	if s := e.do(http.MethodGet, "/api/setup/state", nil, old).state(t); s.Session {
		t.Fatal("the session on the old origin survived the handover")
	}
	want(t, e.do(http.MethodPost, "/api/setup/handover", map[string]string{"token": token}, ""), http.StatusUnauthorized, apierrors.TokenInvalid)

	// Step 4: the root admin through the account service, exactly once.
	adminBody := map[string]any{"action": "complete", "username": "boss", "email": "boss@example.com", "password": adminPassword}
	want(t, e.step(cookie, "admin", map[string]any{"action": "complete", "username": "boss", "email": "boss@example.com", "password": "short"}), http.StatusUnprocessableEntity, apierrors.ValidationFailed)
	want(t, e.step(cookie, "admin", adminBody), http.StatusOK, "")
	again := map[string]any{"action": "complete", "username": "boss2", "email": "boss2@example.com", "password": "another long password here"}
	want(t, e.step(cookie, "admin", again), http.StatusConflict, apierrors.SetupStepDone)
	var users, roots int
	if err := e.p.Pool.QueryRow(context.Background(), `SELECT count(*), count(*) FILTER (WHERE root_admin) FROM auth.users`).Scan(&users, &roots); err != nil || users != 1 || roots != 1 {
		t.Fatalf("users %d, root admins %d, %v", users, roots, err)
	}
	// The operator signs in through the normal login with the password of
	// the step (auth.mfa_required none: authenticated).
	login := e.p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/client/auth/login", Body: map[string]string{"identifier": "boss", "password": adminPassword}})
	if login.Status != http.StatusOK || !strings.Contains(string(login.Body), `"authenticated"`) {
		t.Fatalf("login: %d %s", login.Status, login.Body)
	}
	if bad := e.p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/client/auth/login", Body: map[string]string{"identifier": "boss2", "password": "another long password here"}}); bad.Status == http.StatusOK {
		t.Fatal("the refused second admin step created an account")
	}

	// Step 5: mail is done through the normal API and only marked.
	want(t, e.step(cookie, "mail", map[string]any{"action": "complete", "language": "en"}), http.StatusUnprocessableEntity, apierrors.ValidationFailed)
	want(t, e.step(cookie, "mail", map[string]any{"action": "skip"}), http.StatusOK, "")
	// Step 6 and the master key: terminal actions, confirmed here (D33).
	want(t, e.step(cookie, "recovery", map[string]any{"action": "complete"}), http.StatusConflict, apierrors.Conflict)
	want(t, e.step(cookie, "recovery", map[string]any{"action": "skip"}), http.StatusOK, "")
	want(t, e.step(cookie, "master_key", map[string]any{"action": "complete"}), http.StatusConflict, apierrors.Conflict)
	if err := e.p.App.Setup.MarkMasterKeyExported(context.Background()); err != nil {
		t.Fatal(err)
	}
	want(t, e.step(cookie, "master_key", map[string]any{"action": "complete"}), http.StatusOK, "")
	for _, step := range []string{"backup_target", "node"} {
		want(t, e.step(cookie, step, map[string]any{"action": "skip"}), http.StatusOK, "")
	}
	r = e.step(cookie, "eggs", map[string]any{"action": "complete"})
	want(t, r, http.StatusOK, "")
	if r.state(t).CurrentStep != "" {
		t.Fatalf("a step is still pending: %s", r.body)
	}
	// Resumable: a fresh read shows every step state.
	if s := e.do(http.MethodGet, "/api/setup/state", nil, cookie).state(t); s.stepState("mail") != "skipped" || s.stepState("master_key") != "done" {
		t.Fatalf("resumed state: %+v", s)
	}

	// Step 10: completion.
	want(t, e.do(http.MethodPost, "/api/setup/complete", nil, ""), http.StatusUnauthorized, apierrors.TokenInvalid)
	done := e.do(http.MethodPost, "/api/setup/complete", nil, cookie)
	want(t, done, http.StatusNoContent, "")
	if c := done.cookie(); c == nil || c.MaxAge >= 0 {
		t.Fatalf("completion did not clear the cookie: %+v", c)
	}
	var adminID string
	if err := e.p.Pool.QueryRow(context.Background(), `SELECT id FROM auth.users WHERE username = 'boss'`).Scan(&adminID); err != nil {
		t.Fatal(err)
	}
	activitytest.AssertOne(t, e.p.Pool, genactivity.AdminSetupComplete, activitytest.Actor(genactivity.UserActor, adminID))
	var sessions, tokens int
	if err := e.p.Pool.QueryRow(context.Background(), `SELECT (SELECT count(*) FROM setup.sessions), (SELECT count(*) FROM setup.handover_tokens)`).Scan(&sessions, &tokens); err != nil || sessions != 0 || tokens != 0 {
		t.Fatalf("sessions %d, handover tokens %d left, %v", sessions, tokens, err)
	}
	// Every setup route answers 404 setup_completed, with or without the
	// old cookie, and no new code can be issued.
	for _, c := range []string{"", cookie} {
		want(t, e.do(http.MethodGet, "/api/setup/state", nil, c), http.StatusNotFound, apierrors.SetupCompleted)
		want(t, e.do(http.MethodPost, "/api/setup/session", map[string]string{"code": code}, c), http.StatusNotFound, apierrors.SetupCompleted)
		want(t, e.do(http.MethodPost, "/api/setup/handover", map[string]string{"token": token}, c), http.StatusNotFound, apierrors.SetupCompleted)
		want(t, e.step(c, "eggs", map[string]any{"action": "skip"}), http.StatusNotFound, apierrors.SetupCompleted)
		want(t, e.do(http.MethodPost, "/api/setup/complete", nil, c), http.StatusNotFound, apierrors.SetupCompleted)
	}
	if r := e.p.Do(paneltest.Request{Method: http.MethodGet, Path: "/api/setup/state"}); r.Status != http.StatusNotFound {
		t.Fatalf("plain HTTP after completion: %d", r.Status)
	}
	if _, _, err := e.p.App.Setup.IssueCode(context.Background(), true); !errors.Is(err, setup.ErrSetupCompleted) {
		t.Fatalf("setup code after completion: %v", err)
	}

	// T-I03: no code, token, cookie or password in the log.
	logs := e.p.Logs.String()
	for _, s := range []string{code, strings.ReplaceAll(code, "-", ""), token, cookie, old, adminPassword} {
		if strings.Contains(logs, s) {
			t.Fatalf("a setup secret reached the log")
		}
	}
}

// TASK-0189 AC-02/03/04: the wizard domain reaches real wired consumers,
// and later settings changes are visible without rebuilding the panel.
func assertPublicURLConsumers(t *testing.T, p *paneltest.Panel, origin string) {
	t.Helper()
	ctx := context.Background()
	if got, err := p.App.Settings.String(ctx, nil, gensettings.AppPublicUrl); err != nil || got != origin {
		t.Fatalf("app.public_url = %q, %v", got, err)
	}
	if got := p.App.Infra.PanelOrigin(); got != origin {
		t.Fatalf("node origin = %q", got)
	}
	node, enrollment, err := p.App.Infra.CreateNode(ctx, "url-consumer", "https://node.example.com")
	if err != nil || !strings.Contains(enrollment.Command.Reveal(), origin) {
		t.Fatalf("node command: %v", err)
	}
	enrollment, err = p.App.Infra.IssueEnrollmentToken(ctx, node.ID)
	if err != nil || !strings.Contains(enrollment.Command.Reveal(), origin) {
		t.Fatalf("renewed node command: %v", err)
	}
	u, _ := url.Parse(origin)
	if id, got, ok := p.App.Auth.PasskeyRP(); !ok || id != u.Hostname() || got != origin {
		t.Fatalf("WebAuthn RP = %q, %q, %v", id, got, ok)
	}
	d, err := p.App.MailDelivery.Renderer.Data("password_reset", "en", nil, secret.New("reset-ticket"))
	if err != nil {
		t.Fatal(err)
	}
	rendered, err := p.App.MailDelivery.Renderer.Render("password_reset", "en", d)
	if err != nil || !strings.Contains(rendered.Text, origin+"/password-reset/confirm#token=reset-ticket") || strings.Contains(rendered.Text, "?token=") {
		t.Fatalf("reset mail does not use the current origin and fragment: %v, %s", err, rendered.Text)
	}
	if got := p.App.Auth.RedirectURI("idp_test"); !strings.HasPrefix(got, origin+"/") {
		t.Fatalf("OAuth callback = %q", got)
	}
}

func TestPublicURLChangeAppliesWithoutRestart(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	ctx := context.Background()
	// Prime the consumers on the bootstrap URL, then change the setting.
	_, _, _ = p.App.Auth.PasskeyRP()
	_ = p.App.Infra.PanelOrigin()
	if _, err := p.App.Settings.Update(ctx, genactivity.Event{Actor: genactivity.Actor{Kind: genactivity.SystemActor}},
		map[string]settings.Change{"app.public_url": {Value: "https://new.example.com:8443"}}); err != nil {
		t.Fatal(err)
	}
	assertPublicURLConsumers(t, p, "https://new.example.com:8443")
}

// TASK-0189 S-16: a cached WebAuthn RP cannot survive a failed settings
// read; mail rendering and enrollment fail rather than use a stale host.
func TestPublicURLReadFailureFailsClosed(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	ctx := context.Background()
	if _, err := p.App.Settings.Update(ctx, genactivity.Event{Actor: genactivity.Actor{Kind: genactivity.SystemActor}},
		map[string]settings.Change{"app.public_url": {Value: "https://panel.example.com"}}); err != nil {
		t.Fatal(err)
	}
	if _, _, ok := p.App.Auth.PasskeyRP(); !ok {
		t.Fatal("passkey RP did not initialize")
	}
	p.Pool.Close()
	if _, _, ok := p.App.Auth.PasskeyRP(); ok {
		t.Fatal("passkey RP survived a failed settings read")
	}
	if _, err := p.App.MailDelivery.Renderer.Data("password_reset", "en", nil, secret.New("ticket")); err == nil {
		t.Fatal("mail rendering used a stale URL")
	}
	if _, _, err := p.App.Infra.CreateNode(ctx, "fail-closed", "https://node.example.com"); err == nil {
		t.Fatal("enrollment succeeded with a failed settings read")
	}
}

func TestSetupPublicURLWithoutDomainAndWithEnvironmentLock(t *testing.T) {
	for _, locked := range []bool{false, true} {
		t.Run(map[bool]string{false: "initial", true: "locked"}[locked], func(t *testing.T) {
			e := newSetupEnv(t, paneltest.Options{})
			ctx := context.Background()
			initial, _ := url.Parse("https://192.0.2.10")
			// The test app is already running; model the installed initial
			// origin with its real guarded, event-free setup transaction.
			tx, err := e.p.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := e.p.App.Settings.ApplyInTx(ctx, tx, map[string]settings.Change{"app.public_url": {Value: initial.String()}}); err != nil {
				_ = tx.Rollback(ctx)
				t.Fatal(err)
			}
			if err := tx.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			if locked {
				svc, err := settings.New(e.p.Pool, e.p.Clock, secret.Secret{}, func(k string) string {
					if k == config.EnvPublicURL {
						return initial.String()
					}
					return ""
				}, nil)
				if err != nil {
					t.Fatal(err)
				}
				e.p.App.Setup.Settings = svc
			}
			acme := &fakeACME{}
			e.p.App.Setup.SetACME(acme)
			code := e.issue(false)
			res := e.do(http.MethodPost, "/api/setup/session", map[string]string{"code": code}, "")
			want(t, res, http.StatusCreated, "")
			cookie := res.cookie().Value
			want(t, e.step(cookie, "language", map[string]any{"action": "complete", "language": "en"}), http.StatusOK, "")
			if locked {
				want(t, e.step(cookie, "instance", map[string]any{"action": "complete", "name": "Halvo", "domain": "other.example.com"}), http.StatusConflict, apierrors.SettingLocked)
				if domains, _, _ := acme.seen(); len(domains) != 0 {
					t.Fatal("locked URL started an ACME order")
				}
			}
			res = e.step(cookie, "instance", map[string]any{"action": "complete", "name": "Halvo"})
			want(t, res, http.StatusOK, "")
			if res.state(t).HandoverURL != nil {
				t.Fatal("domain-free setup created a handover")
			}
			got, err := e.p.App.Settings.PublicURL(ctx, nil, nil, false)
			if err != nil || got.String() != initial.String() {
				t.Fatalf("domain-free setup changed initial URL: %v, %v", got, err)
			}
		})
	}
}

// SPEC-0012 D45(8), ADR-0029: with auth.mfa_required covering admins, the
// root admin of the admin step signs in to an mfa_setup_required session
// and enrolls the first factor through SPEC-0009's setup endpoints.
func TestSetupAdminLoginNeedsFactorSetupWhenRequired(t *testing.T) {
	e := newSetupEnv(t, paneltest.Options{})
	if _, err := e.p.App.Settings.Update(context.Background(), genactivity.Event{Actor: genactivity.Actor{Kind: genactivity.SystemActor}},
		map[string]settings.Change{string(gensettings.AuthMfaRequired): {Value: "admins"}}); err != nil {
		t.Fatal(err)
	}
	cookie := e.session(e.issue(false))
	want(t, e.step(cookie, "language", map[string]any{"action": "complete", "language": "en"}), http.StatusOK, "")
	want(t, e.step(cookie, "instance", map[string]any{"action": "complete", "name": "Halvo", "domain": nil}), http.StatusOK, "")
	want(t, e.step(cookie, "admin", map[string]any{"action": "complete", "username": "boss", "email": "boss@example.com", "password": adminPassword}), http.StatusOK, "")
	login := e.p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/client/auth/login", Body: map[string]string{"identifier": "boss@example.com", "password": adminPassword}})
	if login.Status != http.StatusOK || !strings.Contains(string(login.Body), `"mfa_setup_required"`) {
		t.Fatalf("login: %d %s", login.Status, login.Body)
	}
}

// SPEC-0012 D35, D49(3): a session of a replaced code is invalid; an
// expired session and an expired handover token are refused.
func TestSetupSessionLifetime(t *testing.T) {
	e := newSetupEnv(t, paneltest.Options{})
	e.p.App.Setup.SetACME(&fakeACME{})
	cookie := e.session(e.issue(false))
	// `halvo setup code --regenerate` revokes the old code's sessions.
	code := e.issue(true)
	want(t, e.step(cookie, "language", map[string]any{"action": "complete", "language": "en"}), http.StatusUnauthorized, apierrors.TokenInvalid)
	cookie = e.session(code)
	want(t, e.step(cookie, "language", map[string]any{"action": "complete", "language": "en"}), http.StatusOK, "")
	r := e.step(cookie, "instance", map[string]any{"action": "complete", "name": "Halvo", "domain": "panel.example.com"})
	want(t, r, http.StatusOK, "")
	token := strings.TrimPrefix(*r.state(t).HandoverURL, "https://panel.example.com/setup#token=")
	e.p.Clock.Advance(setup.HandoverValidity)
	want(t, e.do(http.MethodPost, "/api/setup/handover", map[string]string{"token": token}, ""), http.StatusUnauthorized, apierrors.TokenInvalid)
	// The 2 h session ends.
	e.p.Clock.Advance(setup.SessionValidity)
	if s := e.do(http.MethodGet, "/api/setup/state", nil, cookie).state(t); s.Session {
		t.Fatal("an expired setup session is still valid")
	}
	// The code itself expires after 24 h.
	code = e.issue(true)
	e.p.Clock.Advance(setup.CodeValidity)
	want(t, e.do(http.MethodPost, "/api/setup/session", map[string]string{"code": code}, ""), http.StatusUnauthorized, apierrors.SetupCodeInvalid)
}

// SPEC-0012 D45(9), D45(10): the mail delivery status route reports
// mail.Delivery.Status; a panel without the grant is refused.
func TestMailDeliveryStatus(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	root := p.CreateUser("root", true)
	user := p.CreateUser("user", false)
	res := p.Do(paneltest.Request{Method: http.MethodGet, Path: "/api/application/settings/mail/status", Cookie: p.Login(root)})
	if res.Status != http.StatusOK {
		t.Fatalf("status: %d %s", res.Status, res.Body)
	}
	var st map[string]any
	res.JSON(t, &st)
	if st["failures"] != float64(0) || st["stage"] != nil || st["detail"] != nil || st["code"] != nil || st["paused_until"] != nil {
		t.Fatalf("status of a working delivery: %s", res.Body)
	}
	now := p.Clock.Now()
	if _, err := p.Pool.Exec(context.Background(), `UPDATE mail.delivery_status SET failures = 3, paused_until = $1, error_type = 'urn:halvo:error:mail_send_failed',
		error_stage = 'auth', error_code = 535, detail = '535 authentication failed', failed_at = $2`, now.Add(time.Minute), now); err != nil {
		t.Fatal(err)
	}
	res = p.Do(paneltest.Request{Method: http.MethodGet, Path: "/api/application/settings/mail/status", Cookie: p.Login(root)})
	res.JSON(t, &st)
	if st["failures"] != float64(3) || st["stage"] != "auth" || st["code"] != float64(535) || st["detail"] != "535 authentication failed" || st["paused_until"] == nil {
		t.Fatalf("failing delivery: %s", res.Body)
	}
	if r := p.Do(paneltest.Request{Method: http.MethodGet, Path: "/api/application/settings/mail/status", Cookie: p.Login(user)}); r.Status != http.StatusForbidden {
		t.Fatalf("user without admin.settings.read: %d", r.Status)
	}
}

// SPEC-0012 D20(3), D21, review F2: the instance step's ACME order has its
// own budget (3 min, the route deadline above it) and does not end when the
// client goes away; the step still commits.
func TestSetupInstanceACMEOutlivesTheRequest(t *testing.T) {
	if httpapi.Deadline("updateSetupStep") <= setup.StepTimeout || setup.StepTimeout <= setup.ACMETimeout || httpapi.Deadline("getSetupState") != 0 {
		t.Fatalf("deadlines: route %v, step %v, ACME %v", httpapi.Deadline("updateSetupStep"), setup.StepTimeout, setup.ACMETimeout)
	}
	e := newSetupEnv(t, paneltest.Options{})
	acme := &fakeACME{hold: make(chan struct{}), entered: make(chan struct{}, 1)}
	e.p.App.Setup.SetACME(acme)
	cookie := e.session(e.issue(false))
	want(t, e.step(cookie, "language", map[string]any{"action": "complete", "language": "en"}), http.StatusOK, "")
	ctx, cancel := context.WithCancel(context.Background())
	body := strings.NewReader(`{"action":"complete","name":"Halvo","domain":"panel.example.com"}`)
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, e.ts.URL+"/api/setup/steps/instance", body)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.AddCookie(&http.Cookie{Name: setup.CookieName, Value: cookie, Secure: true, HttpOnly: true, SameSite: http.SameSiteStrictMode})
	gone := make(chan struct{})
	go func() {
		defer close(gone)
		if res, err := e.c.Do(req); err == nil {
			_ = res.Body.Close()
		}
	}()
	<-acme.entered
	cancel() // the browser goes away during the order
	<-gone
	close(acme.hold)
	if _, budget, _ := acme.seen(); budget < setup.ACMETimeout-time.Minute {
		t.Fatalf("ACME budget %v", budget)
	}
	// The step finishes: `halvo setup code --regenerate` waits for the step
	// lock, which the step releases only after its commit.
	e.issue(true)
	var instance string
	if err := e.p.Pool.QueryRow(context.Background(), `SELECT COALESCE(steps->>'instance', '') FROM setup.state`).Scan(&instance); err != nil || instance != "done" {
		t.Fatalf("the instance step did not commit after the client left: %q %v", instance, err)
	}
	if _, _, canceled := acme.seen(); canceled {
		t.Fatal("the ACME order was canceled with the request")
	}
}
