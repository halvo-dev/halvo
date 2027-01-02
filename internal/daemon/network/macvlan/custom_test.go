package macvlan

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net/netip"
	"slices"
	"strings"
	"testing"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/runtime"
)

func operatorNetworks() map[string]*NetworkInfo {
	return map[string]*NetworkInfo{
		"backend": {Name: "backend", ID: "id-backend", Scope: "local", Driver: "bridge", Subnet: netip.MustParsePrefix("172.30.0.0/16"), Gateway: netip.MustParseAddr("172.30.0.1")},
		"lan":     {Name: "lan", ID: "id-lan", Scope: "local", Driver: "macvlan", Subnet: netip.MustParsePrefix("192.168.60.0/24"), Gateway: netip.MustParseAddr("192.168.60.1"), Range: netip.MustParsePrefix("192.168.60.128/25")},
		"lan-ip":  {Name: "lan-ip", ID: "id-lan-ip", Scope: "local", Driver: "ipvlan", Subnet: netip.MustParsePrefix("192.168.70.0/24"), Gateway: netip.MustParseAddr("192.168.70.1")},
	}
}

// customNode is a node with the operator's networks and, like most, without
// --macvlan-parent.
func customNode(t *testing.T, names ...string) *node {
	t.Helper()
	n := newNode(t)
	n.d.networks, n.d.events = operatorNetworks(), nil
	n.host = append(n.host, netip.MustParseAddr("172.30.0.1"), netip.MustParseAddr("192.168.60.10"))
	n.m = &Manager{Custom: names, Docker: n.d, NS: n.m.NS, NFT: n.nft, HostAddrs: n.m.HostAddrs, Panel: n.m.Panel, Holder: n.m.Holder, HolderRef: n.m.HolderRef,
		UID: 988, GID: 988, StateDir: t.TempDir(), Quarantine: n.m.Quarantine}
	if err := n.m.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	return n
}

func cnet(name, addr, gateway string) *daemonv1.ServerNetwork {
	return &daemonv1.ServerNetwork{Mode: daemonv1.NetworkMode_NETWORK_MODE_CUSTOM, NetworkName: name, AddressV4: addr, Gateway: gateway}
}

func gamePort(ip string) []runtime.PortBinding {
	return []runtime.PortBinding{{HostIP: netip.MustParseAddr(ip), HostPort: 25570, ContainerPort: 25565, Primary: true}}
}

// startCustom runs a full guarded start on an operator's network.
func (n *node) startCustom(id string, net *daemonv1.ServerNetwork, ports []runtime.PortBinding) (string, int) {
	n.t.Helper()
	sandbox, err := n.m.Prepare(n.t.Context(), id, net, ports)
	if err != nil {
		n.t.Fatalf("prepare: %v", err)
	}
	pid := n.d.startServer(id, sandbox)
	if err = errors.Join(n.m.Created(n.t.Context(), id, sandbox), n.m.Confirm(n.t.Context(), id, pid)); err != nil {
		n.t.Fatalf("start: %v", err)
	}
	return sandbox, pid
}

