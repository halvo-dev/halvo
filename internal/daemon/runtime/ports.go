package runtime

import (
	"net/netip"
	"slices"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
)

// MaxBindings bounds ServerSpec.ports (SPEC-0005 D12, § Limits).
const MaxBindings = 100

// PortBinding is one validated binding of ServerSpec.ports (SPEC-0005 D6,
// D12): a literal host address (the wildcards 0.0.0.0 and :: included), the
// host port and the container port it maps to. The Docker runtime publishes
// it for TCP and UDP.
type PortBinding struct {
	HostIP                  netip.Addr
	HostPort, ContainerPort uint16
	Primary                 bool
}

// ValidateBindings refuses every invalid binding before any Docker call
// (D12, S-12, S-15) with validation_failed: at most MaxBindings, literal
// addresses in canonical netip text of the forms of D2 only (no names, no
// zones, no IPv4-mapped IPv6, no ::1, link-local or multicast), host and
// container ports 1024–65535, an additional binding mapped to the same port
// in the container, no host port of the daemon itself (ownPorts: the API
// and SFTP ports), no duplicate or wildcard-overlapping (host_ip,
// host_port), at most one primary, and IPv6 only when the Halvo bridge has
// IPv6 (bridgeIPv6).
func ValidateBindings(b []*daemonv1.PortBinding, ownPorts []uint16, bridgeIPv6 bool) ([]PortBinding, error) {
	if len(b) > MaxBindings {
		return nil, Failure("validation_failed")
	}
	out := make([]PortBinding, 0, len(b))
	for _, p := range b {
		if p == nil {
			return nil, Failure("validation_failed")
		}
		addr, ok := BindingAddr(p.GetHostIp())
		if !ok || !validPort(p.GetHostPort()) || !validPort(p.GetContainerPort()) {
			return nil, Failure("validation_failed")
		}
		if addr.Is6() && !bridgeIPv6 {
			return nil, Failure("validation_failed")
		}
		host, ctr := uint16(p.GetHostPort()), uint16(p.GetContainerPort()) //nolint:gosec // bounded by validPort
		if slices.Contains(ownPorts, host) {
			return nil, Failure("validation_failed")
		}
		out = append(out, PortBinding{HostIP: addr, HostPort: host, ContainerPort: ctr, Primary: p.GetPrimary()})
	}
	if err := CheckBindings(out); err != nil {
		return nil, err
	}
	return out, nil
}

// CheckBindings is the part of ValidateBindings that needs no daemon
// configuration; the Docker runtime runs it again on Launch.Ports before
// any effect.
func CheckBindings(b []PortBinding) error {
	if len(b) > MaxBindings {
		return Failure("validation_failed")
	}
	primaries := 0
	for i, p := range b {
		if a, ok := BindingAddr(p.HostIP.String()); !ok || a != p.HostIP || !validPort(uint32(p.HostPort)) || !validPort(uint32(p.ContainerPort)) {
			return Failure("validation_failed")
		}
		if p.Primary {
			primaries++
		} else if p.ContainerPort != p.HostPort {
			// D6: an additional allocation keeps its port inside the container.
			return Failure("validation_failed")
		}
		for _, q := range b[:i] {
			if q.HostPort == p.HostPort && overlap(p.HostIP, q.HostIP) {
				return Failure("validation_failed")
			}
		}
	}
	if primaries > 1 {
		return Failure("validation_failed")
	}
	return nil
}

// overlap reports whether two host addresses bind the same socket space:
// equal, or a wildcard and an address of its family.
func overlap(a, b netip.Addr) bool {
	if a == b {
		return true
	}
	if a.Is4() != b.Is4() {
		return false
	}
	return a.IsUnspecified() || b.IsUnspecified()
}

func validPort(p uint32) bool { return p >= 1024 && p <= 65535 }

// reservedIPv4 are IPv4 blocks no host interface can publish on besides the
// wildcard: "this network" 0.0.0.0/8 (RFC 1122).
var reservedIPv4 = netip.MustParsePrefix("0.0.0.0/8")

// ipv4Compatible is the deprecated IPv4-compatible IPv6 block ::/96 (RFC
// 4291); only its "::" is allowed (the wildcard).
var ipv4Compatible = netip.MustParsePrefix("::/96")

// BindingAddr parses a host address of D2 in canonical netip text: global,
// private and shared-address-space unicast IPv4 and IPv6, IPv4 loopback
// 127.0.0.0/8 and the wildcards 0.0.0.0 and ::. Names, zones, IPv4-mapped
// IPv6, ::1, link-local, multicast and other unspecified forms are refused.
func BindingAddr(s string) (netip.Addr, bool) {
	a, err := netip.ParseAddr(s)
	if err != nil || a.String() != s || a.Zone() != "" || a.Is4In6() {
		return netip.Addr{}, false
	}
	if a.IsUnspecified() {
		return a, true
	}
	if a.Is4() {
		if a.IsLoopback() {
			return a, true
		}
		if reservedIPv4.Contains(a) || !a.IsGlobalUnicast() {
			return netip.Addr{}, false
		}
		return a, true
	}
	if ipv4Compatible.Contains(a) || !a.IsGlobalUnicast() {
		return netip.Addr{}, false
	}
	return a, true
}

// EgressAddr parses ServerSpec.egress_ip (D10): an address of BindingAddr
// that is concrete and not loopback. Empty means the default egress and
// returns the zero Addr.
func EgressAddr(s string) (netip.Addr, bool) {
	if s == "" {
		return netip.Addr{}, true
	}
	a, ok := BindingAddr(s)
	if !ok || a.IsUnspecified() || a.IsLoopback() {
		return netip.Addr{}, false
	}
	return a, true
}

// ValidateEgress checks ServerSpec.egress_ip against the validated bindings
// (D10, D12): empty, or the concrete, non-loopback address of the primary
// binding; IPv6 only when the Halvo bridge has IPv6. Anything else is
// validation_failed. The zero Addr means the default egress.
func ValidateEgress(s string, b []PortBinding, bridgeIPv6 bool) (netip.Addr, error) {
	a, ok := EgressAddr(s)
	if !ok {
		return netip.Addr{}, Failure("validation_failed")
	}
	if !a.IsValid() {
		return a, nil
	}
	if a.Is6() && !bridgeIPv6 {
		return netip.Addr{}, Failure("validation_failed")
	}
	for _, p := range b {
		if p.Primary && p.HostIP == a {
			return a, nil
		}
	}
	return netip.Addr{}, Failure("validation_failed")
}
