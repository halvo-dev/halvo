package cli

import (
	"context"
	"log/slog"
	"net/netip"
	"slices"
	"sync/atomic"

	"github.com/halvo/halvo/internal/panel/admin"
	"github.com/halvo/halvo/internal/panel/platform/clock"
	"github.com/halvo/halvo/internal/panel/settings"
	"github.com/halvo/halvo/internal/shared/clientip"
)

// proxies tells the listeners of the panel which addresses are trusted proxies
// (security.trusted_proxies, the setting that the client-IP resolver reads). A
// listener asks for each new connection and accepts nothing meanwhile, so the
// answer never waits for the database: it is what the last look at the setting
// has found, and each question starts another look.
type proxies struct {
	config clientip.Config
	found  atomic.Pointer[[]netip.Prefix]
	look   chan struct{}
}

// trustedProxies are the proxies in st, until ctx ends. A change applies to new
// connections; the first ones may still get the answer of before.
func trustedProxies(ctx context.Context, st *settings.Service, clk clock.Clock) *proxies {
	// The resolver reads the same setting for each request and logs what fails.
	return newProxies(ctx, admin.NewProxyConfig(st, clk, slog.New(slog.DiscardHandler)))
}

func newProxies(ctx context.Context, config clientip.Config) *proxies {
	p := &proxies{config: config, look: make(chan struct{}, 1)}
	p.read(ctx)
	go func() {
		for {
			select {
			case <-ctx.Done():
				return
			case <-p.look:
				p.read(ctx)
			}
		}
	}()
	return p
}

// has reports whether peer is a trusted proxy.
func (p *proxies) has(peer netip.Addr) bool {
	select {
	case p.look <- struct{}{}: // config decides whether it reads again
	default: // the next look has not begun
	}
	return slices.ContainsFunc(*p.found.Load(), func(proxy netip.Prefix) bool { return proxy.Contains(peer) })
}

func (p *proxies) read(ctx context.Context) {
	found := p.config.TrustedProxies(ctx)
	p.found.Store(&found)
}
