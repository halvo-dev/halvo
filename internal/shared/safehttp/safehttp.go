// Package safehttp is the one outbound HTTP client of Halvo (AGENTS.md §6,
// SPEC-0001 § Outbound HTTP policy, D-NET-02).
//
// New builds a client for exactly one configured authority (scheme, host and
// port), as NodeLink and enrollment need it: requests to any other authority
// fail before dialing; only https, except plain HTTP / HTTP/2 cleartext in
// dev mode to a loopback authority; every resolved address is checked in the
// dialer and the client dials exactly the checked address, so a DNS answer
// that changes between check and dial cannot redirect it; link-local,
// multicast, unspecified and reserved addresses (also IPv4-mapped) are always
// blocked; loopback only in dev mode; no redirects; no proxy from the
// environment; TLS verification always on.
//
// NewPublic builds the stricter "public unicast only" client of D-NET-02 for
// later callers such as webhooks and egg URLs.
//
// Neither has a bypass. Neither reads or changes http.DefaultTransport or any
// other process-wide setting.
package safehttp

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// Limits from SPEC-0001 § Limits.
const (
	DialTimeout            = 10 * time.Second
	TLSHandshakeTimeout    = 10 * time.Second
	ResponseHeaderTimeout  = 30 * time.Second
	UnaryTimeout           = 60 * time.Second
	MaxResponseBytes       = 1 << 20
	MaxResponseHeaderBytes = 64 << 10
	IdleConnTimeout        = 90 * time.Second
	// MaxRedirectsLimit bounds PublicConfig.MaxRedirects (D-NET-02).
	MaxRedirectsLimit = 10
)

var (
	// ErrWrongAuthority matches requests to an authority other than the
	// configured one. They fail before any DNS lookup or dial.
	ErrWrongAuthority = errors.New("safehttp: request to another authority")
	// ErrRedirect matches responses that ask for a redirect the client may
	// not follow.
	ErrRedirect = errors.New("safehttp: redirect not followed")
	// ErrResponseTooLarge matches unary response bodies over MaxResponseBytes.
	ErrResponseTooLarge = errors.New("safehttp: response body too large")
)

// Resolver resolves host names. *net.Resolver implements it.
type Resolver interface {
	LookupNetIP(ctx context.Context, network, host string) ([]netip.Addr, error)
}

// Dialer opens TCP connections. *net.Dialer implements it. The client passes
// it only literal, already checked "ip:port" addresses.
type Dialer interface {
	DialContext(ctx context.Context, network, address string) (net.Conn, error)
}

// Config configures a client for one authority.
type Config struct {
	// Authority is the base URL: scheme://host[:port], without user info,
	// path, query or fragment. For the daemon it is the panel URL from
	// --panel or node.json.
	Authority string
	// Dev allows plain HTTP / HTTP/2 cleartext to a loopback authority and
	// loopback addresses in general. It changes nothing else.
	Dev bool
	// RootCAs replaces the system roots, for example for a private CA. Nil
	// uses the system roots. Verification is always on.
	RootCAs *x509.CertPool
	// Resolver and Dialer default to net.DefaultResolver and a net.Dialer
	// with DialTimeout. Tests inject fakes.
	Resolver Resolver
	Dialer   Dialer
}

// PublicConfig configures a "public unicast only" client (D-NET-02).
type PublicConfig struct {
	RootCAs  *x509.CertPool
	Resolver Resolver
	Dialer   Dialer
	// MaxRedirects is the number of redirects the client follows, 0 to
	// MaxRedirectsLimit. Every hop must be https and is checked again in the
	// dialer.
	MaxRedirects int
}

// Doer sends requests through one guarded http.Client. It exposes no
// settings: no caller can replace the transport, timeout or redirect policy
// and so widen the policy for every other user of the same Client
// (TASK-0012 security review, S2). It satisfies connecthttp.HTTPClient.
type Doer struct {
	c *http.Client
}

// Do sends req. See http.Client.Do.
func (d Doer) Do(req *http.Request) (*http.Response, error) {
	if d.c == nil {
		return nil, errors.New("safehttp: zero Doer")
	}
	return d.c.Do(req)
}

