package safehttp

import (
	"errors"
	"fmt"
	"net/netip"

	"github.com/halvo/halvo/internal/shared/servicedestinations"
)

// ErrBlockedAddress matches every dial to an address outside the policy.
var ErrBlockedAddress = errors.New("safehttp: address not allowed")

// policy decides which resolved addresses a client may dial.
type policy struct {
	// public allows only globally routable unicast addresses (D-NET-02).
	public bool
	// loopback allows loopback addresses (dev mode only).
	loopback bool
	// onlyLoopback requires loopback addresses (plain HTTP in dev mode).
	onlyLoopback bool
}

func prefixes(ss ...string) []netip.Prefix {
	out := make([]netip.Prefix, len(ss))
	for i, s := range ss {
		out[i] = netip.MustParsePrefix(s)
	}
	return out
}

var (
	// alwaysBlocked holds the ranges no client ever dials, in addition to
	// what netip classifies as unspecified, link-local or multicast.
	alwaysBlocked = append(prefixes(
		"0.0.0.0/8",          // "this network"
		"255.255.255.255/32", // limited broadcast
		"::/96",              // deprecated IPv4-compatible IPv6 (except ::1)
		"fec0::/10",          // deprecated site-local
	), servicedestinations.Prefixes(servicedestinations.HTTPAlways)...)
	// sharedAddressSpace is RFC 6598 (CGNAT, Tailscale). Only a PinnedPeer
	// may dial exact addresses in it (SPEC-0011 D45); 100.100.100.200 inside
	// it stays refused through alwaysBlocked.
	sharedAddressSpace = prefixes("100.64.0.0/10")
	// peerBlocked holds Tailscale's node-local resolver ("quad100"), which a
	// PinnedPeer never dials although it lies in shared or ULA space (D45).
	peerBlocked = servicedestinations.Prefixes(servicedestinations.HTTPPeer)
	// nat64 and sixToFour embed an IPv4 address that is checked as well.
	nat64     = prefixes("64:ff9b::/96")
	sixToFour = prefixes("2002::/16")
	// publicIPv6 is the only space that IANA assigns to global unicast. The
	// rest of IPv6 is reserved or has another purpose, such as the
	// IPv4-translated ::ffff:0:a.b.c.d (RFC 2765).
	publicIPv6 = prefixes("2000::/3")

	// specialPurpose holds the IANA special-purpose ranges (RFC 6890 and
	// successors) that are not globally reachable unicast. The public mode
	// blocks them all (D-NET-02: incl. NAT64, CGNAT and 0.0.0.0/8), and
	// every IPv6 address outside publicIPv6.
	specialPurpose = prefixes(
		"0.0.0.0/8", "10.0.0.0/8", "100.64.0.0/10", "127.0.0.0/8", "169.254.0.0/16",
		"172.16.0.0/12", "192.0.0.0/24", "192.0.2.0/24", "192.88.99.0/24", "192.168.0.0/16",
		"198.18.0.0/15", "198.51.100.0/24", "203.0.113.0/24", "224.0.0.0/4", "240.0.0.0/4",
		"::/96", "::1/128", "64:ff9b::/96", "64:ff9b:1::/48", "100::/64", "2001::/23",
		"2001:db8::/32", "2002::/16", "3fff::/20", "5f00::/16", "fc00::/7", "fe80::/10",
		"fec0::/10", "ff00::/8",
	)
)

func inAny(list []netip.Prefix, a netip.Addr) bool {
	for _, p := range list {
		if p.Contains(a) {
			return true
		}
	}
	return false
}

// check returns nil if a may be dialed under p.
func (p policy) check(a netip.Addr) error {
	if !a.IsValid() {
		return fmt.Errorf("%w: invalid address", ErrBlockedAddress)
	}
	a = a.Unmap() // IPv4-mapped IPv6 is judged as the IPv4 address it names
	if a.Zone() != "" {
		return fmt.Errorf("%w: %s has a zone", ErrBlockedAddress, a)
	}
	switch {
	case a.IsUnspecified(), a.IsLinkLocalUnicast(), a.IsMulticast(),
		a.IsLinkLocalMulticast(), a.IsInterfaceLocalMulticast(),
		inAny(alwaysBlocked, a) && !a.IsLoopback(): // ::/96 contains ::1
		return fmt.Errorf("%w: %s is unspecified, link-local, multicast or reserved", ErrBlockedAddress, a)
	}
	if p.public {
		if !a.IsGlobalUnicast() || inAny(specialPurpose, a) || a.Is6() && !inAny(publicIPv6, a) {
			return fmt.Errorf("%w: %s is not a public unicast address", ErrBlockedAddress, a)
		}
		return nil
	}
	if embedded, ok := embeddedIPv4(a); ok {
		if err := p.check(embedded); err != nil {
			return fmt.Errorf("%w (embedded in %s)", err, a)
		}
	}
	if a.IsLoopback() {
		if !p.loopback {
			return fmt.Errorf("%w: loopback %s outside dev mode", ErrBlockedAddress, a)
		}
		return nil
	}
	if p.onlyLoopback {
		return fmt.Errorf("%w: plain HTTP is only allowed to loopback, not %s", ErrBlockedAddress, a)
	}
	// Private and public unicast: the operator named this authority.
	return nil
}

// embeddedIPv4 returns the IPv4 address inside a NAT64 (RFC 6052 /96) or
// 6to4 address.
func embeddedIPv4(a netip.Addr) (netip.Addr, bool) {
	if !a.Is6() {
		return netip.Addr{}, false
	}
	b := a.As16()
	switch {
	case inAny(nat64, a):
		return netip.AddrFrom4([4]byte{b[12], b[13], b[14], b[15]}), true
	case inAny(sixToFour, a):
		return netip.AddrFrom4([4]byte{b[2], b[3], b[4], b[5]}), true
	}
	return netip.Addr{}, false
}
