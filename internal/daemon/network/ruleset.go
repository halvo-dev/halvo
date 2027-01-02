// Package network owns the Halvo bridge and its S-15 firewall (SPEC-0002
// § Behavior 10, D14, D42, T-C07): the Docker network `halvo` (bridge
// halvo0) and the nftables table `inet halvo`, verified at start, after every
// apply and every 10 s, with quarantine on any deviation.
package network

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"strings"
)

// Code is a catalog error of contracts/errors.yaml.
type Code string

func (c Code) Error() string { return string(c) }
func (c Code) Code() string  { return string(c) }

// ErrUnavailable is network_unavailable: the bridge or the table is missing,
// deviating or not verified; containers with network are refused.
const ErrUnavailable Code = "network_unavailable"

// Defaults of D14 and § CLI.
const (
	NetworkName = "halvo"
	BridgeName  = "halvo0"
	DefaultIPv4 = "172.29.0.0/16"
	DefaultIPv6 = "fd48:616c:766f::/64"
	TableFamily = "inet"
	TableName   = "halvo"
)

// Config describes the bridge and its ruleset. MTU is a validated node
// setting used by Docker only and is never interpolated into nft commands.
type Config struct {
	Bridge     string
	IPv4, IPv6 netip.Prefix
	// SettingIPv4 and SettingIPv6 are the names of the settings of halvod for
	// these subnets, for messages.
	SettingIPv4, SettingIPv6 string
	MTU                      uint32
	// PanelAddrs are the non-public addresses of the panel authority
	// (resolved from node.json, re-resolved hourly); PanelPort is its port.
	PanelAddrs []netip.Addr
	PanelPort  uint16
	// PanelHere: a non-public address of the panel is one of this node. The
	// Guard finds it out itself.
	PanelHere bool
	// Networks are the subnets of the other Docker networks of this node, and
	// Bridges the bridges besides Bridge that have servers on them. The Guard
	// finds them out itself.
	Networks []netip.Prefix
	Bridges  []string
}

// Validate checks the configuration before it reaches nft.
func (c Config) Validate() error {
	if !validBridge(c.Bridge) || slices.ContainsFunc(c.Bridges, func(name string) bool { return !validBridge(name) }) {
		return errors.New("network: invalid bridge name")
	}
	if slices.ContainsFunc(c.Networks, func(p netip.Prefix) bool { return !validNetwork(p) }) {
		return errors.New("network: invalid subnet of a Docker network")
	}
	if !c.IPv4.IsValid() || !c.IPv4.Addr().Is4() || c.IPv4.Bits() > 30 || c.IPv4 != c.IPv4.Masked() {
		return errors.New("network: invalid IPv4 subnet")
	}
	if !c.IPv6.IsValid() || !c.IPv6.Addr().Is6() || c.IPv6.Addr().Is4In6() || c.IPv6.Bits() > 120 || c.IPv6 != c.IPv6.Masked() {
		return errors.New("network: invalid IPv6 subnet")
	}
	for _, a := range c.PanelAddrs {
		if !a.IsValid() || a.Zone() != "" {
			return errors.New("network: invalid panel address")
		}
	}
	return nil
}

func validBridge(name string) bool {
	return name != "" && len(name) <= 15 && !strings.ContainsAny(name, " \t\n\"\\;{}#*")
}

func validNetwork(p netip.Prefix) bool {
	return p.IsValid() && p.Bits() > 0 && !p.Addr().Is4In6() && p == p.Masked()
}

// NonPublic reports whether a panel address must be blocked from containers:
// anything that is not globally routable unicast.
func NonPublic(a netip.Addr) bool {
	a = a.Unmap()
	if !a.IsGlobalUnicast() || a.IsPrivate() || a.IsLoopback() || a.IsLinkLocalUnicast() {
		return true
	}
	for _, p := range []string{"100.64.0.0/10", "192.0.0.0/24", "192.0.2.0/24", "198.18.0.0/15", "198.51.100.0/24", "203.0.113.0/24", "240.0.0.0/4", "fc00::/7", "64:ff9b:1::/48", "2001:db8::/32"} {
		if netip.MustParsePrefix(p).Contains(a) {
			return true
		}
	}
	return false
}

