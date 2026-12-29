package safehttp

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net"
	"net/http"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"time"
)

// DialPolicy adds exact private/loopback exceptions to the public unicast
// policy. Exceptions never allow reserved, metadata, link-local, unspecified,
// multicast, zoned or IPv4-mapped addresses. No CIDRs are accepted.
type DialPolicy struct {
	AllowPrivate  []netip.Addr // RFC 1918 / IPv6 ULA addresses only
	AllowLoopback []netip.Addr // literal loopback addresses only
	Ports         []uint16     // required with exceptions; otherwise empty permits nonzero ports
	// Deny takes precedence over exceptions and the public baseline. An
	// unspecified IP denies its port on the entire loopback range, every current
	// local interface address and ProtectedAddresses, across both families.
	Deny []netip.AddrPort
	// ProtectedAddresses adds the panel public URL/DSN's resolved addresses to
	// wildcard denies (e.g. a public NAT address absent from local interfaces).
	// It grants no access. Resolver-style mapped IPv4 values are normalized.
	ProtectedAddresses []netip.Addr
}

// ErrInvalidDialPolicy identifies an invalid exception or port in a policy.
var ErrInvalidDialPolicy = errors.New("safehttp: invalid dial policy")

// PolicyDialer is an immutable, concurrency-safe TCP dialer implementing Dialer.
// Construct it with NewDialer; the zero value refuses every connection.
type PolicyDialer struct {
	private    map[netip.Addr]bool
	loopback   map[netip.Addr]bool
	ports      map[uint16]bool
	deny       map[netip.AddrPort]bool
	wildcard   map[uint16]bool
	interfaces func() ([]net.Addr, error)
	// A source without context support may outlive a canceled dial. One slot
	// bounds such OS calls per dialer, including its shared HTTP transports.
	interfaceSlots chan struct{}
	resolver       Resolver
	dialer         Dialer
	privateOnly    bool // plaintext HTTP must not reach a public address
	// peer marks the dialer of a PinnedPeer (SPEC-0011 D45): it refuses
	// peerBlocked and admits the exact shared-address-space answers in
	// shared. Only newPinnedPeer sets either; DialPolicy cannot.
	peer   bool
	shared map[netip.Addr]bool
	// pull holds the rules of a remote pull (SPEC-0014 D78). Only
	// newPullDialer sets it; DialPolicy cannot.
	pull *pullRules
}

var _ Dialer = (*PolicyDialer)(nil)

// NewDialer copies and validates p. Only the listed private and loopback
// addresses are exceptions; public addresses remain subject to the public rules.
func NewDialer(p DialPolicy) (*PolicyDialer, error) {
	return newPolicyDialer(p, net.InterfaceAddrs)
}

func newPolicyDialer(p DialPolicy, interfaces func() ([]net.Addr, error)) (*PolicyDialer, error) {
	if len(p.Ports) == 0 && (len(p.AllowPrivate) != 0 || len(p.AllowLoopback) != 0) {
		return nil, fmt.Errorf("%w: exceptions require explicit ports", ErrInvalidDialPolicy)
	}
	d := &PolicyDialer{
		private: make(map[netip.Addr]bool), loopback: make(map[netip.Addr]bool),
		ports: make(map[uint16]bool), resolver: resolverOr(nil), dialer: dialerOr(nil),
	}
	for _, entry := range []struct {
		addrs []netip.Addr
		dest  map[netip.Addr]bool
		valid func(netip.Addr) bool
	}{
		{p.AllowPrivate, d.private, netip.Addr.IsPrivate},
		{p.AllowLoopback, d.loopback, netip.Addr.IsLoopback},
	} {
		for _, a := range entry.addrs {
			if a.Is4In6() || !entry.valid(a) || (policy{loopback: true}).check(a) != nil {
				return nil, fmt.Errorf("%w: invalid exception %s", ErrInvalidDialPolicy, a)
			}
			entry.dest[a] = true
		}
	}
	for _, port := range p.Ports {
		if port == 0 {
			return nil, fmt.Errorf("%w: port zero", ErrInvalidDialPolicy)
		}
		d.ports[port] = true
	}
	if err := d.compileDeny(p); err != nil {
		return nil, err
	}
	d.interfaces = interfaces
	d.interfaceSlots = make(chan struct{}, 1)
	return d, nil
}

