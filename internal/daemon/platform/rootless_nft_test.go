package platform

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/halvo/halvo/internal/daemon/network"
)

// fakeNetns is the network namespace of the containers with its tables. It
// lists the table of the host as nft 1.0 does, see TestAttackRealRootlessS15
// for the real one.
type fakeNetns struct {
	id     netnsID
	halvo  string // the script of the Guard
	host   string // the chain of the host's table, "" without the table
	flags  any    // of that table
	fail   error
	opened int // that are not closed
	dialed int // connections that are not closed
	writes int
}

// dial is a connection to the Docker of this namespace.
func (f *fakeNetns) dial(err error) (net.Conn, netnsID, error) {
	if err != nil {
		return nil, netnsID{}, err
	}
	near, far := net.Pipe()
	_ = far.Close()
	f.dialed++
	return &fakeConn{Conn: near, ns: f}, f.id, nil
}

type fakeConn struct {
	net.Conn
	ns *fakeNetns
}

func (c *fakeConn) Close() error { c.ns.dialed--; return c.Conn.Close() }

func (f *fakeNetns) ID() netnsID  { return f.id }
func (f *fakeNetns) Close() error { f.opened--; return nil }

func (f *fakeNetns) Write(_ context.Context, script string) error {
	if f.fail != nil {
		return f.fail
	}
	f.writes++
	halvo, host, ok := strings.Cut(script, "table inet halvo_host {}\ndelete table inet halvo_host\n")
	if !ok {
		return errors.New("the script does not replace the table of the host")
	}
	if halvo != "" {
		f.halvo = halvo
	}
	f.host, f.flags = host, nil
	return nil
}

func (f *fakeNetns) List(context.Context) ([]byte, error) {
	if f.fail != nil || f.halvo == "" {
		return nil, errors.Join(errors.New("no such table"), f.fail)
	}
	return []byte(f.halvo), nil
}

func (f *fakeNetns) ListHost(context.Context) ([]byte, error) {
	if f.fail != nil || f.host == "" {
		return nil, errors.Join(errors.New("no such table"), f.fail)
	}
	return listHost(f.host, f.flags), nil
}

// listHost writes the script of hostRules, with flags of the table, as nft -j
// lists it.
func listHost(script string, flags any) []byte {
	type object = map[string]any
	match := func(op string, left object, right any) object {
		return object{"match": object{"op": op, "left": left, "right": right}}
	}
	table := object{"family": "inet", "name": hostTable, "handle": 5}
	if flags != nil {
		table["flags"] = flags
	}
	items := []object{{"metainfo": object{"json_schema_version": 1}}, {"table": table}}
	for line := range strings.Lines(script) {
		f := strings.Fields(line)
		if len(f) > 0 && f[0] == "type" {
			// type filter hook forward priority filter - 10; policy accept;
			items = append(items, object{"chain": object{"name": "forward", "type": f[1], "hook": f[3], "prio": -10, "policy": strings.TrimSuffix(f[9], ";")}})
		}
		if len(f) == 0 || f[0] != "iifname" {
			continue
		}
		bridge, _ := strconv.Unquote(f[1])
		expr := []object{match("==", object{"meta": object{"key": "iifname"}}, bridge)}
		for f = f[2:]; len(f) > 0; {
			switch f[0] {
			case "accept", "drop":
				expr, f = append(expr, object{f[0]: nil}), f[1:]
			case "ct":
				op := map[string]string{"state": "in", "direction": "=="}[f[1]]
				expr, f = append(expr, match(op, object{"ct": object{"key": f[1]}}, f[2])), f[3:]
			case "tcp":
				port, _ := strconv.Atoi(f[2])
				expr, f = append(expr, match("==", object{"payload": object{"protocol": "tcp", "field": "dport"}}, port)), f[3:]
			case "ip", "ip6":
				var right any = f[2]
				if p, err := netip.ParsePrefix(f[2]); err == nil && p.IsSingleIP() {
					right = p.Addr().String()
				} else if err == nil {
					right = object{"prefix": object{"addr": p.Addr().String(), "len": p.Bits()}}
				}
				expr, f = append(expr, match("==", object{"payload": object{"protocol": f[0], "field": f[1]}}, right)), f[3:]
			default:
				panic(line)
			}
		}
		items = append(items, object{"rule": object{"family": "inet", "table": hostTable, "chain": "forward", "expr": expr}})
	}
	b, err := json.Marshal(object{"nftables": items})
	if err != nil {
		panic(err)
	}
	return b
}

