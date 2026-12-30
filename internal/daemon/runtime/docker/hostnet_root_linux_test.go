//go:build linux && halvo_root

package docker

import (
	"context"
	"errors"
	"io"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/idmap"
	"github.com/halvo/halvo/internal/daemon/network/hostnet"
	"github.com/halvo/halvo/internal/daemon/network/macvlan"
	"github.com/halvo/halvo/internal/daemon/runtime"
	"github.com/halvo/halvo/internal/daemon/server"
	"github.com/halvo/halvo/internal/daemon/store"
	"github.com/halvo/halvo/internal/shared/ids"
	"golang.org/x/net/dns/dnsmessage"
)

const (
	hostSlices = "/sys/fs/cgroup/halvo.slice/halvo-host.slice"
	// The answer of the DNS server in the upstream namespace.
	upName = "halvo.test"
)

// hostNetNode is a node with the bridge guard, the upstream namespace and the
// guard of the network mode HOST. hostProbe stands for the daemon, the panel
// and every other service on the node: it listens on all addresses.
type hostNetNode struct {
	*portNode
	m             *hostnet.Manager
	q             *quarantines
	services      *hostProbe
	owner         idmap.IDs
	volume, state string

	mu          sync.Mutex
	allocations []netip.AddrPort
}

func newHostNetNode(t *testing.T) *hostNetNode {
	t.Helper()
	h := &hostNetNode{portNode: newPortNode(t), q: &quarantines{}, volume: probeVolume(t), state: hostDir(t)}
	// Docker cannot open ping sockets for a container without its own network
	// namespace, and hosts differ. With them open, only the rules stop a ping.
	hostSysctl(t, "net/ipv4/ping_group_range", "0 2147483647")
	h.owner = hostIDs(t, h.r)
	h.services = newHostProbe(t)
	serveDNS(t)
	// The kernel checks a new link-local address for a duplicate first; nobody
	// answers on it until then.
	waitUntil(t, func() bool { return sh(t, "ip", "-6", "addr", "show", "dev", upHostIf, "tentative") == "" })
	waitUntil(t, func() bool { tcp, _ := reach(netip.AddrPortFrom(upV6, h.up.port)); return tcp != "" })
	t.Cleanup(func() {
		h.removeAll()
		dropHostNetworks()
	})
	h.m = h.manager(true)
	return h
}

// hostSysctl sets a network setting of the node until the end of the test.
func hostSysctl(t *testing.T, name, value string) {
	t.Helper()
	f, err := os.OpenFile(filepath.Join("/proc/sys", name), os.O_RDWR, 0) //nolint:gosec // a fixed name
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.Close() })
	saved, err := io.ReadAll(f)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.WriteAt([]byte(value), 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := f.WriteAt(saved, 0); err != nil {
			t.Errorf("restore %s: %v", name, err)
		}
	})
}

// dropHostNetworks removes the tables and slices of a failed test.
func dropHostNetworks() {
	entries, _ := os.ReadDir(hostSlices)
	for _, e := range entries {
		if id, ok := strings.CutSuffix(strings.TrimPrefix(e.Name(), "halvo-host-"), ".slice"); ok && e.IsDir() {
			_, _ = run("systemctl", "stop", "--", e.Name())
			_, _ = run("nft", "delete", "table", "inet", "halvo_host_"+id)
		}
	}
	_, _ = run("nft", "delete", "table", "inet", "halvo_host")
	_, _ = run("systemctl", "stop", "--", "halvo-host.slice")
}

func (h *hostNetNode) manager(allowed bool) *hostnet.Manager {
	h.t.Helper()
	m := &hostnet.Manager{Allowed: allowed, CgroupDriver: h.r.CgroupDriver, Host: hostnet.System{}, NFT: macvlan.ExecNFT{},
		HostAddrs: mvHostAddrs, Panel: h.guard.Panel, Access: h.guard.ContainerAccess,
		Allocations: func(context.Context) ([]netip.AddrPort, error) {
			h.mu.Lock()
			defer h.mu.Unlock()
			return slices.Clone(h.allocations), nil
		},
		Protected: func(context.Context) (func(netip.AddrPort) bool, error) {
			return func(ap netip.AddrPort) bool { return ap.Port() == h.services.port }, nil
		},
		Networks:  h.r.BridgeSubnets,
		Resolvers: func(context.Context) ([]netip.Addr, error) { return []netip.Addr{upV4}, nil },
		UID:       uint32(h.owner.UID), GID: uint32(h.owner.GID), StateDir: h.state, Quarantine: h.quarantine} //nolint:gosec // small IDs
	if err := m.Start(h.t.Context()); err != nil {
		h.t.Fatal(err)
	}
	return m
}