func (d *PolicyDialer) compileDeny(p DialPolicy) error {
	d.deny = make(map[netip.AddrPort]bool)
	d.wildcard = make(map[uint16]bool)
	for _, ap := range p.Deny {
		if !ap.IsValid() || ap.Port() == 0 || ap.Addr().Zone() != "" {
			return fmt.Errorf("%w: invalid deny tuple", ErrInvalidDialPolicy)
		}
		a := ap.Addr().Unmap()
		if a.IsUnspecified() {
			d.wildcard[ap.Port()] = true
		} else {
			d.deny[netip.AddrPortFrom(a, ap.Port())] = true
		}
	}
	if len(p.ProtectedAddresses) != 0 && len(d.wildcard) == 0 {
		return fmt.Errorf("%w: ProtectedAddresses requires a wildcard deny port", ErrInvalidDialPolicy)
	}
	for _, a := range p.ProtectedAddresses {
		if !a.IsValid() || a.Zone() != "" || a.Unmap().IsUnspecified() || a.Unmap().IsMulticast() {
			return fmt.Errorf("%w: invalid protected address", ErrInvalidDialPolicy)
		}
		for port := range d.wildcard {
			d.deny[netip.AddrPortFrom(a.Unmap(), port)] = true
		}
	}
	return nil
}