// Client holds the guarded transport and its two http.Client views.
type Client struct {
	target    *authority // nil in public mode
	base      string
	transport *http.Transport
	unary     *http.Client
	stream    *http.Client
}

type authority struct {
	scheme string
	host   string // lowercase host name or IP literal, without brackets
	port   string
}

func (a *authority) String() string {
	return a.scheme + "://" + net.JoinHostPort(a.host, a.port)
}

// New returns a client for exactly cfg.Authority.
func New(cfg Config) (*Client, error) {
	a, err := parseAuthority(cfg.Authority)
	if err != nil {
		return nil, err
	}
	p := policy{loopback: cfg.Dev}
	switch a.scheme {
	case "https":
	case "http":
		if !cfg.Dev {
			return nil, errors.New("safehttp: plain http is only allowed in dev mode")
		}
		if !loopbackHost(a.host) {
			return nil, errors.New("safehttp: plain http is only allowed to a loopback authority")
		}
		p.onlyLoopback = true
	default:
		return nil, fmt.Errorf("safehttp: scheme %q is not allowed", a.scheme)
	}
	if ip, err := netip.ParseAddr(a.host); err == nil {
		if err := p.check(ip); err != nil {
			return nil, err
		}
	}
	c := &Client{target: a, base: a.String()}
	protocols := new(http.Protocols)
	if a.scheme == "https" {
		protocols.SetHTTP2(true)
	} else {
		protocols.SetUnencryptedHTTP2(true)
	}
	c.transport = newTransport(cfg.RootCAs, protocols, &guardedDialer{
		policy:   p,
		target:   a,
		resolver: resolverOr(cfg.Resolver),
		dialer:   dialerOr(cfg.Dialer),
	})
	noRedirect := func(*http.Request, []*http.Request) error { return ErrRedirect }
	c.unary = &http.Client{Transport: &guard{c: c, next: c.transport, limit: MaxResponseBytes}, CheckRedirect: noRedirect, Timeout: UnaryTimeout}
	c.stream = &http.Client{Transport: &guard{c: c, next: c.transport}, CheckRedirect: noRedirect}
	return c, nil
}

// NewPublic returns a client that may reach any https authority whose
// addresses are all globally routable unicast.
func NewPublic(cfg PublicConfig) (*Client, error) {
	if cfg.MaxRedirects < 0 || cfg.MaxRedirects > MaxRedirectsLimit {
		return nil, fmt.Errorf("safehttp: MaxRedirects must be 0..%d", MaxRedirectsLimit)
	}
	c := &Client{}
	protocols := new(http.Protocols)
	protocols.SetHTTP1(true)
	protocols.SetHTTP2(true)
	c.transport = newTransport(cfg.RootCAs, protocols, &guardedDialer{
		policy:   policy{public: true},
		resolver: resolverOr(cfg.Resolver),
		dialer:   dialerOr(cfg.Dialer),
	})
	redirects := func(req *http.Request, via []*http.Request) error {
		if len(via) > cfg.MaxRedirects {
			return fmt.Errorf("%w: more than %d redirects", ErrRedirect, cfg.MaxRedirects)
		}
		if req.URL.Scheme != "https" {
			return fmt.Errorf("%w: redirect to %q", ErrRedirect, req.URL.Scheme)
		}
		return nil
	}
	c.unary = &http.Client{Transport: &guard{c: c, next: c.transport, limit: MaxResponseBytes}, CheckRedirect: redirects, Timeout: UnaryTimeout}
	c.stream = &http.Client{Transport: &guard{c: c, next: c.transport}, CheckRedirect: redirects}
	return c, nil
}

// Unary returns the sender for request/response calls: total timeout
// UnaryTimeout, response body at most MaxResponseBytes.
func (c *Client) Unary() Doer { return Doer{c: c.unary} }

