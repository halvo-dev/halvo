//go:build linux || darwin

package sftp

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"slices"
	"strings"
	"testing"
	"testing/synctest"

	"github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"

	"github.com/halvo/halvo/internal/shared/ids"
)

// login opens an SFTP session and keeps it open.
func (h *harness) login(ip string, cfg *ssh.ClientConfig) (*ssh.Client, error) {
	c, err := h.connect(ip, cfg)
	if err != nil {
		return nil, err
	}
	if _, err := sftp.NewClient(c); err != nil {
		_ = c.Close()
		return nil, err
	}
	return c, nil
}

// admitted counts how many of n sessions the user can open at once.
func (h *harness) admitted(user string, n int, ip func(i int) string) int {
	h.t.Helper()
	var open []*ssh.Client
	for i := range n {
		if c, err := h.login(ip(i), clientConfig(user+"."+h.serverID, testPassword)); err == nil {
			open = append(open, c)
		}
	}
	for _, c := range open {
		_ = c.Close()
	}
	synctest.Wait()
	return len(open)
}

// TestAccessSessionsPerUser: the limit of the settings holds per user and
// server, at its lowest and its highest value; other users are not affected,
// 0 restores the default and a value out of range is capped.
// Task: TASK-0574 AC-01
func TestAccessSessionsPerUser(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, 0)
		h.panel.users["bob"] = ids.New(ids.User)
		one := func(int) string { return "192.0.2.20" }
		spread := func(i int) string { return fmt.Sprintf("192.0.%d.%d", 2+i/200, 1+i%200) }
		for _, tt := range []struct {
			set, try, want int
			ip             func(int) string
		}{
			{0, 6, 4, spread},
			{1, 3, 1, spread},
			{6, 8, 6, one},
			{128, 130, 128, one}, // also above the 32 of one address
			{1000, 130, 128, spread},
			{-1, 6, 4, spread},
		} {
			h.srv.SetAccess(Access{SessionsPerUserServer: tt.set})
			if got := h.admitted("alice", tt.try, tt.ip); got != tt.want {
				t.Fatalf("setting %d: %d sessions, want %d", tt.set, got, tt.want)
			}
		}
		// Per user, not per node (S-09).
		h.srv.SetAccess(Access{SessionsPerUserServer: 1})
		a, err := h.login("192.0.2.20", clientConfig(h.username(), testPassword))
		must(t, err)
		if _, err := h.login("192.0.2.20", clientConfig(h.username(), testPassword)); err == nil {
			t.Fatal("second session of alice admitted")
		}
		b, err := h.login("192.0.2.20", clientConfig("bob."+h.serverID, testPassword))
		must(t, err)
		_, _ = a.Close(), b.Close()
	})
}

// TestAccessLowerLimitKeepsSessions: a lower limit applies to new sessions
// and ends no open one.
// Task: TASK-0574 AC-01
func TestAccessLowerLimitKeepsSessions(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, 0)
		for range 3 {
			_, err := h.login("192.0.2.20", clientConfig(h.username(), testPassword))
			must(t, err)
		}
		h.srv.SetAccess(Access{SessionsPerUserServer: 1, KeyOnly: true})
		synctest.Wait()
		if h.sessions() != 3 {
			t.Fatalf("%d sessions left", h.sessions())
		}
	})
}

