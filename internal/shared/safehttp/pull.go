package safehttp

import (
	"context"
	"crypto/x509"
	"errors"
	"fmt"
	"net/http"
	"net/netip"
	"slices"
	"strconv"
	"strings"
)

// The client of a remote pull with the settings of the node's operator
// (SPEC-0014 D78, T-R05). It is the only client that reaches private prefixes
// and names, and the only one that may use http:// to a public address. No
// other constructor of this package takes one of these options.

// Bounds of a PrivateTarget (SPEC-0014 D78).
const (
	MaxPrivateTargets     = 32
	MaxPrivateTargetPorts = 16
	// DefaultPullRedirects is the limit without a setting.
	DefaultPullRedirects = 5
)

// ErrInvalidPrivateTarget matches a private target that is refused.
var ErrInvalidPrivateTarget = errors.New("safehttp: invalid private target")

// privateSpace holds the ranges a PrivateTarget lies in: RFC 1918, RFC 6598 and
// RFC 4193.
var privateSpace = append(prefixes("10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16", "fc00::/7"), sharedAddressSpace...)

// PrivateTarget is one checked entry of a pull's allowlist: an address, a prefix
// or a DNS name with its ports. The zero value matches nothing.
type PrivateTarget struct {
	prefix netip.Prefix
	name   string // lowercase
	ports  []uint16
}

// ParsePrivateTarget checks an entry. host is an address or a prefix (IPv4 /8
// to /32, IPv6 /48 to /128) inside RFC 1918, RFC 6598 or RFC 4193 space, or a
// DNS name without a wildcard. An entry names 1 to 16 ports.
func ParsePrivateTarget(host string, ports []uint32) (PrivateTarget, error) {
	if len(ports) == 0 || len(ports) > MaxPrivateTargetPorts {
		return PrivateTarget{}, fmt.Errorf("%w: it needs 1 to %d ports", ErrInvalidPrivateTarget, MaxPrivateTargetPorts)
	}
	var t PrivateTarget
	for _, port := range ports {
		if port == 0 || port > 65535 {
			return PrivateTarget{}, fmt.Errorf("%w: a port is 1 to 65535", ErrInvalidPrivateTarget)
		}
		t.ports = append(t.ports, uint16(port))
	}
	slices.Sort(t.ports)
	t.ports = slices.Compact(t.ports)
	if prefix, ok := hostPrefix(host); ok {
		if err := checkPrivatePrefix(prefix); err != nil {
			return PrivateTarget{}, err
		}
		t.prefix = prefix
		return t, nil
	}
	if !validTargetName(host) {
		return PrivateTarget{}, fmt.Errorf("%w: the host is an address, a prefix or a DNS name without a wildcard", ErrInvalidPrivateTarget)
	}
	t.name = strings.ToLower(host)
	return t, nil
}

func hostPrefix(host string) (netip.Prefix, bool) {
	if a, err := netip.ParseAddr(host); err == nil {
		if a.Zone() != "" {
			return netip.Prefix{}, true // PrefixFrom would drop the zone
		}
		return netip.PrefixFrom(a, a.BitLen()), true
	}
	p, err := netip.ParsePrefix(host)
	return p, err == nil
}

func checkPrivatePrefix(p netip.Prefix) error {
	a := p.Addr()
	switch {
	case !p.IsValid(), a.Is4In6():
		return fmt.Errorf("%w: a zone or an IPv4-mapped address", ErrInvalidPrivateTarget)
	case p != p.Masked():
		return fmt.Errorf("%w: the prefix has bits set after its length", ErrInvalidPrivateTarget)
	case a.Is4() && p.Bits() < 8, a.Is6() && p.Bits() < 48:
		return fmt.Errorf("%w: the prefix is too short", ErrInvalidPrivateTarget)
	case !slices.ContainsFunc(privateSpace, func(space netip.Prefix) bool { return space.Contains(a) && space.Bits() <= p.Bits() }):
		return fmt.Errorf("%w: only private addresses need an entry", ErrInvalidPrivateTarget)
	case p.IsSingleIP() && checkPullAddress(a) != nil:
		return fmt.Errorf("%w: this address is never a target", ErrInvalidPrivateTarget)
	}
	return nil
}

// validTargetName accepts a DNS name of letters, digits and hyphens. A last
// label of digits would be read as an address by some resolvers.
func validTargetName(name string) bool {
	if len(name) == 0 || len(name) > 253 {
		return false
	}
	labels := strings.Split(strings.ToLower(name), ".")
	for _, label := range labels {
		if len(label) == 0 || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}
		for i := range len(label) {
			if c := label[i]; c != '-' && (c < '0' || c > '9') && (c < 'a' || c > 'z') {
				return false
			}
		}
	}
	last := labels[len(labels)-1]
	if _, err := strconv.ParseUint(last, 0, 64); err == nil || strings.Trim(last, "0123456789") == "" {
		return false
	}
	return last != "localhost"
}