// A server joins only a network that the operator listed, and never one of
// Halvo or Docker itself, even when it is listed. Nothing is created for a
// refused one.
//
// Task: TASK-0559 Negative 2
// Threat: T-N04
func TestAttackCustomNetworkRefused(t *testing.T) {
	change := func(f func(*NetworkInfo)) func(map[string]*NetworkInfo) {
		return func(m map[string]*NetworkInfo) { f(m["backend"]) }
	}
	listed := []string{"backend", "lan", "lan-ip", "host", "none", "default", "halvo", "halvo-macvlan", "container:abc", "missing", "-x"}
	for name, tc := range map[string]struct {
		net    *daemonv1.ServerNetwork
		ports  []runtime.PortBinding
		change func(map[string]*NetworkInfo)
	}{
		"not listed":              {net: cnet("other", "", "")},
		"no name":                 {net: cnet("", "", "")},
		"missing in Docker":       {net: cnet("missing", "", "")},
		"the host's network":      {net: cnet("host", "", "")},
		"no network":              {net: cnet("none", "", "")},
		"Docker's default mode":   {net: cnet("default", "", "")},
		"the Halvo bridge":        {net: cnet("halvo", "", "")},
		"the macvlan mode":        {net: cnet("halvo-macvlan", "", "")},
		"a container's network":   {net: cnet("container:abc", "", "")},
		"an option":               {net: cnet("-x", "", "")},
		"a prefix of another ID":  {net: cnet("backend", "", ""), change: change(func(i *NetworkInfo) { i.Name = "halvo" })},
		"a network of Halvo":      {net: cnet("backend", "", ""), change: change(func(i *NetworkInfo) { i.Labels = map[string]string{labelNetwork: "bridge"} })},
		"on the interface halvo0": {net: cnet("backend", "", ""), change: change(func(i *NetworkInfo) { i.Bridge = "halvo0" })},
		"overlay":                 {net: cnet("backend", "172.30.0.9", "172.30.0.1"), change: change(func(i *NetworkInfo) { i.Driver = "overlay" })},
		"a plugin":                {net: cnet("backend", "172.30.0.9", "172.30.0.1"), change: change(func(i *NetworkInfo) { i.Driver = "weave" })},
		"swarm scope":             {net: cnet("backend", "", ""), change: change(func(i *NetworkInfo) { i.Scope = "swarm" })},
		"IPv6 only":               {net: cnet("backend", "", ""), change: change(func(i *NetworkInfo) { i.Subnet = netip.Prefix{} })},
		"an address on a bridge":  {net: cnet("backend", "172.30.0.9", "172.30.0.1")},
		"an IPv6 port":            {net: cnet("backend", "", ""), ports: gamePort("::")},
		"macvlan with ports":      {net: cnet("lan", "192.168.60.130", "192.168.60.1"), ports: gamePort("0.0.0.0")},
		"macvlan, no address":     {net: cnet("lan", "", "")},
		"outside the range":       {net: cnet("lan", "192.168.60.20", "192.168.60.1")},
		"another gateway":         {net: cnet("lan", "192.168.60.130", "192.168.60.2")},
		"the gateway's address":   {net: cnet("lan-ip", "192.168.70.1", "192.168.70.1")},
		"the broadcast address":   {net: cnet("lan-ip", "192.168.70.255", "192.168.70.1")},
		"the host's address": {net: cnet("lan", "192.168.60.10", "192.168.60.1"), change: func(m map[string]*NetworkInfo) {
			m["lan"].Range = netip.Prefix{}
		}},
		"macvlan without a gateway": {net: cnet("lan", "192.168.60.130", ""), change: func(m map[string]*NetworkInfo) { m["lan"].Gateway = netip.Addr{} }},
	} {
		n := customNode(t, listed...)
		for _, listed := range listed {
			if n.d.networks[listed] == nil && listed != "missing" { // Docker would find it
				found := *n.d.networks["backend"]
				found.Name = listed
				n.d.networks[listed] = &found
			}
		}
		if tc.change != nil {
			tc.change(n.d.networks)
		}
		if _, err := n.m.Prepare(t.Context(), srvA, tc.net, tc.ports); !errors.Is(err, ErrModeUnavailable) || runtime.Code(err) != "network_mode_unavailable" {
			t.Errorf("%s: %v", name, err)
		}
		if len(n.d.events) != 0 || len(n.d.specs) != 0 {
			t.Errorf("%s: effects %v", name, n.d.events)
		}
	}
	// Without the flag nothing is allowed.
	n := customNode(t)
	if _, err := n.m.Prepare(t.Context(), srvA, cnet("backend", "", ""), nil); !errors.Is(err, ErrModeUnavailable) {
		t.Errorf("without --custom-network: %v", err)
	}
}

