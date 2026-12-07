//go:build halvo_e2e

package safehttp

import (
	"crypto/x509"
	"errors"
	"fmt"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
)

// maxTestOrigins bounds the allowlist of NewTestOriginClient.
const maxTestOrigins = 16

// ErrInvalidTestOrigin matches an origin NewTestOriginClient refuses.
var ErrInvalidTestOrigin = errors.New("safehttp: invalid test origin")

// NewTestOriginClient exists only in builds with the halvo_e2e tag; release
// builds do not contain it (TASK-0161, SPEC-0012 D25, D38(13)). It returns a
// client that reaches exactly the listed test origins, for example the local
// egg index or release server of the fresh-VM acceptance run, and nothing
// else.
//
// Every origin is scheme://ip:port with scheme http or https, a literal
// loopback or private (RFC 1918, IPv6 ULA) address, never a host name, an
// explicit canonical port and no user info, path, query or fragment. A request
// whose scheme, address and port are not one listed origin fails with
// ErrWrongAuthority before any dial; that guard is what binds each address to
// its own port and scheme. The dials themselves go through a PolicyDialer
// that admits only the listed addresses and the listed ports (as a set, not
// per pair), plaintext HTTP only to them. https verifies certificates against o.RootCAs (nil = system roots).
// o is validated as for NewPolicyClient; redirects follow its rules (GET and
// HEAD only, https, at most o.MaxRedirects) and must stay on listed origins.
func NewTestOriginClient(origins []string, o PolicyClientOptions) (*http.Client, error) {
	if len(origins) == 0 || len(origins) > maxTestOrigins {
		return nil, fmt.Errorf("%w: expected 1..%d origins", ErrInvalidTestOrigin, maxTestOrigins)
	}
	allowed := make(map[string]bool, len(origins))
	var p DialPolicy
	for _, raw := range origins {
		key, addr, port, err := parseTestOrigin(raw)
		if err != nil {
			return nil, err
		}
		allowed[key] = true
		if addr.IsLoopback() {
			p.AllowLoopback = append(p.AllowLoopback, addr)
		} else {
			p.AllowPrivate = append(p.AllowPrivate, addr)
		}
		p.Ports = append(p.Ports, port)
	}
	d, err := NewDialer(p)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalidTestOrigin, err)
	}
	c, err := newHTTPSPolicyClient(d, o)
	if err != nil {
		return nil, err
	}
	https, ok := c.Transport.(*httpsPolicyTransport)
	if !ok {
		return nil, errors.New("safehttp: unexpected policy transport")
	}
	plain := *d
	plain.privateOnly = true
	protocols := new(http.Protocols)
	protocols.SetHTTP1(true)
	c.Transport = &testOriginTransport{
		allowed: allowed, https: https, http: newTransport(nil, protocols, &plain), limit: https.limit,
	}
	maxRedirects := o.MaxRedirects
	c.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if !allowed[testOriginKey(req.URL)] {
			return fmt.Errorf("%w: redirect to an unlisted origin", ErrRedirect)
		}
		return checkPolicyRedirect(req, via, maxRedirects)
	}
	return c, nil
}

func parseTestOrigin(raw string) (string, netip.Addr, uint16, error) {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil || u.Opaque != "" ||
		u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || (u.Path != "" && u.Path != "/") {
		return "", netip.Addr{}, 0, fmt.Errorf("%w: %q is not scheme://ip:port", ErrInvalidTestOrigin, raw)
	}
	addr, err := netip.ParseAddr(u.Hostname())
	if err != nil || addr.Zone() != "" || addr.Is4In6() || !addr.IsLoopback() && !addr.IsPrivate() {
		return "", netip.Addr{}, 0, fmt.Errorf("%w: %q needs a literal loopback or private address", ErrInvalidTestOrigin, raw)
	}
	port, err := strconv.ParseUint(u.Port(), 10, 16)
	if err != nil || port == 0 || strconv.FormatUint(port, 10) != u.Port() {
		return "", netip.Addr{}, 0, fmt.Errorf("%w: %q needs an explicit canonical port", ErrInvalidTestOrigin, raw)
	}
	return testOriginKey(u), addr, uint16(port), nil
}

// testOriginKey normalizes scheme, literal address and port; it returns ""
// for anything that is not scheme://ip:port.
func testOriginKey(u *url.URL) string {
	if u == nil || u.User != nil || u.Opaque != "" {
		return ""
	}
	addr, err := netip.ParseAddr(u.Hostname())
	if err != nil {
		return ""
	}
	port := u.Port()
	if port == "" {
		port = defaultPort(u.Scheme)
	}
	return strings.ToLower(u.Scheme) + "://" + addr.String() + "|" + port
}

