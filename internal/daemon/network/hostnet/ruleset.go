package hostnet

import (
	"cmp"
	"crypto/sha256"
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/halvo/halvo/internal/daemon/network"
	"github.com/halvo/halvo/internal/daemon/runtime"
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/halvo/halvo/internal/shared/servicedestinations"
)

// Every guard is a table of its own, in the family inet. NodeTable is the one for
// the whole node (NodeRuleset).
const (
	tableFamily = "inet"
	tablePrefix = "halvo_host_"
	nodeTable   = "halvo_host"
	NodeTable   = tableFamily + " " + nodeTable
	// ParentSlice holds the slices: systemd nests a slice at every "-" of its
	// name, so it is at parentLevel below the root and they are at sliceLevel.
	ParentSlice = "halvo-host.slice"
	ParentPath  = "halvo.slice/" + ParentSlice
	parentLevel = 2
	sliceLevel  = 3
	// inputPriority is after the NAT of the host (100). Only then does the answer
	// of a published port carry the address that the server asked for, by which
	// the kernel finds the socket.
	inputPriority = 110
)

// The guards keep in the connection label (128 bits, nf_conntrack) who opened a
// connection. Nobody but Open vSwitch is known to use it, and a rule can add to it
// without a change to the bits of others. The connection mark is no alternative:
// a CONNMARK --save-mark of the operator replaces it as a whole.
const (
	// labelOpened: a server in host mode opened the connection. Which one, say
	// signatureBits of the bits from firstSignature on (signature).
	labelOpened = 32
	// labelAdmitted: the guard of a server let the connection in.
	labelAdmitted  = 33
	firstSignature = 34
	labelBits      = 128
	signatureBits  = 6
)

// The packets that the kernel makes around those of a server, for a tunnel, still
// belong to the socket of the server: to the rules they look like packets that the
// server sent itself. They are kept apart by what a server cannot send.
const (
	// tunnelProtocols are IPIP, 6in4, GRE, ESP and AH. A program needs CAP_NET_RAW
	// for them, and no server has it.
	tunnelProtocols = "{ 4, 41, 47, 50, 51 }"
	// wireguardSet has the UDP ports of the WireGuard interfaces. The kernel sends
	// their handshakes and keepalives without a socket, which no program can do, and
	// that is how the port gets into the set. There is a handshake before any data,
	// and its keys are good for 3 minutes, so wireguardMemory covers all of it.
	wireguardSet    = "wireguard"
	wireguardMemory = 5 * time.Minute
	wireguardPorts  = 1024
	// natTraversal is the UDP port of IPsec behind a NAT. What starts with 4 zero
	// bytes there is IKE, which a program sends (RFC 3948).
	natTraversal = 4500
	// hasSocket is false for what the kernel sends by itself. Without it, the rules
	// for a slice would look for a socket that such a packet could be addressed to.
	hasSocket = "meta cgroup != 4294967295"
)

// signature returns the label bits of a server. They depend on its ID only, so a
// server still knows its connections after a restart. Two servers have the same
// ones with a probability of 1 in 800 million.
func signature(serverID string) []int {
	var out []int
	for sum := sha256.Sum256([]byte(serverID)); ; sum = sha256.Sum256(sum[:]) {
		for _, b := range sum {
			// 188 is the largest multiple of the 94 bits below 256.
			if bit := firstSignature + int(b)%(labelBits-firstSignature); b < 188 && !slices.Contains(out, bit) {
				if out = append(out, bit); len(out) == signatureBits {
					slices.Sort(out)
					return out
				}
			}
		}
	}
}

func tableName(serverID string) string { return tablePrefix + serverID }

// slicePath is the cgroup of the server's slice, below the cgroup root.
func slicePath(serverID string) string { return ParentPath + "/" + runtime.HostSlice(serverID) }

// TableServer returns the server whose guard is table, as nft lists it:
// "<family> <name>".
func TableServer(table string) (string, bool) {
	id, ok := strings.CutPrefix(table, tableFamily+" "+tablePrefix)
	return id, ok && ids.Valid(ids.Server, id)
}

// SliceServer returns the server whose slice is called name.
func SliceServer(name string) (string, bool) {
	id := strings.TrimSuffix(strings.TrimPrefix(name, "halvo-host-"), ".slice")
	return id, ids.Valid(ids.Server, id) && name == runtime.HostSlice(id)
}

