//go:build linux || darwin

package sftp

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"io"
	"math/big"
	"net"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"

	"github.com/halvo/halvo/internal/shared/ids"
)

// testKeys are generated once, outside any synctest bubble.
type testKeys struct {
	ed25519, p256, p384, p521, rsa2048, rsa1024 ssh.Signer
	skEd25519, skECDSA                          ssh.Signer
	rsaKey                                      *rsa.PrivateKey
}

var keysOnce = sync.OnceValues(func() (*testKeys, error) {
	k := &testKeys{}
	_, ed, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, err
	}
	if k.ed25519, err = ssh.NewSignerFromKey(ed); err != nil {
		return nil, err
	}
	for _, c := range []struct {
		curve elliptic.Curve
		dst   *ssh.Signer
	}{{elliptic.P256(), &k.p256}, {elliptic.P384(), &k.p384}, {elliptic.P521(), &k.p521}} {
		priv, err := ecdsa.GenerateKey(c.curve, rand.Reader)
		if err != nil {
			return nil, err
		}
		if *c.dst, err = ssh.NewSignerFromKey(priv); err != nil {
			return nil, err
		}
	}
	if k.rsaKey, err = rsa.GenerateKey(rand.Reader, 2048); err != nil {
		return nil, err
	}
	if k.rsa2048, err = ssh.NewSignerFromKey(k.rsaKey); err != nil {
		return nil, err
	}
	small, err := rsa.GenerateKey(rand.Reader, 1024) //nolint:gosec // the refused size under test (SPEC-0009 D21)
	if err != nil {
		return nil, err
	}
	if k.rsa1024, err = ssh.NewSignerFromKey(small); err != nil {
		return nil, err
	}
	if k.skEd25519, err = newSKEd25519Signer("ssh:"); err != nil {
		return nil, err
	}
	if k.skECDSA, err = newSKECDSASigner("ssh:"); err != nil {
		return nil, err
	}
	return k, nil
})

func keys(t testing.TB) *testKeys {
	t.Helper()
	k, err := keysOnce()
	if err != nil {
		t.Fatal(err)
	}
	return k
}

// skSignedData is the FIDO message of openssh PROTOCOL.u2f: SHA-256 of the
// application, flags (user presence), counter, SHA-256 of the data.
func skSignedData(app string, flags byte, data []byte) ([]byte, []byte) {
	appDigest := sha256.Sum256([]byte(app))
	dataDigest := sha256.Sum256(data)
	signed := ssh.Marshal(struct {
		App     []byte `ssh:"rest"`
		Flags   byte
		Counter uint32
		Data    []byte `ssh:"rest"`
	}{appDigest[:], flags, 7, dataDigest[:]})
	rest := ssh.Marshal(struct {
		Flags   byte
		Counter uint32
	}{flags, 7})
	return signed, rest
}

// skEd25519Signer plays a FIDO authenticator for sk-ssh-ed25519@openssh.com.
type skEd25519Signer struct {
	priv   ed25519.PrivateKey
	pub    ssh.PublicKey
	app    string
	noUser bool // clears the user-presence flag
}

func newSKEd25519Signer(app string) (*skEd25519Signer, error) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, err
	}
	pk, err := ssh.ParsePublicKey(ssh.Marshal(struct {
		Name        string
		KeyBytes    []byte
		Application string
	}{ssh.KeyAlgoSKED25519, pub, app}))
	if err != nil {
		return nil, err
	}
	return &skEd25519Signer{priv: priv, pub: pk, app: app}, nil
}

func (s *skEd25519Signer) PublicKey() ssh.PublicKey { return s.pub }

func (s *skEd25519Signer) Sign(_ io.Reader, data []byte) (*ssh.Signature, error) {
	flags := byte(0x01)
	if s.noUser {
		flags = 0
	}
	signed, rest := skSignedData(s.app, flags, data)
	return &ssh.Signature{Format: ssh.KeyAlgoSKED25519, Blob: ed25519.Sign(s.priv, signed), Rest: rest}, nil
}

// skECDSASigner plays a FIDO authenticator for
// sk-ecdsa-sha2-nistp256@openssh.com.
type skECDSASigner struct {
	priv *ecdsa.PrivateKey
	pub  ssh.PublicKey
	app  string
}

