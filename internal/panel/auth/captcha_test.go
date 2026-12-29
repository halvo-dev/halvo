package auth_test

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"

	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/internal/panel/auth"
	"github.com/halvo/halvo/internal/panel/auth/authfake"
	"github.com/halvo/halvo/internal/panel/migrations"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/shared/safehttp"
	"github.com/halvo/halvo/internal/shared/secret"
)

// SPEC-0009 AC-26 (TASK-0152; D15, D48, D59, D71, D78, D94; T-B01,
// T-B06, T-B12, T-B13, S-07, S-09): the proof of work refuses tampered,
// cross-purpose, below-minimum, expired and replayed challenges, runs
// before the Argon2 check and before any outbox write, redeems once under
// concurrency, bounds issuance per IP and browser and does bounded work
// under a flood; Turnstile goes through the safehttp public client with
// the hostname check and nothing reaches Cloudflare while it is off.

// countingHasher counts the password verifications (the Argon2 seam).
type countingHasher struct {
	paneltest.FastHasher
	verifies *atomic.Int64
}

func (h countingHasher) Verify(pw secret.Secret, phc string) (bool, error) {
	h.verifies.Add(1)
	return h.FastHasher.Verify(pw, phc)
}

type captchaWorld struct {
	t        *testing.T
	p        *paneltest.Panel
	rec      *authfake.Recorder
	m        *authfake.Mailer
	verifies *atomic.Int64
	cfg      atomic.Pointer[auth.CaptchaConfig]
	mu       sync.Mutex
	work     []auth.CaptchaWork
}

func newCaptchaWorld(t *testing.T, kind auth.CaptchaKind, difficulty int) *captchaWorld {
	t.Helper()
	w := &captchaWorld{t: t, verifies: new(atomic.Int64)}
	w.p = paneltest.New(t, paneltest.Options{Hasher: countingHasher{verifies: w.verifies}})
	w.rec, w.m = authfake.Install(w.p)
	w.m.SetConfigured(true)
	w.set(auth.CaptchaConfig{Kind: kind, Difficulty: difficulty})
	w.p.App.Auth.SetCaptchaSource(func(context.Context) (auth.CaptchaConfig, error) { return *w.cfg.Load(), nil })
	w.p.App.Auth.SetCaptchaObserver(func(cw auth.CaptchaWork) {
		w.mu.Lock()
		defer w.mu.Unlock()
		w.work = append(w.work, cw)
	})
	return w
}

func (w *captchaWorld) set(c auth.CaptchaConfig) { w.cfg.Store(&c) }

func (w *captchaWorld) takeWork() []auth.CaptchaWork {
	w.mu.Lock()
	defer w.mu.Unlock()
	out := w.work
	w.work = nil
	return out
}

func (w *captchaWorld) issue(purpose auth.CaptchaPurpose, ip string, browser secret.Secret) (auth.CaptchaChallenge, error) {
	return w.p.App.Auth.IssueCaptcha(context.Background(), purpose, netip.MustParseAddr(ip), func() secret.Secret { return browser })
}

// solved issues a challenge for purpose and solves it.
func (w *captchaWorld) solved(purpose auth.CaptchaPurpose) auth.CaptchaSolution {
	w.t.Helper()
	c, err := w.issue(purpose, "192.0.2.50", auth.NewBrowserBinding())
	if err != nil || c.Kind != auth.CaptchaPow {
		w.t.Fatalf("issue: %v %+v", err, c)
	}
	return solve(w.t, c.Challenge, c.Difficulty)
}

func solve(t *testing.T, wire string, difficulty int) auth.CaptchaSolution {
	t.Helper()
	raw, err := base64.RawURLEncoding.DecodeString(wire)
	if err != nil || len(raw) != 70 {
		t.Fatalf("challenge %q", wire)
	}
	n := auth.SolvePow(raw[:auth.PowChallengeLen], difficulty)
	return auth.CaptchaSolution{Kind: auth.CaptchaPow, Challenge: wire, Nonce: base64.RawURLEncoding.EncodeToString(n)}
}

func (w *captchaWorld) login(u paneltest.User, sol auth.CaptchaSolution) error {
	_, err := w.p.App.Auth.Login(context.Background(), auth.LoginInput{
		Identifier: u.Username, Password: secret.New(u.Password), ClientIP: testClient.IP, UserAgent: testClient.UserAgent, Captcha: sol,
	})
	return err
}

func (w *captchaWorld) count(q string, args ...any) int {
	w.t.Helper()
	var n int
	if err := w.p.Pool.QueryRow(context.Background(), q, args...).Scan(&n); err != nil {
		w.t.Fatal(err)
	}
	return n
}

