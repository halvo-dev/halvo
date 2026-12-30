package safehttp

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"errors"
	"io"
	"log"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

// peerKey is a self-signed certificate whose name matches nothing, so a
// passing test proves that only the key pin authenticates the peer.
type peerKey struct {
	cert tls.Certificate
	der  []byte
	pin  []byte
}

func newPeerKey(t *testing.T) peerKey {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(time.Now().UnixNano()), Subject: pkix.Name{CommonName: "unrelated.invalid"},
		NotBefore: time.Date(1990, 1, 1, 0, 0, 0, 0, time.UTC), NotAfter: time.Date(2200, 1, 1, 0, 0, 0, 0, time.UTC),
		KeyUsage: x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign, IsCA: true, BasicConstraintsValid: true,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	leaf, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(leaf.RawSubjectPublicKeyInfo)
	return peerKey{cert: tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}, der: der, pin: sum[:]}
}

type peerServerStats struct {
	conns atomic.Int32
	hits  atomic.Int32
}

// peerServer starts a TLS server (HTTP/2 enabled) presenting cert.
func peerServer(t *testing.T, cert tls.Certificate, h http.Handler) (*httptest.Server, *peerServerStats) {
	t.Helper()
	stats := &peerServerStats{}
	if h == nil {
		h = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.Copy(io.Discard, r.Body)
			proto := "ok HTTP/1.1"
			if r.ProtoMajor == 2 {
				proto = "ok HTTP/2.0"
			}
			_, _ = io.WriteString(w, proto)
		})
	}
	s := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		stats.hits.Add(1)
		h.ServeHTTP(w, r)
	}))
	s.EnableHTTP2 = true
	s.TLS = &tls.Config{Certificates: []tls.Certificate{cert}}
	s.Config.ErrorLog = log.New(io.Discard, "", 0) // expected handshake failures
	s.Config.ConnState = func(_ net.Conn, st http.ConnState) {
		if st == http.StateNew {
			stats.conns.Add(1)
		}
	}
	s.StartTLS()
	t.Cleanup(s.Close)
	return s, stats
}

type peerEnv struct {
	resolver *fakeResolver
	dialer   *fakeDialer
	key      peerKey
	server   *httptest.Server
	stats    *peerServerStats
}

// newPeerEnv routes the virtual private address 10.0.0.5:8443, which
// node2.example resolves to, to a real TLS server with a fresh key.
func newPeerEnv(t *testing.T, h http.Handler) *peerEnv {
	t.Helper()
	e := &peerEnv{resolver: newResolver(), dialer: newDialer(), key: newPeerKey(t)}
	e.server, e.stats = peerServer(t, e.key.cert, h)
	e.resolver.set("node2.example", "10.0.0.5")
	e.dialer.route("10.0.0.5:8443", e.server.Listener.Addr().String())
	return e
}

func (e *peerEnv) peer(t *testing.T, rawURL string, pin []byte) *Peer {
	t.Helper()
	p, err := newPinnedPeer(context.Background(), rawURL, pin, e.resolver, e.dialer)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(p.CloseIdleConnections)
	return p
}

func peerSend(p *Peer, method, rawURL, body string) (string, error) {
	req, err := http.NewRequestWithContext(context.Background(), method, rawURL, strings.NewReader(body))
	if err != nil {
		return "", err
	}
	resp, err := p.Do(req)
	if err != nil {
		return "", err
	}
	b, err := io.ReadAll(resp.Body)
	if cerr := resp.Body.Close(); err == nil {
		err = cerr
	}
	return string(b), err
}

// peerDo sends req and closes any response body; refused requests have none.
func peerDo(d interface {
	Do(*http.Request) (*http.Response, error)
}, req *http.Request) error {
	resp, err := d.Do(req)
	if resp != nil {
		_ = resp.Body.Close()
	}
	return err
}