func newSKECDSASigner(app string) (*skECDSASigner, error) {
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	point, err := priv.PublicKey.ECDH()
	if err != nil {
		return nil, err
	}
	pk, err := ssh.ParsePublicKey(ssh.Marshal(struct {
		Name        string
		Curve       string
		KeyBytes    []byte
		Application string
	}{ssh.KeyAlgoSKECDSA256, "nistp256", point.Bytes(), app}))
	if err != nil {
		return nil, err
	}
	return &skECDSASigner{priv: priv, pub: pk, app: app}, nil
}

func (s *skECDSASigner) PublicKey() ssh.PublicKey { return s.pub }

func (s *skECDSASigner) Sign(r io.Reader, data []byte) (*ssh.Signature, error) {
	signed, rest := skSignedData(s.app, 0x01, data)
	digest := sha256.Sum256(signed)
	rr, ss, err := ecdsa.Sign(r, s.priv, digest[:])
	if err != nil {
		return nil, err
	}
	return &ssh.Signature{Format: ssh.KeyAlgoSKECDSA256, Blob: ssh.Marshal(struct{ R, S *big.Int }{rr, ss}), Rest: rest}, nil
}

// probeSigner answers only the public-key query: Sign records that the
// server accepted the key (SSH_MSG_USERAUTH_PK_OK) and refuses to sign, so
// the client never sends a signature. As an AlgorithmSigner it offers RSA
// keys as rsa-sha2-*, so the local key check is what refuses them.
type probeSigner struct {
	pub    ssh.PublicKey
	mu     sync.Mutex
	okSeen int
}

func (p *probeSigner) PublicKey() ssh.PublicKey { return p.pub }

func (p *probeSigner) Sign(io.Reader, []byte) (*ssh.Signature, error) {
	p.mu.Lock()
	p.okSeen++
	p.mu.Unlock()
	return nil, errors.New("probe only")
}

func (p *probeSigner) SignWithAlgorithm(r io.Reader, data []byte, _ string) (*ssh.Signature, error) {
	return p.Sign(r, data)
}

func (p *probeSigner) accepted() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.okSeen
}

// sha1Signer claims rsa-sha2-256 but signs with ssh-rsa (SHA-1).
type sha1Signer struct{ ssh.AlgorithmSigner }

func (s sha1Signer) Algorithms() []string { return []string{ssh.KeyAlgoRSASHA256} }

func (s sha1Signer) SignWithAlgorithm(r io.Reader, data []byte, _ string) (*ssh.Signature, error) {
	return s.AlgorithmSigner.SignWithAlgorithm(r, data, ssh.KeyAlgoRSA)
}

func keyConfig(user string, signers ...ssh.Signer) *ssh.ClientConfig {
	cfg := clientConfig(user, "")
	cfg.Auth = []ssh.AuthMethod{ssh.PublicKeys(signers...)}
	return cfg
}

