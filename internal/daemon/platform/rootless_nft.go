package platform

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net"
	"net/netip"
	"slices"
	"strconv"
	"strings"

	"github.com/halvo/halvo/internal/daemon/network"
)

// hostTable is the table inet halvo_host in RootlessKit's network namespace. It
// drops what containers send to this machine: its addresses are not local
// there, so the input chain of inet halvo does not see these packets.
const hostTable = "halvo_host"

// guardTable is the table of the Guard, network.TableName.
const guardTable = "halvo"

// maxHostPrefixes bounds the rules; a machine with more fails closed.
const maxHostPrefixes = 4096

// netnsID identifies a network namespace.
type netnsID struct{ Dev, Ino uint64 }

// rootlessNetns is the held network namespace of the containers.
type rootlessNetns interface {
	ID() netnsID
	// Write runs an nft script in the namespace.
	Write(ctx context.Context, script string) error
	// List and ListHost list inet halvo and inet halvo_host as JSON.
	List(ctx context.Context) ([]byte, error)
	ListHost(ctx context.Context) ([]byte, error)
	Close() error
}

// rootlessNFT is the network.NFT of the Guard on a rootless Docker. It looks
// for the namespace anew at every call, so that the table in the namespace of
// a RootlessKit that has ended never counts as verified.
type rootlessNFT struct {
	// Open proves the conditions of T-C13 and holds the namespace.
	Open func(ctx context.Context) (rootlessNetns, error)
	// Host lists the addresses and networks that exist only on this machine.
	Host   func() ([]netip.Prefix, error)
	Bridge string
	// Own are the subnets of the bridge as of now: halvod can choose others while
	// it runs.
	Own func() (ipv4, ipv6 netip.Prefix)
	// Load and Save keep what was written last for the next start of halvod.
	// Save reports its own failure.
	Load func() string
	Save func(string) error
	// Uncovered is called with the networks of this machine that contain a
	// subnet of the bridge, when they change: no rule keeps servers from them.
	Uncovered func([]netip.Prefix)

	// Dial opens a connection to Docker and names the namespace of the
	// containers that the process at its other end starts.
	Dial func(ctx context.Context) (net.Conn, netnsID, error)

	// busy is the lock of the fields below, with room for one: a check can hang
	// in nft, and a command to Docker waits for it only as long as its context.
	busy chan struct{}
	in   netnsID // where Apply wrote last, zero before the first time
	// held keeps that namespace: the kernel gives the number of one that is gone
	// to the next one.
	held   rootlessNetns
	drops  []netip.Prefix   // and what
	access []netip.AddrPort // the database hosts of the last script
	saved  string           // the last value of Save
	wider  []netip.Prefix   // the last value of Uncovered
}

// lock waits until no other call uses the firewall, or for the end of ctx.
func (n *rootlessNFT) lock(ctx context.Context) error {
	select {
	case n.busy <- struct{}{}:
		return nil
	case <-ctx.Done():
		return fmt.Errorf("%w: another check of the firewall is still running: %w", network.ErrUnavailable, ctx.Err())
	}
}

func (n *rootlessNFT) unlock() { <-n.busy }

// Apply writes inet halvo as the Guard made it, and the table of the host.
func (n *rootlessNFT) Apply(ctx context.Context, script string) error {
	if err := n.lock(ctx); err != nil {
		return err
	}
	defer n.unlock()
	ns, err := n.Open(ctx)
	if err != nil {
		return err
	}
	keep := false
	defer func() {
		if !keep {
			_ = ns.Close()
		}
	}()
	drops, err := n.hostDrops()
	if err != nil {
		return err
	}
	access, err := n.databaseAccess(script)
	if err != nil {
		return err
	}
	n.in, n.access = netnsID{}, access
	if err = ns.Write(ctx, script+n.hostRules(drops)); err != nil {
		return err
	}
	if err = n.verifyHost(ctx, ns, drops); err != nil {
		return err
	}
	if n.held != nil {
		_ = n.held.Close()
	}
	keep = true
	n.in, n.held, n.drops = ns.ID(), ns, drops
	return nil
}