func parsePrefixes(list ...string) []netip.Prefix {
	var out []netip.Prefix
	for _, s := range list {
		out = append(out, netip.MustParsePrefix(s))
	}
	return out
}

func defaultSubnets() (ipv4, ipv6 netip.Prefix) {
	return netip.MustParsePrefix(network.DefaultIPv4), netip.MustParsePrefix(network.DefaultIPv6)
}

func newFakeNFT(ns *fakeNetns, host *[]netip.Prefix) *rootlessNFT {
	state := ""
	return newFakeNFTAfter(ns, host, &state)
}

// newFakeNFTAfter is the one of a halvod that starts with state.
func newFakeNFTAfter(ns *fakeNetns, host *[]netip.Prefix, state *string) *rootlessNFT {
	return &rootlessNFT{
		busy:   make(chan struct{}, 1),
		Open:   func(context.Context) (rootlessNetns, error) { ns.opened++; return ns, nil },
		Dial:   func(context.Context) (net.Conn, netnsID, error) { return ns.dial(nil) },
		Host:   func() ([]netip.Prefix, error) { return *host, nil },
		Bridge: "halvo0", Own: defaultSubnets,
		Uncovered: func([]netip.Prefix) {},
		Load:      func() string { return *state }, Save: func(s string) error { *state = s; return nil },
	}
}

const guardScript = "table inet halvo {}\n"

// The containers are kept from every address and inner network of the machine,
// and only what overlaps their own bridge is left out.
//
// Task: TASK-0585 AC-02
func TestAttackRootlessHostRules(t *testing.T) {
	ns := &fakeNetns{id: netnsID{4, 7}}
	host := parsePrefixes("203.0.113.5/32", "127.0.0.1/32", "2001:db8::5/128", "172.18.0.1/16", "172.29.0.1/32", "203.0.113.5/32")
	n := newFakeNFT(ns, &host)
	if err := n.Apply(t.Context(), guardScript); err != nil {
		t.Fatal(err)
	}
	want := `table inet halvo_host {
	chain forward {
		type filter hook forward priority filter - 10; policy accept;
		iifname "halvo0" ct state established ct direction reply accept
		iifname "halvo0" ip daddr 127.0.0.1/32 drop
		iifname "halvo0" ip daddr 172.18.0.0/16 drop
		iifname "halvo0" ip daddr 203.0.113.5/32 drop
		iifname "halvo0" ip6 daddr 2001:db8::5/128 drop
	}
}
`
	if ns.host != want || ns.halvo != guardScript {
		t.Errorf("%s\n%s", ns.halvo, ns.host)
	}
	if b, err := n.List(t.Context()); err != nil || string(b) != guardScript {
		t.Errorf("List = %s, %v", b, err)
	}
	if ns.opened != 1 {
		t.Errorf("%d namespaces stay open, want the one with the firewall", ns.opened)
	}
}

