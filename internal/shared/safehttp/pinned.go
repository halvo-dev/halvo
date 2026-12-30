package safehttp

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"slices"
	"strconv"
	"strings"
)

var (
	// ErrInvalidPeer matches a PinnedPeer URL or pin that is refused at
	// construction.
	ErrInvalidPeer = errors.New("safehttp: invalid pinned peer")
	// ErrPeerKeyMismatch matches a connection or response whose TLS leaf
	// certificate does not carry the pinned public key.
	ErrPeerKeyMismatch = errors.New("safehttp: peer key does not match the pin")
)

// maxPeerURLBytes bounds the peer URL before it is parsed.
const maxPeerURLBytes = 2048

// Peer sends requests to one enrolled, key-pinned node (SPEC-0011 D28, D40).
// It exposes no settings, so no caller can widen it. Construct it with
// PinnedPeer; the zero value refuses every request.
type Peer struct {
	base      string
	target    *authority
	pin       [sha256.Size]byte
	dialer    *peerDialer
	transport *http.Transport
	client    *http.Client
	// large carries DoUpTo and DialWebSocket (pinned_stream.go).
	large *http.Transport
	// verify checks the connection of every response.
	verify func(*tls.ConnectionState) error
}

// PinnedPeer returns the client for node-to-node transfer streams to the
// target whose data-path URL is rawURL (https://host[:port], no user info,
// path, query or fragment) and whose data-path certificate's
// SubjectPublicKeyInfo has the SHA-256 spki (exactly 32 bytes, as the target
// reports it in Hello, SPEC-0011 D40).
//
// A host name is resolved once, here, under ctx and at most DialTimeout;
// every later dial goes only to those addresses, so a DNS change after
// construction cannot move the client. Every answer must be private
// (RFC 1918, IPv6 ULA), shared address space (100.64.0.0/10, e.g. Tailscale
// or CGNAT; SPEC-0011 D45) or public unicast; one other answer refuses the
// host. Loopback, link-local, metadata (including 100.100.100.200), reserved
// addresses and Tailscale's node-local resolver (100.100.100.100,
// fd7a:115c:a1e0::53) are always refused. The private and shared exceptions
// are exactly the resolved addresses, never a range, and exist only for this
// client. The dials go through a PolicyDialer (SPEC-0007 D64/D65) limited to
// these addresses and the URL's port, which also checks the connected peer;
// all attempts of one dial share one DialTimeout.
//
// TLS trusts no certificate authority: a connection is accepted only if the
// leaf certificate's SPKI SHA-256 equals spki. The check at every handshake
// is authoritative, and no request byte is sent before it passes; every
// response is checked again as defense in depth. Host name, chain and
// validity are not consulted; the pin is the identity. Redirects are refused, environment
// proxies ignored, response headers and bodies bounded by
// MaxResponseHeaderBytes and MaxResponseBytes, and the dial and handshake
// timeouts are the safehttp limits. A stream can be long, and the target
// checks and publishes it before it answers, so nothing here limits either:
// the caller bounds both with a deadline on the request context. DoUpTo and
// DialWebSocket have bounds of their own, also for the answer.
func PinnedPeer(ctx context.Context, rawURL string, spki []byte) (*Peer, error) {
	return newPinnedPeer(ctx, rawURL, spki, nil, nil)
}

func newPinnedPeer(ctx context.Context, rawURL string, spki []byte, r Resolver, raw Dialer) (*Peer, error) {
	target, pin, err := parsePinnedPeer(rawURL, spki)
	if err != nil {
		return nil, err
	}
	addrs, err := resolvePeer(ctx, resolverOr(r), target.host)
	if err != nil {
		return nil, err
	}
	port, _ := strconv.ParseUint(target.port, 10, 16) // checked by parsePinnedPeer
	p := DialPolicy{Ports: []uint16{uint16(port)}}
	shared := make(map[netip.Addr]bool)
	for _, a := range addrs {
		switch {
		case inAny(peerBlocked, a):
			return nil, fmt.Errorf("%w: %s is a node-local service address", ErrBlockedAddress, a)
		case a.IsPrivate():
			p.AllowPrivate = append(p.AllowPrivate, a)
		case inAny(sharedAddressSpace, a):
			shared[a] = true // exact addresses only (D45)
		}
	}
	policyDialer, err := NewDialer(p)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalidPeer, err)
	}
	policyDialer.dialer = dialerOr(raw)
	policyDialer.peer = true
	policyDialer.shared = shared
	// Check every answer once more through the dial policy itself, so the
	// construction refuses what the dialer would refuse later.
	for _, a := range addrs {
		if err := policyDialer.checkTuple(netip.AddrPortFrom(a, uint16(port))); err != nil {
			return nil, err
		}
	}
	return newPeer(target, pin, &peerDialer{target: target, addrs: addrs, port: uint16(port), next: policyDialer}), nil
}

