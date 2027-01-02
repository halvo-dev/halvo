package network

import (
	"errors"
	"net"
	"net/netip"
	"slices"
	"strings"
	"testing"
)

// hostAt gives the node these addresses until the test ends.
func hostAt(t *testing.T, addrs ...string) {
	t.Helper()
	previous := interfaceAddrs
	t.Cleanup(func() { interfaceAddrs = previous })
	setHost(addrs...)
}

func setHost(addrs ...string) {
	interfaceAddrs = func() ([]net.Addr, error) {
		var out []net.Addr
		for _, a := range addrs {
			out = append(out, &net.IPAddr{IP: net.ParseIP(a)})
		}
		return out, nil
	}
}

// The rules for a panel on this node (golden): its non-public addresses are
// closed, and its port on every other address of the node but the public ones of
// the panel and the ports of containers on the bridge.
//
// Task: TASK-0772 AC-01, AC-02
func TestPanelOnThisNodeGolden(t *testing.T) {
	c := config()
	c.PanelAddrs = append(c.PanelAddrs, netip.MustParseAddr("2606:4700::1111"))
	want := []string{
		`ip daddr 10.0.0.5 tcp dport 443 drop`,
		`ip daddr 10.0.0.5 udp dport 443 drop`,
		`ip daddr 203.0.113.9 tcp dport 443 drop`,
		`ip daddr 203.0.113.9 udp dport 443 drop`,
		`ip6 daddr fd12::5 tcp dport 443 drop`,
		`ip6 daddr fd12::5 udp dport 443 drop`,
		`ct direction original ct original ip daddr 10.0.0.5 meta l4proto { tcp, udp } ct original proto-dst 443 drop`,
		`ct direction original ct original ip daddr 203.0.113.9 meta l4proto { tcp, udp } ct original proto-dst 443 drop`,
		`ct direction original ct original ip6 daddr fd12::5 meta l4proto { tcp, udp } ct original proto-dst 443 drop`,
	}
	if got := panelDrops(c, `"halvo0"`); !slices.Equal(got, want) {
		t.Errorf("on another machine:\n%s", strings.Join(got, "\n"))
	}
	c.PanelHere = true
	want = append(want,
		`ct original ip daddr 8.8.8.8 meta l4proto { tcp, udp } ct original proto-dst 443 return`,
		`ct original ip6 daddr 2606:4700::1111 meta l4proto { tcp, udp } ct original proto-dst 443 return`,
		`oifname != "halvo0" ct direction original ct status dnat meta l4proto { tcp, udp } ct original proto-dst 443 drop`)
	if got := panelDrops(c, `"halvo0"`); !slices.Equal(got, want) {
		t.Errorf("on this node:\n%s", strings.Join(got, "\n"))
	}
}

// Only a non-public address of the panel on this node counts, and a node that
// cannot tell its addresses closes the port.
func TestPanelHere(t *testing.T) {
	hostAt(t, "10.0.0.5", "8.8.8.8", "fd12::5")
	for addrs, want := range map[string]bool{"10.0.0.5": true, "::ffff:10.0.0.5": true, "fd12::5": true, "8.8.8.8 fd12::5": true, "127.0.1.1": true, "10.0.0.6": false, "8.8.8.8": false, "8.8.8.8 10.0.0.6": false} {
		var panel []netip.Addr
		for a := range strings.FieldsSeq(addrs) {
			panel = append(panel, netip.MustParseAddr(a))
		}
		if got := panelHere(panel); got != want {
			t.Errorf("%s: %v, want %v", addrs, got, want)
		}
	}
	interfaceAddrs = func() ([]net.Addr, error) { return nil, errors.New("failed") }
	if !panelHere([]netip.Addr{netip.MustParseAddr("10.0.0.6")}) || panelHere([]netip.Addr{netip.MustParseAddr("8.8.8.8")}) {
		t.Error("the addresses of the node are unknown")
	}
}

