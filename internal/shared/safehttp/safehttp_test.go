package safehttp

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

// fakeResolver answers from a script: each lookup of a host pops the next
// answer, and the last answer repeats.
type fakeResolver struct {
	mu      sync.Mutex
	answers map[string][][]netip.Addr
	calls   map[string]int
}

func newResolver() *fakeResolver {
	return &fakeResolver{answers: map[string][][]netip.Addr{}, calls: map[string]int{}}
}

func (r *fakeResolver) set(host string, answers ...string) {
	seq := parseAnswers(answers)
	r.mu.Lock()
	defer r.mu.Unlock()
	r.answers[host] = seq
}

// rebind replaces the script for host and restarts its lookup count in one
// step, so no lookup can see the new count with the old answers. It returns
// the number of lookups before.
func (r *fakeResolver) rebind(host string, answers ...string) int {
	seq := parseAnswers(answers)
	r.mu.Lock()
	defer r.mu.Unlock()
	before := r.calls[host]
	r.answers[host], r.calls[host] = seq, 0
	return before
}

func parseAnswers(answers []string) [][]netip.Addr {
	var seq [][]netip.Addr
	for _, a := range answers {
		var one []netip.Addr
		for _, s := range strings.Split(a, ",") {
			one = append(one, netip.MustParseAddr(s))
		}
		seq = append(seq, one)
	}
	return seq
}

func (r *fakeResolver) LookupNetIP(_ context.Context, _, host string) ([]netip.Addr, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	seq, ok := r.answers[host]
	if !ok {
		return nil, fmt.Errorf("no such host %q", host)
	}
	i := r.calls[host]
	r.calls[host]++
	if i >= len(seq) {
		i = len(seq) - 1
	}
	return seq[i], nil
}

// fakeDialer connects "virtual" ip:port addresses to real local listeners
// and reports the virtual address as RemoteAddr.
type fakeDialer struct {
	mu     sync.Mutex
	routes map[string]string // virtual ip:port -> real listener address
	remote map[string]string // optional RemoteAddr override per virtual address
	dialed []string
	// gate, when set, runs before every connection attempt; an error fails
	// the attempt.
	gate func(address string) error
}

func newDialer() *fakeDialer {
	return &fakeDialer{routes: map[string]string{}, remote: map[string]string{}}
}

func (d *fakeDialer) route(virtual, real string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.routes[virtual] = real
}

func (d *fakeDialer) dials() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]string(nil), d.dialed...)
}

func (d *fakeDialer) setGate(gate func(address string) error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.gate = gate
}

func (d *fakeDialer) DialContext(ctx context.Context, network, address string) (net.Conn, error) {
	d.mu.Lock()
	d.dialed = append(d.dialed, address)
	real, ok := d.routes[address]
	remote := d.remote[address]
	gate := d.gate
	d.mu.Unlock()
	if !ok {
		return nil, fmt.Errorf("fake dialer: no route to %s", address)
	}
	if gate != nil {
		if err := gate(address); err != nil {
			return nil, err
		}
	}
	var nd net.Dialer
	c, err := nd.DialContext(ctx, network, real)
	if err != nil {
		return nil, err
	}
	if remote == "" {
		remote = address
	}
	return &remoteConn{Conn: c, remote: remoteAddr(remote)}, nil
}

type remoteAddr string

func (a remoteAddr) Network() string { return "tcp" }
func (a remoteAddr) String() string  { return string(a) }

type remoteConn struct {
	net.Conn
	remote net.Addr
}

func (c *remoteConn) RemoteAddr() net.Addr { return c.remote }

// tlsServer starts an HTTP/2 TLS test server (certificate for example.com
// and 127.0.0.1) and returns it with a pool that trusts it.
func tlsServer(t *testing.T, h http.Handler) (*httptest.Server, *x509.CertPool) {
	t.Helper()
	s := httptest.NewUnstartedServer(h)
	s.EnableHTTP2 = true
	s.Config.ErrorLog = log.New(io.Discard, "", 0) // expected handshake failures
	s.StartTLS()
	t.Cleanup(s.Close)
	pool := x509.NewCertPool()
	pool.AddCert(s.Certificate())
	return s, pool
}