// newPeer returns the client that reaches target through dialer.
func newPeer(target *authority, pin [sha256.Size]byte, dialer *peerDialer) *Peer {
	peer := &Peer{base: target.String(), target: target, pin: pin, dialer: dialer}
	peer.verify = peer.verifyResponse
	protocols := new(http.Protocols)
	protocols.SetHTTP1(true)
	protocols.SetHTTP2(true)
	peer.transport = peer.newTransport(protocols)
	// Do has no limit for the answer, unlike every other client of this
	// package: it would run from the last byte of the stream, and the work of
	// the target after it grows with the transfer. The deadline of the request
	// context bounds the wait (SPEC-0011 D10, D35).
	peer.transport.ResponseHeaderTimeout = 0
	peer.client = peer.newClient(&peerGuard{peer: peer, next: peer.transport})

	// Over HTTP/2 a response that nobody reads fills a buffer of up to 4 MiB
	// here; over HTTP/1.1 it waits at the sender. A WebSocket needs HTTP/1.1.
	http1 := new(http.Protocols)
	http1.SetHTTP1(true)
	peer.large = peer.newTransport(http1)
	peer.large.DisableCompression = true
	return peer
}

func (p *Peer) newClient(guard *peerGuard) *http.Client {
	return &http.Client{
		Transport:     guard,
		CheckRedirect: func(*http.Request, []*http.Request) error { return ErrRedirect },
	}
}

func (p *Peer) newTransport(protocols *http.Protocols) *http.Transport {
	return &http.Transport{
		Proxy:       nil, // never from the environment
		DialContext: p.dialer.DialContext,
		TLSClientConfig: &tls.Config{
			MinVersion: tls.VersionTLS12,
			// Chain and host name verification are replaced by the exact
			// key pin in VerifyConnection, which crypto/tls runs on every
			// handshake, resumed ones included. No CA can vouch for a peer.
			InsecureSkipVerify: true, //nolint:gosec // replaced by the SPKI pin (SPEC-0011 D28, D40)
			VerifyConnection:   p.verifyConnection,
			// No ClientSessionCache: sessions are never resumed.
		},
		TLSHandshakeTimeout:    TLSHandshakeTimeout,
		ResponseHeaderTimeout:  ResponseHeaderTimeout,
		MaxResponseHeaderBytes: MaxResponseHeaderBytes,
		IdleConnTimeout:        IdleConnTimeout,
		Protocols:              protocols,
	}
}

// parsePinnedPeer validates the URL and the pin without any lookup.
func parsePinnedPeer(rawURL string, spki []byte) (*authority, [sha256.Size]byte, error) {
	var pin [sha256.Size]byte
	if len(spki) != sha256.Size {
		return nil, pin, fmt.Errorf("%w: pin must be %d bytes", ErrInvalidPeer, sha256.Size)
	}
	copy(pin[:], spki)
	if pin == ([sha256.Size]byte{}) {
		return nil, pin, fmt.Errorf("%w: pin is unset", ErrInvalidPeer)
	}
	if len(rawURL) > maxPeerURLBytes {
		return nil, pin, fmt.Errorf("%w: URL too long", ErrInvalidPeer)
	}
	a, err := parseAuthority(rawURL)
	if err != nil {
		return nil, pin, fmt.Errorf("%w: %w", ErrInvalidPeer, err)
	}
	if a.scheme != "https" {
		return nil, pin, fmt.Errorf("%w: scheme must be https", ErrInvalidPeer)
	}
	if n, _ := strconv.Atoi(a.port); strconv.Itoa(n) != a.port {
		return nil, pin, fmt.Errorf("%w: port must be canonical", ErrInvalidPeer)
	}
	if !peerHost(a.host) {
		return nil, pin, fmt.Errorf("%w: host must be an IP literal or an ASCII DNS name", ErrInvalidPeer)
	}
	if ip, err := netip.ParseAddr(a.host); err == nil && (ip.Zone() != "" || ip.Is4In6() || ip.String() != a.host) {
		return nil, pin, fmt.Errorf("%w: zoned, IPv4-mapped or non-canonical address", ErrInvalidPeer)
	}
	return a, pin, nil
}

