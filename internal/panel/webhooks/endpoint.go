package webhooks

import (
	"net"
	"net/netip"
	"net/url"
	"strconv"
	"strings"

	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/shared/servicedestinations"
)

// MaxEndpointBytes bounds the endpoint URL (D22).
const MaxEndpointBytes = 2048

// Endpoint is a parsed, validated webhook endpoint (D22, D42).
type Endpoint struct {
	URL  *url.URL
	Host string // lowercase host name or IP literal, without brackets
	Port uint16
}

// Origin is scheme://host[:port] (D3: the only part of an endpoint that may
// appear in an event); the default port is omitted.
func (e Endpoint) Origin() string {
	return e.URL.Scheme + "://" + e.URL.Host
}

// Display is the read form of D42: the origin, plus "/…" when a path or a
// query exists (path, query and userinfo are masked).
func (e Endpoint) Display() string {
	if (e.URL.Path != "" && e.URL.Path != "/") || e.URL.RawQuery != "" || e.URL.ForceQuery {
		return e.Origin() + "/…"
	}
	return e.Origin()
}

func refused(detail string) error { return problem.New(apierrors.WebhookEndpointRefused, detail) }

// ParseEndpoint validates raw by the rules of D22: an absolute https URL
// (http only when allowHTTP, i.e. a global webhook with
// webhooks.allow_private_network) of at most 2 048 bytes, an ASCII host,
// no userinfo and no fragment. A literal private or loopback address is
// refused unless allowPrivate; reserved, link-local, multicast and
// unspecified literals always are. Host names are checked by safehttp at
// every dial (DNS rebinding cannot pass, T-B12).
func ParseEndpoint(raw string, allowHTTP, allowPrivate bool) (Endpoint, error) {
	if raw == "" || len(raw) > MaxEndpointBytes || strings.ContainsFunc(raw, func(r rune) bool { return r <= 0x20 || r == 0x7f }) {
		return Endpoint{}, refused("The endpoint must be an absolute URL without spaces.")
	}
	u, err := url.Parse(raw)
	if err != nil || !u.IsAbs() || u.Opaque != "" {
		return Endpoint{}, refused("The endpoint must be an absolute URL.")
	}
	switch u.Scheme {
	case "https":
	case "http":
		if !allowHTTP {
			return Endpoint{}, refused("The endpoint must use https.")
		}
	default:
		return Endpoint{}, refused("The endpoint must use https.")
	}
	if u.User != nil || u.Fragment != "" || u.RawFragment != "" || strings.Contains(raw, "#") {
		return Endpoint{}, refused("The endpoint must not contain credentials or a fragment.")
	}
	host := strings.ToLower(u.Hostname())
	if host == "" || len(host) > 253 {
		return Endpoint{}, refused("The endpoint needs a host.")
	}
	for _, r := range host {
		if !hostChar(r) {
			return Endpoint{}, refused("The endpoint host must be an ASCII host name or an IP address.")
		}
	}
	port := u.Port()
	if port == "" {
		port = "443"
		if u.Scheme == "http" {
			port = "80"
		}
	}
	pn, err := strconv.ParseUint(port, 10, 16)
	if err != nil || pn == 0 {
		return Endpoint{}, refused("The endpoint port is invalid.")
	}
	if a, err := netip.ParseAddr(host); err == nil {
		if a.Zone() != "" || a.Is4In6() || !a.IsGlobalUnicast() && !a.IsLoopback() || a.IsLinkLocalUnicast() {
			return Endpoint{}, refused("The endpoint address is not allowed.")
		}
		if (a.IsPrivate() || a.IsLoopback()) && !allowPrivate {
			return Endpoint{}, refused("Private and loopback endpoints are not allowed.")
		}
		if !a.IsPrivate() && !a.IsLoopback() && reservedLiteral(a) {
			return Endpoint{}, refused("The endpoint address is reserved and never reachable.")
		}
	} else if strings.Contains(host, ":") {
		return Endpoint{}, refused("The endpoint host is invalid.")
	}
	// Normalize the authority: lowercase host, explicit default port dropped.
	switch {
	case port != defaultPort(u.Scheme):
		u.Host = net.JoinHostPort(host, port)
	case strings.Contains(host, ":"):
		u.Host = "[" + host + "]"
	default:
		u.Host = host
	}
	return Endpoint{URL: u, Host: host, Port: uint16(pn)}, nil
}

// reserved mirrors safehttp's special-purpose ranges (D-NET-02) that are
// neither private nor loopback: safehttp refuses them at every dial, so a
// literal endpoint in them is refused at save (cross-review F10). safehttp
// stays authoritative; this only spares a webhook that can never deliver.
var reserved = func() []netip.Prefix {
	var out []netip.Prefix
	for _, s := range []string{
		"0.0.0.0/8", "100.64.0.0/10", "169.254.0.0/16", "192.0.0.0/24", "192.0.2.0/24", "192.88.99.0/24", "198.18.0.0/15",
		"198.51.100.0/24", "203.0.113.0/24", "224.0.0.0/4", "240.0.0.0/4", "255.255.255.255/32",
		"::/96", "64:ff9b::/96", "64:ff9b:1::/48", "100::/64", "2001::/23", "2001:db8::/32", "2002::/16", "3fff::/20", "5f00::/16",
		"fe80::/10", "fec0::/10", "ff00::/8",
	} {
		out = append(out, netip.MustParsePrefix(s))
	}
	return append(out, servicedestinations.Prefixes(servicedestinations.HTTPAlways)...)
}()

func reservedLiteral(a netip.Addr) bool {
	for _, p := range reserved {
		if p.Contains(a) {
			return true
		}
	}
	return false
}

// hostChar is the ASCII alphabet of a lowercase host name or IP literal.
func hostChar(r rune) bool {
	return r == '.' || r == '-' || r == ':' || r == '_' || r >= '0' && r <= '9' || r >= 'a' && r <= 'z'
}

func defaultPort(scheme string) string {
	if scheme == "http" {
		return "80"
	}
	return "443"
}

// SuggestType is the D46 (9) preselection: endpoints of Discord's webhook
// API suggest the discord type at creation; the caller may override it.
// WebhookCreate.type is required by the frozen contract, so the panel
// never infers the type itself: the web form (TASK-0074) applies this rule.
func SuggestType(endpoint string) string {
	u, err := url.Parse(endpoint)
	if err != nil || u.Scheme != "https" || u.User != nil {
		return TypeRegular
	}
	host := strings.ToLower(u.Hostname())
	if (host == "discord.com" || host == "discordapp.com") && (u.Port() == "" || u.Port() == "443") && strings.HasPrefix(u.EscapedPath(), "/api/webhooks/") {
		return TypeDiscord
	}
	return TypeRegular
}

// Webhook types (D21).
const (
	TypeRegular = "regular"
	TypeDiscord = "discord"
)