// SPEC-0009 AC-14: every D21 key type logs in through PublicKeyCallback and
// VerifiedPublicKeyCallback; the panel receives the verified key's type,
// wire blob, fingerprint, the split username, the server and the client IP;
// the session keeps auth_method and ssh_key_id.
// AC: SPEC-0009 AC-14
func TestKeyAuthEveryType(t *testing.T) {
	k := keys(t)
	rsa256, err := ssh.NewSignerWithAlgorithms(k.rsa2048.(ssh.AlgorithmSigner), []string{ssh.KeyAlgoRSASHA256})
	must(t, err)
	rsa512, err := ssh.NewSignerWithAlgorithms(k.rsa2048.(ssh.AlgorithmSigner), []string{ssh.KeyAlgoRSASHA512})
	must(t, err)
	cases := []struct {
		name    string
		signer  ssh.Signer
		keyType string
	}{
		{"ed25519", k.ed25519, ssh.KeyAlgoED25519},
		{"ecdsa-p256", k.p256, ssh.KeyAlgoECDSA256},
		{"ecdsa-p384", k.p384, ssh.KeyAlgoECDSA384},
		{"ecdsa-p521", k.p521, ssh.KeyAlgoECDSA521},
		{"rsa-sha2-256", rsa256, ssh.KeyAlgoRSA},
		{"rsa-sha2-512", rsa512, ssh.KeyAlgoRSA},
		{"sk-ed25519", k.skEd25519, ssh.KeyAlgoSKED25519},
		{"sk-ecdsa", k.skECDSA, ssh.KeyAlgoSKECDSA256},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				h := newHarness(t, 0)
				keyID := h.panel.addKey("alice", tc.signer.PublicKey())
				h.put("hello.txt", "hi")
				sc, err := h.connect("192.0.2.20", keyConfig(h.username(), tc.signer))
				must(t, err)
				c, err := sftp.NewClient(sc)
				must(t, err)
				f, err := c.Open("/hello.txt")
				must(t, err)
				b, err := io.ReadAll(f)
				must(t, err)
				if string(b) != "hi" {
					t.Fatalf("read %q", b)
				}
				_ = f.Close()
				h.panel.mu.Lock()
				creds := slices.Clone(h.panel.keyCreds)
				h.panel.mu.Unlock()
				if len(creds) != 1 {
					t.Fatalf("%d key calls", len(creds))
				}
				kc := creds[0]
				if kc.Username != "alice" || kc.ServerID != h.serverID || kc.KeyType != tc.keyType || !bytes.Equal(kc.KeyBlob, tc.signer.PublicKey().Marshal()) ||
					kc.Fingerprint != ssh.FingerprintSHA256(tc.signer.PublicKey()) || kc.ClientIP != netip.MustParseAddr("192.0.2.20") {
					t.Fatalf("key credentials %+v", kc)
				}
				ss := onlySession(t, h)
				if ss.authMethod != AuthPublicKey || ss.sshKeyID != keyID || ss.keyFingerprint != kc.Fingerprint {
					t.Fatalf("session %v %q %q", ss.authMethod, ss.sshKeyID, ss.keyFingerprint)
				}
				if logs := h.logs.String(); !strings.Contains(logs, "auth_method=public_key") || !strings.Contains(logs, "ssh_key_id="+keyID) {
					t.Fatalf("logs %s", logs)
				}
				_ = c.Close()
				_ = sc.Close()
			})
		})
	}
}

func onlySession(t testing.TB, h *harness) *session {
	t.Helper()
	h.srv.mu.Lock()
	defer h.srv.mu.Unlock()
	if len(h.srv.sessions) != 1 {
		t.Fatalf("%d sessions", len(h.srv.sessions))
	}
	for _, ss := range h.srv.sessions {
		return ss
	}
	return nil
}

// SPEC-0009 D42, D67: a pure public-key probe never calls the panel. Every
// key of an allowed type gets the same PK_OK, whatever the username (known,
// unknown or malformed), so probes reveal nothing about accounts; refused
// types get no PK_OK.
func TestKeyProbeNeverCallsPanel(t *testing.T) {
	k := keys(t)
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, 0)
		h.panel.addKey("alice", k.ed25519.PublicKey())
		for _, user := range []string{h.username(), "bob." + h.serverID, "alice", "x"} {
			for _, signer := range []ssh.Signer{k.ed25519, k.p256, k.rsa2048, k.skEd25519, k.skECDSA} {
				p := &probeSigner{pub: signer.PublicKey()}
				if c, err := h.connect("192.0.2.21", keyConfig(user, p)); err == nil {
					_ = c.Close()
					t.Fatalf("%s: probe logged in", user)
				}
				if p.accepted() != 1 {
					t.Fatalf("%s %s: PK_OK %d times", user, signer.PublicKey().Type(), p.accepted())
				}
			}
		}
		for name, pub := range map[string]ssh.PublicKey{"rsa-1024": k.rsa1024.PublicKey(), "certificate": certFor(t, k.ed25519)} {
			p := &probeSigner{pub: pub}
			if c, err := h.connect("192.0.2.21", keyConfig(h.username(), p)); err == nil {
				_ = c.Close()
				t.Fatalf("%s: logged in", name)
			}
			if p.accepted() != 0 {
				t.Fatalf("%s: PK_OK for a refused key", name)
			}
		}
		if h.panel.calls() != 0 {
			t.Fatalf("%d panel calls for probes", h.panel.calls())
		}
	})
}

func certFor(t testing.TB, s ssh.Signer) *ssh.Certificate {
	t.Helper()
	_, ca, err := ed25519.GenerateKey(rand.Reader)
	must(t, err)
	caSigner, err := ssh.NewSignerFromKey(ca)
	must(t, err)
	cert := &ssh.Certificate{Key: s.PublicKey(), CertType: ssh.UserCert, ValidPrincipals: []string{"alice"}, ValidBefore: ssh.CertTimeInfinity}
	must(t, cert.SignCert(rand.Reader, caSigner))
	return cert
}

