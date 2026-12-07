package http_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/halvo/halvo/internal/panel/auth"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/shared/secret"
)

// countingHasher counts Argon2id verifications (AC-10).
type countingHasher struct {
	auth.Argon2id
	verifies atomic.Int64
}

func (c *countingHasher) Verify(p secret.Secret, phc string) (bool, error) {
	c.verifies.Add(1)
	return c.Argon2id.Verify(p, phc)
}

func login(p *paneltest.Panel, identifier, password string, cookie string) paneltest.Response {
	return p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/client/auth/login", Cookie: cookie,
		Body: map[string]string{"identifier": identifier, "password": password}})
}

func sessionCookie(t *testing.T, res paneltest.Response) *http.Cookie {
	t.Helper()
	for _, c := range (&http.Response{Header: res.Header}).Cookies() {
		if c.Name == "__Host-halvo_session" {
			return c
		}
	}
	t.Fatalf("no session cookie in %v", res.Header)
	return nil
}

// AC-09: login with username or email in any case sets the cookie as
// specified; the session endpoint returns the user; only SHA-256 is stored.
// AC: SPEC-0001 AC-09
func TestLoginSetsCookieAndStoresOnlyHash(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	u := p.CreateUser("alice", true)
	for _, ident := range []string{"alice", "  ALICE ", u.Email, strings.ToUpper(u.Email)} {
		res := login(p, ident, u.Password, "")
		if res.Status != http.StatusOK {
			t.Fatalf("login %q: %d %s", ident, res.Status, res.Body)
		}
		raw := res.Header.Values("Set-Cookie")
		if len(raw) != 1 {
			t.Fatalf("Set-Cookie = %v", raw)
		}
		for _, attr := range []string{"HttpOnly", "Secure", "SameSite=Lax", "Path=/"} {
			if !strings.Contains(raw[0], attr) {
				t.Errorf("cookie %q lacks %s", raw[0], attr)
			}
		}
		if strings.Contains(strings.ToLower(raw[0]), "domain=") {
			t.Errorf("cookie %q has a Domain", raw[0])
		}
		c := sessionCookie(t, res)
		if len(c.Value) != auth.SessionTokenLen {
			t.Errorf("token length %d", len(c.Value))
		}
		var body struct {
			State string `json:"state"`
			User  struct {
				ID string `json:"id"`
			} `json:"user"`
		}
		res.JSON(t, &body)
		if body.State != "authenticated" || body.User.ID != u.ID {
			t.Errorf("login result %s", res.Body)
		}
		sess := p.Do(paneltest.Request{Method: http.MethodGet, Path: "/api/client/auth/session", Cookie: c.Value})
		if sess.Status != http.StatusOK || !bytes.Contains(sess.Body, []byte(u.ID)) {
			t.Fatalf("session: %d %s", sess.Status, sess.Body)
		}
		// The database holds only the SHA-256 of the token.
		want := sha256.Sum256([]byte(c.Value))
		var n int
		if err := p.Pool.QueryRow(context.Background(), "SELECT count(*) FROM auth.sessions WHERE token_sha256 = $1", want[:]).Scan(&n); err != nil || n != 1 {
			t.Fatalf("hash row: n=%d err=%v", n, err)
		}
		var leaked int
		if err := p.Pool.QueryRow(context.Background(),
			"SELECT count(*) FROM auth.sessions s WHERE position($1 in s::text) > 0", c.Value).Scan(&leaked); err != nil || leaked != 0 {
			t.Fatalf("token stored in clear: n=%d err=%v", leaked, err)
		}
	}
}

