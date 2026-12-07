// Package servicedestinations owns the immutable provider service address
// catalog shared by outbound HTTP and tenant network policy (SPEC-0002 D60/D61).
// It also owns the legacy link-local egress ranges of SPEC-0002 §10; general
// reserved and private ranges remain each caller's policy.
package servicedestinations

import "net/netip"

// Policy selects an explicit subset; provider facts do not make every caller's
// LAN or public-internet policy identical.
type Policy uint8

const (
	// HTTPAlways is refused by every safehttp client, even private authorities.
	HTTPAlways Policy = 1 << iota
	// HTTPPeer is additionally refused by pinned transfer peers (D45).
	HTTPPeer
	// ContainerEgress selects tenant destinations to block, refined by DNS53;
	// host-originated traffic is unaffected.
	ContainerEgress
	// DNS53 permits only TCP/UDP destination port 53 at these exact addresses
	// for container egress (D61); HTTP clients ignore this subset.
	DNS53
)

// Destination is a value copy of a provider service and its policy membership.
type Destination struct {
	Service  string
	Address  netip.Addr
	Policies Policy
}

// The backing array is never exposed. All accessors return values or fresh slices.
var catalog = [...]Destination{
	{"AWS/GCP/Azure/OCI instance metadata", netip.MustParseAddr("169.254.169.254"), HTTPAlways | ContainerEgress | DNS53},
	{"AWS instance metadata", netip.MustParseAddr("fd00:ec2::254"), HTTPAlways | ContainerEgress},
	{"GCP instance metadata", netip.MustParseAddr("fd20:ce::254"), HTTPAlways | ContainerEgress},
	{"OCI instance metadata", netip.MustParseAddr("fd00:c1::a9fe:a9fe"), HTTPAlways | ContainerEgress},
	{"Azure WireServer", netip.MustParseAddr("168.63.129.16"), HTTPAlways | ContainerEgress | DNS53},
	{"Alibaba instance metadata", netip.MustParseAddr("100.100.100.200"), HTTPAlways | ContainerEgress},
	{"Tailscale node-local resolver", netip.MustParseAddr("100.100.100.100"), HTTPPeer | ContainerEgress | DNS53},
	{"Tailscale node-local resolver", netip.MustParseAddr("fd7a:115c:a1e0::53"), HTTPPeer | ContainerEgress | DNS53},
	{"Akamai/Linode instance metadata", netip.MustParseAddr("fd00:a9fe:a9fe::1"), HTTPAlways | ContainerEgress},
	{"Scaleway instance metadata", netip.MustParseAddr("fd00:42::42"), HTTPAlways | ContainerEgress},
}

// containerLinkLocal preserves §10's range-wide drops in the egress subset.
// safehttp already rejects these ranges through netip's link-local predicates.
var containerLinkLocal = [...]netip.Prefix{
	netip.MustParsePrefix("169.254.0.0/16"),
	netip.MustParsePrefix("fe80::/10"),
}

// All returns an independent copy in stable rule-generation order.
func All() []Destination {
	return append([]Destination(nil), catalog[:]...)
}

// Prefixes returns the selected policy's ranges followed by exact service host
// prefixes. Every call returns fresh storage in stable rule-generation order.
func Prefixes(policy Policy) []netip.Prefix {
	var out []netip.Prefix
	if policy&ContainerEgress != 0 {
		out = append(out, containerLinkLocal[:]...)
	}
	for _, d := range catalog {
		if d.Policies&policy != 0 {
			out = append(out, netip.PrefixFrom(d.Address, d.Address.BitLen()))
		}
	}
	return out
}

// Contains reports membership, normalizing resolver-style mapped IPv4.
func Contains(policy Policy, a netip.Addr) bool {
	a = a.Unmap()
	if policy&ContainerEgress != 0 {
		for _, prefix := range containerLinkLocal {
			if prefix.Contains(a) {
				return true
			}
		}
	}
	for _, d := range catalog {
		if d.Policies&policy != 0 && d.Address == a {
			return true
		}
	}
	return false
}
