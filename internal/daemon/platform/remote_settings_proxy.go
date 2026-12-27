package platform

import (
	"context"
	"net/netip"

	"github.com/halvo/halvo/internal/shared/clientip"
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
