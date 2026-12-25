package safehttp

import (
	"bufio"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"errors"
	"fmt"
	"io"
	"log"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

// testCA returns a pool with a fresh CA and a leaf for hosts signed by it.
// The validity window starts in 1990 so the leaf also verifies inside a
// synctest bubble, whose clock starts in 2000.
func testCA(t *testing.T, hosts ...string) (*x509.CertPool, tls.Certificate) {
	t.Helper()
	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	notBefore, notAfter := time.Date(1990, 1, 1, 0, 0, 0, 0, time.UTC), time.Date(2200, 1, 1, 0, 0, 0, 0, time.UTC)
	ca := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "safehttp test CA"},
		NotBefore: notBefore, NotAfter: notAfter, IsCA: true, BasicConstraintsValid: true,
		KeyUsage: x509.KeyUsageCertSign,
	}
	caDER, err := x509.CreateCertificate(rand.Reader, ca, ca, &caKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	caCert, err := x509.ParseCertificate(caDER)
	if err != nil {
		t.Fatal(err)
	}
	leafKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	leaf := &x509.Certificate{
		SerialNumber: big.NewInt(2), Subject: pkix.Name{CommonName: hosts[0]},
		NotBefore: notBefore, NotAfter: notAfter, KeyUsage: x509.KeyUsageDigitalSignature,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	for _, h := range hosts {
		if ip := net.ParseIP(h); ip != nil {
			leaf.IPAddresses = append(leaf.IPAddresses, ip)
		} else {
			leaf.DNSNames = append(leaf.DNSNames, h)
		}
	}
	leafDER, err := x509.CreateCertificate(rand.Reader, leaf, caCert, &leafKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	pool.AddCert(caCert)
	return pool, tls.Certificate{Certificate: [][]byte{leafDER}, PrivateKey: leafKey}
}

func mustPolicyClient(t *testing.T, d *PolicyDialer, o PolicyClientOptions) *http.Client {
	t.Helper()
	c, err := newHTTPSPolicyClient(d, o)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.CloseIdleConnections)
	return c
}

// AC 1: private CA on an allowed loopback address and port; verification on.
func TestPolicyClientRootCAsRealLoopback(t *testing.T) {
	pool, cert := testCA(t, "127.0.0.1")
	otherPool, _ := testCA(t, "127.0.0.1")
	s := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "idp")
	}))
	s.TLS = &tls.Config{Certificates: []tls.Certificate{cert}}
	s.Config.ErrorLog = log.New(io.Discard, "", 0) // expected handshake failures
	s.StartTLS()
	defer s.Close()
	for _, name := range []string{"HTTP_PROXY", "HTTPS_PROXY", "ALL_PROXY", "http_proxy", "https_proxy", "all_proxy"} {
		t.Setenv(name, "http://127.0.0.1:1")
	}
	ap := netip.MustParseAddrPort(s.Listener.Addr().String())
	p := DialPolicy{AllowLoopback: []netip.Addr{ap.Addr()}, Ports: []uint16{ap.Port()}}
	client := func(o PolicyClientOptions) *http.Client {
		c, err := NewPolicyClient(p, o)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(c.CloseIdleConnections)
		return c
	}
	c := client(PolicyClientOptions{RootCAs: pool})
	if body, err := get(t, c, s.URL); err != nil || body != "idp" {
		t.Fatal(body, err)
	}
	for name, o := range map[string]PolicyClientOptions{"system roots": {}, "other CA": {RootCAs: otherPool}} {
		var verify *tls.CertificateVerificationError
		if _, err := get(t, client(o), s.URL); !errors.As(err, &verify) {
			t.Errorf("%s: err = %v, want unknown authority", name, err)
		}
	}
	tr := c.Transport.(*httpsPolicyTransport)
	if tr.next == http.DefaultTransport || tr.next.Proxy != nil || tr.next.TLSClientConfig.InsecureSkipVerify ||
		tr.next.TLSClientConfig.RootCAs != pool || tr.next.TLSClientConfig.MinVersion != tls.VersionTLS12 ||
		tr.next.TLSHandshakeTimeout != TLSHandshakeTimeout || tr.next.ResponseHeaderTimeout != ResponseHeaderTimeout ||
		tr.next.MaxResponseHeaderBytes != MaxResponseHeaderBytes || tr.next.IdleConnTimeout != IdleConnTimeout {
		t.Fatal("transport violates safehttp defaults")
	}
	if c.Timeout != UnaryTimeout || tr.limit != MaxResponseBytes {
		t.Fatal("zero options did not select documented defaults", c.Timeout, tr.limit)
	}
	// The same server is unreachable without the exact exception or port.
	for _, other := range []DialPolicy{{Ports: []uint16{ap.Port()}}, {AllowLoopback: []netip.Addr{ap.Addr()}, Ports: []uint16{ap.Port() + 1}}} {
		oc, err := NewPolicyClient(other, PolicyClientOptions{RootCAs: pool})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := get(t, oc, s.URL); !errors.Is(err, ErrBlockedAddress) {
			t.Errorf("policy %+v: err = %v, want ErrBlockedAddress", other, err)
		}
		oc.CloseIdleConnections()
	}
}