// Containers start only on a connection to the Docker whose namespace has the
// firewall: not before it is written, not after a restart of Docker, and again
// after it is written there.
//
// Task: TASK-0585 AC-02
func TestAttackRootlessStartsNeedTheFirewall(t *testing.T) {
	ns := &fakeNetns{id: netnsID{4, 7}}
	host := parsePrefixes("203.0.113.5/32")
	n := newFakeNFT(ns, &host)
	guard := &network.Guard{NFT: n}
	if _, ok := guard.NFT.(network.Locator); !ok {
		t.Fatal("the Guard does not ask where the table is")
	}
	refused := func(when string) {
		t.Helper()
		if conn, err := n.DialGuarded(t.Context()); conn != nil || !errors.Is(err, network.ErrUnavailable) {
			t.Errorf("%s: %v", when, err)
		}
		if err := n.Located(t.Context()); !errors.Is(err, network.ErrUnavailable) {
			t.Errorf("%s: %v", when, err)
		}
	}
	allowed := func(when string) {
		t.Helper()
		if err := n.Located(t.Context()); err != nil {
			t.Errorf("%s: %v", when, err)
		}
		conn, err := n.DialGuarded(t.Context())
		if err != nil || ns.dialed != 1 {
			t.Fatalf("%s: %v, %d connections", when, err, ns.dialed)
		}
		_ = conn.Close()
	}
	refused("before the first rule")
	if err := n.Apply(t.Context(), guardScript); err != nil {
		t.Fatal(err)
	}
	allowed("with the firewall")
	// The namespace stays open, or its number could be the one of the next.
	if ns.opened != 1 {
		t.Errorf("%d namespaces are held", ns.opened)
	}
	ns.id = netnsID{4, 8}
	refused("after a restart of Docker")
	ns.fail = errors.New("nft fails")
	if err := n.Apply(t.Context(), guardScript); err == nil {
		t.Fatal("Apply without nft")
	}
	refused("after an Apply that failed")
	ns.fail = nil
	if err := n.Apply(t.Context(), guardScript); err != nil {
		t.Fatal(err)
	}
	allowed("with the firewall in the new namespace")
	if ns.opened != 1 || ns.dialed != 0 {
		t.Errorf("%d namespaces are held, %d connections stay open", ns.opened, ns.dialed)
	}
	down := errors.New("down")
	n.Dial = func(context.Context) (net.Conn, netnsID, error) { return ns.dial(down) }
	if err := n.Located(t.Context()); !errors.Is(err, down) {
		t.Errorf("Docker is down: %v", err)
	}
}

