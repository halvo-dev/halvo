//go:build halvo_e2e

package safehttp

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"fmt"
	"net/netip"
	"strconv"
)

// NewTestPeer exists only in builds with the halvo_e2e tag; release builds do
// not contain it (TASK-0698). It is PinnedPeer, except that rawURL may name a
// literal loopback address, as the node of an E2E run does that was started
// with --dev. The client reaches exactly this address and port. With https the
// pin counts as always. With http there is no certificate, and such a node
// reports no key, so spki must be empty.
func NewTestPeer(ctx context.Context, rawURL string, spki []byte) (*Peer, error) {
	target, err := parseAuthority(rawURL)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalidPeer, err)
	}
	addr, err := netip.ParseAddr(target.host)
	if err != nil || !addr.IsLoopback() || addr.Is4In6() || addr.Zone() != "" {
		return PinnedPeer(ctx, rawURL, spki)
	}
	var pin [sha256.Size]byte
	switch target.scheme {
	case "https":
		if target, pin, err = parsePinnedPeer(rawURL, spki); err != nil {
			return nil, err
		}
	case "http":
		if len(spki) != 0 {
			return nil, fmt.Errorf("%w: a node without TLS has no key", ErrInvalidPeer)
		}
	default:
		return nil, fmt.Errorf("%w: scheme must be https or http", ErrInvalidPeer)
	}
	port, err := strconv.ParseUint(target.port, 10, 16)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalidPeer, err)
	}
	dialer, err := NewDialer(DialPolicy{AllowLoopback: []netip.Addr{addr}, Ports: []uint16{uint16(port)}})
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalidPeer, err)
	}
	peer := newPeer(target, pin, &peerDialer{target: target, addrs: []netip.Addr{addr}, port: uint16(port), next: dialer})
	if target.scheme == "http" {
		peer.verify = func(*tls.ConnectionState) error { return nil }
	}
	return peer, nil
}