// peerHost accepts an IP literal or a lowercase ASCII DNS name with labels of
// letters, digits and inner hyphens. That keeps the transport's own host
// normalization (IDNA, case) from producing a dial address other than the
// one this client is bound to. A name whose last label is numeric (all
// digits, or 0x...) is refused: netip rejects forms such as 010.0.0.5,
// 0x7f.1 or 2130706433, and a libc resolver's inet_aton would read them as
// another address (WHATWG URL "ends in a number").
func peerHost(host string) bool {
	if _, err := netip.ParseAddr(host); err == nil {
		return true
	}
	if len(host) == 0 || len(host) > 253 {
		return false
	}
	last := host[strings.LastIndexByte(host, '.')+1:]
	if strings.HasPrefix(last, "0x") || strings.Trim(last, "0123456789") == "" {
		return false
	}
	label := 0
	for i := 0; i < len(host); i++ {
		c := host[i]
		switch {
		case c >= 'a' && c <= 'z', c >= '0' && c <= '9':
			label++
		case c == '-' && label > 0 && i+1 < len(host) && host[i+1] != '.':
			label++
		case c == '.' && label > 0 && i+1 < len(host):
			label = 0
			continue
		default:
			return false
		}
		if label > 63 {
			return false
		}
	}
	return true
}

// resolvePeer returns the fixed address set: the literal, or one bounded
// lookup whose answers are unmapped, deduplicated and never zoned.
func resolvePeer(ctx context.Context, r Resolver, host string) ([]netip.Addr, error) {
	if a, err := netip.ParseAddr(host); err == nil {
		return []netip.Addr{a}, nil
	}
	ctx, cancel := context.WithTimeout(ctx, DialTimeout)
	defer cancel()
	answers, err := r.LookupNetIP(ctx, "ip", host)
	if err != nil {
		return nil, fmt.Errorf("safehttp: resolve peer: %w", err)
	}
	if len(answers) == 0 || len(answers) > 64 {
		return nil, fmt.Errorf("%w: expected 1..64 DNS addresses", ErrBlockedAddress)
	}
	addrs := make([]netip.Addr, 0, len(answers))
	for _, a := range answers {
		if a.Zone() != "" {
			return nil, fmt.Errorf("%w: zoned DNS answer", ErrBlockedAddress)
		}
		if a = a.Unmap(); !slices.Contains(addrs, a) {
			addrs = append(addrs, a)
		}
	}
	return addrs, nil
}

// peerDialer dials only the addresses fixed at construction, each through
// the policy dialer, and only for the configured host and port.
type peerDialer struct {
	target *authority
	addrs  []netip.Addr
	port   uint16
	next   *PolicyDialer
}

func (d *peerDialer) DialContext(ctx context.Context, network, address string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(address)
	if err != nil || strings.ToLower(host) != d.target.host || port != d.target.port {
		return nil, fmt.Errorf("%w: dial to another address", ErrWrongAuthority)
	}
	// All attempts share one budget, as in PolicyDialer.DialContext.
	ctx, cancel := context.WithTimeout(ctx, DialTimeout)
	defer cancel()
	var errs []error
	for _, a := range d.addrs {
		if network == "tcp4" && !a.Is4() || network == "tcp6" && !a.Is6() {
			continue
		}
		conn, err := d.next.DialContext(ctx, network, netip.AddrPortFrom(a, d.port).String())
		if err == nil {
			return conn, nil
		}
		errs = append(errs, err)
		if budgetSpent(ctx) != nil {
			break
		}
	}
	if len(errs) == 0 {
		return nil, fmt.Errorf("%w: no usable address", ErrBlockedAddress)
	}
	return nil, errors.Join(errs...)
}

