package safehttp

import (
	"net/netip"
	"slices"
	"testing"

	"github.com/halvo/halvo/internal/shared/servicedestinations"
)

// The only non-service entries allowed in these lists are safehttp's existing
// generic reserved ranges. A new hand-maintained service entry must fail here,
// even if the author forgets to add it to the shared catalog altogether.
func TestServiceCatalogueExhaustive(t *testing.T) {
	want := append(prefixes("0.0.0.0/8", "255.255.255.255/32", "::/96", "fec0::/10"), servicedestinations.Prefixes(servicedestinations.HTTPAlways)...)
	if !slices.Equal(alwaysBlocked, want) {
		t.Fatalf("safehttp service policy diverged from catalog: %v", alwaysBlocked)
	}
	if !slices.Equal(peerBlocked, servicedestinations.Prefixes(servicedestinations.HTTPPeer)) {
		t.Fatalf("safehttp peer policy diverged from catalog: %v", peerBlocked)
	}
}

func TestAttackServiceCataloguePreservesHTTPSubsets(t *testing.T) {
	for _, destination := range servicedestinations.All() {
		a := destination.Address
		for _, p := range []policy{{}, {public: true}, {loopback: true}} {
			blocked := destination.Policies&servicedestinations.HTTPAlways != 0 || p.public
			if (p.check(a) != nil) != blocked {
				t.Fatalf("legacy policy changed for %+v: %+v", destination, p)
			}
		}
		// HTTP subsets decide peer/private-authority policy independently of
		// container egress and its DNS exception.
		d := PolicyDialer{peer: true, private: map[netip.Addr]bool{a: true}, shared: map[netip.Addr]bool{a: true}}
		peerBlocked := destination.Policies&(servicedestinations.HTTPAlways|servicedestinations.HTTPPeer) != 0
		if (d.check(a) != nil) != peerBlocked {
			t.Fatalf("peer policy changed for %s", a)
		}
		if a.IsPrivate() && destination.Policies&servicedestinations.HTTPAlways == 0 {
			if _, err := NewDialer(DialPolicy{AllowPrivate: []netip.Addr{a}, Ports: []uint16{80}}); err != nil {
				t.Fatalf("private authority policy changed: %v", err)
			}
		}
	}
}
