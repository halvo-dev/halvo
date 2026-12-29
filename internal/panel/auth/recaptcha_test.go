package auth_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/internal/panel/auth"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/shared/secret"
)

const recaptchaSecret = "6LeAAAAA-secret-never-logged"

// Answers of https://www.google.com/recaptcha/api/siteverify, recorded on
// 2026-12-27 with Google's public test key; the first one with the host name of
// the test panel.
const (
	recaptchaSuccess = "{\n  \"success\": true,\n  \"challenge_ts\": \"2026-12-27T18:55:39Z\",\n  \"hostname\": \"127.0.0.1\"\n}"
	recaptchaRefused = "{\n  \"success\": false,\n  \"error-codes\": [\n    \"invalid-input-response\"\n  ]\n}"
	recaptchaOther   = "{\n  \"success\": true,\n  \"challenge_ts\": \"2026-12-27T18:55:39Z\",\n  \"hostname\": \"testkey.google.com\"\n}"
)

// recaptchaWorld is a panel with the captcha kind recaptcha and a fake
// siteverify that accepts every token.
func recaptchaWorld(t *testing.T) (*captchaWorld, *siteverifyWeb) {
	t.Helper()
	w := newCaptchaWorld(t, auth.CaptchaRecaptcha, 18)
	w.set(auth.CaptchaConfig{Kind: auth.CaptchaRecaptcha, Difficulty: 18, SiteKey: "site", SecretKey: secret.New(recaptchaSecret)})
	sw := newSiteverifyWeb(t, w)
	sw.set(answer(recaptchaSuccess))
	return w, sw
}

func answer(body string) http.HandlerFunc {
	return func(rw http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(rw, body) }
}

func recaptchaSolution(tok string) auth.CaptchaSolution {
	return auth.CaptchaSolution{Kind: auth.CaptchaRecaptcha, Token: secret.New(tok)}
}

// A reCAPTCHA token counts only when Google's siteverify accepts it for the
// host name of the panel. The request goes to Google's path and carries the
// secret key and the token, not the visitor's address.
//
// Task: TASK-0548 AC-01
func TestAttackRecaptcha(t *testing.T) {
	w, sw := recaptchaWorld(t)
	u := w.p.CreateUser("recaptcha", false)

	c, err := w.issue(auth.PurposeLogin, "192.0.2.9", secret.New("unused"))
	if err != nil || c.Kind != auth.CaptchaRecaptcha || c.SiteKey != "site" || c.Challenge != "" || sw.calls.Load() != 0 {
		t.Fatalf("challenge %+v, %v, %d calls; want the site key without a call", c, err, sw.calls.Load())
	}
	longest := strings.Repeat("t", auth.RecaptchaMaxToken)
	if err := w.login(u, recaptchaSolution(longest)); err != nil {
		t.Fatalf("an accepted token: %v", err)
	}
	if path, form := sw.last(); path != "/recaptcha/api/siteverify" || form != (url.Values{"response": {longest}, "secret": {recaptchaSecret}}).Encode() {
		t.Fatalf("request to %s with %q", path, form)
	}

	refusals := map[string]http.HandlerFunc{
		"refused token":       answer(recaptchaRefused),
		"refused by name":     answer(strings.Replace(recaptchaSuccess, "true", "false", 1)),
		"another host name":   answer(recaptchaOther),
		"no host name":        answer(`{"success":true}`),
		"not JSON":            answer("success"),
		"an oversized answer": answer(strings.TrimSuffix(recaptchaSuccess, "\n}") + `, "x": "` + strings.Repeat("x", auth.SiteverifyMaxResponse) + `"}`),
		"status 500": func(rw http.ResponseWriter, _ *http.Request) {
			rw.WriteHeader(http.StatusInternalServerError)
			_, _ = io.WriteString(rw, recaptchaSuccess)
		},
		"a redirect": func(rw http.ResponseWriter, r *http.Request) {
			http.Redirect(rw, r, "/recaptcha/api/siteverify?again=1", http.StatusTemporaryRedirect)
		},
	}
	for name, handler := range refusals {
		sw.set(handler)
		before := sw.calls.Load()
		if err := w.login(u, recaptchaSolution("token")); problemCode(err) != apierrors.CaptchaFailed || sw.calls.Load() != before+1 {
			t.Errorf("%s: %v after %d calls, want captcha_failed after one", name, err, sw.calls.Load()-before)
		}
	}
	if strings.Contains(w.p.Logs.String(), recaptchaSecret) {
		t.Error("the secret key was logged")
	}
}

