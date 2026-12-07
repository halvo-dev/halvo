// Package clientip is the panel's one client-IP resolver (SPEC-0010 D28,
// D39; SPEC-0009 D66, D84, D91; S-09). It is a security-critical path
// (S-16): every per-IP limit, lockout, session record, activity IP, API-key
// allowlist and PoW issuance sees the address it resolves.
//
// Rules:
//
//   - Without a trusted peer (the socket address is not in the trusted
//     proxies) the client is the socket address; forwarding headers are
//     ignored.
//   - With a trusted peer and no forwarding header at all, the client is
//     the peer.
//   - With a trusted peer, X-Forwarded-For is walked right to left,
//     skipping trusted hops; the right-most entry that is not a trusted
//     proxy is the client. Entries left of it are never read, so tokens
//     such as "unknown" there are ignored (D91). A chain made only of
//     trusted proxies resolves to its left-most entry.
//   - CF-Connecting-IP is used only with edge mode cloudflare and only when
//     that client hop (the one that reached the trusted proxy) lies in the
//     Cloudflare ranges; then it is the client.
//   - Fail closed (D91): behind a trusted proxy, two X-Forwarded-For or two
//     CF-Connecting-IP headers, an X-Forwarded-For value over
//     MaxForwardedBytes or MaxHops entries, an entry that is not a literal
//     IP without a zone at or right of the client position (inside the
//     trusted suffix or as the client itself), a CF-Connecting-IP that is
//     not one, or a CF-Connecting-IP without X-Forwarded-For is
//     ErrForwarding (400 bad_request). Such a request is never attributed
//     to the proxy peer.
//
// The raw socket peer is always kept (logs, activity peer_ip). Without an
// installed Config no proxy is trusted.
package clientip

import (
	"context"
	"log/slog"
	"net/http"
	"net/netip"
	"slices"
	"strings"

	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/internal/panel/platform/problem"
)

// Bounds of the forwarding headers (SPEC-0010 D28).
const (
	MaxForwardedBytes = 2048
	MaxHops           = 20
)

// Edge modes (security.edge).
const (
	EdgeNone       = "none"
	EdgeCloudflare = "cloudflare"
)

// Header names.
const (
	HeaderForwardedFor   = "X-Forwarded-For"
	HeaderCFConnectingIP = "CF-Connecting-IP"
)

// Config is the proxy configuration (the settings store implements it:
// security.trusted_proxies, security.edge and the bundled Cloudflare
// ranges, TASK-0092). Changes apply to the next request.
type Config interface {
	// TrustedProxies are the CIDRs of the trusted reverse proxies.
	TrustedProxies(ctx context.Context) []netip.Prefix
	// Edge is EdgeNone or EdgeCloudflare.
	Edge(ctx context.Context) string
	// CloudflareRanges are the bundled Cloudflare edge ranges.
	CloudflareRanges(ctx context.Context) []netip.Prefix
}

// ClientIP is a resolved request origin.
type ClientIP struct {
	// Client is the resolved client address.
	Client netip.Addr
	// Peer is the socket peer.
	Peer netip.Addr
	// Chain is the hop chain the resolver walked: the X-Forwarded-For
	// entries left to right, then the peer. Without a trusted peer it is
	// the peer alone.
	Chain []netip.Addr
}

// ErrForwarding answers a request behind a trusted proxy whose forwarding
// headers are malformed, oversized, duplicated or name no client (D91).
var ErrForwarding = problem.New(apierrors.BadRequest, "The forwarding headers of the request are invalid.")

// Peer returns the socket peer of r (the unmapped address of RemoteAddr).
func Peer(r *http.Request) netip.Addr {
	ap, err := netip.ParseAddrPort(r.RemoteAddr)
	if err != nil {
		return netip.Addr{}
	}
	return ap.Addr().Unmap()
}

// Resolve applies the rules of the package documentation. A nil cfg
// trusts no proxy. The error is ErrForwarding.
func Resolve(r *http.Request, cfg Config) (ClientIP, error) {
	peer := Peer(r)
	out := ClientIP{Client: peer, Peer: peer, Chain: []netip.Addr{peer}}
	if cfg == nil || !peer.IsValid() {
		return out, nil
	}
	ctx := r.Context()
	trusted := cfg.TrustedProxies(ctx)
	if !contains(trusted, peer) {
		return out, nil
	}
	xff := r.Header.Values(HeaderForwardedFor)
	cf := r.Header.Values(HeaderCFConnectingIP)
	switch {
	case len(xff) == 0 && len(cf) == 0:
		return out, nil
	case len(xff) != 1 || len(cf) > 1:
		return ClientIP{}, ErrForwarding
	}
	var cfAddr netip.Addr
	if len(cf) == 1 {
		a, err := netip.ParseAddr(strings.TrimSpace(cf[0]))
		if err != nil || a.Zone() != "" {
			return ClientIP{}, ErrForwarding
		}
		cfAddr = a.Unmap()
	}
	hops, ok := walkChain(xff[0], trusted)
	if !ok {
		return ClientIP{}, ErrForwarding
	}
	out.Chain = append(hops, peer)
	// hops runs from the client (left-most read entry) to the peer side.
	client := hops[0]
	if cfAddr.IsValid() && cfg.Edge(ctx) == EdgeCloudflare && contains(cfg.CloudflareRanges(ctx), client) {
		client = cfAddr
	}
	out.Client = client
	return out, nil
}

// walkChain reads an X-Forwarded-For value within the bounds from the
// right: every entry up to and including the right-most one outside the
// trusted proxies must be a literal IP without a zone; entries left of that
// client are not read. It returns the read hops left to right, the client
// first; a chain of trusted proxies only is returned whole (its left-most
// entry is the client).
func walkChain(v string, trusted []netip.Prefix) ([]netip.Addr, bool) {
	if len(v) > MaxForwardedBytes {
		return nil, false
	}
	parts := strings.Split(v, ",")
	if len(parts) > MaxHops {
		return nil, false
	}
	var rev []netip.Addr
	for i := len(parts) - 1; i >= 0; i-- {
		a, err := netip.ParseAddr(strings.TrimSpace(parts[i]))
		if err != nil || a.Zone() != "" {
			return nil, false
		}
		a = a.Unmap()
		rev = append(rev, a)
		if !contains(trusted, a) {
			break
		}
	}
	slices.Reverse(rev)
	return rev, true
}

func contains(prefixes []netip.Prefix, a netip.Addr) bool {
	for _, p := range prefixes {
		if p.Contains(a) {
			return true
		}
	}
	return false
}

type ctxKey struct{}

// WithClientIP returns ctx carrying the resolved origin.
func WithClientIP(ctx context.Context, c ClientIP) context.Context {
	return context.WithValue(ctx, ctxKey{}, c)
}

// FromContext returns the origin Middleware resolved.
func FromContext(ctx context.Context) (ClientIP, bool) {
	c, ok := ctx.Value(ctxKey{}).(ClientIP)
	return c, ok
}

// Middleware resolves every request's origin with cfg and stores it in the
// request context (installed for every consumer by TASK-0092); a request
// the resolver refuses is answered 400 bad_request and goes no further
// (D91).
func Middleware(cfg Config, logger *slog.Logger, next http.Handler) http.Handler {
	if logger == nil {
		logger = slog.Default()
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := Resolve(r, cfg)
		if err != nil {
			problem.Write(w, r, logger, err)
			return
		}
		next.ServeHTTP(w, r.WithContext(WithClientIP(r.Context(), c)))
	})
}
