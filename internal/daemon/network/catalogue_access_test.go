package network

import (
	"errors"
	"net"
	"testing"

	"github.com/halvo/halvo/internal/shared/servicedestinations"
)

func TestAttackContainerAccessCannotOverrideCatalogue(t *testing.T) {
	previous := interfaceAddrs
	t.Cleanup(func() { interfaceAddrs = previous })
	for _, destination := range servicedestinations.All() {
		// Even a provider service address assigned to the host must not become
		// a database-access exception around the tenant egress boundary.
		interfaceAddrs = func() ([]net.Addr, error) {
			return []net.Addr{&net.IPNet{IP: destination.Address.AsSlice()}}, nil
		}
		if got, err := ValidateContainerAccess(accessSettings(destination.Address.String(), 3306), nil); !errors.Is(err, ErrAccessProtected) || len(got) != 0 {
			t.Fatalf("catalog exception accepted: %s: %v %v", destination.Address, got, err)
		}
	}
}
