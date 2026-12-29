//go:build linux || darwin

package sftp

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/rsa"
	"errors"
	"io"
	"net"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"

	"github.com/halvo/halvo/internal/shared/ids"
)

// SPEC-0003 AC-15: the algorithm lists; CBC, SHA-1 and RSA-only clients fail;
// the banner is SSH-2.0-Halvo.
// AC: SPEC-0003 AC-15
func TestAlgorithms(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, 0)
		ok := clientConfig(h.username(), testPassword)
		c, err := h.connect("192.0.2.1", ok)
		must(t, err)
		if string(c.ServerVersion()) != "SSH-2.0-Halvo" {
			t.Fatalf("banner %q", c.ServerVersion())
		}
		_ = c.Close()
		for name, mutate := range map[string]func(*ssh.ClientConfig){
			"CBC cipher": func(c *ssh.ClientConfig) { c.Ciphers = []string{"aes128-cbc", "3des-cbc"} },
			"SHA-1 MAC":  func(c *ssh.ClientConfig) { c.Ciphers = []string{"aes128-ctr"}; c.MACs = []string{"hmac-sha1"} },
			"SHA-1 KEX": func(c *ssh.ClientConfig) {
				c.KeyExchanges = []string{"diffie-hellman-group14-sha1", "diffie-hellman-group1-sha1"}
			},
			"RSA host key": func(c *ssh.ClientConfig) { c.HostKeyAlgorithms = []string{ssh.KeyAlgoRSASHA256, ssh.KeyAlgoRSA} },
			"DSA host key": func(c *ssh.ClientConfig) { c.HostKeyAlgorithms = []string{"ssh-dss"} },
			"ECDH nistp":   func(c *ssh.ClientConfig) { c.KeyExchanges = []string{ssh.KeyExchangeECDHP256} },
		} {
			cfg := clientConfig(h.username(), testPassword)
			mutate(cfg)
			if c, err := h.connect("192.0.2.1", cfg); err == nil {
				_ = c.Close()
				t.Errorf("%s: handshake succeeded", name)
			}
		}
		for _, kex := range keyExchanges {
			cfg := clientConfig(h.username(), testPassword)
			cfg.KeyExchanges = []string{kex}
			c, err := h.connect("192.0.2.1", cfg)
			if err != nil {
				t.Fatalf("%s: %v", kex, err)
			}
			_ = c.Close()
		}
		if h.srv.HostKeyFingerprint() != ssh.FingerprintSHA256(h.srv.cfg.HostKey.PublicKey()) || !strings.HasPrefix(h.srv.HostKeyFingerprint(), "SHA256:") || strings.HasSuffix(h.srv.HostKeyFingerprint(), "=") {
			t.Fatal(h.srv.HostKeyFingerprint())
		}
	})
}

// Only Ed25519 host keys are accepted by New.
func TestNewRejectsOtherHostKeys(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	must(t, err)
	signer, err := ssh.NewSignerFromKey(key)
	must(t, err)
	if _, err := New(Config{HostKey: signer}, &fakePanel{}, &fakeRoots{}, fakeUsage{}, newAuthorizer()); err == nil {
		t.Fatal("RSA host key accepted")
	}
	_, ed, _ := ed25519.GenerateKey(nil)
	signer, _ = ssh.NewSignerFromKey(ed)
	if _, err := New(Config{HostKey: signer}, nil, &fakeRoots{}, fakeUsage{}, newAuthorizer()); err == nil {
		t.Fatal("nil authenticator accepted")
	}
}

// Only password and public-key authentication (SPEC-0009 D22, keyauth_test.go);
// keyboard-interactive and none fail without a panel call.
func TestRefusedAuthMethods(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, 0)
		for name, method := range map[string]ssh.AuthMethod{
			"keyboard-interactive": ssh.KeyboardInteractive(func(string, string, []string, []bool) ([]string, error) {
				return []string{testPassword}, nil
			}),
		} {
			cfg := clientConfig(h.username(), testPassword)
			cfg.Auth = []ssh.AuthMethod{method}
			if c, err := h.connect("192.0.2.2", cfg); err == nil {
				_ = c.Close()
				t.Errorf("%s accepted", name)
			}
		}
		cfg := clientConfig(h.username(), testPassword)
		cfg.Auth = nil
		if c, err := h.connect("192.0.2.2", cfg); err == nil {
			_ = c.Close()
			t.Error("none accepted")
		}
		if h.panel.calls() != 0 {
			t.Fatalf("%d panel calls", h.panel.calls())
		}
	})
}

