package config

import (
	"slices"
	"testing"
)

// SPEC-0013 D1, T-P04: --macvlan-parent defaults to empty (macvlan off)
// and accepts only a plain interface name (S-12).
func TestMacvlanParent(t *testing.T) {
	base := []string{"run", "--dev", "--listen", "127.0.0.1:8443"}
	c, err := Parse(base)
	if err != nil || c.MacvlanParent != "" {
		t.Fatalf("default: %q %v", c.MacvlanParent, err)
	}
	if c, err = Parse(append(slices.Clone(base), "--macvlan-parent", "enp3s0")); err != nil || c.MacvlanParent != "enp3s0" {
		t.Fatalf("parent: %q %v", c.MacvlanParent, err)
	}
	for _, bad := range []string{"eth0;nft flush ruleset", `eth0"`, "a b", "0123456789abcdef", "../eth0"} {
		if _, err = Parse(append(slices.Clone(base), "--macvlan-parent", bad)); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
}
