package tlsacme_test

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"errors"
	"log/slog"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/acme"

	"github.com/halvo/halvo/internal/panel/tlsacme"
)

func newTestManager(t *testing.T) (*tlsacme.Manager, string) {
	t.Helper()
	dir := t.TempDir()
	m, err := tlsacme.New(tlsacme.Config{CacheDir: filepath.Join(dir, "acme"), SelfSignedDir: filepath.Join(dir, "tls"),
		DirectoryURL: "https://acme.invalid/dir", Hosts: []string{"203.0.113.7", "panel.local"}})
	if err != nil {
		t.Fatal(err)
	}
	return m, dir
}

// SPEC-0012 D21, T-I04: without a domain the panel serves a self-signed
// ECDSA P-256 certificate valid 10 years, kept in a 0700 directory with a
// 0600 key; a restart loads the same certificate, and `halvo setup code`
// reads the same fingerprint.
func TestSelfSignedFallback(t *testing.T) {
	m, dir := newTestManager(t)
	cert, err := m.GetCertificate(&tls.ClientHelloInfo{ServerName: "203.0.113.7"})
	if err != nil {
		t.Fatal(err)
	}
	leaf, err := x509.ParseCertificate(cert.Certificate[0])
	if err != nil {
		t.Fatal(err)
	}
	key, ok := leaf.PublicKey.(*ecdsa.PublicKey)
	if !ok || key.Curve != elliptic.P256() {
		t.Fatalf("key %T", leaf.PublicKey)
	}
	if d := leaf.NotAfter.Sub(leaf.NotBefore); d < tlsacme.SelfSignedValidity {
		t.Fatalf("validity %v", d)
	}
	if leaf.VerifyHostname("203.0.113.7") != nil || leaf.VerifyHostname("panel.local") != nil {
		t.Fatalf("names %v %v", leaf.DNSNames, leaf.IPAddresses)
	}
	for path, mode := range map[string]os.FileMode{"tls": 0o700, "acme": 0o700, "tls/self-signed.key": 0o600} {
		st, err := os.Stat(filepath.Join(dir, path))
		if err != nil || st.Mode().Perm() != mode {
			t.Fatalf("%s: %v %v", path, st.Mode(), err)
		}
	}
	again, err := tlsacme.New(tlsacme.Config{CacheDir: filepath.Join(dir, "acme"), SelfSignedDir: filepath.Join(dir, "tls")})
	if err != nil || again.Fingerprint() != m.Fingerprint() {
		t.Fatalf("restart changed the certificate: %v", err)
	}
	fp, ok, err := tlsacme.SelfSignedFingerprint(filepath.Join(dir, "tls"))
	if err != nil || !ok || fp != m.Fingerprint() || len(fp) != 95 {
		t.Fatalf("fingerprint %q %v %v", fp, ok, err)
	}
}

// SPEC-0012 D38(12): a handshake never starts an order; TLS-ALPN-01
// answers only a pending challenge; a startup domain without a cached
// certificate serves the self-signed one and is due for an order.
func TestHostPolicyNeverOrdersFromAHandshake(t *testing.T) {
	m, _ := newTestManager(t)
	m.SetDomain("Panel.Example.com")
	if m.Domain() != "panel.example.com" || !m.RenewDue() {
		t.Fatalf("domain %q, renew due %v", m.Domain(), m.RenewDue())
	}
	for _, name := range []string{"panel.example.com", "evil.example.com"} {
		if _, err := m.GetCertificate(&tls.ClientHelloInfo{ServerName: name, SupportedProtos: []string{acme.ALPNProto}}); !errors.Is(err, tlsacme.ErrNoCertificate) {
			t.Fatalf("%s challenge handshake without a pending challenge: %v", name, err)
		}
		cert, err := m.GetCertificate(&tls.ClientHelloInfo{ServerName: name})
		if err != nil || tlsacme.Fingerprint(cert.Certificate[0]) != m.Fingerprint() {
			t.Fatalf("%s: not the self-signed certificate: %v", name, err)
		}
	}
	// An Obtain for an unreachable CA fails and keeps the domain.
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := m.Obtain(ctx, "other.example.com"); err == nil {
		t.Fatal("obtain without a CA succeeded")
	}
	if m.Domain() != "panel.example.com" {
		t.Fatalf("domain after a failed order: %q", m.Domain())
	}
}

