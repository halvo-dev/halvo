package safehttp

import (
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func policyDialer(t *testing.T, p DialPolicy) *PolicyDialer {
	t.Helper()
	d, err := NewDialer(p)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func TestDialPolicyExactExceptions(t *testing.T) {
	private := []netip.Addr{netip.MustParseAddr("10.0.0.1"), netip.MustParseAddr("fd12::1")}
	loopback := []netip.Addr{netip.MustParseAddr("127.0.0.2"), netip.MustParseAddr("::1")}
	d := policyDialer(t, DialPolicy{AllowPrivate: private, AllowLoopback: loopback, Ports: []uint16{3306}})
	for _, ip := range []string{"8.8.8.8", "2606:4700:4700::1111", "10.0.0.1", "fd12::1", "127.0.0.2", "::1"} {
		if err := d.check(netip.MustParseAddr(ip)); err != nil {
			t.Errorf("allowed %s: %v", ip, err)
		}
	}
	for _, ip := range []string{"10.0.0.2", "fd12::2", "127.0.0.1", "192.168.0.1", "100.64.0.1", "192.0.2.1", "2001:db8::1", "2002:0808:0808::1", "64:ff9b::808:808"} {
		if err := d.check(netip.MustParseAddr(ip)); !errors.Is(err, ErrBlockedAddress) {
			t.Errorf("blocked %s: %v", ip, err)
		}
	}
	// Caller-owned slices cannot widen the policy after construction.
	private[0] = netip.MustParseAddr("10.0.0.2")
	loopback[0] = netip.MustParseAddr("127.0.0.1")
	if d.check(private[0]) == nil || d.check(loopback[0]) == nil {
		t.Fatal("policy retained mutable exception slices")
	}
	for _, field := range reflect.VisibleFields(reflect.TypeOf(*d)) {
		if field.IsExported() {
			t.Fatal("mutable dialer field exposed", field.Name)
		}
	}
}

func TestAttackDialPolicyInvalidExceptions(t *testing.T) {
	for _, raw := range []string{
		"invalid", "0.0.0.0", "0.1.2.3", "::", "169.254.169.254", "169.254.170.2", "169.254.1.1", "fe80::1", "fe80::1%lo0",
		"fd00:ec2::254", "fd20:ce::254", "fd00:c1::a9fe:a9fe", "224.0.0.1", "ff02::1", "255.255.255.255", "fec0::1", "::10.0.0.1",
		"::ffff:10.0.0.1", "::ffff:127.0.0.1", "::ffff:8.8.8.8", "127.0.0.1%lo0",
		"100.64.0.1", "198.18.0.1", "192.0.2.1", "2001:db8::1", "8.8.8.8", "2606:4700:4700::1111",
	} {
		a, _ := netip.ParseAddr(raw)
		for _, p := range []DialPolicy{{AllowPrivate: []netip.Addr{a}, Ports: []uint16{443}}, {AllowLoopback: []netip.Addr{a}, Ports: []uint16{443}}} {
			if _, err := NewDialer(p); !errors.Is(err, ErrInvalidDialPolicy) {
				t.Errorf("invalid exception %s: %v", raw, err)
			}
		}
	}
	for _, p := range []DialPolicy{
		{AllowPrivate: []netip.Addr{netip.MustParseAddr("127.0.0.1")}},
		{AllowLoopback: []netip.Addr{netip.MustParseAddr("10.0.0.1")}},
		{Ports: []uint16{443, 0}},
	} {
		if _, err := NewDialer(p); !errors.Is(err, ErrInvalidDialPolicy) {
			t.Fatal("invalid policy accepted", p, err)
		}
	}
	var zero PolicyDialer
	for _, d := range []*PolicyDialer{nil, &zero} {
		if _, err := d.DialContext(context.Background(), "tcp", "8.8.8.8:443"); !errors.Is(err, ErrInvalidDialPolicy) {
			t.Fatal(err)
		}
	}
}

type policyRawDialer struct {
	remote string
	calls  []string
	nets   []string
	conns  []*policyConn
	onDial func(context.Context)
	err    error
}

func (d *policyRawDialer) DialContext(ctx context.Context, network, address string) (net.Conn, error) {
	d.calls = append(d.calls, address)
	d.nets = append(d.nets, network)
	if d.onDial != nil {
		d.onDial(ctx)
	}
	if d.err != nil {
		return nil, d.err
	}
	remote := d.remote
	if remote == "" {
		remote = address
	}
	c := &policyConn{remote: remoteAddr(remote)}
	d.conns = append(d.conns, c)
	return c, nil
}

type policyResolverFunc func(context.Context, string, string) ([]netip.Addr, error)

func (f policyResolverFunc) LookupNetIP(ctx context.Context, network, host string) ([]netip.Addr, error) {
	return f(ctx, network, host)
}

type policyConn struct {
	net.Conn
	remote net.Addr
	closed bool
}

func (c *policyConn) RemoteAddr() net.Addr { return c.remote }
func (c *policyConn) Close() error         { c.closed = true; return nil }

func TestDialPolicyLiteralAndPorts(t *testing.T) {
	ports := []uint16{3306}
	d := policyDialer(t, DialPolicy{AllowLoopback: []netip.Addr{netip.MustParseAddr("127.0.0.1")}, Ports: ports})
	ports[0] = 443
	raw := &policyRawDialer{}
	d.dialer = raw
	for _, address := range []string{"127.0.0.1:3306", "8.8.8.8:3306"} {
		conn, err := d.DialContext(context.Background(), "tcp", address)
		if err != nil {
			t.Fatal(address, err)
		}
		_ = conn.Close()
	}
	if !slices.Equal(raw.calls, []string{"127.0.0.1:3306", "8.8.8.8:3306"}) {
		t.Fatal(raw.calls)
	}
	for _, address := range []string{"127.0.0.1:443", "8.8.8.8:0", "8.8.8.8:65536", "8.8.8.8:http", "8.8.8.8:+3306", "8.8.8.8:-1", "8.8.8.8:3306\n", "8.8.8.8", ":3306", "[::ffff:8.8.8.8]:3306"} {
		if conn, err := d.DialContext(context.Background(), "tcp", address); err == nil {
			_ = conn.Close()
			t.Errorf("accepted %q", address)
		}
	}
	for _, network := range []string{"udp", "unix", "", "tcpip"} {
		if _, err := d.DialContext(context.Background(), network, "8.8.8.8:3306"); err == nil {
			t.Fatal(network)
		}
	}
	if len(raw.calls) != 2 {
		t.Fatal("dialed before rejecting invalid address/port/network", raw.calls)
	}
	for _, port := range []string{"1", "443", "65535"} {
		d = policyDialer(t, DialPolicy{})
		d.dialer = raw
		conn, err := d.DialContext(context.Background(), "tcp", "8.8.8.8:"+port)
		if err != nil {
			t.Fatal(err)
		}
		_ = conn.Close()
	}
}

func TestAttackDialPolicyDNSRebinding(t *testing.T) {
	r := newResolver()
	r.set("db.example", "10.0.0.1", "10.0.0.2")
	d := policyDialer(t, DialPolicy{AllowPrivate: []netip.Addr{netip.MustParseAddr("10.0.0.1")}, Ports: []uint16{3306}})
	raw := &policyRawDialer{}
	d.resolver, d.dialer = r, raw
	conn, err := d.DialContext(context.Background(), "tcp", "db.example:3306")
	if err != nil {
		t.Fatal(err)
	}
	_ = conn.Close()
	if _, err := d.DialContext(context.Background(), "tcp", "db.example:3306"); !errors.Is(err, ErrBlockedAddress) || !slices.Equal(raw.calls, []string{"10.0.0.1:3306"}) {
		t.Fatal("private DNS rebind accepted", raw.calls, err)
	}
	for _, answer := range []string{"8.8.8.8,10.0.0.2", "8.8.8.8,169.254.169.254", "8.8.8.8,::ffff:169.254.169.254", "8.8.8.8,fe80::1", "8.8.8.8,::1"} {
		r.set("mixed.example", answer)
		if _, err := d.DialContext(context.Background(), "tcp4", "mixed.example:3306"); !errors.Is(err, ErrBlockedAddress) || len(raw.calls) != 1 {
			t.Fatal(answer, raw.calls, err)
		}
	}
	// The resolver's slice may change after the check; literal dial targets are
	// an owned snapshot, never a second hostname resolution by net.Dialer.
	r.set("snapshot.example", "8.8.8.8,8.8.4.4")
	raw.onDial = func(context.Context) {
		r.answers["snapshot.example"][0][1] = netip.MustParseAddr("169.254.169.254")
	}
	raw.err = errors.New("first address unavailable")
	if _, err := d.DialContext(context.Background(), "tcp", "snapshot.example:3306"); err == nil {
		t.Fatal("expected failed raw dials")
	}
	if !slices.Equal(raw.calls[1:], []string{"8.8.8.8:3306", "8.8.4.4:3306"}) || r.calls["snapshot.example"] != 1 {
		t.Fatal(raw.calls, r.calls)
	}
}

func TestAttackDialPolicyConnectedPeer(t *testing.T) {
	for _, remote := range []string{"10.0.0.2:3306", "8.8.8.8:3306", "10.0.0.1:443", "169.254.169.254:3306", "[::ffff:10.0.0.1]:3306", "10.0.0.1", "unknown"} {
		d := policyDialer(t, DialPolicy{AllowPrivate: []netip.Addr{netip.MustParseAddr("10.0.0.1"), netip.MustParseAddr("10.0.0.2")}, Ports: []uint16{3306, 443}})
		raw := &policyRawDialer{remote: remote}
		d.dialer = raw
		if _, err := d.DialContext(context.Background(), "tcp", "10.0.0.1:3306"); !errors.Is(err, ErrBlockedAddress) || len(raw.conns) != 1 || !raw.conns[0].closed {
			t.Fatal(remote, err, raw.conns)
		}
	}
	d := policyDialer(t, DialPolicy{})
	if err := d.checkConnected(&policyConn{}, netip.MustParseAddrPort("8.8.8.8:443")); !errors.Is(err, ErrBlockedAddress) {
		t.Fatal(err)
	}
}

func TestDialPolicyNetworksAndResolutionFailures(t *testing.T) {
	d := policyDialer(t, DialPolicy{})
	r, raw := newResolver(), &policyRawDialer{}
	r.set("dual.example", "2606:4700:4700::1111,8.8.8.8")
	d.resolver, d.dialer = r, raw
	for i, network := range []string{"tcp4", "tcp6"} {
		conn, err := d.DialContext(context.Background(), network, "DUAL.example:443")
		if err != nil {
			t.Fatal(err)
		}
		_ = conn.Close()
		if raw.nets[i] != network {
			t.Fatal(raw.nets)
		}
	}
	if !slices.Equal(raw.calls, []string{"8.8.8.8:443", "[2606:4700:4700::1111]:443"}) {
		t.Fatal(raw.calls)
	}
	r.answers["empty.example"] = [][]netip.Addr{nil}
	r.answers["invalid.example"] = [][]netip.Addr{{{}}}
	r.answers["large.example"] = [][]netip.Addr{make([]netip.Addr, 65)}
	for _, address := range []string{"empty.example:443", "invalid.example:443", "large.example:443", "absent.example:443", "[2606:4700:4700::1111]:443"} {
		if _, err := d.DialContext(context.Background(), "tcp4", address); err == nil {
			t.Fatal(address)
		}
	}
	if len(raw.calls) != 2 {
		t.Fatal(raw.calls)
	}
}

func TestDialPolicyFallbackAndDialErrors(t *testing.T) {
	d := policyDialer(t, DialPolicy{})
	r := newResolver()
	r.set("db.example", "8.8.8.8,8.8.4.4")
	failure := errors.New("connection unavailable")
	raw := &policyRawDialer{err: failure}
	d.resolver, d.dialer = r, raw
	if _, err := d.DialContext(context.Background(), "tcp", "db.example:443"); !errors.Is(err, failure) || errors.Is(err, ErrBlockedAddress) {
		t.Fatal("network failure reported as policy refusal", err)
	}
	raw.calls = nil
	raw.onDial = func(context.Context) {
		if len(raw.calls) == 2 {
			raw.err = nil
		}
	}
	conn, err := d.DialContext(context.Background(), "tcp", "db.example:443")
	if err != nil || len(raw.calls) != 2 || len(raw.conns) != 1 {
		t.Fatal("checked second address was not tried", raw.calls, err)
	}
	_ = conn.Close()
}

func TestDialPolicyCancellationAndTimeout(t *testing.T) {
	d := policyDialer(t, DialPolicy{})
	raw := &policyRawDialer{}
	d.dialer = raw
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := d.DialContext(ctx, "tcp", "8.8.8.8:443"); !errors.Is(err, context.Canceled) || len(raw.calls) != 0 {
		t.Fatal(err, raw.calls)
	}
	ctx, cancel = context.WithCancel(context.Background())
	defer cancel()
	raw.onDial = func(ctx context.Context) {
		deadline, ok := ctx.Deadline()
		if !ok || time.Until(deadline) > DialTimeout {
			t.Error("dial deadline missing or too long")
		}
		cancel()
	}
	if _, err := d.DialContext(ctx, "tcp", "8.8.8.8:443"); !errors.Is(err, context.Canceled) || !raw.conns[0].closed {
		t.Fatal(err, raw.conns)
	}
	// Resolution and connection must see the same earlier caller deadline.
	ctx, cancel = context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	want, _ := ctx.Deadline()
	d.resolver = policyResolverFunc(func(ctx context.Context, network, host string) ([]netip.Addr, error) {
		deadline, ok := ctx.Deadline()
		if !ok || deadline != want || network != "ip" || host != "db.example" {
			t.Error("resolver did not receive bounded context", deadline, network, host)
		}
		return []netip.Addr{netip.MustParseAddr("8.8.8.8")}, nil
	})
	raw.onDial = func(ctx context.Context) {
		deadline, ok := ctx.Deadline()
		if !ok || deadline != want {
			t.Error("raw dialer lost caller deadline", deadline)
		}
	}
	conn, err := d.DialContext(ctx, "tcp", "db.example:443")
	if err != nil {
		t.Fatal(err)
	}
	_ = conn.Close()
}

func TestDialPolicyRealTCPAndConcurrentUse(t *testing.T) {
	lc := net.ListenConfig{}
	ln, err := lc.Listen(context.Background(), "tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()
	const connections = 8
	done := make(chan struct{})
	go func() {
		defer close(done)
		for range connections {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			_ = conn.Close()
		}
	}()
	ap := netip.MustParseAddrPort(ln.Addr().String())
	d := policyDialer(t, DialPolicy{AllowLoopback: []netip.Addr{ap.Addr()}, Ports: []uint16{ap.Port()}})
	var wg sync.WaitGroup
	for range connections {
		wg.Go(func() {
			conn, err := d.DialContext(context.Background(), "tcp4", ln.Addr().String())
			if err != nil {
				t.Error(err)
				return
			}
			_ = conn.Close()
		})
	}
	wg.Wait()
	_ = ln.Close()
	<-done
}

func policyClientEnv(t *testing.T, p DialPolicy) (*http.Client, *fakeResolver, *fakeDialer) {
	t.Helper()
	r, d := newResolver(), newDialer()
	guarded := policyDialer(t, p)
	guarded.resolver, guarded.dialer = r, d
	c := newPolicyClient(guarded, nil)
	t.Cleanup(c.CloseIdleConnections)
	return c, r, d
}

func TestClientWithPolicyHTTPAndGuards(t *testing.T) {
	var hits atomic.Int32
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if r.URL.Path == "/redirect" {
			w.Header().Set("Location", "http://169.254.169.254/")
			w.WriteHeader(http.StatusFound)
			return
		}
		if r.URL.Path == "/large" {
			_, _ = io.WriteString(w, strings.Repeat("x", MaxResponseBytes+1))
			return
		}
		_, _ = io.WriteString(w, "private")
	}))
	defer s.Close()
	c, r, d := policyClientEnv(t, DialPolicy{AllowPrivate: []netip.Addr{netip.MustParseAddr("10.0.0.1")}, Ports: []uint16{80}})
	r.set("db.example", "10.0.0.1")
	d.route("10.0.0.1:80", s.Listener.Addr().String())
	if body, err := get(t, c, "http://db.example/"); err != nil || body != "private" {
		t.Fatal(body, err)
	}
	if _, err := get(t, c, "http://db.example/redirect"); !errors.Is(err, ErrRedirect) || hits.Load() != 2 {
		t.Fatal(hits.Load(), err)
	}
	if _, err := get(t, c, "http://db.example/large"); !errors.Is(err, ErrResponseTooLarge) {
		t.Fatal(err)
	}
	for _, url := range []string{"http://8.8.8.8/", "http://10.0.0.2/", "http://db.example:81/", "https://user:pass@db.example/", "ftp://db.example/"} {
		if _, err := get(t, c, url); err == nil {
			t.Fatal(url)
		}
	}
	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, "http://db.example/", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Host = "other.example"
	if resp, err := c.Do(req); !errors.Is(err, ErrWrongAuthority) {
		if resp != nil {
			_ = resp.Body.Close()
		}
		t.Fatal(err)
	}
	if hits.Load() != 3 {
		t.Fatal("unsafe request reached server", hits.Load())
	}
	c.CloseIdleConnections()
	r.set("db.example", "10.0.0.2")
	if _, err := get(t, c, "http://db.example/"); !errors.Is(err, ErrBlockedAddress) || hits.Load() != 3 {
		t.Fatal("HTTP rebind bypassed policy", hits.Load(), err)
	}
}