type redirectEnv struct {
	client   *http.Client
	resolver *fakeResolver
	dialer   *fakeDialer
	hits     *atomic.Int32
	location atomic.Value // string: the target of /to, /close, /307 and /308
	mu       sync.Mutex
	seen     []seenRequest // every request the server answered
	srv      string        // real listener address behind the fake dialer
	pool     *x509.CertPool

	// beforeAnswer, when set, runs in the handler after a request is recorded
	// and before it is answered.
	beforeAnswer atomic.Pointer[func(*http.Request)]
}

type seenRequest struct {
	host, method, path, body, authorization, cookie, referer string
}

func (e *redirectEnv) requests() []seenRequest {
	e.mu.Lock()
	defer e.mu.Unlock()
	return slices.Clone(e.seen)
}

// newRedirectEnv serves *.example.com through the fake dialer: idp.example.com
// resolves to the private exception 10.0.0.1, port 443 only.
//
//	/hop/N   redirects to /hop/N-1 until N = 0
//	/to      redirects to location
//	/close   redirects to location and closes the connection (HTTP/2: GOAWAY)
//	/307, /308 redirect to location with that status
func newRedirectEnv(t *testing.T, maxRedirects int) *redirectEnv {
	t.Helper()
	e := newRedirectServer(t)
	d := policyDialer(t, DialPolicy{AllowPrivate: []netip.Addr{netip.MustParseAddr("10.0.0.1")}, Ports: []uint16{443}})
	d.resolver, d.dialer = e.resolver, e.dialer
	e.client = mustPolicyClient(t, d, PolicyClientOptions{RootCAs: e.pool, MaxRedirects: maxRedirects})
	return e
}

func newRedirectServer(t *testing.T) *redirectEnv {
	t.Helper()
	e := &redirectEnv{resolver: newResolver(), dialer: newDialer(), hits: new(atomic.Int32)}
	s, pool := tlsServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		e.hits.Add(1)
		body, _ := io.ReadAll(io.LimitReader(r.Body, 1<<10))
		e.mu.Lock()
		e.seen = append(e.seen, seenRequest{
			host: r.Host, method: r.Method, path: r.URL.Path, body: string(body),
			authorization: r.Header.Get("Authorization"), cookie: r.Header.Get("Cookie"), referer: r.Header.Get("Referer"),
		})
		e.mu.Unlock()
		if f := e.beforeAnswer.Load(); f != nil {
			(*f)(r)
		}
		switch {
		case r.URL.Path == "/307":
			http.Redirect(w, r, e.location.Load().(string), http.StatusTemporaryRedirect)
		case r.URL.Path == "/308":
			http.Redirect(w, r, e.location.Load().(string), http.StatusPermanentRedirect)
		case strings.HasPrefix(r.URL.Path, "/hop/"):
			n, _ := strconv.Atoi(strings.TrimPrefix(r.URL.Path, "/hop/"))
			if n == 0 {
				_, _ = io.WriteString(w, "done")
				return
			}
			http.Redirect(w, r, fmt.Sprintf("/hop/%d", n-1), http.StatusFound)
		case r.URL.Path == "/close":
			w.Header().Set("Connection", "close")
			http.Redirect(w, r, e.location.Load().(string), http.StatusFound)
		case r.URL.Path == "/to":
			http.Redirect(w, r, e.location.Load().(string), http.StatusFound)
		default:
			_, _ = io.WriteString(w, "ok")
		}
	}))
	e.srv, e.pool = s.Listener.Addr().String(), pool
	e.resolver.set("idp.example.com", "10.0.0.1")
	e.dialer.route("10.0.0.1:443", e.srv)
	return e
}

