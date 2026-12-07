package network_test

import (
	"errors"
	"fmt"
	"net/netip"
	"strings"
	"testing"

	"github.com/halvo/halvo/internal/daemon/network"
	"github.com/halvo/halvo/internal/daemon/network/macvlan"
	"github.com/halvo/halvo/internal/shared/safehttp"
	"github.com/halvo/halvo/internal/shared/servicedestinations"
)

// Independent regression oracle for DAEMON-01: adding an address to safehttp
// must not leave either container boundary behind.
func TestAttackMetadataEgressCatalogue(t *testing.T) {
	c := network.Config{Bridge: network.BridgeName, IPv4: netip.MustParsePrefix(network.DefaultIPv4), IPv6: netip.MustParsePrefix(network.DefaultIPv6)}
	bridge, err := network.Ruleset(c)
	if err != nil {
		t.Fatal(err)
	}
	p := macvlan.Pool{Subnet: netip.MustParsePrefix("192.168.50.0/24"), Gateway: netip.MustParseAddr("192.168.50.1"), Range: netip.MustParsePrefix("192.168.50.128/26")}
	parent, err := macvlan.ParentRuleset("eth0", p, macvlan.Inputs{})
	if err != nil {
		t.Fatal(err)
	}
	guard, err := macvlan.GuardRuleset(netip.MustParseAddr("192.168.50.130"), p, macvlan.Inputs{})
	if err != nil {
		t.Fatal(err)
	}
	d, err := safehttp.NewDialer(safehttp.DialPolicy{})
	if err != nil {
		t.Fatal(err)
	}
	for _, destination := range servicedestinations.All() {
		t.Run(destination.Service+"/"+destination.Address.String(), func(t *testing.T) {
			a := destination.Address
			if destination.Policies&servicedestinations.HTTPAlways != 0 {
				if _, err := safehttp.NewDialer(safehttp.DialPolicy{AllowPrivate: []netip.Addr{a}, Ports: []uint16{80}}); !errors.Is(err, safehttp.ErrInvalidDialPolicy) {
					t.Fatalf("metadata authority exception accepted: %s: %v", a, err)
				}
			}
			if conn, err := d.DialContext(t.Context(), "tcp", netip.AddrPortFrom(a, 80).String()); !errors.Is(err, safehttp.ErrBlockedAddress) {
				if conn != nil {
					_ = conn.Close()
				}
				t.Fatalf("safehttp accepted %s: %v", a, err)
			}
			family := "ip"
			if a.Is6() {
				family = "ip6"
			}
			verdict := "drop"
			if servicedestinations.Contains(servicedestinations.DNS53, a) {
				verdict = "th dport != 53 drop"
				if !strings.Contains(bridge, fmt.Sprintf("%s daddr %s/%d meta l4proto != { tcp, udp } drop\n", family, a, a.BitLen())) {
					t.Error("DNS exception admits non-TCP/UDP traffic")
				}
			}
			if !strings.Contains(bridge, fmt.Sprintf("iifname %q %s daddr %s/%d %s\n", network.BridgeName, family, a, a.BitLen(), verdict)) {
				t.Errorf("bridge missing %s", a)
			}
			if a.Is4() {
				want := fmt.Sprintf("ip daddr %s/32 %s\n", a, verdict)
				if !strings.Contains(parent, want) || !strings.Contains(guard, want) {
					t.Errorf("macvlan missing %s", a)
				}
			} else if !strings.Contains(guard, "meta nfproto ipv6 drop\n") {
				t.Error("IPv4-only macvlan must drop all IPv6")
			}
		})
	}
}