// AC: SPEC-0009 AC-26
func TestAttackPowRedemption(t *testing.T) {
	w := newCaptchaWorld(t, auth.CaptchaPow, auth.PowMinDifficulty)
	u := w.p.CreateUser("powuser", false)

	// A fresh solution logs in; the same solution again is refused.
	sol := w.solved(auth.PurposeLogin)
	if err := w.login(u, sol); err != nil {
		t.Fatalf("valid proof refused: %v", err)
	}
	if err := w.login(u, sol); problemCode(err) != apierrors.CaptchaFailed {
		t.Fatalf("second redemption: %v", err)
	}
	if n := w.count("SELECT count(*) FROM auth.pow_redeemed"); n != 1 {
		t.Fatalf("%d redemption rows", n)
	}

	// Cross-purpose replay (D94): a login challenge is refused by reset
	// and setup, a reset challenge by login; the refusal redeems nothing.
	for _, tc := range []struct {
		issued auth.CaptchaPurpose
		run    func(auth.CaptchaSolution) error
	}{
		{auth.PurposeLogin, func(s auth.CaptchaSolution) error {
			return w.p.App.Auth.RequestPasswordReset(context.Background(), u.Email, s, testClient)
		}},
		{auth.PurposeLogin, func(s auth.CaptchaSolution) error {
			return w.p.App.Auth.ResendAccountSetup(context.Background(), u.Email, s, testClient)
		}},
		{auth.PurposeReset, func(s auth.CaptchaSolution) error { return w.login(u, s) }},
		{auth.PurposeSetup, func(s auth.CaptchaSolution) error {
			return w.p.App.Auth.RequestPasswordReset(context.Background(), u.Email, s, testClient)
		}},
	} {
		s := w.solved(tc.issued)
		if err := tc.run(s); problemCode(err) != apierrors.CaptchaFailed {
			t.Fatalf("purpose %d replayed: %v", tc.issued, err)
		}
	}
	if n := w.count("SELECT count(*) FROM auth.pow_redeemed"); n != 1 {
		t.Fatalf("a refused proof was redeemed (%d rows)", n)
	}

	// Each purpose redeems at its own operation.
	if err := w.p.App.Auth.RequestPasswordReset(context.Background(), u.Email, w.solved(auth.PurposeReset), testClient); err != nil {
		t.Fatal(err)
	}
	if err := w.p.App.Auth.ResendAccountSetup(context.Background(), u.Email, w.solved(auth.PurposeSetup), testClient); err != nil {
		t.Fatal(err)
	}

	// Tampered fields with the original MAC: refused.
	fresh := w.solved(auth.PurposeLogin)
	raw, _ := base64.RawURLEncoding.DecodeString(fresh.Challenge)
	for name, at := range map[string]int{"purpose": 12, "difficulty": 13, "expires_at": 21, "random": 25, "mac": 60} {
		tampered := append([]byte(nil), raw...)
		tampered[at] ^= 0x04
		s := fresh
		s.Challenge = base64.RawURLEncoding.EncodeToString(tampered)
		if err := w.login(u, s); problemCode(err) != apierrors.CaptchaFailed {
			t.Fatalf("tampered %s accepted: %v", name, err)
		}
	}
	// A wrong nonce, a missing captcha and a Turnstile token are refused
	// while pow is on.
	weak := fresh
	weak.Nonce = "AAAAAAAAAAA"
	if auth.PowLeadingZeros(raw[:auth.PowChallengeLen], make([]byte, 8)) < auth.PowMinDifficulty {
		if err := w.login(u, weak); problemCode(err) != apierrors.CaptchaFailed {
			t.Fatalf("weak nonce: %v", err)
		}
	}
	if err := w.login(u, auth.CaptchaSolution{}); problemCode(err) != apierrors.CaptchaFailed {
		t.Fatalf("missing captcha: %v", err)
	}
	if err := w.login(u, auth.CaptchaSolution{Kind: auth.CaptchaTurnstile, Token: secret.New("tok")}); problemCode(err) != apierrors.CaptchaFailed {
		t.Fatalf("turnstile token under pow: %v", err)
	}
	// The untampered challenge still redeems once.
	if err := w.login(u, fresh); err != nil {
		t.Fatalf("fresh: %v", err)
	}

	// D71: a challenge below the current minimum difficulty is refused
	// (lowered, issued, raised again).
	low := w.solved(auth.PurposeLogin)
	w.set(auth.CaptchaConfig{Kind: auth.CaptchaPow, Difficulty: auth.PowMinDifficulty + 1})
	if err := w.login(u, low); problemCode(err) != apierrors.CaptchaFailed {
		t.Fatalf("below-minimum challenge: %v", err)
	}
	w.set(auth.CaptchaConfig{Kind: auth.CaptchaPow, Difficulty: auth.PowMinDifficulty})

	// A MAC-valid challenge whose expiry lies more than 5 min ahead (only a
	// key holder can sign one) is refused (checkPowPolicy, rv0152).
	future := auth.PowChallenge{Purpose: auth.PurposeLogin, Difficulty: auth.PowMinDifficulty, ExpiresAt: w.p.Clock.Now().Add(auth.PowTTL + time.Minute).Unix()}
	if err := w.login(u, solve(t, auth.EncodePowChallenge(auth.PowKey(w.p.App.Auth), future), auth.PowMinDifficulty)); problemCode(err) != apierrors.CaptchaFailed {
		t.Fatalf("far-future expiry accepted: %v", err)
	}
	// The same challenge with an expiry exactly 5 min ahead is accepted
	// (control for the forged-key path).
	future.ExpiresAt = w.p.Clock.Now().Add(auth.PowTTL).Unix()
	if err := w.login(u, solve(t, auth.EncodePowChallenge(auth.PowKey(w.p.App.Auth), future), auth.PowMinDifficulty)); err != nil {
		t.Fatalf("signed 5-min challenge refused: %v", err)
	}

	// Expiry: valid until 5 min after issuance, refused at and after.
	exp := w.solved(auth.PurposeLogin)
	w.p.Clock.Advance(auth.PowTTL)
	if err := w.login(u, exp); problemCode(err) != apierrors.CaptchaFailed {
		t.Fatalf("expired challenge: %v", err)
	}
	// Redemptions are pruned after expiry + 1 min.
	w.p.Clock.Advance(auth.PowKeep + time.Second)
	if err := w.p.App.Auth.Prune(context.Background()); err != nil {
		t.Fatal(err)
	}
	if n := w.count("SELECT count(*) FROM auth.pow_redeemed"); n != 0 {
		t.Fatalf("%d redemption rows survived the prune", n)
	}

	// Off accepts every request without a captcha and ignores one that is
	// sent.
	w.set(auth.CaptchaConfig{Kind: auth.CaptchaOff, Difficulty: 18})
	if err := w.login(u, auth.CaptchaSolution{}); err != nil {
		t.Fatal(err)
	}
	if err := w.login(u, auth.CaptchaSolution{Kind: auth.CaptchaPow, Challenge: "x", Nonce: "y"}); err != nil {
		t.Fatal(err)
	}
}