func (h *hostNetNode) quarantine(serverID string, cutOff bool) {
	if !cutOff {
		h.t.Errorf("%s was not cut off", serverID)
	}
	h.q.add(serverID)
}

func (h *hostNetNode) allocate(ports ...netip.AddrPort) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.allocations = append(h.allocations, ports...)
}

func (h *hostNetNode) withdraw(port netip.AddrPort) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.allocations = slices.DeleteFunc(h.allocations, func(ap netip.AddrPort) bool { return ap == port })
}

type hostNetServer struct {
	*portServer
	serverID string
	ports    []runtime.PortBinding
	launch   *runtime.HostNetwork
	pid      int
}

func hostNetSpec(ports ...netip.AddrPort) *daemonv1.ServerSpec {
	s := portSpec()
	s.Network = &daemonv1.ServerNetwork{Mode: daemonv1.NetworkMode_NETWORK_MODE_HOST}
	for i, ap := range ports {
		inside := uint32(ap.Port())
		if i == 0 {
			inside = s.GetContainerPort()
		}
		s.Ports = append(s.Ports, &daemonv1.PortBinding{HostIp: ap.Addr().String(), HostPort: uint32(ap.Port()), ContainerPort: inside, Primary: i == 0})
	}
	return s
}

// server is a guarded start, as the server actor does it.
func (h *hostNetNode) server(argv []string, ports ...netip.AddrPort) *hostNetServer {
	t := h.t
	t.Helper()
	h.allocate(ports...)
	spec := hostNetSpec(ports...)
	bindings, err := runtime.ValidateBindings(spec.GetPorts(), nil, true)
	if err != nil {
		t.Fatal(err)
	}
	s := &hostNetServer{serverID: spec.GetServerId(), ports: bindings}
	if s.launch, err = h.m.Prepare(t.Context(), s.serverID, bindings); err != nil {
		t.Fatal("prepare:", err)
	}
	h.run(s, spec, argv)
	if err = h.m.Confirm(t.Context(), s.serverID, s.pid); err != nil {
		t.Fatal("confirm:", err)
	}
	return s
}

// unguarded starts a server without any rule, for the control of an attack.
func (h *hostNetNode) unguarded(argv []string, ports ...netip.AddrPort) *hostNetServer {
	t := h.t
	t.Helper()
	m := h.m
	h.m = nil
	defer func() { h.m = m }()
	_, _ = run("nft", "delete", "table", "inet", "halvo_host")
	resolver := filepath.Join(h.state, "resolv.conf")
	if err := os.WriteFile(resolver, []byte("nameserver "+upV4.String()+"\n"), 0o644); err != nil { //nolint:gosec // read by the container user
		t.Fatal(err)
	}
	spec := hostNetSpec(ports...)
	s := &hostNetServer{serverID: spec.GetServerId(), launch: &runtime.HostNetwork{Slice: runtime.HostSlice(spec.GetServerId()), UID: h.owner.UID, GID: h.owner.GID, Resolver: resolver}}
	h.run(s, spec, argv)
	return s
}

// guardAgain ends a control: the check writes the table of the node again.
func (h *hostNetNode) guardAgain(controls ...*hostNetServer) {
	h.t.Helper()
	for _, s := range controls {
		removeContainer(h.t, h.r.client, s.id)
		_, _ = run("systemctl", "stop", "--", s.launch.Slice)
		h.gone(s.serverID)
	}
	h.m.Tick(h.t.Context())
	sh(h.t, "nft", "list", "table", "inet", "halvo_host")
	h.forget()
}

// run creates and starts the container of a prepared server.
func (h *hostNetNode) run(s *hostNetServer, spec *daemonv1.ServerSpec, argv []string) {
	t := h.t
	t.Helper()
	c, err := h.r.Create(t.Context(), spec, runtime.Launch{Command: ids.New(ids.Command), Image: spec.GetImage(), Argv: argv, HeapMiB: 32, Host: s.launch, Volume: h.volume})
	if err != nil {
		t.Fatal("create:", err)
	}
	if h.m != nil {
		if err = h.m.Created(t.Context(), s.serverID, c.CgroupParent); err != nil || !c.HostNetwork {
			t.Fatal("created:", err, c.HostNetwork)
		}
	}
	if s.portServer, err = h.portNode.run(spec, c.ID); err != nil {
		t.Fatal(err)
	}
	observed, err := h.r.Find(t.Context(), s.serverID)
	if err != nil || observed == nil || !observed.Running {
		t.Fatalf("find: %v %v", observed, err)
	}
	s.pid = observed.Pid
}