func okHandler(hits *atomic.Int32) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if hits != nil {
			hits.Add(1)
		}
		proto := "HTTP/1.1"
		if r.ProtoMajor == 2 {
			proto = "HTTP/2.0"
		}
		_, _ = io.WriteString(w, proto)
	})
}

type doer interface {
	Do(*http.Request) (*http.Response, error)
}

func get(t *testing.T, c doer, url string) (string, error) {
	t.Helper()
	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := c.Do(req)
	if err != nil {
		return "", err
	}
	defer func() { _ = resp.Body.Close() }()
	b, err := io.ReadAll(resp.Body)
	return string(b), err
}

type env struct {
	resolver *fakeResolver
	dialer   *fakeDialer
	pool     *x509.CertPool
	server   *httptest.Server
	hits     *atomic.Int32
}

// newEnv serves example.com on the private address 10.0.0.5:443.
func newEnv(t *testing.T) *env {
	t.Helper()
	e := &env{resolver: newResolver(), dialer: newDialer(), hits: new(atomic.Int32)}
	e.server, e.pool = tlsServer(t, okHandler(e.hits))
	e.resolver.set("example.com", "10.0.0.5")
	e.dialer.route("10.0.0.5:443", e.server.Listener.Addr().String())
	return e
}

func (e *env) client(t *testing.T, authority string, dev bool) *Client {
	t.Helper()
	c, err := New(Config{Authority: authority, Dev: dev, RootCAs: e.pool, Resolver: e.resolver, Dialer: e.dialer})
	if err != nil {
		t.Fatalf("New(%q): %v", authority, err)
	}
	t.Cleanup(c.CloseIdleConnections)
	return c
}

func TestConfiguredPrivateAuthorityWorks(t *testing.T) {
	e := newEnv(t)
	c := e.client(t, "https://Example.com", false)
	if c.BaseURL() != "https://example.com:443" {
		t.Fatalf("BaseURL = %q", c.BaseURL())
	}
	for _, hc := range []doer{c.Unary(), c.Stream()} {
		proto, err := get(t, hc, "https://example.com/api/client/health")
		if err != nil {
			t.Fatal(err)
		}
		if proto != "HTTP/2.0" {
			t.Fatalf("proto = %q, want HTTP/2.0", proto)
		}
	}
	// The dialer only ever sees the checked literal address.
	for _, d := range e.dialer.dials() {
		if d != "10.0.0.5:443" {
			t.Fatalf("dialed %q", d)
		}
	}
}

// AC: SPEC-0001 AC-01
func TestAttackOtherAuthorityFailsBeforeDial(t *testing.T) {
	e := newEnv(t)
	e.resolver.set("other.example", "10.0.0.6")
	c := e.client(t, "https://example.com", false)
	for _, u := range []string{
		"https://other.example/",
		"https://example.com:8443/",
		"http://example.com/",
		"https://user:pw@example.com/",
		"https://10.0.0.5/",
		"https://example.com.evil.test/",
	} {
		if _, err := get(t, c.Unary(), u); !errors.Is(err, ErrWrongAuthority) {
			t.Errorf("GET %s: err = %v, want ErrWrongAuthority", u, err)
		}
	}
	if d := e.dialer.dials(); len(d) != 0 {
		t.Fatalf("dialed %v for refused authorities", d)
	}
	if e.resolver.calls["other.example"] != 0 {
		t.Fatal("resolved a refused authority")
	}
}

