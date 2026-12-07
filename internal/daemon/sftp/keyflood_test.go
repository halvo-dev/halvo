//go:build linux || darwin

package sftp

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"io"
	"net"
	"net/netip"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"golang.org/x/crypto/ssh"
)

// authLog records what the server's auth loop saw: one entry per request
// that x/crypto logs (every request except an accepted public-key query).
type authLog struct {
	mu      sync.Mutex
	entries []authEntry
}

type authEntry struct {
	method string
	err    error
}

func (l *authLog) add(method string, err error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.entries = append(l.entries, authEntry{method, err})
}

func (l *authLog) count(method string, match func(error) bool) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	n := 0
	for _, e := range l.entries {
		if e.method == method && match(e.err) {
			n++
		}
	}
	return n
}

func anyErr(err error) bool { return err != nil }

// authServer runs one server connection with the production auth config of
// connAuth (keyauth.go), optionally changed by mutate, on an in-memory pipe.
// It returns the client end, the connection's auth state, the auth log and
// the result of ssh.NewServerConn. The state may be read after the result
// arrived.
func authServer(h *harness, mutate func(*ssh.ServerConfig)) (net.Conn, *connAuth, *authLog, <-chan error) {
	server, client := bufPipe()
	a := &connAuth{s: h.srv, ctx: context.Background(), clientIP: netip.MustParseAddr("192.0.2.40")}
	cfg := a.config()
	log := &authLog{}
	cfg.AuthLogCallback = func(_ ssh.ConnMetadata, method string, err error) { log.add(method, err) }
	if mutate != nil {
		mutate(cfg)
	}
	done := make(chan error, 1)
	go func() {
		c, _, _, err := ssh.NewServerConn(server, cfg)
		if err == nil {
			_ = c.Close()
		}
		_ = server.Close()
		done <- err
	}()
	return client, a, log, done
}

// countingSigner counts the signed attempts a client sends with it.
type countingSigner struct {
	ssh.Signer
	mu sync.Mutex
	n  int
}

func (s *countingSigner) Sign(r io.Reader, data []byte) (*ssh.Signature, error) {
	s.mu.Lock()
	s.n++
	s.mu.Unlock()
	return s.Signer.Sign(r, data)
}

func (s *countingSigner) signed() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.n
}

func newEd25519Signer(t testing.TB) ssh.Signer {
	t.Helper()
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	must(t, err)
	s, err := ssh.NewSignerFromKey(priv)
	must(t, err)
	return s
}

// floodClient authenticates with one method after another from next until
// next returns nil; x/crypto's AuthCallback lets a method repeat, so every
// probe is a separate publickey query on the same connection.
func floodClient(user string, next func() ssh.AuthMethod) *ssh.ClientConfig {
	cfg := clientConfig(user, "")
	cfg.Auth = nil
	cfg.AuthCallback = func(*ssh.ClientAuthContext) (ssh.AuthMethod, error) {
		if m := next(); m != nil {
			return m, nil
		}
		return nil, errors.New("flood done")
	}
	return cfg
}

