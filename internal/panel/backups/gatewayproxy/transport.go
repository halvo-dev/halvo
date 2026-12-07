package gatewayproxy

import (
	"net/http"

	"github.com/halvo/halvo/internal/shared/safehttp"
)

func localTransport(c Config) (http.RoundTripper, error) {
	return safehttp.NewLocalUpstreamTransport(safehttp.LocalUpstream{Network: c.Network, Address: c.Upstream})
}