// SPEC-0012 D21: the plain listener answers only HTTP-01 challenges and
// redirects everything else to HTTPS.
func TestHTTPHandlerRedirects(t *testing.T) {
	m, _ := newTestManager(t)
	h := m.HTTPHandler(nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "http://panel.example.com/setup?x=1", nil))
	if rec.Code != http.StatusMovedPermanently || rec.Header().Get("Location") != "https://panel.example.com/setup?x=1" {
		t.Fatalf("redirect: %d %v", rec.Code, rec.Header())
	}
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "http://panel.example.com/.well-known/acme-challenge/unknown", nil))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("unknown challenge: %d", rec.Code)
	}
}

// SPEC-0012 D21, review F4: a half-written, empty or truncated self-signed
// pair never blocks the start; the broken files are moved aside and a new
// pair is created.
func TestSelfSignedRecoversFromAHalfPair(t *testing.T) {
	for name, damage := range map[string]func(dir string) error{
		"only the key":   func(dir string) error { return os.Remove(filepath.Join(dir, "self-signed.crt")) },
		"only the cert":  func(dir string) error { return os.Remove(filepath.Join(dir, "self-signed.key")) },
		"empty key":      func(dir string) error { return os.WriteFile(filepath.Join(dir, "self-signed.key"), nil, 0o600) },
		"truncated cert": func(dir string) error { return os.Truncate(filepath.Join(dir, "self-signed.crt"), 40) },
		"swapped content": func(dir string) error {
			return os.WriteFile(filepath.Join(dir, "self-signed.crt"), []byte("not pem"), 0o600)
		},
	} {
		t.Run(name, func(t *testing.T) {
			m, base := newTestManager(t)
			dir := filepath.Join(base, "tls")
			if err := damage(dir); err != nil {
				t.Fatal(err)
			}
			again, err := tlsacme.New(tlsacme.Config{CacheDir: filepath.Join(base, "acme"), SelfSignedDir: dir})
			if err != nil {
				t.Fatalf("start after %s: %v", name, err)
			}
			if again.Fingerprint() == m.Fingerprint() {
				t.Fatal("the broken pair was kept")
			}
			// The new pair loads again on the next start.
			third, err := tlsacme.New(tlsacme.Config{CacheDir: filepath.Join(base, "acme"), SelfSignedDir: dir})
			if err != nil || third.Fingerprint() != again.Fingerprint() {
				t.Fatalf("restart after the repair: %v", err)
			}
			moved, _ := filepath.Glob(filepath.Join(dir, "*.broken-*"))
			if len(moved) == 0 {
				t.Fatal("the broken files were not moved aside")
			}
			if tmp, _ := filepath.Glob(filepath.Join(dir, "*.tmp")); len(tmp) != 0 {
				t.Fatalf("temporary files left: %v", tmp)
			}
		})
	}
}

// Review F2: a second order waits for the first only as long as its own
// context allows.
func TestObtainWaitHonorsTheContext(t *testing.T) {
	block := make(chan struct{})
	ca := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-block:
		case <-r.Context().Done():
		}
	}))
	t.Cleanup(func() { close(block); ca.Close() })
	dir := t.TempDir()
	m, err := tlsacme.New(tlsacme.Config{CacheDir: filepath.Join(dir, "acme"), SelfSignedDir: filepath.Join(dir, "tls"), DirectoryURL: ca.URL + "/dir"})
	if err != nil {
		t.Fatal(err)
	}
	first, cancelFirst := context.WithCancel(context.Background())
	defer cancelFirst()
	firstDone := make(chan error, 1)
	go func() { firstDone <- m.Obtain(first, "one.example.com") }()
	// Whichever order holds the slot is stuck in the CA; the other one gives
	// up when its short context ends instead of waiting for the first.
	second, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	start := time.Now()
	err = m.Obtain(second, "two.example.com")
	if err == nil || time.Since(start) > 5*time.Second {
		t.Fatalf("second order: %v after %v", err, time.Since(start))
	}
	cancelFirst()
	if err := <-firstDone; err == nil {
		t.Fatal("the canceled first order succeeded")
	}
}