// testOriginTransport admits only listed origins; https goes through the
// policy client's own guarded transport, http through a plaintext transport
// with the same guards and body bound.
type testOriginTransport struct {
	allowed map[string]bool
	https   *httpsPolicyTransport
	http    *http.Transport
	limit   int64
}

func (t *testOriginTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.URL == nil || !t.allowed[testOriginKey(req.URL)] {
		closeBody(req)
		return nil, fmt.Errorf("%w: test origin not listed", ErrWrongAuthority)
	}
	if req.URL.Scheme == "https" {
		return t.https.RoundTrip(req)
	}
	if req.URL.Scheme != "http" || req.Method == http.MethodConnect || req.Header.Get("Upgrade") != "" ||
		(req.Host != "" && !sameAuthority(req.Host, req.URL)) {
		closeBody(req)
		return nil, fmt.Errorf("%w: test origin requests must go to the URL authority", ErrWrongAuthority)
	}
	resp, err := t.http.RoundTrip(req)
	if err != nil {
		return nil, err
	}
	resp.Body = &limitedBody{rc: resp.Body, left: t.limit}
	return resp, nil
}

func (t *testOriginTransport) CloseIdleConnections() {
	t.https.CloseIdleConnections()
	t.http.CloseIdleConnections()
}

// NewTestOriginStreamClient exists only in builds with the halvo_e2e tag,
// like NewTestOriginClient. It is the artifact client next to it: release
// packages exceed the unary client's MaxResponseBytes and UnaryTimeout, so
// this client has no total timeout and no body bound (the caller bounds size
// and time itself, SPEC-0012 D15) but otherwise the same rules. origins are
// validated as for NewTestOriginClient; a request whose scheme, address and
// port (the scheme's default port when the URL has none) are not one listed
// origin fails with ErrWrongAuthority before any dial. Dials go through a
// PolicyDialer admitting exactly the listed addresses and ports, plaintext
// HTTP only to them; https verifies certificates against roots (nil = system
// roots). Redirects are always refused.
func NewTestOriginStreamClient(origins []string, roots *x509.CertPool) (*http.Client, error) {
	if len(origins) == 0 || len(origins) > maxTestOrigins {
		return nil, fmt.Errorf("%w: expected 1..%d origins", ErrInvalidTestOrigin, maxTestOrigins)
	}
	allowed := make(map[string]bool, len(origins))
	var p DialPolicy
	for _, raw := range origins {
		key, addr, port, err := parseTestOrigin(raw)
		if err != nil {
			return nil, err
		}
		allowed[key] = true
		if addr.IsLoopback() {
			p.AllowLoopback = append(p.AllowLoopback, addr)
		} else {
			p.AllowPrivate = append(p.AllowPrivate, addr)
		}
		p.Ports = append(p.Ports, port)
	}
	d, err := NewDialer(p)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalidTestOrigin, err)
	}
	plain := *d
	plain.privateOnly = true
	protocols := new(http.Protocols)
	protocols.SetHTTP1(true)
	return &http.Client{
		Transport: &testOriginStreamTransport{
			allowed: allowed, https: newTransport(roots, protocols, d), http: newTransport(nil, protocols, &plain),
		},
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return fmt.Errorf("%w: redirects are refused from a test origin", ErrRedirect)
		},
	}, nil
}

// testOriginStreamTransport admits only listed origins and routes https and
// http to their own transports on the same PolicyDialer, without a body
// bound.
type testOriginStreamTransport struct {
	allowed map[string]bool
	https   *http.Transport
	http    *http.Transport
}

func (t *testOriginStreamTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.URL == nil || !t.allowed[testOriginKey(req.URL)] {
		closeBody(req)
		return nil, fmt.Errorf("%w: request to an unlisted test origin", ErrWrongAuthority)
	}
	if req.Method == http.MethodConnect || req.Header.Get("Upgrade") != "" ||
		(req.Host != "" && !sameAuthority(req.Host, req.URL)) {
		closeBody(req)
		return nil, fmt.Errorf("%w: test origin requests must go to the URL authority", ErrWrongAuthority)
	}
	switch req.URL.Scheme {
	case "https":
		return t.https.RoundTrip(req)
	case "http":
		return t.http.RoundTrip(req)
	}
	closeBody(req)
	return nil, fmt.Errorf("%w: test origin scheme %q", ErrWrongAuthority, req.URL.Scheme)
}

func (t *testOriginStreamTransport) CloseIdleConnections() {
	t.https.CloseIdleConnections()
	t.http.CloseIdleConnections()
}
