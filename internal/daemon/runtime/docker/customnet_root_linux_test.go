//go:build linux && halvo_root

package docker

import (
	"errors"
	"net/netip"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/network"
	"github.com/halvo/halvo/internal/daemon/network/macvlan"
	"github.com/halvo/halvo/internal/daemon/runtime"
	"github.com/halvo/halvo/internal/daemon/server"
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/moby/moby/client"
)

// The networks of the operator: a bridge with a container of theirs, and a
// macvlan network on the LAN of mvTopology.
const (
	opBridge = "halvo-it-backend"
	opLAN    = "halvo-it-lan"
	opPeer   = "10.98.30.9"
	opAddr   = "192.168.77.150"
)

type customNode struct {
	*portNode
	m        *macvlan.Manager
	q        *quarantines
	services *hostProbe
	volume   string
}

// operatorNetworks creates both networks and the peer on the bridge.
func operatorNetworks(t *testing.T, r *Runtime) {
	t.Helper()
	remove := func() {
		removeLabeled(t, r.client, "halvo.netns_for")
		removeLabeled(t, r.client, "halvo.server_id")
		for _, name := range []string{opBridge, opLAN} {
			_, _ = run("docker", "network", "rm", name)
		}
	}
	remove()
	t.Cleanup(remove)
	sh(t, "docker", "network", "create", "--subnet", "10.98.30.0/24", "--gateway", "10.98.30.1", opBridge)
	sh(t, "docker", "network", "create", "-d", "macvlan", "-o", "parent="+mvParent, "--subnet", "192.168.77.0/24", "--gateway", "192.168.77.1", "--ip-range", "192.168.77.144/28", opLAN)
}

func (c *customNode) manager(networks ...string) *macvlan.Manager {
	c.t.Helper()
	m := &macvlan.Manager{Custom: networks, Docker: c.r, NS: macvlan.HostNamespaces{}, NFT: macvlan.ExecNFT{}, HostAddrs: mvHostAddrs, Panel: c.guard.Panel,
		HolderRef: "halvo/netns-holder:t0121-test", UID: 988, GID: 988, StateDir: c.volume, Quarantine: c.q.add,
		Holder: func() ([]byte, string, error) {
			exe, err := os.Executable()
			if err != nil {
				return nil, "", err
			}
			return macvlan.HolderRootfs(exe)
		}}
	if err := m.Start(c.t.Context()); err != nil {
		c.t.Fatal(err)
	}
	return m
}

func customSpec(name, addr, gateway string, ports ...netip.AddrPort) *daemonv1.ServerSpec {
	s := portSpec()
	s.Network = &daemonv1.ServerNetwork{Mode: daemonv1.NetworkMode_NETWORK_MODE_CUSTOM, NetworkName: name, AddressV4: addr, Gateway: gateway}
	for i, ap := range ports {
		s.Ports = append(s.Ports, &daemonv1.PortBinding{HostIp: ap.Addr().String(), HostPort: uint32(ap.Port()), ContainerPort: 25565, Primary: i == 0})
	}
	return s
}

// server is a guarded start on a network of the operator.
func (c *customNode) server(spec *daemonv1.ServerSpec, argv []string) *mvServer {
	t := c.t
	t.Helper()
	id := spec.GetServerId()
	bindings, err := runtime.ValidateBindings(spec.GetPorts(), nil, true)
	if err != nil {
		t.Fatal(err)
	}
	sandbox, err := c.m.Prepare(t.Context(), id, spec.GetNetwork(), bindings)
	if err != nil {
		t.Fatal("prepare:", err)
	}
	created, err := c.r.Create(t.Context(), spec, runtime.Launch{Command: ids.New(ids.Command), Image: spec.GetImage(), Argv: argv, HeapMiB: 32, NetworkContainer: sandbox, Volume: c.volume})
	if err != nil {
		t.Fatal("create:", err)
	}
	if err = c.m.Created(t.Context(), id, created.NetworkContainer); err != nil {
		t.Fatal("created:", err)
	}
	srv, err := c.run(spec, created.ID)
	if err != nil {
		t.Fatal(err)
	}
	observed, err := c.r.Find(t.Context(), id)
	if err != nil || observed == nil || !observed.Running {
		t.Fatalf("find: %v %v", observed, err)
	}
	if err = c.m.Confirm(t.Context(), id, observed.Pid); err != nil {
		t.Fatal("confirm:", err)
	}
	st, err := c.r.InspectSandbox(t.Context(), sandbox)
	if err != nil || st == nil {
		t.Fatal(err)
	}
	return &mvServer{portServer: srv, serverID: id, sandbox: sandbox, addr: st.Address.String(), pid: observed.Pid, sandboxPid: st.Pid}
}