// Review N3: the redirect keeps a non-standard HTTPS port.
func TestHTTPHandlerRedirectKeepsThePort(t *testing.T) {
	dir := t.TempDir()
	m, err := tlsacme.New(tlsacme.Config{CacheDir: filepath.Join(dir, "acme"), SelfSignedDir: filepath.Join(dir, "tls"), HTTPSPort: "8443"})
	if err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	m.HTTPHandler(nil).ServeHTTP(rec, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "http://panel.example.com:8080/x", nil))
	if rec.Header().Get("Location") != "https://panel.example.com:8443/x" {
		t.Fatalf("redirect %v", rec.Header())
	}
}

// verifySelfSigned checks the main self-signed certificate in dir for host
// with itself as the only root, as halvod does after node.sh pinned it.
func verifySelfSigned(t *testing.T, dir, host string) error {
	t.Helper()
	return verifyFile(t, filepath.Join(dir, "self-signed.crt"), host)
}

// SPEC-0012 D21, D22 (TASK-0119 fresh-VM finding): the self-signed
// certificate is valid for the host of HALVO_PUBLIC_URL, an IP SAN for an
// address and a DNS SAN for a name, so a node that trusts exactly this
// certificate verifies the panel's public host; localhost stays.
func TestSelfSignedVerifiesForThePublicHost(t *testing.T) {
	for _, host := range []string{"10.0.2.15", "panel.example.net", "2001:db8::7"} {
		t.Run(host, func(t *testing.T) {
			dir := t.TempDir()
			tlsDir := filepath.Join(dir, "tls")
			if _, err := tlsacme.New(tlsacme.Config{CacheDir: filepath.Join(dir, "acme"), SelfSignedDir: tlsDir, Hosts: []string{host}}); err != nil {
				t.Fatal(err)
			}
			for _, name := range []string{host, "localhost"} {
				if err := verifySelfSigned(t, tlsDir, name); err != nil {
					t.Fatalf("%s: %v", name, err)
				}
			}
			if err := verifySelfSigned(t, tlsDir, "10.0.2.16"); err == nil {
				t.Fatal("valid for an unrelated address")
			}
		})
	}
}

// TASK-0119 fresh-VM finding, TASK-0323: a self-signed certificate of an
// earlier start that lacks the public host is kept. A missing DNS name gets
// an additional certificate, created once and logged at WARN with both
// fingerprints. A missing IP address gets none (an address always gets the
// main certificate, review B2), only a warning.
func TestSelfSignedAddsACertificateForAMissingHost(t *testing.T) {
	dir := t.TempDir()
	acmeDir, tlsDir := filepath.Join(dir, "acme"), filepath.Join(dir, "tls")
	old, err := tlsacme.New(tlsacme.Config{CacheDir: acmeDir, SelfSignedDir: tlsDir})
	if err != nil {
		t.Fatal(err)
	}
	var logs bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&logs, nil))
	cfg := tlsacme.Config{CacheDir: acmeDir, SelfSignedDir: tlsDir, Hosts: []string{"panel.example.net"}, Logger: logger}
	m, err := tlsacme.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if m.Fingerprint() != old.Fingerprint() {
		t.Fatal("the main certificate was replaced")
	}
	extra := m.SelfSignedFingerprintFor("panel.example.net")
	if extra == old.Fingerprint() || extra == "" {
		t.Fatalf("no additional certificate for the name: %q", extra)
	}
	if err := verifyFile(t, filepath.Join(tlsDir, "self-signed-2.crt"), "panel.example.net"); err != nil {
		t.Fatal(err)
	}
	if got := served(t, m, &tls.ClientHelloInfo{ServerName: "panel.example.net"}); got != extra {
		t.Fatalf("the name got %s, want the additional %s", got, extra)
	}
	for _, name := range []string{"", "localhost", "unknown.example.net"} {
		if got := served(t, m, &tls.ClientHelloInfo{ServerName: name}); got != old.Fingerprint() {
			t.Fatalf("%q got %s", name, got)
		}
	}
	var rec struct {
		Level   string   `json:"level"`
		Kept    string   `json:"kept_sha256"`
		New     string   `json:"additional_sha256"`
		Missing []string `json:"missing_hosts"`
	}
	if err := json.Unmarshal(bytes.TrimSpace(logs.Bytes()), &rec); err != nil {
		t.Fatalf("log %q: %v", logs.String(), err)
	}
	if rec.Level != "WARN" || rec.Kept != old.Fingerprint() || rec.New != extra || len(rec.Missing) != 1 || rec.Missing[0] != "panel.example.net" {
		t.Fatalf("warning %+v", rec)
	}
	logs.Reset()
	again, err := tlsacme.New(cfg)
	if err != nil || again.Fingerprint() != old.Fingerprint() || again.SelfSignedFingerprintFor("panel.example.net") != extra {
		t.Fatalf("a restart changed the certificates: %v", err)
	}
	if logs.Len() != 0 {
		t.Fatalf("logged on kept certificates: %s", logs.String())
	}
	// A missing address: no pair, a warning, the main certificate.
	cfg.Hosts = []string{"10.0.2.15"}
	addr, err := tlsacme.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(logs.String(), `"address":"10.0.2.15"`) || addr.SelfSignedFingerprintFor("10.0.2.15") != old.Fingerprint() ||
		served(t, addr, &tls.ClientHelloInfo{}) != old.Fingerprint() {
		t.Fatalf("address: %s", logs.String())
	}
	if pairs, _ := filepath.Glob(filepath.Join(tlsDir, "self-signed-*")); len(pairs) != 2 {
		t.Fatalf("files %v", pairs)
	}
}