// AC: SPEC-0001 AC-01
func TestPlainHTTPOnlyInDevOnLoopback(t *testing.T) {
	for _, a := range []string{"http://example.com", "http://127.0.0.1:8080", "http://localhost:8080", "ftp://example.com", "example.com", "//example.com", "https://example.com/path", "https://example.com?x=1", "https://u@example.com", "https://example.com:0", "https://example.com:99999", "https://"} {
		if _, err := New(Config{Authority: a}); err == nil {
			t.Errorf("New(%q) without dev accepted", a)
		}
	}
	for _, a := range []string{"http://10.0.0.5:8080", "http://example.com", "http://[fe80::1]:80"} {
		if _, err := New(Config{Authority: a, Dev: true}); err == nil {
			t.Errorf("New(%q) in dev accepted a non-loopback plain HTTP authority", a)
		}
	}

	// Dev + loopback: HTTP/2 cleartext works.
	h2c := httptest.NewUnstartedServer(okHandler(nil))
	h2c.Config.Protocols = new(http.Protocols)
	h2c.Config.Protocols.SetUnencryptedHTTP2(true)
	h2c.Start()
	defer h2c.Close()
	c, err := New(Config{Authority: h2c.URL, Dev: true})
	if err != nil {
		t.Fatal(err)
	}
	defer c.CloseIdleConnections()
	proto, err := get(t, c.Unary(), h2c.URL+"/x")
	if err != nil || proto != "HTTP/2.0" {
		t.Fatalf("h2c: %q, %v", proto, err)
	}

	// Dev + plain HTTP to a name that resolves to a non-loopback address.
	r := newResolver()
	r.set("localhost", "10.0.0.5")
	d := newDialer()
	c2, err := New(Config{Authority: "http://localhost:8080", Dev: true, Resolver: r, Dialer: d})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := get(t, c2.Unary(), "http://localhost:8080/"); !errors.Is(err, ErrBlockedAddress) {
		t.Fatalf("plain HTTP to non-loopback: %v", err)
	}
	if len(d.dials()) != 0 {
		t.Fatal("dialed a non-loopback address over plain HTTP")
	}
}

// AC: SPEC-0001 AC-01
func TestAttackLoopbackOnlyInDev(t *testing.T) {
	for _, a := range []string{"https://127.0.0.1", "https://[::1]", "https://[::ffff:127.0.0.1]", "https://127.1.2.3:8443"} {
		if _, err := New(Config{Authority: a}); err == nil {
			t.Errorf("New(%q) accepted loopback outside dev mode", a)
		}
	}
	e := newEnv(t)
	e.resolver.set("panel.local", "127.0.0.1")
	e.dialer.route("127.0.0.1:443", e.server.Listener.Addr().String())
	c := e.client(t, "https://panel.local", false)
	if _, err := get(t, c.Unary(), "https://panel.local/"); !errors.Is(err, ErrBlockedAddress) {
		t.Fatalf("loopback after DNS outside dev: %v", err)
	}
	if len(e.dialer.dials()) != 0 {
		t.Fatal("dialed loopback outside dev mode")
	}
}

// AC: SPEC-0001 AC-01
func TestAttackBlockedAddressesAfterResolution(t *testing.T) {
	answers := []string{
		"169.254.169.254", "169.254.0.1", "fe80::1", "224.0.0.1", "239.255.255.250", "ff02::1", "ff05::2",
		"0.0.0.0", "::", "0.1.2.3", "255.255.255.255",
		"::ffff:169.254.169.254", "::ffff:0.0.0.0", "::ffff:224.0.0.1", "::ffff:127.0.0.1",
		"64:ff9b::a9fe:a9fe", "64:ff9b::7f00:1", "2002:a9fe:a9fe::1", "::169.254.169.254", "fec0::1",
		"127.0.0.1", "::1",
		"10.0.0.5,169.254.169.254", // one bad answer blocks the host
	}
	for _, a := range answers {
		t.Run(a, func(t *testing.T) {
			e := newEnv(t)
			e.resolver.set("example.com", a)
			c := e.client(t, "https://example.com", false)
			_, err := get(t, c.Unary(), "https://example.com/")
			if !errors.Is(err, ErrBlockedAddress) {
				t.Fatalf("err = %v, want ErrBlockedAddress", err)
			}
			if len(e.dialer.dials()) != 0 {
				t.Fatalf("dialed %v", e.dialer.dials())
			}
		})
	}
	// The same addresses as literal authorities fail in New.
	for _, a := range []string{"https://169.254.169.254", "https://[fe80::1]", "https://[::ffff:169.254.169.254]", "https://0.0.0.0", "https://[ff02::1]", "https://224.0.0.1"} {
		if _, err := New(Config{Authority: a, Dev: true}); err == nil {
			t.Errorf("New(%q) accepted a blocked literal", a)
		}
	}
}

