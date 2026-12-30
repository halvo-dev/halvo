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
}

// Validate checks the configuration before it reaches nft.
func (c Config) Validate() error {
	if c.Bridge == "" || len(c.Bridge) > 15 || strings.ContainsAny(c.Bridge, " \t\n\"\\;{}#") {
		return errors.New("network: invalid bridge name")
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
// panel's non-public addresses on its port is dropped. Everything else stays
// open.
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
	for _, rule := range ServiceDestinationDrops(true) {
		fmt.Fprintf(&b, "\t\tiifname %s %s\n", q, rule)
	}
	addrs := slices.Clone(c.PanelAddrs)
	slices.SortFunc(addrs, func(x, y netip.Addr) int { return x.Compare(y) })
	addrs = slices.Compact(addrs)
	for _, a := range addrs {
		a = a.Unmap()
		if !NonPublic(a) {
			continue
		}
		family := "ip"
		if a.Is6() {
			family = "ip6"
		}
		fmt.Fprintf(&b, "\t\tiifname %s %s daddr %s tcp dport %d drop\n", q, family, a, c.PanelPort)
		fmt.Fprintf(&b, "\t\tiifname %s %s daddr %s udp dport %d drop\n", q, family, a, c.PanelPort)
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