// served is the fingerprint of the certificate GetCertificate picks.
func served(t *testing.T, m *tlsacme.Manager, hello *tls.ClientHelloInfo) string {
	t.Helper()
	cert, err := m.GetCertificate(hello)
	if err != nil {
		t.Fatal(err)
	}
	return tlsacme.Fingerprint(cert.Certificate[0])
}

// verifyFile checks the certificate file path for host with itself as the
// only root, as halvod does after node.sh pinned it.
func verifyFile(t *testing.T, path, host string) error {
	t.Helper()
	root, err := os.OpenRoot(filepath.Dir(path))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }()
	data, err := root.ReadFile(filepath.Base(path))
	if err != nil {
		t.Fatal(err)
	}
	block, _ := pem.Decode(data)
	if block == nil {
		t.Fatal("no PEM block")
	}
	leaf, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		t.Fatal(err)
	}
	return verifyLeaf(leaf, host)
}

func verifyLeaf(leaf *x509.Certificate, host string) error {
	roots := x509.NewCertPool()
	roots.AddCert(leaf)
	_, err := leaf.Verify(x509.VerifyOptions{DNSName: host, Roots: roots, KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}})
	return err
}

// readFiles returns the content of every file in dir.
func readFiles(t *testing.T, dir string) map[string][]byte {
	t.Helper()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string][]byte{}
	for _, e := range entries {
		data, err := root.ReadFile(e.Name())
		if err != nil {
			t.Fatal(err)
		}
		out[e.Name()] = data
	}
	return out
}

