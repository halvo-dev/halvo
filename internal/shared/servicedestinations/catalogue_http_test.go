package servicedestinations_test

import (
	"errors"
	"net/netip"
	"testing"

	"github.com/halvo/halvo/internal/shared/safehttp"
)

// TASK-0425 AC-05, S-16 group A N1: metadata destinations cannot be
// configured as private-authority exceptions, even at their exact address.
func TestAttackMetadataRefusesPrivateAuthority(t *testing.T) {
	for _, raw := range []string{"fd00:a9fe:a9fe::1", "fd00:42::42"} {
		t.Run(raw, func(t *testing.T) {
			p := safehttp.DialPolicy{AllowPrivate: []netip.Addr{netip.MustParseAddr(raw)}, Ports: []uint16{443}}
			client, err := safehttp.NewPolicyClient(p, safehttp.PolicyClientOptions{})
			if client != nil {
				client.CloseIdleConnections()
			}
			if client != nil || !errors.Is(err, safehttp.ErrInvalidDialPolicy) {
				t.Fatalf("metadata private-authority exception accepted: client %v, error %v", client, err)
			}
		})
	}
}