// The guard is in the namespace before Prepare returns, on a node without the
// macvlan mode. Docker assigns the address on a bridge and publishes the ports
// there; on macvlan and ipvlan the address is the server's allocation.
//
// Task: TASK-0559 AC-01
func TestCustomPrepare(t *testing.T) {
	n := customNode(t, "backend", "lan", "lan-ip")
	n.startCustom(srvA, cnet("backend", "", ""), gamePort("0.0.0.0"))
	if want := []string{"sandbox-created", "guard"}; !slices.Equal(n.d.events, want) {
		t.Fatalf("events %v, want %v", n.d.events, want)
	}
	spec := n.d.specs[0]
	if spec.Network != "backend" || !spec.Custom || spec.Address.IsValid() || len(spec.Ports) != 1 || spec.Ports[0].HostPort != 25570 {
		t.Fatalf("sandbox %+v", spec)
	}
	if b := n.m.boxes[srvA]; b.addr.String() != "172.30.0.2" || !strings.Contains(b.expected, "ip saddr != 172.30.0.2 drop") {
		t.Fatalf("guard for %s: %s", b.addr, b.expected)
	}
	for id, net := range map[string]*daemonv1.ServerNetwork{srvB: cnet("lan", "192.168.60.130", "192.168.60.1"), srvA: cnet("lan-ip", "192.168.70.9", "192.168.70.1")} {
		n.startCustom(id, net, nil)
		if spec = n.d.specs[len(n.d.specs)-1]; spec.Network != net.GetNetworkName() || spec.Address.String() != net.GetAddressV4() || len(spec.Ports) != 0 {
			t.Fatalf("sandbox %+v", spec)
		}
	}
	// A port that somebody else has is the result of the start.
	n.d.startFail = runtime.Failure("allocation_in_use")
	if _, err := n.m.Prepare(t.Context(), srvA, cnet("backend", "", ""), gamePort("0.0.0.0")); runtime.Code(err) != "allocation_in_use" || len(n.d.sandboxes) != 1 {
		t.Fatalf("%v, sandboxes %d", err, len(n.d.sandboxes))
	}
	// A guard that does not load leaves no sandbox.
	n.d.startFail, n.d.guardFail = nil, errors.New("nft")
	if _, err := n.m.Prepare(t.Context(), srvA, cnet("backend", "", ""), nil); !errors.Is(err, ErrGuardFailed) || len(n.d.sandboxes) != 1 {
		t.Fatalf("%v, sandboxes %d", err, len(n.d.sandboxes))
	}
}

// S-15 on an operator's network: the host, the gateway, the service catalog,
// link-local addresses and the panel are closed; the network itself is open.
//
// Task: TASK-0559 AC-02
// Threat: T-N04
func TestAttackCustomRuleset(t *testing.T) {
	in := Inputs{Host: addrs("192.168.50.10", "172.29.0.1", "127.0.0.1"), Panel: addrs("10.0.0.5", "1.1.1.1"), PanelPort: 443}
	bridge, err := checkCustom("backend", operatorNetworks()["backend"])
	if err != nil {
		t.Fatal(err)
	}
	lan, err := checkCustom("lan", operatorNetworks()["lan"])
	if err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct {
		net    CustomNetwork
		addr   string
		gw, bc string
	}{"bridge": {bridge, "172.30.0.2", "172.30.0.1", "172.30.255.255"}, "macvlan": {lan, "192.168.60.130", "192.168.60.1", "192.168.60.255"}} {
		script, err := CustomRuleset(netip.MustParseAddr(tc.addr), tc.net, in)
		if err != nil {
			t.Fatal(err)
		}
		var rules []string
		for line := range strings.SplitSeq(script, "\n") {
			if strings.HasPrefix(line, "\t\t") && !strings.Contains(line, "type filter") {
				rules = append(rules, strings.TrimSpace(line))
			}
		}
		if rules[0] != `oifname "lo" accept` || rules[1] != "meta nfproto ipv6 drop" || rules[2] != "ip saddr != "+tc.addr+" drop" {
			t.Errorf("%s: begins with %q", name, rules[:3])
		}
		for _, want := range []string{"ip daddr 255.255.255.255 drop", "ip daddr " + tc.bc + " drop", "ip daddr 224.0.0.0/4 drop", "ip daddr " + tc.gw + " drop", "ip daddr 192.168.50.10 drop", "ip daddr 172.29.0.1 drop",
			"ip daddr 10.0.0.5 tcp dport 443 drop", "ip daddr 10.0.0.5 udp dport 443 drop"} {
			if !slices.Contains(rules, want) {
				t.Errorf("%s: no rule %q", name, want)
			}
		}
		if !strings.Contains(script, "169.254.0.0/16") {
			t.Errorf("%s: link-local is open", name)
		}
		// Every rule but loopback and the answers on a bridge drops.
		reply := "ct state established ct direction reply accept"
		for i, rule := range rules[1:] {
			if !strings.HasSuffix(rule, " drop") && (rule != reply || name != "bridge" || i < 2) {
				t.Errorf("%s: rule %q", name, rule)
			}
		}
		// The same order as on the Halvo bridge.
		if i := slices.Index(rules, reply); i >= 0 && slices.ContainsFunc(rules[i:], func(rule string) bool {
			return strings.Contains(rule, "169.254") || strings.Contains(rule, "10.0.0.5")
		}) {
			t.Errorf("%s: another order than on the Halvo bridge: %q", name, rules[i:])
		}
		if slices.Contains(rules, reply) != (name == "bridge") {
			t.Errorf("%s: answers accepted: %v", name, name != "bridge")
		}
		if strings.Contains(script, tc.net.Subnet.String()) || strings.Contains(script, tc.net.Range.String()) {
			t.Errorf("%s: the network itself is closed", name)
		}
	}
	for _, addr := range []string{"172.30.0.1", "10.0.0.1", "fd00::2"} {
		if _, err := CustomRuleset(netip.MustParseAddr(addr), bridge, in); err == nil {
			t.Errorf("a guard for %s", addr)
		}
	}
}