// D48: verification runs before the lockout counters and the Argon2
// verification of a login and before the transaction (limits, token,
// outbox) of a reset or setup request.
// AC: SPEC-0009 AC-26
func TestAttackPowBeforeArgon2AndOutbox(t *testing.T) {
	w := newCaptchaWorld(t, auth.CaptchaPow, auth.PowMinDifficulty)
	u := w.p.CreateUser("orderuser", false)
	var flows atomic.Int64
	w.p.App.Auth.SetFlowObserver(func(auth.FlowWork) { flows.Add(1) })
	before := w.verifies.Load()
	bad := auth.CaptchaSolution{Kind: auth.CaptchaPow, Challenge: strings.Repeat("A", 94), Nonce: "AAAAAAAAAAA"}
	for range 3 {
		if err := w.login(u, bad); problemCode(err) != apierrors.CaptchaFailed {
			t.Fatal(err)
		}
		if err := w.p.App.Auth.RequestPasswordReset(context.Background(), u.Email, bad, testClient); problemCode(err) != apierrors.CaptchaFailed {
			t.Fatal(err)
		}
		if err := w.p.App.Auth.ResendAccountSetup(context.Background(), u.Email, bad, testClient); problemCode(err) != apierrors.CaptchaFailed {
			t.Fatal(err)
		}
	}
	if w.verifies.Load() != before {
		t.Fatal("a refused captcha reached the password verification")
	}
	if flows.Load() != 0 || len(w.m.Mails(t, auth.TemplatePasswordReset)) != 0 || len(w.m.Mails(t, auth.TemplateAccountSetup)) != 0 {
		t.Fatal("a refused captcha reached the mail request")
	}
	if n := w.count("SELECT count(*) FROM auth.login_counters"); n != 0 {
		t.Fatalf("a refused captcha counted %d lockout failures", n)
	}
	if n := w.count("SELECT count(*) FROM platform.rate_counters"); n != 0 {
		t.Fatalf("a refused captcha charged %d rate counters", n)
	}
	if n := w.count("SELECT count(*) FROM mail.outbox"); n != 0 {
		t.Fatalf("%d outbox rows", n)
	}
	// With a solved captcha the same requests do their work.
	if err := w.login(u, w.solved(auth.PurposeLogin)); err != nil {
		t.Fatal(err)
	}
	if w.verifies.Load() != before+1 {
		t.Fatal("the solved login did not verify the password once")
	}
	if err := w.p.App.Auth.RequestPasswordReset(context.Background(), u.Email, w.solved(auth.PurposeReset), testClient); err != nil {
		t.Fatal(err)
	}
	if flows.Load() != 1 || len(w.m.Mails(t, auth.TemplatePasswordReset)) != 1 {
		t.Fatal("the solved reset did not mail")
	}
}