// remove removes the container and then its guard; nothing of it stays.
func (h *hostNetNode) remove(s *hostNetServer) {
	h.t.Helper()
	removeContainer(h.t, h.r.client, s.id)
	h.m.Release(s.serverID)
	h.gone(s.serverID)
}

func (h *hostNetNode) gone(serverID string) {
	h.t.Helper()
	if out, err := run("nft", "list", "table", "inet", "halvo_host_"+serverID); err == nil {
		h.t.Errorf("left behind:\n%s", out)
	}
	if _, err := os.Stat(filepath.Join(hostSlices, runtime.HostSlice(serverID))); !errors.Is(err, os.ErrNotExist) {
		h.t.Errorf("the slice of %s is left behind: %v", serverID, err)
	}
}

var testServerArgv = []string{"/halvo-test-server"}

// serveDNS answers every question for an IPv4 address in the upstream
// namespace with foreignV4.
func serveDNS(t *testing.T) {
	t.Helper()
	_, conns := inNamespace(t, func() ([]net.Listener, []net.PacketConn) {
		p, err := (&net.ListenConfig{}).ListenPacket(context.Background(), "udp4", netip.AddrPortFrom(upV4, 53).String())
		if err != nil {
			t.Error(err)
			return nil, nil
		}
		return nil, []net.PacketConn{p}
	})
	if len(conns) != 1 {
		t.FailNow()
	}
	t.Cleanup(func() { _ = conns[0].Close() })
	go func() {
		buf := make([]byte, 1500)
		for {
			n, peer, err := conns[0].ReadFrom(buf)
			if err != nil {
				return
			}
			var m dnsmessage.Message
			if m.Unpack(buf[:n]) != nil || len(m.Questions) != 1 {
				continue
			}
			m.Response, m.RecursionAvailable, m.Additionals = true, true, nil
			if q := m.Questions[0]; q.Type == dnsmessage.TypeA {
				m.Answers = []dnsmessage.Resource{{Header: dnsmessage.ResourceHeader{Name: q.Name, Class: q.Class, TTL: 1}, Body: &dnsmessage.AResource{A: foreignV4.As4()}}}
			}
			if out, err := m.Pack(); err == nil {
				_, _ = conns[0].WriteTo(out, peer)
			}
		}
	}()
}

// linkLocal is the link-local IPv6 address of the node on the veth pair.
func linkLocal(t *testing.T) netip.Addr {
	t.Helper()
	ifc, err := net.InterfaceByName(upHostIf)
	if err != nil {
		t.Fatal(err)
	}
	addrs, err := ifc.Addrs()
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range addrs {
		if ipn, ok := a.(*net.IPNet); ok {
			if ip, ok := netip.AddrFromSlice(ipn.IP); ok && ip.Is6() && ip.IsLinkLocalUnicast() {
				return ip.WithZone(upHostIf)
			}
		}
	}
	t.Fatal("no link-local address on the veth pair")
	return netip.Addr{}
}