// Stream returns the sender for long-lived streams (the NodeLink Connect
// stream): no total timeout and no total body limit. The caller bounds the
// stream lifetime and the per-message size (Connect read limit).
func (c *Client) Stream() Doer { return Doer{c: c.stream} }

// BaseURL returns the normalized authority, for example
// "https://panel.example:443". It is empty for a public client.
func (c *Client) BaseURL() string { return c.base }

// CloseIdleConnections closes idle connections of the shared transport.
func (c *Client) CloseIdleConnections() { c.transport.CloseIdleConnections() }

func newTransport(roots *x509.CertPool, protocols *http.Protocols, d Dialer) *http.Transport {
	return &http.Transport{
		Proxy:       nil, // never from the environment
		DialContext: d.DialContext,
		TLSClientConfig: &tls.Config{
			MinVersion: tls.VersionTLS12,
			RootCAs:    roots,
		},
		TLSHandshakeTimeout:    TLSHandshakeTimeout,
		ResponseHeaderTimeout:  ResponseHeaderTimeout,
		MaxResponseHeaderBytes: MaxResponseHeaderBytes,
		IdleConnTimeout:        IdleConnTimeout,
		Protocols:              protocols,
	}
}

func resolverOr(r Resolver) Resolver {
	if r == nil {
		return net.DefaultResolver
	}
	return r
}

func dialerOr(d Dialer) Dialer {
	if d == nil {
		return &net.Dialer{Timeout: DialTimeout}
	}
	return d
}

func parseAuthority(raw string) (*authority, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return nil, fmt.Errorf("safehttp: authority: %w", err)
	}
	if u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.Opaque != "" || (u.Path != "" && u.Path != "/") {
		return nil, errors.New("safehttp: authority must be scheme://host[:port] only")
	}
	a := &authority{scheme: u.Scheme, host: strings.ToLower(u.Hostname()), port: u.Port()}
	if a.host == "" {
		return nil, errors.New("safehttp: authority has no host")
	}
	if a.port == "" {
		a.port = defaultPort(a.scheme)
	}
	if n, err := strconv.Atoi(a.port); err != nil || n < 1 || n > 65535 {
		return nil, errors.New("safehttp: authority has an invalid port")
	}
	return a, nil
}

func defaultPort(scheme string) string {
	switch scheme {
	case "https":
		return "443"
	case "http":
		return "80"
	}
	return ""
}

func loopbackHost(host string) bool {
	if host == "localhost" {
		return true
	}
	ip, err := netip.ParseAddr(host)
	return err == nil && ip.Unmap().IsLoopback()
}

// matches reports whether u names the configured authority.
func (a *authority) matches(u *url.URL) bool {
	if u == nil || u.Scheme != a.scheme || u.User != nil {
		return false
	}
	port := u.Port()
	if port == "" {
		port = defaultPort(u.Scheme)
	}
	return strings.ToLower(u.Hostname()) == a.host && port == a.port
}

// sameAuthority reports whether the Host value names the host and port of u
// (ports normalized to the scheme default).
func sameAuthority(host string, u *url.URL) bool {
	h, err := url.Parse("//" + host)
	if err != nil || h.Host != host || h.User != nil || h.Path != "" {
		return false
	}
	port, want := h.Port(), u.Port()
	if port == "" {
		port = defaultPort(u.Scheme)
	}
	if want == "" {
		want = defaultPort(u.Scheme)
	}
	return strings.EqualFold(h.Hostname(), u.Hostname()) && port == want
}

// guard checks every request before the transport sees it and bounds unary
// response bodies.
type guard struct {
	c     *Client
	next  http.RoundTripper
	limit int64
}