// TestAccessPreAuthPerIP: the limit of the settings holds per address (IPv6:
// per /64), at its lowest and its highest value; another address keeps its
// own share.
// Task: TASK-0574 AC-01
func TestAccessPreAuthPerIP(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, 0)
		var open []net.Conn
		// waiting opens n connections that never authenticate and returns
		// how many of them the server kept.
		waiting := func(n int, ip func(i int) string) int {
			kept := 0
			var closed []chan struct{}
			for i := range n {
				c := h.ln.dial(t, ip(i))
				open = append(open, c)
				done := make(chan struct{})
				closed = append(closed, done)
				go func() { _, _ = io.Copy(io.Discard, c); close(done) }()
				synctest.Wait()
			}
			for _, d := range closed {
				select {
				case <-d:
				default:
					kept++
				}
			}
			return kept
		}
		release := func() {
			for _, c := range open {
				_ = c.Close()
			}
			open = nil
			synctest.Wait()
		}
		one := func(int) string { return "198.51.100.1" }
		v6 := func(i int) string { return fmt.Sprintf("2001:db8::%x", i+1) } // one /64
		for _, tt := range []struct {
			set, try, want int
			ip             func(int) string
		}{
			{0, 10, 8, one},
			{1, 3, 1, one},
			{1, 3, 1, v6},
			{12, 14, 12, v6},
			{256, 258, 256, one}, // also above the 64 of one network
			{100_000, 258, 256, one},
		} {
			h.srv.SetAccess(Access{PreAuthPerIP: tt.set})
			if got := waiting(tt.try, tt.ip); got != tt.want {
				t.Fatalf("setting %d: %d connections, want %d", tt.set, got, tt.want)
			}
			if got := waiting(1, func(int) string { return "203.0.113.9" }); got != 1 {
				t.Fatalf("setting %d: another address is locked out", tt.set)
			}
			release()
		}
		// The limit of the node hides the cap above; the value itself has it.
		if got := h.srv.access.PreAuthPerIP; got != maxPreAuthPerIP {
			t.Fatalf("limit %d", got)
		}
	})
}

// TestAttackPreAuthOneAddressEvictsItself: with a raised limit one address can
// fill the node, but the connections others are logging in with stay: every
// newcomer costs the address that holds the most, for IPv6 the /64, one. The
// oldest of all is closed only when nobody holds more than one.
// Task: TASK-0574 AC-01 (S-08, S-09)
func TestAttackPreAuthOneAddressEvictsItself(t *testing.T) {
	for name, attacker := range map[string]func(i int) string{
		"IPv4": func(int) string { return "203.0.113.5" },
		"IPv6": func(i int) string { return fmt.Sprintf("2001:db8::%x", i+1) },
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				h := newHarness(t, 0, withLimits(func(l *Limits) { l.PreAuthPerNode = 16 }))
				h.srv.SetAccess(Access{PreAuthPerIP: 256})
				held := func(ip string) int {
					key, _ := ipKeys(netip.MustParseAddr(ip))
					h.srv.mu.Lock()
					defer h.srv.mu.Unlock()
					return h.srv.perIP[key]
				}
				dial := func(ip string) {
					h.ln.dial(t, ip)
					synctest.Wait()
				}
				victims := []string{"203.0.113.4", "198.51.100.7", "2001:db8:0:1::1"} // two next to the attacker
				for _, ip := range victims {
					dial(ip) // the oldest connections of the node
				}
				for i := range 40 {
					dial(attacker(i))
				}
				if n := held(attacker(0)); n != 13 {
					t.Fatalf("the address holds %d of 16", n)
				}
				for i := range 13 {
					ip := fmt.Sprintf("192.0.2.%d", i+1)
					dial(ip)
					victims = append(victims, ip)
					if i < 12 && held(attacker(0)) != 12-i {
						t.Fatalf("newcomer %d: the address still holds %d", i, held(attacker(0)))
					}
				}
				// 16 addresses hold one each: the oldest one had to go.
				for i, ip := range victims {
					if want := min(i, 1); held(ip) != want {
						t.Fatalf("%s holds %d, want %d", ip, held(ip), want)
					}
				}
				if held(attacker(0)) != 1 {
					t.Fatal("the attacker's last connection is newer than the first victim")
				}
			})
		})
	}
}