// Every 10 s the guard, the sandbox and its network are checked. A new host
// address is closed on every network, also without the macvlan mode.
//
// Task: TASK-0559 AC-02
func TestCustomTick(t *testing.T) {
	for name, tc := range map[string]struct {
		act         func(*node, *box)
		quarantined bool
	}{
		"nothing changed":   {func(*node, *box) {}, false},
		"the guard is gone": {func(n *node, b *box) { delete(n.d.guards, b.ns.ID()) }, true},
		"a rule is gone": {func(n *node, b *box) {
			n.d.guards[b.ns.ID()] = strings.Replace(n.d.guards[b.ns.ID()], "\t\tip daddr 192.168.50.10 drop\n", "", 1)
		}, true},
		"another network":      {func(n *node, b *box) { n.d.find(b.sandboxID).st.NetworkID = "id-other" }, true},
		"a second network":     {func(n *node, b *box) { n.d.find(b.sandboxID).st.Networks = 2 }, true},
		"another address":      {func(n *node, b *box) { n.d.find(b.sandboxID).st.Address = netip.MustParseAddr("172.30.0.77") }, true},
		"IPv6 is on":           {func(n *node, _ *box) { n.d.ipv6 = true }, true},
		"the server moved out": {func(n *node, _ *box) { n.d.servers[srvA].NetworkContainer = "host" }, true},
		// Docker still calls a server running whose process just ended.
		"the server ended": {func(n *node, _ *box) { delete(n.d.pids, n.d.servers[srvA].Pid) }, false},
		"the server ended and the guard is gone": {func(n *node, b *box) {
			delete(n.d.pids, n.d.servers[srvA].Pid)
			delete(n.d.guards, b.ns.ID())
		}, true},
	} {
		n := customNode(t, "backend")
		n.startCustom(srvA, cnet("backend", "", ""), nil)
		b := n.m.boxes[srvA]
		tc.act(n, b)
		n.m.Tick(t.Context())
		if got := len(n.quarantined()) == 1; got != tc.quarantined || n.d.isolated[b.ns.ID()] != tc.quarantined {
			t.Errorf("%s: quarantined %v, isolated %v", name, n.quarantined(), n.d.isolated)
		}
	}
	n := customNode(t, "backend")
	n.startCustom(srvA, cnet("backend", "", ""), nil)
	b := n.m.boxes[srvA]
	n.host = append(n.host, netip.MustParseAddr("192.168.50.99"))
	if !n.m.addressesChanged() {
		t.Error("the new address was not noticed")
	}
	n.d.events = nil
	n.m.Tick(t.Context())
	if !strings.Contains(n.d.guards[b.ns.ID()], "ip daddr 192.168.50.99 drop") || !slices.Equal(n.d.events, []string{"fence", "guard", "unfence"}) || len(n.quarantined()) != 0 || n.m.addressesChanged() {
		t.Fatalf("events %v, quarantined %v", n.d.events, n.quarantined())
	}
	// Unreadable host addresses change no guard, and stop the server in the end.
	n.m.HostAddrs = func() ([]netip.Addr, error) { return nil, errors.New("netlink") }
	n.m.Tick(t.Context())
	if !strings.Contains(n.d.guards[b.ns.ID()], "ip daddr 192.168.50.99 drop") || len(n.quarantined()) != 0 {
		t.Fatalf("guard %s, quarantined %v", n.d.guards[b.ns.ID()], n.quarantined())
	}
	for range maxInputFailures {
		n.m.Tick(t.Context())
	}
	if !slices.Equal(n.quarantined(), []string{srvA}) {
		t.Fatalf("quarantined %v", n.quarantined())
	}
}

