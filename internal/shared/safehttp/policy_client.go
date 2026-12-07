package safehttp

import (
	"crypto/x509"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// ErrInvalidPolicyClientOptions matches PolicyClientOptions outside their
// documented ranges.
var ErrInvalidPolicyClientOptions = errors.New("safehttp: invalid policy client options")

// PolicyClientOptions configures NewPolicyClient (SPEC-0009 D57, D78). Zero
// values select the documented defaults; no value can exceed the safehttp
// limits.
type PolicyClientOptions struct {
	// RootCAs replaces the system roots, for example with a provider's
	// private CA. Nil uses the system roots. Verification is always on.
	RootCAs *x509.CertPool
	// MaxRedirects is the number of redirects the client follows, 0 to
	// MaxRedirectsLimit. Every hop must be https and is dialed again through
	// the same policy; only GET and HEAD requests are redirected.
	MaxRedirects int
	// Timeout bounds the whole exchange including redirects and reading the
	// body. Zero means UnaryTimeout; negative values or values above
	// UnaryTimeout are refused.
	Timeout time.Duration
	// MaxResponseBytes bounds every response body in the transport, so it
	// also bounds libraries that read the body themselves (go-oidc reads the
	// JWKS with io.ReadAll; D57 asks for 256 KiB there). Reading past it fails
	// with ErrResponseTooLarge. Zero means MaxResponseBytes; negative values
	// or values above MaxResponseBytes are refused.
	MaxResponseBytes int64
}

// NewPolicyClient returns an HTTPS-only client whose every connection goes
// through the PolicyDialer of p: TLS verification always on with o.RootCAs
// (nil = system roots), at most o.MaxRedirects redirects, each to https and
// dialed again through p, the total timeout o.Timeout and the response bound
// o.MaxResponseBytes. Redirects are followed only for GET and HEAD, never
// with credentials to another authority and never with a Referer. It ignores environment proxies and never uses
// http.DefaultTransport. A policy NewDialer rejects or invalid options yield
// an error. Plain http, user info, Host overrides, CONNECT and Upgrade
// requests fail with ErrWrongAuthority before any lookup.
//
// Create one client per owner; never mutate its exported http.Client
// settings after handing it to other callers, since replacing Transport or
// CheckRedirect removes guards.
func NewPolicyClient(p DialPolicy, o PolicyClientOptions) (*http.Client, error) {
	d, err := NewDialer(p)
	if err != nil {
		return nil, err
	}
	return newHTTPSPolicyClient(d, o)
}

func newHTTPSPolicyClient(d *PolicyDialer, o PolicyClientOptions) (*http.Client, error) {
	if o.MaxRedirects < 0 || o.MaxRedirects > MaxRedirectsLimit {
		return nil, fmt.Errorf("%w: MaxRedirects must be 0..%d", ErrInvalidPolicyClientOptions, MaxRedirectsLimit)
	}
	if o.Timeout < 0 || o.Timeout > UnaryTimeout {
		return nil, fmt.Errorf("%w: Timeout must be 0..%s", ErrInvalidPolicyClientOptions, UnaryTimeout)
	}
	if o.MaxResponseBytes < 0 || o.MaxResponseBytes > MaxResponseBytes {
		return nil, fmt.Errorf("%w: MaxResponseBytes must be 0..%d", ErrInvalidPolicyClientOptions, MaxResponseBytes)
	}
	timeout, limit := o.Timeout, o.MaxResponseBytes
	if timeout == 0 {
		timeout = UnaryTimeout
	}
	if limit == 0 {
		limit = MaxResponseBytes
	}
	protocols := new(http.Protocols)
	protocols.SetHTTP1(true)
	protocols.SetHTTP2(true)
	maxRedirects := o.MaxRedirects
	return &http.Client{
		Transport: &httpsPolicyTransport{next: newTransport(o.RootCAs, protocols, d), limit: limit},
		Timeout:   timeout,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			return checkPolicyRedirect(req, via, maxRedirects)
		},
	}, nil
}

// checkPolicyRedirect allows a hop only for discovery-style GET and HEAD
// requests (SPEC-0009 D57). A 307 or 308 that would resend a method and body
// is refused, as is a hop off the original authority that would still carry
// credentials: Go copies Authorization and cookies to subdomains and to
// other ports of the same host. The Referer, which carries the previous URL
// with its query, is never sent.
func checkPolicyRedirect(req *http.Request, via []*http.Request, maxRedirects int) error {
	if len(via) > maxRedirects {
		return fmt.Errorf("%w: more than %d redirects", ErrRedirect, maxRedirects)
	}
	if req.URL == nil || req.URL.Scheme != "https" || req.URL.User != nil {
		return fmt.Errorf("%w: redirect must be https without user info", ErrRedirect)
	}
	if req.Method != http.MethodGet && req.Method != http.MethodHead {
		return fmt.Errorf("%w: redirect would resend a %s request", ErrRedirect, req.Method)
	}
	if req.Body != nil && req.Body != http.NoBody {
		return fmt.Errorf("%w: redirect would resend a request body", ErrRedirect)
	}
	if len(via) != 0 && via[0].URL != nil && redirectAuthority(req.URL) != redirectAuthority(via[0].URL) {
		for _, name := range []string{"Authorization", "Proxy-Authorization", "Cookie", "Cookie2"} {
			if len(req.Header.Values(name)) != 0 {
				return fmt.Errorf("%w: cross-authority redirect would carry %s", ErrRedirect, name)
			}
		}
	}
	req.Header.Del("Referer")
	return nil
}

// redirectAuthority normalizes host and port of an https URL.
func redirectAuthority(u *url.URL) string {
	port := u.Port()
	if port == "" {
		port = defaultPort(u.Scheme)
	}
	return strings.ToLower(u.Hostname()) + ":" + port
}

// httpsPolicyTransport checks every request, including each redirect hop,
// before the transport sees it and bounds every response body.
type httpsPolicyTransport struct {
	next  *http.Transport
	limit int64
}

func (t *httpsPolicyTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.URL == nil || req.URL.Scheme != "https" || req.URL.User != nil || req.URL.Opaque != "" ||
		req.Method == http.MethodConnect || req.Header.Get("Upgrade") != "" ||
		(req.Host != "" && !sameAuthority(req.Host, req.URL)) {
		closeBody(req)
		return nil, fmt.Errorf("%w: policy client requests must be https to the URL authority", ErrWrongAuthority)
	}
	resp, err := t.next.RoundTrip(req)
	if err != nil {
		return nil, err
	}
	resp.Body = &limitedBody{rc: resp.Body, left: t.limit}
	return resp, nil
}

func (t *httpsPolicyTransport) CloseIdleConnections() { t.next.CloseIdleConnections() }