// Rules are the facts that one guard is generated from. Every value is a
// validated netip value from the kernel, from Docker or from the daemon's own
// records, never the text of a tenant (S-12).
type Rules struct {
	ServerID string
	// Own are the server's allocations; the unspecified address stands for
	// every address of its family. Nobody else reaches one on a loopback address.
	Own []netip.AddrPort
	// Allocations are the allocations of all servers of the node, and Access
	// the container_access tuples (TCP), as addresses that the node has.
	Allocations, Access []netip.AddrPort
	// Panel are the panel's addresses; only non-public ones count.
	Panel     []netip.Addr
	PanelPort uint16
	// Networks are the subnets of Docker's bridge networks.
	Networks []netip.Prefix
}

// Ruleset is the guard of one server (SPEC-0017 D3, S-15), replaced atomically.
// It matches the sockets that belong to the server's slice.
//
// A reply is only trusted when it belongs to a connection of which the guard
// knows the beginning; that conntrack has an entry says nothing, because a server
// or a host outside can make one with a source address and port of its choice.
//   - The chain open labels every connection that the server opens, and keeps it
//     off those that somebody else opened. Only this server gets the replies.
//   - The chain own labels every connection that it lets in. Only on these does
//     the server reply past the rules for what it may open itself. This chain has
//     to drop every other reply, also to a port of the server: the one who sends
//     it can be a server that began the connection in the name of this port.
//
// Outgoing packets run through the chain guard twice: before the NAT rules of
// the host see them, because a published port of another container is a local
// address only until then, and once more with the destination that NAT gave
// them. Allowed are, in this order: replies on connections that were let in; the
// allocations of the node and the container_access tuples, by the destination
// that the server asked for; and everything that is no address of the node, no
// broadcast or multicast, no service of the platform, no non-public address of
// the panel on its port and no container on a Docker bridge. A source address
// that the node does not have is dropped: a socket can pick one for IPv6 without
// any privilege.
//
// Incoming packets reach the server only on its own allocations or as the reply
// to a connection it opened. Its ICMP errors pass (path MTU).
//
// The outer packets of a tunnel (tunnelProtocols) have no label and are nobody's
// reply, but they go only where the server may send. The inner packet has been
// through all of the rules before. For the tunnels over UDP the same comes from
// notrack: there is no rule that lets an untracked packet do more than a tracked
// one, so a server gains nothing if it sends from such a port itself.
func Ruleset(r Rules) (string, error) {
	if !ids.Valid(ids.Server, r.ServerID) {
		return "", errors.New("hostnet: invalid server ID")
	}
	for _, list := range [][]netip.AddrPort{r.Own, r.Allocations, r.Access} {
		for _, ap := range list {
			if a := ap.Addr(); !a.IsValid() || a.Zone() != "" || a.Is4In6() || ap.Port() == 0 {
				return "", errors.New("hostnet: invalid address")
			}
		}
	}
	for _, p := range r.Networks {
		if !p.IsValid() || p.Bits() == 0 {
			return "", errors.New("hostnet: invalid subnet")
		}
	}
	var panel []netip.Addr
	for _, a := range r.Panel {
		if a = a.Unmap(); a.IsValid() && a.Zone() == "" && network.NonPublic(a) {
			panel = append(panel, a)
		}
	}
	panel = sorted(panel, netip.Addr.Compare)
	networks := sorted(r.Networks, comparePrefix)

	var b strings.Builder
	line := func(rule string) { b.WriteString("\t\t" + rule + "\n") }
	table := tableName(r.ServerID)
	b.WriteString(replace(table))

	mine := "ct label " + strconv.Itoa(labelOpened)
	for _, bit := range signature(r.ServerID) {
		mine += " ct label " + strconv.Itoa(bit)
	}
	b.WriteString("\tchain open {\n")
	line("meta l4proto " + tunnelProtocols + " return")
	line("ct direction reply return")
	line(fmt.Sprintf("ct status confirmed %s return", mine))
	line("ct status confirmed drop")
	for _, bit := range append([]int{labelOpened}, signature(r.ServerID)...) {
		line(fmt.Sprintf("ct label set %d", bit))
	}
	line(fmt.Sprintf("%s return", mine))
	line("ct state untracked return")
	line("drop")
	b.WriteString("\t}\n\tchain guard {\n")
	if ports := portSet(r.Own); ports != "" {
		line(fmt.Sprintf("ct direction reply meta l4proto { tcp, udp } th sport %s ct label %d accept", ports, labelAdmitted))
		line(fmt.Sprintf("ct direction reply meta l4proto { tcp, udp } th sport != %s drop", ports))
	} else {
		line("ct direction reply meta l4proto != " + tunnelProtocols + " drop")
	}
	line("fib saddr type != local drop")
	for _, rule := range network.ServiceDestinationDrops(true) {
		line(rule)
	}
	for _, a := range panel {
		line(fmt.Sprintf("%s daddr %s meta l4proto { tcp, udp } th dport %d drop", family(a), a, r.PanelPort))
	}
	allocations := slices.DeleteFunc(slices.Clone(r.Allocations), func(ap netip.AddrPort) bool { return ap.Addr().IsLoopback() && !slices.Contains(r.Own, ap) })
	for _, g := range byAddress(allocations) {
		line(fmt.Sprintf("ct direction original ct original %s daddr %s meta l4proto { tcp, udp } ct original proto-dst %s accept", g.family, g.addrs, g.ports))
	}
	for _, g := range byAddress(r.Access) {
		line(fmt.Sprintf("ct direction original ct original %s daddr %s meta l4proto tcp ct original proto-dst %s accept", g.family, g.addrs, g.ports))
	}
	line("fib daddr type != unicast drop")
	for _, p := range networks {
		line(fmt.Sprintf("%s daddr %s drop", family(p.Addr()), p.Masked()))
	}
	b.WriteString("\t}\n\tchain own {\n")
	line(fmt.Sprintf("ct direction reply %s accept", mine))
	line("ct direction reply meta l4proto { tcp, udp } drop")
	line("ct state related meta l4proto { icmp, ipv6-icmp } accept")
	// The source of a connection to the server is only believed where it can be
	// true. The server replies to it past the rules above.
	line("iifname != \"lo\" " + network.NodeSource + " drop")
	for _, p := range servicedestinations.Prefixes(servicedestinations.ContainerEgress) {
		line(fmt.Sprintf("%s saddr %s drop", family(p.Addr()), p))
	}
	for _, a := range panel {
		line(fmt.Sprintf("%s saddr %s meta l4proto { tcp, udp } th sport %d drop", family(a), a, r.PanelPort))
	}
	for _, p := range networks {
		line(fmt.Sprintf("iifname != \"lo\" %s saddr %s fib saddr . iif oif missing drop", family(p.Addr()), p.Masked()))
	}
	for _, g := range byAddress(r.Own) {
		if g.unspecified {
			line(fmt.Sprintf("meta nfproto %s meta l4proto { tcp, udp } th dport %s jump admit", map[string]string{"ip": "ipv4", "ip6": "ipv6"}[g.family], g.ports))
			continue
		}
		line(fmt.Sprintf("%s daddr %s meta l4proto { tcp, udp } th dport %s jump admit", g.family, g.addrs, g.ports))
	}
	line("drop")
	b.WriteString("\t}\n\tchain admit {\n")
	line(fmt.Sprintf("ct direction original ct label set %d", labelAdmitted))
	line("accept")
	b.WriteString("\t}\n")
	slice := slicePath(r.ServerID)
	if !slices.ContainsFunc(r.Own, func(ap netip.AddrPort) bool { return ap.Port() == natTraversal }) {
		hook(&b, "first", "output", "raw", sent(sliceLevel, slice, fmt.Sprintf("udp sport %d @th,64,32 != 0 notrack", natTraversal)))
	}
	hook(&b, "early", "output", "mangle", sent(sliceLevel, slice, "jump open"), sent(sliceLevel, slice, "jump guard"))
	hook(&b, "late", "output", "filter - 10", sent(sliceLevel, slice, "jump guard"))
	hook(&b, "input", "input", strconv.Itoa(inputPriority), inSlice(sliceLevel, slice, "jump own"))
	b.WriteString("}\n")
	return b.String(), nil
}

