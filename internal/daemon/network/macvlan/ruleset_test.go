package macvlan

import (
	"errors"
	"net/netip"
	"strings"
	"testing"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
)

func testPool() *daemonv1.MacvlanPool {
	return &daemonv1.MacvlanPool{Subnet: "192.168.50.0/24", Gateway: "192.168.50.1", IpRange: "192.168.50.128/26"}
}

func mustPool(t *testing.T) Pool {
	t.Helper()
	p, err := ParsePool(testPool())
	if err != nil || p == nil {
		t.Fatalf("pool: %v", err)
	}
	return *p
}

// D1, D28, D32(2): the pool is IPv4 and canonical; the gateway is a host
// address of the subnet outside ip_range.
func TestParsePool(t *testing.T) {
	p := mustPool(t)
	if p.Subnet.String() != "192.168.50.0/24" || p.Gateway.String() != "192.168.50.1" || p.Range.String() != "192.168.50.128/26" {
		t.Fatalf("pool %+v", p)
	}
	if got, err := ParsePool(nil); got != nil || err != nil {
		t.Fatalf("nil pool: %v %v", got, err)
	}
	for _, bad := range []*daemonv1.MacvlanPool{
		{Subnet: "192.168.50.1/24", Gateway: "192.168.50.1", IpRange: "192.168.50.128/26"}, // not masked
		{Subnet: "192.168.50.0/31", Gateway: "192.168.50.0", IpRange: "192.168.50.0/31"},   // too small
		{Subnet: "10.0.0.0/7", Gateway: "10.0.0.1", IpRange: "10.0.1.0/24"},                // too large
		{Subnet: "fd00::/64", Gateway: "fd00::1", IpRange: "fd00::/80"},                    // IPv6
		{Subnet: "192.168.50.0/24", Gateway: "192.168.51.1", IpRange: "192.168.50.128/26"}, // gateway outside
		{Subnet: "192.168.50.0/24", Gateway: "192.168.50.0", IpRange: "192.168.50.128/26"}, // network address
		{Subnet: "192.168.50.0/24", Gateway: "192.168.50.255", IpRange: "192.168.50.128/26"},
		{Subnet: "192.168.50.0/24", Gateway: "192.168.50.130", IpRange: "192.168.50.128/26"}, // gateway in range
		{Subnet: "192.168.50.0/24", Gateway: "192.168.50.1", IpRange: "192.168.51.0/26"},     // range outside
		{Subnet: "192.168.50.0/24", Gateway: "192.168.50.1", IpRange: "192.168.48.0/22"},     // range wider
		{Subnet: "192.168.050.0/24", Gateway: "192.168.50.1", IpRange: "192.168.50.128/26"},  // not canonical
		{Subnet: "192.168.50.0/24", Gateway: " 192.168.50.1", IpRange: "192.168.50.128/26"},
		{Subnet: "192.168.50.0/24", Gateway: "192.168.50.1", IpRange: ""},
	} {
		if p, err := ParsePool(bad); err == nil || p != nil {
			t.Errorf("accepted %v", bad)
		}
	}
}

// D1, D3, T-P04: only an address in ip_range with the pool's gateway.
func TestPoolAddress(t *testing.T) {
	p := mustPool(t)
	a, err := p.Address(&daemonv1.ServerNetwork{Mode: daemonv1.NetworkMode_NETWORK_MODE_MACVLAN, AddressV4: "192.168.50.130", Gateway: "192.168.50.1"})
	if err != nil || a.String() != "192.168.50.130" {
		t.Fatalf("address %v %v", a, err)
	}
	for _, n := range []*daemonv1.ServerNetwork{
		nil,
		{AddressV4: "192.168.50.20", Gateway: "192.168.50.1"},  // outside ip_range
		{AddressV4: "192.168.50.130", Gateway: "192.168.50.2"}, // other gateway
		{AddressV4: "192.168.50.1", Gateway: "192.168.50.1"},
		{AddressV4: "192.168.050.130", Gateway: "192.168.50.1"},
		{AddressV4: "::ffff:192.168.50.130", Gateway: "192.168.50.1"},
		{AddressV4: "", Gateway: "192.168.50.1"},
	} {
		if _, err := p.Address(n); !errors.Is(err, ErrUnavailable) {
			t.Errorf("%v: %v", n, err)
		}
	}
	var none *Pool
	if _, err := none.Address(&daemonv1.ServerNetwork{AddressV4: "192.168.50.130", Gateway: "192.168.50.1"}); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("no pool: %v", err)
	}
}