// handshake connects to addr with server name sni ("" sends none) and
// returns the leaf the panel served.
func handshake(t *testing.T, addr, sni string) *x509.Certificate {
	t.Helper()
	d := tls.Dialer{Config: &tls.Config{ServerName: sni, InsecureSkipVerify: true, MinVersion: tls.VersionTLS12}} //nolint:gosec // the test checks the served certificate itself
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn, err := d.DialContext(ctx, "tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	tc, ok := conn.(*tls.Conn)
	if !ok {
		t.Fatalf("%T", conn)
	}
	return tc.ConnectionState().PeerCertificates[0]
}

// TASK-0323 (staging, 2026-12-01): the public URL changes from the panel's
// IP address to a domain and the panel restarts. A client of the address
// (no server name) still gets the certificate nodes pinned, valid for the
// address; a client naming the domain gets a certificate valid for the
// domain; the old files stay byte for byte, and the node commands pin the
// certificate each host serves.
func TestPublicHostChangeKeepsThePinnedCertificate(t *testing.T) {
	dir := t.TempDir()
	acmeDir, tlsDir := filepath.Join(dir, "acme"), filepath.Join(dir, "tls")
	const ipA, domainB = "192.0.2.10", "staging.example.net"
	old, err := tlsacme.New(tlsacme.Config{CacheDir: acmeDir, SelfSignedDir: tlsDir, Hosts: []string{ipA}})
	if err != nil {
		t.Fatal(err)
	}
	before := readFiles(t, tlsDir)
	m, err := tlsacme.New(tlsacme.Config{CacheDir: acmeDir, SelfSignedDir: tlsDir, Hosts: []string{domainB}})
	if err != nil {
		t.Fatal(err)
	}
	after := readFiles(t, tlsDir)
	for name, data := range before {
		if !bytes.Equal(after[name], data) {
			t.Fatalf("%s changed", name)
		}
	}
	if len(after) != len(before)+2 || after["self-signed-2.crt"] == nil || after["self-signed-2.key"] == nil {
		t.Fatalf("files after the change: %d", len(after))
	}
	if st, err := os.Stat(filepath.Join(tlsDir, "self-signed-2.key")); err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("additional key mode: %v", err)
	}

	ln, err := tls.Listen("tcp", "127.0.0.1:0", m.TLSConfig())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				tc, ok := c.(*tls.Conn)
				if ok {
					hctx, hcancel := context.WithTimeout(context.Background(), 5*time.Second)
					_ = tc.HandshakeContext(hctx)
					hcancel()
				}
				_ = c.Close()
			}()
		}
	}()
	addr := ln.Addr().String()
	// A node of the address: no server name, the old certificate.
	leafA := handshake(t, addr, "")
	if tlsacme.Fingerprint(leafA.Raw) != old.Fingerprint() {
		t.Fatalf("a client of the address got %s, want the pinned %s", tlsacme.Fingerprint(leafA.Raw), old.Fingerprint())
	}
	if err := verifyLeaf(leafA, ipA); err != nil {
		t.Fatalf("the kept certificate is not valid for the address: %v", err)
	}
	// A client of the domain: a certificate valid for the domain.
	leafB := handshake(t, addr, domainB)
	if err := verifyLeaf(leafB, domainB); err != nil {
		t.Fatalf("the domain's certificate: %v", err)
	}
	if tlsacme.Fingerprint(leafB.Raw) == old.Fingerprint() {
		t.Fatal("the domain got the old certificate")
	}
	// The node commands pin what each host serves.
	if got := m.SelfSignedFingerprintFor(ipA); got != old.Fingerprint() {
		t.Fatalf("pin for the address %q", got)
	}
	if got := m.SelfSignedFingerprintFor(domainB); got != tlsacme.Fingerprint(leafB.Raw) {
		t.Fatalf("pin for the domain %q", got)
	}
	if m.Fingerprint() != old.Fingerprint() {
		t.Fatal("the main fingerprint changed")
	}
	// A third host gets one more pair; the first two stay.
	third, err := tlsacme.New(tlsacme.Config{CacheDir: acmeDir, SelfSignedDir: tlsDir, Hosts: []string{"panel.example.org"}})
	if err != nil {
		t.Fatal(err)
	}
	if third.SelfSignedFingerprintFor(domainB) != tlsacme.Fingerprint(leafB.Raw) || third.SelfSignedFingerprintFor(ipA) != old.Fingerprint() {
		t.Fatal("a later host change moved an earlier host")
	}
	if err := verifyFile(t, filepath.Join(tlsDir, "self-signed-3.crt"), "panel.example.org"); err != nil {
		t.Fatal(err)
	}
	infos, err := tlsacme.SelfSignedCertificates(tlsDir)
	if err != nil || len(infos) != 3 || infos[0].File != "self-signed.crt" || infos[0].Fingerprint != old.Fingerprint() ||
		infos[1].File != "self-signed-2.crt" || !slices.Contains(infos[1].Hosts, domainB) || !slices.Contains(infos[0].Hosts, ipA) {
		t.Fatalf("listing %+v %v", infos, err)
	}
}

// fakeConn reports a local address (a DNAT setup: the socket's address is
// not the public one).
type fakeConn struct {
	net.Conn
	local net.Addr
}

func (c fakeConn) LocalAddr() net.Addr { return c.local }

// writePair writes a certificate for names/ips and its key as base.crt and
// base.key; cn "Halvo panel (self-signed)" imitates this package's
// certificates.
func writePair(t *testing.T, base, cn string, names []string, ips []net.IP) []byte {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(9), Subject: pkix.Name{CommonName: cn}, DNSNames: names, IPAddresses: ips,
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(24 * time.Hour), ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	kder, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(base+".key", pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: kder}), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(base+".crt", pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600); err != nil {
		t.Fatal(err)
	}
	return der
}