// errElsewhere is network_unavailable for a Docker that has another namespace
// than the one with the firewall, as after its restart.
var errElsewhere = fmt.Errorf("%w: the network namespace of the containers is a new one without the firewall", network.ErrUnavailable)

// DialGuarded opens a connection to Docker on which containers may be started:
// the process at its other end puts them into the namespace with the firewall,
// for as long as the connection lives. A Docker that starts in between has a
// new namespace, and cannot answer on this connection.
func (n *rootlessNFT) DialGuarded(ctx context.Context) (net.Conn, error) {
	if err := n.lock(ctx); err != nil {
		return nil, err
	}
	defer n.unlock()
	if n.in == (netnsID{}) {
		return nil, fmt.Errorf("%w: the firewall of the containers was not written yet", network.ErrUnavailable)
	}
	conn, in, err := n.Dial(ctx)
	if err != nil {
		return nil, err
	}
	if in != n.in {
		_ = conn.Close()
		return nil, errElsewhere
	}
	return conn, nil
}

// Located is network.Locator.
func (n *rootlessNFT) Located(ctx context.Context) error {
	conn, err := n.DialGuarded(ctx)
	if err != nil {
		return err
	}
	return conn.Close()
}

// verifyPrevious compares the table with what the halvod before this one wrote,
// as the Guard does with inet halvo. A restart or an update of halvod leaves
// the servers alone unless somebody changed the firewall in between. What the
// table must be now is the matter of the Apply that follows.
func (n *rootlessNFT) verifyPrevious(ctx context.Context, ns rootlessNetns) error {
	previous := n.Load()
	got, err := listHostTable(ctx, ns)
	if err != nil {
		return err
	}
	if previous == "" || strings.Join(got, "\n") != previous {
		return errHostTable
	}
	return nil
}

// databaseAccess reads the exceptions for database hosts (SPEC-0007 D41) from
// the script of the Guard. There they are in the input chain, which a packet to
// this machine passes only with a Docker that runs as root.
func (n *rootlessNFT) databaseAccess(script string) ([]netip.AddrPort, error) {
	_, chain, ok := strings.Cut(script, "\tchain database_access {\n")
	if !ok {
		return nil, nil
	}
	chain, _, _ = strings.Cut(chain, "\t}\n")
	var out []netip.AddrPort
	for line := range strings.Lines(chain) {
		// iifname "halvo0" ip daddr 192.0.2.1 tcp dport 3306 accept
		f := strings.Fields(line)
		if len(f) != 9 {
			return nil, errors.New("rootless: unexpected rule for a database host")
		}
		addr, err := netip.ParseAddr(f[4])
		port, perr := strconv.ParseUint(f[7], 10, 16)
		if err != nil || perr != nil || strings.Join(f, " ") != n.accessRule(netip.AddrPortFrom(addr, uint16(port))) {
			return nil, errors.New("rootless: unexpected rule for a database host")
		}
		out = append(out, netip.AddrPortFrom(addr, uint16(port)))
	}
	return out, nil
}

func (n *rootlessNFT) accessRule(a netip.AddrPort) string {
	return fmt.Sprintf("iifname %q %s daddr %s tcp dport %d accept", n.Bridge, family(netip.PrefixFrom(a.Addr(), 0)), a.Addr(), a.Port())
}

// List verifies the table of the host and returns inet halvo for the Guard. A
// new address of the host is no deviation: the rules follow it.
func (n *rootlessNFT) List(ctx context.Context) ([]byte, error) {
	if err := n.lock(ctx); err != nil {
		return nil, err
	}
	defer n.unlock()
	ns, err := n.Open(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = ns.Close() }()
	if n.in == (netnsID{}) {
		if err = n.verifyPrevious(ctx, ns); err != nil {
			return nil, err
		}
		return ns.List(ctx)
	}
	if ns.ID() != n.in {
		return nil, errElsewhere
	}
	if err = n.verifyHost(ctx, ns, n.drops); err != nil {
		return nil, err
	}
	drops, err := n.hostDrops()
	if err != nil {
		return nil, err
	}
	if !slices.Equal(drops, n.drops) {
		if err = ns.Write(ctx, n.hostRules(drops)); err != nil {
			return nil, err
		}
		if err = n.verifyHost(ctx, ns, drops); err != nil {
			return nil, err
		}
		n.drops = drops
	}
	return ns.List(ctx)
}

