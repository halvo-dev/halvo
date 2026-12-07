package admin

import (
	"bufio"
	"context"
	_ "embed"
	"fmt"
	"log/slog"
	"net/netip"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	gensettings "github.com/halvo/halvo/gen/settings"
	"github.com/halvo/halvo/internal/panel/auth/clientip"
	"github.com/halvo/halvo/internal/panel/platform/clock"
	"github.com/halvo/halvo/internal/panel/settings"
)

// The settings-backed proxy configuration of the one client-IP resolver
// (SPEC-0010 D18, D28, D39, D44; S-09, T-B11, T-B13). The resolver itself
// is TASK-0081's internal/panel/auth/clientip; this file only supplies its
// Config: security.trusted_proxies, security.edge (both root-only keys of
// the settings store, read on every request, so a change applies to the
// next request without a restart) and the Cloudflare ranges bundled with
// the release (cloudflare_ranges.txt; never fetched at runtime, ADR-0002).

//go:embed cloudflare_ranges.txt
var cloudflareRanges string

// CloudflareRanges returns the bundled Cloudflare edge ranges.
func CloudflareRanges() []netip.Prefix { return bundledRanges }

var bundledRanges = mustRanges(cloudflareRanges)

func mustRanges(s string) []netip.Prefix {
	var out []netip.Prefix
	sc := bufio.NewScanner(strings.NewReader(s))
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		p, err := netip.ParsePrefix(line)
		if err != nil {
			panic(fmt.Sprintf("admin: bundled Cloudflare range %q: %v", line, err))
		}
		out = append(out, p.Masked())
	}
	return out
}

// The proxy settings are read once into a snapshot that every request
// uses (TASK-0092 review L2: no database query per request before any
// limiter). A committed update of either key replaces the snapshot at
// once (settings.AddCommitListener), so a change applies to the next
// request; a write from another process is picked up after
// ProxyRefresh. A reload is bounded by ProxyReloadTimeout and never
// blocks a request on another one's reload; when it fails the last good
// snapshot stays, and without one no proxy is trusted (fail closed: the
// socket peer is the client).

// Bounds of the snapshot.
const (
	ProxyRefresh       = 5 * time.Second
	ProxyReloadTimeout = 200 * time.Millisecond
)

// proxySnapshot is one read of the two keys.
type proxySnapshot struct {
	trusted  []netip.Prefix
	edge     string
	loadedAt time.Time
}

// ProxyConfig implements clientip.Config over the settings store.
type ProxyConfig struct {
	settings *settings.Service
	clock    clock.Clock
	logger   *slog.Logger
	snap     atomic.Pointer[proxySnapshot]
	reload   sync.Mutex
	// gen counts invalidations: a reload that started before one never
	// stores its (possibly older) result.
	gen atomic.Uint64
}

var _ clientip.Config = (*ProxyConfig)(nil)

// NewProxyConfig returns the configuration and registers its invalidation
// on st (nil clock: the wall clock; nil logger: slog.Default).
func NewProxyConfig(st *settings.Service, clk clock.Clock, logger *slog.Logger) *ProxyConfig {
	if clk == nil {
		clk = clock.System{}
	}
	if logger == nil {
		logger = slog.Default()
	}
	c := &ProxyConfig{settings: st, clock: clk, logger: logger}
	if st != nil {
		st.AddCommitListener(func(keys []string) {
			for _, k := range keys {
				if k == string(gensettings.SecurityTrustedProxies) || k == string(gensettings.SecurityEdge) {
					c.gen.Add(1)
					c.snap.Store(nil)
					return
				}
			}
		})
	}
	return c
}

// current returns the snapshot, reloading it when it is missing or older
// than ProxyRefresh.
func (c *ProxyConfig) current(ctx context.Context) proxySnapshot {
	cur := c.snap.Load()
	if cur != nil && c.clock.Now().Sub(cur.loadedAt) < ProxyRefresh {
		return *cur
	}
	if !c.reload.TryLock() {
		if cur != nil {
			return *cur // another request reloads
		}
		c.reload.Lock() // the first load: wait for it
	}
	defer c.reload.Unlock()
	if now := c.snap.Load(); now != nil && now != cur && c.clock.Now().Sub(now.loadedAt) < ProxyRefresh {
		return *now
	}
	gen := c.gen.Load()
	next, err := c.load(ctx)
	if err != nil {
		c.logger.WarnContext(ctx, "Proxy settings unavailable; the last good ones stay (none: no proxy is trusted)", "error", err.Error())
		if cur != nil {
			return *cur
		}
		return proxySnapshot{edge: clientip.EdgeNone}
	}
	if c.gen.Load() == gen {
		c.snap.Store(&next)
	}
	return next
}

func (c *ProxyConfig) load(ctx context.Context) (proxySnapshot, error) {
	out := proxySnapshot{edge: clientip.EdgeNone, loadedAt: c.clock.Now()}
	if c.settings == nil {
		return out, nil
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), ProxyReloadTimeout)
	defer cancel()
	v, err := c.settings.String(ctx, nil, gensettings.SecurityTrustedProxies)
	if err != nil {
		return proxySnapshot{}, err
	}
	d, _ := gensettings.Describe(gensettings.SecurityTrustedProxies)
	if out.trusted, err = settings.ParseCIDRList(v, d.MaxItems); err != nil {
		// A stored list the store refuses today: trust no proxy.
		c.logger.WarnContext(ctx, "Stored trusted proxies are invalid; no proxy is trusted", "error", err.Error())
		out.trusted = nil
	}
	edge, err := c.settings.String(ctx, nil, gensettings.SecurityEdge)
	if err != nil {
		return proxySnapshot{}, err
	}
	if edge == clientip.EdgeCloudflare {
		out.edge = edge
	}
	return out, nil
}

// TrustedProxies implements clientip.Config (security.trusted_proxies).
func (c *ProxyConfig) TrustedProxies(ctx context.Context) []netip.Prefix {
	return c.current(ctx).trusted
}

// Edge implements clientip.Config (security.edge).
func (c *ProxyConfig) Edge(ctx context.Context) string { return c.current(ctx).edge }

// CloudflareRanges implements clientip.Config (the bundled ranges).
func (*ProxyConfig) CloudflareRanges(context.Context) []netip.Prefix { return bundledRanges }