// TestAttackKeyOnlyPassword: on a key-only node no password attempt, right
// or wrong, reaches the panel, whatever the account; the method is not
// offered; keys keep working; switching it off restores passwords.
// Task: TASK-0574 AC-03
func TestAttackKeyOnlyPassword(t *testing.T) {
	k := keys(t)
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, 0)
		h.panel.users["bob"] = ids.New(ids.User)
		h.panel.addKey("alice", k.ed25519.PublicKey())
		h.srv.SetAccess(Access{KeyOnly: true})
		asked := false
		for _, user := range []string{"alice", "bob", "nobody"} {
			for _, pw := range []string{testPassword, "wrong"} {
				cfg := clientConfig(user+"."+h.serverID, pw)
				cfg.Auth = []ssh.AuthMethod{ssh.PasswordCallback(func() (string, error) { asked = true; return pw, nil })}
				if c, err := h.connect("192.0.2.40", cfg); err == nil {
					_ = c.Close()
					t.Fatalf("%s logged in with a password", user)
				}
			}
		}
		if asked {
			t.Fatal("the password method was offered")
		}
		if n := h.panel.calls(); n != 0 {
			t.Fatalf("%d attempts reached the panel", n)
		}
		// The callback itself refuses too: the client below began its
		// handshake before the switch.
		a := &connAuth{s: h.srv, ctx: context.Background()}
		if _, err := a.password(fakeMeta{user: h.username()}, []byte(testPassword)); !errors.Is(err, ErrAuthFailed) || a.granted || h.panel.calls() != 0 {
			t.Fatal("password callback:", err, a.granted, h.panel.calls())
		}
		if log := h.logs.String(); !strings.Contains(log, "reason=key_only") || strings.Contains(log, testPassword) {
			t.Fatal(log)
		}
		c, err := h.login("192.0.2.40", keyConfig(h.username(), k.ed25519))
		must(t, err)
		_ = c.Close()
		h.srv.SetAccess(Access{})
		c, err = h.login("192.0.2.40", clientConfig(h.username(), testPassword))
		must(t, err)
		_ = c.Close()
	})
}

// TestAttackKeyOnlyDuringLogin: a password login becomes no session when
// key-only is switched on after its check: while the panel is asked, or after
// the panel accepted it and before its admission.
// Task: TASK-0574 AC-03
func TestAttackKeyOnlyDuringLogin(t *testing.T) {
	k := keys(t)
	for name, arm := range map[string]func(h *harness, on func()){
		"while the panel is asked": func(h *harness, on func()) { h.panel.pwGrant = func(*Grant) { on() } },
		"before the admission":     func(h *harness, on func()) { h.srv.afterRegister = func(SessionInfo) { on() } },
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				h := newHarness(t, 0)
				h.panel.addKey("alice", k.ed25519.PublicKey())
				arm(h, func() { h.srv.SetAccess(Access{KeyOnly: true}) })
				if c, err := h.login("192.0.2.41", clientConfig(h.username(), testPassword)); err == nil {
					_ = c.Close()
					t.Fatal("password session admitted after the switch")
				}
				synctest.Wait()
				if h.sessions() != 0 || h.authz.count() != 0 {
					t.Fatal("session or registration left")
				}
				if n := h.panel.calls(); n != 1 {
					t.Fatalf("the panel was asked %d times", n)
				}
				if _, err := h.login("192.0.2.41", clientConfig(h.username(), testPassword)); err == nil || h.panel.calls() != 1 {
					t.Fatal("a later attempt:", err, h.panel.calls())
				}
				c, err := h.login("192.0.2.41", keyConfig(h.username(), k.ed25519))
				must(t, err)
				_ = c.Close()
			})
		})
	}
}

// TestKeyOnlyOffersKeys: the server names public keys as its only method.
// Task: TASK-0574 AC-03
func TestKeyOnlyOffersKeys(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, 0)
		for keyOnly, want := range map[bool][]string{false: {"password", "publickey"}, true: {"publickey"}} {
			h.srv.SetAccess(Access{KeyOnly: keyOnly})
			cfg := (&connAuth{s: h.srv, ctx: context.Background()}).config()
			var got []string
			if cfg.PasswordCallback != nil {
				got = append(got, "password")
			}
			if cfg.PublicKeyCallback != nil {
				got = append(got, "publickey")
			}
			if !slices.Equal(got, want) || cfg.KeyboardInteractiveCallback != nil || cfg.NoClientAuth {
				t.Fatalf("key-only %v: %v", keyOnly, got)
			}
		}
	})
}