func TestClientWithPolicyTLSAndDefaults(t *testing.T) {
	s, roots := tlsServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.TLS == nil || r.TLS.ServerName != "example.com" {
			t.Error("TLS SNI missing")
		}
		_, _ = io.WriteString(w, "secure")
	}))
	c, r, d := policyClientEnv(t, DialPolicy{AllowPrivate: []netip.Addr{netip.MustParseAddr("10.0.0.1")}, Ports: []uint16{443}})
	r.set("example.com", "8.8.8.8")
	d.route("8.8.8.8:443", s.Listener.Addr().String())
	if _, err := get(t, c, "https://example.com/"); err == nil {
		t.Fatal("untrusted certificate accepted")
	}
	tr := c.Transport.(*policyTransport)
	tr.https.TLSClientConfig.RootCAs = roots
	if body, err := get(t, c, "https://example.com/"); err != nil || body != "secure" {
		t.Fatal(body, err)
	}
	c.CloseIdleConnections()
	r.set("example.com", "10.0.0.1")
	d.route("10.0.0.1:443", s.Listener.Addr().String())
	if body, err := get(t, c, "https://example.com/"); err != nil || body != "secure" {
		t.Fatal("private HTTPS exception failed", body, err)
	}
	for _, transport := range []*http.Transport{tr.http, tr.https} {
		if transport.Proxy != nil || transport.TLSClientConfig.InsecureSkipVerify || transport.TLSClientConfig.MinVersion != tls.VersionTLS12 || transport.TLSHandshakeTimeout != TLSHandshakeTimeout || transport.ResponseHeaderTimeout != ResponseHeaderTimeout || transport.IdleConnTimeout != IdleConnTimeout || transport.MaxResponseHeaderBytes != MaxResponseHeaderBytes {
			t.Fatal("transport defaults violate safehttp limits")
		}
	}
	if c.Timeout != UnaryTimeout {
		t.Fatal(c.Timeout)
	}
}

func TestClientWithPolicyRealLoopbackAndEnvironment(t *testing.T) {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "direct") }))
	defer s.Close()
	for _, name := range []string{"HTTP_PROXY", "HTTPS_PROXY", "ALL_PROXY", "http_proxy", "https_proxy", "all_proxy"} {
		t.Setenv(name, "http://127.0.0.1:1")
	}
	ap := netip.MustParseAddrPort(s.Listener.Addr().String())
	c := NewClientWithPolicy(DialPolicy{AllowLoopback: []netip.Addr{ap.Addr()}, Ports: []uint16{ap.Port()}})
	defer c.CloseIdleConnections()
	if body, err := get(t, c, s.URL); err != nil || body != "direct" {
		t.Fatal(body, err)
	}
	invalid := NewClientWithPolicy(DialPolicy{Ports: []uint16{0}})
	defer invalid.CloseIdleConnections()
	if _, err := get(t, invalid, s.URL); !errors.Is(err, ErrInvalidDialPolicy) {
		t.Fatal(err)
	}
}