// NodeRuleset is the table for all servers in host mode. It is there before the
// first slice and stays as long as a socket of one can exist, because a socket
// outlives the slice it was made in: another process can hold it.
//
// It drops everything of a socket below the parent slice that does not belong to a
// server in live: of a server that was stopped, of one whose guard failed, and of
// a container that somebody starts without the daemon. And nothing outside the
// slices gets the replies on a connection that a server opened. Such a server
// could otherwise open one in the name of a service of the node.
//
// It drops nothing else on the node: every rule that does needs a socket below the
// parent slice, or a datagram or the first packet of a TCP connection that comes
// from a remote end to the address and port from which such a socket has sent to
// it. What the kernel sends around the packets of a server for a tunnel is let
// through (see tunnelProtocols). An L2TP tunnel over UDP is not: nothing in its
// packets tells it from a service in whose name a server sends. wireguard are the
// ports that the table had learned so far.
func NodeRuleset(live []string, wireguard ...tunnelPort) (string, error) {
	var b strings.Builder
	b.WriteString(replace(nodeTable))
	var elements string
	for i, p := range wireguard {
		if i == 0 {
			elements = " elements = { "
		} else {
			elements += ", "
		}
		elements += fmt.Sprintf("%d expires %ds", p.port, p.expires)
	}
	if elements != "" {
		elements += " };"
	}
	fmt.Fprintf(&b, "\tset %s {\n\t\ttype inet_service; size %d; flags dynamic,timeout; timeout %ds;%s\n\t}\n", wireguardSet, wireguardPorts, int(wireguardMemory/time.Second), elements)
	b.WriteString("\tchain servers {\n")
	for _, id := range sorted(live, cmp.Compare[string]) {
		if !ids.Valid(ids.Server, id) {
			return "", errors.New("hostnet: invalid server ID")
		}
		b.WriteString("\t\t" + inSlice(sliceLevel, slicePath(id), "accept") + "\n")
	}
	b.WriteString("\t\tdrop\n\t}\n")
	hook(&b, "first", "output", "raw",
		sent(parentLevel, ParentPath, "udp sport @"+wireguardSet+" notrack"),
		hasSocket+" accept",
		// The type of a WireGuard message, with 3 bytes that are zero.
		"meta l4proto udp @th,64,32 { 0x01000000, 0x02000000, 0x04000000 } update @"+wireguardSet+" { udp sport }")
	hook(&b, "output", "output", "mangle - 1",
		// The kernel finds the socket of an incoming packet for TCP and UDP only.
		sent(parentLevel, ParentPath, "meta l4proto != { tcp, udp, icmp, ipv6-icmp } meta l4proto != "+tunnelProtocols+" drop"),
		sent(parentLevel, ParentPath, "jump servers"))
	hook(&b, "input", "input", strconv.Itoa(inputPriority),
		inSlice(parentLevel, ParentPath, "jump servers"),
		// A server may have used the tunnel before its port was known.
		fmt.Sprintf("udp dport != @%s ct direction reply ct label %d drop", wireguardSet, labelOpened),
		// The end of a connection comes when its socket may be gone already.
		fmt.Sprintf("tcp flags & (syn | ack) == syn ct direction reply ct label %d drop", labelOpened))
	b.WriteString("}\n")
	return b.String(), nil
}