// Ruleset is the nft script that atomically replaces the table: input from
// the bridge is dropped (every host port, the gateway included; IPv6
// neighbor discovery to the gateway is allowed so that containers can route
// at all, and replies on connections the host opened are accepted), and forwarding from the bridge to link-local, metadata and the
// panel's non-public addresses on its port is dropped (panelDrops). A packet from the bridge needs a source that a container there
// can have (sourceRules), and one that is forwarded to a server needs a source
// that fits the way it came (arrivalDrops). A network of the operator with servers
// has the same rule for what goes to them, and keeps its broadcasts to itself
// (broadcastDrops). Everything else stays open.
func Ruleset(c Config) (string, error) { return EgressRuleset(c, nil) }

// EgressRuleset is Ruleset with the egress chain of SPEC-0005 D10/D48: a
// nat chain at postrouting priority srcnat - 10 (before Docker's
// masquerade at srcnat) holding one SNAT rule per server with a forced
// outgoing address, `ip saddr <container> oifname != "<bridge>" snat ip to
// <egress>` (or the ip6 form), for the primary's family only. The chain is
// always present, empty without such servers, and verified like the rest
// of the table. Every address is a validated netip value (ValidateEgress,
// S-12); nothing tenant-controlled is copied in as text.
func EgressRuleset(c Config, egress []Egress) (string, error) {
	return accessRuleset(c, egress, nil)
}

func accessRuleset(c Config, egress []Egress, access []netip.AddrPort) (string, error) {
	if err := c.Validate(); err != nil {
		return "", err
	}
	rules := slices.Clone(egress)
	seen := map[netip.Addr]bool{}
	for _, e := range rules {
		if err := ValidateEgress(c, e.Container, e.Egress); err != nil {
			return "", err
		}
		if seen[e.Container] {
			return "", errors.New("network: two egress rules for one container address")
		}
		seen[e.Container] = true
	}
	slices.SortFunc(rules, func(x, y Egress) int { return x.Container.Compare(y.Container) })
	var b strings.Builder
	q := fmt.Sprintf("%q", c.Bridge)
	fmt.Fprintf(&b, "table %s %s {}\ndelete table %s %s\n", TableFamily, TableName, TableFamily, TableName)
	fmt.Fprintf(&b, "table %s %s {\n", TableFamily, TableName)
	b.WriteString("\tchain sources {\n\t\ttype filter hook prerouting priority raw; policy accept;\n")
	for _, rule := range sourceRules(c) {
		fmt.Fprintf(&b, "\t\tiifname %s %s\n", q, rule)
	}
	b.WriteString("\t}\n")
	b.WriteString("\tchain input {\n\t\ttype filter hook input priority filter - 10; policy accept;\n")
	fmt.Fprintf(&b, "\t\tiifname %s icmpv6 type { nd-neighbor-solicit, nd-neighbor-advert } accept\n", q)
	// SPEC-0005 D11, AC-17: replies on connections the host opened to a
	// container (loopback publishing without the userland proxy, the
	// proxy's own connections) enter through input; a container still
	// opens no connection to a host port (S-15).
	// Container-originated database traffic must traverse its exception on
	// every packet, so removing an exception revokes existing connections too.
	fmt.Fprintf(&b, "\t\tiifname %s ct state established ct direction reply accept\n", q)
	if len(access) > 0 {
		fmt.Fprintf(&b, "\t\tiifname %s jump database_access\n", q)
	}
	fmt.Fprintf(&b, "\t\tiifname %s drop\n", q)
	for _, rule := range broadcastDrops(c) {
		fmt.Fprintf(&b, "\t\t%s\n", rule)
	}
	b.WriteString("\t}\n")
	if len(access) > 0 {
		b.WriteString("\tchain database_access {\n")
		for _, ap := range access {
			if !ap.IsValid() || !validAccessAddress(ap.Addr()) || ap.Port() == 0 {
				return "", ErrAccessProtected
			}
			family := "ip"
			if ap.Addr().Is6() {
				family = "ip6"
			}
			fmt.Fprintf(&b, "\t\tiifname %s %s daddr %s tcp dport %d accept\n", q, family, ap.Addr(), ap.Port())
		}
		b.WriteString("\t}\n")
	}
	b.WriteString("\tchain forward {\n\t\ttype filter hook forward priority filter - 10; policy accept;\n")
	for _, rule := range arrivalDrops(c) {
		fmt.Fprintf(&b, "\t\t%s\n", rule)
	}
	for _, rule := range ServiceDestinationDrops(true) {
		fmt.Fprintf(&b, "\t\tiifname %s %s\n", q, rule)
	}
	for _, rule := range panelDrops(c, q) {
		fmt.Fprintf(&b, "\t\tiifname %s %s\n", q, rule)
	}
	b.WriteString("\t}\n")
	b.WriteString("\tchain egress {\n\t\ttype nat hook postrouting priority srcnat - 10; policy accept;\n")
	for _, e := range rules {
		family := "ip"
		if e.Container.Is6() {
			family = "ip6"
		}
		fmt.Fprintf(&b, "\t\t%s saddr %s oifname != %s snat %s to %s\n", family, e.Container, q, family, e.Egress)
	}
	b.WriteString("\t}\n}\n")
	return b.String(), nil
}

