package platform

import (
	"context"
	"crypto/tls"
	"net/http"
	"net/netip"
	"slices"

	"github.com/halvo/halvo/internal/daemon/connlimit"
	"github.com/halvo/halvo/internal/shared/clientip"
	"github.com/halvo/halvo/internal/shared/httpserver"
)

// proxyConfig gives the client IP resolver the proxies that the panel set for
// this node (SPEC-0017 D10). A change applies to the next request.
type proxyConfig struct{ remote *remoteSettings }

var _ clientip.Config = proxyConfig{}

func (p proxyConfig) TrustedProxies(context.Context) []netip.Prefix {
	return p.remote.config().TrustedProxies
}

func (p proxyConfig) Edge(context.Context) string { return p.remote.config().Edge }

func (p proxyConfig) CloudflareRanges(context.Context) []netip.Prefix {
	return clientip.CloudflareRanges()
}

// limitedData is the listener of the data path with at most limit connections
// (SPEC-0014 D3). A trusted proxy has a larger share of them than a client; a
// change of the proxies applies to new connections.
func (r *remoteSettings) limitedData(limit int, tlsConfig *tls.Config) *connlimit.Listener {
	return connlimit.HTTP(r.data.listener, limit, tlsConfig, func(peer netip.Addr) bool {
		return slices.ContainsFunc(r.config().TrustedProxies, func(p netip.Prefix) bool { return p.Contains(peer) })
	})
}

// dataServer is the server of the data path with its listener. A client that has
// used up its connections gets a new one for one that has no request.
func (r *remoteSettings) dataServer(limit int, tlsConfig *tls.Config, dev bool, handler http.Handler) (*httpserver.Server, *connlimit.Listener, error) {
	l := r.limitedData(limit, tlsConfig)
	s, err := httpserver.New(httpserver.Config{Handler: l.InProgress(handler), TLSConfig: tlsConfig, Dev: dev})
	if err != nil {
		_ = l.Close()
		return nil, nil, err
	}
	return s, l, nil
}

// extraOrigins are the origins whose pages may use the data path next to the
// panel's (SPEC-0017 D11).
func (r *remoteSettings) extraOrigins() []string { return r.config().ExtraOrigins }

// prefixes parses proxies that daemonsettings accepted.
func prefixes(proxies []string) []netip.Prefix {
	var out []netip.Prefix
	for _, s := range proxies {
		if p, err := netip.ParsePrefix(s); err == nil {
			out = append(out, p)
		}
	}
	return out
}