// TASK-0323 review B2: behind DNAT the socket's address is a private one.
// Even with an additional certificate naming that private address (as
// round 1 could create), a client without a server name or with an IP as
// server name gets the main certificate nodes pinned, and
// SelfSignedFingerprintFor agrees with GetCertificate for every host.
func TestDNATClientsKeepTheMainCertificate(t *testing.T) {
	dir := t.TempDir()
	acmeDir, tlsDir := filepath.Join(dir, "acme"), filepath.Join(dir, "tls")
	const public, private = "203.0.113.7", "10.0.0.5"
	old, err := tlsacme.New(tlsacme.Config{CacheDir: acmeDir, SelfSignedDir: tlsDir, Hosts: []string{public}})
	if err != nil {
		t.Fatal(err)
	}
	writePair(t, filepath.Join(tlsDir, "self-signed-2"), "Halvo panel (self-signed)", nil, []net.IP{net.ParseIP(private)})
	m, err := tlsacme.New(tlsacme.Config{CacheDir: acmeDir, SelfSignedDir: tlsDir, Hosts: []string{private, "panel.example.net"}})
	if err != nil {
		t.Fatal(err)
	}
	if pairs, _ := filepath.Glob(filepath.Join(tlsDir, "self-signed-3.crt")); len(pairs) != 1 {
		t.Fatal("no additional pair for the DNS name")
	}
	at := func(sni, ip string) *tls.ClientHelloInfo {
		return &tls.ClientHelloInfo{ServerName: sni, Conn: fakeConn{local: &net.TCPAddr{IP: net.ParseIP(ip), Port: 443}}}
	}
	for _, c := range []struct{ sni, local string }{{"", private}, {private, private}, {public, private}, {"", public}, {"", "198.51.100.1"}} {
		if got := served(t, m, at(c.sni, c.local)); got != old.Fingerprint() {
			t.Fatalf("sni %q local %s: %s, want the main %s", c.sni, c.local, got, old.Fingerprint())
		}
	}
	for _, host := range []string{"", public, private, "[2001:db8::1]", "localhost", "panel.example.net", "unknown.example.net"} {
		if got, want := m.SelfSignedFingerprintFor(host), served(t, m, at(strings.Trim(host, "[]"), private)); got != want {
			t.Fatalf("%q: pin %s, served %s", host, got, want)
		}
	}
	if m.SelfSignedFingerprintFor("panel.example.net") == old.Fingerprint() {
		t.Fatal("the DNS name did not get its additional certificate")
	}
}

