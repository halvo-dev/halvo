package http_test

import (
	"context"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/halvo/halvo/internal/panel/auth"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/platform/hook"
	"github.com/halvo/halvo/internal/shared/secret"
)

const newPassword = "a brand new passphrase for halvo"

func changePassword(p *paneltest.Panel, cookie, current, next string) paneltest.Response {
	return p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/client/account/password", Cookie: cookie,
		Body: map[string]string{"current_password": current, "new_password": next}})
}

// sudo enters sudo mode with the password (SPEC-0009 D9) and returns the
// session's new cookie (the ID rotates, D62).
func sudo(t *testing.T, p *paneltest.Panel, cookie, password string) string {
	t.Helper()
	res := p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/client/auth/sudo", Cookie: cookie,
		Body: map[string]string{"method": "password", "password": password}})
	if res.Status != http.StatusOK {
		t.Fatalf("sudo: %d %s", res.Status, res.Body)
	}
	return sessionCookie(t, res).Value
}

// sudoLogin logs u in and enters sudo mode.
func sudoLogin(t *testing.T, p *paneltest.Panel, u paneltest.User) string {
	t.Helper()
	return sudo(t, p, p.Login(u), u.Password)
}

func getSession(p *paneltest.Panel, cookie string) int {
	return p.Do(paneltest.Request{Method: http.MethodGet, Path: "/api/client/auth/session", Cookie: cookie}).Status
}

// pauseOnce returns a hook that blocks the first call at point until
// release closes and closes ready when it got there; later calls pass.
func pauseOnce(point string) (fn func(context.Context, string), ready, release chan struct{}) {
	ready, release = make(chan struct{}), make(chan struct{})
	var n atomic.Int64
	return func(_ context.Context, p string) {
		if p != point || n.Add(1) != 1 {
			return
		}
		close(ready)
		<-release
	}, ready, release
}

type revState struct {
	authVersion, sessions, entries, head, commands, jobs int64
	hash                                                 string
}

