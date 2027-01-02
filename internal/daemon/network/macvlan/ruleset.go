package macvlan

import (
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"strings"

	"github.com/halvo/halvo/internal/daemon/network"
)

// Inputs are the host-side facts both layers are generated from: the
// host's IPv4 addresses (every interface, D5; kept current through the
// netlink subscription, D8) and the panel's non-public addresses with the
// panel port (as SPEC-0002 D14). Every value is a validated netip value
// from daemon configuration or the kernel (S-12), never tenant text.
type Inputs struct {
	Host      []netip.Addr
	Panel     []netip.Addr
	PanelPort uint16
}

// normalize keeps unique, zone-free IPv4 host addresses (loopback stays on
// each netns' own lo, so 127.0.0.0/8 is not a target) and the non-public
// IPv4 panel addresses, sorted.
func (in Inputs) normalize() Inputs {
	out := Inputs{PanelPort: in.PanelPort}
	for _, a := range in.Host {
		a = a.Unmap()
		if a.IsValid() && a.Is4() && a.Zone() == "" && !a.IsLoopback() && !a.IsUnspecified() {
			out.Host = append(out.Host, a)
		}
	}
	for _, a := range in.Panel {
		a = a.Unmap()
		if a.IsValid() && a.Is4() && a.Zone() == "" && network.NonPublic(a) {
			out.Panel = append(out.Panel, a)
		}
	}
	for _, s := range []*[]netip.Addr{&out.Host, &out.Panel} {
		slices.SortFunc(*s, func(x, y netip.Addr) int { return x.Compare(y) })
		*s = slices.Compact(*s)
	}
	return out
}

// Equal reports identical normalized inputs.
func (in Inputs) Equal(o Inputs) bool {
	a, b := in.normalize(), o.normalize()
	return a.PanelPort == b.PanelPort && slices.Equal(a.Host, b.Host) && slices.Equal(a.Panel, b.Panel)
}

// lanServicePorts are the UDP source ports of LAN services a tenant must
// not answer for (D33): DHCP server and client, NetBIOS name and datagram,
// mDNS and LLMNR.
const lanServicePorts = "{ 67, 68, 137, 138, 5353, 5355 }"

// ParentRuleset is the parent-device egress filter of D23, D29 and D33:
// table `netdev halvo_macvlan` with an egress hook on the --macvlan-parent
// device, replaced atomically. From a source in the pool's ip_range (a
// macvlan server) it drops every broadcast or multicast frame (the group
// bit of the destination MAC; ARP is not IP and passes) and UDP from the
// LAN service ports (D33), and frames to another pool address (D29). From
// any source that is not a host address (review F5: a spoofed source
// outside ip_range is caught too) it drops frames to IPv4 link-local and
// catalog service destinations, to a host address and to a non-public panel
// address on the panel port. The host's own traffic and everything else
// pass.
func ParentRuleset(parent string, p Pool, in Inputs) (string, error) {
	if !ValidParent(parent) {
		return "", errors.New("macvlan: invalid parent interface")
	}
	in = in.normalize()
	r := p.Range.String()
	notHost := ""
	if len(in.Host) > 0 {
		hosts := make([]string, 0, len(in.Host))
		for _, a := range in.Host {
			hosts = append(hosts, a.String())
		}
		notHost = "ip saddr != { " + strings.Join(hosts, ", ") + " } "
	}
	var b strings.Builder
	fmt.Fprintf(&b, "table %s %s {}\ndelete table %s %s\n", ParentFamily, ParentTable, ParentFamily, ParentTable)
	fmt.Fprintf(&b, "table %s %s {\n", ParentFamily, ParentTable)
	fmt.Fprintf(&b, "\tchain egress {\n\t\ttype filter hook egress device %q priority filter; policy accept;\n", parent)
	fmt.Fprintf(&b, "\t\tip saddr %s ether daddr & 01:00:00:00:00:00 == 01:00:00:00:00:00 drop\n", r)
	fmt.Fprintf(&b, "\t\tip saddr %s udp sport %s drop\n", r, lanServicePorts)
	fmt.Fprintf(&b, "\t\tip saddr %s ip daddr %s drop\n", r, r)
	for _, rule := range network.ServiceDestinationDrops(false) {
		fmt.Fprintf(&b, "\t\t%s%s\n", notHost, rule)
	}
	for _, a := range in.Host {
		fmt.Fprintf(&b, "\t\t%sip daddr %s drop\n", notHost, a)
	}
	for _, a := range in.Panel {
		fmt.Fprintf(&b, "\t\t%sip daddr %s tcp dport %d drop\n", notHost, a, in.PanelPort)
		fmt.Fprintf(&b, "\t\t%sip daddr %s udp dport %d drop\n", notHost, a, in.PanelPort)
	}
	b.WriteString("\t}\n}\n")
	return b.String(), nil
}