// Every deviation is an error, which quarantines the servers.
//
// Task: TASK-0585 AC-02
func TestAttackRootlessFirewallDeviation(t *testing.T) {
	if network.TableFamily != "inet" || network.TableName != guardTable {
		t.Errorf("the table of the Guard is %s %s", network.TableFamily, network.TableName)
	}
	down := errors.New("down")
	for name, change := range map[string]func(*fakeNetns, *rootlessNFT){
		"table gone": func(ns *fakeNetns, _ *rootlessNFT) { ns.host = "" },
		// The rules look the same, but the kernel skips them. nft 1.1.6 lists
		// the flags as an array.
		"switched off":             func(ns *fakeNetns, _ *rootlessNFT) { ns.flags = "dormant" },
		"switched off, nft 1.1.6":  func(ns *fakeNetns, _ *rootlessNFT) { ns.flags = []string{"dormant"} },
		"owned by another process": func(ns *fakeNetns, _ *rootlessNFT) { ns.flags = []string{"owner"} },
		"rule gone": func(ns *fakeNetns, _ *rootlessNFT) {
			ns.host = strings.Replace(ns.host, "\t\tiifname \"halvo0\" ip daddr 203.0.113.5/32 drop\n", "", 1)
		},
		"rule added": func(ns *fakeNetns, _ *rootlessNFT) {
			ns.host = strings.Replace(ns.host, "\t\tiifname", "\t\tiifname \"halvo0\" accept\n\t\tiifname", 1)
		},
		"another bridge": func(ns *fakeNetns, _ *rootlessNFT) { ns.host = strings.ReplaceAll(ns.host, "halvo0", "halvo1") },
		"another address": func(ns *fakeNetns, _ *rootlessNFT) {
			ns.host = strings.Replace(ns.host, "203.0.113.5", "203.0.113.6", 1)
		},
		"another verdict": func(ns *fakeNetns, _ *rootlessNFT) { ns.host = strings.Replace(ns.host, "drop", "accept", 1) },
		"another policy": func(ns *fakeNetns, _ *rootlessNFT) {
			ns.host = strings.Replace(ns.host, "policy accept", "policy drop", 1)
		},
		"another hook": func(ns *fakeNetns, _ *rootlessNFT) {
			ns.host = strings.Replace(ns.host, "hook forward", "hook output", 1)
		},
		"new namespace": func(ns *fakeNetns, _ *rootlessNFT) { ns.id = netnsID{4, 8} },
		"nft fails":     func(ns *fakeNetns, _ *rootlessNFT) { ns.fail = down },
		"Docker is gone": func(_ *fakeNetns, n *rootlessNFT) {
			n.Open = func(context.Context) (rootlessNetns, error) { return nil, down }
		},
		"addresses unread": func(_ *fakeNetns, n *rootlessNFT) { n.Host = func() ([]netip.Prefix, error) { return nil, down } },
		"no addresses":     func(_ *fakeNetns, n *rootlessNFT) { n.Host = func() ([]netip.Prefix, error) { return nil, nil } },
	} {
		t.Run(name, func(t *testing.T) {
			ns := &fakeNetns{id: netnsID{4, 7}}
			host := parsePrefixes("203.0.113.5/32")
			n := newFakeNFT(ns, &host)
			if err := n.Apply(t.Context(), guardScript); err != nil {
				t.Fatal(err)
			}
			before := ns.host
			if _, err := n.List(t.Context()); err != nil {
				t.Fatal(err)
			}
			change(ns, n)
			if b, err := n.List(t.Context()); err == nil {
				t.Errorf("no deviation: %s", b)
			}
			if ns.opened != 1 {
				t.Errorf("%d namespaces stay open", ns.opened)
			}
			// The Guard then writes the tables again.
			ns.fail = nil
			if again := newFakeNFT(ns, &host); again.Apply(t.Context(), guardScript) != nil || ns.host != before {
				t.Errorf("not restored: %s", ns.host)
			}
		})
	}
	// Before the first Apply nothing counts as verified.
	host := parsePrefixes("203.0.113.5/32")
	if _, err := newFakeNFT(&fakeNetns{id: netnsID{4, 7}}, &host).List(t.Context()); err == nil {
		t.Error("a namespace that halvod never wrote to counts as verified")
	}
}

