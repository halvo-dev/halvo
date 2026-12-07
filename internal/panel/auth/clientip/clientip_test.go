package clientip_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"

	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/internal/panel/auth/clientip"
	"github.com/halvo/halvo/internal/panel/platform/problem"
)

type config struct {
	trusted []netip.Prefix
	edge    string
	cf      []netip.Prefix
}

func (c config) TrustedProxies(context.Context) []netip.Prefix   { return c.trusted }
func (c config) Edge(context.Context) string                     { return c.edge }
func (c config) CloudflareRanges(context.Context) []netip.Prefix { return c.cf }

func prefixes(s ...string) []netip.Prefix {
	out := make([]netip.Prefix, 0, len(s))
	for _, p := range s {
		out = append(out, netip.MustParsePrefix(p))
	}
	return out
}

func request(peer string, headers map[string][]string) *http.Request {
	r := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/", nil)
	r.RemoteAddr = peer
	for k, vs := range headers {
		for _, v := range vs {
			r.Header.Add(k, v)
		}
	}
	return r
}

// SPEC-0010 D28, AC-15 rules, SPEC-0009 D91: the resolver's decisions,
// including the negative cases — a forged CF-Connecting-IP behind a trusted
// nginx from a non-Cloudflare hop, mixed trusted/untrusted hops — and the
// fail-closed refusals (400 bad_request, never the proxy peer): duplicate
// X-Forwarded-For, duplicate CF-Connecting-IP, oversize, garbage at or right
// of the client position, IPv6 zones. Entries left of the client (also
// tokens such as "unknown") are ignored; a trusted-only chain is its
// left-most entry (D91 as clarified).
// AC: SPEC-0010 AC-15
func TestAttackClientIPResolve(t *testing.T) {
	nginx := config{trusted: prefixes("10.0.0.0/8", "fd00::/8"), edge: clientip.EdgeNone}
	cloud := config{trusted: prefixes("10.0.0.0/8"), edge: clientip.EdgeCloudflare, cf: prefixes("173.245.48.0/20", "2400:cb00::/32")}
	xff := clientip.HeaderForwardedFor
	cfh := clientip.HeaderCFConnectingIP
	const refused = "refused"
	for _, c := range []struct {
		name    string
		cfg     clientip.Config
		peer    string
		headers map[string][]string
		client  string
	}{
		{"no config trusts no proxy", nil, "10.0.0.5:443", map[string][]string{xff: {"garbage"}}, "10.0.0.5"},
		{"untrusted peer ignores headers", nginx, "203.0.113.9:1234", map[string][]string{xff: {"198.51.100.7", "x"}, cfh: {"198.51.100.8"}}, "203.0.113.9"},
		{"trusted peer without any forwarding header", nginx, "10.0.0.5:443", nil, "10.0.0.5"},
		{"trusted peer, one hop", nginx, "10.0.0.5:443", map[string][]string{xff: {"198.51.100.7"}}, "198.51.100.7"},
		{"right-most untrusted hop", nginx, "10.0.0.5:443", map[string][]string{xff: {"1.1.1.1, 198.51.100.7, 10.1.2.3"}}, "198.51.100.7"},
		{"spoofed left-most hop is ignored", nginx, "10.0.0.5:443", map[string][]string{xff: {"192.0.2.66, 198.51.100.7"}}, "198.51.100.7"},
		{"IPv6 hops", nginx, "[fd00::1]:443", map[string][]string{xff: {"2001:db8::7, fd00::2"}}, "2001:db8::7"},
		{"IPv6 client behind an IPv4 proxy", nginx, "10.0.0.5:443", map[string][]string{xff: {"2001:db8::7"}}, "2001:db8::7"},
		{"mapped IPv4 is unmapped", nginx, "[::ffff:10.0.0.5]:443", map[string][]string{xff: {"::ffff:198.51.100.7"}}, "198.51.100.7"},
		{"cloudflare edge, hop in CF ranges", cloud, "10.0.0.5:443", map[string][]string{xff: {"173.245.48.1"}, cfh: {"198.51.100.7"}}, "198.51.100.7"},
		{"cloudflare edge, IPv6 CF hop and client", cloud, "10.0.0.5:443", map[string][]string{xff: {"2400:cb00::1"}, cfh: {"2001:db8::9"}}, "2001:db8::9"},
		{"CF header without cloudflare edge is ignored", nginx, "10.0.0.5:443", map[string][]string{xff: {"173.245.48.1"}, cfh: {"192.0.2.66"}}, "173.245.48.1"},
		{"forged CF header from a non-CF hop", cloud, "10.0.0.5:443", map[string][]string{xff: {"203.0.113.9"}, cfh: {"192.0.2.66"}}, "203.0.113.9"},
		{"forged CF header behind a forged CF XFF entry", cloud, "10.0.0.5:443", map[string][]string{xff: {"173.245.48.1, 203.0.113.9"}, cfh: {"192.0.2.66"}}, "203.0.113.9"},
		// D91: fail closed.
		{"duplicate XFF", nginx, "10.0.0.5:443", map[string][]string{xff: {"198.51.100.7", "198.51.100.8"}}, refused},
		{"duplicate CF", cloud, "10.0.0.5:443", map[string][]string{xff: {"173.245.48.1"}, cfh: {"198.51.100.7", "198.51.100.8"}}, refused},
		{"duplicate CF without cloudflare edge", nginx, "10.0.0.5:443", map[string][]string{xff: {"198.51.100.7"}, cfh: {"198.51.100.7", "198.51.100.8"}}, refused},
		{"oversize XFF", nginx, "10.0.0.5:443", map[string][]string{xff: {strings.Repeat(" ", clientip.MaxForwardedBytes) + "198.51.100.7"}}, refused},
		{"too many hops", nginx, "10.0.0.5:443", map[string][]string{xff: {strings.Repeat("198.51.100.7, ", clientip.MaxHops) + "198.51.100.7"}}, refused},
		{"garbage XFF", nginx, "10.0.0.5:443", map[string][]string{xff: {"x"}}, refused},
		{"garbage left of the client is ignored", nginx, "10.0.0.5:443", map[string][]string{xff: {"x, 203.0.113.9"}}, "203.0.113.9"},
		{"unknown left of the client is ignored", nginx, "10.0.0.5:443", map[string][]string{xff: {"unknown, 198.51.100.7, 10.1.2.3"}}, "198.51.100.7"},
		{"forged prefix of garbage and addresses is ignored", nginx, "10.0.0.5:443", map[string][]string{xff: {strings.Repeat("unknown, 192.0.2.66, ", 8) + "203.0.113.9"}}, "203.0.113.9"},
		{"garbage inside the trusted suffix", nginx, "10.0.0.5:443", map[string][]string{xff: {"198.51.100.7, x, 10.1.2.3"}}, refused},
		{"garbage at the client position", nginx, "10.0.0.5:443", map[string][]string{xff: {"198.51.100.7, unknown"}}, refused},
		{"entry with a port", nginx, "10.0.0.5:443", map[string][]string{xff: {"198.51.100.7:80"}}, refused},
		{"empty entry", nginx, "10.0.0.5:443", map[string][]string{xff: {"198.51.100.7,,"}}, refused},
		{"empty header", nginx, "10.0.0.5:443", map[string][]string{xff: {""}}, refused},
		{"IPv6 zone", nginx, "[fd00::1]:443", map[string][]string{xff: {"fe80::1%eth0"}}, refused},
		{"IPv6 in brackets", nginx, "[fd00::1]:443", map[string][]string{xff: {"[2001:db8::7]"}}, refused},
		{"a chain of trusted proxies only: the left-most entry", nginx, "10.0.0.5:443", map[string][]string{xff: {"10.9.9.9, 10.1.2.3"}}, "10.9.9.9"},
		{"a single trusted entry", nginx, "[fd00::1]:443", map[string][]string{xff: {"fd00::9"}}, "fd00::9"},
		{"garbage CF header", cloud, "10.0.0.5:443", map[string][]string{xff: {"173.245.48.1"}, cfh: {"nope"}}, refused},
		{"garbage CF header without cloudflare edge", nginx, "10.0.0.5:443", map[string][]string{xff: {"198.51.100.7"}, cfh: {"nope"}}, refused},
		{"CF header without XFF", cloud, "10.0.0.5:443", map[string][]string{cfh: {"198.51.100.7"}}, refused},
		{"CF header with an untrusted peer is ignored", cloud, "173.245.48.1:443", map[string][]string{cfh: {"198.51.100.7"}}, "173.245.48.1"},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := request(c.peer, c.headers)
			got, err := clientip.Resolve(r, c.cfg)
			if c.client == refused {
				if !errors.Is(err, clientip.ErrForwarding) || problem.CodeOf(err) != apierrors.BadRequest || got.Client.IsValid() {
					t.Fatalf("not refused: %+v %v", got, err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got.Client != netip.MustParseAddr(c.client) {
				t.Fatalf("client %s, want %s (chain %v)", got.Client, c.client, got.Chain)
			}
			if got.Peer != clientip.Peer(r) || got.Chain[len(got.Chain)-1] != got.Peer {
				t.Fatalf("peer %s, chain %v", got.Peer, got.Chain)
			}
		})
	}
}

// The middleware stores the resolved origin; without it there is none.
func TestMiddleware(t *testing.T) {
	cfg := config{trusted: prefixes("10.0.0.0/8")}
	var seen clientip.ClientIP
	var ok bool
	calls := 0
	h := clientip.Middleware(cfg, nil, http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		calls++
		seen, ok = clientip.FromContext(r.Context())
	}))
	h.ServeHTTP(httptest.NewRecorder(), request("10.0.0.5:443", map[string][]string{clientip.HeaderForwardedFor: {"198.51.100.7"}}))
	if !ok || seen.Client != netip.MustParseAddr("198.51.100.7") || seen.Peer != netip.MustParseAddr("10.0.0.5") {
		t.Fatalf("%+v %v", seen, ok)
	}
	// D91: a refused request is 400 bad_request and never reaches the
	// handler.
	w := httptest.NewRecorder()
	h.ServeHTTP(w, request("10.0.0.5:443", map[string][]string{clientip.HeaderForwardedFor: {"198.51.100.7", "198.51.100.8"}}))
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), `"bad_request"`) || calls != 1 {
		t.Fatalf("duplicate XFF through the middleware: %d %s (handler calls %d)", w.Code, w.Body, calls)
	}
	if _, ok := clientip.FromContext(context.Background()); ok {
		t.Fatal("origin without the middleware")
	}
	if got := clientip.Peer(request("garbage", nil)); got.IsValid() {
		t.Fatalf("peer of a garbage RemoteAddr: %s", got)
	}
}