func TestValidParent(t *testing.T) {
	for _, ok := range []string{"eth0", "enp3s0", "halvo-mvp0", "bond0.10", "br_lan"} {
		if !ValidParent(ok) {
			t.Errorf("refused %q", ok)
		}
	}
	for _, bad := range []string{"", "eth0 ", "a;b", `x"y`, "0123456789abcdef", "..", "eth/0", "e{0}"} {
		if ValidParent(bad) {
			t.Errorf("accepted %q", bad)
		}
	}
}

func addrs(s ...string) []netip.Addr {
	out := make([]netip.Addr, 0, len(s))
	for _, a := range s {
		out = append(out, netip.MustParseAddr(a))
	}
	return out
}

// D23, D29, D33, review F5: from pool sources the parent filter drops
// broadcast and multicast frames, the LAN service source ports and the
// pool; from every non-host source link-local/metadata, every host IPv4
// address and the non-public panel port; IPv6, loopback and public panel
// addresses are not copied in.
func TestParentRuleset(t *testing.T) {
	in := Inputs{Host: addrs("192.168.50.10", "172.29.0.1", "127.0.0.1", "fe80::1", "2001:db8::5", "192.168.50.10"), Panel: addrs("10.0.0.5", "8.8.8.8", "fd00::5"), PanelPort: 443}
	script, err := ParentRuleset("halvo-mvp0", mustPool(t), in)
	if err != nil {
		t.Fatal(err)
	}
	want := `table netdev halvo_macvlan {}
delete table netdev halvo_macvlan
table netdev halvo_macvlan {
	chain egress {
		type filter hook egress device "halvo-mvp0" priority filter; policy accept;
		ip saddr 192.168.50.128/26 ether daddr & 01:00:00:00:00:00 == 01:00:00:00:00:00 drop
		ip saddr 192.168.50.128/26 udp sport { 67, 68, 137, 138, 5353, 5355 } drop
		ip saddr 192.168.50.128/26 ip daddr 192.168.50.128/26 drop
		ip saddr != { 172.29.0.1, 192.168.50.10 } ip daddr 169.254.0.0/16 ip daddr != { 169.254.169.254 } drop
		ip saddr != { 172.29.0.1, 192.168.50.10 } ip daddr 169.254.169.254/32 meta l4proto != { tcp, udp } drop
		ip saddr != { 172.29.0.1, 192.168.50.10 } ip daddr 169.254.169.254/32 th dport != 53 drop
		ip saddr != { 172.29.0.1, 192.168.50.10 } ip daddr 168.63.129.16/32 meta l4proto != { tcp, udp } drop
		ip saddr != { 172.29.0.1, 192.168.50.10 } ip daddr 168.63.129.16/32 th dport != 53 drop
		ip saddr != { 172.29.0.1, 192.168.50.10 } ip daddr 100.100.100.200/32 drop
		ip saddr != { 172.29.0.1, 192.168.50.10 } ip daddr 100.100.100.100/32 meta l4proto != { tcp, udp } drop
		ip saddr != { 172.29.0.1, 192.168.50.10 } ip daddr 100.100.100.100/32 th dport != 53 drop
		ip saddr != { 172.29.0.1, 192.168.50.10 } ip daddr 172.29.0.1 drop
		ip saddr != { 172.29.0.1, 192.168.50.10 } ip daddr 192.168.50.10 drop
		ip saddr != { 172.29.0.1, 192.168.50.10 } ip daddr 10.0.0.5 tcp dport 443 drop
		ip saddr != { 172.29.0.1, 192.168.50.10 } ip daddr 10.0.0.5 udp dport 443 drop
	}
}
`
	if script != want {
		t.Fatalf("parent ruleset:\n%s", script)
	}
	if _, err = ParentRuleset("eth0;flush ruleset", mustPool(t), in); err == nil {
		t.Fatal("injected parent accepted")
	}
}