// The username pre-filter refuses without a panel call; at most three
// password attempts per connection reach the panel.
func TestUsernameFilterAndAttempts(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, 0)
		for _, user := range []string{"alice", "alice.", ".srv_x", "alice.srv_short", "Alice." + h.serverID, "al." + h.serverID, "alice." + strings.ToUpper(h.serverID), "alice.usr_01m834d12we2e8b2v8d8353hcz", strings.Repeat("a", 33) + "." + h.serverID} {
			if c, err := h.connect("192.0.2.3", clientConfig(user, testPassword)); err == nil {
				_ = c.Close()
				t.Errorf("%q accepted", user)
			}
		}
		if h.panel.calls() != 0 {
			t.Fatalf("pre-filter made %d panel calls", h.panel.calls())
		}
		// A dotted username is split at the last '.'.
		h.panel.users["al.ice"] = h.userID
		c, err := h.connect("192.0.2.3", clientConfig("al.ice."+h.serverID, testPassword))
		must(t, err)
		_ = c.Close()

		before := h.panel.calls()
		tries := 0
		cfg := clientConfig(h.username(), "")
		cfg.Auth = []ssh.AuthMethod{ssh.RetryableAuthMethod(ssh.PasswordCallback(func() (string, error) {
			tries++
			return "wrong", nil
		}), 10)}
		if c, err := h.connect("192.0.2.3", cfg); err == nil {
			_ = c.Close()
			t.Fatal("wrong password accepted")
		}
		if got := h.panel.calls() - before; got > 3 || got < 1 {
			t.Fatalf("%d panel calls for one connection, want ≤ 3", got)
		}
	})
}

// Handshake, auth and admission must finish within 10 s.
func TestHandshakeTimeout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, 0)
		silent := h.ln.dial(t, "192.0.2.4")
		start := time.Now()
		_, _ = io.Copy(io.Discard, silent)
		if got := time.Since(start); got != 10*time.Second {
			t.Fatalf("silent client closed after %v", got)
		}
		// A client that completes key exchange but never sends its password:
		// the server drops it at 10 s and releases its pre-auth slot.
		raw := h.ln.dial(t, "192.0.2.4")
		cfg := clientConfig(h.username(), testPassword)
		cfg.Auth = []ssh.AuthMethod{ssh.PasswordCallback(func() (string, error) {
			time.Sleep(time.Hour) //nolint:forbidigo // the bubble's fake clock stalls the client goroutine; synctest.Sleep's Wait is not allowed there
			return testPassword, nil
		})}
		go func() { _, _, _, _ = ssh.NewClientConn(raw, "halvo.test", cfg) }()
		synctest.Sleep(9 * time.Second)
		h.srv.mu.Lock()
		before := len(h.srv.preauth)
		h.srv.mu.Unlock()
		synctest.Sleep(time.Second + time.Millisecond)
		h.srv.mu.Lock()
		after := len(h.srv.preauth)
		h.srv.mu.Unlock()
		if before != 1 || after != 0 {
			t.Fatalf("pre-auth connections at 9 s: %d, at 10 s: %d", before, after)
		}
		synctest.Sleep(time.Hour) // let the stalled callback return inside the bubble
	})
}