// SPEC-0009 D21, D67: RSA below 2048 bits, certificates, oversized key blobs,
// RSA SHA-1 signatures and FIDO signatures without user presence fail
// locally, without a panel call, even when the client signs.
func TestKeyRefusedLocally(t *testing.T) {
	k := keys(t)
	oversized, err := newSKEd25519Signer("ssh:" + strings.Repeat("a", MaxKeyBlob))
	must(t, err)
	if len(oversized.PublicKey().Marshal()) <= MaxKeyBlob {
		t.Fatal("oversized key is not oversized")
	}
	cert, err := ssh.NewCertSigner(certFor(t, k.ed25519), k.ed25519)
	must(t, err)
	sha1Only, err := ssh.NewSignerWithAlgorithms(k.rsa2048.(ssh.AlgorithmSigner), []string{ssh.KeyAlgoRSA})
	must(t, err)
	untouched, err := newSKEd25519Signer("ssh:")
	must(t, err)
	untouched.noUser = true
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, 0)
		for name, s := range map[string]ssh.Signer{
			"sk without user presence":          untouched,
			"rsa-1024":                          k.rsa1024,
			"certificate":                       cert,
			"key blob > 16 KiB":                 oversized,
			"ssh-rsa only":                      sha1Only,
			"ssh-rsa signature as rsa-sha2-256": sha1Signer{k.rsa2048.(ssh.AlgorithmSigner)},
		} {
			h.panel.addKey("alice", s.PublicKey())
			if c, err := h.connect("192.0.2.22", keyConfig(h.username(), s)); err == nil {
				_ = c.Close()
				t.Errorf("%s: logged in", name)
			}
		}
		if h.panel.calls() != 0 {
			t.Fatalf("%d panel calls", h.panel.calls())
		}
	})
}

// The local approval and signature rules as functions: the D21 types, RSA
// 2048–16384 bits, 16 KiB; SHA-2 signatures for RSA only.
func TestAcceptableKeyAndSignature(t *testing.T) {
	k := keys(t)
	rsaOf := func(bits int) ssh.PublicKey {
		n := new(big.Int).Lsh(big.NewInt(1), uint(bits-1))
		n.SetBit(n, 0, 1)
		pub, err := ssh.NewPublicKey(&rsa.PublicKey{N: n, E: 65537})
		must(t, err)
		return pub
	}
	for name, c := range map[string]struct {
		key ssh.PublicKey
		ok  bool
	}{
		"ed25519": {k.ed25519.PublicKey(), true}, "p256": {k.p256.PublicKey(), true}, "p384": {k.p384.PublicKey(), true}, "p521": {k.p521.PublicKey(), true},
		"sk-ed25519": {k.skEd25519.PublicKey(), true}, "sk-ecdsa": {k.skECDSA.PublicKey(), true},
		"rsa-1024": {k.rsa1024.PublicKey(), false}, "rsa-2047": {rsaOf(2047), false}, "rsa-2048": {rsaOf(2048), true},
		"rsa-16384": {rsaOf(16384), true}, "rsa-16385": {rsaOf(16385), false},
		"certificate": {certFor(t, k.ed25519), false}, "nil": {nil, false},
	} {
		if got := acceptableKey(c.key) == nil; got != c.ok {
			t.Errorf("%s: accepted %v, want %v", name, got, c.ok)
		}
	}
	for _, c := range []struct {
		keyType, sig string
		ok           bool
	}{
		{ssh.KeyAlgoRSA, ssh.KeyAlgoRSASHA256, true}, {ssh.KeyAlgoRSA, ssh.KeyAlgoRSASHA512, true}, {ssh.KeyAlgoRSA, ssh.KeyAlgoRSA, false},
		{ssh.KeyAlgoED25519, ssh.KeyAlgoED25519, true}, {ssh.KeyAlgoED25519, ssh.KeyAlgoRSASHA256, false},
		{ssh.KeyAlgoECDSA384, ssh.KeyAlgoECDSA384, true}, {ssh.KeyAlgoECDSA384, ssh.KeyAlgoECDSA256, false},
		{ssh.KeyAlgoSKED25519, ssh.KeyAlgoSKED25519, true}, {ssh.KeyAlgoSKECDSA256, ssh.KeyAlgoSKECDSA256, true},
	} {
		if got := acceptableSignature(c.keyType, c.sig); got != c.ok {
			t.Errorf("%s/%s: %v, want %v", c.keyType, c.sig, got, c.ok)
		}
	}
	cfg := (&connAuth{s: &Server{lim: DefaultLimits(), cfg: Config{HostKey: k.ed25519}}}).config()
	if !slices.Equal(cfg.PublicKeyAuthAlgorithms, pubKeyAuthAlgorithms) || slices.Contains(cfg.PublicKeyAuthAlgorithms, ssh.KeyAlgoRSA) || cfg.PublicKeyCallback == nil || cfg.VerifiedPublicKeyCallback == nil {
		t.Fatal("ssh-rsa (SHA-1) is an accepted public-key algorithm, or a key callback is missing")
	}
}