// SPEC-0009 D22, D42, D67, S-08, S-09: a key flood on one connection.
//
//   - Accepted queries: every allowed key gets PK_OK, none reaches the panel
//     or counts against the budget (also 10 000 direct calls of the callback
//     with changing usernames).
//   - Queries and signed attempts interleaved, production config: the panel
//     sees exactly MaxAuthAttempts signed attempts, then the connection ends.
//   - The same with x/crypto's MaxAuthTries switched off: the connection's own
//     budget alone stops the panel calls at MaxAuthAttempts, and a valid key
//     after the budget is refused; removing the budget fails this part.
//   - Refused queries: x/crypto cuts the connection at 128 requests
//     (maxAuthServerAttempts in v0.58.0) even without MaxAuthTries.
func TestAttackKeyAuthFlood(t *testing.T) {
	k := keys(t)
	const pairs = 30
	probes := make([]*probeSigner, 64)
	for i := range probes {
		probes[i] = &probeSigner{pub: newEd25519Signer(t).PublicKey()}
	}
	unknown := make([]*countingSigner, pairs)
	for i := range unknown {
		unknown[i] = &countingSigner{Signer: newEd25519Signer(t)}
	}
	cert, err := ssh.NewCertSigner(certFor(t, k.ed25519), k.ed25519)
	must(t, err)
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, 0)
		h.panel.addKey("alice", k.ed25519.PublicKey())

		// Direct: the local approval never depends on the username.
		direct := &connAuth{s: h.srv, ctx: context.Background()}
		for i := range 10_000 {
			user := []string{h.username(), "bob." + h.serverID, "x", strings.Repeat("a", i%64)}[i%4]
			if _, err := direct.publicKey(fakeMeta{user: user}, probes[i%len(probes)].pub); err != nil {
				t.Fatalf("probe %d for %q refused: %v", i, user, err)
			}
		}
		if direct.attempts != 0 || direct.granted || h.panel.calls() != 0 {
			t.Fatalf("direct probes: %d attempts, %d panel calls", direct.attempts, h.panel.calls())
		}

		// Accepted queries only, production config.
		c, a, _, done := authServer(h, nil)
		yielded := 0
		cfg := floodClient(h.username(), func() ssh.AuthMethod {
			if yielded == len(probes) {
				return nil
			}
			yielded++
			return ssh.PublicKeys(probes[yielded-1])
		})
		if _, _, _, err := ssh.NewClientConn(c, "halvo.test:2022", cfg); err == nil {
			t.Fatal("probe flood logged in")
		}
		_ = c.Close()
		if err := <-done; err == nil {
			t.Fatal("server authenticated the flood")
		}
		ok := 0
		for _, p := range probes {
			ok += p.accepted()
		}
		if yielded < 60 || ok != yielded || a.attempts != 0 || h.panel.calls() != 0 {
			t.Fatalf("accepted queries: %d sent, %d PK_OK, %d attempts, %d panel calls", yielded, ok, a.attempts, h.panel.calls())
		}

		// Interleaved queries and signed attempts with unknown keys, then
		// the valid key. run returns the auth state and log of one flood.
		run := func(mutate func(*ssh.ServerConfig)) (*connAuth, *authLog, error) {
			c, a, log, done := authServer(h, mutate)
			i := 0
			cfg := floodClient(h.username(), func() ssh.AuthMethod {
				defer func() { i++ }()
				switch {
				case i == 2*pairs:
					return ssh.PublicKeys(k.ed25519)
				case i > 2*pairs:
					return nil
				case i%2 == 0:
					return ssh.PublicKeys(&probeSigner{pub: newEd25519Signer(t).PublicKey()})
				default:
					return ssh.PublicKeys(unknown[i/2])
				}
			})
			_, _, _, err := ssh.NewClientConn(c, "halvo.test:2022", cfg)
			_ = c.Close()
			if err := <-done; err == nil {
				t.Fatal("server authenticated the flood")
			}
			return a, log, err
		}
		before := h.panel.calls()
		a, _, err = run(nil)
		if err == nil || a.granted || a.attempts != 3 || h.panel.calls()-before != 3 {
			t.Fatalf("production config: err %v, granted %v, %d attempts, %d panel calls", err, a.granted, a.attempts, h.panel.calls()-before)
		}

		for _, s := range unknown {
			s.mu.Lock()
			s.n = 0
			s.mu.Unlock()
		}
		before = h.panel.calls()
		a, log, err := run(func(cfg *ssh.ServerConfig) { cfg.MaxAuthTries = -1 })
		signed := 0
		for _, s := range unknown {
			signed += s.signed()
		}
		if err == nil || a.granted || a.attempts != pairs+1 || signed != pairs || log.count("publickey", anyErr) != pairs+1 {
			t.Fatalf("budget only: err %v, granted %v, %d attempts, %d signed, %d refused publickey requests", err, a.granted, a.attempts, signed, log.count("publickey", anyErr))
		}
		if calls := h.panel.calls() - before; calls != h.srv.lim.MaxAuthAttempts {
			t.Fatalf("budget only: %d panel calls for %d signed attempts, want %d", calls, pairs+1, h.srv.lim.MaxAuthAttempts)
		}

		// Refused queries: cut at 128 requests by x/crypto.
		signers := make([]ssh.Signer, 200)
		for i := range signers {
			signers[i] = cert
		}
		c, _, log, done = authServer(h, func(cfg *ssh.ServerConfig) { cfg.MaxAuthTries = -1 })
		if _, _, _, err := ssh.NewClientConn(c, "halvo.test:2022", keyConfig(h.username(), signers...)); err == nil {
			t.Fatal("certificate flood logged in")
		}
		_ = c.Close()
		serverErr := <-done
		if n := log.count("publickey", anyErr); n == 0 || n >= 128 || serverErr == nil || !strings.Contains(serverErr.Error(), "too many authentication attempts") {
			t.Fatalf("refused queries: %d logged, server %v", n, serverErr)
		}
		if h.panel.keyAttempts() != h.panel.calls() || h.sessions() != 0 {
			t.Fatal("password calls or sessions during a key flood")
		}
	})
}