// A restart of halvod finds the firewall of the one before it as it was and
// leaves the servers alone, also with a database host and after a new address
// of the machine. A change in between is a deviation.
//
// Task: TASK-0585 AC-02
func TestAttackRootlessFirewallAfterRestart(t *testing.T) {
	script := "table inet halvo {\n\tchain database_access {\n\t\tiifname \"halvo0\" ip daddr 203.0.113.5 tcp dport 3306 accept\n\t}\n}\n"
	for name, tc := range map[string]struct {
		change func(*fakeNetns)
		state  func(string) string
		ok     bool
	}{
		"untouched":  {ok: true},
		"table gone": {change: func(ns *fakeNetns) { ns.host = "" }},
		"rule gone": {change: func(ns *fakeNetns) {
			ns.host = strings.Replace(ns.host, "\t\tiifname \"halvo0\" ip daddr 198.51.100.1/32 drop\n", "", 1)
		}},
		"rule added": {change: func(ns *fakeNetns) {
			ns.host = strings.Replace(ns.host, "\t\tiifname", "\t\tiifname \"halvo0\" accept\n\t\tiifname", 1)
		}},
		"not known what it was": {state: func(string) string { return "" }},
	} {
		ns, state := &fakeNetns{id: netnsID{4, 7}}, ""
		host := parsePrefixes("203.0.113.5/32")
		before := newFakeNFTAfter(ns, &host, &state)
		if err := before.Apply(t.Context(), script); err != nil {
			t.Fatal(err)
		}
		host = append(host, netip.MustParsePrefix("198.51.100.1/32"))
		if _, err := before.List(t.Context()); err != nil {
			t.Fatal(err)
		}
		if tc.change != nil {
			tc.change(ns)
		}
		if tc.state != nil {
			state = tc.state(state)
		}
		host = append(host, netip.MustParsePrefix("192.0.2.1/32")) // while halvod is down
		after, writes := newFakeNFTAfter(ns, &host, &state), ns.writes
		if b, err := after.List(t.Context()); (err == nil) != tc.ok || tc.ok && string(b) != script || ns.writes != writes {
			t.Errorf("%s: %s, %v, %d writes", name, b, err, ns.writes-writes)
		}
		if err := after.Apply(t.Context(), script); err != nil || !strings.Contains(ns.host, "192.0.2.1/32 drop") {
			t.Errorf("%s: %v, %s", name, err, ns.host)
		}
		if _, err := after.List(t.Context()); err != nil || ns.opened != 2 {
			t.Errorf("%s: %v, %d namespaces are held, want one by each halvod", name, err, ns.opened)
		}
	}
	// A full disk stops no server, and the state follows when there is room.
	host, kept, full := parsePrefixes("203.0.113.5/32"), "", true
	n := newFakeNFT(&fakeNetns{id: netnsID{4, 7}}, &host)
	n.Save = func(state string) error {
		if full {
			return errors.New("disk full")
		}
		kept = state
		return nil
	}
	err := n.Apply(t.Context(), script)
	_, lerr := n.List(t.Context())
	if err != nil || lerr != nil || kept != "" {
		t.Errorf("full disk: %v, %v, %q", err, lerr, kept)
	}
	full = false
	if _, err := n.List(t.Context()); err != nil || !strings.Contains(kept, "203.0.113.5/32 drop") {
		t.Errorf("room again: %v, %q", err, kept)
	}
}

// A new address of the machine is blocked without a quarantine.
//
// Task: TASK-0585 AC-02
func TestRootlessHostAddressChange(t *testing.T) {
	ns := &fakeNetns{id: netnsID{4, 7}}
	host := parsePrefixes("203.0.113.5/32")
	n := newFakeNFT(ns, &host)
	if err := n.Apply(t.Context(), guardScript); err != nil {
		t.Fatal(err)
	}
	host = append(host, netip.MustParsePrefix("198.51.100.1/32"))
	for range 2 {
		if _, err := n.List(t.Context()); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(ns.host, "198.51.100.1/32 drop") || ns.halvo != guardScript {
			t.Errorf("%s%s", ns.halvo, ns.host)
		}
	}
	if ns.writes != 2 {
		t.Errorf("%d writes, want one for the start and one for the address", ns.writes)
	}
}

// A network of the machine around the subnet of the bridge cannot be blocked as
// a whole. That is said once, until it changes.
//
// Task: TASK-0585 AC-02
func TestRootlessWiderNetwork(t *testing.T) {
	ns := &fakeNetns{id: netnsID{4, 7}}
	host := parsePrefixes("203.0.113.5/32", "172.29.0.1/32", "172.29.0.0/16", "172.16.0.1/32")
	n := newFakeNFT(ns, &host)
	var said [][]netip.Prefix
	n.Uncovered = func(networks []netip.Prefix) { said = append(said, networks) }
	check := func(want ...[]netip.Prefix) {
		t.Helper()
		if _, err := n.List(t.Context()); err != nil {
			t.Fatal(err)
		}
		if !slices.EqualFunc(said, want, slices.Equal[[]netip.Prefix]) {
			t.Errorf("%v, want %v", said, want)
		}
	}
	if err := n.Apply(t.Context(), guardScript); err != nil {
		t.Fatal(err)
	}
	check()
	wider := parsePrefixes("172.16.0.0/12")
	host = append(host, netip.MustParsePrefix("172.16.0.1/12"))
	check(wider)
	check(wider)
	host = host[:len(host)-1]
	check(wider, nil)
}