// NodeSource matches a packet with a source that no other machine can have: an
// address of the node, or the anycast or broadcast address of one of its networks.
const NodeSource = "fib saddr type { local, anycast, broadcast }"

// sourceRules are the rules, without their match on the bridge, for the source of
// every packet that comes from it: an address of the subnets that is none of the
// node's own (NodeSource).
//
// Link-local addresses and the unspecified one are for neighbor discovery:
// solicitations and advertisements, the check for a duplicate address, and the
// reports of multicast groups, without which a bridge that looks at them does not
// deliver the solicitations. IPv4 needs nothing like it: the address of a
// container is there before its first process.
func sourceRules(c Config) []string {
	return []string{
		NodeSource + " drop",
		fmt.Sprintf("ip saddr != %s drop", c.IPv4),
		"ip6 saddr fe80::/10 icmpv6 type { nd-neighbor-solicit, nd-neighbor-advert, mld2-listener-report } accept",
		"ip6 saddr :: icmpv6 type { nd-neighbor-solicit, mld2-listener-report } accept",
		fmt.Sprintf("ip6 saddr != %s drop", c.IPv6),
	}
}

// arrivalDrops are the forward rules for the source of a packet on its way to a
// server, on the Halvo bridge and on a network of the operator. No address of the
// node is one (NodeSource): what the node sends itself is not forwarded. An
// address of a Docker network is one only on the interface that leads to this
// network, so a container of the operator reaches a published port, and nobody
// elsewhere has its address. All other sources are open, also those of a LAN or a
// VPN whose packets come another way than the answers go.
func arrivalDrops(c Config) []string {
	to := "oifname " + serverBridges(c)
	out := []string{to + " " + NodeSource + " drop"}
	networks := append([]netip.Prefix{c.IPv4, c.IPv6}, c.Networks...)
	slices.SortFunc(networks, netip.Prefix.Compare)
	for _, p := range slices.Compact(networks) {
		family := "ip"
		if p.Addr().Is6() {
			family = "ip6"
		}
		out = append(out, fmt.Sprintf("%s ct direction original %s saddr %s fib saddr . iif oif missing drop", to, family, p))
	}
	return out
}

// broadcastDrops are the input rules for a node whose servers can join networks of
// the operator. A packet from such a network to a broadcast address is for that
// network: the broadcast addresses of the node's other networks are closed. Without
// such a network there is no rule, all input from the Halvo bridge is closed.
func broadcastDrops(c Config) []string {
	if len(c.Bridges) == 0 {
		return nil
	}
	return []string{"iifname " + serverBridges(c) + " fib daddr type broadcast fib daddr . iif type != broadcast drop"}
}

// serverBridges is the nft expression for the bridges that have servers: the
// Halvo bridge, and those of the operator in sorted order.
func serverBridges(c Config) string {
	others := slices.DeleteFunc(slices.Clone(c.Bridges), func(name string) bool { return name == c.Bridge })
	if len(others) == 0 {
		return fmt.Sprintf("%q", c.Bridge)
	}
	slices.Sort(others)
	return fmt.Sprintf(`{ "%s" }`, strings.Join(append([]string{c.Bridge}, slices.Compact(others)...), `", "`))
}