// AC 2: exactly up to MaxRedirects hops.
func TestPolicyClientRedirectLimit(t *testing.T) {
	for _, limit := range []int{0, 1, 3, MaxRedirectsLimit} {
		e := newRedirectEnv(t, limit)
		if body, err := get(t, e.client, fmt.Sprintf("https://idp.example.com/hop/%d", limit)); err != nil || body != "done" {
			t.Fatalf("limit %d: %q %v", limit, body, err)
		}
		if int(e.hits.Load()) != limit+1 {
			t.Fatalf("limit %d: %d hits", limit, e.hits.Load())
		}
		e.hits.Store(0)
		if _, err := get(t, e.client, fmt.Sprintf("https://idp.example.com/hop/%d", limit+1)); !errors.Is(err, ErrRedirect) {
			t.Fatalf("limit %d: err = %v, want ErrRedirect", limit, err)
		}
		if int(e.hits.Load()) != limit+1 {
			t.Fatalf("limit %d: hop beyond the limit was sent (%d hits)", limit, e.hits.Load())
		}
	}
}

// AC 2 / T-B12: a hop outside the policy fails before it reaches anything.
func TestAttackPolicyClientRedirectTargets(t *testing.T) {
	e := newRedirectEnv(t, 3)
	e.resolver.set("meta.example.com", "169.254.169.254")
	e.resolver.set("lan.example.com", "10.0.0.9")
	e.resolver.set("mixed.example.com", "8.8.8.8,10.0.0.9")
	e.resolver.set("local.example.com", "127.0.0.1")
	for _, tc := range []struct {
		target string
		want   error
	}{
		{"http://idp.example.com/", ErrRedirect},
		{"http://10.0.0.1:443/", ErrRedirect},
		{"https://user:pw@idp.example.com/", ErrRedirect},
		{"https://idp.example.com:8443/", ErrBlockedAddress},
		{"https://idp.example.com:80/", ErrBlockedAddress},
		{"https://169.254.169.254/", ErrBlockedAddress},
		{"https://[fd00:ec2::254]/", ErrBlockedAddress},
		{"https://[::ffff:10.0.0.1]/", ErrBlockedAddress},
		{"https://0.0.0.0/", ErrBlockedAddress},
		{"https://10.0.0.2/", ErrBlockedAddress},
		{"https://127.0.0.1/", ErrBlockedAddress},
		{"https://meta.example.com/", ErrBlockedAddress},
		{"https://lan.example.com/", ErrBlockedAddress},
		{"https://mixed.example.com/", ErrBlockedAddress},
		{"https://local.example.com/", ErrBlockedAddress},
	} {
		before := e.hits.Load()
		e.location.Store(tc.target)
		_, err := get(t, e.client, "https://idp.example.com/to")
		if !errors.Is(err, tc.want) {
			t.Errorf("redirect to %s: err = %v, want %v", tc.target, err, tc.want)
		}
		if e.hits.Load() != before+1 {
			t.Errorf("redirect to %s reached the server", tc.target)
		}
	}
	for _, d := range e.dialer.dials() {
		if d != "10.0.0.1:443" {
			t.Fatalf("dialed %q outside the policy", d)
		}
	}
}

