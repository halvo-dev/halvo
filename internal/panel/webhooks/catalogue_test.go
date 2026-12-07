package webhooks

import (
	"net/netip"
	"slices"
	"testing"

	"github.com/halvo/halvo/internal/shared/servicedestinations"
)

func TestReservedServiceCatalog(t *testing.T) {
	for _, p := range servicedestinations.Prefixes(servicedestinations.HTTPAlways) {
		if !slices.Contains(reserved, p) || !reservedLiteral(p.Addr()) {
			t.Fatalf("missing HTTP service %s", p)
		}
	}
	// These metadata addresses are blocked even for private authorities.
	for _, raw := range []string{"fd00:a9fe:a9fe::1", "fd00:42::42"} {
		if !reservedLiteral(netip.MustParseAddr(raw)) {
			t.Fatalf("metadata address allowed by webhook HTTP policy: %s", raw)
		}
	}
}
