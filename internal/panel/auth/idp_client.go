package auth

import (
	"bytes"
	"context"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/halvo/halvo/internal/shared/safehttp"
)

// The IdP HTTP client (SPEC-0009 D57, D78; T-B12).
//
// Every outbound call of a flow (discovery, JWKS, token, UserInfo, the user
// APIs of the fixed kinds, Steam's check_authentication) goes through
// a safehttp policy client built for that one request from the protection
// snapshot taken at that request (TASK-0175 review L1: never a cached
// client, so a changed protection view or a re-resolved issuer host takes
// effect at the next request):
//
//   - DialPolicy{Deny: the protected tuples, ProtectedAddresses: the
//     panel's own addresses, Ports: [the issuer port], AllowPrivate /
//     AllowLoopback: the resolved private or loopback answers of the
//     provider's hosts, only with allow_private_network} — as
//     internal/panel/databases/policy.go hostDialer. For the kinds with
//     fixed endpoints neither allow_private_network nor ca_pem counts, also
//     not one that an older release stored (D99);
//   - RootCAs: ca_pem parsed strictly (ParseRootCAs), which replaces the
//     system roots for this provider (TASK-0175 review L2);
//   - 10 s total timeout, 1 MiB per response (the JWKS client 256 KiB),
//     3 redirects, HTTPS only, JSON nesting ≤ 32.
//
// go-oidc gets the client through oidc.ClientContext on every call (its
// doRequest falls back to http.DefaultClient otherwise) and x/oauth2
// through oauth2.HTTPClient; http.DefaultClient and http.DefaultTransport
// are never used.

// IdP HTTP limits (SPEC-0009 § Limits).
const (
	IdPTimeout      = 10 * time.Second
	IdPMaxResponse  = 1 << 20
	IdPMaxJWKS      = 256 << 10
	IdPMaxRedirects = 3
	IdPMaxJSONDepth = 32
	maxRootCAs      = 64
)

// errJSONTooDeep: a JSON response nested deeper than IdPMaxJSONDepth.
var errJSONTooDeep = errors.New("auth: identity provider response nested too deep")

// IdPProtection returns the protection snapshot of one request: the
// protected tuples (wildcard ports included) and the panel's own resolved
// addresses (the databases module's discovery, wired in app.go, D76).
type IdPProtection func(ctx context.Context) (deny []netip.AddrPort, protected []netip.Addr, err error)

// SetIdPProtection wires the protection snapshot (set once at startup);
// nil (the default) adds no deny tuples to the public baseline.
func (s *Service) SetIdPProtection(fn IdPProtection) {
	if fn == nil {
		s.idpProtection.Store(nil)
		return
	}
	s.idpProtection.Store(&fn)
}

// idpResolver resolves the provider hosts for the private-network
// exceptions.
type idpResolver interface {
	LookupNetIP(ctx context.Context, network, host string) ([]netip.Addr, error)
}

// ParseRootCAs parses a provider's ca_pem strictly (TASK-0175 review L2):
// at most CAPEMMax bytes, only CERTIFICATE blocks without headers, each a
// valid X.509 certificate, at least one and at most 64, and nothing but
// whitespace around them. The pool replaces the system roots.
func ParseRootCAs(s string) (*x509.CertPool, error) {
	if len(s) == 0 || len(s) > CAPEMMax {
		return nil, errors.New("auth: ca_pem size")
	}
	rest := []byte(s)
	pool := x509.NewCertPool()
	n := 0
	for {
		rest = bytes.TrimLeftFunc(rest, unicode.IsSpace)
		if len(rest) == 0 {
			break
		}
		block, tail := pem.Decode(rest)
		if block == nil {
			return nil, errors.New("auth: ca_pem has data outside PEM blocks")
		}
		// pem.Decode skips text before a block; only whitespace may precede.
		if i := bytes.Index(rest, []byte("-----BEGIN")); i != 0 {
			return nil, errors.New("auth: ca_pem has data outside PEM blocks")
		}
		if block.Type != "CERTIFICATE" || len(block.Headers) != 0 {
			return nil, errors.New("auth: ca_pem may only hold certificates")
		}
		cert, err := x509.ParseCertificate(block.Bytes)
		if err != nil {
			return nil, errors.New("auth: ca_pem holds an invalid certificate")
		}
		n++
		if n > maxRootCAs {
			return nil, errors.New("auth: ca_pem holds too many certificates")
		}
		pool.AddCert(cert)
		rest = tail
	}
	if n == 0 {
		return nil, errors.New("auth: ca_pem holds no certificate")
	}
	return pool, nil
}

// idpClients are the two clients of one request: the provider client
// (1 MiB) and the JWKS client (256 KiB). They carry the request's policy
// snapshot and are never reused, so the flow that built them closes them
// when it ends (TASK-0228, PANEL-07).
type idpClients struct {
	main, jwks *http.Client
}

// Close closes the idle connections of both clients; a closed response
// body only returns its connection to the idle pool.
func (c idpClients) Close() {
	for _, cl := range []*http.Client{c.main, c.jwks} {
		if cl != nil {
			cl.CloseIdleConnections()
		}
	}
}