// AC 1 (positive path): exactly the pinned key on a private LAN address, a
// streamed body, the safehttp protocols; no CA, host name or chain consulted.
func TestPinnedPeerStreamsToPinnedKey(t *testing.T) {
	e := newPeerEnv(t, nil)
	p := e.peer(t, "https://Node2.Example:8443", e.key.pin)
	if p.BaseURL() != "https://node2.example:8443" {
		t.Fatal(p.BaseURL())
	}
	for i := 0; i < 3; i++ {
		got, err := peerSend(p, http.MethodPost, "https://node2.example:8443/api/transfers/trf_1/stream", strings.Repeat("x", 1<<16))
		if err != nil {
			t.Fatal(err)
		}
		if got != "ok HTTP/2.0" {
			t.Fatal(got)
		}
	}
	// Host case is normalized consistently by the guard and the dialer.
	if got, err := peerSend(p, http.MethodGet, "https://NODE2.example:8443/", ""); err != nil || got != "ok HTTP/2.0" {
		t.Fatal(got, err)
	}
	if e.stats.hits.Load() != 4 || e.stats.conns.Load() > 2 {
		t.Fatalf("hits %d conns %d, want 4 requests over pooled connections", e.stats.hits.Load(), e.stats.conns.Load())
	}
	for _, d := range e.dialer.dials() {
		if d != "10.0.0.5:8443" {
			t.Fatal("dialed", d)
		}
	}
}

// AC 1: a wrong key is refused, also when a CA would vouch for it, when the
// pinned key sits elsewhere in the chain, and with a stale pin.
func TestAttackPinnedPeerWrongKey(t *testing.T) {
	e := newPeerEnv(t, nil)
	other := newPeerKey(t)

	// Stale or foreign pin against the server's real key.
	p := e.peer(t, "https://node2.example:8443", other.pin)
	if _, err := peerSend(p, http.MethodPost, "https://node2.example:8443/x", "data"); !errors.Is(err, ErrPeerKeyMismatch) {
		t.Fatalf("wrong pin: %v", err)
	}

	// A certificate valid under a CA for exactly this name and IP, but with
	// another key: there is no fallback to CA trust.
	_, caLeaf := testCA(t, "node2.example", "10.0.0.5")
	caServer, caStats := peerServer(t, caLeaf, nil)
	e.dialer.route("10.0.0.5:8443", caServer.Listener.Addr().String())
	if _, err := peerSend(p, http.MethodGet, "https://node2.example:8443/", ""); !errors.Is(err, ErrPeerKeyMismatch) {
		t.Fatalf("CA-valid certificate with another key: %v", err)
	}

	// The pinned key as a chain certificate behind another leaf key.
	chained := tls.Certificate{Certificate: [][]byte{other.der, e.key.der}, PrivateKey: other.cert.PrivateKey}
	chainServer, stats := peerServer(t, chained, nil)
	e.dialer.route("10.0.0.5:8443", chainServer.Listener.Addr().String())
	q := e.peer(t, "https://node2.example:8443", e.key.pin)
	if _, err := peerSend(q, http.MethodGet, "https://node2.example:8443/", ""); !errors.Is(err, ErrPeerKeyMismatch) {
		t.Fatalf("pinned key only in the chain: %v", err)
	}
	if stats.hits.Load() != 0 || caStats.hits.Load() != 0 || e.stats.hits.Load() != 0 {
		t.Fatal("a request reached a server whose key did not match")
	}
}

// The pin is checked on every response, so a pooled connection whose key no
// longer matches the pin is never used, even without a new handshake.
func TestAttackPinnedPeerReusedConnection(t *testing.T) {
	e := newPeerEnv(t, nil)
	p := e.peer(t, "https://node2.example:8443", e.key.pin)
	if _, err := peerSend(p, http.MethodGet, "https://node2.example:8443/", ""); err != nil {
		t.Fatal(err)
	}
	p.pin[0] ^= 0xff // the pooled connection now carries a key other than the pin
	if _, err := peerSend(p, http.MethodGet, "https://node2.example:8443/", ""); !errors.Is(err, ErrPeerKeyMismatch) {
		t.Fatalf("reused connection: %v", err)
	}
	if e.stats.conns.Load() != 1 {
		t.Fatalf("conns %d: the second request did not reuse the pooled connection", e.stats.conns.Load())
	}
	tc := p.transport.TLSClientConfig
	if tc.ClientSessionCache != nil || tc.VerifyConnection == nil || tc.RootCAs != nil || tc.VerifyPeerCertificate != nil {
		t.Fatal("TLS config allows resumption or CA trust")
	}
}