// A database host that servers may reach is an exception in the chain that
// their packets pass, for its port only, and only as the Guard writes it.
//
// Task: TASK-0585 AC-02
func TestAttackRootlessDatabaseAccess(t *testing.T) {
	// As the Guard writes it; TestAttackRealRootlessS15 uses its own script.
	script := `table inet halvo {
	chain input {
		type filter hook input priority filter - 10; policy accept;
		iifname "halvo0" jump database_access
		iifname "halvo0" drop
	}
	chain database_access {
		iifname "halvo0" ip daddr 203.0.113.5 tcp dport 3306 accept
		iifname "halvo0" ip6 daddr 2001:db8::5 tcp dport 5432 accept
	}
}
`
	ns := &fakeNetns{id: netnsID{4, 7}}
	host := parsePrefixes("203.0.113.5/32", "2001:db8::5/128")
	n := newFakeNFT(ns, &host)
	if err := n.Apply(t.Context(), script); err != nil {
		t.Fatal(err)
	}
	if _, err := n.List(t.Context()); err != nil {
		t.Error(err)
	}
	var rules []string
	for line := range strings.Lines(ns.host) {
		if line = strings.TrimSpace(line); strings.HasPrefix(line, "iifname") {
			rules = append(rules, line)
		}
	}
	want := []string{
		`iifname "halvo0" ct state established ct direction reply accept`,
		`iifname "halvo0" ip daddr 203.0.113.5 tcp dport 3306 accept`,
		`iifname "halvo0" ip6 daddr 2001:db8::5 tcp dport 5432 accept`,
		`iifname "halvo0" ip daddr 203.0.113.5/32 drop`,
		`iifname "halvo0" ip6 daddr 2001:db8::5/128 drop`,
	}
	if !slices.Equal(rules, want) {
		t.Errorf("%s", ns.host)
	}
	for _, rule := range []string{"accept", `iifname "halvo0" ip daddr 0.0.0.0/0 tcp dport 1 accept`, `iifname "eth0" ip daddr 203.0.113.5 tcp dport 3306 accept`, `iifname "halvo0" ip daddr 203.0.113.5 udp dport 3306 accept`} {
		if err := n.Apply(t.Context(), "table inet halvo {\n\tchain database_access {\n\t\t"+rule+"\n\t}\n}\n"); err == nil {
			t.Errorf("%q was taken over", rule)
		}
	}
}

// A command to Docker waits for a check of the firewall only as long as the
// command itself may take, and so does a second check.
//
// Task: TASK-0585 AC-02
func TestRootlessNFTWaitsNoLongerThanAsked(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ns := &fakeNetns{id: netnsID{4, 7}}
		host := parsePrefixes("203.0.113.5/32")
		n := newFakeNFT(ns, &host)
		if err := n.Apply(t.Context(), guardScript); err != nil {
			t.Fatal(err)
		}
		open, hang, ended := n.Open, make(chan struct{}), make(chan error, 1)
		n.Open = func(ctx context.Context) (rootlessNetns, error) { <-hang; return open(ctx) }
		go func() { _, err := n.List(t.Context()); ended <- err }()
		synctest.Wait()
		for name, call := range map[string]func(context.Context) error{
			"Located": n.Located,
			"List":    func(ctx context.Context) error { _, err := n.List(ctx); return err },
			"Apply":   func(ctx context.Context) error { return n.Apply(ctx, guardScript) },
		} {
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			began := time.Now()
			if err := call(ctx); !errors.Is(err, context.DeadlineExceeded) || time.Since(began) != time.Second {
				t.Errorf("%s: %v after %s", name, err, time.Since(began))
			}
			cancel()
		}
		close(hang)
		if err := <-ended; err != nil {
			t.Error(err)
		}
		if err := n.Located(t.Context()); err != nil {
			t.Error("after the check: ", err)
		}
	})
}