// Nobody gets past the captcha without a token of its kind: what cannot be one
// is refused without asking Google, before the password is checked, before a
// failed login is counted and before a mail is queued.
//
// Task: TASK-0548 AC-01
func TestAttackRecaptchaCannotBeOmitted(t *testing.T) {
	w, sw := recaptchaWorld(t)
	u := w.p.CreateUser("recaptcha", false)
	verifies := w.verifies.Load()
	solutions := map[string]auth.CaptchaSolution{
		"no captcha":           {},
		"no token":             {Kind: auth.CaptchaRecaptcha},
		"the kind off":         {Kind: auth.CaptchaOff, Token: secret.New("token")},
		"a Turnstile token":    turnstileSolution("token"),
		"a proof of work":      w.solvedPowAnyway(t),
		"a token too long":     recaptchaSolution(strings.Repeat("t", auth.RecaptchaMaxToken+1)),
		"a token with a space": recaptchaSolution("to ken"),
	}
	// Issuing the proof of work above counted.
	tables := []string{"auth.login_counters", "platform.rate_counters", "mail.outbox"}
	rows := map[string]int{}
	for _, table := range tables {
		rows[table] = w.count("SELECT count(*) FROM " + table)
	}
	for name, sol := range solutions {
		errs := []error{
			w.login(u, sol),
			w.p.App.Auth.RequestPasswordReset(context.Background(), u.Email, sol, testClient),
			w.p.App.Auth.ResendAccountSetup(context.Background(), u.Email, sol, testClient),
		}
		for i, err := range errs {
			if problemCode(err) != apierrors.CaptchaFailed {
				t.Errorf("%s, form %d: %v, want captcha_failed", name, i, err)
			}
		}
	}
	if n := sw.calls.Load(); n != 0 {
		t.Errorf("%d siteverify calls, want none", n)
	}
	sw.set(answer(recaptchaRefused))
	if err := w.login(u, recaptchaSolution("token")); problemCode(err) != apierrors.CaptchaFailed {
		t.Errorf("a refused token: %v", err)
	}
	if n := w.verifies.Load() - verifies; n != 0 {
		t.Errorf("%d password checks behind a refused captcha", n)
	}
	// The limit of refused tokens has its own counter.
	if n := w.count("SELECT failures FROM auth.mfa_counters"); n != 1 {
		t.Errorf("%d refused tokens counted, want the one that Google refused", n)
	}
	for _, table := range tables {
		if n := w.count("SELECT count(*) FROM " + table); n != rows[table] {
			t.Errorf("%d more rows in %s behind a refused captcha", n-rows[table], table)
		}
	}
}