// AC 2: every hop is dialed through the policy, and a host whose DNS answer
// changes between hops is checked again.
func TestAttackPolicyClientRebindingBetweenHops(t *testing.T) {
	e := newRedirectEnv(t, 3)
	srv := e.srv
	// A public hop is allowed and dialed through the policy.
	e.resolver.set("public.example.com", "8.8.8.8")
	e.dialer.route("8.8.8.8:443", srv)
	e.location.Store("https://public.example.com/")
	if body, err := get(t, e.client, "https://idp.example.com/to"); err != nil || body != "ok" {
		t.Fatal(body, err)
	}
	if lookups(e.resolver, "public.example.com") != 1 || !slices.Contains(e.dialer.dials(), "8.8.8.8:443") {
		t.Fatal("public hop not resolved and dialed through the policy", e.dialer.dials())
	}
	// A fresh client per address: no connection or dial of an earlier case
	// can serve or resolve this one.
	for _, rebound := range []string{"10.0.0.2", "169.254.169.254", "127.0.0.1"} {
		t.Run(rebound, func(t *testing.T) {
			rebindBetweenHops(t, newRedirectEnv(t, 3), rebound, 1)
		})
	}
}

// TASK-0494: net/http does not tie a dial to one request. A dial keeps
// running when its request stops waiting for it, for later requests. In CI
// the first hop was handed a dead pooled HTTP/2 connection while its own dial
// ran, so it dialed again: the abandoned dial took the answer a scripted
// resolver held for the first hop, and the hop got the rebound address. Here
// an earlier request is canceled while its dial is held after the lookup; the
// extra lookup must not change what the policy decides.
func TestAttackPolicyClientRebindingWithDetachedDial(t *testing.T) {
	e := newRedirectEnv(t, 3)
	e.resolver.set("rebind.example.com", "10.0.0.1")
	entered, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	e.dialer.setGate(func(string) error {
		held := false
		once.Do(func() { held = true; close(entered) })
		if !held {
			return nil
		}
		<-release
		return errors.New("held dial released")
	})
	defer close(release)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://rebind.example.com/", nil)
		if err == nil {
			var resp *http.Response
			if resp, err = e.client.Do(req); err == nil {
				_ = resp.Body.Close()
			}
		}
		done <- err
	}()
	select {
	case <-entered:
	case err := <-done:
		t.Fatalf("earlier request ended before its dial was held: %v", err)
	}
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("earlier request: err = %v, want context.Canceled", err)
	}
	// The held dial and the first hop each resolved the exception.
	rebindBetweenHops(t, e, "169.254.169.254", 2)
}

// rebindBetweenHops requests https://rebind.example.com/close, which closes
// its connection (HTTP/2: GOAWAY) and redirects to /hop/0 on the same host.
// The name resolves to the exception 10.0.0.1 until the server answers the
// first hop and to rebound from then on, so the second hop must be resolved
// and checked again. The change is tied to the hop, not to a lookup count:
// net/http may dial a host more than once per request (see
// TestAttackPolicyClientRebindingWithDetachedDial), so only the lookups
// before the first answer have a fixed count. wantFirst is that count.
func rebindBetweenHops(t *testing.T, e *redirectEnv, rebound string, wantFirst int) {
	t.Helper()
	const host = "rebind.example.com"
	e.resolver.set(host, "10.0.0.1")
	var rebinds atomic.Int32
	var first atomic.Int64
	rebind := func(r *http.Request) {
		if r.Host == host && r.URL.Path == "/close" {
			rebinds.Add(1)
			first.Store(int64(e.resolver.rebind(host, rebound)))
		}
	}
	e.beforeAnswer.Store(&rebind)
	e.location.Store("/hop/0")
	_, err := get(t, e.client, "https://"+host+"/close")
	var hopErr *url.Error
	if !errors.Is(err, ErrBlockedAddress) || !errors.As(err, &hopErr) || hopErr.URL != "https://"+host+"/hop/0" ||
		!strings.Contains(err.Error(), " "+rebound+" ") {
		t.Fatalf("rebind to %s: err = %v, want ErrBlockedAddress for %s on /hop/0", rebound, err, rebound)
	}
	if seen := e.requests(); len(seen) != 1 || seen[0].host != host || seen[0].path != "/close" || rebinds.Load() != 1 {
		t.Fatalf("rebind to %s: server answered %+v, want only the first hop", rebound, seen)
	}
	if n := first.Load(); n != int64(wantFirst) {
		t.Fatalf("rebind to %s: %d lookups before the first answer, want %d", rebound, n, wantFirst)
	}
	if lookups(e.resolver, host) == 0 {
		t.Fatalf("rebind to %s: second hop was not resolved again", rebound)
	}
	for _, d := range e.dialer.dials() {
		if d != "10.0.0.1:443" {
			t.Fatalf("rebind to %s: dialed %s outside the policy", rebound, d)
		}
	}
}