// Single use under concurrency: of many parallel redemptions of one proof
// exactly one succeeds.
// AC: SPEC-0009 AC-26
func TestAttackPowConcurrentRedemption(t *testing.T) {
	w := newCaptchaWorld(t, auth.CaptchaPow, auth.PowMinDifficulty)
	sol := w.solved(auth.PurposeLogin)
	const n = 16
	var ok atomic.Int64
	var wg sync.WaitGroup
	start := make(chan struct{})
	for range n {
		wg.Go(func() {
			<-start
			err := w.p.App.Auth.VerifyCaptcha(context.Background(), auth.PurposeLogin, sol, testClient.IP)
			switch {
			case err == nil:
				ok.Add(1)
			case problemCode(err) != apierrors.CaptchaFailed:
				t.Error(err)
			}
		})
	}
	close(start)
	wg.Wait()
	if ok.Load() != 1 {
		t.Fatalf("%d of %d parallel redemptions succeeded", ok.Load(), n)
	}
}

// S-09: ≤ 10 issues per minute per IP (/64 for IPv6) and ≤ 30 per hour
// per browser; never a global key. off and turnstile issue nothing and
// charge nothing.
// AC: SPEC-0009 AC-26
func TestAttackCaptchaIssuanceLimits(t *testing.T) {
	w := newCaptchaWorld(t, auth.CaptchaPow, 18)
	b := auth.NewBrowserBinding()
	for i := range auth.CaptchaIssuesPerIP {
		if _, err := w.issue(auth.PurposeLogin, "2001:db8:5:5::"+fmt.Sprint(i+1), b); err != nil {
			t.Fatalf("issue %d: %v", i, err)
		}
	}
	// The /64 is spent for every address in it, whatever the browser.
	if _, err := w.issue(auth.PurposeReset, "2001:db8:5:5:ffff::1", auth.NewBrowserBinding()); problemCode(err) != apierrors.RateLimited {
		t.Fatalf("11th issue in the /64: %v", err)
	}
	// Another /64 and another IPv4 address are not affected.
	if _, err := w.issue(auth.PurposeLogin, "2001:db8:5:6::1", auth.NewBrowserBinding()); err != nil {
		t.Fatal(err)
	}
	// The browser: 30 per hour across addresses (10 used so far).
	used := auth.CaptchaIssuesPerIP
	for i := 0; used < auth.CaptchaIssuesPerBrowser; i++ {
		ip := fmt.Sprintf("198.51.100.%d", i+1)
		if _, err := w.issue(auth.PurposeLogin, ip, b); err != nil {
			t.Fatalf("browser issue %d: %v", used, err)
		}
		used++
	}
	if _, err := w.issue(auth.PurposeLogin, "203.0.113.200", b); problemCode(err) != apierrors.RateLimited {
		t.Fatalf("31st browser issue: %v", err)
	}
	if _, err := w.issue(auth.PurposeLogin, "203.0.113.201", auth.NewBrowserBinding()); err != nil {
		t.Fatalf("another browser: %v", err)
	}
	// The IP window is one minute.
	w.p.Clock.Advance(auth.CaptchaIssueIPWindow)
	if _, err := w.issue(auth.PurposeLogin, "2001:db8:5:5::1", auth.NewBrowserBinding()); err != nil {
		t.Fatalf("after the window: %v", err)
	}
	// A pow issue needs a well-formed browser binding.
	if _, err := w.issue(auth.PurposeLogin, "192.0.2.1", secret.New("short")); err == nil {
		t.Fatal("issued without a browser binding")
	}
	// off and turnstile charge no counter.
	if _, err := w.p.Pool.Exec(context.Background(), "DELETE FROM platform.rate_counters"); err != nil {
		t.Fatal(err)
	}
	for _, k := range []auth.CaptchaKind{auth.CaptchaOff, auth.CaptchaTurnstile} {
		w.set(auth.CaptchaConfig{Kind: k, Difficulty: 18, SiteKey: "site-key", SecretKey: secret.New("never-out")})
		for range auth.CaptchaIssuesPerIP + 5 {
			c, err := w.issue(auth.PurposeLogin, "192.0.2.77", b)
			if err != nil || c.Kind != k || c.Challenge != "" {
				t.Fatalf("%s: %v %+v", k, err, c)
			}
			if k == auth.CaptchaTurnstile && c.SiteKey != "site-key" {
				t.Fatalf("site key %q", c.SiteKey)
			}
		}
	}
	if n := w.count("SELECT count(*) FROM platform.rate_counters"); n != 0 {
		t.Fatalf("off/turnstile charged %d counters", n)
	}
}

