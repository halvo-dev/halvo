package store

import (
	"net/netip"
	"testing"
)

// The choice survives a restart and a new enrollment, and a family that halvod does
// not choose keeps what it had.
//
// Task: TASK-0710 AC-02
func TestBridgeSubnets(t *testing.T) {
	dir := t.TempDir()
	s := openLinks(t, dir, 1)
	want := func(want BridgeSubnets) {
		t.Helper()
		if got, err := s.BridgeSubnets(t.Context()); err != nil || got != want {
			t.Errorf("%+v, %v; want %+v", got, err, want)
		}
	}
	set := func(b BridgeSubnets) {
		t.Helper()
		if err := s.SetBridgeSubnets(t.Context(), b); err != nil {
			t.Fatal(err)
		}
	}
	want(BridgeSubnets{})
	v4, v6 := netip.MustParsePrefix("172.16.208.0/20"), netip.MustParsePrefix("fd48:616c:766f::/64")
	set(BridgeSubnets{IPv4: BridgeSubnet{Subnet: v4}})
	want(BridgeSubnets{IPv4: BridgeSubnet{Subnet: v4}})
	set(BridgeSubnets{IPv6: BridgeSubnet{Subnet: v6, Confirmed: true}})
	set(BridgeSubnets{IPv4: BridgeSubnet{Subnet: v4, Confirmed: true}})
	both := BridgeSubnets{IPv4: BridgeSubnet{Subnet: v4, Confirmed: true}, IPv6: BridgeSubnet{Subnet: v6, Confirmed: true}}
	want(both)
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s = openLinks(t, dir, 2)
	want(both)
	for _, damaged := range []string{"172.16.208.0", v6.String()} {
		if _, err := s.db.ExecContext(t.Context(), "UPDATE bridge_subnets SET subnet=? WHERE family=4", damaged); err != nil {
			t.Fatal(err)
		}
		if got, err := s.BridgeSubnets(t.Context()); err == nil || got != (BridgeSubnets{}) {
			t.Errorf("%q: %+v, %v", damaged, got, err)
		}
	}
}
