package network

import (
	"net"
	"net/netip"
	"slices"
	"testing"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
)

func TestContainerDNSValidation(t *testing.T) {
	previous := interfaceAddrs
	t.Cleanup(func() { interfaceAddrs = previous })
	interfaceAddrs = func() ([]net.Addr, error) {
		return []net.Addr{&net.IPAddr{IP: net.ParseIP("192.0.2.2")}}, nil
	}
	g := &Guard{Config: Config{PanelPort: 53, PanelAddrs: []netip.Addr{netip.MustParseAddr("192.0.2.3")}}}
	s := &daemonv1.NodeSettings{
		DnsServers:      []string{"192.0.2.1", "2001:0db8::53"},
		ProtectedTuples: []*daemonv1.ProtectedTuple{{Address: "192.0.2.4", Port: 53}},
	}
	want := []netip.Addr{netip.MustParseAddr("192.0.2.1"), netip.MustParseAddr("2001:db8::53")}
	if got, err := g.ValidateDNS(s); err != nil || !slices.Equal(got, want) {
		t.Fatalf("allowed DNS = %v, %v", got, err)
	}
	for _, invalid := range [][]string{
		{"127.0.0.1"}, {"::1"}, {"169.254.1.1"}, {"fe80::1"}, {"::"},
		{"0.1.2.3"}, {"255.255.255.255"}, {"224.0.0.1"}, {"::ffff:192.0.2.53"},
		{"::192.0.2.53"}, {"2001:db8::53%eth0"}, {"example.test"},
		{"192.0.2.2"}, {"192.0.2.3"}, {"192.0.2.4"}, {"168.63.129.16"},
		{"2001:db8::53", "2001:0db8::53"}, {"192.0.2.10", "192.0.2.11", "192.0.2.12", "192.0.2.13"},
	} {
		s.DnsServers = invalid
		if got, err := g.ValidateDNS(s); err == nil || got != nil {
			t.Errorf("accepted DNS %v: %v, %v", invalid, got, err)
		}
	}
}