// RemoveRuleset removes a table (idempotent).
func RemoveRuleset(table string) string {
	return fmt.Sprintf("table %s %s {}\ndelete table %s %s\n", tableFamily, table, tableFamily, table)
}

func replace(table string) string {
	return RemoveRuleset(table) + fmt.Sprintf("table %s %s {\n", tableFamily, table)
}

// hook writes a base chain.
func hook(b *strings.Builder, chain, hook, priority string, rules ...string) {
	fmt.Fprintf(b, "\tchain %s {\n\t\ttype filter hook %s priority %s; policy accept;\n", chain, hook, priority)
	for _, rule := range rules {
		b.WriteString("\t\t" + rule + "\n")
	}
	b.WriteString("\t}\n")
}

// inSlice applies verdict to the sockets of a slice, and sent to what they send.
func inSlice(level int, path, verdict string) string {
	return fmt.Sprintf("socket cgroupv2 level %d %q %s", level, path, verdict)
}

func sent(level int, path, verdict string) string {
	return hasSocket + " " + inSlice(level, path, verdict)
}

func family(a netip.Addr) string {
	if a.Is4() {
		return "ip"
	}
	return "ip6"
}

func comparePrefix(x, y netip.Prefix) int {
	if c := x.Addr().Compare(y.Addr()); c != 0 {
		return c
	}
	return cmp.Compare(x.Bits(), y.Bits())
}