// AC: SPEC-0001 AC-01
func TestAttackDNSAnswerChangesBetweenCheckAndDial(t *testing.T) {
	e := newEnv(t)
	// First lookup: the allowed private address. Every later lookup: the
	// metadata address (DNS rebinding).
	e.resolver.set("example.com", "10.0.0.5", "169.254.169.254")
	e.dialer.route("169.254.169.254:443", e.server.Listener.Addr().String())
	c := e.client(t, "https://example.com", false)

	if _, err := get(t, c.Unary(), "https://example.com/"); err != nil {
		t.Fatal(err)
	}
	// The dial went to the address that was checked, not to a name the
	// dialer would resolve again.
	if d := e.dialer.dials(); len(d) != 1 || d[0] != "10.0.0.5:443" {
		t.Fatalf("dials = %v", d)
	}
	c.CloseIdleConnections()
	if _, err := get(t, c.Unary(), "https://example.com/"); !errors.Is(err, ErrBlockedAddress) {
		t.Fatalf("rebound answer: %v", err)
	}
	if d := e.dialer.dials(); len(d) != 1 {
		t.Fatalf("dialed the rebound address: %v", d)
	}

	// The connected address is checked again: a dialer that lands somewhere
	// else is rejected.
	e2 := newEnv(t)
	e2.dialer.remote["10.0.0.5:443"] = "169.254.169.254:443"
	c2 := e2.client(t, "https://example.com", false)
	if _, err := get(t, c2.Unary(), "https://example.com/"); !errors.Is(err, ErrBlockedAddress) {
		t.Fatalf("connected address not re-checked: %v", err)
	}
}

// AC: SPEC-0001 AC-01
func TestAttackNoRedirects(t *testing.T) {
	e := newEnv(t)
	var hits atomic.Int32
	e.server.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		http.Redirect(w, r, "https://example.com/elsewhere", http.StatusFound)
	})
	c := e.client(t, "https://example.com", false)
	for _, hc := range []doer{c.Unary(), c.Stream()} {
		if _, err := get(t, hc, "https://example.com/start"); !errors.Is(err, ErrRedirect) {
			t.Fatalf("err = %v, want ErrRedirect", err)
		}
	}
	if hits.Load() != 2 {
		t.Fatalf("server hit %d times, want 2 (no redirect followed)", hits.Load())
	}
}

// AC: SPEC-0001 AC-01
func TestAttackEnvironmentProxyIgnored(t *testing.T) {
	var proxyHits atomic.Int32
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		proxyHits.Add(1)
		w.WriteHeader(http.StatusBadGateway)
	}))
	defer proxy.Close()
	for _, k := range []string{"HTTPS_PROXY", "https_proxy", "HTTP_PROXY", "http_proxy", "ALL_PROXY", "all_proxy"} {
		t.Setenv(k, proxy.URL)
	}
	t.Setenv("NO_PROXY", "")

	e := newEnv(t)
	c := e.client(t, "https://example.com", false)
	if _, err := get(t, c.Unary(), "https://example.com/"); err != nil {
		t.Fatal(err)
	}
	if proxyHits.Load() != 0 {
		t.Fatal("request went through the environment proxy")
	}
	if c.transport.Proxy != nil {
		t.Fatal("transport has a proxy function")
	}
}

func TestAttackTLSVerificationAlwaysOn(t *testing.T) {
	e := newEnv(t)
	// System roots do not trust the test certificate.
	c, err := New(Config{Authority: "https://example.com", Resolver: e.resolver, Dialer: e.dialer})
	if err != nil {
		t.Fatal(err)
	}
	defer c.CloseIdleConnections()

	// Process-wide "TLS disabling" must not reach safehttp.
	dt := http.DefaultTransport.(*http.Transport)
	old := dt.TLSClientConfig
	dt.TLSClientConfig = &tls.Config{InsecureSkipVerify: true} //nolint:gosec // the test proves this has no effect
	defer func() { dt.TLSClientConfig = old }()

	_, err = get(t, c.Unary(), "https://example.com/")
	var unknown x509.UnknownAuthorityError
	if !errors.As(err, &unknown) {
		t.Fatalf("untrusted certificate: err = %v, want x509.UnknownAuthorityError", err)
	}
	if c.transport.TLSClientConfig.InsecureSkipVerify {
		t.Fatal("InsecureSkipVerify is set")
	}

	// A certificate for another name is rejected even with the right roots.
	e.resolver.set("wrong.example", "10.0.0.7")
	e.dialer.route("10.0.0.7:443", e.server.Listener.Addr().String())
	c2 := e.client(t, "https://wrong.example", false)
	var host x509.HostnameError
	if _, err := get(t, c2.Unary(), "https://wrong.example/"); !errors.As(err, &host) {
		t.Fatalf("wrong host name: %v", err)
	}
}