// TASK-0323 review S3: with Halvo's additional pairs in the directory and
// an operator certificate as the main one, only the operator certificate
// is served, even when it covers the configured host.
func TestForeignMainCertificateIgnoresAdditionalPairs(t *testing.T) {
	// Task: TASK-0346 AC-01
	dir := t.TempDir()
	acmeDir, tlsDir := filepath.Join(dir, "acme"), filepath.Join(dir, "tls")
	if _, err := tlsacme.New(tlsacme.Config{CacheDir: acmeDir, SelfSignedDir: tlsDir, Hosts: []string{"203.0.113.7"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := tlsacme.New(tlsacme.Config{CacheDir: acmeDir, SelfSignedDir: tlsDir, Hosts: []string{"old.example.net"}}); err != nil {
		t.Fatal(err)
	}
	der := writePair(t, filepath.Join(tlsDir, "self-signed"), "operator", []string{"panel.example.net"}, nil)
	m, err := tlsacme.New(tlsacme.Config{CacheDir: acmeDir, SelfSignedDir: tlsDir, Hosts: []string{"panel.example.net"}})
	if err != nil {
		t.Fatal(err)
	}
	before := readFiles(t, tlsDir)
	for _, host := range []string{"panel.example.net", "old.example.net", "OLD.EXAMPLE.NET.", "unknown.example.net", "localhost", "203.0.113.7", "[2001:db8::1]", ""} {
		if got := m.SelfSignedFingerprintFor(host); got != tlsacme.Fingerprint(der) {
			t.Fatalf("%q: %s, want the operator certificate", host, got)
		}
		want := served(t, m, &tls.ClientHelloInfo{ServerName: host})
		if want != tlsacme.Fingerprint(der) {
			t.Fatalf("%q served %s", host, want)
		}
		if got, ok, err := tlsacme.SelfSignedFingerprintForHost(tlsDir, host); err != nil || !ok || got != want {
			t.Errorf("%q: read-only pin %s, ok %v, error %v; served %s", host, got, ok, err, want)
		}
	}
	certs, err := tlsacme.SelfSignedCertificates(tlsDir)
	if err != nil || len(certs) != 2 {
		t.Fatalf("doctor inventory: %v, %v", certs, err)
	}
	if certs[0].Fingerprint != tlsacme.Fingerprint(der) || certs[1].File != "self-signed-2.crt" || certs[1].Fingerprint == certs[0].Fingerprint {
		t.Fatalf("doctor inventory lost the main or additional certificate: %v", certs)
	}
	after := readFiles(t, tlsDir)
	if len(after) != len(before) {
		t.Fatalf("read-only lookup changed the file count: %d, want %d", len(after), len(before))
	}
	for name, data := range before {
		if !bytes.Equal(after[name], data) {
			t.Fatalf("read-only lookup changed %s", name)
		}
	}
}

// TASK-0323 AC-04: retiring the old certificate deliberately. After the
// main pair is removed, the oldest additional pair becomes the main one
// on the next start, keeping its fingerprint; no new pair is created for a
// host it covers.
func TestRetiringTheMainCertificatePromotesTheAdditionalOne(t *testing.T) {
	dir := t.TempDir()
	acmeDir, tlsDir := filepath.Join(dir, "acme"), filepath.Join(dir, "tls")
	if _, err := tlsacme.New(tlsacme.Config{CacheDir: acmeDir, SelfSignedDir: tlsDir, Hosts: []string{"192.0.2.10"}}); err != nil {
		t.Fatal(err)
	}
	cfg := tlsacme.Config{CacheDir: acmeDir, SelfSignedDir: tlsDir, Hosts: []string{"panel.example.net"}}
	m, err := tlsacme.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	extra := m.SelfSignedFingerprintFor("panel.example.net")
	for _, f := range []string{"self-signed.crt", "self-signed.key"} {
		if err := os.Remove(filepath.Join(tlsDir, f)); err != nil {
			t.Fatal(err)
		}
	}
	promoted, err := tlsacme.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if promoted.Fingerprint() != extra || promoted.SelfSignedFingerprintFor("panel.example.net") != extra {
		t.Fatalf("main %s, want the additional %s", promoted.Fingerprint(), extra)
	}
	if left, _ := filepath.Glob(filepath.Join(tlsDir, "self-signed-*")); len(left) != 0 {
		t.Fatalf("files left %v", left)
	}
	if fp, ok, err := tlsacme.SelfSignedFingerprint(tlsDir); err != nil || !ok || fp != extra {
		t.Fatalf("setup code fingerprint %q %v %v", fp, ok, err)
	}
}

// TASK-0323: a broken additional pair is moved aside like a broken main
// pair, and the host gets a new one; the main pair stays.
func TestBrokenAdditionalPairIsMovedAside(t *testing.T) {
	dir := t.TempDir()
	acmeDir, tlsDir := filepath.Join(dir, "acme"), filepath.Join(dir, "tls")
	old, err := tlsacme.New(tlsacme.Config{CacheDir: acmeDir, SelfSignedDir: tlsDir, Hosts: []string{"192.0.2.10"}})
	if err != nil {
		t.Fatal(err)
	}
	cfg := tlsacme.Config{CacheDir: acmeDir, SelfSignedDir: tlsDir, Hosts: []string{"panel.example.net"}}
	m, err := tlsacme.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(filepath.Join(tlsDir, "self-signed-2.crt"), 40); err != nil {
		t.Fatal(err)
	}
	again, err := tlsacme.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if again.Fingerprint() != old.Fingerprint() || again.SelfSignedFingerprintFor("panel.example.net") == m.SelfSignedFingerprintFor("panel.example.net") {
		t.Fatal("the broken additional pair was kept or the main pair changed")
	}
	if moved, _ := filepath.Glob(filepath.Join(tlsDir, "self-signed-2.*.broken-*")); len(moved) != 2 {
		t.Fatalf("moved aside %v", moved)
	}
}

// Review rule "never touch an operator certificate": a certificate in the
// self-signed directory that Halvo did not create stays, even without the
// public host.
func TestSelfSignedKeepsAForeignCertificate(t *testing.T) {
	dir := t.TempDir()
	tlsDir := filepath.Join(dir, "tls")
	if err := os.MkdirAll(tlsDir, 0o700); err != nil {
		t.Fatal(err)
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(7), Subject: pkix.Name{CommonName: "operator"}, DNSNames: []string{"other.example"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour)}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tlsDir, "self-signed.crt"), pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tlsDir, "self-signed.key"), pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER}), 0o600); err != nil {
		t.Fatal(err)
	}
	m, err := tlsacme.New(tlsacme.Config{CacheDir: filepath.Join(dir, "acme"), SelfSignedDir: tlsDir, Hosts: []string{"10.0.2.15", "panel.example.net"}})
	if err != nil {
		t.Fatal(err)
	}
	if m.Fingerprint() != tlsacme.Fingerprint(der) {
		t.Fatal("the operator's certificate was replaced")
	}
	// TASK-0323 AC-03(c): no additional certificate next to it either.
	if extra, _ := filepath.Glob(filepath.Join(tlsDir, "self-signed-*")); len(extra) != 0 || m.SelfSignedFingerprintFor("10.0.2.15") != m.Fingerprint() {
		t.Fatalf("additional files %v", extra)
	}
}