// AC-10: wrong password and unknown identifier get byte-identical 401
// bodies, each after exactly one Argon2id verification; before and after the
// threshold a known and an unknown identifier behave the same.
// AC: SPEC-0001 AC-10
func TestLoginFailuresIdenticalAndSameCost(t *testing.T) {
	h := &countingHasher{}
	p := paneltest.New(t, paneltest.Options{Hasher: h})
	u := p.CreateUser("bob", false)

	before := h.verifies.Load()
	wrong := login(p, "bob", "wrong password but long", "")
	afterWrong := h.verifies.Load()
	unknown := login(p, "nobody", "wrong password but long", "")
	afterUnknown := h.verifies.Load()
	if wrong.Status != http.StatusUnauthorized || unknown.Status != http.StatusUnauthorized {
		t.Fatalf("status %d / %d", wrong.Status, unknown.Status)
	}
	if !bytes.Equal(wrong.Body, unknown.Body) {
		t.Fatalf("bodies differ:\n%s\n%s", wrong.Body, unknown.Body)
	}
	if wrong.Code() != "invalid_credentials" {
		t.Fatalf("code %q", wrong.Code())
	}
	if afterWrong-before != 1 || afterUnknown-afterWrong != 1 {
		t.Fatalf("verifications: wrong %d, unknown %d (want 1 each)", afterWrong-before, afterUnknown-afterWrong)
	}

	// Up to the threshold both keep answering 401 the same way.
	for range auth.IdentifierThreshold - 1 {
		a, b := login(p, "bob", "wrong password but long", ""), login(p, "nobody", "wrong password but long", "")
		if a.Status != b.Status || !bytes.Equal(a.Body, b.Body) || a.Header.Get("Retry-After") != b.Header.Get("Retry-After") {
			t.Fatalf("before threshold: %d %q vs %d %q", a.Status, a.Header.Get("Retry-After"), b.Status, b.Header.Get("Retry-After"))
		}
	}
	// After the threshold both are rate-limited without a verification.
	n := h.verifies.Load()
	a, b := login(p, "bob", u.Password, ""), login(p, "nobody", u.Password, "")
	if a.Status != http.StatusTooManyRequests || b.Status != http.StatusTooManyRequests {
		t.Fatalf("after threshold: %d %d", a.Status, b.Status)
	}
	if a.Header.Get("Retry-After") == "" || a.Header.Get("Retry-After") != b.Header.Get("Retry-After") || !bytes.Equal(a.Body, b.Body) {
		t.Fatalf("Retry-After %q vs %q", a.Header.Get("Retry-After"), b.Header.Get("Retry-After"))
	}
	if h.verifies.Load() != n {
		t.Fatal("a locked identifier still verified the password")
	}
}

// AC-11, S-09: lockout per identifier (5 / 15 min) does not lock another
// identifier from the same IP; per IP (50 / 15 min); doubling delay; both
// lift after the window; counters live in PostgreSQL.
// AC: SPEC-0001 AC-11
func TestLoginLockout(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	victim := p.CreateUser("victim", false)
	other := p.CreateUser("other", false)

	for range auth.IdentifierThreshold {
		if res := login(p, "victim", "wrong password but long", ""); res.Status != http.StatusUnauthorized {
			t.Fatalf("failure: %d", res.Status)
		}
	}
	res := login(p, "victim", victim.Password, "")
	if res.Status != http.StatusTooManyRequests || res.Code() != "rate_limited" || res.Header.Get("Retry-After") != "1" {
		t.Fatalf("locked: %d %s Retry-After %q", res.Status, res.Body, res.Header.Get("Retry-After"))
	}
	// Another identifier from the same IP is not locked.
	if res := login(p, "other", other.Password, ""); res.Status != http.StatusOK {
		t.Fatalf("other identifier: %d %s", res.Status, res.Body)
	}
	// The delay doubles with every further failure: 1 s, 2 s, 4 s.
	for i, want := range []int{2, 4, 8} {
		p.Clock.Advance(time.Duration(want/2) * time.Second)
		if res := login(p, "victim", "wrong password but long", ""); res.Status != http.StatusUnauthorized {
			t.Fatalf("failure %d: %d", i, res.Status)
		}
		res := login(p, "victim", victim.Password, "")
		if res.Status != http.StatusTooManyRequests || res.Header.Get("Retry-After") != strconv.Itoa(want) {
			t.Fatalf("delay %d: %d Retry-After %q", i, res.Status, res.Header.Get("Retry-After"))
		}
	}
	// The window ends 15 min after the last failure.
	p.Clock.Advance(auth.LockoutWindow + time.Second)
	if res := login(p, "victim", victim.Password, ""); res.Status != http.StatusOK {
		t.Fatalf("after window: %d %s", res.Status, res.Body)
	}

	// Per IP: 50 failures with different identifiers from one IP.
	for i := range auth.IPThreshold {
		if res := login(p, "spray"+strconv.Itoa(i), "wrong password but long", ""); res.Status != http.StatusUnauthorized {
			t.Fatalf("spray %d: %d", i, res.Status)
		}
	}
	if res := login(p, "other", other.Password, ""); res.Status != http.StatusTooManyRequests {
		t.Fatalf("IP not limited: %d", res.Status)
	}
	var kinds int
	if err := p.Pool.QueryRow(context.Background(), "SELECT count(DISTINCT kind) FROM auth.login_counters").Scan(&kinds); err != nil || kinds != 2 {
		t.Fatalf("counters in PostgreSQL: kinds=%d err=%v", kinds, err)
	}
	p.Clock.Advance(auth.LockoutWindow + time.Second)
	if res := login(p, "other", other.Password, ""); res.Status != http.StatusOK {
		t.Fatalf("IP after window: %d", res.Status)
	}
}