// T-B13: a flood of invalid proofs does at most one MAC and one hash per
// request and no database work; wrong lengths do none at all.
func TestAttackPowFloodBound(t *testing.T) {
	w := newCaptchaWorld(t, auth.CaptchaPow, auth.PowMinDifficulty)
	valid := w.solved(auth.PurposeLogin)
	raw, _ := base64.RawURLEncoding.DecodeString(valid.Challenge)
	_ = w.takeWork()
	const flood = 500
	for i := range flood {
		var s auth.CaptchaSolution
		switch i % 4 {
		case 0: // random bytes of the right length
			s = auth.CaptchaSolution{Kind: auth.CaptchaPow, Challenge: base64.RawURLEncoding.EncodeToString(randomBytes(70)), Nonce: "AAAAAAAAAAA"}
		case 1: // a forged MAC
			f := append([]byte(nil), raw...)
			f[40+i%30] ^= 0xff
			s = auth.CaptchaSolution{Kind: auth.CaptchaPow, Challenge: base64.RawURLEncoding.EncodeToString(f), Nonce: valid.Nonce}
		case 2: // oversize inputs
			s = auth.CaptchaSolution{Kind: auth.CaptchaPow, Challenge: strings.Repeat("A", 4096), Nonce: strings.Repeat("A", 4096)}
		case 3: // the right challenge, a nonce that misses the difficulty
			s = auth.CaptchaSolution{Kind: auth.CaptchaPow, Challenge: valid.Challenge, Nonce: base64.RawURLEncoding.EncodeToString(nonMatching(t, raw[:auth.PowChallengeLen]))}
		}
		if err := w.p.App.Auth.VerifyCaptcha(context.Background(), auth.PurposeLogin, s, testClient.IP); problemCode(err) != apierrors.CaptchaFailed {
			t.Fatalf("flood %d: %v", i, err)
		}
	}
	work := w.takeWork()
	if len(work) != flood {
		t.Fatalf("%d observations", len(work))
	}
	for i, cw := range work {
		if cw.MACs > 1 || cw.Hashes > 1 || cw.Redemptions != 0 || cw.Calls != 0 {
			t.Fatalf("request %d did unbounded work %+v", i, cw)
		}
		if i%4 == 2 && (cw.MACs != 0 || cw.Hashes != 0) {
			t.Fatalf("oversize request %d was hashed %+v", i, cw)
		}
	}
	if n := w.count("SELECT count(*) FROM auth.pow_redeemed"); n != 0 {
		t.Fatalf("the flood redeemed %d rows", n)
	}
	// The valid proof is still redeemable once, with one redemption.
	if err := w.p.App.Auth.VerifyCaptcha(context.Background(), auth.PurposeLogin, valid, testClient.IP); err != nil {
		t.Fatal(err)
	}
	if work := w.takeWork(); len(work) != 1 || work[0].MACs != 1 || work[0].Hashes != 1 || work[0].Redemptions != 1 {
		t.Fatalf("valid work %+v", work)
	}
}

func nonMatching(t *testing.T, challenge []byte) []byte {
	t.Helper()
	for i := range 1 << 16 {
		n := []byte{0, 0, 0, 0, 0, 1, byte(i >> 8), byte(i)}
		if auth.PowLeadingZeros(challenge, n) < auth.PowMinDifficulty {
			return n
		}
	}
	t.Fatal("no failing nonce")
	return nil
}

// siteverifyWeb is a fake siteverify of Turnstile and reCAPTCHA behind
// safehttp's public client (paneltest.FakeWeb: fake resolver and dialer, its
// own CA, D78).
type siteverifyWeb struct {
	web   *paneltest.FakeWeb
	calls atomic.Int64
	mu    sync.Mutex
	// answer writes the response of the next calls.
	answer func(w http.ResponseWriter, r *http.Request)
	forms  []string
	paths  []string
}

const turnstileSecret = "0x4AAAAAAA-secret-never-logged" //nolint:gosec // a fake test value

func newSiteverifyWeb(t *testing.T, w *captchaWorld) *siteverifyWeb {
	t.Helper()
	tw := &siteverifyWeb{}
	tw.answer = func(rw http.ResponseWriter, _ *http.Request) {
		rw.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(rw, `{"success":true,"hostname":"127.0.0.1","action":"login","error-codes":[]}`)
	}
	tw.web = paneltest.NewFakeWeb(t, http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		tw.calls.Add(1)
		if r.Method != http.MethodPost || (r.URL.Path != "/turnstile/v0/siteverify" && r.URL.Path != "/recaptcha/api/siteverify") || r.Header.Get("Content-Type") != "application/x-www-form-urlencoded" {
			http.Error(rw, "bad request", http.StatusBadRequest)
			return
		}
		if err := r.ParseForm(); err != nil {
			http.Error(rw, "bad form", http.StatusBadRequest)
			return
		}
		tw.mu.Lock()
		tw.forms, tw.paths = append(tw.forms, r.PostForm.Encode()), append(tw.paths, r.URL.Path)
		answer := tw.answer
		tw.mu.Unlock()
		answer(rw, r)
	}))
	host := tw.web.PublicHost()
	client, err := safehttp.NewPublic(safehttp.PublicConfig{RootCAs: tw.web.Config.RootCAs, Resolver: tw.web.Config.Resolver, Dialer: tw.web.Config.Dialer})
	if err != nil {
		t.Fatal(err)
	}
	w.p.App.Auth.SetCaptchaClient(client.Unary())
	auth.SetTurnstileURL(w.p.App.Auth, "https://"+host+"/turnstile/v0/siteverify")
	auth.SetRecaptchaURL(w.p.App.Auth, "https://"+host+"/recaptcha/api/siteverify")
	return tw
}

