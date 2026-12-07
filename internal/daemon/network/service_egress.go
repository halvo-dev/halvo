package network

import (
	"fmt"
	"strings"

	"github.com/halvo/halvo/internal/shared/servicedestinations"
)

// ServiceDestinationDrops returns drop-only nft predicates for D60/D61. Callers
// prepend their existing tenant/source match. ipv6=false is the IPv4-only
// macvlan policy; its netns guard separately drops every IPv6 packet (D32(2)).
// DNS is exempted from the broad link-local range as well as exact host drops;
// no accept verdict bypasses the remaining host, panel or Docker rules.
func ServiceDestinationDrops(ipv6 bool) []string {
	var out []string
	dns := servicedestinations.Prefixes(servicedestinations.DNS53)
	for _, p := range servicedestinations.Prefixes(servicedestinations.ContainerEgress) {
		family := "ip"
		if p.Addr().Is6() {
			if !ipv6 {
				continue
			}
			family = "ip6"
		}
		match := fmt.Sprintf("%s daddr %s", family, p)
		if p.Bits() == p.Addr().BitLen() && servicedestinations.Contains(servicedestinations.DNS53, p.Addr()) {
			out = append(out, match+" meta l4proto != { tcp, udp } drop", match+" th dport != 53 drop")
			continue
		}
		var exceptions []string
		for _, resolver := range dns {
			if p.Contains(resolver.Addr()) {
				exceptions = append(exceptions, resolver.Addr().String())
			}
		}
		if len(exceptions) != 0 {
			match += fmt.Sprintf(" %s daddr != { %s }", family, strings.Join(exceptions, ", "))
		}
		out = append(out, match+" drop")
	}
	return out
}
