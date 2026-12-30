package network

import (
	"strings"
	"testing"
)

// SPEC-0017 D4: the form of a network name, and the names no list can allow.
// Task: TASK-0559 Negative 2
func TestCustomNetworkNames(t *testing.T) {
	for _, name := range []string{"backend", "a", "0", "my_net-1.lan", strings.Repeat("a", 64)} {
		if !ValidCustomName(name) || ReservedName(name) {
			t.Errorf("%q refused", name)
		}
	}
	for _, name := range []string{"", "-a", ".a", "_a", "a b", "a/b", "a\x00", "container:abc", "bäckend", strings.Repeat("a", 65)} {
		if ValidCustomName(name) {
			t.Errorf("%q accepted", name)
		}
	}
	for _, name := range []string{"host", "none", "default", "halvo", "halvo-macvlan"} {
		if !ReservedName(name) {
			t.Errorf("%q not reserved", name)
		}
	}
}