// The macvlan mode and the operator's networks do not depend on each other: a
// broken parent filter or a pool that goes away stops only macvlan servers.
//
// Task: TASK-0559 AC-02
func TestCustomBesideMacvlan(t *testing.T) {
	for name, act := range map[string]func(*node){
		"parent filter gone": func(n *node) { n.nft.script = ""; n.nft.fail = errors.New("nft") },
		"pool gone":          func(n *node) { n.m.SetPool(t.Context(), nil) },
	} {
		n := newNode(t)
		n.d.networks, n.m.Custom = operatorNetworks(), []string{"backend"}
		n.start(srvA, "192.168.50.130")
		n.startCustom(srvB, cnet("backend", "", ""), nil)
		act(n)
		n.m.Tick(t.Context())
		if b := n.m.boxes[srvB]; b.failed || !n.m.boxes[srvA].failed || slices.Contains(n.quarantined(), srvB) {
			t.Errorf("%s: custom failed %v, macvlan failed %v", name, b.failed, n.m.boxes[srvA].failed)
		}
	}
}

// After a restart of the daemon a running server goes on only behind the guard
// and on the network that the daemon left.
//
// Task: TASK-0559 AC-02
func TestCustomReattach(t *testing.T) {
	lan := cnet("lan", "192.168.60.130", "192.168.60.1")
	bridge := &daemonv1.ServerNetwork{Mode: daemonv1.NetworkMode_NETWORK_MODE_BRIDGE}
	for name, tc := range map[string]struct {
		start, now *daemonv1.ServerNetwork
		act        func(*node, *box)
		custom     []string
		code       Code
	}{
		"unchanged":                    {start: cnet("backend", "", ""), now: cnet("backend", "", "")},
		"unchanged on macvlan":         {start: lan, now: lan},
		"the mode changed on a bridge": {start: cnet("backend", "", ""), now: bridge}, // applies at the next start
		"the address went elsewhere":   {start: lan, now: cnet("lan", "192.168.60.131", "192.168.60.1"), code: ErrGuardFailed},
		"the network went elsewhere":   {start: lan, now: cnet("lan-ip", "192.168.60.130", "192.168.60.1"), code: ErrGuardFailed},
		"the mode changed on macvlan":  {start: lan, now: bridge, code: ErrGuardFailed},
		"no longer listed":             {start: cnet("backend", "", ""), now: cnet("backend", "", ""), custom: []string{"lan"}, code: ErrModeUnavailable},
		"no flag at all":               {start: cnet("backend", "", ""), now: cnet("backend", "", ""), custom: []string{}, code: ErrModeUnavailable},
		"the network was replaced": {start: cnet("backend", "", ""), now: cnet("backend", "", ""), code: ErrGuardFailed,
			act: func(n *node, _ *box) { n.d.networks["backend"].ID = "id-new" }},
		"the sandbox moved to a new network": {start: cnet("backend", "", ""), now: cnet("backend", "", ""), code: ErrGuardFailed,
			act: func(n *node, _ *box) {
				n.d.networks["backend"].ID = "id-new"
				n.d.sandboxes[sandboxName(srvA)].st.NetworkID = "id-new"
			}},
		"the guard was changed": {start: cnet("backend", "", ""), now: cnet("backend", "", ""), code: ErrGuardFailed,
			act: func(n *node, b *box) { n.d.guards[b.ns.ID()] += "\t\tip daddr 10.0.0.1 accept\n" }},
	} {
		n := customNode(t, "backend", "lan")
		sandbox, pid := n.startCustom(srvA, tc.start, nil)
		b := n.m.boxes[srvA]
		if tc.act != nil {
			tc.act(n, b)
		}
		custom := n.m.Custom
		if tc.custom != nil {
			custom = tc.custom
		}
		next := &Manager{Custom: custom, Docker: n.d, NS: n.m.NS, NFT: n.nft, HostAddrs: n.m.HostAddrs, Panel: n.m.Panel, Holder: n.m.Holder, HolderRef: n.m.HolderRef, UID: 988, GID: 988, StateDir: n.m.StateDir, Quarantine: n.m.Quarantine}
		if err := next.Start(t.Context()); err != nil {
			t.Fatal(err)
		}
		err := next.Reattach(t.Context(), srvA, tc.now, sandbox, pid)
		if tc.code == "" && err != nil || tc.code != "" && !errors.Is(err, tc.code) {
			t.Errorf("%s: %v", name, err)
		}
		if err == nil {
			next.Tick(t.Context())
			if len(n.quarantined()) != 0 {
				t.Errorf("%s: quarantined after the reattach", name)
			}
		}
	}
}

