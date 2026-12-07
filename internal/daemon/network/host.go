package network

import (
	"errors"
	"net"
	"net/netip"
)

// ErrAllocationUnavailable is allocation_unavailable: a concrete binding or
// egress address is not configured on any host interface (SPEC-0005 D12).
const ErrAllocationUnavailable Code = "allocation_unavailable"

// interfaceAddrs is net.InterfaceAddrs; tests replace it.
var interfaceAddrs = net.InterfaceAddrs

// HostHasAddress reports whether a is usable as a host address for port
// publishing and egress (SPEC-0005 D12, § Behavior 3.2): the wildcards and
// IPv4 loopback 127.0.0.0/8 always are; any other address must be
// configured on a host interface, read once per call. It never resolves a
// name. A false result is allocation_unavailable for the caller.
func HostHasAddress(a netip.Addr) (bool, error) {
	if !a.IsValid() || a.Zone() != "" {
		return false, errors.New("network: invalid address")
	}
	a = a.Unmap()
	if a.IsUnspecified() || (a.Is4() && a.IsLoopback()) {
		return true, nil
	}
	addrs, err := interfaceAddrs()
	if err != nil {
		return false, err
	}
	for _, ia := range addrs {
		var ip net.IP
		switch v := ia.(type) {
		case *net.IPNet:
			ip = v.IP
		case *net.IPAddr:
			ip = v.IP
		default:
			continue
		}
		if got, ok := netip.AddrFromSlice(ip); ok && got.Unmap() == a {
			return true, nil
		}
	}
	return false, nil
}