func state(t *testing.T, p *paneltest.Panel, userID string) revState {
	t.Helper()
	var s revState
	err := p.Pool.QueryRow(context.Background(), `SELECT u.auth_version, u.password_hash,
		(SELECT count(*) FROM auth.sessions WHERE user_id = u.id),
		(SELECT count(*) FROM authz.revocation_log),
		(SELECT head FROM authz.revocation_log_head),
		(SELECT count(*) FROM authz.revocation_commands),
		(SELECT count(*) FROM river_job WHERE kind = 'authz.deliver_revocation')
		FROM auth.users u WHERE u.id = $1`, userID).Scan(&s.authVersion, &s.hash, &s.sessions, &s.entries, &s.head, &s.commands, &s.jobs)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// SPEC-0003 AC-38 (§ Behavior 6.1, S-03) and AC-34: a password change bumps
// auth_version, ends every session of the user, gives the caller a new
// session with the new version (also a later login gets it), and records
// one user revocation with one RevokeSessions command and delivery job per
// enrolled node, all in one transaction.
// AC: SPEC-0003 AC-34
// AC: SPEC-0003 AC-38
func TestChangePassword(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	u := p.CreateUser("changer", false)
	first, other := sudoLogin(t, p, u), p.Login(u)
	n1, n2 := p.EnrollNode("node-a"), p.EnrollNode("node-b")
	p.CreateNode("pending") // not enrolled: no command

	res := changePassword(p, first, u.Password, newPassword)
	if res.Status != http.StatusNoContent || res.Header.Get("Cache-Control") != "no-store" {
		t.Fatalf("change: %d %s", res.Status, res.Body)
	}
	c := sessionCookie(t, res)
	if !c.HttpOnly || !c.Secure || c.SameSite != http.SameSiteLaxMode || c.Path != "/" {
		t.Fatalf("cookie attributes: %+v", c)
	}
	for _, old := range []string{first, other} {
		if st := getSession(p, old); st != http.StatusUnauthorized {
			t.Fatalf("old session still valid: %d", st)
		}
	}
	if st := getSession(p, c.Value); st != http.StatusOK {
		t.Fatalf("new session: %d", st)
	}
	s := state(t, p, u.ID)
	if s.authVersion != 2 || s.sessions != 1 || s.entries != 1 || s.head != 1 || s.commands != 2 || s.jobs != 2 {
		t.Fatalf("after change: %+v", s)
	}
	var kind, entryUser string
	var av int64
	if err := p.Pool.QueryRow(context.Background(), "SELECT kind, user_id, auth_version FROM authz.revocation_log WHERE seq = 1").Scan(&kind, &entryUser, &av); err != nil {
		t.Fatal(err)
	}
	if kind != "user" || entryUser != u.ID || av != 2 {
		t.Fatalf("log entry %s %s %d", kind, entryUser, av)
	}
	rows, err := p.Pool.Query(context.Background(), "SELECT node_id FROM authz.revocation_commands WHERE seq = 1 AND status = 'pending' ORDER BY node_id")
	if err != nil {
		t.Fatal(err)
	}
	var nodes []string
	for rows.Next() {
		var n string
		_ = rows.Scan(&n)
		nodes = append(nodes, n)
	}
	rows.Close()
	want := []string{n1.NodeID, n2.NodeID}
	if n1.NodeID > n2.NodeID {
		want = []string{n2.NodeID, n1.NodeID}
	}
	if strings.Join(nodes, ",") != strings.Join(want, ",") {
		t.Fatalf("commands for %v, want %v", nodes, want)
	}
	var newSessionAV, changedAt int64
	if err := p.Pool.QueryRow(context.Background(), `SELECT (SELECT auth_version FROM auth.sessions WHERE user_id = $1),
		(SELECT count(*) FROM auth.users WHERE id = $1 AND password_changed_at IS NOT NULL)`, u.ID).Scan(&newSessionAV, &changedAt); err != nil {
		t.Fatal(err)
	}
	if newSessionAV != 2 || changedAt != 1 {
		t.Fatalf("new session av %d, password_changed_at set %d", newSessionAV, changedAt)
	}
	// The old password is gone; a login with the new one gets a session with
	// the new auth_version (AC-34).
	if res := login(p, u.Username, u.Password, ""); res.Status != http.StatusUnauthorized {
		t.Fatalf("old password: %d", res.Status)
	}
	if res := login(p, u.Username, newPassword, ""); res.Status != http.StatusOK {
		t.Fatalf("new password: %d %s", res.Status, res.Body)
	}
	var minAV int64
	if err := p.Pool.QueryRow(context.Background(), "SELECT min(auth_version) FROM auth.sessions WHERE user_id = $1", u.ID).Scan(&minAV); err != nil {
		t.Fatal(err)
	}
	if minAV != 2 {
		t.Fatalf("a session of the user has auth_version %d", minAV)
	}
	if strings.Contains(p.Logs.String(), newPassword) || strings.Contains(p.Logs.String(), u.Password) {
		t.Fatal("a password reached the log (S-13)")
	}
}

// SPEC-0003 § Behavior 6.1, S-09: a wrong current password is 401
// invalid_credentials and counts on the login counters; after the threshold
// both the password change and the login of that account are locked.
// Malformed bodies and a policy violation change nothing.
func TestChangePasswordFailures(t *testing.T) {
	h := &countingHasher{}
	p := paneltest.New(t, paneltest.Options{Hasher: h})
	u := p.CreateUser("failer", false)
	cookie := sudoLogin(t, p, u)
	before := state(t, p, u.ID)
	verifies := h.verifies.Load()
	for _, c := range []struct {
		name   string
		body   any
		status int
		code   string
	}{
		{"short new password", map[string]string{"current_password": u.Password, "new_password": "short"}, 422, "validation_failed"},
		{"unknown member", map[string]string{"current_password": u.Password, "new_password": newPassword, "x": "y"}, 422, "validation_failed"},
		{"missing current", map[string]string{"new_password": newPassword}, 422, "validation_failed"},
		{"empty current", map[string]string{"current_password": "", "new_password": newPassword}, 422, "validation_failed"},
		{"current too long", map[string]string{"current_password": strings.Repeat("ä", 513), "new_password": newPassword}, 422, "validation_failed"},
		{"not JSON", "{", 400, "bad_request"},
	} {
		res := p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/client/account/password", Cookie: cookie, Body: c.body})
		if res.Status != c.status || res.Code() != c.code {
			t.Errorf("%s: %d %s", c.name, res.Status, res.Body)
		}
	}
	if n := h.verifies.Load() - verifies; n != 0 {
		t.Fatalf("a rejected body reached the password check (%d verifications)", n)
	}
	for i := range auth.IdentifierThreshold {
		res := changePassword(p, cookie, "wrong password number "+string(rune('a'+i)), newPassword)
		if res.Status != http.StatusUnauthorized || res.Code() != "invalid_credentials" {
			t.Fatalf("wrong current %d: %d %s", i, res.Status, res.Body)
		}
	}
	if res := changePassword(p, cookie, u.Password, newPassword); res.Status != http.StatusTooManyRequests {
		t.Fatalf("locked change: %d %s", res.Status, res.Body)
	}
	if res := login(p, u.Username, u.Password, ""); res.Status != http.StatusTooManyRequests {
		t.Fatalf("login after failed changes: %d (the counters are shared)", res.Status)
	}
	if after := state(t, p, u.ID); after != before {
		t.Fatalf("failed changes changed state: %+v → %+v", before, after)
	}
	if getSession(p, cookie) != http.StatusOK {
		t.Fatal("the session ended after failed changes")
	}
}

// SPEC-0003 AC-38: a password change whose transaction rolls back (here:
// the request is canceled after the version bump and the revocation, before
// commit) leaves nothing: same hash, auth_version, sessions, no log entry,
// head, command or job. The next revocation gets seq 1 (no gap).
// AC: SPEC-0003 AC-38
func TestChangePasswordRollback(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	u := p.CreateUser("rollback", false)
	cookie := sudoLogin(t, p, u)
	p.EnrollNode("rb-node")
	sess, _, err := p.App.Auth.Authenticate(context.Background(), secret.New(cookie))
	if err != nil {
		t.Fatal(err)
	}
	before := state(t, p, u.ID)
	ctx, cancel := context.WithCancel(context.Background())
	p.App.Auth.Hooks.Set(func(_ context.Context, point string) {
		if point == hook.PasswordBumped {
			cancel()
		}
	})
	_, err = p.App.Auth.ChangePassword(ctx, auth.ChangePasswordInput{Session: sess, Current: secret.New(u.Password), HasCurrent: true, New: secret.New(newPassword)})
	p.App.Auth.Hooks.Set(nil)
	if err == nil {
		t.Fatal("the canceled change committed")
	}
	if after := state(t, p, u.ID); after != before {
		t.Fatalf("rolled-back change left state: %+v → %+v", before, after)
	}
	if res := changePassword(p, cookie, u.Password, newPassword); res.Status != http.StatusNoContent {
		t.Fatalf("change after rollback: %d %s", res.Status, res.Body)
	}
	var seq int64
	if err := p.Pool.QueryRow(context.Background(), "SELECT max(seq) FROM authz.revocation_log").Scan(&seq); err != nil || seq != 1 {
		t.Fatalf("seq after rollback: %d %v, want 1 (no gap)", seq, err)
	}
}

// SPEC-0003 AC-38: two concurrent password changes of one user from two
// sessions: the one that verified first but commits second finds
// auth_version changed under its lock and answers 409 conflict; nothing of
// it is applied.
// AC: SPEC-0003 AC-38
func TestChangePasswordConcurrent(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	u := p.CreateUser("racer", false)
	a, b := sudoLogin(t, p, u), sudoLogin(t, p, u)
	fn, ready, release := pauseOnce(hook.PasswordVerified)
	p.App.Auth.Hooks.Set(fn)
	t.Cleanup(func() { p.App.Auth.Hooks.Set(nil) })
	done := make(chan paneltest.Response, 1)
	go func() { done <- changePassword(p, a, u.Password, newPassword+" A") }()
	paneltest.Wait(t, ready)
	if res := changePassword(p, b, u.Password, newPassword+" B"); res.Status != http.StatusNoContent {
		t.Fatalf("B: %d %s", res.Status, res.Body)
	}
	close(release)
	res := <-done
	if res.Status != http.StatusConflict || res.Code() != "conflict" {
		t.Fatalf("A: %d %s, want 409 conflict", res.Status, res.Body)
	}
	s := state(t, p, u.ID)
	if s.authVersion != 2 || s.entries != 1 || s.sessions != 1 {
		t.Fatalf("after the race: %+v", s)
	}
	if login(p, u.Username, newPassword+" B", "").Status != http.StatusOK || login(p, u.Username, newPassword+" A", "").Status != http.StatusUnauthorized {
		t.Fatal("the losing change was applied")
	}
}

// SPEC-0003 AC-36: a login paused after the password check (Argon2) and
// before its session insert, while the password changes, must not create a
// session: the auth_version moved under the user row lock, so it fails like
// a wrong password. No session with the old version survives.
// AC: SPEC-0003 AC-36
func TestLoginVersusPasswordChange(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	u := p.CreateUser("loginrace", false)
	cookie := sudoLogin(t, p, u)
	fn, ready, release := pauseOnce(hook.LoginVerified)
	p.App.Auth.Hooks.Set(fn)
	t.Cleanup(func() { p.App.Auth.Hooks.Set(nil) })
	done := make(chan paneltest.Response, 1)
	go func() { done <- login(p, u.Username, u.Password, "") }()
	paneltest.Wait(t, ready)
	if res := changePassword(p, cookie, u.Password, newPassword); res.Status != http.StatusNoContent {
		t.Fatalf("change: %d %s", res.Status, res.Body)
	}
	close(release)
	if res := <-done; res.Status != http.StatusUnauthorized || res.Code() != "invalid_credentials" {
		t.Fatalf("paused login: %d %s, want 401 invalid_credentials", res.Status, res.Body)
	}
	var stale int64
	if err := p.Pool.QueryRow(context.Background(), "SELECT count(*) FROM auth.sessions WHERE user_id = $1 AND auth_version < 2", u.ID).Scan(&stale); err != nil || stale != 0 {
		t.Fatalf("%d sessions with the old auth_version (%v)", stale, err)
	}
}

// SPEC-0003 AC-36: a password change paused after its version bump, before
// commit (a slow commit), holds the user row: a login of the same user
// waits on it and then fails (its snapshot is the old version), never
// creating a session with the old version.
// AC: SPEC-0003 AC-36
func TestSlowPasswordCommitVersusLogin(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	u := p.CreateUser("slowcommit", false)
	cookie := sudoLogin(t, p, u)
	fn, ready, release := pauseOnce(hook.PasswordBumped)
	p.App.Auth.Hooks.Set(fn)
	t.Cleanup(func() { p.App.Auth.Hooks.Set(nil) })
	done := make(chan paneltest.Response, 1)
	go func() { done <- changePassword(p, cookie, u.Password, newPassword) }()
	paneltest.Wait(t, ready)
	loginDone := make(chan paneltest.Response, 1)
	go func() { loginDone <- login(p, u.Username, u.Password, "") }()
	blocked := make(chan struct{})
	p.WaitReadyOrBlocked(t, blocked) // the login waits on the user row lock
	close(release)
	if res := <-done; res.Status != http.StatusNoContent {
		t.Fatalf("change: %d %s", res.Status, res.Body)
	}
	if res := <-loginDone; res.Status != http.StatusUnauthorized {
		t.Fatalf("login during the slow commit: %d %s", res.Status, res.Body)
	}
	var stale int64
	if err := p.Pool.QueryRow(context.Background(), "SELECT count(*) FROM auth.sessions WHERE user_id = $1 AND auth_version < 2", u.ID).Scan(&stale); err != nil || stale != 0 {
		t.Fatalf("%d sessions with the old auth_version (%v)", stale, err)
	}
}

// Review S1 (D43): the caller's session is re-validated with the time read
// under the user row lock: a session that expires while the current
// password is verified and the new one hashed changes nothing (401).
func TestChangePasswordSessionExpiresDuringHash(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	u := p.CreateUser("expiring", false)
	cookie := sudoLogin(t, p, u)
	ctx := context.Background()
	if _, err := p.Pool.Exec(ctx, "UPDATE auth.sessions SET absolute_expires_at = $1 WHERE user_id = $2", p.Clock.Now().Add(time.Second), u.ID); err != nil {
		t.Fatal(err)
	}
	before := state(t, p, u.ID)
	p.App.Auth.Hooks.Set(func(_ context.Context, point string) {
		if point == hook.PasswordVerified {
			p.Clock.Advance(2 * time.Second)
		}
	})
	t.Cleanup(func() { p.App.Auth.Hooks.Set(nil) })
	res := changePassword(p, cookie, u.Password, newPassword)
	if res.Status != http.StatusUnauthorized || res.Code() != "unauthorized" {
		t.Fatalf("expired session changed the password: %d %s", res.Status, res.Body)
	}
	if after := state(t, p, u.ID); after != before {
		t.Fatalf("state changed: %+v → %+v", before, after)
	}
}

// Review S1, SPEC-0009 D62: password_changed_at is the time read under the
// lock, not before the password hash; the rotated session keeps its
// creation time and absolute expiry, its idle expiry restarts at the lock
// time.
func TestChangePasswordTimesFromTheLock(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	u := p.CreateUser("timely", false)
	cookie := sudoLogin(t, p, u)
	var created0, absolute0 time.Time
	if err := p.Pool.QueryRow(context.Background(), `SELECT created_at, absolute_expires_at FROM auth.sessions WHERE user_id = $1`, u.ID).Scan(&created0, &absolute0); err != nil {
		t.Fatal(err)
	}
	p.App.Auth.Hooks.Set(func(_ context.Context, point string) {
		if point == hook.PasswordVerified {
			p.Clock.Advance(5 * time.Minute)
		}
	})
	t.Cleanup(func() { p.App.Auth.Hooks.Set(nil) })
	if res := changePassword(p, cookie, u.Password, newPassword); res.Status != http.StatusNoContent {
		t.Fatalf("change: %d %s", res.Status, res.Body)
	}
	now := p.Clock.Now()
	var changed, created, absolute, idle time.Time
	if err := p.Pool.QueryRow(context.Background(), `SELECT u.password_changed_at, s.created_at, s.absolute_expires_at, s.idle_expires_at
		FROM auth.users u JOIN auth.sessions s ON s.user_id = u.id WHERE u.id = $1`, u.ID).Scan(&changed, &created, &absolute, &idle); err != nil {
		t.Fatal(err)
	}
	if !changed.Equal(now) || !created.Equal(created0) || !absolute.Equal(absolute0) || !idle.Equal(now.Add(auth.SessionIdle)) {
		t.Fatalf("changed %v created %v absolute %v idle %v; now %v, created %v, absolute %v", changed, created, absolute, idle, now, created0, absolute0)
	}
}