// hostDrops is Host without what the bridge itself uses, sorted.
func (n *rootlessNFT) hostDrops() ([]netip.Prefix, error) {
	all, err := n.Host()
	if err != nil {
		return nil, fmt.Errorf("rootless: the addresses of this machine: %w", err)
	}
	ipv4, ipv6 := n.Own()
	bridge := []netip.Prefix{ipv4, ipv6}
	var out, wider []netip.Prefix
	for _, p := range all {
		if !p.IsValid() || p.Addr().Zone() != "" || p.Addr().Is4In6() {
			return nil, errors.New("rootless: invalid address of this machine")
		}
		if !slices.ContainsFunc(bridge, p.Overlaps) {
			out = append(out, p.Masked())
		} else if slices.ContainsFunc(bridge, func(own netip.Prefix) bool { return p.Bits() < own.Bits() && p.Overlaps(own) }) {
			wider = append(wider, p.Masked())
		}
	}
	if !slices.Equal(wider, n.wider) {
		n.wider = wider
		n.Uncovered(wider)
	}
	slices.SortFunc(out, netip.Prefix.Compare)
	out = slices.Compact(out)
	if len(out) == 0 || len(out) > maxHostPrefixes {
		return nil, fmt.Errorf("rootless: this machine has %d addresses and networks to keep servers from; between 1 and %d are supported", len(out), maxHostPrefixes)
	}
	return out, nil
}

// hostRules replaces the table in one transaction. A reply to a connection that
// was opened from outside passes, as in the input chain of inet halvo: the port
// driver keeps the address of the client, which can be one of this machine.
func (n *rootlessNFT) hostRules(drops []netip.Prefix) string {
	var b strings.Builder
	fmt.Fprintf(&b, "table inet %s {}\ndelete table inet %s\ntable inet %s {\n\tchain forward {\n\t\ttype filter hook forward priority filter - 10; policy accept;\n", hostTable, hostTable, hostTable)
	fmt.Fprintf(&b, "\t\tiifname %q ct state established ct direction reply accept\n", n.Bridge)
	for _, a := range n.access {
		b.WriteString("\t\t" + n.accessRule(a) + "\n")
	}
	for _, p := range drops {
		fmt.Fprintf(&b, "\t\tiifname %q %s daddr %s drop\n", n.Bridge, family(p), p)
	}
	b.WriteString("\t}\n}\n")
	return b.String()
}

func family(p netip.Prefix) string {
	if p.Addr().Is6() {
		return "ip6"
	}
	return "ip"
}

var errHostTable = errors.New("rootless: the inet halvo_host table deviates from the generated ruleset")

// listHostTable is the table in the namespace, one line for every rule.
func listHostTable(ctx context.Context, ns rootlessNetns) ([]string, error) {
	listing, err := ns.ListHost(ctx)
	if err != nil {
		return nil, err
	}
	return readHostTable(listing)
}

// verifyHost compares the table in the namespace with drops, rule by rule, and
// keeps it for the next start.
func (n *rootlessNFT) verifyHost(ctx context.Context, ns rootlessNetns, drops []netip.Prefix) error {
	got, err := listHostTable(ctx, ns)
	if err != nil {
		return err
	}
	want := []string{hostChain, n.Bridge + " established reply accept"}
	for _, a := range n.access {
		p := netip.PrefixFrom(a.Addr(), a.Addr().BitLen())
		want = append(want, fmt.Sprintf("%s %s %s tcp %d accept", n.Bridge, family(p), p, a.Port()))
	}
	for _, p := range drops {
		want = append(want, fmt.Sprintf("%s %s %s drop", n.Bridge, family(p), p))
	}
	if !slices.Equal(got, want) {
		return errHostTable
	}
	// As for the Guard, a state that cannot be written is no reason to stop
	// running servers. The next check tries again, and the next start stops
	// them if it never worked.
	if state := strings.Join(want, "\n"); state != n.saved && n.Save(state) == nil {
		n.saved = state
	}
	return nil
}

