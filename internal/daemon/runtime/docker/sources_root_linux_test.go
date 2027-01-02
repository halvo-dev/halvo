//go:build linux && halvo_root

package docker

import (
	"bufio"
	"context"
	"io"
	"net"
	"net/netip"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/network"
	"github.com/halvo/halvo/internal/daemon/runtime"
	"github.com/halvo/halvo/internal/shared/ids"
)

// serveEcho makes the netprobe send back what it gets over TCP on the address From
// for as long as it runs.
const serveEcho = "echo"

func (d netDial) serve() error {
	l, err := (&net.ListenConfig{}).Listen(context.Background(), "tcp", d.From)
	if err != nil {
		return err
	}
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go func() { _, _ = io.Copy(c, c) }()
		}
	}()
	return nil
}

// serveIn runs the netprobe in a container until the test ends.
func serveIn(t *testing.T, id string, dials []netDial) {
	t.Helper()
	cmd := exec.CommandContext(context.Background(), "docker", "exec", "-i", id, netprobePath, netprobeWait, encodeDials(t, dials)) //nolint:gosec // test
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err = cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = in.Close(); _ = cmd.Wait() })
	for sc := bufio.NewScanner(out); sc.Scan(); {
		if strings.HasPrefix(sc.Text(), "netprobe ") {
			expectOutcomes(t, "serve", outcomes(t, dials, sc.Text()), answered)
			return
		}
	}
	t.Fatal("the netprobe ended")
}

// probeServer starts a server that has the netprobe.
func (n *portNode) probeServer(vol string) *portServer {
	n.t.Helper()
	spec := portSpec()
	c, err := n.r.Create(n.t.Context(), spec, runtime.Launch{Command: ids.New(ids.Command), Image: spec.GetImage(), Argv: []string{"/halvo-test-server"}, Network: true, HeapMiB: 32, Volume: vol})
	if err != nil {
		n.t.Fatal(err)
	}
	s, err := n.run(spec, c.ID)
	if err != nil {
		n.t.Fatal(err)
	}
	return s
}

// hostPid is the first process of the server as the node sees it.
func (s *portServer) hostPid(t *testing.T) int {
	t.Helper()
	pid, err := strconv.Atoi(strings.TrimSpace(sh(t, "docker", "inspect", "-f", "{{.State.Pid}}", s.id)))
	if err != nil {
		t.Fatal(err)
	}
	return pid
}

// Neighbor discovery passes the rules for the source: the node and a server find
// each other anew, a server can confirm the gateway that it knows, a second server
// with the same address notices it, and an address that nobody has is usable.
//
// Task: TASK-0775 AC-02
func TestRootBridgeNeighborDiscovery(t *testing.T) {
	n := newPortNode(t)
	vol := probeVolume(t)
	s1, s2, s3 := n.probeServer(vol), n.probeServer(vol), n.probeServer(vol)
	s1.do(t, "listen 25565", "listen ok")
	a4, a6 := n.bridgeAddrs(t, s1.id)
	sh(t, "ip", "neigh", "flush", "dev", network.BridgeName)
	for _, s := range []*portServer{s1, s2} {
		nsenter(t, s.hostPid(t), "ip", "neigh", "flush", "dev", "eth0")
	}
	for _, a := range []netip.Addr{a4, a6} {
		assertReach(t, netip.AddrPortFrom(a, 25565), 25565)
	}
	expectOutcomes(t, "after a flush", probeFrom(t, s2.id, dialsTo("the other server", []string{"icmp"}, netip.AddrPortFrom(a4, 0).String(), netip.AddrPortFrom(a6, 0).String())), answered)

	// until asks again until the kernel has decided.
	until := func(s *portServer, decided func(string) bool, args ...string) string {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), portConsoleTimeout)
		defer cancel()
		for {
			out := nsenter(t, s.hostPid(t), args...)
			if decided(out) {
				return out
			}
			if ctx.Err() != nil {
				t.Fatalf("no decision: %v: %s", args, out)
			}
		}
	}
	// The kernel of a server confirms its gateway with a link-local address as the
	// source.
	gateway := bridgeGatewayV6(t).String()
	bridge, err := net.InterfaceByName(network.BridgeName)
	if err != nil {
		t.Fatal(err)
	}
	nsenter(t, s2.hostPid(t), "ip", "-6", "neigh", "replace", gateway, "lladdr", bridge.HardwareAddr.String(), "dev", "eth0", "nud", "probe")
	if out := until(s2, func(out string) bool { return !strings.Contains(out, "PROBE") }, "ip", "-6", "neigh", "show", gateway, "dev", "eth0"); !strings.Contains(out, "REACHABLE") {
		t.Errorf("the gateway is there and not confirmed: %q", out)
	}
	// The check for a duplicate address asks with the source ::. The third server
	// has never talked to the first one.
	check := func(a netip.Addr) string {
		t.Helper()
		nsenter(t, s3.hostPid(t), "ip", "-6", "addr", "add", a.String()+"/64", "dev", "eth0")
		return until(s3, func(out string) bool {
			return strings.Contains(out, "dadfailed") || !strings.Contains(out, "tentative")
		},
			"ip", "-6", "-o", "addr", "show", "dev", "eth0", "to", a.String())
	}
	if out := check(a6); !strings.Contains(out, "dadfailed") {
		t.Errorf("the address of another server is accepted: %s", out)
	}
	free := a6.As16()
	free[14] = 0x77
	if out := check(netip.AddrFrom16(free)); strings.Contains(out, "dadfailed") {
		t.Errorf("a free address is refused: %s", out)
	}
}