// clientsFor builds the policy clients of one request for p, whose calls
// go to hosts (the issuer or the fixed adapter endpoints; the first one's
// port is the only port allowed, D78).
func (s *Service) clientsFor(ctx context.Context, p providerRow, endpoints ...string) (idpClients, error) {
	if len(endpoints) == 0 {
		return idpClients{}, errors.New("auth: no provider endpoint")
	}
	first, err := url.Parse(endpoints[0])
	if err != nil || first.Scheme != "https" || first.Hostname() == "" {
		return idpClients{}, errors.New("auth: provider endpoint is not https")
	}
	port := uint16(443)
	if ps := first.Port(); ps != "" {
		n, err := strconv.ParseUint(ps, 10, 16)
		if err != nil || n == 0 {
			return idpClients{}, errors.New("auth: provider endpoint port")
		}
		port = uint16(n)
	}
	private, caPEM := p.private, p.caPEM
	if oauthKind(p.kind) {
		private, caPEM = s.endpoints.private, s.endpoints.caPEM
	}
	policy := safehttp.DialPolicy{Ports: []uint16{port}}
	if fn := s.idpProtection.Load(); fn != nil {
		deny, protected, err := (*fn)(ctx)
		if err != nil {
			return idpClients{}, fmt.Errorf("auth: protection snapshot: %w", err)
		}
		policy.Deny = slices.Clone(deny)
		if len(protected) > 0 && slices.ContainsFunc(deny, func(a netip.AddrPort) bool { return a.Addr().IsUnspecified() }) {
			policy.ProtectedAddresses = slices.Clone(protected)
		}
	}
	if private {
		hosts := map[string]bool{}
		for _, e := range endpoints {
			if u, err := url.Parse(e); err == nil && u.Hostname() != "" {
				hosts[strings.ToLower(u.Hostname())] = true
			}
		}
		for h := range hosts {
			as, err := s.resolveHost(ctx, h)
			if err != nil {
				return idpClients{}, err
			}
			for _, a := range as {
				a = a.Unmap()
				switch {
				case a.IsLoopback():
					policy.AllowLoopback = append(policy.AllowLoopback, a)
				case a.IsPrivate():
					policy.AllowPrivate = append(policy.AllowPrivate, a)
				}
			}
		}
	}
	var roots *x509.CertPool
	if caPEM != nil {
		if roots, err = ParseRootCAs(*caPEM); err != nil {
			return idpClients{}, err
		}
	}
	main, err := safehttp.NewPolicyClient(policy, safehttp.PolicyClientOptions{
		RootCAs: roots, MaxRedirects: IdPMaxRedirects, Timeout: IdPTimeout, MaxResponseBytes: IdPMaxResponse,
	})
	if err != nil {
		return idpClients{}, fmt.Errorf("auth: provider client: %w", err)
	}
	jwks, err := safehttp.NewPolicyClient(policy, safehttp.PolicyClientOptions{
		RootCAs: roots, MaxRedirects: IdPMaxRedirects, Timeout: IdPTimeout, MaxResponseBytes: IdPMaxJWKS,
	})
	if err != nil {
		return idpClients{}, fmt.Errorf("auth: provider JWKS client: %w", err)
	}
	return idpClients{main: jsonBounded(main), jwks: jsonBounded(jwks)}, nil
}

func (s *Service) resolveHost(ctx context.Context, host string) ([]netip.Addr, error) {
	if a, err := netip.ParseAddr(host); err == nil {
		return []netip.Addr{a}, nil
	}
	var r idpResolver = net.DefaultResolver
	if s.idpResolver != nil {
		r = s.idpResolver
	}
	as, err := r.LookupNetIP(ctx, "ip", host)
	if err != nil || len(as) == 0 || len(as) > 64 {
		return nil, errors.New("auth: provider host does not resolve")
	}
	return as, nil
}

// jsonBounded returns a client with the guards of c (its policy transport
// and its redirect check) whose transport additionally refuses a JSON
// response nested deeper than IdPMaxJSONDepth (D57). The body is already
// bounded by c's transport.
func jsonBounded(c *http.Client) *http.Client {
	return &http.Client{Transport: depthTransport{next: c.Transport}, CheckRedirect: c.CheckRedirect, Timeout: c.Timeout}
}

type depthTransport struct{ next http.RoundTripper }

// CloseIdleConnections forwards to the guarded transport, so
// http.Client.CloseIdleConnections reaches its pooled connections.
func (t depthTransport) CloseIdleConnections() {
	if c, ok := t.next.(interface{ CloseIdleConnections() }); ok {
		c.CloseIdleConnections()
	}
}

func (t depthTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := t.next.RoundTrip(req)
	if err != nil {
		return nil, err
	}
	body, err := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if err != nil {
		return nil, err
	}
	if jsonDepth(body) > IdPMaxJSONDepth {
		return nil, errJSONTooDeep
	}
	resp.Body = io.NopCloser(bytes.NewReader(body))
	return resp, nil
}

// jsonDepth is the deepest nesting of arrays and objects in b outside
// strings (0 for a body that is not JSON).
func jsonDepth(b []byte) int {
	depth, deepest := 0, 0
	inString, escaped := false, false
	for _, c := range b {
		switch {
		case inString:
			switch {
			case escaped:
				escaped = false
			case c == '\\':
				escaped = true
			case c == '"':
				inString = false
			}
		case c == '"':
			inString = true
		case c == '{' || c == '[':
			depth++
			deepest = max(deepest, depth)
		case c == '}' || c == ']':
			depth--
		}
	}
	return deepest
}
