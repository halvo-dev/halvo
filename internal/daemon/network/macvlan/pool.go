// Package macvlan owns the macvlan network mode (SPEC-0013 D1–D9, D22–D24,
// D27–D29, D32): the daemon-owned Docker network halvo-macvlan on the
// --macvlan-parent interface, the parent-device egress filter
// `netdev halvo_macvlan` in the host netns (primary layer, D23, D29) and,
// per macvlan server, a Halvo-owned sandbox container whose network
// namespace holds the guard table `inet halvo_guard` (second layer, D4, D5,
// D24). The server container joins the sandbox's namespace only after the
// guard is applied and verified (D4, D22); everything is re-verified every
// 10 s and on host address changes, and any deviation quarantines (D6, D8).
//
// Macvlan is IPv4 only in v1 (D32(2)): IPv6 is disabled in the sandbox
// netns, so the IPv6 allowances of D24/D27 reduce to "no IPv6 egress" and
// the guard drops every IPv6 packet that does not stay on loopback.
package macvlan

import (
	"errors"
	"net/netip"
	"strings"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/network"
)

// Code is a catalog error of contracts/errors.yaml.
type Code string

func (c Code) Error() string { return string(c) }
func (c Code) Code() string  { return string(c) }

const (
	// ErrUnavailable is macvlan_unavailable: the daemon has no
	// --macvlan-parent, the node has no pool, or the address or gateway
	// does not match the pool (D1, T-P04).
	ErrUnavailable Code = "macvlan_unavailable"
	// ErrGuardFailed is network_guard_failed: the network, the parent
	// filter, the sandbox or its guard could not be installed or verified,
	// or a netns identity check failed (D6, D22, D27(4), D28).
	ErrGuardFailed Code = "network_guard_failed"
)

// Names of D2, D4, D5 and D23.
const (
	NetworkName      = network.MacvlanNetworkName
	SandboxPrefix    = "halvo-net-"
	GuardFamily      = "inet"
	GuardTable       = "halvo_guard"
	ParentFamily     = "netdev"
	ParentTable      = "halvo_macvlan"
	HolderRepository = "halvo/netns-holder"
)

// Pool is the node's validated macvlan pool (NodeSettings.macvlan, IPv4).
type Pool struct {
	Subnet  netip.Prefix
	Gateway netip.Addr
	Range   netip.Prefix
}

// ParsePool validates a NodeSettings.macvlan pool: canonical IPv4 CIDRs, a
// subnet of prefix length 8–30, a gateway that is a host address of the
// subnet, and an ip_range inside the subnet that does not contain the
// gateway. nil is "no pool".
func ParsePool(p *daemonv1.MacvlanPool) (*Pool, error) {
	if p == nil {
		return nil, nil
	}
	bad := errors.New("macvlan: invalid pool")
	subnet, err := netip.ParsePrefix(p.GetSubnet())
	if err != nil || !subnet.Addr().Is4() || subnet != subnet.Masked() || subnet.Bits() < 8 || subnet.Bits() > 30 || subnet.String() != p.GetSubnet() {
		return nil, bad
	}
	gateway, err := netip.ParseAddr(p.GetGateway())
	if err != nil || !gateway.Is4() || gateway.String() != p.GetGateway() || !hostOf(subnet, gateway) {
		return nil, bad
	}
	r, err := netip.ParsePrefix(p.GetIpRange())
	if err != nil || !r.Addr().Is4() || r != r.Masked() || r.Bits() < subnet.Bits() || !subnet.Contains(r.Addr()) || r.Contains(gateway) || r.String() != p.GetIpRange() {
		return nil, bad
	}
	return &Pool{Subnet: subnet, Gateway: gateway, Range: r}, nil
}

// hostOf reports whether a is neither the network nor the broadcast
// address of p.
func hostOf(p netip.Prefix, a netip.Addr) bool {
	return p.Contains(a) && a != p.Addr() && a != lastAddr(p)
}

func lastAddr(p netip.Prefix) netip.Addr {
	b := p.Addr().As4()
	bits := p.Bits()
	for i := range 4 {
		keep := min(max(bits-8*i, 0), 8)
		b[i] |= byte(0xff >> keep)
	}
	return netip.AddrFrom4(b)
}

// Address checks a ServerSpec.network of mode MACVLAN against the pool: the
// address is a host address in ip_range and the gateway is the pool's
// (D1, D3, T-P04). Any mismatch is macvlan_unavailable.
func (p *Pool) Address(n *daemonv1.ServerNetwork) (netip.Addr, error) {
	if p == nil || n == nil {
		return netip.Addr{}, ErrUnavailable
	}
	a, err := netip.ParseAddr(n.GetAddressV4())
	if err != nil || !a.Is4() || a.String() != n.GetAddressV4() || !p.Range.Contains(a) || !hostOf(p.Subnet, a) || n.GetGateway() != p.Gateway.String() {
		return netip.Addr{}, ErrUnavailable
	}
	return a, nil
}

// key identifies what halvo-macvlan is created from (the ip_range is not
// part of the Docker network, so an ip_range-only change needs no
// recreation, TASK-0120 forward note).
func (p *Pool) key(parent string) string {
	return strings.Join([]string{parent, p.Subnet.String(), p.Gateway.String()}, "|")
}

// ValidParent checks the --macvlan-parent interface name before it reaches
// nft or Docker (S-12).
func ValidParent(name string) bool {
	if name == "" || len(name) > 15 || name == "." || name == ".." {
		return false
	}
	for _, r := range name {
		if (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && (r < '0' || r > '9') && r != '-' && r != '_' && r != '.' {
			return false
		}
	}
	return true
}