// withInterfaces returns a connection-local view. Shared policy maps stay
// immutable; an OS lookup that ignores cancellation holds the sole lookup slot
// until it finishes, so later callers wait only within their own dial context.
func (d *PolicyDialer) withInterfaces(ctx context.Context) (*PolicyDialer, error) {
	if len(d.wildcard) == 0 && d.pull == nil {
		return d, nil
	}
	select {
	case d.interfaceSlots <- struct{}{}:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	type result struct {
		addresses []net.Addr
		err       error
	}
	done := make(chan result, 1)
	go func() {
		defer func() { <-d.interfaceSlots }()
		addresses, err := d.interfaces()
		done <- result{addresses, err}
	}()
	var local result
	select {
	case local = <-done:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	if local.err != nil {
		return nil, fmt.Errorf("%w: enumerate local interfaces: %w", ErrBlockedAddress, local.err)
	}
	view := *d
	view.deny = maps.Clone(d.deny)
	if d.pull != nil {
		rules, err := d.pull.forConnection(ctx)
		if err != nil {
			return nil, err
		}
		view.pull = rules
	}
	for _, address := range local.addresses {
		prefix, err := netip.ParsePrefix(address.String())
		if err != nil {
			return nil, fmt.Errorf("%w: invalid local interface address", ErrBlockedAddress)
		}
		if view.pull != nil {
			view.pull.local[prefix.Addr().Unmap()] = true
		}
		for port := range d.wildcard {
			view.deny[netip.AddrPortFrom(prefix.Addr().Unmap(), port)] = true
		}
	}
	return &view, nil
}

func (d *PolicyDialer) checkTuple(ap netip.AddrPort) error {
	if d.deny[ap] || d.wildcard[ap.Port()] && ap.Addr().IsLoopback() || ap.Port() == 0 || len(d.ports) != 0 && !d.ports[ap.Port()] {
		return fmt.Errorf("%w: protected or unlisted port/address tuple", ErrBlockedAddress)
	}
	if d.pull != nil {
		return d.pull.check(ap, d.privateOnly)
	}
	return d.check(ap.Addr())
}

func (d *PolicyDialer) check(a netip.Addr) error {
	if a.Is4In6() {
		return fmt.Errorf("%w: IPv4-mapped address", ErrBlockedAddress)
	}
	if err := (policy{loopback: true}).check(a); err != nil {
		return err
	}
	if d.peer && inAny(peerBlocked, a) {
		return fmt.Errorf("%w: %s is a node-local service address", ErrBlockedAddress, a)
	}
	if d.private[a] && a.IsPrivate() || d.loopback[a] && a.IsLoopback() || d.shared[a] && inAny(sharedAddressSpace, a) {
		return nil
	}
	if d.privateOnly {
		return fmt.Errorf("%w: plaintext HTTP requires an exact private or loopback exception", ErrBlockedAddress)
	}
	return (policy{public: true}).check(a)
}

// DialContext resolves once, checks every answer before dialing a literal IP,
// and verifies the exact connected IP and port. One blocked answer refuses the
// entire host, even for tcp4/tcp6. DNS and all attempts share DialTimeout (or the
// caller's earlier deadline); network must be tcp, tcp4 or tcp6.
func (d *PolicyDialer) DialContext(ctx context.Context, network, address string) (net.Conn, error) {
	if d == nil || d.resolver == nil || d.dialer == nil {
		return nil, ErrInvalidDialPolicy
	}
	if network != "tcp" && network != "tcp4" && network != "tcp6" {
		return nil, fmt.Errorf("safehttp: network %q not allowed", network)
	}
	host, port, err := net.SplitHostPort(address)
	if err != nil || host == "" || len(host) > 253 {
		return nil, fmt.Errorf("safehttp: invalid TCP address")
	}
	pn, err := strconv.ParseUint(port, 10, 16)
	if err != nil || pn == 0 || len(d.ports) != 0 && !d.ports[uint16(pn)] {
		return nil, fmt.Errorf("%w: port is not allowed", ErrBlockedAddress)
	}
	ctx, cancel := context.WithTimeout(ctx, DialTimeout)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var addrs []netip.Addr
	resolved := false
	if a, err := netip.ParseAddr(host); err == nil {
		if a.Is4In6() {
			return nil, fmt.Errorf("%w: IPv4-mapped literal", ErrBlockedAddress)
		}
		addrs = []netip.Addr{a}
	} else {
		resolved = true
		d = d.forName(host)
		addrs, err = d.resolver.LookupNetIP(ctx, "ip", strings.ToLower(host))
		if err != nil {
			return nil, fmt.Errorf("safehttp: resolve: %w", err)
		}
	}
	if len(addrs) == 0 || len(addrs) > 64 {
		return nil, fmt.Errorf("%w: expected 1..64 DNS addresses", ErrBlockedAddress)
	}
	// Do not retain resolver-owned storage across calls into the raw dialer.
	addrs = slices.Clone(addrs)
	view, err := d.withInterfaces(ctx)
	if err != nil {
		return nil, err
	}
	for i, a := range addrs {
		if resolved {
			if a.Zone() != "" {
				return nil, fmt.Errorf("%w: zoned DNS answer", ErrBlockedAddress)
			}
			a = a.Unmap()
			addrs[i] = a
		}
		if err := view.checkTuple(netip.AddrPortFrom(a, uint16(pn))); err != nil {
			return nil, err
		}
	}
	var errs []error
	for i, a := range addrs {
		if network == "tcp4" && !a.Is4() || network == "tcp6" && !a.Is6() {
			continue
		}
		if err := budgetSpent(ctx); err != nil {
			return nil, err
		}
		want := netip.AddrPortFrom(a, uint16(pn))
		if i != 0 {
			view, err = d.withInterfaces(ctx)
			if err != nil {
				return nil, err
			}
			for _, answer := range addrs {
				if err := view.checkTuple(netip.AddrPortFrom(answer, uint16(pn))); err != nil {
					return nil, err
				}
			}
		}
		conn, err := d.dialer.DialContext(ctx, network, want.String())
		if err != nil {
			errs = append(errs, err)
			continue
		}
		view, err = d.withInterfaces(ctx)
		if err != nil {
			_ = conn.Close()
			return nil, err
		}
		if err := view.checkConnected(conn, want); err != nil {
			_ = conn.Close()
			return nil, err
		}
		if err := budgetSpent(ctx); err != nil {
			_ = conn.Close()
			return nil, err
		}
		return conn, nil
	}
	if len(errs) == 0 {
		return nil, fmt.Errorf("%w: no usable address", ErrBlockedAddress)
	}
	return nil, errors.Join(errs...)
}

// budgetSpent reports whether the shared dial budget of ctx is used up: ctx
// is done or its deadline has passed. A context derived with an equal
// deadline, like the raw net.Dialer's own Timeout or a nested DialTimeout,
// runs its own timer and can expire before ctx.Err() is set, so ctx.Err()
// alone would let another attempt start after the budget ran out.
func budgetSpent(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if deadline, ok := ctx.Deadline(); ok && !time.Now().Before(deadline) {
		return context.DeadlineExceeded
	}
	return nil
}

func (d *PolicyDialer) checkConnected(conn net.Conn, want netip.AddrPort) error {
	remote := conn.RemoteAddr()
	if remote == nil {
		return ErrBlockedAddress
	}
	ap, err := netip.ParseAddrPort(remote.String())
	if err != nil {
		return ErrBlockedAddress
	}
	if err := d.checkTuple(ap); err != nil {
		return err
	}
	if ap != want {
		return fmt.Errorf("%w: connected address differs from checked address", ErrBlockedAddress)
	}
	return nil
}

// NewClientWithPolicy returns a client with the safehttp timeouts, TLS
// verification, Host binding and unary body limit. It ignores environment
// proxies and refuses redirects. HTTPS follows p; plaintext HTTP requires an
// exact private/loopback exception. Invalid policies produce a client whose
// requests fail with ErrInvalidDialPolicy before any lookup or connection.
// Its Transport keeps the policy private and supports CloseIdleConnections.
// Create one client per owner; never mutate its exported http.Client settings
// after handing it to other callers, since replacing Transport removes guards.
func NewClientWithPolicy(p DialPolicy) *http.Client {
	d, err := NewDialer(p)
	return newPolicyClient(d, err)
}

func newPolicyClient(d *PolicyDialer, err error) *http.Client {
	t := &policyTransport{err: err}
	if err == nil {
		protocols := new(http.Protocols)
		protocols.SetHTTP1(true)
		protocols.SetHTTP2(true)
		t.https = newTransport(nil, protocols, d)
		private := *d
		private.privateOnly = true
		t.http = newTransport(nil, protocols, &private)
	}
	return &http.Client{
		Transport: t, Timeout: UnaryTimeout,
		CheckRedirect: func(*http.Request, []*http.Request) error { return ErrRedirect },
	}
}

type policyTransport struct {
	https *http.Transport
	http  *http.Transport
	err   error
}

func (t *policyTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if t.err != nil {
		closeBody(req)
		return nil, t.err
	}
	if req.URL == nil || req.URL.User != nil || req.URL.Opaque != "" ||
		(req.URL.Scheme != "https" && req.URL.Scheme != "http") ||
		req.Method == http.MethodConnect || req.Header.Get("Upgrade") != "" ||
		(req.Host != "" && !sameAuthority(req.Host, req.URL)) {
		closeBody(req)
		return nil, ErrWrongAuthority
	}
	tr := t.https
	if req.URL.Scheme == "http" {
		tr = t.http
	}
	resp, err := tr.RoundTrip(req)
	if err == nil {
		resp.Body = &limitedBody{rc: resp.Body, left: MaxResponseBytes}
	}
	return resp, err
}

func (t *policyTransport) CloseIdleConnections() {
	if t.https != nil {
		t.https.CloseIdleConnections()
		t.http.CloseIdleConnections()
	}
}