// sorted returns a sorted copy without duplicates, so equal facts give equal
// rules.
func sorted[T comparable](in []T, compare func(T, T) int) []T {
	out := slices.Clone(in)
	slices.SortFunc(out, compare)
	return slices.Compact(out)
}

// addressPorts are the addresses of a family on which the same ports are open.
type addressPorts struct {
	family, addrs, ports string
	unspecified          bool
	size                 int
}

// byAddress groups the list into few rules: the addresses with the same ports are
// one group, and neighboring ports are one range.
func byAddress(list []netip.AddrPort) []addressPorts {
	list = sorted(list, netip.AddrPort.Compare)
	index := map[string]int{}
	var out []addressPorts
	var addrs [][]string
	for i := 0; i < len(list); {
		end, a := i, list[i].Addr()
		for end < len(list) && list[end].Addr() == a {
			end++
		}
		g := addressPorts{family: family(a), ports: portSet(list[i:end]), unspecified: a.IsUnspecified()}
		key := fmt.Sprint(g.family, g.ports, g.unspecified)
		n, ok := index[key]
		if !ok {
			n = len(out)
			index[key] = n
			g.size = strings.Count(g.ports, ",") + 1
			out, addrs = append(out, g), append(addrs, nil)
		}
		addrs[n] = append(addrs[n], a.String())
		i = end
	}
	for i := range out {
		out[i].addrs = "{ " + strings.Join(addrs[i], ", ") + " }"
		out[i].size += len(addrs[i])
	}
	return out
}

func portSet(list []netip.AddrPort) string {
	ports := make([]uint16, 0, len(list))
	for _, ap := range list {
		ports = append(ports, ap.Port())
	}
	ports = sorted(ports, cmp.Compare[uint16])
	var text []string
	for i := 0; i < len(ports); {
		end := i
		for end+1 < len(ports) && ports[end+1] == ports[end]+1 {
			end++
		}
		first, last := strconv.Itoa(int(ports[i])), strconv.Itoa(int(ports[end]))
		if i != end {
			first += "-" + last
		}
		text = append(text, first)
		i = end + 1
	}
	if len(text) == 0 {
		return ""
	}
	return "{ " + strings.Join(text, ", ") + " }"
}

// Expand returns the addresses of the node that an allocation opens: the
// unspecified address stands for every address of its family but loopback and
// link-local ones, where nobody expects a server's port. Tuples that protected
// names are left out, whoever allocated them.
func Expand(list []netip.AddrPort, host []netip.Addr, protected func(netip.AddrPort) bool) []netip.AddrPort {
	var out []netip.AddrPort
	add := func(ap netip.AddrPort) {
		if protected == nil || !protected(ap) {
			out = append(out, ap)
		}
	}
	for _, ap := range list {
		if !ap.Addr().IsUnspecified() {
			add(netip.AddrPortFrom(ap.Addr().Unmap(), ap.Port()))
			continue
		}
		for _, a := range host {
			a = a.Unmap()
			if a.Is4() == ap.Addr().Is4() && a.Zone() == "" && !a.IsLoopback() && !a.IsLinkLocalUnicast() && !a.IsUnspecified() {
				add(netip.AddrPortFrom(a, ap.Port()))
			}
		}
	}
	return sorted(out, netip.AddrPort.Compare)
}

// verifyListing checks the first read-back against its script: as many chains
// and rules as generated, and as many of them on the slice at path. nft prints a
// slice that is gone as a number. Later checks compare the whole listing.
func verifyListing(canonical, script, path string) error {
	var want, got struct{ chains, rules, hooks int }
	slice := strconv.Quote(path)
	for line := range strings.SplitSeq(script, "\n") {
		switch {
		case strings.HasPrefix(line, "\tchain "):
			want.chains++
		case strings.HasPrefix(line, "\t\ttype "):
		case strings.HasPrefix(line, "\t\t"):
			want.rules++
			if strings.Contains(line, "socket cgroupv2 ") && strings.Contains(line, slice) {
				want.hooks++
			}
		}
	}
	for line := range strings.SplitSeq(canonical, "\n") {
		switch {
		case strings.HasPrefix(line, "chain "):
			got.chains++
		case strings.HasPrefix(line, "rule "):
			got.rules++
			if strings.Contains(line, `"cgroupv2"`) && strings.Contains(line, slice) {
				got.hooks++
			}
		}
	}
	if want != got {
		return errors.New("hostnet: the table differs after it was applied")
	}
	return nil
}