// AC 1: redirects are refused, to the same authority and to another one.
func TestAttackPinnedPeerRedirect(t *testing.T) {
	for _, loc := range []string{"https://node2.example:8443/again", "https://evil.example/", "http://10.0.0.5:8443/"} {
		for _, code := range []int{http.StatusFound, http.StatusTemporaryRedirect, http.StatusPermanentRedirect} {
			e := newPeerEnv(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				http.Redirect(w, r, loc, code)
			}))
			p := e.peer(t, "https://node2.example:8443", e.key.pin)
			if _, err := peerSend(p, http.MethodPost, "https://node2.example:8443/stream", "data"); !errors.Is(err, ErrRedirect) {
				t.Fatalf("%d %s: %v", code, loc, err)
			}
			if e.stats.hits.Load() != 1 {
				t.Fatalf("%d %s: redirect followed", code, loc)
			}
		}
	}
}

// AC 1: another address, scheme, port, Host value or protocol is refused
// before any dial; a connection that lands elsewhere is refused after it.
func TestAttackPinnedPeerOtherAddress(t *testing.T) {
	e := newPeerEnv(t, nil)
	e.resolver.set("evil.example", "10.0.0.5")
	p := e.peer(t, "https://node2.example:8443", e.key.pin)
	for _, raw := range []string{
		"https://evil.example:8443/", "https://node2.example:8444/", "https://node2.example/",
		"http://node2.example:8443/", "https://10.0.0.5:8443/", "https://user@node2.example:8443/",
		"https://node2.example.:8443/", "https://node2.example:08443/",
	} {
		if _, err := peerSend(p, http.MethodPost, raw, "data"); !errors.Is(err, ErrWrongAuthority) {
			t.Errorf("%s: %v", raw, err)
		}
	}
	for _, mutate := range []func(*http.Request){
		func(r *http.Request) { r.Host = "evil.example:8443" },
		func(r *http.Request) { r.Header.Set("Upgrade", "websocket") },
		func(r *http.Request) { r.Method = http.MethodConnect },
	} {
		req, _ := http.NewRequestWithContext(context.Background(), http.MethodGet, "https://node2.example:8443/", nil)
		mutate(req)
		if err := peerDo(p, req); !errors.Is(err, ErrWrongAuthority) {
			t.Errorf("guard: %v", err)
		}
	}
	if len(e.dialer.dials()) != 0 || e.stats.hits.Load() != 0 {
		t.Fatal("a refused request dialed", e.dialer.dials())
	}
	// The dialer itself is bound to the host and port.
	dialer := p.transport.DialContext
	for _, addr := range []string{"evil.example:8443", "10.0.0.6:8443", "node2.example:22"} {
		if _, err := dialer(context.Background(), "tcp", addr); !errors.Is(err, ErrWrongAuthority) {
			t.Errorf("dial %s: %v", addr, err)
		}
	}
	// The connected peer must be the checked address.
	e.dialer.mu.Lock()
	e.dialer.remote["10.0.0.5:8443"] = "10.0.0.9:8443"
	e.dialer.mu.Unlock()
	if _, err := peerSend(p, http.MethodGet, "https://node2.example:8443/", ""); !errors.Is(err, ErrBlockedAddress) {
		t.Fatalf("connected elsewhere: %v", err)
	}
}

// AC 1: a DNS change after construction never moves the client.
func TestAttackPinnedPeerDNSChangeAfterConstruction(t *testing.T) {
	e := newPeerEnv(t, nil)
	e.resolver.set("node2.example", "10.0.0.5", "10.0.0.6")
	other, otherStats := peerServer(t, e.key.cert, nil) // same key, other address
	e.dialer.route("10.0.0.6:8443", other.Listener.Addr().String())
	p := e.peer(t, "https://node2.example:8443", e.key.pin)
	for i := 0; i < 2; i++ {
		if _, err := peerSend(p, http.MethodGet, "https://node2.example:8443/", ""); err != nil {
			t.Fatal(err)
		}
		p.CloseIdleConnections() // force a new dial
	}
	// The original address goes away: the client fails rather than following DNS.
	e.dialer.mu.Lock()
	delete(e.dialer.routes, "10.0.0.5:8443")
	e.dialer.mu.Unlock()
	if _, err := peerSend(p, http.MethodGet, "https://node2.example:8443/", ""); err == nil {
		t.Fatal("request succeeded without the original address")
	}
	if lookups(e.resolver, "node2.example") != 1 || otherStats.hits.Load() != 0 {
		t.Fatalf("lookups %d, other address hits %d", lookups(e.resolver, "node2.example"), otherStats.hits.Load())
	}
	for _, d := range e.dialer.dials() {
		if d != "10.0.0.5:8443" {
			t.Fatal("dialed", d)
		}
	}
}