// fakeMeta is an ssh.ConnMetadata for direct callback calls.
type fakeMeta struct{ user string }

func (m fakeMeta) User() string          { return m.user }
func (m fakeMeta) SessionID() []byte     { return nil }
func (m fakeMeta) ClientVersion() []byte { return nil }
func (m fakeMeta) ServerVersion() []byte { return []byte(serverVersion) }
func (m fakeMeta) RemoteAddr() net.Addr  { return &net.TCPAddr{IP: net.IPv4(192, 0, 2, 23)} }
func (m fakeMeta) LocalAddr() net.Addr   { return &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)} }

// SPEC-0009 D67: VerifiedPublicKeyCallback itself refuses an RSA SHA-1
// signature algorithm and a refused key type before the panel is asked
// (defense in depth behind PublicKeyAuthAlgorithms).
func TestVerifiedKeyChecksSignatureAlgorithm(t *testing.T) {
	k := keys(t)
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, 0)
		h.panel.addKey("alice", k.rsa2048.PublicKey())
		h.panel.addKey("alice", k.rsa1024.PublicKey())
		meta := fakeMeta{user: h.username()}
		for _, c := range []struct {
			key ssh.PublicKey
			sig string
		}{{k.rsa2048.PublicKey(), ssh.KeyAlgoRSA}, {k.rsa1024.PublicKey(), ssh.KeyAlgoRSASHA256}, {k.ed25519.PublicKey(), ssh.KeyAlgoRSASHA256}} {
			a := &connAuth{s: h.srv, ctx: context.Background()}
			if _, err := a.verifiedKey(meta, c.key, &ssh.Permissions{}, c.sig); err == nil || a.granted {
				t.Fatalf("%s with %s accepted", c.key.Type(), c.sig)
			}
		}
		a := &connAuth{s: h.srv, ctx: context.Background()}
		if _, err := a.verifiedKey(fakeMeta{user: "alice"}, k.rsa2048.PublicKey(), &ssh.Permissions{}, ssh.KeyAlgoRSASHA512); err == nil {
			t.Fatal("malformed username accepted")
		}
		if h.panel.calls() != 0 {
			t.Fatalf("%d panel calls", h.panel.calls())
		}
		if _, err := a.verifiedKey(meta, k.rsa2048.PublicKey(), &ssh.Permissions{}, ssh.KeyAlgoRSASHA512); err != nil || !a.granted || a.grant.AuthMethod != AuthPublicKey {
			t.Fatal("valid RSA SHA-512 attempt refused", err)
		}
	})
}

// SPEC-0009 D22, T-A03: a key the panel does not match to the user (unknown,
// or another user's) fails like a wrong password after one panel call; the
// log names the method and fingerprint, never the key blob.
func TestKeyAuthForeignKeyFails(t *testing.T) {
	k := keys(t)
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, 0)
		h.panel.users["bob"] = ids.New(ids.User)
		h.panel.addKey("bob", k.p256.PublicKey())
		for _, s := range []ssh.Signer{k.ed25519, k.p256} {
			if c, err := h.connect("192.0.2.24", keyConfig(h.username(), s)); err == nil {
				_ = c.Close()
				t.Fatalf("%s: foreign key logged in", s.PublicKey().Type())
			}
		}
		if h.panel.keyAttempts() != 2 || h.sessions() != 0 {
			t.Fatalf("%d key calls, %d sessions", h.panel.keyAttempts(), h.sessions())
		}
		logs := h.logs.String()
		if !strings.Contains(logs, "auth_method=public_key") || !strings.Contains(logs, "key_fingerprint="+ssh.FingerprintSHA256(k.p256.PublicKey())) {
			t.Fatalf("logs %s", logs)
		}
		for _, s := range []ssh.Signer{k.ed25519, k.p256} {
			if strings.Contains(logs, base64.StdEncoding.EncodeToString(s.PublicKey().Marshal())[:32]) {
				t.Fatal("key blob logged")
			}
		}
	})
}

