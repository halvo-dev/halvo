package platform

import (
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

// The routes for the overlap check can leave out the ones of one interface, the
// bridge of halvod itself. Default routes and the ones of a link never count.
//
// Task: TASK-0675 AC-03
func TestHostRoutesWithoutAnInterface(t *testing.T) {
	dir := t.TempDir()
	for name, content := range map[string]string{
		"route": `Iface	Destination	Gateway 	Flags	RefCnt	Use	Metric	Mask		MTU	Window	IRTT
eth0	00000000	0101A8C0	0003	0	0	0	00000000	0	0	0
tun0	00000080	0100080A	0003	0	0	0	00000080	0	0	0
halvo0	00001DAC	00000000	0001	0	0	0	0000FFFF	0	0	0
`,
		"ipv6_route": `fd48616c766f00000000000000000000 40 00000000000000000000000000000000 00 00000000000000000000000000000000 00000100 00000001 00000000 00000001   halvo0
fd48616c766f00000000000000000001 80 00000000000000000000000000000000 00 00000000000000000000000000000000 00000000 00000002 00000000 80200001   halvo0
fe800000000000000000000000000000 40 00000000000000000000000000000000 00 00000000000000000000000000000000 00000100 00000001 00000000 00000001     eth0
fd000000000000000000000000000000 08 00000000000000000000000000000000 00 00000000000000000000000000000000 00000400 00000001 00000000 00000001      wg0
00000000000000000000000000000000 00 00000000000000000000000000000000 00 00000000000000000000000000000000 ffffffff 00000001 00000000 00200200       lo
`,
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	vpn := []netip.Prefix{netip.MustParsePrefix("128.0.0.0/1"), netip.MustParsePrefix("fd00::/8")}
	own := []netip.Prefix{netip.MustParsePrefix("172.29.0.0/16"), netip.MustParsePrefix("fd48:616c:766f::/64"), netip.MustParsePrefix("fd48:616c:766f::1/128")}
	for except, want := range map[string][]netip.Prefix{"": append(slices.Clone(vpn), own...), "halvo0": vpn, "docker0": append(slices.Clone(vpn), own...)} {
		got, err := hostRoutes(dir, except)
		slices.SortFunc(got, netip.Prefix.Compare)
		slices.SortFunc(want, netip.Prefix.Compare)
		if err != nil || !slices.Equal(got, want) {
			t.Errorf("without %q: %v, %v; want %v", except, got, err, want)
		}
	}
	if got, err := hostRoutes(t.TempDir(), "halvo0"); err != nil || len(got) != 0 {
		t.Errorf("a host without the files: %v, %v", got, err)
	}
}