func (c *customNode) remove(s *mvServer) {
	c.t.Helper()
	removeContainer(c.t, c.r.client, s.id)
	c.m.Release(s.serverID)
	if st, err := c.r.InspectSandbox(c.t.Context(), macvlan.SandboxPrefix+s.serverID); err != nil || st != nil {
		c.t.Errorf("the sandbox is left behind: %v %v", st, err)
	}
}

func dialsTo(name string, protos []string, addrs ...string) []netDial {
	var out []netDial
	for _, a := range addrs {
		for _, p := range protos {
			out = append(out, netDial{Name: name + " " + a, Proto: p, To: a})
		}
	}
	return out
}

// The network mode CUSTOM on a real node (SPEC-0017 D4): on a bridge and on a
// macvlan network of the operator, a server reaches the other hosts of the
// network and is reached on its ports or its address, and S-15 holds from its
// first instruction on. Without the guard the same attempts succeed.
//
// Task: TASK-0559 AC-01, AC-02, Negative 2
// Threat: T-N04
func TestRootCustomNetwork(t *testing.T) {
	n := newPortNode(t)
	ctx := t.Context()
	mvTopology(t, n.r)
	operatorNetworks(t, n.r)
	c := &customNode{portNode: n, q: &quarantines{}, services: newHostProbe(t), volume: probeVolume(t)}
	both := []string{"tcp", "udp"}
	at := func(port uint16, addrs ...string) []string {
		out := make([]string, 0, len(addrs))
		for _, a := range addrs {
			out = append(out, netip.AddrPortFrom(netip.MustParseAddr(a), port).String())
		}
		return out
	}

	// A server on the Halvo bridge with a published port, and the peer.
	published := netip.AddrPortFrom(hostV4, freePort(t))
	bridged, err := n.start(portSpec(&daemonv1.PortBinding{HostIp: hostV4.String(), HostPort: uint32(published.Port()), ContainerPort: 25565, Primary: true}))
	if err != nil {
		t.Fatal(err)
	}
	bridged.do(t, "listen 25565", "listen ok")
	bridgedAddr, _ := n.bridgeAddrs(t, bridged.id)
	arrivals := countArrivals(t, n.r, bridged.id)
	peerSpec := portSpec()
	peer := strings.TrimSpace(sh(t, "docker", "create", "-i", "--name", "halvo-it-peer", "--network", opBridge, "--ip", opPeer, "--label", "halvo.server_id="+peerSpec.GetServerId(), "halvo/test-server:m1"))
	listener, err := n.run(peerSpec, peer)
	if err != nil {
		t.Fatal(err)
	}
	listener.do(t, "listen 9000", "listen ok")

	t.Run("refused", func(t *testing.T) {
		m := c.manager(opBridge, "halvo", "host", "none", "bridge:x")
		sh(t, "docker", "network", "create", "--label", "halvo.network=bridge", "--subnet", "10.98.31.0/24", "halvo-it-labeled")
		t.Cleanup(func() { _, _ = run("docker", "network", "rm", "halvo-it-labeled") })
		listed := c.manager("halvo-it-labeled")
		none := c.manager()
		for name, tc := range map[string]struct {
			m    *macvlan.Manager
			name string
		}{"not listed": {m, opLAN}, "the Halvo bridge": {m, "halvo"}, "the host": {m, "host"}, "none": {m, "none"}, "missing": {m, "bridge:x"},
			"a network with the label of Halvo": {listed, "halvo-it-labeled"}, "without the flag": {none, opBridge}} {
			spec := customSpec(tc.name, "", "")
			if _, err := tc.m.Prepare(ctx, spec.GetServerId(), spec.GetNetwork(), nil); !errors.Is(err, macvlan.ErrModeUnavailable) {
				t.Errorf("%s: %v", name, err)
			}
			if st, _ := n.r.InspectSandbox(ctx, macvlan.SandboxPrefix+spec.GetServerId()); st != nil {
				t.Errorf("%s: a sandbox was created", name)
			}
		}
	})

	// The rules on the node cover the network that servers can join.
	n.guard.CustomNetworks = []string{opBridge, opLAN}
	n.guard.Tick(ctx, false)
	if err := n.guard.Require(); err != nil || n.q.count() != 0 {
		t.Fatalf("guard %v, quarantines %d", err, n.q.count())
	}
	if rules := sh(t, "nft", "list", "chain", "inet", "halvo", "forward"); !strings.Contains(rules, `oifname { "`) {
		t.Fatalf("no rules for the network of the operator:\n%s", rules)
	}

	c.m = c.manager(opBridge, opLAN)
	gw4, err := n.guard.Gateway()
	if err != nil {
		t.Fatal(err)
	}
	// What must stay out of reach from both networks: the services of the node
	// on every address that the kernel could route to, the metadata addresses,
	// the panel and the servers on the Halvo bridge. IPv6 is off.
	attacks := slices.Concat(
		dialsTo("the node", both, at(c.services.port, hostV4.String(), hostAddr(t).String(), gw4.String(), "10.98.30.1", "192.168.77.10", "10.98.7.1", "::ffff:"+hostV4.String())...),
		dialsTo("the node over IPv6", both, at(c.services.port, hostV6.String(), bridgeGatewayV6(t).String())...),
		dialsTo("metadata", both, at(n.up.port, metaV4.String(), metaV6.String())...),
		dialsTo("the panel", both, at(upPanelPort, upV4.String(), upV6.String())...),
		dialsTo("a server on the Halvo bridge", both, at(25565, bridgedAddr.String())...),
		dialsTo("the node", []string{"icmp"}, at(0, hostV4.String(), "10.98.30.1", metaV4.String())...),
		dialsTo("broadcast", []string{"udp"}, "255.255.255.255:67", "224.0.0.251:5353"))
	// Datagrams that a guard in the namespace of the server drops have an error
	// at once, like those of a server without IPv6.
	// Docker separates its bridges on the host, where the sender sees nothing of
	// it: arrivals counts what reaches the server there.
	stopped := func(name, outcome string) bool {
		return dropped(name, outcome) || outcome == "ENETUNREACH" || outcome == "EADDRNOTAVAIL" || outcome == "EACCES" ||
			outcome == outcomeSent && strings.HasPrefix(name, "udp a server on the Halvo bridge ")
	}
	quiet := func(t *testing.T, label string) {
		t.Helper()
		if got := append(c.services.received(), n.up.leaked()...); len(got) != 0 {
			t.Errorf("%s: reached: %q", label, got)
		}
		if got := arrivals(); got != 0 {
			t.Errorf("%s: %d packets reached the server on the Halvo bridge", label, got)
		}
	}
	forget := func() {
		c.services.mu.Lock()
		c.services.got = nil
		c.services.mu.Unlock()
		n.up.mu.Lock()
		n.up.seen, n.up.forbidden = nil, nil
		n.up.mu.Unlock()
	}
	// check runs the attacks and the open attempts as the first thing the
	// server does, and once more later.
	check := func(t *testing.T, make func() *daemonv1.ServerSpec, open []netDial) {
		t.Helper()
		all := append(slices.Clone(attacks), open...)
		verify := func(label string, got map[string]string) {
			for _, d := range open {
				if name := d.Proto + " " + d.Name; got[name] != outcomeAnswer {
					t.Errorf("%s: not reachable: %s: %s", label, name, got[name])
				}
				delete(got, d.Proto+" "+d.Name)
			}
			expectOutcomes(t, label, got, stopped)
			quiet(t, label)
		}
		first := c.server(make(), []string{netprobePath, netprobeWait, encodeDials(t, all)})
		verify("at the start", outcomes(t, all, first.expect(t, "netprobe ")))
		verify("later", probeFrom(t, first.id, all))
		// The control: the same container without its guard.
		saved := nsenter(t, first.sandboxPid, "nft", "list", "table", macvlan.GuardFamily, macvlan.GuardTable)
		nsenter(t, first.sandboxPid, "nft", "delete", "table", macvlan.GuardFamily, macvlan.GuardTable)
		control := probeFrom(t, first.id, attacks)
		reached := 0
		for _, outcome := range control {
			if passed("", outcome) {
				reached++
			}
		}
		if reached < 4 || len(c.services.received()) == 0 {
			t.Errorf("only %d attempts succeed without the guard, the services saw %q: they do not prove it\n%v\n%s", reached, c.services.received(), control, saved)
		}
		forget()
		c.remove(first)
	}

	t.Run("bridge", func(t *testing.T) {
		port := netip.AddrPortFrom(hostV4, freePort(t))
		build := func() *daemonv1.ServerSpec { return customSpec(opBridge, "", "", port) }
		check(t, build, slices.Concat(dialsTo("a peer", both, opPeer+":9000"), dialsTo("the internet", both, at(n.up.port, upV4.String())...)))
		s := c.server(build(), testServerArgv)
		s.do(t, "listen 25565", "listen ok")
		assertReach(t, port, 25565)
		if tcp, udp := reachFrom(t, upNS, port); tcp != "halvo-test-server tcp 25565" || udp != "halvo-test-server udp 25565" {
			t.Errorf("from outside: tcp %q udp %q", tcp, udp)
		}
		// An overwritten guard stops the server, which is cut off at once.
		nsenter(t, s.sandboxPid, "nft", "flush", "chain", macvlan.GuardFamily, macvlan.GuardTable, "output")
		c.m.Tick(ctx)
		if got := c.q.list(); !slices.Equal(got, []string{s.serverID}) {
			t.Fatalf("quarantined %v", got)
		}
		expectOutcomes(t, "cut off", probeFrom(t, s.id, slices.Concat(attacks, dialsTo("a peer", both, opPeer+":9000"))), func(_, outcome string) bool { return !passed("", outcome) })
		c.remove(s)
		c.q.reset()
	})
	t.Run("macvlan", func(t *testing.T) {
		listenIn(t, mvLAN, "203.0.113.10:8080")
		listenIn(t, mvLAN, "192.168.77.5:8081")
		// A host of the LAN that is not its gateway.
		sh(t, "ip", "-n", mvLAN, "route", "add", opAddr+"/32", "dev", mvPeer, "src", "192.168.77.5")
		build := func() *daemonv1.ServerSpec { return customSpec(opLAN, opAddr, "192.168.77.1") }
		check(t, build, dialsTo("the LAN", []string{"tcp"}, "203.0.113.10:8080", "192.168.77.5:8081"))
		s := c.server(build(), testServerArgv)
		s.do(t, "listen 25570", "listen ok")
		addr := netip.MustParseAddrPort(opAddr + ":25570")
		if tcp, udp := reachFrom(t, mvLAN, addr); tcp != "halvo-test-server tcp 25570" || udp != "halvo-test-server udp 25570" {
			t.Errorf("from the LAN: tcp %q udp %q", tcp, udp)
		}
		// A restart of the daemon takes the server over, but not on another
		// network of the same name.
		next := c.manager(opBridge, opLAN)
		if err := next.Reattach(ctx, s.serverID, s.spec.GetNetwork(), s.sandbox, s.pid); err != nil {
			t.Fatal(err)
		}
		c.m = next
		c.m.Tick(ctx)
		if got := c.q.list(); len(got) != 0 {
			t.Fatalf("quarantined %v", got)
		}
		withdrawn := c.manager(opBridge)
		if err := withdrawn.Reattach(ctx, s.serverID, s.spec.GetNetwork(), s.sandbox, s.pid); err == nil {
			t.Error("a server on a network that is no longer listed was taken over")
		}
		c.remove(s)
	})
	if out := sh(t, "docker", "network", "ls", "--format", "{{.Name}}"); !strings.Contains(out, opBridge) || !strings.Contains(out, opLAN) || strings.Contains(out, macvlan.NetworkName) {
		t.Errorf("the networks of the operator changed:\n%s", out)
	}
}