const hostChain = "chain forward filter forward -10 accept"

// readHostTable reduces the listing to one line for every chain and rule. What
// hostRules does not write is an error.
func readHostTable(listing []byte) ([]string, error) {
	unknown := errors.New("rootless: unexpected content in the inet halvo_host table")
	var doc struct {
		Nftables []struct {
			Metainfo json.RawMessage `json:"metainfo"`
			Table    map[string]any  `json:"table"`
			Chain    *struct {
				Name, Type, Hook, Policy string
				Prio                     int
			} `json:"chain"`
			Rule *struct {
				Expr []json.RawMessage `json:"expr"`
			} `json:"rule"`
		} `json:"nftables"`
	}
	if err := json.Unmarshal(listing, &doc); err != nil {
		return nil, unknown
	}
	var out []string
	for _, item := range doc.Nftables {
		switch {
		case item.Metainfo != nil:
		case item.Table != nil:
			// Flags such as dormant, which turns every rule off, are more keys.
			delete(item.Table, "handle")
			if !maps.Equal(item.Table, map[string]any{"family": "inet", "name": hostTable}) {
				return nil, unknown
			}
		case item.Chain != nil:
			c := item.Chain
			out = append(out, fmt.Sprintf("chain %s %s %s %d %s", c.Name, c.Type, c.Hook, c.Prio, c.Policy))
		case item.Rule != nil:
			var words []string
			for _, raw := range item.Rule.Expr {
				word, ok := readHostExpr(raw)
				if !ok {
					return nil, unknown
				}
				words = append(words, word)
			}
			out = append(out, strings.Join(words, " "))
		default:
			return nil, unknown
		}
	}
	return out, nil
}

// readHostExpr reads one expression of a rule of hostRules.
func readHostExpr(raw json.RawMessage) (string, bool) {
	var e map[string]json.RawMessage
	if json.Unmarshal(raw, &e) != nil || len(e) != 1 {
		return "", false
	}
	if _, ok := e["accept"]; ok {
		return "accept", true
	}
	if _, ok := e["drop"]; ok {
		return "drop", true
	}
	var m struct {
		Op   string `json:"op"`
		Left struct {
			Meta *struct {
				Key string `json:"key"`
			} `json:"meta"`
			CT *struct {
				Key string `json:"key"`
			} `json:"ct"`
			Payload *struct {
				Protocol string `json:"protocol"`
				Field    string `json:"field"`
			} `json:"payload"`
		} `json:"left"`
		Right json.RawMessage `json:"right"`
	}
	if json.Unmarshal(e["match"], &m) != nil {
		return "", false
	}
	var text string
	isText := json.Unmarshal(m.Right, &text) == nil
	switch l := m.Left; {
	case l.Meta != nil && l.Meta.Key == "iifname" && m.Op == "==" && isText:
		return text, true
	case l.CT != nil && (l.CT.Key == "state" && (m.Op == "in" || m.Op == "==") || l.CT.Key == "direction" && m.Op == "==") && isText:
		return text, true
	case l.Payload != nil && l.Payload.Protocol == "tcp" && l.Payload.Field == "dport" && m.Op == "==":
		var port uint16
		return "tcp " + string(m.Right), json.Unmarshal(m.Right, &port) == nil
	case l.Payload != nil && l.Payload.Field == "daddr" && m.Op == "==":
		if isText {
			addr, err := netip.ParseAddr(text)
			if err != nil {
				return "", false
			}
			return l.Payload.Protocol + " " + netip.PrefixFrom(addr, addr.BitLen()).String(), true
		}
		var right struct {
			Prefix *struct {
				Addr netip.Addr `json:"addr"`
				Len  int        `json:"len"`
			} `json:"prefix"`
		}
		if json.Unmarshal(m.Right, &right) != nil || right.Prefix == nil {
			return "", false
		}
		return l.Payload.Protocol + " " + netip.PrefixFrom(right.Prefix.Addr, right.Prefix.Len).String(), true
	}
	return "", false
}