// The table follows within one check when the address of the panel comes to this
// node or leaves it, for example with a VPN. Servers go on. A changed rule is a
// deviation like any other.
//
// Task: TASK-0772 AC-03
func TestPanelAddressMovesToThisNode(t *testing.T) {
	hostAt(t, "192.0.2.1")
	g, d, n, q := guard()
	if _, _, err := g.Start(t.Context(), ""); err != nil {
		t.Fatal(err)
	}
	const rule = `iifname "halvo0" oifname != "halvo0" ct direction original ct status dnat meta l4proto { tcp, udp } ct original proto-dst 443 drop`
	check := func(label string, want bool, applies int) {
		t.Helper()
		n.mu.Lock()
		defer n.mu.Unlock()
		if slices.Contains(n.rules, rule) != want || n.applies != applies || q.calls != 0 || d.disconnected != 0 || g.Require() != nil {
			t.Fatalf("%s: %d applies, %d quarantines, %v\n%s", label, n.applies, q.calls, g.Require(), strings.Join(n.rules, "\n"))
		}
	}
	check("on another machine", false, 1)
	setHost("192.0.2.1", "10.0.0.5")
	g.Tick(t.Context(), false)
	check("it came", true, 2)
	g.Tick(t.Context(), false)
	check("it stays", true, 2)
	setHost("192.0.2.1")
	g.Tick(t.Context(), false)
	check("it left", false, 3)
	setHost("10.0.0.5")
	g.Tick(t.Context(), false)
	check("it is back", true, 4)

	n.mu.Lock()
	i := slices.Index(n.rules, rule)
	n.rules[i] = strings.Replace(rule, "443", "444", 1)
	n.mu.Unlock()
	g.Tick(t.Context(), false)
	if q.calls != 1 || d.disconnected != 1 || !slices.Contains(n.rules, rule) || g.Require() != nil {
		t.Fatalf("a changed rule: %d quarantines, %v", q.calls, g.Require())
	}
}