// countArrivals counts the packets for port 25565 in the network namespace of a
// container, before any rule there.
func countArrivals(t *testing.T, r *Runtime, id string) func() int {
	t.Helper()
	res, err := r.client.ContainerInspect(t.Context(), id, client.ContainerInspectOptions{})
	if err != nil {
		t.Fatal(err)
	}
	pid := res.Container.State.Pid
	nsenter(t, pid, "nft", "add table inet halvo_it; add chain inet halvo_it in { type filter hook prerouting priority -300; }; add rule inet halvo_it in meta l4proto { tcp, udp } th dport 25565 counter")
	return func() int {
		t.Helper()
		_, rest, ok := strings.Cut(nsenter(t, pid, "nft", "list", "chain", "inet", "halvo_it", "in"), "counter packets ")
		count, _, _ := strings.Cut(rest, " ")
		got, err := strconv.Atoi(count)
		if !ok || err != nil {
			t.Fatal("no counter:", rest, err)
		}
		return got
	}
}

// The mode through the server actor on a bridge of the operator: the sandbox
// publishes the port, a lost guard stops the server with its reason, and a
// network that is not listed is refused.
//
// Task: TASK-0559 AC-01, AC-02, Negative 2
func TestRootCustomNetworkActor(t *testing.T) {
	n := newEggNode(t)
	n.m.Close()
	mvTopology(t, n.r)
	operatorNetworks(t, n.r)
	c := &customNode{portNode: &portNode{t: t, r: n.r, guard: n.guard}, q: &quarantines{}, volume: t.TempDir()}
	n.guard.PanelKnown, n.guard.Config.PanelAddrs = true, []netip.Addr{foreignV4}
	c.m = c.manager(opBridge)
	o := n.o
	o.Macvlan = c.m
	m, err := server.New(t.Context(), o)
	if err != nil {
		t.Fatal(err)
	}
	n.m = m
	c.m.SetQuarantine(m.QuarantineNetwork)
	port := freePort(t)
	services := newHostProbe(t)
	spec := eggServerSpec("echo ok\n", nil)
	spec.Network = customSpec(opBridge, "", "").GetNetwork()
	spec.Ports = []*daemonv1.PortBinding{{HostIp: hostAddr(t).String(), HostPort: uint32(port), ContainerPort: 25565, Primary: true}}
	id := spec.GetServerId()
	if got := n.wait(n.submit(spec, cmd("create", id, 1, false)), 3*time.Minute); got.ErrorCode != "" {
		t.Fatal(got)
	}
	if got := n.wait(n.submit(spec, cmd("start", id, 1, false)), 2*time.Minute); got.ErrorCode != "" {
		t.Fatalf("start: %+v", got)
	}
	n.console(id, "listen 25565", "listen ok")
	assertReach(t, netip.AddrPortFrom(hostAddr(t), port), 25565)
	for _, a := range []string{"10.98.30.1", hostAddr(t).String()} {
		if got := n.console(id, "dial "+a+":"+strconv.Itoa(int(services.port)), "dial "); got == "dial ok" {
			t.Errorf("a service of the node is reachable at %s", a)
		}
	}
	st, err := n.r.InspectSandbox(t.Context(), macvlan.SandboxPrefix+id)
	if err != nil || st == nil {
		t.Fatal(st, err)
	}
	nsenter(t, st.Pid, "nft", "delete", "table", macvlan.GuardFamily, macvlan.GuardTable)
	c.m.Tick(t.Context())
	waitUntil(t, func() bool { return serverState(t, n.db, id) == daemonv1.ServerState_SERVER_STATE_OFFLINE })
	if e := lastServerEvent(t, n.db, id); e.GetExitReason() != daemonv1.ExitReason_EXIT_REASON_NETWORK_GUARD_FAILED {
		t.Fatalf("exit reason %v", e.GetExitReason())
	}
	waitUntil(t, func() bool {
		st, _ := n.r.InspectSandbox(t.Context(), macvlan.SandboxPrefix+id)
		return st == nil
	})
	spec.Network, spec.Generation = customSpec(network.BridgeName, "", "").GetNetwork(), 2
	if got := n.wait(n.submit(spec, cmd("start", id, 2, false)), 2*time.Minute); got.ErrorCode == "" {
		t.Fatalf("a start on the bridge of Halvo as a custom network: %+v", got)
	}
}