func lookups(r *fakeResolver, host string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.calls[host]
}

// AC 3: plain http and other unsafe requests fail before any lookup; a
// policy NewDialer rejects and invalid options fail construction.
func TestAttackPolicyClientRefusesBeforeLookup(t *testing.T) {
	e := newRedirectEnv(t, 3)
	e.resolver.set("idp.example.com", "10.0.0.1")
	do := func(method, url string, edit func(*http.Request)) error {
		req, err := http.NewRequestWithContext(context.Background(), method, url, nil)
		if err != nil {
			t.Fatal(err)
		}
		if edit != nil {
			edit(req)
		}
		resp, err := e.client.Do(req)
		if err == nil {
			_ = resp.Body.Close()
		}
		return err
	}
	for name, err := range map[string]error{
		"http":       do(http.MethodGet, "http://idp.example.com/", nil),
		"http IP":    do(http.MethodGet, "http://10.0.0.1:443/", nil),
		"ftp":        do(http.MethodGet, "ftp://idp.example.com/", nil),
		"user info":  do(http.MethodGet, "https://user:pw@idp.example.com/", nil),
		"host":       do(http.MethodGet, "https://idp.example.com/", func(r *http.Request) { r.Host = "admin.internal" }),
		"host port":  do(http.MethodGet, "https://idp.example.com/", func(r *http.Request) { r.Host = "idp.example.com:8443" }),
		"connect":    do(http.MethodConnect, "https://idp.example.com/", nil),
		"upgrade":    do(http.MethodGet, "https://idp.example.com/", func(r *http.Request) { r.Header.Set("Upgrade", "websocket") }),
		"opaque URL": do(http.MethodGet, "https://idp.example.com/", func(r *http.Request) { r.URL.Opaque = "//other.example/" }),
	} {
		if !errors.Is(err, ErrWrongAuthority) {
			t.Errorf("%s: err = %v, want ErrWrongAuthority", name, err)
		}
	}
	if n := lookups(e.resolver, "idp.example.com"); n != 0 || len(e.dialer.dials()) != 0 || e.hits.Load() != 0 {
		t.Fatalf("refused requests reached DNS (%d), the dialer (%v) or the server (%d)", n, e.dialer.dials(), e.hits.Load())
	}
	for _, p := range []DialPolicy{
		{Ports: []uint16{0}},
		{AllowPrivate: []netip.Addr{netip.MustParseAddr("10.0.0.1")}},
		{AllowPrivate: []netip.Addr{netip.MustParseAddr("169.254.169.254")}, Ports: []uint16{443}},
		{AllowPrivate: []netip.Addr{netip.MustParseAddr("::ffff:10.0.0.1")}, Ports: []uint16{443}},
		{AllowLoopback: []netip.Addr{netip.MustParseAddr("0.0.0.0")}, Ports: []uint16{443}},
		{AllowLoopback: []netip.Addr{netip.MustParseAddr("fe80::1")}, Ports: []uint16{443}},
		{Deny: []netip.AddrPort{{}}},
		{ProtectedAddresses: []netip.Addr{netip.MustParseAddr("8.8.8.8")}},
	} {
		if c, err := NewPolicyClient(p, PolicyClientOptions{}); c != nil || !errors.Is(err, ErrInvalidDialPolicy) {
			t.Errorf("policy %+v: client %v, err = %v", p, c, err)
		}
	}
}