// D5, D24, D29, D32(2), D33: loopback first, then no IPv6 at all,
// anti-spoof, no broadcast, multicast or LAN service source ports,
// pool-to-pool except the own address, link-local, host and panel.
func TestGuardRuleset(t *testing.T) {
	in := Inputs{Host: addrs("192.168.50.10", "172.29.0.1"), Panel: addrs("10.0.0.5"), PanelPort: 8080}
	script, err := GuardRuleset(netip.MustParseAddr("192.168.50.130"), mustPool(t), in)
	if err != nil {
		t.Fatal(err)
	}
	want := `table inet halvo_guard {}
delete table inet halvo_guard
table inet halvo_guard {
	chain output {
		type filter hook output priority filter - 10; policy accept;
		oifname "lo" accept
		meta nfproto ipv6 drop
		ip saddr != 192.168.50.130 drop
		ip daddr 255.255.255.255 drop
		ip daddr 192.168.50.255 drop
		ip daddr 224.0.0.0/4 drop
		udp sport { 67, 68, 137, 138, 5353, 5355 } drop
		ip daddr != 192.168.50.130 ip daddr 192.168.50.128/26 drop
		ip daddr 169.254.0.0/16 ip daddr != { 169.254.169.254 } drop
		ip daddr 169.254.169.254/32 meta l4proto != { tcp, udp } drop
		ip daddr 169.254.169.254/32 th dport != 53 drop
		ip daddr 168.63.129.16/32 meta l4proto != { tcp, udp } drop
		ip daddr 168.63.129.16/32 th dport != 53 drop
		ip daddr 100.100.100.200/32 drop
		ip daddr 100.100.100.100/32 meta l4proto != { tcp, udp } drop
		ip daddr 100.100.100.100/32 th dport != 53 drop
		ip daddr 172.29.0.1 drop
		ip daddr 192.168.50.10 drop
		ip daddr 10.0.0.5 tcp dport 8080 drop
		ip daddr 10.0.0.5 udp dport 8080 drop
	}
}
`
	if script != want {
		t.Fatalf("guard ruleset:\n%s", script)
	}
	for _, bad := range []string{"192.168.50.20", "fd00::1"} {
		if _, err = GuardRuleset(netip.MustParseAddr(bad), mustPool(t), in); err == nil {
			t.Errorf("accepted %s", bad)
		}
	}
	if strings.Contains(script, "accept\n\t\tip saddr") {
		t.Fatal("IPv6 is not dropped before the IPv4 rules")
	}
}

func TestInputsEqual(t *testing.T) {
	a := Inputs{Host: addrs("10.0.0.2", "10.0.0.1", "fe80::1"), Panel: addrs("10.0.0.9"), PanelPort: 1}
	b := Inputs{Host: addrs("10.0.0.1", "10.0.0.2", "10.0.0.2"), Panel: addrs("10.0.0.9", "1.1.1.1"), PanelPort: 1}
	if !a.Equal(b) {
		t.Fatal("equivalent inputs differ")
	}
	b.Host = append(b.Host, netip.MustParseAddr("10.0.0.3"))
	if a.Equal(b) {
		t.Fatal("a new host address is not a change")
	}
}

// Review F5: without any host IPv4 address the protected destinations are
// dropped from every source.
func TestParentRulesetWithoutHostAddresses(t *testing.T) {
	script, err := ParentRuleset("eth0", mustPool(t), Inputs{Host: addrs("127.0.0.1", "fe80::1")})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(script, "\t\tip daddr 169.254.0.0/16 ip daddr != { 169.254.169.254 } drop\n") || strings.Contains(script, "ip saddr != {") {
		t.Fatalf("parent ruleset:\n%s", script)
	}
}