// AC 1 and S-02: construction refuses plain HTTP, malformed URLs and pins,
// and every address outside private or public unicast. The exception is one
// address set and one key.
func TestAttackPinnedPeerConstruction(t *testing.T) {
	key := newPeerKey(t)
	r := newResolver()
	r.set("loop.example", "127.0.0.1")
	r.set("mixed.example", "10.0.0.5,127.0.0.1")
	r.set("meta.example", "169.254.169.254")
	r.set("mapped.example", "::ffff:127.0.0.1")
	r.set("zoned.example", "fe80::1%lo0")
	r.set("alimeta.example", "100.100.100.200")
	r.set("quad100.example", "100.64.0.1,100.100.100.100")
	r.set("quad100v6.example", "fd12::1,fd7a:115c:a1e0::53")
	r.set("cgnatloop.example", "100.64.0.1,127.0.0.1")
	for _, raw := range []string{
		"http://10.0.0.5:8443", "ftp://10.0.0.5", "https://", "https://user:pw@10.0.0.5:8443",
		"https://10.0.0.5:8443/api", "https://10.0.0.5:8443?x=1", "https://10.0.0.5:8443#f", "https:10.0.0.5",
		"https://10.0.0.5:0", "https://10.0.0.5:65536", "https://10.0.0.5:08443", "https://[fe80::1%25lo0]:8443",
		"https://[::ffff:10.0.0.5]:8443", "https://xn--nde-5qa.exampleé:8443", "https://node_2.example",
		"https://-node.example", "https://node-.example", "https://node..example", "https://node.example.",
		"https://127.0.0.1:8443", "https://[::1]:8443", "https://169.254.169.254", "https://[fd00:ec2::254]",
		"https://0.0.0.0", "https://192.0.2.1", "https://100.100.100.200", "https://100.100.100.100",
		"https://[fd7a:115c:a1e0::53]", "https://alimeta.example", "https://quad100.example", "https://quad100v6.example",
		"https://cgnatloop.example", "https://[::ffff:100.64.0.1]",
		// F5: non-canonical numeric hosts never reach a resolver.
		"https://010.0.0.5", "https://0x7f.1", "https://2130706433", "https://0x7f000001", "https://10.1",
		"https://node.0x1f", "https://1.2.3.04", "https://[fd12:0::1]", "https://[fd12:0:0:0:0:0:0:1]", "https://224.0.0.1", "https://[ff02::1]",
		"https://loop.example", "https://mixed.example", "https://meta.example", "https://mapped.example",
		"https://zoned.example", "https://unknown.example",
		"https://" + strings.Repeat("a", maxPeerURLBytes),
	} {
		if p, err := newPinnedPeer(context.Background(), raw, key.pin, r, newDialer()); err == nil {
			t.Errorf("accepted %q as %s", raw, p.BaseURL())
		}
	}
	for _, pin := range [][]byte{nil, {}, key.pin[:31], append(append([]byte{}, key.pin...), 0), make([]byte, 32)} {
		if _, err := newPinnedPeer(context.Background(), "https://10.0.0.5:8443", pin, r, newDialer()); !errors.Is(err, ErrInvalidPeer) {
			t.Errorf("pin %x: %v", pin, err)
		}
	}
	for _, raw := range []string{
		"https://10.0.0.5", "https://192.168.1.2:8443/", "https://[fd12::1]:443", "https://8.8.8.8:8443", "https://mixed-ok.example:1",
		"https://100.64.0.1", "https://100.127.255.254:8443", "https://node-1.ts.example", "https://1e100.example",
	} {
		r.set("mixed-ok.example", "10.1.2.3,::ffff:192.168.0.7,8.8.4.4,100.64.0.7")
		r.set("node-1.ts.example", "100.101.102.103")
		r.set("1e100.example", "8.8.8.8")
		if _, err := newPinnedPeer(context.Background(), raw, key.pin, r, newDialer()); err != nil {
			t.Errorf("refused %q: %v", raw, err)
		}
	}
	// The pin is copied: the caller's slice cannot change it later.
	pin := append([]byte{}, key.pin...)
	p, err := newPinnedPeer(context.Background(), "https://10.0.0.5:8443", pin, r, newDialer())
	if err != nil {
		t.Fatal(err)
	}
	pin[0] ^= 0xff
	if string(p.pin[:]) != string(key.pin) {
		t.Fatal("pin aliases the caller's slice")
	}
	empty := policyResolverFunc(func(context.Context, string, string) ([]netip.Addr, error) { return nil, nil })
	if _, err := newPinnedPeer(context.Background(), "https://node2.example", key.pin, empty, newDialer()); !errors.Is(err, ErrBlockedAddress) {
		t.Fatalf("empty answer: %v", err)
	}
	// The lookup is bounded by the caller's context.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	blocking := policyResolverFunc(func(ctx context.Context, _, _ string) ([]netip.Addr, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	})
	if _, err := newPinnedPeer(ctx, "https://node2.example", key.pin, blocking, newDialer()); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

// D45: shared address space (100.64.0.0/10) is reachable for PinnedPeer only,
// for exactly the resolved addresses; the hard blocks, Tailscale's node-local
// resolver and deny tuples keep precedence; no other client is widened.
func TestAttackPinnedPeerSharedAddressSpace(t *testing.T) {
	e := newPeerEnv(t, nil)
	e.resolver.set("node2.example", "100.64.0.9")
	e.dialer.route("100.64.0.9:8443", e.server.Listener.Addr().String())
	p := e.peer(t, "https://node2.example:8443", e.key.pin)
	if got, err := peerSend(p, http.MethodPost, "https://node2.example:8443/stream", "tar"); err != nil || got != "ok HTTP/2.0" {
		t.Fatal(got, err)
	}
	d := p.dialer.next
	for raw, ok := range map[string]bool{
		"100.64.0.9": true, "100.64.0.8": false, "100.127.255.254": false, "100.100.100.200": false,
		"100.100.100.100": false, "fd7a:115c:a1e0::53": false, "127.0.0.1": false, "169.254.169.254": false,
	} {
		if err := d.checkTuple(netip.AddrPortFrom(netip.MustParseAddr(raw), 8443)); (err == nil) != ok {
			t.Errorf("peer dialer %s: %v", raw, err)
		}
	}
	// A connected peer elsewhere in 100.64.0.0/10 is refused.
	e.dialer.mu.Lock()
	e.dialer.remote["100.64.0.9:8443"] = "100.64.0.10:8443"
	e.dialer.mu.Unlock()
	p.CloseIdleConnections()
	if _, err := peerSend(p, http.MethodGet, "https://node2.example:8443/", ""); !errors.Is(err, ErrBlockedAddress) {
		t.Fatalf("connected elsewhere in shared space: %v", err)
	}
	// Deny tuples take precedence over the shared exception.
	denied := *d
	denied.deny = map[netip.AddrPort]bool{netip.MustParseAddrPort("100.64.0.9:8443"): true}
	if err := denied.checkTuple(netip.MustParseAddrPort("100.64.0.9:8443")); !errors.Is(err, ErrBlockedAddress) {
		t.Fatalf("deny tuple: %v", err)
	}
	// Even a dialer flagged as a peer cannot admit 100.100.100.200 or quad100.
	forced := *d
	forced.shared = map[netip.Addr]bool{netip.MustParseAddr("100.100.100.200"): true, netip.MustParseAddr("100.100.100.100"): true}
	forced.private = map[netip.Addr]bool{netip.MustParseAddr("fd7a:115c:a1e0::53"): true}
	for _, raw := range []string{"100.100.100.200", "100.100.100.100", "fd7a:115c:a1e0::53"} {
		if err := forced.check(netip.MustParseAddr(raw)); !errors.Is(err, ErrBlockedAddress) {
			t.Errorf("forced %s: %v", raw, err)
		}
	}
	// Other clients are not widened.
	if _, err := NewDialer(DialPolicy{AllowPrivate: []netip.Addr{netip.MustParseAddr("100.64.0.9")}, Ports: []uint16{8443}}); !errors.Is(err, ErrInvalidDialPolicy) {
		t.Fatalf("DialPolicy accepted a shared address: %v", err)
	}
	empty := policyDialer(t, DialPolicy{})
	if err := empty.check(netip.MustParseAddr("100.64.0.9")); !errors.Is(err, ErrBlockedAddress) {
		t.Fatalf("empty policy: %v", err)
	}
	if err := (policy{public: true}).check(netip.MustParseAddr("100.64.0.9")); !errors.Is(err, ErrBlockedAddress) {
		t.Fatalf("public policy: %v", err)
	}
	pub, err := NewPublic(PublicConfig{Resolver: e.resolver, Dialer: e.dialer})
	if err != nil {
		t.Fatal(err)
	}
	req, _ := http.NewRequestWithContext(context.Background(), http.MethodGet, "https://node2.example:8443/", nil)
	if err := peerDo(pub.Unary(), req); !errors.Is(err, ErrBlockedAddress) {
		t.Fatalf("public client: %v", err)
	}
	// The ULA quad100 address stays reachable for clients that allow it
	// explicitly: the D45 refusal is PinnedPeer's only.
	if _, err := NewDialer(DialPolicy{AllowPrivate: []netip.Addr{netip.MustParseAddr("fd7a:115c:a1e0::53")}, Ports: []uint16{53}}); err != nil {
		t.Fatalf("DialPolicy behavior changed: %v", err)
	}
}

// F4: all addresses of one dial share one DialTimeout.
func TestPinnedPeerDialBudgetSharedAcrossAddresses(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newResolver()
		r.set("node2.example", "10.0.0.5,10.0.0.6,10.0.0.7")
		var dials atomic.Int32
		blackhole := policyDialerFunc(func(ctx context.Context, _, _ string) (net.Conn, error) {
			dials.Add(1)
			<-ctx.Done()
			return nil, ctx.Err()
		})
		p, err := newPinnedPeer(context.Background(), "https://node2.example:8443", newPeerKey(t).pin, r, blackhole)
		if err != nil {
			t.Fatal(err)
		}
		start := time.Now()
		if _, err := p.dialer.DialContext(context.Background(), "tcp", "node2.example:8443"); err == nil {
			t.Fatal("blackholed dial succeeded")
		}
		if elapsed := time.Since(start); elapsed != DialTimeout {
			t.Fatalf("dial took %s, want one DialTimeout (%s)", elapsed, DialTimeout)
		}
		if dials.Load() != 1 {
			t.Fatalf("%d attempts after the budget ran out", dials.Load())
		}
	})
}