// The node reports what a server can join. A network that is refused is left
// out and logged once.
//
// Task: TASK-0559 Negative 2
func TestCustomNetworksReport(t *testing.T) {
	n := customNode(t, "lan-ip", "lan", "backend", "lan", "halvo", "missing")
	var log bytes.Buffer
	n.m.Logger = slog.New(slog.NewTextHandler(&log, nil))
	names := func() (out []string) {
		for _, c := range n.m.CustomNetworks(t.Context()) {
			out = append(out, c.Name)
		}
		return out
	}
	for range 3 {
		if got := names(); !slices.Equal(got, []string{"backend", "lan", "lan-ip"}) {
			t.Fatalf("networks %v", got)
		}
	}
	if got := strings.Count(log.String(), "is not offered"); got != 2 {
		t.Errorf("%d log lines: %s", got, log.String())
	}
	if c := n.m.CustomNetworks(t.Context())[2]; c.Range != c.Subnet || c.Gateway.String() != "192.168.70.1" {
		t.Errorf("ipvlan without an ip_range: %+v", c)
	}
	// While Docker does not answer, the last report stays. It does not wait for
	// a start that has the manager.
	n.d.down = context.DeadlineExceeded
	n.m.mu.Lock()
	defer n.m.mu.Unlock()
	if got := names(); len(got) != 3 {
		t.Errorf("without Docker: %v", got)
	}
}

// The networks of the operator are named after Start. Without a macvlan parent
// Start looks at no sandbox then, so naming them removes those that a killed
// daemon left behind.
// Task: TASK-0559 AC-01
func TestOfferCustomRemovesLeftovers(t *testing.T) {
	n := customNode(t)
	n.d.sandboxes["left"] = &fakeSandbox{st: SandboxState{ID: "left", Name: "left", ServerID: srvA}, waitCh: make(chan struct{})}
	if err := n.m.OfferCustom(t.Context(), nil); err != nil || len(n.d.sandboxes) != 1 {
		t.Fatalf("without a name: %v, %d sandboxes", err, len(n.d.sandboxes))
	}
	if err := n.m.OfferCustom(t.Context(), []string{"backend"}); err != nil || len(n.d.sandboxes) != 0 {
		t.Fatalf("%v, %d sandboxes", err, len(n.d.sandboxes))
	}
	if got := n.m.CustomNetworks(t.Context()); len(got) != 1 || got[0].Name != "backend" {
		t.Fatalf("offered %v", got)
	}
}
