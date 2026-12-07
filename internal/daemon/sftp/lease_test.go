//go:build linux || darwin

package sftp

import (
	"context"
	"encoding/base64"
	"fmt"
	"net/netip"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"

	"github.com/halvo/halvo/internal/shared/secret"
)

// open starts an SFTP session for alice and waits until it is active.
func (h *harness) open(ip string) (*ssh.Client, *sftp.Client) {
	h.t.Helper()
	c, err := h.connect(ip, clientConfig(h.username(), testPassword))
	if err != nil {
		h.t.Fatal(err)
	}
	s, err := sftp.NewClient(c)
	if err != nil {
		h.t.Fatal(err)
	}
	h.t.Cleanup(func() { _ = s.Close(); _ = c.Close() })
	return c, s
}

func closedWithin(t *testing.T, c *ssh.Client, d time.Duration) time.Duration {
	t.Helper()
	start := time.Now()
	done := make(chan struct{})
	go func() { _ = c.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(d):
		t.Fatalf("session still open after %v", d)
	}
	return time.Since(start)
}

// SPEC-0003 AC-18: a panel renewal updates the perms; valid: false closes the
// session; a failed renewal keeps the lease until its expiry.
// AC: SPEC-0003 AC-18
func TestPanelLease(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, 0)
		h.panel.perms = Perms{Read: true}
		_, c := h.open("192.0.2.60")
		_, err := c.Create("/f")
		wantCode(t, "create before renewal", err, codePermission)
		h.panel.mu.Lock()
		h.panel.perms = Perms{Read: true, Create: true}
		h.panel.mu.Unlock()
		synctest.Sleep(5*time.Minute + time.Second)
		f, err := c.Create("/f")
		must(t, err)
		must(t, f.Close())
		if n := len(h.panel.renewals); n != 1 || len(h.panel.renewals[0]) != 1 || h.panel.renewals[0][0].UserID != h.userID {
			t.Fatalf("renewals %v", h.panel.renewals)
		}

		// valid: false closes.
		h.panel.mu.Lock()
		h.panel.renew = func(l Lease) Renewal { return Renewal{SessionID: l.SessionID, Valid: false} }
		h.panel.mu.Unlock()
		sc, _ := h.open("192.0.2.61")
		synctest.Sleep(5 * time.Minute)
		closedWithin(t, sc, time.Second)
	})
}

func TestFailedRenewalKeepsLeaseUntilExpiry(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, 0)
		h.panel.renewErr = ErrUnavailable
		start := time.Now()
		sc, c := h.open("192.0.2.62")
		synctest.Sleep(5*time.Minute + time.Second) // the renewal failed
		if _, err := c.Stat("/"); err != nil {
			t.Fatalf("session closed by a failed renewal: %v", err)
		}
		closedWithin(t, sc, 5*time.Minute)
		if got := time.Since(start); got < 10*time.Minute || got > 10*time.Minute+time.Second {
			t.Fatalf("closed %v after start, want at the 10 min lease expiry", got)
		}
	})
}

// The Authorizer closes a session within 1 s of a revocation and on
// staleness at the next authorization lease check.
func TestAuthorizerCloses(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, 0)
		sc, _ := h.open("192.0.2.63")
		h.authz.revoke(h.userID, 2)
		if got := closedWithin(t, sc, time.Second); got > time.Second {
			t.Fatal(got)
		}
		synctest.Wait()
		if h.sessions() != 0 || h.authz.count() != 0 {
			t.Fatal("revoked session not unregistered")
		}
		// A new login with the old auth_version is refused.
		if c, err := h.connect("192.0.2.63", clientConfig(h.username(), testPassword)); err == nil {
			synctest.Wait()
			closedWithin(t, c, time.Second)
		}
		h.panel.av = 2
		sc2, _ := h.open("192.0.2.63")
		h.authz.mu.Lock()
		h.authz.stale = true
		h.authz.mu.Unlock()
		if got := closedWithin(t, sc2, time.Minute+time.Second); got > time.Minute {
			t.Fatalf("stale session closed after %v", got)
		}
	})
}