// Refused tokens end the requests to the provider after a while: per client IP,
// for sign-in, reset and setup together, also when they come at the same time.
// Neither another address nor the account is affected, and an accepted token
// does not count.
//
// Task: TASK-0548 AC-01
func TestAttackRefusedCaptchasPerIP(t *testing.T) {
	const flood = 150
	for kind, sol := range map[auth.CaptchaKind]auth.CaptchaSolution{auth.CaptchaTurnstile: turnstileSolution("token"), auth.CaptchaRecaptcha: recaptchaSolution("token")} {
		t.Run(string(kind), func(t *testing.T) {
			w := newCaptchaWorld(t, kind, 18)
			w.set(auth.CaptchaConfig{Kind: kind, SiteKey: "site", SecretKey: secret.New(recaptchaSecret)})
			sw := newSiteverifyWeb(t, w)
			u := w.p.CreateUser("captcha", false)
			ctx, svc := context.Background(), w.p.App.Auth
			loginFrom := func(ip string) error {
				_, err := svc.Login(ctx, auth.LoginInput{Identifier: u.Username, Password: secret.New(u.Password), ClientIP: netip.MustParseAddr(ip), Captcha: sol})
				return err
			}

			// More accepted tokens than the limit allows refused ones.
			for i := range auth.CaptchaRefusalsPerIP + 5 {
				if err := loginFrom("192.0.2.7"); err != nil {
					t.Fatalf("sign-in %d: %v", i, err)
				}
			}
			sw.set(answer(recaptchaRefused))
			sw.calls.Store(0)
			errs := make([]error, flood)
			var wg sync.WaitGroup
			for i := range errs {
				wg.Go(func() {
					switch i % 3 {
					case 0:
						errs[i] = loginFrom("192.0.2.7")
					case 1:
						errs[i] = svc.RequestPasswordReset(ctx, u.Email, sol, auth.Client{IP: netip.MustParseAddr("192.0.2.7")})
					default:
						errs[i] = svc.ResendAccountSetup(ctx, u.Email, sol, auth.Client{IP: netip.MustParseAddr("192.0.2.7")})
					}
				})
			}
			wg.Wait()
			got := map[apierrors.Code]int{}
			for _, err := range errs {
				got[problemCode(err)]++
			}
			if got[apierrors.CaptchaFailed] != auth.CaptchaRefusalsPerIP || got[apierrors.RateLimited] != flood-auth.CaptchaRefusalsPerIP {
				t.Errorf("answers %v", got)
			}
			if n := sw.calls.Load(); n != auth.CaptchaRefusalsPerIP {
				t.Errorf("%d requests to the provider for %d refused tokens, want %d", n, flood, auth.CaptchaRefusalsPerIP)
			}
			if n := w.count("SELECT count(*) FROM auth.login_counters"); n != 0 {
				t.Errorf("%d lockout counters of the password", n)
			}

			// The address waits for the window, also with a good token. The
			// account signs in from another one meanwhile.
			sw.set(func(rw http.ResponseWriter, _ *http.Request) {
				_, _ = io.WriteString(rw, `{"success":true,"hostname":"127.0.0.1","action":"login"}`)
			})
			var refused *problem.Error
			if err := loginFrom("192.0.2.7"); !errors.As(err, &refused) || refused.Code != apierrors.RateLimited || refused.RetryAfter <= 0 || refused.RetryAfter > auth.CaptchaRefusalsIPWindow {
				t.Errorf("the address at its limit: %v", err)
			}
			if err := loginFrom("192.0.2.8"); err != nil {
				t.Errorf("another address: %v", err)
			}
			w.p.Clock.Advance(auth.CaptchaRefusalsIPWindow)
			if err := loginFrom("192.0.2.7"); err != nil {
				t.Errorf("after the window: %v", err)
			}
		})
	}
}

// doerFunc is a CaptchaDoer that answers with a function.
type doerFunc func(*http.Request) (*http.Response, error)

func (f doerFunc) Do(req *http.Request) (*http.Response, error) { return f(req) }

// siteverifyReply is a sender that always answers with status and body.
func siteverifyReply(status int, body string) doerFunc {
	return func(req *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: status, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body)), Request: req}, nil
	}
}