// A grant must match the verified key and the attempt: PUBLIC_KEY, a valid
// sshk_ ID, the presented fingerprint and the named server; a password grant
// carries no key fields.
func TestGrantMustMatchCredential(t *testing.T) {
	k := keys(t)
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, 0)
		h.panel.addKey("alice", k.ed25519.PublicKey())
		for name, mutate := range map[string]func(*Grant){
			"password method":   func(g *Grant) { g.AuthMethod = AuthPassword },
			"no method":         func(g *Grant) { g.AuthMethod = 0 },
			"invalid key ID":    func(g *Grant) { g.SSHKeyID = "key_" + strings.Repeat("0", 26) },
			"empty key ID":      func(g *Grant) { g.SSHKeyID = "" },
			"other fingerprint": func(g *Grant) { g.KeyFingerprint = ssh.FingerprintSHA256(k.p256.PublicKey()) },
			"other server":      func(g *Grant) { g.ServerID = ids.New(ids.Server) },
		} {
			h.panel.mu.Lock()
			h.panel.keyGrant = mutate
			h.panel.mu.Unlock()
			if c, err := h.connect("192.0.2.25", keyConfig(h.username(), k.ed25519)); err == nil {
				_ = c.Close()
				t.Errorf("%s: logged in", name)
			}
		}
		for name, mutate := range map[string]func(*Grant){
			"public key method": func(g *Grant) { g.AuthMethod = AuthPublicKey },
			"key ID":            func(g *Grant) { g.SSHKeyID = ids.New(ids.SSHKey) },
			"fingerprint":       func(g *Grant) { g.KeyFingerprint = ssh.FingerprintSHA256(k.ed25519.PublicKey()) },
		} {
			h.panel.mu.Lock()
			h.panel.pwGrant = mutate
			h.panel.mu.Unlock()
			if c, err := h.connect("192.0.2.25", clientConfig(h.username(), testPassword)); err == nil {
				_ = c.Close()
				t.Errorf("password grant with %s: logged in", name)
			}
		}
		if h.sessions() != 0 || !strings.Contains(h.logs.String(), "reason=invalid_grant") {
			t.Fatal(h.sessions(), h.logs.String())
		}
	})
}

// SPEC-0009 D23: for an account in key-only mode the panel refuses the
// password; the key still logs in. The daemon offers both methods, because it
// does not know the account's mode (a key-only node: access_test.go).
func TestKeyOnlyMode(t *testing.T) {
	k := keys(t)
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, 0)
		h.panel.keyOnly = map[string]bool{"alice": true}
		h.panel.addKey("alice", k.ed25519.PublicKey())
		if c, err := h.connect("192.0.2.26", clientConfig(h.username(), testPassword)); err == nil {
			_ = c.Close()
			t.Fatal("password logged in in key-only mode")
		}
		c, err := h.connect("192.0.2.26", keyConfig(h.username(), k.ed25519))
		must(t, err)
		_ = c.Close()
		if h.panel.calls() != 2 || h.panel.keyAttempts() != 1 {
			t.Fatal(h.panel.calls(), h.panel.keyAttempts())
		}
	})
}

// SPEC-0009 D22, S-08, S-09: password and verified-key attempts share the
// budget of MaxAuthAttempts panel calls per connection; the pre-auth limits
// per IP are unchanged and cover key logins.
func TestSharedAttemptBudget(t *testing.T) {
	k := keys(t)
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, 0)
		h.panel.addKey("alice", k.ed25519.PublicKey())
		cfg := clientConfig(h.username(), "")
		cfg.Auth = []ssh.AuthMethod{
			ssh.RetryableAuthMethod(ssh.Password("wrong"), 2),
			ssh.PublicKeys(k.p256, k.ed25519),
		}
		if c, err := h.connect("192.0.2.27", cfg); err == nil {
			_ = c.Close()
			t.Fatal("logged in after the attempt budget")
		}
		if h.panel.calls() != 3 || h.panel.keyAttempts() != 1 {
			t.Fatalf("%d panel calls, %d key calls", h.panel.calls(), h.panel.keyAttempts())
		}
		// Three unknown keys exhaust the budget for a fourth, valid key.
		cfg = keyConfig(h.username(), k.p256, k.p384, k.p521, k.ed25519)
		if c, err := h.connect("192.0.2.27", cfg); err == nil {
			_ = c.Close()
			t.Fatal("fourth key attempt logged in")
		}
		if h.panel.keyAttempts() != 4 {
			t.Fatalf("%d key calls", h.panel.keyAttempts())
		}
	})
}