// TASK-0186 (audit J-02): the node commands pin the self-signed
// fingerprint exactly when a client of the panel URL's host gets the
// self-signed certificate: an IP address or any name but the configured
// domain, and the domain itself until its ACME certificate exists.
func TestSelfSignedFingerprintFor(t *testing.T) {
	m, dir := newTestManager(t)
	fp := m.Fingerprint()
	for _, host := range []string{"203.0.113.7", "2001:db8::7", "[2001:db8::7]", "panel.local", "panel.example.com", ""} {
		if got := m.SelfSignedFingerprintFor(host); got != fp {
			t.Fatalf("no domain, %q: %q", host, got)
		}
	}
	// The domain without a cached certificate still gets the self-signed one.
	m.SetDomain("panel.example.com")
	if got := m.SelfSignedFingerprintFor("panel.example.com"); got != fp {
		t.Fatalf("domain without a certificate: %q", got)
	}
	// With the domain's certificate in the cache: no pin for the domain,
	// the self-signed pin for every other host.
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(7), Subject: pkix.Name{CommonName: "panel.example.com"}, DNSNames: []string{"panel.example.com"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(90 * 24 * time.Hour)}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	kder, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	acmeDir := filepath.Join(dir, "acme")
	if err := os.WriteFile(filepath.Join(acmeDir, "panel.example.com.crt"), pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(acmeDir, "panel.example.com.key"), pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: kder}), 0o600); err != nil {
		t.Fatal(err)
	}
	m.SetDomain("panel.example.com")
	if cert, err := m.GetCertificate(&tls.ClientHelloInfo{ServerName: "panel.example.com"}); err != nil || !bytes.Equal(cert.Certificate[0], der) {
		t.Fatalf("the domain does not get its certificate: %v", err)
	}
	for _, host := range []string{"panel.example.com", "Panel.Example.COM", "panel.example.com."} {
		if got := m.SelfSignedFingerprintFor(host); got != "" {
			t.Fatalf("ACME domain %q pinned %q", host, got)
		}
	}
	for _, host := range []string{"203.0.113.7", "other.example.com"} {
		if got := m.SelfSignedFingerprintFor(host); got != fp {
			t.Fatalf("%q with an ACME domain: %q", host, got)
		}
	}
}

// TASK-0323: a broken main pair is replaced as before, but the new main
// certificate does not name a host an additional pair covers, so clients of
// that host keep the certificate they pinned.
func TestBrokenMainPairKeepsTheAdditionalHosts(t *testing.T) {
	dir := t.TempDir()
	acmeDir, tlsDir := filepath.Join(dir, "acme"), filepath.Join(dir, "tls")
	if _, err := tlsacme.New(tlsacme.Config{CacheDir: acmeDir, SelfSignedDir: tlsDir, Hosts: []string{"192.0.2.10"}}); err != nil {
		t.Fatal(err)
	}
	cfg := tlsacme.Config{CacheDir: acmeDir, SelfSignedDir: tlsDir, Hosts: []string{"panel.example.net"}}
	m, err := tlsacme.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	extra := m.SelfSignedFingerprintFor("panel.example.net")
	if err := os.Truncate(filepath.Join(tlsDir, "self-signed.crt"), 40); err != nil {
		t.Fatal(err)
	}
	again, err := tlsacme.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if again.Fingerprint() == m.Fingerprint() || again.SelfSignedFingerprintFor("panel.example.net") != extra {
		t.Fatalf("main %s, domain %s, want the additional %s", again.Fingerprint(), again.SelfSignedFingerprintFor("panel.example.net"), extra)
	}
	if verifySelfSigned(t, tlsDir, "panel.example.net") == nil {
		t.Fatal("the new main certificate names the additional host")
	}
}