// A provider that gives no verdict about the token, or names the
// configuration, does not use up the limit of an address: the sign-in is
// refused each time, and a good token passes as soon as the provider answers.
// Cloudflare's answers for a wrong and a missing secret key were recorded on
// 2026-12-28; Google documents the same codes.
//
// Task: TASK-0548 AC-01
func TestCaptchaWithoutAVerdictDoesNotCount(t *testing.T) {
	const good = `{"success":true,"hostname":"127.0.0.1","action":"login"}`
	failures := map[string]doerFunc{
		"no connection":                func(*http.Request) (*http.Response, error) { return nil, errors.New("connection refused") },
		"no answer in time":            func(*http.Request) (*http.Response, error) { return nil, context.DeadlineExceeded },
		"status 500":                   siteverifyReply(http.StatusInternalServerError, good),
		"status 503":                   siteverifyReply(http.StatusServiceUnavailable, "unavailable"),
		"status 429":                   siteverifyReply(http.StatusTooManyRequests, "slow down"),
		"not JSON":                     siteverifyReply(http.StatusOK, "<html>"),
		"an oversized answer":          siteverifyReply(http.StatusOK, `{"success":false,"x":"`+strings.Repeat("x", auth.SiteverifyMaxResponse)+`"}`),
		"an internal error":            siteverifyReply(http.StatusOK, `{"success":false,"error-codes":["internal-error"]}`),
		"a wrong secret key (400)":     siteverifyReply(http.StatusBadRequest, `{"error-codes":["invalid-input-secret"],"success":false,"messages":[]}`),
		"a missing secret key (400)":   siteverifyReply(http.StatusBadRequest, `{"error-codes":["missing-input-secret"],"success":false,"messages":[]}`),
		"a wrong secret key (200)":     siteverifyReply(http.StatusOK, `{"success":false,"error-codes":["invalid-input-response","invalid-input-secret"]}`),
		"a wrong secret key (success)": siteverifyReply(http.StatusOK, `{"success":true,"hostname":"127.0.0.1","action":"login","error-codes":["invalid-input-secret"]}`),
	}
	w := newCaptchaWorld(t, auth.CaptchaOff, 18)
	u := w.p.CreateUser("captcha", false)
	for kind, sol := range map[auth.CaptchaKind]auth.CaptchaSolution{auth.CaptchaTurnstile: turnstileSolution("token"), auth.CaptchaRecaptcha: recaptchaSolution("token")} {
		w.set(auth.CaptchaConfig{Kind: kind, SiteKey: "site", SecretKey: secret.New(recaptchaSecret)})
		for name, fail := range failures {
			w.p.App.Auth.SetCaptchaClient(fail)
			for i := range auth.CaptchaRefusalsPerIP + 10 {
				if err := w.login(u, sol); problemCode(err) != apierrors.CaptchaFailed {
					t.Fatalf("%s, %s, sign-in %d: %v, want captcha_failed", kind, name, i, err)
				}
			}
			w.p.App.Auth.SetCaptchaClient(siteverifyReply(http.StatusOK, good))
			if err := w.login(u, sol); err != nil {
				t.Errorf("%s, a good token after %s: %v", kind, name, err)
			}
			if n := w.count("SELECT sum(failures) FROM auth.mfa_counters"); n != 0 {
				t.Errorf("%s, %s: %d refused tokens counted", kind, name, n)
			}
		}
	}
	if strings.Contains(w.p.Logs.String(), recaptchaSecret) {
		t.Error("the secret key was logged")
	}
	if !strings.Contains(w.p.Logs.String(), "siteverify answered invalid-input-secret") {
		t.Error("the log does not name the wrong secret key")
	}
}

// While the provider does not answer, one address has at most as many requests
// to it at a time as it may have refused tokens. The others wait, and nothing
// is left of it when the provider answers again.
//
// Task: TASK-0548 AC-01
func TestAttackCaptchaRequestsAtOnce(t *testing.T) {
	const flood = 150
	w := newCaptchaWorld(t, auth.CaptchaTurnstile, 18)
	w.set(auth.CaptchaConfig{Kind: auth.CaptchaTurnstile, SiteKey: "site", SecretKey: secret.New(turnstileSecret)})
	u := w.p.CreateUser("captcha", false)
	var calls atomic.Int64
	release := make(chan struct{})
	w.p.App.Auth.SetCaptchaClient(doerFunc(func(req *http.Request) (*http.Response, error) {
		calls.Add(1)
		select {
		case <-release:
			return nil, errors.New("connection reset")
		case <-req.Context().Done():
			return nil, req.Context().Err()
		}
	}))
	codes := make(chan apierrors.Code, flood)
	for range flood {
		go func() { codes <- problemCode(w.login(u, turnstileSolution("token"))) }()
	}
	// The provider is silent until everybody without a place has an answer.
	for i := range flood - auth.CaptchaRefusalsPerIP {
		if code := <-codes; code != apierrors.RateLimited {
			t.Fatalf("answer %d while the provider is silent: %s, want rate_limited", i, code)
		}
	}
	if n := calls.Load(); n > auth.CaptchaRefusalsPerIP {
		t.Errorf("%d requests at once, want at most %d", n, auth.CaptchaRefusalsPerIP)
	}
	close(release)
	for range auth.CaptchaRefusalsPerIP {
		if code := <-codes; code != apierrors.CaptchaFailed {
			t.Errorf("a request that failed: %s, want captcha_failed", code)
		}
	}
	w.p.App.Auth.SetCaptchaClient(siteverifyReply(http.StatusOK, `{"success":true,"hostname":"127.0.0.1","action":"login"}`))
	if err := w.login(u, turnstileSolution("token")); err != nil {
		t.Errorf("a good token afterwards: %v", err)
	}
}