// S-07: the bounds are mandatory and never exceed the safehttp limits.
func TestAttackPolicyClientOptionBounds(t *testing.T) {
	for _, o := range []PolicyClientOptions{
		{MaxRedirects: -1}, {MaxRedirects: MaxRedirectsLimit + 1},
		{Timeout: -time.Nanosecond}, {Timeout: UnaryTimeout + time.Nanosecond},
		{MaxResponseBytes: -1}, {MaxResponseBytes: MaxResponseBytes + 1},
	} {
		if c, err := NewPolicyClient(DialPolicy{}, o); c != nil || !errors.Is(err, ErrInvalidPolicyClientOptions) {
			t.Errorf("options %+v: client %v, err = %v", o, c, err)
		}
	}
	c, err := NewPolicyClient(DialPolicy{}, PolicyClientOptions{MaxRedirects: 3, Timeout: 10 * time.Second, MaxResponseBytes: 256 << 10})
	if err != nil {
		t.Fatal(err)
	}
	if c.Timeout != 10*time.Second || c.Transport.(*httpsPolicyTransport).limit != 256<<10 {
		t.Fatal("explicit options not applied", c.Timeout)
	}
}

// AC 4: a larger body fails with ErrResponseTooLarge, never silently cut.
func TestPolicyClientResponseBound(t *testing.T) {
	s, pool := tlsServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n, _ := strconv.Atoi(strings.TrimPrefix(r.URL.Path, "/"))
		_, _ = io.WriteString(w, strings.Repeat("x", n))
	}))
	// The bound sits in the transport, so a library that reads the body
	// itself is bound too: get uses io.ReadAll, as go-oidc does for the JWKS
	// (D57: 256 KiB).
	for _, tc := range []struct {
		limit, max int64
	}{{16, 16}, {256 << 10, 256 << 10}, {0, MaxResponseBytes}} {
		r, raw := newResolver(), newDialer()
		r.set("idp.example.com", "8.8.8.8")
		raw.route("8.8.8.8:443", s.Listener.Addr().String())
		d := policyDialer(t, DialPolicy{})
		d.resolver, d.dialer = r, raw
		c := mustPolicyClient(t, d, PolicyClientOptions{RootCAs: pool, MaxResponseBytes: tc.limit})
		if body, err := get(t, c, fmt.Sprintf("https://idp.example.com/%d", tc.max)); err != nil || int64(len(body)) != tc.max {
			t.Fatalf("limit %d: body at the bound: %d bytes, %v", tc.limit, len(body), err)
		}
		body, err := get(t, c, fmt.Sprintf("https://idp.example.com/%d", tc.max+1))
		if !errors.Is(err, ErrResponseTooLarge) || int64(len(body)) > tc.max {
			t.Fatalf("limit %d: body over the bound: %d bytes, %v", tc.limit, len(body), err)
		}
	}
}

// pipeDialer serves each dial with serve over an in-memory TLS connection,
// so the whole exchange runs on the synctest clock. The connection stays
// open until the client closes it.
type pipeDialer struct {
	cert  tls.Certificate
	serve func(conn *tls.Conn, req *http.Request, closed <-chan struct{})
}

func (p *pipeDialer) DialContext(_ context.Context, _, address string) (net.Conn, error) {
	client, server := net.Pipe()
	go func() {
		defer func() { _ = server.Close() }()
		conn := tls.Server(server, &tls.Config{Certificates: []tls.Certificate{p.cert}, NextProtos: []string{"http/1.1"}})
		br := bufio.NewReader(conn)
		req, err := http.ReadRequest(br)
		if err != nil {
			return
		}
		// Drain until the client closes, as a kernel socket buffer would:
		// an unbuffered pipe would otherwise block the client's TLS
		// close_notify until the server reads again.
		closed := make(chan struct{})
		go func() {
			defer close(closed)
			_, _ = io.Copy(io.Discard, br)
		}()
		p.serve(conn, req, closed)
		<-closed
	}()
	return &remoteConn{Conn: client, remote: remoteAddr(address)}, nil
}