// verifyConnection accepts exactly the pinned leaf key. crypto/tls calls it
// during the handshake, before HandshakeComplete is set.
func (p *Peer) verifyConnection(cs tls.ConnectionState) error {
	if !p.pinned(cs.PeerCertificates) {
		return ErrPeerKeyMismatch
	}
	return nil
}

// verifyResponse is belt and braces for pooled connections: the handshake
// already checked the pin, and every response must come over a connection that
// has it.
func (p *Peer) verifyResponse(cs *tls.ConnectionState) error {
	if cs == nil || !cs.HandshakeComplete || !p.pinned(cs.PeerCertificates) {
		return ErrPeerKeyMismatch
	}
	return nil
}

func (p *Peer) pinned(certs []*x509.Certificate) bool {
	if len(certs) == 0 || certs[0] == nil {
		return false
	}
	got := sha256.Sum256(certs[0].RawSubjectPublicKeyInfo)
	return subtle.ConstantTimeCompare(got[:], p.pin[:]) == 1
}

// Do sends req to the pinned peer. See http.Client.Do. The response body is
// bounded by MaxResponseBytes.
func (p *Peer) Do(req *http.Request) (*http.Response, error) {
	if p == nil || p.client == nil {
		if req != nil {
			closeBody(req)
		}
		return nil, errors.New("safehttp: zero Peer")
	}
	return p.client.Do(req)
}

// BaseURL returns the normalized peer authority, for example
// "https://node2.example:8443".
func (p *Peer) BaseURL() string {
	if p == nil {
		return ""
	}
	return p.base
}

// CloseIdleConnections closes the peer's idle connections.
func (p *Peer) CloseIdleConnections() {
	if p != nil && p.transport != nil {
		p.transport.CloseIdleConnections()
		p.large.CloseIdleConnections()
	}
}

// peerGuard checks every request before the transport sees it and every
// response after it, and bounds the response body.
type peerGuard struct {
	peer *Peer
	next *http.Transport
	// limit is the bound of DoUpTo; zero is the one of Do.
	limit int64
	// upgrade is set for the handshake of DialWebSocket, the only request
	// that may ask for another protocol.
	upgrade bool
}

func (g *peerGuard) RoundTrip(req *http.Request) (*http.Response, error) {
	p := g.peer
	if req.URL == nil || req.URL.Opaque != "" || !p.target.matches(req.URL) ||
		req.Method == http.MethodConnect || (req.Header.Get("Upgrade") != "") != g.upgrade ||
		(req.Host != "" && !sameAuthority(req.Host, req.URL)) {
		closeBody(req)
		return nil, fmt.Errorf("%w: peer requests must go to %s", ErrWrongAuthority, p.target)
	}
	resp, err := g.next.RoundTrip(req)
	if err != nil {
		return nil, err
	}
	if err := p.verify(resp.TLS); err != nil {
		_ = resp.Body.Close()
		return nil, err
	}
	switch {
	case g.upgrade && resp.StatusCode == http.StatusSwitchingProtocols:
		return resp, nil // its body is the connection
	case resp.StatusCode == http.StatusSwitchingProtocols:
		// Nobody asked for it, and the end of the request context does not
		// end reading from such a body.
		_ = resp.Body.Close()
		return nil, ErrUnframedResponse
	case g.limit == 0:
		resp.Body = &limitedBody{rc: resp.Body, left: MaxResponseBytes}
		return resp, nil
	}
	if err := checkLarge(resp, g.limit); err != nil {
		_ = resp.Body.Close()
		return nil, err
	}
	resp.Body = &limitedBody{rc: resp.Body, left: g.limit}
	return resp, nil
}