func TestResponseBodyLimit(t *testing.T) {
	e := newEnv(t)
	e.server.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := MaxResponseBytes
		if r.URL.Path == "/big" {
			n++
		}
		if r.URL.Path == "/stream" {
			n = 3 * MaxResponseBytes
		}
		_, _ = w.Write(make([]byte, n))
	})
	c := e.client(t, "https://example.com", false)
	if body, err := get(t, c.Unary(), "https://example.com/exact"); err != nil || len(body) != MaxResponseBytes {
		t.Fatalf("exact limit: %d bytes, %v", len(body), err)
	}
	if _, err := get(t, c.Unary(), "https://example.com/big"); !errors.Is(err, ErrResponseTooLarge) {
		t.Fatalf("over limit: %v", err)
	}
	if body, err := get(t, c.Stream(), "https://example.com/stream"); err != nil || len(body) != 3*MaxResponseBytes {
		t.Fatalf("stream: %d bytes, %v", len(body), err)
	}
}

func TestTimeoutsConfigured(t *testing.T) {
	c, err := New(Config{Authority: "https://example.com"})
	if err != nil {
		t.Fatal(err)
	}
	tr := c.transport
	switch {
	case tr.TLSHandshakeTimeout != 10e9, tr.ResponseHeaderTimeout != 30e9, c.unary.Timeout != 60e9, c.stream.Timeout != 0:
		t.Fatalf("timeouts: tls %v, header %v, unary %v, stream %v", tr.TLSHandshakeTimeout, tr.ResponseHeaderTimeout, c.unary.Timeout, c.stream.Timeout)
	case tr.Protocols == nil || !tr.Protocols.HTTP2() || tr.Protocols.HTTP1() || tr.Protocols.UnencryptedHTTP2():
		t.Fatalf("https protocols = %v, want HTTP/2 only", tr.Protocols)
	}
	if d, ok := dialerOr(nil).(*net.Dialer); !ok || d.Timeout != DialTimeout {
		t.Fatal("default dialer has no 10 s timeout")
	}
	if http.DefaultClient.Transport != nil {
		t.Fatal("safehttp changed http.DefaultClient")
	}
}

func TestPolicyTable(t *testing.T) {
	authority := policy{}
	dev := policy{loopback: true}
	public := policy{public: true}
	rows := []struct {
		addr                 string
		authority, dev, publ bool
	}{
		{"10.0.0.5", true, true, false},
		{"192.168.1.10", true, true, false},
		{"172.16.0.1", true, true, false},
		{"fd00::1", true, true, false},
		{"100.64.0.1", true, true, false},
		{"8.8.8.8", true, true, true},
		{"2606:4700:4700::1111", true, true, true},
		{"::ffff:8.8.8.8", true, true, true},
		{"127.0.0.1", false, true, false},
		{"::1", false, true, false},
		{"::ffff:127.0.0.1", false, true, false},
		{"169.254.169.254", false, false, false},
		{"::ffff:169.254.169.254", false, false, false},
		{"fe80::1", false, false, false},
		{"224.0.0.251", false, false, false},
		{"ff02::fb", false, false, false},
		{"0.0.0.0", false, false, false},
		{"::", false, false, false},
		{"0.0.0.1", false, false, false},
		{"255.255.255.255", false, false, false},
		{"64:ff9b::808:808", true, true, false},
		{"64:ff9b::a9fe:a9fe", false, false, false},
		{"2002:0808:0808::1", true, true, false},
		{"2002:a9fe:a9fe::1", false, false, false},
		{"192.0.2.1", true, true, false},
		{"198.18.0.1", true, true, false},
		{"240.0.0.1", true, true, false},
		{"2001:db8::1", true, true, false},
		{"::1.2.3.4", false, false, false},
	}
	for _, r := range rows {
		a := netip.MustParseAddr(r.addr)
		for _, c := range []struct {
			name string
			p    policy
			want bool
		}{{"authority", authority, r.authority}, {"dev", dev, r.dev}, {"public", public, r.publ}} {
			if got := c.p.check(a) == nil; got != c.want {
				t.Errorf("%s policy, %s: allowed = %v, want %v", c.name, r.addr, got, c.want)
			}
		}
	}
	if (policy{loopback: true, onlyLoopback: true}).check(netip.MustParseAddr("10.0.0.1")) == nil {
		t.Error("plain HTTP policy allowed a non-loopback address")
	}
	if authority.check(netip.MustParseAddr("fe80::1%eth0")) == nil || authority.check(netip.Addr{}) == nil {
		t.Error("zoned or invalid address allowed")
	}
}