// AC 4: the timeout bounds the whole request: headers, body and redirects.
func TestPolicyClientTimeoutBoundsWholeRequest(t *testing.T) {
	pool, cert := testCA(t, "idp.example.com")
	const timeout = 2 * time.Second
	for name, serve := range map[string]func(*tls.Conn, *http.Request, <-chan struct{}){
		"no headers": func(*tls.Conn, *http.Request, <-chan struct{}) {},
		"stalled body": func(conn *tls.Conn, _ *http.Request, _ <-chan struct{}) {
			_, _ = io.WriteString(conn, "HTTP/1.1 200 OK\r\nContent-Length: 100\r\n\r\npartial")
		},
		"slow redirects": func(conn *tls.Conn, req *http.Request, closed <-chan struct{}) {
			// Each hop answers after 900 ms: the third hop starts at 1.8 s
			// and exceeds the total budget although each hop alone is fast.
			select {
			case <-time.After(900 * time.Millisecond):
			case <-closed:
				return
			}
			_, _ = io.WriteString(conn, "HTTP/1.1 302 Found\r\nLocation: "+req.URL.Path+"x\r\nContent-Length: 0\r\nConnection: close\r\n\r\n")
		},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := newResolver()
				r.set("idp.example.com", "8.8.8.8")
				d := policyDialer(t, DialPolicy{})
				d.resolver, d.dialer = r, &pipeDialer{cert: cert, serve: serve}
				c := mustPolicyClient(t, d, PolicyClientOptions{RootCAs: pool, MaxRedirects: MaxRedirectsLimit, Timeout: timeout})
				start := time.Now()
				_, err := get(t, c, "https://idp.example.com/")
				var ne net.Error
				if !errors.As(err, &ne) || !ne.Timeout() {
					t.Fatalf("err = %v, want timeout", err)
				}
				if elapsed := time.Since(start); elapsed != timeout {
					t.Fatalf("request ended after %s, want %s", elapsed, timeout)
				}
				c.CloseIdleConnections()
			})
		})
	}
}

func send(t *testing.T, c *http.Client, method, url, body string, header http.Header) (string, error) {
	t.Helper()
	var r io.Reader
	if body != "" {
		r = strings.NewReader(body)
	}
	req, err := http.NewRequestWithContext(context.Background(), method, url, r)
	if err != nil {
		t.Fatal(err)
	}
	for k, v := range header {
		req.Header[k] = v
	}
	resp, err := c.Do(req)
	if err != nil {
		return "", err
	}
	defer func() { _ = resp.Body.Close() }()
	b, err := io.ReadAll(resp.Body)
	return string(b), err
}

// Review M1: a redirect never resends a method, a body or credentials to
// another authority, and never sends a Referer.
func TestAttackPolicyClientRedirectResendsNothing(t *testing.T) {
	e := newRedirectEnv(t, 3)
	e.resolver.set("public.example.com", "8.8.8.8")
	e.resolver.set("sub.idp.example.com", "10.0.0.1")
	e.dialer.route("8.8.8.8:443", e.srv)
	const secret = "client_secret=s3cret&code=one-time"
	form := http.Header{"Content-Type": {"application/x-www-form-urlencoded"}}
	for _, status := range []string{"307", "308"} {
		for _, target := range []string{"https://public.example.com/", "/hop/0"} {
			e.location.Store(target)
			if _, err := send(t, e.client, http.MethodPost, "https://idp.example.com/"+status, secret, form); !errors.Is(err, ErrRedirect) {
				t.Errorf("POST %s to %s: err = %v, want ErrRedirect", status, target, err)
			}
		}
	}
	// 302/303 turn a POST into a body-less GET; that hop is allowed.
	e.location.Store("/hop/0")
	if body, err := send(t, e.client, http.MethodPost, "https://idp.example.com/to", secret, form); err != nil || body != "done" {
		t.Fatal(body, err)
	}
	for name, header := range map[string]http.Header{
		"authorization": {"Authorization": {"Bearer token"}},
		"cookie":        {"Cookie": {"sid=1"}},
		"proxy auth":    {"Proxy-Authorization": {"Basic eDp5"}},
	} {
		// Go copies these to a subdomain and to another port of the same
		// host; both are other authorities.
		for _, target := range []string{"https://sub.idp.example.com/", "https://idp.example.com:8443/"} {
			e.location.Store(target)
			if _, err := send(t, e.client, http.MethodGet, "https://idp.example.com/to", "", header); !errors.Is(err, ErrRedirect) {
				t.Errorf("%s to %s: err = %v, want ErrRedirect", name, target, err)
			}
		}
	}
	// Same authority keeps the credentials; another domain gets the hop only
	// because Go strips them there.
	e.location.Store("/hop/0")
	if body, err := send(t, e.client, http.MethodGet, "https://idp.example.com/to", "", http.Header{"Authorization": {"Bearer token"}}); err != nil || body != "done" {
		t.Fatal(body, err)
	}
	e.location.Store("https://public.example.com/landing")
	if body, err := send(t, e.client, http.MethodGet, "https://idp.example.com/to?state=x", "", http.Header{"Authorization": {"Bearer token"}, "Cookie": {"sid=1"}}); err != nil || body != "ok" {
		t.Fatal(body, err)
	}
	var sameHostAuth bool
	for _, r := range e.requests() {
		switch {
		case r.host == "sub.idp.example.com" || strings.HasSuffix(r.host, ":8443"):
			t.Errorf("refused hop reached the server: %+v", r)
		case r.host == "public.example.com" && (r.method != http.MethodGet || r.body != "" || r.authorization != "" || r.cookie != ""):
			t.Errorf("cross-host hop carried method, body or credentials: %+v", r)
		case r.path != "/307" && r.path != "/308" && r.path != "/to" && r.body != "":
			t.Errorf("redirect resent the body: %+v", r)
		case r.path == "/hop/0" && r.authorization == "Bearer token":
			sameHostAuth = true
		}
		if r.referer != "" {
			t.Errorf("hop sent Referer %q", r.referer)
		}
	}
	if !sameHostAuth {
		t.Error("same-authority hop lost its Authorization header")
	}
}

