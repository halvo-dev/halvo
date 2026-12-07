package infra_test

import (
	"context"
	"errors"
	"net/netip"
	"strings"
	"testing"

	"github.com/halvo/halvo/internal/panel/infra"
)

// noDNS fails every lookup: the parsers must never depend on the network.
type noDNS struct{}

func (noDNS) LookupNetIP(context.Context, string, string) ([]netip.Addr, error) {
	return nil, errors.New("no DNS in tests")
}

// checkExpansion asserts the invariants of a successful expansion: every
// address is canonical and allowed by D2, at most 128 addresses (CIDR), every
// port in 1024–65535, sorted and unique (S-07, S-12).
func checkExpansion(t *testing.T, ip string, entries []string) {
	t.Helper()
	addrs, host, aerr := infra.ExpandAddresses(context.Background(), noDNS{}, ip)
	if aerr == nil {
		if host != "" || len(addrs) == 0 || len(addrs) > infra.MaxCIDRAddresses {
			t.Fatalf("%q: %d addresses, host %q", ip, len(addrs), host)
		}
		for _, a := range addrs {
			p, ok := infra.ParseAllocationIP(a)
			if !ok || p.String() != a || strings.ContainsAny(a, "%/[] ") {
				t.Fatalf("%q expanded to a disallowed or non-canonical %q", ip, a)
			}
		}
	}
	ports, perr := infra.ExpandPorts(entries)
	if perr == nil {
		for i, p := range ports {
			if p < infra.MinAllocationPort || p > infra.MaxAllocationPort || (i > 0 && ports[i-1] >= p) {
				t.Fatalf("%v expanded to %v", entries, ports)
			}
		}
		if len(ports) > infra.MaxAllocationPorts*infra.MaxPortsPerRange {
			t.Fatalf("%v: %d ports", entries, len(ports))
		}
	}
}

// TestAttackAllocationInput is the attack corpus of the allocation create
// parsers (SPEC-0005 D2, D3, T-C10, S-07, S-12): every hostile input is
// refused or expands within the bounds.
func TestAttackAllocationInput(t *testing.T) {
	refused := []string{
		"::1", "fe80::1%eth0", "[::1]", "::ffff:127.0.0.1", "0.0.0.0/0", "::/0", "10.0.0.0/8", "224.0.0.0/25",
		"127.0.0.1/24", "../../etc/passwd", "/etc/passwd", "-oProxyCommand=x", "a b", "host\x00name", "1.2.3.4\n",
		strings.Repeat("a", 254), "x.." + strings.Repeat("a", 64), "0x7f000001", "2130706433", "localhost%00",
	}
	for _, ip := range refused {
		if addrs, _, err := infra.ExpandAddresses(context.Background(), noDNS{}, ip); err == nil {
			t.Fatalf("%q accepted: %v", ip, addrs)
		}
	}
	for _, e := range [][]string{{"0"}, {"1023"}, {"65536"}, {"99999"}, {"-1"}, {"1024-"}, {"1024-1024-1"}, {"01024"},
		{"1024 "}, {"1024,1025"}, {"2000-3001"}, {"9999999999"}, {}} {
		if p, err := infra.ExpandPorts(e); err == nil && (len(p) == 0 || p[0] < 1024) {
			t.Fatalf("%v accepted: %v", e, p)
		}
	}
	checkExpansion(t, "10.0.0.128/25", []string{"1024-2023", "65535"})
	checkExpansion(t, "2001:db8::/121", []string{"25565"})
}

// FuzzAllocationInput: no input panics or escapes the bounds of D2/D3.
func FuzzAllocationInput(f *testing.F) {
	for _, s := range []string{"10.0.0.1", "10.0.0.0/25", "2001:db8::/121", "::", "0.0.0.0", "play.example", "::1", "1.2.3.4/33"} {
		f.Add(s, "25565-25570")
	}
	f.Fuzz(func(t *testing.T, ip, ports string) {
		checkExpansion(t, ip, strings.Split(ports, ","))
	})
}