func TestLockoutDelay(t *testing.T) {
	for extra, want := range map[int]time.Duration{0: time.Second, 1: 2 * time.Second, 9: 512 * time.Second, 10: 15 * time.Minute, 50: 15 * time.Minute} {
		if got := auth.LockoutDelay(extra); got != want {
			t.Errorf("LockoutDelay(%d) = %v, want %v", extra, got, want)
		}
	}
}

// AC-12: a presented session ID is never reused; logout deletes the row;
// idle expiry is extended per request; idle and absolute expiry end it.
// AC: SPEC-0001 AC-12
func TestSessionLifecycle(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	u := p.CreateUser("carol", false)
	session := func(c string) int {
		return p.Do(paneltest.Request{Method: http.MethodGet, Path: "/api/client/auth/session", Cookie: c}).Status
	}

	// A planted, well-formed session ID is not adopted.
	planted := strings.Repeat("A", auth.SessionTokenLen)
	c1 := sessionCookie(t, login(p, "carol", u.Password, planted)).Value
	if c1 == planted || session(planted) != http.StatusUnauthorized {
		t.Fatal("planted session ID reused")
	}
	// A second login with a valid session gets a new ID and kills the old.
	c2 := sessionCookie(t, login(p, "carol", u.Password, c1)).Value
	if c2 == c1 || session(c1) != http.StatusUnauthorized || session(c2) != http.StatusOK {
		t.Fatal("old session survived a new login")
	}

	// Logout deletes the row; the old cookie gets 401.
	out := p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/client/auth/logout", Cookie: c2})
	if out.Status != http.StatusNoContent || !strings.Contains(out.Header.Get("Set-Cookie"), "Max-Age=0") {
		t.Fatalf("logout: %d %v", out.Status, out.Header)
	}
	var n int
	_ = p.Pool.QueryRow(context.Background(), "SELECT count(*) FROM auth.sessions").Scan(&n)
	if n != 0 || session(c2) != http.StatusUnauthorized {
		t.Fatalf("after logout: rows=%d", n)
	}
	if res := p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/client/auth/logout", Cookie: c2}); res.Status != http.StatusUnauthorized {
		t.Fatalf("logout without session: %d", res.Status)
	}

	// Idle expiry moves with every request; absolute expiry stays.
	c3 := sessionCookie(t, login(p, "carol", u.Password, "")).Value
	for range 3 {
		p.Clock.Advance(auth.SessionIdle - time.Hour)
		if session(c3) != http.StatusOK {
			t.Fatal("idle expiry not extended")
		}
	}
	p.Clock.Advance(auth.SessionIdle)
	if session(c3) != http.StatusUnauthorized {
		t.Fatal("idle expiry ignored")
	}

	c4 := sessionCookie(t, login(p, "carol", u.Password, "")).Value
	start := p.Clock.Now()
	for p.Clock.Now().Sub(start) < auth.SessionAbsolute-auth.SessionIdle {
		p.Clock.Advance(auth.SessionIdle - time.Hour)
		if session(c4) != http.StatusOK {
			t.Fatalf("session ended early at %v", p.Clock.Now().Sub(start))
		}
	}
	p.Clock.Set(start.Add(auth.SessionAbsolute))
	if session(c4) != http.StatusUnauthorized {
		t.Fatal("absolute expiry ignored")
	}
}
