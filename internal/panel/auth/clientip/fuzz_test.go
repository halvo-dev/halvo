package clientip_test

import (
	"errors"
	"net/netip"
	"strings"
	"testing"

	"github.com/halvo/halvo/internal/panel/auth/clientip"
)

func FuzzClientIPResolve(f *testing.F) {
	// Corpus from TestAttackClientIPResolve: trusted suffixes, spoofed prefixes,
	// mapped IPv4, IPv6 zones, Cloudflare, malformed and oversized headers.
	for _, xff := range []string{"198.51.100.7", "unknown, 198.51.100.7, 10.1.2.3", "10.9.9.9, 10.1.2.3", "::ffff:198.51.100.7", "fe80::1%eth0", "173.245.48.1", "x", "", strings.Repeat("x", clientip.MaxForwardedBytes+1), strings.Repeat("10.1.2.3,", clientip.MaxHops) + "198.51.100.7"} {
		f.Add(xff, "198.51.100.8", false)
		f.Add(xff, "", true)
	}
	f.Fuzz(func(t *testing.T, xff, cf string, duplicate bool) {
		cfg := config{trusted: prefixes("10.0.0.0/8", "fd00::/8"), edge: clientip.EdgeCloudflare, cf: prefixes("173.245.48.0/20")}
		headers := map[string][]string{clientip.HeaderForwardedFor: {xff}}
		if cf != "" {
			headers[clientip.HeaderCFConnectingIP] = []string{cf}
		}
		if duplicate {
			headers[clientip.HeaderForwardedFor] = append(headers[clientip.HeaderForwardedFor], xff)
		}
		untrusted := request("203.0.113.9:443", headers)
		got, err := clientip.Resolve(untrusted, cfg)
		if err != nil || got.Client != clientip.Peer(untrusted) || len(got.Chain) != 1 {
			t.Fatal("untrusted peer allowed forwarding headers to affect attribution")
		}
		got, err = clientip.Resolve(request("10.0.0.5:443", headers), cfg)
		if duplicate || len(xff) > clientip.MaxForwardedBytes || strings.Count(xff, ",") >= clientip.MaxHops {
			if !errors.Is(err, clientip.ErrForwarding) {
				t.Fatal("forwarding bounds were not enforced")
			}
		}
		if err != nil {
			if got.Client.IsValid() {
				t.Fatal("refused headers attributed to an address")
			}
			return
		}
		if !got.Client.IsValid() || got.Client.Zone() != "" || got.Client.Is4In6() || len(got.Chain) > clientip.MaxHops+1 || got.Chain[len(got.Chain)-1] != netip.MustParseAddr("10.0.0.5") {
			t.Fatal("invalid resolved origin")
		}
		// A forged prefix cannot move the right-most untrusted client hop.
		if len(xff) < clientip.MaxForwardedBytes-20 && strings.Count(xff, ",") < clientip.MaxHops-1 && len(got.Chain) > 1 && !cfg.trusted[0].Contains(got.Chain[0]) && !cfg.trusted[1].Contains(got.Chain[0]) {
			headers[clientip.HeaderForwardedFor] = []string{"unknown, " + xff}
			prefixed, err := clientip.Resolve(request("10.0.0.5:443", headers), cfg)
			if err != nil || prefixed.Client != got.Client {
				t.Fatal("spoofed prefix changed client attribution")
			}
		}
	})
}