// SPEC-0009 D67, review L1: a client that offers its RSA key only as
// "ssh-rsa" (SHA-1) sends that request despite server-sig-algs (x/crypto's
// fallback); the server refuses the algorithm itself, before any callback
// and without PK_OK or a panel call.
func TestServerRefusesSSHRSARequest(t *testing.T) {
	k := keys(t)
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, 0)
		h.panel.addKey("alice", k.rsa2048.PublicKey())
		sha1Only, err := ssh.NewSignerWithAlgorithms(k.rsa2048.(ssh.AlgorithmSigner), []string{ssh.KeyAlgoRSA})
		must(t, err)
		c, a, log, done := authServer(h, nil)
		if _, _, _, err := ssh.NewClientConn(c, "halvo.test:2022", keyConfig(h.username(), sha1Only)); err == nil {
			t.Fatal("ssh-rsa logged in")
		}
		_ = c.Close()
		if err := <-done; err == nil {
			t.Fatal("server authenticated the flood")
		}
		refused := log.count("publickey", func(err error) bool {
			return err != nil && strings.Contains(err.Error(), `algorithm "ssh-rsa" not accepted`)
		})
		if refused != 1 || a.attempts != 0 || a.granted || h.panel.calls() != 0 {
			t.Fatalf("%d ssh-rsa requests refused by the server, %d attempts, %d panel calls", refused, a.attempts, h.panel.calls())
		}
	})
}

// SPEC-0009 D42, D72, review L2: a key session ends when the user is revoked
// (an SSH-key removal bumps auth_version and writes RevokeUser), and its lease
// is not renewed afterwards.
func TestKeySessionEndsOnRevocation(t *testing.T) {
	k := keys(t)
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, 0)
		h.panel.addKey("alice", k.ed25519.PublicKey())
		kc, err := h.connect("192.0.2.41", keyConfig(h.username(), k.ed25519))
		must(t, err)
		synctest.Wait()
		if ss := onlySession(t, h); ss.authMethod != AuthPublicKey {
			t.Fatal(ss.authMethod)
		}
		h.authz.revoke(h.userID, 2)
		closedWithin(t, kc, time.Second)
		synctest.Wait()
		if h.sessions() != 0 || h.authz.count() != 0 {
			t.Fatalf("%d sessions, %d registered after the revocation", h.sessions(), h.authz.count())
		}
		synctest.Sleep(5*time.Minute + time.Second)
		h.panel.mu.Lock()
		renewals := h.panel.renewals
		// A new login after the removal is refused by the panel (the key is
		// gone) and never reaches a session.
		delete(h.panel.keys, ssh.FingerprintSHA256(k.ed25519.PublicKey()))
		h.panel.mu.Unlock()
		for _, batch := range renewals {
			if len(batch) != 0 {
				t.Fatalf("revoked key session renewed: %+v", batch)
			}
		}
		if c, err := h.connect("192.0.2.41", keyConfig(h.username(), k.ed25519)); err == nil {
			_ = c.Close()
			t.Fatal("removed key logged in")
		}
		if h.sessions() != 0 {
			t.Fatal("session after the key removal")
		}
	})
}
