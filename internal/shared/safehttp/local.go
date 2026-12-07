package safehttp

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/netip"
	"path/filepath"
	"strings"
	"time"
)

const (
	defaultLocalIdleConns = 32
	maxLocalIdleConns     = 128
)

// LocalUpstream configures the fixed local rest-server/rclone destination of
// the backup gateway proxy (SPEC-0006 D101). Zero limits use the defaults below;
// negative values or limits above the hard ceilings are refused.
type LocalUpstream struct {
	Network string // "unix" or "tcp"; TCP requires a literal loopback address
	Address string // absolute socket path or loopback IP:port, never a hostname
	// ResponseHeaderTimeout defaults to and cannot exceed 30 seconds.
	ResponseHeaderTimeout time.Duration
	// IdleConnTimeout defaults to and cannot exceed 90 seconds.
	IdleConnTimeout time.Duration
	// MaxIdleConns defaults to 32, at most 128 across every request authority.
	MaxIdleConns int
}

// ErrLocalUpstream is returned for invalid local upstream configuration.
var ErrLocalUpstream = errors.New("safehttp: invalid local upstream configuration")

// NewLocalUpstreamTransport returns an HTTP/1.1-only transport for
// httputil.ReverseProxy. It always dials the configured local destination,
// independently of the URL host, without DNS, TLS or environment proxies.
// RoundTrip returns redirects unchanged; redirect policy belongs to http.Client
// when a caller uses one instead of ReverseProxy. Request contexts bound active
// response streams. CloseIdleConnections is available through a type assertion.
// The underlying mutable http.Transport is deliberately not exposed.
func NewLocalUpstreamTransport(u LocalUpstream) (http.RoundTripper, error) {
	if u.Address == "" || len(u.Address) > 4096 || strings.ContainsAny(u.Address, "\x00\r\n") {
		return nil, ErrLocalUpstream
	}
	switch u.Network {
	case "unix":
		if !filepath.IsAbs(u.Address) {
			return nil, ErrLocalUpstream
		}
	case "tcp":
		address, err := netip.ParseAddrPort(u.Address)
		if err != nil || address.Port() == 0 || address.Addr().Zone() != "" || !address.Addr().Unmap().IsLoopback() {
			return nil, ErrLocalUpstream
		}
	default:
		return nil, ErrLocalUpstream
	}
	if u.ResponseHeaderTimeout < 0 || u.ResponseHeaderTimeout > ResponseHeaderTimeout || u.IdleConnTimeout < 0 || u.IdleConnTimeout > IdleConnTimeout || u.MaxIdleConns < 0 || u.MaxIdleConns > maxLocalIdleConns {
		return nil, ErrLocalUpstream
	}
	if u.ResponseHeaderTimeout == 0 {
		u.ResponseHeaderTimeout = ResponseHeaderTimeout
	}
	if u.IdleConnTimeout == 0 {
		u.IdleConnTimeout = IdleConnTimeout
	}
	if u.MaxIdleConns == 0 {
		u.MaxIdleConns = defaultLocalIdleConns
	}
	dialer := &net.Dialer{Timeout: DialTimeout, KeepAlive: 30 * time.Second}
	protocols := new(http.Protocols)
	protocols.SetHTTP1(true)
	return &localUpstreamTransport{transport: &http.Transport{
		Proxy:              nil,
		DisableCompression: true,
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return dialer.DialContext(ctx, u.Network, u.Address)
		},
		Protocols:              protocols,
		ResponseHeaderTimeout:  u.ResponseHeaderTimeout,
		IdleConnTimeout:        u.IdleConnTimeout,
		MaxIdleConns:           u.MaxIdleConns,
		MaxIdleConnsPerHost:    u.MaxIdleConns,
		MaxResponseHeaderBytes: MaxResponseHeaderBytes,
	}}, nil
}

type localUpstreamTransport struct {
	transport *http.Transport
}

func (t *localUpstreamTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.URL == nil || req.URL.Scheme != "http" || req.URL.User != nil || req.URL.Opaque != "" || req.Method == http.MethodConnect || req.Header.Get("Upgrade") != "" {
		closeBody(req)
		return nil, ErrWrongAuthority
	}
	return t.transport.RoundTrip(req)
}

func (t *localUpstreamTransport) CloseIdleConnections() { t.transport.CloseIdleConnections() }