// PlainHTTP says whether a pull may use http://.
type PlainHTTP int

// The modes of SPEC-0014 D78.
const (
	PlainHTTPOff     PlainHTTP = iota
	PlainHTTPPrivate           // only when every hop matches a PrivateTarget
	PlainHTTPAll               // also to public addresses
)

// PullPolicy configures NewPullClient.
type PullPolicy struct {
	Allow        []PrivateTarget
	PlainHTTP    PlainHTTP
	MaxRedirects int // 0 to MaxRedirectsLimit
	// Deny are the tuples of DialPolicy.Deny. Networks returns the subnets of
	// the Docker networks and Protected holds the addresses of the panel, each
	// on every port. All of them, and every address of a local interface, come
	// before Allow. Networks is asked for every connection, like the local
	// interfaces, because a network can appear while a pull waits; its error
	// ends the pull and stays visible to errors.Is.
	Deny      []netip.AddrPort
	Networks  func(context.Context) ([]netip.Prefix, error)
	Protected []netip.Addr
	// RootCAs, Resolver and Dialer are those of PublicConfig.
	RootCAs  *x509.CertPool
	Resolver Resolver
	Dialer   Dialer
}

// NewPublicPull returns the sender of a pull without a setting of the operator:
// the stream client of NewPublic, whose redirects carry no Referer.
func NewPublicPull(cfg PublicConfig) (Doer, error) {
	c, err := NewPublic(cfg)
	if err != nil {
		return Doer{}, err
	}
	c.stream.CheckRedirect = withoutReferer(c.stream.CheckRedirect)
	return c.Stream(), nil
}

// withoutReferer removes the Referer of the next hop. It has the whole previous
// URL, and the query of a download link can be a credential.
func withoutReferer(check func(*http.Request, []*http.Request) error) func(*http.Request, []*http.Request) error {
	return func(req *http.Request, via []*http.Request) error {
		req.Header.Del("Referer")
		return check(req, via)
	}
}

// NewPullClient returns the sender of a pull that may reach p.Allow besides
// public addresses. Every hop opens a connection of its own, so each one is
// resolved and checked again. An https URL never leads to http, and no hop
// learns the URL of the one before it.
func NewPullClient(p PullPolicy) (Doer, error) {
	d, err := newPullDialer(p)
	if err != nil {
		return Doer{}, err
	}
	return newPullClient(p, d), nil
}

func newPullDialer(p PullPolicy) (*PolicyDialer, error) {
	if len(p.Allow) > MaxPrivateTargets {
		return nil, fmt.Errorf("%w: at most %d entries", ErrInvalidPrivateTarget, MaxPrivateTargets)
	}
	if p.MaxRedirects < 0 || p.MaxRedirects > MaxRedirectsLimit {
		return nil, fmt.Errorf("safehttp: MaxRedirects must be 0..%d", MaxRedirectsLimit)
	}
	if p.PlainHTTP < PlainHTTPOff || p.PlainHTTP > PlainHTTPAll {
		return nil, errors.New("safehttp: unknown mode of plain http")
	}
	d, err := NewDialer(DialPolicy{Deny: p.Deny})
	if err != nil {
		return nil, err
	}
	if p.Networks == nil {
		return nil, fmt.Errorf("%w: no source for the Docker networks", ErrInvalidDialPolicy)
	}
	rules := &pullRules{allow: slices.Clone(p.Allow), networks: p.Networks, protected: map[netip.Addr]bool{}}
	for _, a := range p.Protected {
		if !a.IsValid() || a.Zone() != "" {
			return nil, fmt.Errorf("%w: invalid protected address", ErrInvalidDialPolicy)
		}
		rules.protected[a.Unmap()] = true
	}
	d.pull, d.resolver, d.dialer = rules, resolverOr(p.Resolver), dialerOr(p.Dialer)
	return d, nil
}

// pullRules are the rules of the pull dialer. Only newPullDialer sets them;
// DialPolicy cannot.
type pullRules struct {
	allow     []PrivateTarget
	networks  func(context.Context) ([]netip.Prefix, error)
	protected map[netip.Addr]bool
	// Of one connection: the DNS name of the URL, "" for an address, the
	// addresses of the local interfaces and the subnets of the Docker networks.
	name  string
	local map[netip.Addr]bool
	deny  []netip.Prefix
}

// forConnection returns the rules with the Docker networks of this moment.
func (r *pullRules) forConnection(ctx context.Context) (*pullRules, error) {
	networks, err := r.networks(ctx)
	if err != nil {
		return nil, fmt.Errorf("safehttp: Docker networks: %w", err)
	}
	rules := *r
	rules.local, rules.deny = map[netip.Addr]bool{}, make([]netip.Prefix, 0, len(networks))
	for _, prefix := range networks {
		if !prefix.IsValid() {
			return nil, fmt.Errorf("%w: invalid Docker network", ErrInvalidDialPolicy)
		}
		rules.deny = append(rules.deny, prefix.Masked())
	}
	return &rules, nil
}