type policyDialerFunc func(context.Context, string, string) (net.Conn, error)

func (f policyDialerFunc) DialContext(ctx context.Context, network, address string) (net.Conn, error) {
	return f(ctx, network, address)
}

// AC 1: the normal safehttp policy is unchanged for every other client.
func TestAttackPinnedPeerLeavesOtherPoliciesUnchanged(t *testing.T) {
	e := newPeerEnv(t, nil)
	defaultTLS := http.DefaultTransport.(*http.Transport).TLSClientConfig
	p := e.peer(t, "https://node2.example:8443", e.key.pin)
	if _, err := peerSend(p, http.MethodGet, "https://node2.example:8443/", ""); err != nil {
		t.Fatal(err)
	}
	if http.DefaultTransport.(*http.Transport).TLSClientConfig != defaultTLS {
		t.Fatal("PinnedPeer changed http.DefaultTransport")
	}
	// The public client still refuses the private address the peer may use.
	pub, err := NewPublic(PublicConfig{Resolver: e.resolver, Dialer: e.dialer})
	if err != nil {
		t.Fatal(err)
	}
	req, _ := http.NewRequestWithContext(context.Background(), http.MethodGet, "https://node2.example:8443/", nil)
	if err := peerDo(pub.Unary(), req); !errors.Is(err, ErrBlockedAddress) {
		t.Fatalf("public client: %v", err)
	}
	// A policy dialer without exceptions still refuses it.
	d := policyDialer(t, DialPolicy{})
	if _, err := d.DialContext(context.Background(), "tcp", "10.0.0.5:8443"); !errors.Is(err, ErrBlockedAddress) {
		t.Fatalf("policy dialer: %v", err)
	}
	// A CA-verifying client never accepts the pinned self-signed key.
	c, err := New(Config{Authority: "https://node2.example:8443", Resolver: e.resolver, Dialer: e.dialer})
	if err != nil {
		t.Fatal(err)
	}
	req, _ = http.NewRequestWithContext(context.Background(), http.MethodGet, "https://node2.example:8443/", nil)
	if err := peerDo(c.Unary(), req); err == nil || errors.Is(err, ErrPeerKeyMismatch) {
		t.Fatalf("authority client accepted the self-signed peer: %v", err)
	}
}