// An update of halvod brings the rules for the source to a node whose servers
// run: their connections to players stay, over the userland proxy and without
// it, and no server stops.
//
// Task: TASK-0775 AC-03
func TestRootBridgeSourcesUpdate(t *testing.T) {
	expectUserlandProxy(t)
	n := newPortNode(t)
	port := freePort(t)
	spec := portSpec(
		&daemonv1.PortBinding{HostIp: hostV4.String(), HostPort: uint32(port), ContainerPort: 25565, Primary: true},
		&daemonv1.PortBinding{HostIp: hostV6.String(), HostPort: uint32(port), ContainerPort: uint32(port)})
	bindings, err := runtime.ValidateBindings(spec.GetPorts(), nil, true)
	if err != nil {
		t.Fatal(err)
	}
	c, err := n.r.Create(t.Context(), spec, runtime.Launch{Command: ids.New(ids.Command), Image: spec.GetImage(), Argv: []string{"/halvo-test-server"}, Network: true, HeapMiB: 32, Volume: probeVolume(t), Ports: bindings})
	if err != nil {
		t.Fatal(err)
	}
	server, err := n.run(spec, c.ID)
	if err != nil {
		t.Fatal(err)
	}
	serveIn(t, server.id, []netDial{{Name: "primary", Proto: serveEcho, From: "[::]:25565"}, {Name: "additional", Proto: serveEcho, From: netip.AddrPortFrom(netip.IPv6Unspecified(), port).String()}})

	// The table of a halvod without the rules for the source.
	sh(t, "nft", "delete chain inet halvo sources")
	arrivals := regexp.MustCompile(`(?m)^\s*oifname .* # handle (\d+)$`).FindAllStringSubmatch(sh(t, "nft", "-a", "list", "chain", "inet", "halvo", "forward"), -1)
	if len(arrivals) < 3 {
		t.Fatalf("%d rules for the source of a forwarded packet", len(arrivals))
	}
	for _, m := range arrivals {
		sh(t, "nft", "delete", "rule", "inet", "halvo", "forward", "handle", m[1])
	}
	listing, err := network.ExecNFT{}.List(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	previous, err := network.Canonical(listing)
	if err != nil {
		t.Fatal(err)
	}

	// Players outside, and one on the node.
	conns := map[string]net.Conn{}
	dial := func(name, to string) error {
		c, err := (&net.Dialer{Timeout: portConsoleTimeout}).DialContext(t.Context(), "tcp", to)
		if err == nil {
			t.Cleanup(func() { _ = c.Close() })
			conns[name] = c
		}
		return err
	}
	for _, a := range []netip.Addr{hostV4, hostV6} {
		to := netip.AddrPortFrom(a, port).String()
		if err = dial("on the node to "+to, to); err != nil {
			t.Fatal(err)
		}
		inNetns(t, upNS, func() error { return dial("outside to "+to, to) })
	}
	echo := func(when string) {
		t.Helper()
		for name, c := range conns {
			want := name + " " + when + "\n"
			_ = c.SetDeadline(time.Now().Add(portConsoleTimeout))
			if _, err := io.WriteString(c, want); err != nil {
				t.Errorf("%s: %s: %v", when, name, err)
				continue
			}
			got := make([]byte, len(want))
			if _, err := io.ReadFull(c, got); err != nil || string(got) != want {
				t.Errorf("%s: %s: %q %v", when, name, got, err)
			}
		}
	}
	echo("before the update")

	next := &network.Guard{Docker: n.r, NFT: network.ExecNFT{}, Quarantine: n.q, PanelKnown: true, Config: n.guard.Config}
	state, quarantined, err := next.Start(t.Context(), previous)
	if err != nil || quarantined || n.q.count() != 0 {
		t.Fatalf("the update: quarantined %v, %d quarantines, %v", quarantined, n.q.count(), err)
	}
	if !strings.Contains(state, `"chain":"sources"`) || strings.Count(state, `"oifname"`) != len(arrivals) {
		t.Fatalf("the update did not bring the rules:\n%s", state)
	}
	echo("after the update")
	if out := strings.TrimSpace(sh(t, "docker", "inspect", "-f", "{{.State.Running}} {{.RestartCount}}", server.id)); out != "true 0" {
		t.Errorf("the server after the update: %s", out)
	}

	// Without one of the rules the node is not as halvod left it.
	out := sh(t, "nft", "-a", "list", "chain", "inet", "halvo", "sources")
	m := regexp.MustCompile(`fib saddr type [^#\n]* drop # handle (\d+)`).FindStringSubmatch(out)
	if m == nil {
		t.Fatalf("no rule for the addresses of the node:\n%s", out)
	}
	sh(t, "nft", "delete", "rule", "inet", "halvo", "sources", "handle", m[1])
	next.Tick(t.Context(), false)
	if n.q.count() != 1 || !next.Verified() {
		t.Errorf("without a rule: %d quarantines, verified %v", n.q.count(), next.Verified())
	}
}