// T-D03: a panic on one connection's goroutine (here inside the password
// check of the handshake's auth phase) is contained to that connection. It
// is closed, its pre-auth slots are released, the panic is logged at ERROR
// with its type and stack but never its value (which here carries the
// password), and Serve keeps serving the next connection.
func TestHandlePanicIsContainedPerConnection(t *testing.T) {
	for _, test := range []struct {
		name, panicType string
		boom            func()
	}{
		{"value with a secret", "panic_type=string", func() { panic("grant for " + testPassword) }},
		{"runtime error", "runtime_error=\"runtime error: index out of range", func() {
			lines := strings.Fields(testPassword)
			_ = lines[len(testPassword)]
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				h := newHarness(t, 0)
				var armed atomic.Bool
				armed.Store(true)
				h.panel.pwGrant = func(*Grant) {
					if armed.Load() {
						test.boom()
					}
				}
				if c, err := h.connect("192.0.2.30", clientConfig(h.username(), testPassword)); err == nil {
					_ = c.Close()
					t.Fatal("the panicking connection authenticated")
				}
				synctest.Wait()
				h.srv.mu.Lock()
				left := len(h.srv.preauth) + len(h.srv.perIP) + len(h.srv.perNet) + len(h.srv.sessions) + len(h.srv.slotsIP) + len(h.srv.slotsUS)
				h.srv.mu.Unlock()
				if left != 0 {
					t.Fatalf("%d pre-auth or session slots left after the panic", left)
				}
				logs := h.logs.String()
				if !strings.Contains(logs, `level=ERROR msg="sftp connection panic"`) || !strings.Contains(logs, test.panicType) {
					t.Fatalf("panic not logged at ERROR with its type:\n%s", logs)
				}
				if !strings.Contains(logs, "(*fakePanel).Authenticate") {
					t.Fatalf("stack does not name the panicking function:\n%s", logs)
				}
				if strings.Contains(logs, testPassword) || strings.Contains(logs, "grant for") {
					t.Fatalf("panic log leaks the panic value:\n%s", logs)
				}
				armed.Store(false)
				c, err := h.connect("192.0.2.30", clientConfig(h.username(), testPassword))
				must(t, err)
				_ = c.Close()
			})
		})
	}
}

// Pre-auth caps: per IP the 9th is refused, per /24 the 65th, per node the
// oldest of the address that holds the most is closed at 256 (limits scaled
// down here); slots are released.
func TestPreAuthCaps(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, 0, withLimits(func(l *Limits) { l.PreAuthPerIP, l.PreAuthPerNet, l.PreAuthPerNode = 2, 3, 4 }))
		closedAt := func(c net.Conn) chan struct{} {
			done := make(chan struct{})
			go func() { _, _ = io.Copy(io.Discard, c); close(done) }()
			return done
		}
		// a1 must be admitted before a2 (it is "the oldest" below): wait
		// for its admission before dialing a2 (TASK-0022 review S4).
		a1 := h.ln.dial(t, "198.51.100.1")
		d1 := closedAt(a1)
		synctest.Wait()
		a2 := h.ln.dial(t, "198.51.100.1")
		d2 := closedAt(a2)
		synctest.Wait()
		a3 := h.ln.dial(t, "198.51.100.1")
		d3 := closedAt(a3)
		synctest.Wait()
		select {
		case <-d3:
		default:
			t.Fatal("third pre-auth connection from one IP not refused")
		}
		b1 := h.ln.dial(t, "198.51.100.2") // same /24: third of the network
		db1 := closedAt(b1)
		synctest.Wait()
		b2 := h.ln.dial(t, "198.51.100.3") // fourth of the /24: refused
		db2 := closedAt(b2)
		synctest.Wait()
		select {
		case <-db2:
		default:
			t.Fatal("fourth pre-auth connection from one /24 not refused")
		}
		// Node cap 4: a fifth from elsewhere closes a1, the older of
		// the only address that holds two.
		c1 := h.ln.dial(t, "203.0.113.1")
		dc1 := closedAt(c1)
		c2 := h.ln.dial(t, "203.0.113.200")
		_ = closedAt(c2)
		synctest.Wait()
		select {
		case <-d1:
		default:
			t.Fatal("the oldest connection of the largest holder was not closed at the node cap")
		}
		for _, d := range []chan struct{}{d2, db1, dc1} {
			select {
			case <-d:
				t.Fatal("a connection below the caps was closed")
			default:
			}
		}
		// Every slot is released after the 10 s handshake limit.
		synctest.Sleep(11 * time.Second)
		h.srv.mu.Lock()
		left := len(h.srv.preauth) + len(h.srv.perIP) + len(h.srv.perNet)
		h.srv.mu.Unlock()
		if left != 0 {
			t.Fatalf("%d pre-auth slots left", left)
		}
		c, err := h.connect("198.51.100.1", clientConfig(h.username(), testPassword))
		must(t, err)
		_ = c.Close()
	})
}