// Register-then-check (D28): a revocation applied between Register and Check
// (paused hook) still keeps the session out.
func TestRegisterThenCheck(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, 0)
		h.srv.afterRegister = func(s SessionInfo) { h.authz.revoke(s.UserID, s.AuthVersion+1) }
		c, err := h.connect("192.0.2.64", clientConfig(h.username(), testPassword))
		if err == nil {
			closedWithin(t, c, time.Second)
		}
		synctest.Wait()
		if h.sessions() != 0 || h.roots.held() != 0 || h.authz.count() != 0 {
			t.Fatal("a session revoked between Register and Check was admitted")
		}
	})
}

// 24 h lifetime and 15 min idle.
func TestLifetimeAndIdle(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, 0, withLimits(func(l *Limits) { l.IdleTimeout = 48 * time.Hour }))
		start := time.Now()
		sc, _ := h.open("192.0.2.65")
		closedWithin(t, sc, 25*time.Hour)
		if got := time.Since(start); got < 24*time.Hour || got > 24*time.Hour+time.Second {
			t.Fatalf("lifetime %v", got)
		}
	})
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, 0)
		sc, c := h.open("192.0.2.66")
		synctest.Sleep(10 * time.Minute)
		if _, err := c.Stat("/"); err != nil { // activity resets the idle timer
			t.Fatal(err)
		}
		start := time.Now()
		closedWithin(t, sc, 16*time.Minute)
		if got := time.Since(start); got < 15*time.Minute || got > 15*time.Minute+time.Second {
			t.Fatalf("idle close after %v", got)
		}
	})
}

// S-13: passwords are secret.Secret and never logged; no log line carries a
// password, token or key.
func TestNoSecretsInLogs(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, 0)
		wrong := "wrong-password-7f3a9c"
		for _, pw := range []string{wrong, testPassword} {
			if c, err := h.connect("192.0.2.70", clientConfig(h.username(), pw)); err == nil {
				_ = c.Close()
			}
		}
		synctest.Wait()
		logs := h.logs.String()
		key := base64.StdEncoding.EncodeToString(h.srv.cfg.HostKey.PublicKey().Marshal())
		for _, secretValue := range []string{wrong, testPassword, key} {
			if strings.Contains(logs, secretValue) {
				t.Fatalf("log contains a secret: %s", logs)
			}
		}
		if !strings.Contains(logs, "sftp authentication failed") || !strings.Contains(logs, "sftp session opened") {
			t.Fatalf("expected log lines missing: %s", logs)
		}
		c := Credentials{Username: "alice", ServerID: h.serverID, Password: secret.New(wrong), ClientIP: netip.MustParseAddr("192.0.2.70")}
		for _, s := range []string{fmt.Sprintf("%v", c), fmt.Sprintf("%+v", c), fmt.Sprintf("%#v", c)} {
			if strings.Contains(s, wrong) {
				t.Fatalf("Credentials render the password: %s", s)
			}
		}
		_ = context.Background()
	})
}

// Keepalive 30 s, 3 missed: a client that never answers keepalive@openssh.com
// is closed after three unanswered intervals; one that answers stays.
func TestKeepaliveLost(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, 0)
		raw := h.ln.dial(t, "192.0.2.80")
		conn, chans, reqs, err := ssh.NewClientConn(raw, "halvo.test", clientConfig(h.username(), testPassword))
		must(t, err)
		go func() {
			for range reqs { // read global requests, never reply
			}
		}()
		go func() {
			for nc := range chans {
				_ = nc.Reject(ssh.Prohibited, "")
			}
		}()
		start := time.Now()
		done := make(chan struct{})
		go func() { _ = conn.Wait(); close(done) }()
		select {
		case <-done:
		case <-time.After(5 * time.Minute):
			t.Fatal("silent client not closed")
		}
		if got := time.Since(start); got < 90*time.Second || got > 121*time.Second {
			t.Fatalf("closed after %v, want after three missed 30 s keepalives", got)
		}
		synctest.Wait()
		if h.sessions() != 0 {
			t.Fatal("session left")
		}
		// An answering client (ssh.NewClient replies to every request) stays.
		sc, c := h.open("192.0.2.81")
		synctest.Sleep(10 * time.Minute)
		if _, err := c.Stat("/"); err != nil {
			t.Fatalf("answering client closed: %v", err)
		}
		_ = sc.Close()
	})
}