// The connection's own budget: MaxAuthAttempts panel calls, password and
// verified key together; later attempts fail without a panel call, also a
// valid one (x/crypto's MaxAuthTries is a second, independent bound).
func TestConnAuthAttemptBudget(t *testing.T) {
	k := keys(t)
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, 0)
		h.panel.addKey("alice", k.ed25519.PublicKey())
		meta := fakeMeta{user: h.username()}
		a := &connAuth{s: h.srv, ctx: context.Background()}
		_, _ = a.password(meta, []byte("wrong"))
		_, _ = a.verifiedKey(meta, k.p256.PublicKey(), &ssh.Permissions{}, ssh.KeyAlgoECDSA256)
		_, _ = a.password(meta, []byte("wrong"))
		if h.panel.calls() != 3 {
			t.Fatal(h.panel.calls())
		}
		if _, err := a.verifiedKey(meta, k.ed25519.PublicKey(), &ssh.Permissions{}, ssh.KeyAlgoED25519); err == nil || a.granted || h.panel.calls() != 3 {
			t.Fatal("fourth attempt reached the panel or logged in", err)
		}
		if _, err := a.password(meta, []byte(testPassword)); err == nil || a.granted || h.panel.calls() != 3 {
			t.Fatal("fifth attempt reached the panel or logged in", err)
		}
	})
}

// SPEC-0009 AC-14, D42: a key session sends auth_method, ssh_key_id and
// key_fingerprint in every renewal; a password session sends PASSWORD and no
// key fields; an invalid renewal (key removed) ends the key session.
// AC: SPEC-0009 AC-14
func TestKeyLeaseRenewal(t *testing.T) {
	k := keys(t)
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, 0, withLimits(func(l *Limits) { l.IdleTimeout = time.Hour }))
		keyID := h.panel.addKey("alice", k.ed25519.PublicKey())
		fp := ssh.FingerprintSHA256(k.ed25519.PublicKey())
		kc, err := h.connect("192.0.2.29", keyConfig(h.username(), k.ed25519))
		must(t, err)
		_, _ = h.open("192.0.2.30")
		for range 2 {
			synctest.Sleep(5*time.Minute + time.Second)
		}
		h.panel.mu.Lock()
		batches := slices.Clone(h.panel.renewals)
		h.panel.mu.Unlock()
		if len(batches) != 2 {
			t.Fatalf("%d renewal batches", len(batches))
		}
		for _, batch := range batches {
			if len(batch) != 2 {
				t.Fatalf("batch %v", batch)
			}
			var key, pw int
			for _, l := range batch {
				switch {
				case l.AuthMethod == AuthPublicKey && l.SSHKeyID == keyID && l.KeyFingerprint == fp:
					key++
				case l.AuthMethod == AuthPassword && l.SSHKeyID == "" && l.KeyFingerprint == "":
					pw++
				default:
					t.Fatalf("lease %+v", l)
				}
			}
			if key != 1 || pw != 1 {
				t.Fatalf("batch %+v", batch)
			}
		}
		// The key is removed: the panel answers invalid for key leases.
		h.panel.mu.Lock()
		h.panel.renew = func(l Lease) Renewal {
			if l.AuthMethod == AuthPublicKey {
				return Renewal{SessionID: l.SessionID}
			}
			return Renewal{SessionID: l.SessionID, Valid: true, Perms: h.panel.perms, LeaseExpiresAt: time.Now().Add(10 * time.Minute)}
		}
		h.panel.mu.Unlock()
		synctest.Sleep(5 * time.Minute)
		closedWithin(t, kc, time.Second)
		synctest.Wait()
		if h.sessions() != 1 {
			t.Fatalf("%d sessions after the key lease ended", h.sessions())
		}
	})
}