// Session caps per (user, server), per IP and per node, with slot release.
func TestSessionCaps(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, 0, withLimits(func(l *Limits) { l.SessionsPerUserServer, l.SessionsPerIP, l.SessionsPerNode = 2, 2, 3 }))
		for _, u := range []string{"bob", "carol", "dave"} {
			h.panel.users[u] = ids.New(ids.User)
		}
		open := func(user, ip string) (*ssh.Client, error) {
			c, err := h.connect(ip, clientConfig(user+"."+h.serverID, testPassword))
			if err != nil {
				return nil, err
			}
			if _, err := sftp.NewClient(c); err != nil {
				_ = c.Close()
				return nil, err
			}
			return c, nil
		}
		s1, err := open("alice", "192.0.2.20")
		must(t, err)
		s2, err := open("alice", "192.0.2.21")
		must(t, err)
		if c, err := open("alice", "192.0.2.22"); err == nil {
			_ = c.Close()
			t.Fatal("third session of one (user, server) admitted")
		}
		b1, err := open("bob", "192.0.2.20")
		must(t, err)
		if c, err := open("carol", "192.0.2.20"); err == nil {
			_ = c.Close()
			t.Fatal("third session of one IP admitted")
		}
		if c, err := open("dave", "192.0.2.30"); err == nil {
			_ = c.Close()
			t.Fatal("fourth session of the node admitted")
		}
		_ = s1.Close()
		synctest.Wait()
		s3, err := open("alice", "192.0.2.22")
		must(t, err)
		for _, c := range []*ssh.Client{s2, b1, s3} {
			_ = c.Close()
		}
		synctest.Wait()
		if h.sessions() != 0 || h.roots.held() != 0 || h.authz.count() != 0 {
			t.Fatalf("slots leaked: %d sessions, %d roots, %d registrations", h.sessions(), h.roots.held(), h.authz.count())
		}
		h.srv.mu.Lock()
		left := len(h.srv.slotsIP) + len(h.srv.slotsUS) + len(h.srv.preauth)
		h.srv.mu.Unlock()
		if left != 0 {
			t.Fatalf("%d slots left", left)
		}
	})
}

// Only one session channel with the sftp subsystem; shell, exec, pty-req,
// env, x11-req, agent and port forwarding are refused.
func TestChannelRequestsRefused(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, 0)
		c, err := h.connect("192.0.2.30", clientConfig(h.username(), testPassword))
		must(t, err)
		defer func() { _ = c.Close() }()
		s, err := c.NewSession()
		must(t, err)
		if err := s.RequestPty("xterm", 24, 80, ssh.TerminalModes{}); err == nil {
			t.Error("pty-req accepted")
		}
		if err := s.Setenv("A", "b"); err == nil {
			t.Error("env accepted")
		}
		for _, req := range []string{"shell", "exec", "x11-req", "auth-agent-req@openssh.com"} {
			if ok, _ := s.SendRequest(req, true, nil); ok {
				t.Errorf("%s accepted", req)
			}
		}
		if err := s.RequestSubsystem("other"); err == nil {
			t.Error("unknown subsystem accepted")
		}
		if _, _, err := c.OpenChannel("session", nil); err == nil {
			t.Error("second session channel accepted")
		}
		if _, _, err := c.OpenChannel("direct-tcpip", ssh.Marshal(struct {
			Host  string
			Port  uint32
			OHost string
			OPort uint32
		}{"127.0.0.1", 22, "127.0.0.1", 1})); err == nil {
			t.Error("direct-tcpip accepted")
		}
		if ok, _, _ := c.SendRequest("tcpip-forward", true, ssh.Marshal(struct {
			Addr string
			Port uint32
		}{"0.0.0.0", 8080})); ok {
			t.Error("tcpip-forward accepted")
		}
		var closed *ssh.OpenChannelError
		if _, _, err := c.OpenChannel("x11", nil); !errors.As(err, &closed) {
			t.Errorf("x11 channel: %v", err)
		}
	})
}