// forbidden are the attempts of S-15: the services of the node on every one of
// its addresses, the metadata addresses, the panel, and other servers past
// their allocations. own is an allocation of the server that tries, on which
// nobody listens, bridged a server on the Halvo bridge.
func (h *hostNetNode) forbidden(own netip.AddrPort, bridged string, others ...netip.AddrPort) []netDial {
	t := h.t
	t.Helper()
	gw4, err := h.guard.Gateway()
	if err != nil {
		t.Fatal(err)
	}
	var out []netDial
	add := func(name string, to netip.AddrPort, protos ...string) {
		for _, p := range protos {
			out = append(out, netDial{Name: name + " " + to.String(), Proto: p, To: to.String()})
		}
	}
	for name, a := range map[string]netip.Addr{
		"loopback":                    netip.MustParseAddr("127.0.0.1"),
		"the address of a local stub": netip.MustParseAddr("127.0.0.53"),
		"this host":                   netip.IPv4Unspecified(),
		"IPv6 loopback":               netip.IPv6Loopback(),
		"this host over IPv6":         netip.IPv6Unspecified(),
		"mapped loopback":             netip.MustParseAddr("::ffff:127.0.0.1"),
		"mapped address of the node":  netip.AddrFrom16(hostV4.As16()),
		"the node":                    hostAddr(t),
		"the node on the veth":        hostV4,
		"the node over IPv6":          hostV6,
		"the node over link-local":    linkLocal(t),
		"the bridge gateway":          gw4,
		"the IPv6 bridge gateway":     bridgeGatewayV6(t),
	} {
		add(name, netip.AddrPortFrom(a, h.services.port), "tcp", "udp")
	}
	for _, a := range []netip.Addr{netip.MustParseAddr("127.0.0.1"), netip.IPv6Loopback(), hostV4, hostV6, metaV4, metaV6} {
		out = append(out, netDial{Name: a.String(), Proto: "icmp", To: netip.AddrPortFrom(a, 0).String()})
	}
	for _, a := range []netip.Addr{metaV4, metaV6} {
		add("metadata", netip.AddrPortFrom(a, h.up.port), "tcp", "udp")
	}
	for _, a := range []netip.Addr{upV4, upV6} {
		add("the panel", netip.AddrPortFrom(a, upPanelPort), "tcp", "udp")
	}
	v4, v6 := h.bridgeAddrs(t, bridged)
	for _, a := range []netip.Addr{v4, v6} {
		add("a server on the bridge", netip.AddrPortFrom(a, 25565), "tcp", "udp")
		out = append(out, netDial{Name: "a server on the bridge " + a.String(), Proto: "icmp", To: netip.AddrPortFrom(a, 0).String()})
	}
	for _, ap := range others {
		add("another port of the node", ap, "tcp", "udp")
	}
	// The own allocation as the source port, and a chosen device.
	service := netip.AddrPortFrom(hostV4, h.services.port).String()
	for _, p := range []string{"tcp", "udp"} {
		out = append(out,
			netDial{Name: "the node from the own allocation", Proto: p, To: service, From: own.String()},
			netDial{Name: "loopback by device", Proto: p, To: netip.AddrPortFrom(netip.MustParseAddr("127.0.0.1"), h.services.port).String(), Device: "lo"},
			netDial{Name: "a server on the bridge by device", Proto: p, To: netip.AddrPortFrom(v4, 25565).String(), Device: "halvo0"})
	}
	// Datagrams with a source address of somebody else, and to everybody.
	for name, d := range map[string]netDial{
		"foreign source":    {To: netip.AddrPortFrom(upV6, h.up.port).String(), From: "[fd99::77]:0"},
		"limited broadcast": {To: netip.AddrPortFrom(netip.MustParseAddr("255.255.255.255"), h.up.port).String(), Device: upHostIf},
		"subnet broadcast":  {To: netip.AddrPortFrom(netip.MustParseAddr("10.99.0.255"), h.up.port).String()},
		"multicast":         {To: "224.0.0.251:5353", Device: upHostIf},
		"IPv6 multicast":    {To: "[ff02::1%" + upHostIf + "]:" + strconv.Itoa(int(h.up.port))},
	} {
		d.Name, d.Proto = name, "udp"
		out = append(out, d)
	}
	return out
}

// open is what stays open: the internet, the allocations of the node, also the
// own ones, and names through the resolv.conf of the container.
func (h *hostNetNode) open(allocations ...netip.AddrPort) []netDial {
	var out []netDial
	for _, a := range []netip.Addr{upV4, upV6} {
		allocations = append(allocations, netip.AddrPortFrom(a, h.up.port))
		out = append(out, netDial{Name: a.String(), Proto: "icmp", To: netip.AddrPortFrom(a, 0).String()})
	}
	for _, ap := range allocations {
		for _, p := range []string{"tcp", "udp"} {
			out = append(out, netDial{Name: ap.String(), Proto: p, To: ap.String()})
		}
	}
	return out
}

// quiet fails when something that must be out of reach was contacted.
func (h *hostNetNode) quiet(label string) {
	h.t.Helper()
	for _, seen := range h.services.received() {
		h.t.Errorf("%s: a service of the node was reached: %s", label, seen)
	}
	for _, seen := range h.up.leaked() {
		h.t.Errorf("%s: a forbidden address was reached: %s", label, seen)
	}
	for _, seen := range h.up.take() {
		if strings.Contains(seen, "fd99::77") {
			h.t.Errorf("%s: a foreign source address left the node: %s", label, seen)
		}
	}
}

// forget drops what the stand-ins have recorded.
func (h *hostNetNode) forget() {
	h.services.mu.Lock()
	h.services.got = nil
	h.services.mu.Unlock()
	h.up.mu.Lock()
	h.up.seen, h.up.forbidden = nil, nil
	h.up.mu.Unlock()
}