func TestPinnedPeerBoundsAndZeroValue(t *testing.T) {
	e := newPeerEnv(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(make([]byte, MaxResponseBytes+1))
	}))
	p := e.peer(t, "https://node2.example:8443", e.key.pin)
	if _, err := peerSend(p, http.MethodGet, "https://node2.example:8443/", ""); !errors.Is(err, ErrResponseTooLarge) {
		t.Fatalf("response bound: %v", err)
	}
	tr := p.transport
	// The wait for the answer has no limit of its own (SPEC-0011 D35): the
	// target works on the stream after the last byte, and the deadline of the
	// request bounds that (TestPinnedPeerWaitEndsWithTheRequest).
	if tr.Proxy != nil || tr.TLSHandshakeTimeout != TLSHandshakeTimeout || tr.ResponseHeaderTimeout != 0 ||
		tr.MaxResponseHeaderBytes != MaxResponseHeaderBytes || tr.IdleConnTimeout != IdleConnTimeout || tr.TLSClientConfig.MinVersion != tls.VersionTLS12 {
		t.Fatal("transport limits differ from the safehttp limits")
	}
	for _, field := range reflect.VisibleFields(reflect.TypeOf(Peer{})) {
		if field.IsExported() {
			t.Fatal("mutable peer field exposed", field.Name)
		}
	}
	var zero Peer
	for _, peer := range []*Peer{nil, &zero} {
		if peer.BaseURL() != "" {
			t.Fatal("zero peer has a base URL")
		}
		req, _ := http.NewRequestWithContext(context.Background(), http.MethodGet, "https://node2.example:8443/", nil)
		if err := peerDo(peer, req); err == nil {
			t.Fatal("zero peer sent a request")
		}
		peer.CloseIdleConnections()
	}
}