func (tw *siteverifyWeb) set(fn func(w http.ResponseWriter, r *http.Request)) {
	tw.mu.Lock()
	defer tw.mu.Unlock()
	tw.answer = fn
}

// last is the path and the form of the last request.
func (tw *siteverifyWeb) last() (path, form string) {
	tw.mu.Lock()
	defer tw.mu.Unlock()
	return tw.paths[len(tw.paths)-1], tw.forms[len(tw.forms)-1]
}

func turnstileSolution(tok string) auth.CaptchaSolution {
	return auth.CaptchaSolution{Kind: auth.CaptchaTurnstile, Token: secret.New(tok)}
}

// AC: SPEC-0009 AC-26
func TestAttackTurnstile(t *testing.T) {
	w := newCaptchaWorld(t, auth.CaptchaOff, 18)
	u := w.p.CreateUser("tsuser", false)
	tw := newSiteverifyWeb(t, w)
	ctx := context.Background()

	// D59: while off (and while pow) nothing contacts Cloudflare or Google: no
	// challenge, login, reset or setup request dials.
	for _, k := range []auth.CaptchaKind{auth.CaptchaOff, auth.CaptchaPow} {
		w.set(auth.CaptchaConfig{Kind: k, Difficulty: auth.PowMinDifficulty, SiteKey: "site", SecretKey: secret.New(turnstileSecret)})
		if _, err := w.issue(auth.PurposeLogin, "192.0.2.9", auth.NewBrowserBinding()); err != nil {
			t.Fatal(err)
		}
		_ = w.login(u, turnstileSolution("tok"))
		_ = w.login(u, recaptchaSolution("tok"))
		_ = w.p.App.Auth.RequestPasswordReset(ctx, u.Email, turnstileSolution("tok"), testClient)
		_ = w.p.App.Auth.ResendAccountSetup(ctx, u.Email, turnstileSolution("tok"), testClient)
	}
	if tw.calls.Load() != 0 || len(tw.web.Dials()) != 0 {
		t.Fatalf("contacted siteverify while off and pow (%d calls, dials %v)", tw.calls.Load(), tw.web.Dials())
	}

	w.set(auth.CaptchaConfig{Kind: auth.CaptchaTurnstile, Difficulty: 18, SiteKey: "site", SecretKey: secret.New(turnstileSecret)})
	// Success with the public URL's hostname; the form carries the secret
	// and the token only.
	if err := w.login(u, turnstileSolution("good-token")); err != nil {
		t.Fatalf("turnstile login: %v", err)
	}
	if path, form := tw.last(); path != "/turnstile/v0/siteverify" || form != (url.Values{"response": {"good-token"}, "secret": {turnstileSecret}}).Encode() {
		t.Fatalf("request to %s with %q", path, form)
	}
	// A pow solution or none is refused without a call.
	calls := tw.calls.Load()
	if err := w.login(u, w.solvedPowAnyway(t)); problemCode(err) != apierrors.CaptchaFailed {
		t.Fatalf("pow under turnstile: %v", err)
	}
	if err := w.login(u, auth.CaptchaSolution{}); problemCode(err) != apierrors.CaptchaFailed || tw.calls.Load() != calls {
		t.Fatalf("missing token: %v", err)
	}

	refusals := map[string]func(rw http.ResponseWriter, r *http.Request){
		"unsuccessful": func(rw http.ResponseWriter, _ *http.Request) {
			_, _ = io.WriteString(rw, `{"success":false,"hostname":"127.0.0.1","action":"login","error-codes":["invalid-input-response"]}`)
		},
		"other hostname": func(rw http.ResponseWriter, _ *http.Request) {
			_, _ = io.WriteString(rw, `{"success":true,"hostname":"evil.example","action":"login"}`)
		},
		"no hostname": func(rw http.ResponseWriter, _ *http.Request) {
			_, _ = io.WriteString(rw, `{"success":true,"action":"login"}`)
		},
		"status 500": func(rw http.ResponseWriter, _ *http.Request) {
			rw.WriteHeader(http.StatusInternalServerError)
			_, _ = io.WriteString(rw, `{"success":true,"hostname":"127.0.0.1","action":"login"}`)
		},
		"not json": func(rw http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(rw, `success`) },
		// The coordinator's checks: a redirect is never followed and an
		// oversize answer fails closed, even one that starts with success.
		"redirect": func(rw http.ResponseWriter, r *http.Request) {
			http.Redirect(rw, r, "https://example.com/turnstile/v0/siteverify?again=1", http.StatusFound)
		},
		"redirect 307": func(rw http.ResponseWriter, r *http.Request) {
			http.Redirect(rw, r, "https://example.com/turnstile/v0/siteverify", http.StatusTemporaryRedirect)
		},
		"oversize": func(rw http.ResponseWriter, _ *http.Request) {
			_, _ = io.WriteString(rw, `{"success":true,"hostname":"127.0.0.1","action":"login","cdata":"`+strings.Repeat("x", auth.SiteverifyMaxResponse)+`"}`)
		},
	}
	for name, fn := range refusals {
		tw.set(fn)
		before := tw.calls.Load()
		if err := w.login(u, turnstileSolution("token-"+strings.ReplaceAll(name, " ", "-"))); problemCode(err) != apierrors.CaptchaFailed {
			t.Fatalf("%s: %v", name, err)
		}
		if got := tw.calls.Load() - before; got != 1 {
			t.Fatalf("%s: %d siteverify calls (a redirect was followed?)", name, got)
		}
	}
	// No secret key: refused without contacting Cloudflare.
	w.set(auth.CaptchaConfig{Kind: auth.CaptchaTurnstile, Difficulty: 18, SiteKey: "site"})
	before := tw.calls.Load()
	if err := w.login(u, turnstileSolution("tok")); problemCode(err) != apierrors.CaptchaFailed || tw.calls.Load() != before {
		t.Fatalf("without secret: %v", err)
	}
	// The secret key never reaches a log line.
	if strings.Contains(w.p.Logs.String(), turnstileSecret) {
		t.Fatal("the Turnstile secret key was logged")
	}
}