// GuardRuleset is the sandbox guard of D5, D24, D29, D32(2) and D33: table
// `inet halvo_guard` in the server's network namespace, an output hook with
// policy accept (S-15: other outgoing traffic stays open). In order:
// loopback is accepted (embedded DNS 127.0.0.11, RCON, local backends;
// D24); every IPv6 packet is dropped (IPv4 only, D32(2): there is no IPv6
// address, so no NS/NA, MLD, DAD, RA or global ICMPv6 leaves the netns);
// a source other than the server's address is dropped (anti-spoof, D24);
// limited and subnet broadcast, multicast and UDP from the LAN service
// ports are dropped (D33; ARP is not seen by inet and passes); other pool
// addresses (D29), IPv4 link-local and catalog services, every host address and
// the non-public panel addresses on the panel port are dropped.
func GuardRuleset(addr netip.Addr, p Pool, in Inputs) (string, error) {
	if !addr.IsValid() || !addr.Is4() || !p.Range.Contains(addr) {
		return "", errors.New("macvlan: invalid server address")
	}
	in = in.normalize()
	var b strings.Builder
	guardHead(&b, addr, p.Subnet)
	fmt.Fprintf(&b, "\t\tip daddr != %s ip daddr %s drop\n", addr, p.Range)
	guardServices(&b)
	guardHost(&b, in.Host)
	guardPanel(&b, in)
	guardEnd(&b)
	return b.String(), nil
}

// guardHead begins a guard table with the rules up to the ones for single
// destinations.
func guardHead(b *strings.Builder, addr netip.Addr, subnet netip.Prefix) {
	fmt.Fprintf(b, "table %s %s {}\ndelete table %s %s\n", GuardFamily, GuardTable, GuardFamily, GuardTable)
	fmt.Fprintf(b, "table %s %s {\n", GuardFamily, GuardTable)
	b.WriteString("\tchain output {\n\t\ttype filter hook output priority filter - 10; policy accept;\n")
	b.WriteString("\t\toifname \"lo\" accept\n")
	b.WriteString("\t\tmeta nfproto ipv6 drop\n")
	fmt.Fprintf(b, "\t\tip saddr != %s drop\n", addr)
	b.WriteString("\t\tip daddr 255.255.255.255 drop\n")
	fmt.Fprintf(b, "\t\tip daddr %s drop\n", lastAddr(subnet))
	b.WriteString("\t\tip daddr 224.0.0.0/4 drop\n")
	fmt.Fprintf(b, "\t\tudp sport %s drop\n", lanServicePorts)
}

// guardServices drops the service destinations, guardHost the addresses in host
// and guardPanel the panel.
func guardServices(b *strings.Builder) {
	for _, rule := range network.ServiceDestinationDrops(false) {
		fmt.Fprintf(b, "\t\t%s\n", rule)
	}
}

func guardHost(b *strings.Builder, host []netip.Addr) {
	for _, a := range host {
		fmt.Fprintf(b, "\t\tip daddr %s drop\n", a)
	}
}

func guardPanel(b *strings.Builder, in Inputs) {
	for _, a := range in.Panel {
		fmt.Fprintf(b, "\t\tip daddr %s tcp dport %d drop\n", a, in.PanelPort)
		fmt.Fprintf(b, "\t\tip daddr %s udp dport %d drop\n", a, in.PanelPort)
	}
}

func guardEnd(b *strings.Builder) { b.WriteString("\t}\n}\n") }

// FenceTable is the D8 quarantine of a sandbox netns while its guard is
// rewritten: a separate table, so the guard's canonical form is untouched.
const FenceTable = "halvo_fence"

// FenceRuleset drops every packet that does not stay on loopback, at a
// priority before the guard (D8: the servers stay quarantined until the
// rewritten guard verified). It is replaced atomically like the guard.
func FenceRuleset() string {
	return fmt.Sprintf("table %s %s {}\ndelete table %s %s\ntable %s %s {\n\tchain output {\n\t\ttype filter hook output priority filter - 20; policy drop;\n\t\toifname \"lo\" accept\n\t}\n}\n",
		GuardFamily, FenceTable, GuardFamily, FenceTable, GuardFamily, FenceTable)
}

// UnfenceRuleset removes the fence (idempotent).
func UnfenceRuleset() string {
	return fmt.Sprintf("table %s %s {}\ndelete table %s %s\n", GuardFamily, FenceTable, GuardFamily, FenceTable)
}

// verifyListing checks a first read-back against its script: as many
// chains and rules as generated, and every rule names the expected match
// (the pool range for the parent filter). It guards the first apply, which
// has no earlier expected state; later checks compare canonical forms.
func verifyListing(canonical, script, must string) error {
	wantRules, wantChains := 0, 0
	for _, line := range strings.Split(script, "\n") {
		switch {
		case strings.HasPrefix(line, "\tchain "):
			wantChains++
		case strings.HasPrefix(line, "\t\ttype "):
		case strings.HasPrefix(line, "\t\t"):
			wantRules++
		}
	}
	gotRules, gotChains := 0, 0
	for _, line := range strings.Split(canonical, "\n") {
		switch {
		case strings.HasPrefix(line, "rule "):
			gotRules++
			if must != "" && !strings.Contains(line, must) {
				return errors.New("macvlan: a rule does not match the pool")
			}
		case strings.HasPrefix(line, "chain "):
			gotChains++
		}
	}
	if gotRules != wantRules || gotChains != wantChains {
		return errors.New("macvlan: rule count differs after apply")
	}
	return nil
}