// What a visitor can cause counts: a token the provider judged, one that made
// it reject the request, and a connection that the visitor closed early.
//
// Task: TASK-0548 AC-01
func TestAttackCaptchaLimitCannotBeAvoided(t *testing.T) {
	refusals := map[string]doerFunc{
		"a refused token":      siteverifyReply(http.StatusOK, `{"success":false,"error-codes":["invalid-input-response"]}`),
		"a spent token":        siteverifyReply(http.StatusOK, `{"success":false,"error-codes":["timeout-or-duplicate"]}`),
		"no reason":            siteverifyReply(http.StatusOK, `{"success":false}`),
		"another host name":    siteverifyReply(http.StatusOK, `{"success":true,"hostname":"evil.example","action":"login"}`),
		"another form":         siteverifyReply(http.StatusOK, `{"success":true,"hostname":"127.0.0.1","action":"reset"}`),
		"a malformed request":  siteverifyReply(http.StatusBadRequest, `{"success":false,"error-codes":["bad-request"]}`),
		"a rejected request":   siteverifyReply(http.StatusForbidden, "<html>"),
		"a rejected good one":  siteverifyReply(http.StatusBadRequest, `{"success":true,"hostname":"127.0.0.1","action":"login"}`),
		"a visitor who leaves": nil,
	}
	w := newCaptchaWorld(t, auth.CaptchaTurnstile, 18)
	w.set(auth.CaptchaConfig{Kind: auth.CaptchaTurnstile, SiteKey: "site", SecretKey: secret.New(turnstileSecret)})
	for name, reply := range refusals {
		var calls int
		// verify is one request of a visitor; the connection to the provider
		// ends with the one to the visitor.
		verify := func() error {
			ctx, leave := context.WithCancel(context.Background())
			defer leave()
			w.p.App.Auth.SetCaptchaClient(doerFunc(func(req *http.Request) (*http.Response, error) {
				calls++
				if reply != nil {
					return reply(req)
				}
				leave()
				<-req.Context().Done()
				return nil, req.Context().Err()
			}))
			return w.p.App.Auth.VerifyCaptcha(ctx, auth.PurposeLogin, turnstileSolution("token"), testClient.IP)
		}
		for i := range auth.CaptchaRefusalsPerIP {
			if err := verify(); problemCode(err) != apierrors.CaptchaFailed {
				t.Fatalf("%s, request %d: %v, want captcha_failed", name, i, err)
			}
		}
		if err := verify(); problemCode(err) != apierrors.RateLimited || calls != auth.CaptchaRefusalsPerIP {
			t.Errorf("%s: %v after %d requests to the provider, want rate_limited after %d", name, err, calls, auth.CaptchaRefusalsPerIP)
		}
		w.p.Clock.Advance(auth.CaptchaRefusalsIPWindow)
	}
}

// deadlineDoer never answers: it fails the request the way a client does whose
// deadline passes, and keeps how long the request would have waited.
type deadlineDoer struct{ wait time.Duration }

func (d *deadlineDoer) Do(req *http.Request) (*http.Response, error) {
	if at, ok := req.Context().Deadline(); ok {
		d.wait = time.Until(at)
	}
	return nil, context.DeadlineExceeded
}

// A service that does not answer in time, or a missing key, refuses the login
// for both services in the same way.
//
// Task: TASK-0548 AC-01
func TestAttackCaptchaServiceUnavailable(t *testing.T) {
	w := newCaptchaWorld(t, auth.CaptchaOff, 18)
	u := w.p.CreateUser("captcha", false)
	for kind, sol := range map[auth.CaptchaKind]auth.CaptchaSolution{auth.CaptchaTurnstile: turnstileSolution("token"), auth.CaptchaRecaptcha: recaptchaSolution("token")} {
		doer := &deadlineDoer{}
		w.p.App.Auth.SetCaptchaClient(doer)
		w.set(auth.CaptchaConfig{Kind: kind, SiteKey: "site", SecretKey: secret.New(recaptchaSecret)})
		if err := w.login(u, sol); problemCode(err) != apierrors.CaptchaFailed || errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("%s, no answer: %v, want captcha_failed", kind, err)
		}
		if doer.wait <= 0 || doer.wait > auth.SiteverifyTimeout {
			t.Errorf("%s waits %s for an answer, want at most %s", kind, doer.wait, auth.SiteverifyTimeout)
		}
		w.set(auth.CaptchaConfig{Kind: kind, SiteKey: "site"})
		doer.wait = 0
		if err := w.login(u, sol); problemCode(err) != apierrors.CaptchaFailed || doer.wait != 0 {
			t.Errorf("%s without a secret key: %v, want captcha_failed without a request", kind, err)
		}
	}
	if strings.Contains(w.p.Logs.String(), recaptchaSecret) {
		t.Error("the secret key was logged")
	}
}
