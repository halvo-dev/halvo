//go:build linux

package main

import (
	"net/netip"
	"strings"
	"testing"
)

// ping handles both families without panicking; where the host forbids
// unprivileged ICMP it reports that instead of a result.
func TestPingFamilies(t *testing.T) {
	for _, a := range []string{"127.0.0.1", "::1", "192.0.2.1", "2001:db8::1"} {
		got := ping(netip.MustParseAddr(a))
		if got != "ping ok" && !strings.HasPrefix(got, "ping failed: ") && !strings.HasPrefix(got, "ping unsupported: ") {
			t.Fatalf("ping %s: %q", a, got)
		}
	}
}