func (g *guard) RoundTrip(req *http.Request) (*http.Response, error) {
	if t := g.c.target; t != nil && !t.matches(req.URL) {
		closeBody(req)
		return nil, fmt.Errorf("%w: %s is not %s", ErrWrongAuthority, redact(req.URL), t)
	}
	if g.c.target == nil && (req.URL == nil || req.URL.Scheme != "https" || req.URL.User != nil) {
		closeBody(req)
		return nil, fmt.Errorf("%w: public requests must be https without user info", ErrWrongAuthority)
	}
	// req.Host becomes the Host header or HTTP/2 :authority; an override
	// would select another virtual host behind the permitted address
	// (TASK-0012 security review, S1).
	if req.Host != "" && !sameAuthority(req.Host, req.URL) {
		closeBody(req)
		return nil, fmt.Errorf("%w: Host override does not match %s", ErrWrongAuthority, redact(req.URL))
	}
	resp, err := g.next.RoundTrip(req)
	if err != nil || g.limit == 0 {
		return resp, err
	}
	resp.Body = &limitedBody{rc: resp.Body, left: g.limit}
	return resp, nil
}

func closeBody(req *http.Request) {
	if req.Body != nil {
		_ = req.Body.Close()
	}
}

// redact keeps scheme and host of a URL for error messages; paths and
// queries may carry tokens.
func redact(u *url.URL) string {
	if u == nil {
		return "<nil>"
	}
	return u.Scheme + "://" + u.Host
}

type limitedBody struct {
	rc   io.ReadCloser
	left int64
}

func (b *limitedBody) Read(p []byte) (int, error) {
	if b.left < 0 {
		return 0, ErrResponseTooLarge
	}
	if int64(len(p)) > b.left+1 {
		p = p[:b.left+1]
	}
	n, err := b.rc.Read(p)
	b.left -= int64(n)
	if b.left < 0 {
		return n - 1, ErrResponseTooLarge
	}
	return n, err
}

func (b *limitedBody) Close() error { return b.rc.Close() }

// guardedDialer resolves, checks and dials exactly the checked address.
type guardedDialer struct {
	policy   policy
	target   *authority // nil in public mode
	resolver Resolver
	dialer   Dialer
}

func (d *guardedDialer) DialContext(ctx context.Context, network, address string) (net.Conn, error) {
	if network != "tcp" && network != "tcp4" && network != "tcp6" {
		return nil, fmt.Errorf("safehttp: network %q not allowed", network)
	}
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return nil, err
	}
	host = strings.ToLower(host)
	if d.target != nil && (host != d.target.host || port != d.target.port) {
		return nil, fmt.Errorf("%w: dial to %s", ErrWrongAuthority, address)
	}
	pn, err := strconv.ParseUint(port, 10, 16)
	if err != nil || pn == 0 {
		return nil, fmt.Errorf("safehttp: invalid port %q", port)
	}

	var addrs []netip.Addr
	if ip, err := netip.ParseAddr(host); err == nil {
		addrs = []netip.Addr{ip}
	} else {
		addrs, err = d.resolver.LookupNetIP(ctx, "ip", host)
		if err != nil {
			return nil, fmt.Errorf("safehttp: resolve %s: %w", host, err)
		}
	}
	if len(addrs) == 0 {
		return nil, fmt.Errorf("safehttp: %s has no addresses", host)
	}
	// One blocked answer blocks the host: an attacker-controlled name must
	// not get to choose which of its answers the dialer tries.
	for _, a := range addrs {
		if err := d.policy.check(a); err != nil {
			return nil, err
		}
	}
	var errs []error
	for _, a := range addrs {
		a = a.Unmap()
		conn, err := d.dialer.DialContext(ctx, "tcp", netip.AddrPortFrom(a, uint16(pn)).String())
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if err := d.checkConnected(conn, a); err != nil {
			_ = conn.Close()
			return nil, err
		}
		return conn, nil
	}
	return nil, errors.Join(errs...)
}

// checkConnected checks the address the connection actually reached.
func (d *guardedDialer) checkConnected(conn net.Conn, dialed netip.Addr) error {
	ap, err := netip.ParseAddrPort(conn.RemoteAddr().String())
	if err != nil {
		return fmt.Errorf("%w: unknown remote address %q", ErrBlockedAddress, conn.RemoteAddr())
	}
	remote := ap.Addr().Unmap()
	if remote != dialed {
		return fmt.Errorf("%w: connected to %s instead of %s", ErrBlockedAddress, remote, dialed)
	}
	return d.policy.check(remote)
}