// panelDrops are the forward rules, without their match on the bridge, that keep
// containers from the panel on its non-public addresses (S-15).
//
// The rules look at the destination of the packet and at the one that the
// container asked for (ct original).
//
// With PanelHere the port is closed on every address of the node but the panel's
// public ones: only the DNAT of a published port makes the kernel forward what was
// sent to the node. The ports of other containers on the bridge stay open.
func panelDrops(c Config, bridge string) []string {
	addrs := slices.Clone(c.PanelAddrs)
	slices.SortFunc(addrs, func(x, y netip.Addr) int { return x.Compare(y) })
	addrs = slices.Compact(addrs)
	var current, original, public []string
	asked := fmt.Sprintf("meta l4proto { tcp, udp } ct original proto-dst %d", c.PanelPort)
	for _, a := range addrs {
		a = a.Unmap()
		family := "ip"
		if a.Is6() {
			family = "ip6"
		}
		if !NonPublic(a) {
			public = append(public, fmt.Sprintf("ct original %s daddr %s %s return", family, a, asked))
			continue
		}
		current = append(current, fmt.Sprintf("%s daddr %s tcp dport %d drop", family, a, c.PanelPort), fmt.Sprintf("%s daddr %s udp dport %d drop", family, a, c.PanelPort))
		original = append(original, fmt.Sprintf("ct direction original ct original %s daddr %s %s drop", family, a, asked))
	}
	out := append(current, original...)
	if c.PanelHere {
		out = append(out, public...)
		out = append(out, fmt.Sprintf("oifname != %s ct direction original ct status dnat %s drop", bridge, asked))
	}
	return out
}

// panelHere reports whether a non-public address of the panel is one of this
// node. If the node cannot tell its addresses, it counts as one.
func panelHere(addrs []netip.Addr) bool {
	return slices.ContainsFunc(addrs, func(a netip.Addr) bool {
		if !NonPublic(a) {
			return false
		}
		here, err := HostHasAddress(a)
		return here || err != nil
	})
}

// Egress is one forced outgoing address (SPEC-0005 D10): the container's
// bridge address and the egress address of the same family.
type Egress struct {
	ServerID          string
	Container, Egress netip.Addr
}

// ValidateEgress checks one egress rule against the bridge: the container
// address lies in the bridge subnet of its family; the egress address has
// the same family and is a concrete, non-loopback unicast address outside
// the bridge (no zone, no IPv4-mapped form, no link-local or multicast).
func ValidateEgress(c Config, container, egress netip.Addr) error {
	bad := errors.New("network: invalid egress rule")
	if !container.IsValid() || !egress.IsValid() || container.Zone() != "" || egress.Zone() != "" || container.Is4In6() || egress.Is4In6() || container.Is4() != egress.Is4() {
		return bad
	}
	subnet := c.IPv4
	if container.Is6() {
		subnet = c.IPv6
	}
	if !subnet.Contains(container) || container == subnet.Addr() {
		return bad
	}
	if egress.IsUnspecified() || egress.IsLoopback() || !egress.IsGlobalUnicast() || c.IPv4.Contains(egress) || c.IPv6.Contains(egress) {
		return bad
	}
	return nil
}

// Canonical reduces `nft -j list table inet halvo` output to what defines the
// table's behavior: chains (with hook, priority, policy) and rule
// expressions, without handles and metadata. Two canonical forms are equal
// exactly when no rule, chain or hook differs.
func Canonical(listing []byte) (string, error) {
	var doc struct {
		Nftables []map[string]json.RawMessage `json:"nftables"`
	}
	dec := json.NewDecoder(bytes.NewReader(listing))
	dec.UseNumber()
	if err := dec.Decode(&doc); err != nil {
		return "", errors.New("network: unreadable nft listing")
	}
	var out []string
	for _, item := range doc.Nftables {
		for kind, raw := range item {
			if kind == "metainfo" {
				continue
			}
			var v map[string]any
			d := json.NewDecoder(bytes.NewReader(raw))
			d.UseNumber()
			if err := d.Decode(&v); err != nil {
				return "", errors.New("network: unreadable nft listing")
			}
			delete(v, "handle")
			b, err := json.Marshal(v) // map keys are sorted
			if err != nil {
				return "", err
			}
			out = append(out, kind+" "+string(b))
		}
	}
	if len(out) == 0 {
		return "", ErrUnavailable
	}
	return strings.Join(out, "\n"), nil
}
