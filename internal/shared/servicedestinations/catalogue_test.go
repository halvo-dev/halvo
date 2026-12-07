package servicedestinations

import (
	"net/netip"
	"testing"
)

func TestCatalogue(t *testing.T) {
	want := map[string]Policy{
		"169.254.169.254": HTTPAlways | DNS53, "fd00:ec2::254": HTTPAlways,
		"fd20:ce::254": HTTPAlways, "fd00:c1::a9fe:a9fe": HTTPAlways,
		"168.63.129.16": HTTPAlways | DNS53, "100.100.100.200": HTTPAlways,
		"100.100.100.100": HTTPPeer | DNS53, "fd7a:115c:a1e0::53": HTTPPeer | DNS53,
		"fd00:a9fe:a9fe::1": HTTPAlways, "fd00:42::42": HTTPAlways,
	}
	all := All()
	if len(all) != len(want) {
		t.Fatalf("catalog size %d", len(all))
	}
	for _, d := range all {
		policy, ok := want[d.Address.String()]
		if !ok || d.Service == "" || d.Policies != policy|ContainerEgress {
			t.Fatalf("unexpected destination %+v", d)
		}
		delete(want, d.Address.String())
		for _, p := range []Policy{HTTPAlways, HTTPPeer, ContainerEgress, DNS53} {
			if Contains(p, d.Address) != (d.Policies&p != 0) {
				t.Fatalf("wrong subset %v: %+v", p, d)
			}
		}
	}
	if len(want) != 0 {
		t.Fatalf("missing destinations: %v", want)
	}
	all[0] = Destination{}
	if !All()[0].Address.IsValid() {
		t.Fatal("caller mutated catalog")
	}
	prefixes := Prefixes(ContainerEgress)
	if len(prefixes) != len(all)+2 || prefixes[0].String() != "169.254.0.0/16" || prefixes[1].String() != "fe80::/10" {
		t.Fatalf("legacy egress ranges missing: %v", prefixes)
	}
	prefixes[0] = netip.Prefix{}
	if !Prefixes(ContainerEgress)[0].IsValid() {
		t.Fatal("caller mutated prefixes")
	}
	if !Contains(HTTPAlways, netip.MustParseAddr("::ffff:100.100.100.200")) {
		t.Fatal("mapped address bypass")
	}
	for _, raw := range []string{"169.254.1.1", "fe80::1"} {
		if !Contains(ContainerEgress, netip.MustParseAddr(raw)) || Contains(HTTPPeer, netip.MustParseAddr(raw)) {
			t.Fatalf("wrong link-local subset for %s", raw)
		}
	}
	for _, raw := range []string{"10.0.0.1", "fd12::1", "8.8.8.8", "100.100.100.201"} {
		if Contains(ContainerEgress, netip.MustParseAddr(raw)) {
			t.Fatalf("unrelated address %s denied", raw)
		}
	}
}