func TestPublicMode(t *testing.T) {
	r := newResolver()
	d := newDialer()
	srv, pool := tlsServer(t, http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		switch req.URL.Path {
		case "/hop":
			http.Redirect(w, req, "https://example.com/done", http.StatusFound)
		case "/to-private":
			http.Redirect(w, req, "https://intranet.example.com/", http.StatusFound)
		case "/to-http":
			http.Redirect(w, req, "http://example.com/", http.StatusFound)
		case "/loop":
			http.Redirect(w, req, "/loop", http.StatusFound)
		default:
			_, _ = io.WriteString(w, "ok")
		}
	}))
	r.set("example.com", "8.8.8.8")
	r.set("intranet.example.com", "10.1.2.3")
	r.set("cgnat.example.com", "100.64.1.1")
	r.set("nat64.example.com", "64:ff9b::808:808")
	r.set("mixed.example.com", "8.8.4.4,192.168.0.1")
	d.route("8.8.8.8:443", srv.Listener.Addr().String())
	d.route("10.1.2.3:443", srv.Listener.Addr().String())

	c, err := NewPublic(PublicConfig{RootCAs: pool, Resolver: r, Dialer: d, MaxRedirects: 2})
	if err != nil {
		t.Fatal(err)
	}
	defer c.CloseIdleConnections()
	if body, err := get(t, c.Unary(), "https://example.com/x"); err != nil || body != "ok" {
		t.Fatalf("public host: %q, %v", body, err)
	}
	if body, err := get(t, c.Unary(), "https://example.com/hop"); err != nil || body != "ok" {
		t.Fatalf("one redirect: %q, %v", body, err)
	}
	for _, u := range []string{"https://intranet.example.com/", "https://cgnat.example.com/", "https://nat64.example.com/", "https://mixed.example.com/", "https://127.0.0.1/", "https://[::1]/", "https://169.254.169.254/"} {
		if _, err := get(t, c.Unary(), u); !errors.Is(err, ErrBlockedAddress) {
			t.Errorf("GET %s: %v, want ErrBlockedAddress", u, err)
		}
	}
	if _, err := get(t, c.Unary(), "https://example.com/to-private"); !errors.Is(err, ErrBlockedAddress) {
		t.Errorf("redirect to a private host: %v", err)
	}
	if _, err := get(t, c.Unary(), "https://example.com/to-http"); !errors.Is(err, ErrRedirect) {
		t.Errorf("redirect to http: %v", err)
	}
	if _, err := get(t, c.Unary(), "https://example.com/loop"); !errors.Is(err, ErrRedirect) {
		t.Errorf("redirect loop: %v", err)
	}
	if _, err := get(t, c.Unary(), "http://example.com/"); !errors.Is(err, ErrWrongAuthority) {
		t.Errorf("plain http: %v", err)
	}
	for _, dialed := range d.dials() {
		if dialed != "8.8.8.8:443" {
			t.Errorf("public client dialed %s", dialed)
		}
	}

	noRedirect, err := NewPublic(PublicConfig{RootCAs: pool, Resolver: r, Dialer: d})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := get(t, noRedirect.Unary(), "https://example.com/hop"); !errors.Is(err, ErrRedirect) {
		t.Errorf("MaxRedirects 0 followed a redirect: %v", err)
	}
	for _, n := range []int{-1, MaxRedirectsLimit + 1} {
		if _, err := NewPublic(PublicConfig{MaxRedirects: n}); err == nil {
			t.Errorf("MaxRedirects %d accepted", n)
		}
	}
}