// An update of halvod finds the table of the version before. It is the one that
// version saved, so the servers go on while the new rules are written.
//
// Task: TASK-0772 AC-03
func TestUpdateReplacesTheRulesWithoutAQuarantine(t *testing.T) {
	hostAt(t, "10.0.0.5")
	g, d, n, q := guard()
	script, err := Ruleset(g.Config)
	if err != nil {
		t.Fatal(err)
	}
	var before []string
	for line := range strings.Lines(script) {
		if !strings.Contains(line, "ct original") {
			before = append(before, line)
		}
	}
	if err = n.Apply(t.Context(), strings.Join(before, "")); err != nil {
		t.Fatal(err)
	}
	listing, err := n.List(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	saved, err := Canonical(listing)
	if err != nil {
		t.Fatal(err)
	}
	if err = d.CreateNetwork(t.Context(), NetworkName, g.Config); err != nil {
		t.Fatal(err)
	}
	state, quarantined, err := g.Start(t.Context(), saved)
	if err != nil || quarantined || q.calls != 0 || d.disconnected != 0 {
		t.Fatalf("%v, quarantined %v", err, quarantined)
	}
	if state == saved || !strings.Contains(strings.Join(n.rules, "\n"), "ct status dnat") {
		t.Fatalf("the rules are the ones of before:\n%s", strings.Join(n.rules, "\n"))
	}
}

// The rules for the source of a packet on its way to a server follow the networks
// of Docker within one check, and the servers go on. A network of the operator
// that servers can join is protected like the Halvo bridge.
//
// Task: TASK-0775 AC-03
func TestTheRulesFollowTheDockerNetworks(t *testing.T) {
	g, d, n, q := guard()
	g.CustomNetworks = []string{"backend", "missing"}
	network := func(name, bridge string, subnets ...string) LocalNetwork {
		l := LocalNetwork{Name: name, Bridge: bridge}
		for _, s := range subnets {
			l.Subnets = append(l.Subnets, netip.MustParsePrefix(s))
		}
		return l
	}
	halvo, first := network("halvo", "halvo0", "172.29.0.0/16"), network("bridge", "docker0", "172.17.0.0/16")
	check := func(label, to string, applies int, sources ...string) {
		t.Helper()
		want := []string{to + " fib saddr type { local, anycast, broadcast } drop"}
		for _, s := range sources {
			want = append(want, to+" ct direction original "+s+" fib saddr . iif oif missing drop")
		}
		n.mu.Lock()
		defer n.mu.Unlock()
		var got, broadcast, wantBroadcast []string
		for _, rule := range n.rules {
			if strings.HasPrefix(rule, "oifname ") {
				got = append(got, rule)
			}
			if strings.Contains(rule, "fib daddr type broadcast") {
				broadcast = append(broadcast, rule)
			}
		}
		// A network of the operator with servers keeps its broadcasts to itself.
		if strings.Contains(to, "br-2") {
			wantBroadcast = []string{`iifname { "halvo0", "br-2" } fib daddr type broadcast fib daddr . iif type != broadcast drop`}
		}
		if !slices.Equal(got, want) || !slices.Equal(broadcast, wantBroadcast) || n.applies != applies || q.calls != 0 || d.disconnected != 0 || g.Require() != nil {
			t.Fatalf("%s: %d applies, %d quarantines, %v\n%s", label, n.applies, q.calls, g.Require(), strings.Join(append(got, broadcast...), "\n"))
		}
	}
	const one, own4, own6 = `oifname "halvo0"`, "ip saddr 172.29.0.0/16", "ip6 saddr fd48:616c:766f::/64"
	d.unlisted = errors.New("no answer")
	if _, _, err := g.Start(t.Context(), ""); err == nil || g.Require() == nil {
		t.Fatal("started without the networks of Docker:", err)
	}
	g, q = &Guard{Docker: d, NFT: n, Config: config(), Quarantine: q, CustomNetworks: g.CustomNetworks}, &fakeQuarantine{}
	g.Quarantine, d.disconnected, d.unlisted = q, 0, nil
	d.locals = []LocalNetwork{halvo, first}
	if _, _, err := g.Start(t.Context(), ""); err != nil {
		t.Fatal(err)
	}
	check("at the start", one, 1, "ip saddr 172.17.0.0/16", own4, own6)
	g.Tick(t.Context(), false)
	check("nothing changed", one, 1, "ip saddr 172.17.0.0/16", own4, own6)
	// Docker lists them in any order.
	d.locals = []LocalNetwork{network("compose", "br-1", "172.18.0.0/16", "fd00:1::/64"), first, halvo}
	g.Tick(t.Context(), false)
	check("a new network", one, 2, "ip saddr 172.17.0.0/16", "ip saddr 172.18.0.0/16", own4, "ip6 saddr fd00:1::/64", own6)
	slices.Reverse(d.locals)
	g.Tick(t.Context(), false)
	check("another order", one, 2, "ip saddr 172.17.0.0/16", "ip saddr 172.18.0.0/16", own4, "ip6 saddr fd00:1::/64", own6)
	d.unlisted = errors.New("no answer")
	g.Tick(t.Context(), false)
	check("no answer", one, 2, "ip saddr 172.17.0.0/16", "ip saddr 172.18.0.0/16", own4, "ip6 saddr fd00:1::/64", own6)
	d.locals, d.unlisted = []LocalNetwork{halvo, first, network("backend", "br-2", "172.19.0.0/16"), network("swarm", "", "10.0.0.0/24")}, nil
	g.Tick(t.Context(), false)
	check("a network with servers", `oifname { "halvo0", "br-2" }`, 3, "ip saddr 10.0.0.0/24", "ip saddr 172.17.0.0/16", "ip saddr 172.19.0.0/16", own4, own6)
	d.locals = []LocalNetwork{halvo, first}
	g.Tick(t.Context(), false)
	check("they are gone", one, 4, "ip saddr 172.17.0.0/16", own4, own6)
}