// solvedPowAnyway is a well-formed pow solution (issued while pow).
func (w *captchaWorld) solvedPowAnyway(t *testing.T) auth.CaptchaSolution {
	t.Helper()
	cur := *w.cfg.Load()
	w.set(auth.CaptchaConfig{Kind: auth.CaptchaPow, Difficulty: auth.PowMinDifficulty})
	s := w.solved(auth.PurposeLogin)
	w.set(cur)
	return s
}

// D94: the provider state TASK-0086 needs for the Turnstile CSP.
// AC: SPEC-0009 AC-26
func TestCaptchaProvider(t *testing.T) {
	w := newCaptchaWorld(t, auth.CaptchaOff, 18)
	for _, k := range []auth.CaptchaKind{auth.CaptchaOff, auth.CaptchaPow, auth.CaptchaTurnstile, auth.CaptchaRecaptcha} {
		w.set(auth.CaptchaConfig{Kind: k, Difficulty: 18})
		if got, err := w.p.App.Auth.CaptchaProvider(context.Background()); err != nil || got != k {
			t.Fatalf("%s: %s %v", k, got, err)
		}
	}
	// Without a source (the product default) the captcha is off.
	w.p.App.Auth.SetCaptchaSource(nil)
	if got, _ := w.p.App.Auth.CaptchaProvider(context.Background()); got != auth.CaptchaOff {
		t.Fatal(got)
	}
}

func randomBytes(n int) []byte {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return b
}