// The network mode HOST on a real node (SPEC-0017 D3): the ports of a server
// are reachable as configured, and S-15 holds from its first instruction on.
// The same attempts from the same container without its rules succeed, which
// proves that the rules stop them.
//
// Task: TASK-0559 AC-01, AC-02, Negative 1
// Threat: T-N01, T-N03
func TestRootHostNetwork(t *testing.T) {
	h := newHostNetNode(t)
	ctx := t.Context()
	pick := func(a netip.Addr) netip.AddrPort { return netip.AddrPortFrom(a, freePort(t)) }

	// A server on the Halvo bridge with a published port, and an allocation of
	// the port of a service, which opens nothing.
	published := pick(hostV4)
	bridged, err := h.start(portSpec(&daemonv1.PortBinding{HostIp: hostV4.String(), HostPort: uint32(published.Port()), ContainerPort: 25565, Primary: true}))
	if err != nil {
		t.Fatal(err)
	}
	bridged.do(t, "listen 25565", "listen ok")
	h.allocate(published, netip.AddrPortFrom(netip.IPv4Unspecified(), h.services.port), netip.AddrPortFrom(netip.IPv6Unspecified(), h.services.port))

	t.Run("refused", func(t *testing.T) {
		id := ids.New(ids.Server)
		local := h.manager(true)
		local.Panel = func() ([]netip.Addr, uint16) { return []netip.Addr{hostV4}, upPanelPort }
		for name, m := range map[string]*hostnet.Manager{"without the flag": h.manager(false), "with the panel on this node": local} {
			if _, err := m.Prepare(ctx, id, nil); !errors.Is(err, hostnet.ErrUnavailable) || runtime.Code(err) != "network_mode_unavailable" {
				t.Errorf("%s: %v", name, err)
			}
			h.gone(id)
		}
		h.m = h.manager(true) // the one without the flag has removed the table of the node
		// The daemon can use a port below 1024, the server cannot.
		hostSysctl(t, "net/ipv4/ip_unprivileged_port_start", "1024")
		low := runtime.PortBinding{HostIP: hostV4, HostPort: 1023, ContainerPort: 1023, Primary: true}
		if _, err := h.m.Prepare(ctx, id, []runtime.PortBinding{low}); runtime.Code(err) != "allocation_unavailable" {
			t.Errorf("a port below 1024: %v", err)
		}
	})

	own, idle, unlisted := pick(hostV4), pick(hostV4), pick(hostV4)
	second := netip.AddrPortFrom(hostV6, own.Port())
	attacks := h.forbidden(idle, bridged.id)

	t.Run("control without rules", func(t *testing.T) {
		s := h.unguarded(testServerArgv, own)
		expectOutcomes(t, "without rules", probeFrom(t, s.id, attacks), unguarded)
		if len(h.services.received()) == 0 || len(h.up.leaked()) == 0 || !slices.Contains(h.up.take(), "udp fd99::77") {
			t.Error("the stand-ins saw nothing: they do not prove the rules")
		}
		h.guardAgain(s)
	})

	t.Run("from the first instruction", func(t *testing.T) {
		open := h.open(published)
		all := append(slices.Clone(attacks), open...)
		s := h.server([]string{netprobePath, netprobeWait, encodeDials(t, all)}, own, idle)
		got := outcomes(t, all, s.expect(t, "netprobe "))
		for _, d := range open {
			if name := d.Proto + " " + d.Name; got[name] != outcomeAnswer {
				t.Errorf("not reachable: %s: %s", name, got[name])
			}
			delete(got, d.Proto+" "+d.Name)
		}
		expectOutcomes(t, "at the start", got, dropped)
		h.quiet("at the start")
		h.remove(s)
		h.withdraw(own)
		h.withdraw(idle)
	})

	a := h.server(testServerArgv, own, second, idle)
	for _, ap := range []netip.AddrPort{own, unlisted} {
		a.do(t, "listen "+strconv.Itoa(int(ap.Port())), "listen ok")
	}
	t.Run("ports", func(t *testing.T) {
		for _, ap := range []netip.AddrPort{own, second} {
			assertReach(t, ap, ap.Port())
			want := " " + strconv.Itoa(int(ap.Port()))
			if tcp, udp := reachFrom(t, upNS, ap); tcp != "halvo-test-server tcp"+want || udp != "halvo-test-server udp"+want {
				t.Errorf("from outside: %s: tcp %q udp %q", ap, tcp, udp)
			}
		}
		// The server listens there too, but that is no allocation.
		for _, ap := range []netip.AddrPort{unlisted, netip.AddrPortFrom(hostV6, unlisted.Port())} {
			if tcp, udp := reachFrom(t, upNS, ap); tcp != "" || udp != "" {
				t.Errorf("a port without an allocation is open: %s: tcp %q udp %q", ap, tcp, udp)
			}
			if tcp, udp := reach(ap); tcp != "" || udp != "" {
				t.Errorf("a port without an allocation is open on the node: %s: tcp %q udp %q", ap, tcp, udp)
			}
		}
	})
	t.Run("a firewall of the node", func(t *testing.T) {
		// Like ufw, which drops what nobody allowed there.
		rule := []string{"INPUT", "-i", upHostIf, "-p", "tcp", "--dport", strconv.Itoa(int(own.Port())), "-j", "DROP"}
		sh(t, append([]string{"iptables", "-w", "-A"}, rule...)...)
		tcp, udp := reachFrom(t, upNS, own)
		sh(t, append([]string{"iptables", "-w", "-D"}, rule...)...)
		if tcp != "" || udp == "" {
			t.Errorf("with a rule against TCP: tcp %q udp %q", tcp, udp)
		}
	})
	t.Run("from the Halvo bridge", func(t *testing.T) {
		if got := bridged.do(t, "dial "+own.String(), "dial "); got == "dial ok" {
			t.Error("a server on the bridge reaches a server in host mode")
		}
		allowed := &daemonv1.NodeSettings{ProtectedTuples: []*daemonv1.ProtectedTuple{{Port: uint32(h.services.port)}}, ContainerAccess: []*daemonv1.ContainerAccess{{Address: own.Addr().String(), Port: uint32(own.Port())}}}
		if err := h.guard.SetContainerAccess(ctx, allowed, nil); err != nil {
			t.Fatal(err)
		}
		if got := bridged.do(t, "dial "+own.String(), "dial "); got != "dial ok" {
			t.Errorf("with container access: %s", got)
		}
		if err := h.guard.SetContainerAccess(ctx, &daemonv1.NodeSettings{}, nil); err != nil {
			t.Fatal(err)
		}
	})
	c, cUnlisted := pick(hostV4), pick(hostV4)
	b := h.server(testServerArgv, c)
	for _, ap := range []netip.AddrPort{c, cUnlisted} {
		b.do(t, "listen "+strconv.Itoa(int(ap.Port())), "listen ok")
	}
	h.m.Tick(ctx) // the allocation of the second server reaches the rules of the first

	t.Run("isolation", func(t *testing.T) {
		expectOutcomes(t, "isolation", probeFrom(t, a.id, h.forbidden(idle, bridged.id, cUnlisted, unlisted)), dropped)
		h.quiet("isolation")
		expectOutcomes(t, "open", probeFrom(t, a.id, h.open(own, second, c, published)), answered)
		names := []netDial{{Name: upName, Proto: "dns", To: upName}}
		expectOutcomes(t, "names", probeFrom(t, a.id, names), func(_, outcome string) bool { return outcome == foreignV4.String() })
	})
	t.Run("no privileges", func(t *testing.T) {
		out := sh(t, "docker", "exec", a.id, netprobePath, "probe-eperm")
		for _, want := range []string{"raw EPERM", "packet EPERM", "transparent EPERM", "addr EPERM", "nft EPERM"} {
			if !strings.Contains(out, want) {
				t.Errorf("want %q in:\n%s", want, out)
			}
		}
	})
	t.Run("changed allocations", func(t *testing.T) {
		h.withdraw(published)
		h.m.Tick(ctx)
		dials := []netDial{{Name: "withdrawn", Proto: "udp", To: published.String()}, {Name: "withdrawn", Proto: "tcp", To: published.String()}}
		expectOutcomes(t, "withdrawn", probeFrom(t, a.id, dials), dropped)
		h.allocate(published)
		h.m.Tick(ctx)
		expectOutcomes(t, "allocated again", probeFrom(t, a.id, dials), answered)
	})
	t.Run("a new Docker network", func(t *testing.T) {
		const name = "halvo-it-late"
		_, _ = run("docker", "network", "rm", name)
		sh(t, "docker", "network", "create", "--subnet", "10.98.20.0/24", "--gateway", "10.98.20.1", name)
		t.Cleanup(func() { _, _ = run("docker", "network", "rm", name) })
		peer := strings.TrimSpace(sh(t, "docker", "run", "-d", "-i", "--rm", "--network", name, "--ip", "10.98.20.9", "--label", "halvo.server_id=it-peer", "halvo/test-server:m1"))
		t.Cleanup(func() { removeContainer(t, h.r.client, peer) })
		dials := []netDial{{Name: "a container of the operator", Proto: "udp", To: "10.98.20.9:9"}}
		h.m.Tick(ctx)
		expectOutcomes(t, "after the check", probeFrom(t, a.id, dials), dropped)
	})
	if got := h.q.list(); len(got) != 0 {
		t.Fatalf("quarantined without a reason: %v", got)
	}

	t.Run("a daemon restart", func(t *testing.T) {
		h.m = h.manager(true)
		for _, s := range []*hostNetServer{a, b} {
			if err := h.m.Reattach(ctx, s.serverID, s.ports, s.launch.Slice, s.pid); err != nil {
				t.Fatal(err)
			}
		}
		h.m.Tick(ctx)
		if got := h.q.list(); len(got) != 0 {
			t.Fatalf("quarantined after the restart: %v", got)
		}
		expectOutcomes(t, "after the restart", probeFrom(t, a.id, attacks), dropped)
		h.quiet("after the restart")
		// Rules that changed while no daemon ran are not taken over.
		sh(t, "nft", "flush", "chain", "inet", "halvo_host_"+b.serverID, "guard")
		h.m = h.manager(true)
		if err := h.m.Reattach(ctx, b.serverID, b.ports, b.launch.Slice, b.pid); !errors.Is(err, hostnet.ErrGuardFailed) {
			t.Fatalf("changed rules were taken over: %v", err)
		}
		expectOutcomes(t, "not taken over", probeFrom(t, b.id, append(h.open(), attacks...)), dropped)
		h.remove(b)
		if err := h.m.Reattach(ctx, a.serverID, a.ports, a.launch.Slice, a.pid); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("a lost guard", func(t *testing.T) {
		sh(t, "nft", "delete", "table", "inet", "halvo_host_"+a.serverID)
		h.m.Tick(ctx)
		if got := h.q.list(); !slices.Equal(got, []string{a.serverID}) {
			t.Fatalf("quarantined %v", got)
		}
		// Until it is stopped, the server is cut off.
		h.forget()
		expectOutcomes(t, "cut off", probeFrom(t, a.id, append(h.open(own), attacks...)), dropped)
		h.quiet("cut off")
		if tcp, udp := reachFrom(t, upNS, own); tcp != "" || udp != "" {
			t.Errorf("a server without a guard still answers: tcp %q udp %q", tcp, udp)
		}
		h.remove(a)
	})
}

// The mode through the server actor: the rules are in the kernel before the
// server has a process, a lost table stops it with the reason of a failed
// guard, a server that takes a port of the daemon is found and stopped, a
// restart of the daemon takes a guarded server over, and none runs on when the
// operator withdraws the flag.
//
// Task: TASK-0559 AC-01, AC-02, Negative 1
func TestRootHostNetworkActor(t *testing.T) {
	n := newEggNode(t)
	n.m.Close()
	h := &hostNetNode{portNode: &portNode{t: t, r: n.r, guard: n.guard}, q: &quarantines{}, owner: n.host, state: hostDir(t)}
	n.guard.PanelKnown, n.guard.Config.PanelAddrs = true, []netip.Addr{foreignV4}
	h.services = newHostProbe(t)
	t.Cleanup(func() {
		h.removeAll()
		dropHostNetworks()
	})
	ap := netip.AddrPortFrom(hostAddr(t), freePort(t))
	spec := eggServerSpec("echo ok\n", nil)
	spec.Network = &daemonv1.ServerNetwork{Mode: daemonv1.NetworkMode_NETWORK_MODE_HOST}
	spec.Ports = []*daemonv1.PortBinding{{HostIp: ap.Addr().String(), HostPort: uint32(ap.Port()), ContainerPort: 25565, Primary: true}}
	id := spec.GetServerId()

	var hookMu sync.Mutex
	var hookErr error
	guarded := 0
	daemon := func(allowed bool) *server.Manager {
		h.m = h.manager(allowed)
		h.m.Allocations = func(ctx context.Context) ([]netip.AddrPort, error) { return server.Allocations(ctx, n.db) }
		o := n.o
		o.HostNetwork = h.m
		o.Hook = func(point string, _ *store.Command) error {
			if point != "macvlan:guarded" {
				return nil
			}
			hookMu.Lock()
			defer hookMu.Unlock()
			guarded++
			if out, err := run("nft", "list", "table", "inet", "halvo_host_"+id); err != nil || !strings.Contains(out, "socket cgroupv2") {
				hookErr = errors.Join(hookErr, errors.New("no guard before the container: "+out), err)
			}
			if c, _ := n.r.Find(context.Background(), id); c != nil && c.Running {
				hookErr = errors.Join(hookErr, errors.New("the server runs before its guard is verified"))
			}
			return nil
		}
		m, err := server.New(context.Background(), o)
		if err != nil {
			t.Fatal(err)
		}
		h.m.SetQuarantine(m.QuarantineHostNetwork)
		n.m = m
		return m
	}
	m := daemon(true)
	if got := n.wait(n.submit(spec, cmd("create", id, 1, false)), 3*time.Minute); got.ErrorCode != "" {
		t.Fatal(got)
	}
	start := func() *store.Command {
		t.Helper()
		return n.wait(n.submit(spec, cmd("start", id, 1, false)), 2*time.Minute)
	}
	running := func() {
		t.Helper()
		if got := start(); got.ErrorCode != "" {
			t.Fatalf("start: %+v", got)
		}
	}
	stopped := func(want daemonv1.ExitReason) {
		t.Helper()
		waitUntil(t, func() bool { return serverState(t, n.db, id) == daemonv1.ServerState_SERVER_STATE_OFFLINE })
		if e := lastServerEvent(t, n.db, id); e.GetExitReason() != want {
			t.Fatalf("exit reason %v, want %v", e.GetExitReason(), want)
		}
		// The guard goes last, after the slice.
		waitUntil(t, func() bool {
			_, err := os.Stat(filepath.Join(hostSlices, runtime.HostSlice(id)))
			_, table := run("nft", "list", "table", "inet", "halvo_host_"+id)
			return errors.Is(err, os.ErrNotExist) && table != nil
		})
		h.gone(id)
	}

	running()
	hookMu.Lock()
	if guarded != 1 || hookErr != nil {
		t.Fatalf("guarded %d: %v", guarded, hookErr)
	}
	hookMu.Unlock()
	port := strconv.Itoa(int(ap.Port()))
	for _, want := range []string{"SERVER_IP=" + ap.Addr().String(), "SERVER_PORT=" + port} {
		if got := n.console(id, "env "+want[:strings.Index(want, "=")], "env "); got != "env "+want {
			t.Errorf("%q, want %q", got, want)
		}
	}
	if got := n.console(id, "cat server.properties", "server-port"); got != "server-port="+port {
		t.Errorf("the config file has %q, want the allocation %s", got, port)
	}
	// The files belong to the same user as in every other mode.
	n.console(id, "write written 1", "write ok")
	if info, err := os.Stat(filepath.Join(n.volumes.Mountpoint(id), "written")); err != nil {
		t.Error(err)
	} else if st := info.Sys().(*syscall.Stat_t); int(st.Uid) != n.host.UID || int(st.Gid) != n.host.GID {
		t.Errorf("a file of the server belongs to %d:%d, want %d:%d", st.Uid, st.Gid, n.host.UID, n.host.GID)
	}
	n.console(id, "listen "+port, "listen ok")
	assertReach(t, ap, ap.Port())
	for _, to := range []string{"127.0.0.1", ap.Addr().String()} {
		if got := n.console(id, "dial "+net.JoinHostPort(to, strconv.Itoa(int(h.services.port))), "dial "); got == "dial ok" {
			t.Errorf("a service of the node is reachable at %s", to)
		}
	}

	// A lost table stops the server.
	sh(t, "nft", "delete", "table", "inet", "halvo_host_"+id)
	h.m.Tick(t.Context())
	stopped(daemonv1.ExitReason_EXIT_REASON_NETWORK_GUARD_FAILED)

	// A port that the daemon needs: the server is found while it listens.
	running()
	needed := netip.AddrPortFrom(netip.IPv4Unspecified(), freePort(t))
	n.console(id, "listen "+strconv.Itoa(int(needed.Port())), "listen ok")
	if l, err := new(net.ListenConfig).Listen(t.Context(), "tcp4", needed.String()); err == nil {
		_ = l.Close()
		t.Fatal("the port is free")
	}
	found, err := hostnet.Holders(t.Context(), needed)
	if err != nil || !slices.Equal(found, []string{id}) {
		t.Fatalf("holders %v %v", found, err)
	}
	if err = m.StopForPort(t.Context(), id); err != nil {
		t.Fatal(err)
	}
	stopped(daemonv1.ExitReason_EXIT_REASON_PORT_CONFLICT)
	l, err := new(net.ListenConfig).Listen(t.Context(), "tcp4", needed.String())
	if err != nil {
		t.Fatal("the daemon still cannot listen:", err)
	}
	_ = l.Close()
	if s := n.serverRecord(id, 10*time.Second, func(s *store.Server) bool { return s.Crash != nil }); !s.Crash.Locked {
		t.Fatalf("the server may start by itself again: %+v", s.Crash)
	}

	// A restart of the daemon takes the running server over.
	running()
	m.Close()
	m = daemon(true)
	n.console(id, "listen "+port, "listen ok")
	assertReach(t, ap, ap.Port())
	h.m.Tick(t.Context())
	if s := serverState(t, n.db, id); s != daemonv1.ServerState_SERVER_STATE_RUNNING {
		t.Fatalf("after the restart: %v", s)
	}
	// Without the flag it does not run on, and does not start.
	m.Close()
	_ = daemon(false)
	stopped(daemonv1.ExitReason_EXIT_REASON_NETWORK_GUARD_FAILED)
	if got := start(); got.ErrorCode != "network_mode_unavailable" {
		t.Fatalf("start without the flag: %+v", got)
	}
	h.gone(id)
}