// F4 for PolicyDialer itself: every answer of one host shares one
// DialTimeout, also when the raw dialer runs its own equal timeout (as
// net.Dialer with Timeout DialTimeout does) and expires before the shared
// context reports it.
func TestPolicyDialerDialBudgetSharedAcrossAddresses(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newResolver()
		r.set("db.internal", "10.0.0.5,10.0.0.6,10.0.0.7")
		d, err := NewDialer(DialPolicy{
			AllowPrivate: []netip.Addr{netip.MustParseAddr("10.0.0.5"), netip.MustParseAddr("10.0.0.6"), netip.MustParseAddr("10.0.0.7")},
			Ports:        []uint16{5432},
		})
		if err != nil {
			t.Fatal(err)
		}
		var dials atomic.Int32
		d.resolver = r
		d.interfaces = func() ([]net.Addr, error) { return nil, nil }
		d.dialer = policyDialerFunc(func(ctx context.Context, _, _ string) (net.Conn, error) {
			dials.Add(1)
			ctx, cancel := context.WithTimeout(ctx, DialTimeout)
			defer cancel()
			<-ctx.Done()
			return nil, ctx.Err()
		})
		start := time.Now()
		if _, err := d.DialContext(context.Background(), "tcp", "db.internal:5432"); err == nil {
			t.Fatal("blackholed dial succeeded")
		}
		if elapsed := time.Since(start); elapsed != DialTimeout {
			t.Fatalf("dial took %s, want one DialTimeout (%s)", elapsed, DialTimeout)
		}
		if dials.Load() != 1 {
			t.Fatalf("%d attempts after the budget ran out", dials.Load())
		}
	})
}