// Review L3: a redirect onto a protected or denied tuple is refused before
// it is dialed (D78: the panel's own public address).
func TestAttackPolicyClientRedirectOntoDenyTuple(t *testing.T) {
	e := newRedirectServer(t)
	p := DialPolicy{
		AllowPrivate:       []netip.Addr{netip.MustParseAddr("10.0.0.1")},
		Ports:              []uint16{443},
		Deny:               []netip.AddrPort{netip.MustParseAddrPort("0.0.0.0:443"), netip.MustParseAddrPort("1.1.1.1:443")},
		ProtectedAddresses: []netip.Addr{netip.MustParseAddr("8.8.8.8")},
	}
	d, err := newPolicyDialer(p, func() ([]net.Addr, error) {
		return []net.Addr{remoteAddr("127.0.0.1/8"), remoteAddr("::1/128"), remoteAddr("192.168.77.7/24")}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	d.resolver, d.dialer = e.resolver, e.dialer
	c := mustPolicyClient(t, d, PolicyClientOptions{RootCAs: e.pool, MaxRedirects: 3})
	e.resolver.set("panel.example.com", "8.8.8.8")
	e.resolver.set("deny.example.com", "1.1.1.1")
	e.resolver.set("public.example.com", "8.8.4.4")
	for _, real := range []string{"8.8.8.8:443", "1.1.1.1:443", "8.8.4.4:443", "192.168.77.7:443"} {
		e.dialer.route(real, e.srv) // reachable if the policy let it through
	}
	for _, target := range []string{
		"https://panel.example.com/", "https://8.8.8.8/", "https://deny.example.com/", "https://1.1.1.1/",
		"https://127.0.0.2/", "https://[::1]/", "https://192.168.77.7/",
	} {
		e.location.Store(target)
		if _, err := get(t, c, "https://idp.example.com/to"); !errors.Is(err, ErrBlockedAddress) {
			t.Errorf("redirect to %s: err = %v, want ErrBlockedAddress", target, err)
		}
	}
	for _, dialed := range e.dialer.dials() {
		if dialed != "10.0.0.1:443" {
			t.Fatalf("dialed protected tuple %s", dialed)
		}
	}
	e.location.Store("https://public.example.com/")
	if body, err := get(t, c, "https://idp.example.com/to"); err != nil || body != "ok" {
		t.Fatal("public hop under the same policy failed", body, err)
	}
}