// forName returns the dialer of one connection to host.
func (d *PolicyDialer) forName(host string) *PolicyDialer {
	if d.pull == nil {
		return d
	}
	view, rules := *d, *d.pull
	rules.name, view.pull = strings.ToLower(host), &rules
	return &view
}

// checkPullAddress refuses what is never a target: loopback, link-local,
// metadata and reserved addresses.
func checkPullAddress(a netip.Addr) error {
	if a.Is4In6() {
		return fmt.Errorf("%w: IPv4-mapped address", ErrBlockedAddress)
	}
	if err := (policy{}).check(a); err != nil {
		return err
	}
	if inAny(peerBlocked, a) {
		return fmt.Errorf("%w: %s is a node-local service address", ErrBlockedAddress, a)
	}
	return nil
}

// check decides on one resolved or connected address. What is always denied
// comes before the entries.
func (r *pullRules) check(ap netip.AddrPort, entriesOnly bool) error {
	a := ap.Addr()
	if err := checkPullAddress(a); err != nil {
		return err
	}
	if r.local[a] || r.protected[a] || inAny(r.deny, a) {
		return fmt.Errorf("%w: %s belongs to this node, the panel or a Docker network", ErrBlockedAddress, a)
	}
	named, listed := r.match(ap)
	if inAny(privateSpace, a) {
		if !listed {
			return fmt.Errorf("%w: no entry for this private address and port", ErrBlockedAddress)
		}
		return nil
	}
	if named {
		return fmt.Errorf("%w: the name of an entry has an address that is not private", ErrBlockedAddress)
	}
	if entriesOnly {
		return fmt.Errorf("%w: plain http needs an entry for every hop", ErrBlockedAddress)
	}
	return (policy{public: true}).check(a)
}

// match reports whether an entry has the name of the URL, and whether an entry
// lists the target with its port. An entry with an address or a prefix is only
// for a URL that names the address, and one with a name only for that name.
func (r *pullRules) match(ap netip.AddrPort) (named, listed bool) {
	for _, t := range r.allow {
		hit := t.prefix.Contains(ap.Addr())
		if r.name != "" || t.name != "" {
			hit = t.name == r.name
			named = named || hit
		}
		listed = listed || hit && slices.Contains(t.ports, ap.Port())
	}
	return named, listed
}

func newPullClient(p PullPolicy, d *PolicyDialer) Doer {
	protocols := new(http.Protocols)
	protocols.SetHTTP1(true)
	protocols.SetHTTP2(true)
	entries := *d
	entries.privateOnly = true
	t := &pullTransport{plain: p.PlainHTTP, all: newTransport(p.RootCAs, protocols, d), entries: newTransport(p.RootCAs, protocols, &entries)}
	t.all.DisableKeepAlives, t.entries.DisableKeepAlives = true, true
	return Doer{c: &http.Client{Transport: t, CheckRedirect: withoutReferer(func(req *http.Request, via []*http.Request) error {
		if len(via) > p.MaxRedirects {
			return fmt.Errorf("%w: more than %d redirects", ErrRedirect, p.MaxRedirects)
		}
		if req.URL.Scheme != "https" && (req.URL.Scheme != "http" || p.PlainHTTP == PlainHTTPOff || via[len(via)-1].URL.Scheme != "http") {
			return fmt.Errorf("%w: redirect to %q", ErrRedirect, req.URL.Scheme)
		}
		return nil
	})}}
}

// pullTransport picks the dialer of a hop.
type pullTransport struct {
	plain        PlainHTTP
	all, entries *http.Transport
}

func (t *pullTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.URL == nil || req.URL.User != nil || req.URL.Opaque != "" || req.Method != http.MethodGet ||
		req.URL.Scheme != "https" && (req.URL.Scheme != "http" || t.plain == PlainHTTPOff) ||
		req.Host != "" && !sameAuthority(req.Host, req.URL) {
		closeBody(req)
		return nil, fmt.Errorf("%w: a pull is a GET of %s", ErrWrongAuthority, redact(req.URL))
	}
	if t.plain == PlainHTTPPrivate && usedPlainHTTP(req) {
		return t.entries.RoundTrip(req)
	}
	return t.all.RoundTrip(req)
}

// usedPlainHTTP reports whether req or a hop before it used http://.
func usedPlainHTTP(req *http.Request) bool {
	for req != nil {
		if req.URL.Scheme == "http" {
			return true
		}
		if req.Response == nil {
			return false
		}
		req = req.Response.Request
	}
	return false
}
