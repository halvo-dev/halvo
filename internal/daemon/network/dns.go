package network

import (
	"net/netip"
	"slices"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
)

const dnsPort = 53

var invalidResolverRanges = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),
	netip.MustParsePrefix("::/96"),
}

// ContainerDNS validates and canonicalizes the explicit game bridge resolvers.
// The empty list leaves resolver selection to Docker.
func ContainerDNS(s *daemonv1.NodeSettings) ([]netip.Addr, error) {
	raw := s.GetDnsServers()
	if len(raw) > 3 || len(raw) > 0 && len(s.GetProtectedTuples()) > 64 {
		return nil, ErrAccessProtected
	}
	var resolvers []netip.Addr
	for _, value := range raw {
		addr, err := netip.ParseAddr(value)
		if err != nil || len(value) > 45 || !validAccessAddress(addr) ||
			slices.ContainsFunc(invalidResolverRanges, func(p netip.Prefix) bool { return p.Contains(addr) }) {
			return nil, ErrAccessProtected
		}
		local, err := HostHasAddress(addr)
		if err != nil || local {
			return nil, ErrAccessProtected
		}
		for _, tuple := range s.GetProtectedTuples() {
			if tuple.GetPort() != dnsPort {
				continue
			}
			protected, err := netip.ParseAddr(tuple.GetAddress())
			if err != nil || protected.IsUnspecified() || protected.Unmap().WithZone("") == addr {
				return nil, ErrAccessProtected
			}
		}
		if slices.Contains(resolvers, addr) {
			return nil, ErrAccessProtected
		}
		resolvers = append(resolvers, addr)
	}
	return resolvers, nil
}

// ValidateDNS also rejects the panel authority when it is on the DNS port.
func (g *Guard) ValidateDNS(s *daemonv1.NodeSettings) ([]netip.Addr, error) {
	resolvers, err := ContainerDNS(s)
	if err != nil {
		return nil, err
	}
	addrs, port := g.Panel()
	if port == dnsPort {
		for _, addr := range addrs {
			if slices.Contains(resolvers, addr.Unmap()) {
				return nil, ErrAccessProtected
			}
		}
	}
	return resolvers, nil
}