// 00077 goes down (dropping auth.pow_redeemed) and up again with
// redemptions present; the table's checks hold.
func TestPowMigrationRoundtrip(t *testing.T) {
	ctx := context.Background()
	url := paneltest.EmptyDatabaseURL(t)
	pool := paneltest.PoolFor(t, url)
	if err := migrations.Apply(ctx, pool, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO auth.pow_redeemed (challenge_sha256, keep_until) VALUES ($1, now())`, randomBytes(32)); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO auth.pow_redeemed (challenge_sha256, keep_until) VALUES ($1, now())`, randomBytes(31)); err == nil {
		t.Fatal("stored a 31-byte hash")
	}
	sqlDB := stdlib.OpenDBFromPool(pool)
	t.Cleanup(func() { _ = sqlDB.Close() })
	provider, err := goose.NewProvider(goose.DialectPostgres, sqlDB, migrations.FS(),
		goose.WithTableName("platform_goose_version"), goose.WithDisableGlobalRegistry(true))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := provider.DownTo(ctx, 76); err != nil {
		t.Fatalf("down to 00076: %v", err)
	}
	var gone bool
	if err := pool.QueryRow(ctx, `SELECT to_regclass('auth.pow_redeemed') IS NULL`).Scan(&gone); err != nil || !gone {
		t.Fatalf("00077 left state behind (%v)", err)
	}
	if _, err := provider.Up(ctx); err != nil {
		t.Fatalf("up again: %v", err)
	}
	var n int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM auth.pow_redeemed`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("after the roundtrip: %d %v", n, err)
	}
}

// rv0152 F1 (ported reproduction): a Turnstile token counts only with the
// action of the operation the server selected; a missing or another
// action is refused for login, reset and setup alike.
// AC: SPEC-0009 AC-26
func TestAttackTurnstileActionBinding(t *testing.T) {
	w := newCaptchaWorld(t, auth.CaptchaTurnstile, 18)
	w.set(auth.CaptchaConfig{Kind: auth.CaptchaTurnstile, Difficulty: 18, SiteKey: "site", SecretKey: secret.New(turnstileSecret)})
	tw := newSiteverifyWeb(t, w)
	u := w.p.CreateUser("actionuser", false)
	ctx := context.Background()
	ops := map[string]func(auth.CaptchaSolution) error{
		"login": func(s auth.CaptchaSolution) error { return w.login(u, s) },
		"reset": func(s auth.CaptchaSolution) error {
			return w.p.App.Auth.RequestPasswordReset(ctx, u.Email, s, testClient)
		},
		"setup": func(s auth.CaptchaSolution) error {
			return w.p.App.Auth.ResendAccountSetup(ctx, u.Email, s, testClient)
		},
	}
	for want, run := range ops {
		for _, action := range []string{"", "login", "reset", "setup", "LOGIN", "other"} {
			tw.set(func(rw http.ResponseWriter, _ *http.Request) {
				if action == "" {
					_, _ = io.WriteString(rw, `{"success":true,"hostname":"127.0.0.1"}`)
					return
				}
				_, _ = fmt.Fprintf(rw, `{"success":true,"hostname":"127.0.0.1","action":%q}`, action)
			})
			err := run(turnstileSolution("token-" + want + "-" + action))
			if action == want {
				if err != nil {
					t.Fatalf("%s: matching action refused: %v", want, err)
				}
			} else if problemCode(err) != apierrors.CaptchaFailed {
				t.Fatalf("%s accepted action %q: %v", want, action, err)
			}
		}
	}
	// The mapping is the web widget's (TASK-0154 renders with it).
	for p, a := range map[auth.CaptchaPurpose]string{auth.PurposeLogin: "login", auth.PurposeReset: "reset", auth.PurposeSetup: "setup"} {
		if got, ok := auth.TurnstileAction(p); !ok || got != a {
			t.Fatalf("action of %d: %q", p, got)
		}
	}
	if _, ok := auth.TurnstileAction(0); ok {
		t.Fatal("purpose 0 has an action")
	}
}

// rv0152 F2 (ported reproduction): once an IP's issuance limit is spent,
// further requests from it (missing, rotated or reused cookies, also
// concurrent ones) neither mint nor read a browser binding and create no
// browser counter; the answer is 429 with the IP window's Retry-After.
func TestAttackRejectedIssuanceAllocatesNoBrowserCounter(t *testing.T) {
	w := newCaptchaWorld(t, auth.CaptchaPow, 18)
	b := auth.NewBrowserBinding()
	const ip = "192.0.2.123"
	for range auth.CaptchaIssuesPerIP {
		if _, err := w.issue(auth.PurposeLogin, ip, b); err != nil {
			t.Fatal(err)
		}
	}
	before := w.count("SELECT count(*) FROM platform.rate_counters")
	var minted atomic.Int64
	mint := func() secret.Secret { minted.Add(1); return auth.NewBrowserBinding() } // a missing cookie: the handler mints one
	ctx := context.Background()
	check := func(err error) {
		t.Helper()
		var pe *problem.Error
		if !errors.As(err, &pe) || pe.Code != apierrors.RateLimited || pe.RetryAfter <= 0 || pe.RetryAfter > auth.CaptchaIssueIPWindow {
			t.Fatalf("refused issue: %v", err)
		}
	}
	for range 50 { // missing cookie
		_, err := w.p.App.Auth.IssueCaptcha(ctx, auth.PurposeLogin, netip.MustParseAddr(ip), mint)
		check(err)
	}
	for range 50 { // a rotated, well-formed cookie each time
		_, err := w.issue(auth.PurposeLogin, ip, auth.NewBrowserBinding())
		check(err)
	}
	var wg sync.WaitGroup
	for range 32 { // concurrent
		wg.Go(func() {
			_, err := w.p.App.Auth.IssueCaptcha(ctx, auth.PurposeReset, netip.MustParseAddr(ip), mint)
			var pe *problem.Error
			if !errors.As(err, &pe) || pe.Code != apierrors.RateLimited {
				t.Errorf("concurrent refused issue: %v", err)
			}
		})
	}
	wg.Wait()
	if minted.Load() != 0 {
		t.Fatalf("a refused IP minted %d browser bindings", minted.Load())
	}
	if after := w.count("SELECT count(*) FROM platform.rate_counters"); after != before {
		t.Fatalf("refused requests created %d counters (%d -> %d)", after-before, before, after)
	}
	// The admitted path still charges the browser: another IP with b.
	if _, err := w.issue(auth.PurposeLogin, "192.0.2.124", b); err != nil {
		t.Fatal(err)
	}
	if after := w.count("SELECT count(*) FROM platform.rate_counters"); after != before+1 {
		t.Fatalf("admitted issue: %d counters, want %d (one new IP row)", after, before+1)
	}
}

// LeadingZeroBits across bytes and the 64-bit words (rv0152).
func TestPowLeadingZeroBitsWords(t *testing.T) {
	for want := 0; want <= 256; want++ {
		var h [32]byte
		if want < 256 {
			h[want/8] = 0x80 >> (want % 8)
		}
		if got := auth.LeadingZeroBits(h); got != want {
			t.Fatalf("%d leading zero bits counted as %d", want, got)
		}
		// Lower bits after the first one change nothing.
		if want < 255 {
			h[31] |= 0x01
			if got := auth.LeadingZeroBits(h); got != want {
				t.Fatalf("%d with trailing bits: %d", want, got)
			}
		}
	}
}
