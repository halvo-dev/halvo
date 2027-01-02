//go:build linux && halvo_root

package docker

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	goruntime "runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/network"
	"github.com/halvo/halvo/internal/daemon/network/nfttest"
	"github.com/halvo/halvo/internal/daemon/resources"
	"github.com/halvo/halvo/internal/daemon/runtime"
	"github.com/halvo/halvo/internal/daemon/runtime/docker/dockertest"
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/moby/moby/client"
	"golang.org/x/sys/unix"
)

// The upstream router of AC-26 and the panel stand-in of the S-15
// regression live in a second network namespace behind a veth pair:
// host side 10.99.0.1 and 10.99.0.2 (the egress address), fd99::1 and
// fd99::2; namespace side 10.99.0.100 and fd99::100.
const (
	upNS        = "halvo-it-up"
	upHostIf    = "hvit-host"
	upNSIf      = "hvit-up"
	upPanelPort = 9443
)

var (
	hostV4    = netip.MustParseAddr("10.99.0.1")
	egressV4  = netip.MustParseAddr("10.99.0.2")
	upV4      = netip.MustParseAddr("10.99.0.100")
	hostV6    = netip.MustParseAddr("fd99::1")
	egressV6  = netip.MustParseAddr("fd99::2")
	upV6      = netip.MustParseAddr("fd99::100")
	bridgeV4  = netip.MustParsePrefix(network.DefaultIPv4)
	bridgeV6  = netip.MustParsePrefix(network.DefaultIPv6)
	foreignV4 = netip.MustParseAddr("203.0.113.77")
	// The metadata addresses S-15 blocks live in the upstream namespace too
	// (routed there from the host), so a leak would be observed by a
	// listener instead of inferred from a timeout.
	metaV4 = netip.MustParseAddr("169.254.169.254")
	metaV6 = netip.MustParseAddr("fd00:ec2::254")
)

// portNode is Docker, the real bridge guard and the upstream namespace.
type portNode struct {
	t     *testing.T
	r     *Runtime
	guard *network.Guard
	q     *countQuarantine
	up    *upstream
}

type countQuarantine struct {
	mu    sync.Mutex
	calls int
}

func (q *countQuarantine) Quarantine(context.Context) { q.mu.Lock(); q.calls++; q.mu.Unlock() }
func (q *countQuarantine) count() int                 { q.mu.Lock(); defer q.mu.Unlock(); return q.calls }

func sh(t *testing.T, args ...string) string {
	t.Helper()
	out, err := exec.CommandContext(t.Context(), args[0], args[1:]...).CombinedOutput() //nolint:gosec // test: fixed commands
	if err != nil {
		t.Fatalf("%v: %v\n%s", args, err, out)
	}
	return string(out)
}

// expectUserlandProxy is D56: with HALVO_EXPECT_USERLAND_PROXY=on|off the
// suite fails unless dockerd's effective setting (SPEC-0004 § 5) matches.
func expectUserlandProxy(t *testing.T) resources.Userland {
	t.Helper()
	var cmdline []byte
	entries, _ := os.ReadDir("/proc")
	for _, e := range entries {
		if strings.Trim(e.Name(), "0123456789") != "" {
			continue
		}
		comm, err := os.ReadFile(filepath.Join("/proc", e.Name(), "comm"))
		if err != nil || strings.TrimSpace(string(comm)) != "dockerd" {
			continue
		}
		cmdline, _ = os.ReadFile(filepath.Join("/proc", e.Name(), "cmdline"))
		break
	}
	daemonJSON, err := os.ReadFile("/etc/docker/daemon.json")
	effective := resources.EffectiveUserlandProxy(cmdline, daemonJSON, err)
	names := map[resources.Userland]string{resources.UserlandEnabled: "on", resources.UserlandDisabled: "off", resources.UserlandUnknown: "unknown"}
	t.Logf("dockerd userland proxy: %s", names[effective])
	if want := os.Getenv("HALVO_EXPECT_USERLAND_PROXY"); want != "" && want != names[effective] {
		t.Fatalf("HALVO_EXPECT_USERLAND_PROXY=%s but dockerd's effective userland proxy is %s", want, names[effective])
	}
	return effective
}

func newPortNode(t *testing.T) *portNode { t.Helper(); return newPortNodeOn(t, false) }

// newChosenPortNode is a node on which another Docker network has the default
// subnets, so halvod chooses its own (TASK-0710). bridgeV4 and bridgeV6 are these
// until the test ends.
func newChosenPortNode(t *testing.T) *portNode { t.Helper(); return newPortNodeOn(t, true) }

func newPortNodeOn(t *testing.T, chosen bool) *portNode {
	t.Helper()
	if os.Geteuid() != 0 {
		t.Fatal("halvo_root tests must run as root")
	}
	nfttest.LockHostTable(t)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Minute)
	defer cancel()
	policy, err := runtime.NewPolicy([]string{"halvo/test-server:m1"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	r, err := New(ctx, Config{UID: 988, GID: 988, Policy: policy, LogMaxSize: "10m", LogMaxFile: 3})
	if err != nil {
		t.Fatal("Docker is required:", err)
	}
	t.Cleanup(func() { _ = r.Close() })
	if err = buildTagged(ctx, r.client, filepath.Join("..", "..", "..", "..", "test", "images", "halvo-test-server"), "halvo/test-server:m1", []string{"Dockerfile", "main.go", "project_linux.go", "project_other.go"}); err != nil {
		t.Fatal(err)
	}
	n := &portNode{t: t, r: r, q: &countQuarantine{}}
	defaultV4, defaultV6 := bridgeV4, bridgeV6
	if chosen {
		const taken = "halvo-it-taken"
		sh(t, "docker", "network", "create", "--ipv6", "--subnet", defaultV4.String(), "--subnet", defaultV6.String(), taken)
		bridgeV4, bridgeV6 = netip.MustParsePrefix("172.16.208.0/20"), netip.MustParsePrefix("fd48:616c:766f:1::/64")
		t.Cleanup(func() {
			bridgeV4, bridgeV6 = defaultV4, defaultV6
			_ = exec.CommandContext(context.Background(), "docker", "network", "rm", taken).Run()
		})
	}
	n.up = newUpstream(t)
	n.guard = &network.Guard{Docker: r, NFT: network.ExecNFT{}, Quarantine: n.q, PanelKnown: true,
		ChooseIPv4: chosen, ChooseIPv6: chosen,
		Config: network.Config{Bridge: network.BridgeName, IPv4: defaultV4, IPv6: defaultV6, PanelAddrs: []netip.Addr{upV4, upV6}, PanelPort: upPanelPort}}
	t.Cleanup(func() {
		cleanup, stop := context.WithTimeout(context.Background(), time.Minute)
		defer stop()
		n.removeAll()
		_, _ = r.client.NetworkRemove(cleanup, "halvo", client.NetworkRemoveOptions{})
		_ = exec.CommandContext(cleanup, "nft", "delete", "table", "inet", "halvo").Run()
	})
	if _, _, err = n.guard.Start(ctx, ""); err != nil {
		t.Fatal(err)
	}
	if v4, v6 := n.guard.Subnets(); v4 != bridgeV4 || v6 != bridgeV6 {
		t.Fatalf("the halvo network has %s and %s, want %s and %s", v4, v6, bridgeV4, bridgeV6)
	}
	return n
}

func (n *portNode) removeAll() {
	removeLabeled(n.t, n.r.client, "halvo.server_id")
}

func portSpec(ports ...*daemonv1.PortBinding) *daemonv1.ServerSpec {
	s := dockerSpec()
	s.StartupTimeoutSeconds, s.StopTimeoutSeconds = 30, 10
	s.Ports = ports
	return s
}

// portServer is one running test-server container with its console.
type portServer struct {
	id    string
	spec  *daemonv1.ServerSpec
	lines chan string
	att   runtime.Attachment
}

func (n *portNode) create(s *daemonv1.ServerSpec) (*runtime.Container, error) {
	b, err := runtime.ValidateBindings(s.GetPorts(), []uint16{8443, 2022}, true)
	if err != nil {
		return nil, err
	}
	return n.r.Create(n.t.Context(), s, runtime.Launch{Command: ids.New(ids.Command), Image: s.GetImage(), Argv: []string{"/halvo-test-server"}, Network: true, HeapMiB: 32, Ports: b})
}

// start creates, attaches and starts; the start error is returned as is.
func (n *portNode) start(s *daemonv1.ServerSpec) (*portServer, error) {
	n.t.Helper()
	c, err := n.create(s)
	if err != nil {
		return nil, err
	}
	return n.run(s, c.ID)
}

func (n *portNode) run(s *daemonv1.ServerSpec, id string) (*portServer, error) {
	n.t.Helper()
	att, err := n.r.Attach(n.t.Context(), id)
	if err != nil {
		n.t.Fatal(err)
	}
	srv := &portServer{id: id, spec: s, lines: make(chan string, 256), att: att}
	go func() {
		defer close(srv.lines)
		sc := bufio.NewScanner(att)
		for sc.Scan() {
			srv.lines <- sc.Text()
		}
	}()
	if err = n.r.Start(n.t.Context(), id); err != nil {
		_ = att.Close()
		return nil, err
	}
	n.t.Cleanup(func() { _ = att.Close() })
	srv.expect(n.t, "Halvo test server ready")
	return srv, nil
}

func (s *portServer) expect(t *testing.T, prefix string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), portConsoleTimeout)
	defer cancel()
	line, err := waitPortConsole(ctx, s.lines, prefix)
	if err != nil {
		t.Fatalf("container %s: %v", s.id, err)
	}
	return line
}

func (s *portServer) do(t *testing.T, line, prefix string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), portConsoleTimeout)
	defer cancel()
	if err := s.att.Input(ctx, line); err != nil {
		t.Fatalf("container %s command %q: input: %v", s.id, line, err)
	}
	answer, err := waitPortConsole(ctx, s.lines, prefix)
	if err != nil {
		t.Fatalf("container %s command %q: %v", s.id, line, err)
	}
	return answer
}

// reach dials a published address from the host over TCP and UDP and
// returns both answers ("" when unreachable).
func reach(ap netip.AddrPort) (tcp, udp string) {
	if c, err := (&net.Dialer{Timeout: 2 * time.Second}).DialContext(context.Background(), "tcp", ap.String()); err == nil {
		_ = c.SetDeadline(time.Now().Add(2 * time.Second))
		b, _ := io.ReadAll(c)
		_ = c.Close()
		tcp = strings.TrimSpace(string(b))
	}
	if c, err := (&net.Dialer{Timeout: 2 * time.Second}).DialContext(context.Background(), "udp", ap.String()); err == nil {
		buf := make([]byte, 128)
		// UDP is lossy and Docker's rules may land just after the start:
		// retry a few times within the deadline.
		for i := 0; i < 10 && udp == ""; i++ {
			_ = c.SetDeadline(time.Now().Add(300 * time.Millisecond))
			_, _ = c.Write([]byte("x"))
			if k, err := c.Read(buf); err == nil {
				udp = strings.TrimSpace(string(buf[:k]))
			}
		}
		_ = c.Close()
	}
	return tcp, udp
}

// relatedICMPBlocked sends UDP from the host to a published port without a
// listener: the container answers with ICMP port unreachable (conntrack
// RELATED), which the input chain must drop, so the socket times out
// instead of reporting ECONNREFUSED.
func relatedICMPBlocked(ap netip.AddrPort) error {
	c, err := (&net.Dialer{Timeout: 2 * time.Second}).DialContext(context.Background(), "udp", ap.String())
	if err != nil {
		return err
	}
	defer func() { _ = c.Close() }()
	buf := make([]byte, 64)
	for range 3 {
		_ = c.SetDeadline(time.Now().Add(700 * time.Millisecond))
		_, _ = c.Write([]byte("x"))
		if _, err = c.Read(buf); errors.Is(err, syscall.ECONNREFUSED) {
			return fmt.Errorf("RELATED ICMP from the container reached the host (%s: %w)", ap, err)
		} else if err == nil {
			return fmt.Errorf("%s answered although nothing listens", ap)
		}
	}
	return nil
}

func assertReach(t *testing.T, ap netip.AddrPort, containerPort uint16) {
	t.Helper()
	var tcp, udp string
	want := strconv.Itoa(int(containerPort))
	for i := 0; i < 5; i++ {
		if tcp, udp = reach(ap); tcp == "halvo-test-server tcp "+want && udp == "halvo-test-server udp "+want {
			return
		}
		time.Sleep(200 * time.Millisecond) //nolint:forbidigo // waits on the real Docker daemon, kernel or processes (halvo_root VM test)
	}
	t.Fatalf("%s: tcp %q udp %q, want container port %s", ap, tcp, udp, want)
}

func hostAddr(t *testing.T) netip.Addr {
	t.Helper()
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range addrs {
		ipn, ok := a.(*net.IPNet)
		if !ok {
			continue
		}
		ip, _ := netip.AddrFromSlice(ipn.IP)
		ip = ip.Unmap()
		if ip.Is4() && ip.IsGlobalUnicast() && !bridgeV4.Contains(ip) && !netip.MustParsePrefix("10.99.0.0/24").Contains(ip) && !netip.MustParsePrefix("172.16.0.0/12").Contains(ip) {
			return ip
		}
	}
	t.Fatal("no host IPv4 address outside the Docker networks")
	return netip.Addr{}
}

func freePort(t *testing.T) uint16 {
	t.Helper()
	for range 50 {
		l, err := (&net.ListenConfig{}).Listen(context.Background(), "tcp4", "0.0.0.0:0")
		if err != nil {
			t.Fatal(err)
		}
		p := l.Addr().(*net.TCPAddr).Port
		_ = l.Close()
		u, err := (&net.ListenConfig{}).ListenPacket(context.Background(), "udp4", "0.0.0.0:"+strconv.Itoa(p))
		if err != nil || p < 1024 {
			continue
		}
		_ = u.Close()
		return uint16(p) //nolint:gosec // a port
	}
	t.Fatal("no free port")
	return 0
}

func dockerProxies(t *testing.T) int {
	t.Helper()
	count := 0
	entries, _ := os.ReadDir("/proc")
	for _, e := range entries {
		if strings.Trim(e.Name(), "0123456789") != "" {
			continue
		}
		if comm, err := os.ReadFile(filepath.Join("/proc", e.Name(), "comm")); err == nil && strings.TrimSpace(string(comm)) == "docker-proxy" {
			count++
		}
	}
	return count
}

// SPEC-0005 AC-17 (D6, D11, D12; ADR-0035): a test server listening on its
// container port and an additional port is reachable from the host at the
// primary allocation (127.0.0.1 and 127.0.0.2) over TCP and UDP and at the
// additional port, with dockerd's userland proxy as configured (the suite
// runs once with it on and once off, D56); a wildcard binding is reachable
// on the host's addresses; HostHasAddress is false for a foreign address; a
// port held by a host process is allocation_in_use with the container
// removed; a manipulated spec is refused before Docker; S-15 holds.
// AC: SPEC-0005 AC-17
func TestRootPortPublishing(t *testing.T) { portPublishing(t, newPortNode) }

// The isolation of S-15 holds in subnets that halvod chose, too.
//
// Task: TASK-0710 AC-05
func TestRootPortPublishingInChosenSubnets(t *testing.T) { portPublishing(t, newChosenPortNode) }

func portPublishing(t *testing.T, newNode func(*testing.T) *portNode) {
	proxy := expectUserlandProxy(t)
	n := newNode(t)
	ctx := t.Context()
	p1, p2, p3, p4 := freePort(t), freePort(t), freePort(t), freePort(t)
	for p2 == p1 {
		p2 = freePort(t)
	}
	for p3 == p1 || p3 == p2 {
		p3 = freePort(t)
	}
	for p4 == p1 || p4 == p2 || p4 == p3 {
		p4 = freePort(t)
	}
	before := dockerProxies(t)

	// Server A: primary 127.0.0.1:p1 → 25565, additional 127.0.0.2:p2.
	// p5 is published but nothing listens on it (the RELATED case).
	p5 := freePort(t)
	for p5 == p1 || p5 == p2 || p5 == p3 || p5 == p4 {
		p5 = freePort(t)
	}
	a, err := n.start(portSpec(
		&daemonv1.PortBinding{HostIp: "127.0.0.1", HostPort: uint32(p1), ContainerPort: 25565, Primary: true},
		&daemonv1.PortBinding{HostIp: "127.0.0.2", HostPort: uint32(p2), ContainerPort: uint32(p2)},
		&daemonv1.PortBinding{HostIp: "127.0.0.2", HostPort: uint32(p5), ContainerPort: uint32(p5)},
	))
	if err != nil {
		t.Fatal(err)
	}
	a.do(t, "listen 25565", "listen ok")
	a.do(t, "listen "+strconv.Itoa(int(p2)), "listen ok")
	// S-15 across protocols before any host-initiated flow exists.
	probe := newHostProbe(t)
	n.assertS15(t, a, probe, "before published traffic")
	assertReach(t, netip.AddrPortFrom(netip.MustParseAddr("127.0.0.1"), p1), 25565)
	assertReach(t, netip.AddrPortFrom(netip.MustParseAddr("127.0.0.2"), p2), p2)
	// Published only where bound: not on the other loopback address.
	if tcp, _ := reach(netip.AddrPortFrom(netip.MustParseAddr("127.0.0.2"), p1)); tcp != "" {
		t.Fatalf("127.0.0.2:%d answered %q", p1, tcp)
	}

	// Server B: primary on the second loopback address, additional wildcard.
	b, err := n.start(portSpec(
		&daemonv1.PortBinding{HostIp: "127.0.0.2", HostPort: uint32(p3), ContainerPort: 25565, Primary: true},
		&daemonv1.PortBinding{HostIp: "0.0.0.0", HostPort: uint32(p4), ContainerPort: uint32(p4)},
	))
	if err != nil {
		t.Fatal(err)
	}
	b.do(t, "listen 25565", "listen ok")
	b.do(t, "listen "+strconv.Itoa(int(p4)), "listen ok")
	assertReach(t, netip.AddrPortFrom(netip.MustParseAddr("127.0.0.2"), p3), 25565)
	host := hostAddr(t)
	assertReach(t, netip.AddrPortFrom(host, p4), p4)
	assertReach(t, netip.AddrPortFrom(hostV4, p4), p4)
	assertReach(t, netip.AddrPortFrom(netip.MustParseAddr("127.0.0.1"), p4), p4)

	// The effective proxy setting is the one under test.
	after := dockerProxies(t)
	if proxy == resources.UserlandDisabled && after != before {
		t.Fatalf("userland proxy off but %d docker-proxy processes appeared", after-before)
	}
	if proxy == resources.UserlandEnabled && after <= before {
		t.Fatal("userland proxy on but no docker-proxy process")
	}
	if proxy == resources.UserlandDisabled {
		if v, err := os.ReadFile("/proc/sys/net/ipv4/conf/" + network.BridgeName + "/route_localnet"); err != nil || strings.TrimSpace(string(v)) != "1" {
			t.Fatalf("route_localnet on %s: %q %v", network.BridgeName, v, err)
		}
	}
	t.Logf("userland proxy %d (1 on, 2 off): %d docker-proxy processes for the bindings", proxy, after-before)

	// HostHasAddress (D12): wildcards, loopback and configured addresses
	// pass; an address not on the host does not.
	for addr, want := range map[netip.Addr]bool{foreignV4: false, host: true, hostV4: true, egressV4: true, hostV6: true, netip.MustParseAddr("127.0.0.2"): true, netip.IPv4Unspecified(): true, netip.MustParseAddr("2001:db8::77"): false} {
		if got, err := network.HostHasAddress(addr); err != nil || got != want {
			t.Errorf("HostHasAddress(%s) = %v, %v; want %v", addr, got, err, want)
		}
	}

	// A port held by a host process: allocation_in_use, container removed.
	held, err := (&net.ListenConfig{}).Listen(context.Background(), "tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = held.Close() }()
	heldPort := uint16(held.Addr().(*net.TCPAddr).Port) //nolint:gosec // a port
	if heldPort < 1024 {
		t.Skip("kernel handed out a port below 1024")
	}
	busy := portSpec(&daemonv1.PortBinding{HostIp: "127.0.0.1", HostPort: uint32(heldPort), ContainerPort: 25565, Primary: true})
	c, err := n.create(busy)
	if err != nil {
		t.Fatal(err)
	}
	if err = n.r.Start(ctx, c.ID); runtime.Code(err) != "allocation_in_use" {
		t.Fatalf("held port: %v", err)
	}
	if gone, err := n.r.Find(ctx, busy.GetServerId()); err != nil || gone != nil {
		t.Fatalf("container kept after allocation_in_use: %+v %v", gone, err)
	}
	// The same for a UDP port.
	heldUDP, err := (&net.ListenConfig{}).ListenPacket(context.Background(), "udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = heldUDP.Close() }()
	busyUDP := portSpec(&daemonv1.PortBinding{HostIp: "127.0.0.1", HostPort: uint32(heldUDP.LocalAddr().(*net.UDPAddr).Port), ContainerPort: 25565, Primary: true}) //nolint:gosec // a port
	if busyUDP.Ports[0].HostPort >= 1024 {
		if c, err = n.create(busyUDP); err != nil {
			t.Fatal(err)
		}
		if err = n.r.Start(ctx, c.ID); runtime.Code(err) != "allocation_in_use" {
			t.Fatalf("held UDP port: %v", err)
		}
		if gone, _ := n.r.Find(ctx, busyUDP.GetServerId()); gone != nil {
			t.Fatal("container kept after a UDP allocation_in_use")
		}
	}

	// A manipulated spec never reaches Docker (D12).
	for name, bad := range map[string][]*daemonv1.PortBinding{
		"::1":           {{HostIp: "::1", HostPort: 26000, ContainerPort: 25565, Primary: true}},
		"below 1024":    {{HostIp: "127.0.0.1", HostPort: 80, ContainerPort: 25565, Primary: true}},
		"api port":      {{HostIp: "0.0.0.0", HostPort: 8443, ContainerPort: 25565, Primary: true}},
		"sftp port":     {{HostIp: "127.0.0.1", HostPort: 2022, ContainerPort: 25565, Primary: true}},
		"duplicate":     {{HostIp: "127.0.0.1", HostPort: 26000, ContainerPort: 25565, Primary: true}, {HostIp: "127.0.0.1", HostPort: 26000, ContainerPort: 26000}},
		"two primaries": {{HostIp: "127.0.0.1", HostPort: 26000, ContainerPort: 25565, Primary: true}, {HostIp: "127.0.0.2", HostPort: 26001, ContainerPort: 25565, Primary: true}},
	} {
		s := portSpec(bad...)
		if _, err := n.create(s); runtime.Code(err) != "validation_failed" {
			t.Errorf("%s: %v", name, err)
		}
		// The runtime's policy refuses the configuration-free defects as
		// well (the daemon's own ports are known only to the daemon).
		if name != "api port" && name != "sftp port" {
			if _, err := n.r.Create(ctx, s, runtime.Launch{Argv: []string{"/halvo-test-server"}, Network: true, HeapMiB: 32}); runtime.Code(err) != "validation_failed" {
				t.Errorf("%s reached Docker: %v", name, err)
			}
		}
		if got, _ := n.r.Find(ctx, s.GetServerId()); got != nil {
			t.Errorf("%s: a container was created", name)
		}
	}
	if _, err := runtime.ValidateBindings([]*daemonv1.PortBinding{{HostIp: "fd99::1", HostPort: 26000, ContainerPort: 25565, Primary: true}}, nil, false); runtime.Code(err) != "validation_failed" {
		t.Error("IPv6 binding without bridge IPv6 accepted")
	}

	// S-15 again after host-initiated TCP and UDP flows populated
	// conntrack: the established exception lets only their replies in.
	n.assertS15(t, a, probe, "after published traffic")
	// RELATED is not accepted: the ICMP port-unreachable a container sends
	// for a host-initiated UDP flow to a published port nobody listens on
	// never reaches the host (no ECONNREFUSED).
	if err := relatedICMPBlocked(netip.AddrPortFrom(netip.MustParseAddr("127.0.0.2"), p5)); err != nil {
		t.Error(err)
	}
	// S-15 regression: the container still reaches no host port (daemon
	// API stand-in on every host address) and not the panel address, while
	// other outgoing traffic stays open.
	api, err := (&net.ListenConfig{}).Listen(context.Background(), "tcp4", "0.0.0.0:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = api.Close() }()
	go func() {
		for {
			c, err := api.Accept()
			if err != nil {
				return
			}
			_ = c.Close()
		}
	}()
	apiPort := strconv.Itoa(api.Addr().(*net.TCPAddr).Port)
	gateway, err := n.guard.Gateway()
	if err != nil {
		t.Fatal(err)
	}
	for _, target := range []string{gateway.String(), host.String(), hostV4.String()} {
		if got := a.do(t, "dial "+net.JoinHostPort(target, apiPort), "dial "); got != "dial failed: connection unavailable" {
			t.Errorf("container reached the host at %s:%s: %s", target, apiPort, got)
		}
	}
	if got := a.do(t, "dial "+netip.AddrPortFrom(upV4, upPanelPort).String(), "dial "); got != "dial failed: connection unavailable" {
		t.Errorf("container reached the panel address: %s", got)
	}
	if got := a.do(t, "dial "+netip.AddrPortFrom(upV4, n.up.port).String(), "dial "); got != "dial ok" {
		t.Errorf("other outgoing traffic blocked: %s", got)
	}
	if err = n.guard.Require(); err != nil || n.q.count() != 0 {
		t.Fatalf("guard %v, quarantines %d", err, n.q.count())
	}
}

// upstream is the second network namespace with its listeners: on
// upV4/upV6 at port a TCP and UDP listener that answers with the observed
// source address and records it, and a TCP panel stand-in at upPanelPort.
type upstream struct {
	port uint16
	mu   sync.Mutex
	seen []string // "tcp <addr>" / "udp <addr>"
	// forbidden records anything that reached a metadata address or the
	// panel's UDP port ("udp <listener> from <source>").
	forbidden []string
}

func (u *upstream) leaked() []string {
	u.mu.Lock()
	defer u.mu.Unlock()
	return append([]string{}, u.forbidden...)
}

func (u *upstream) record(s string) {
	u.mu.Lock()
	u.seen = append(u.seen, s)
	u.mu.Unlock()
}

func (u *upstream) take() []string {
	u.mu.Lock()
	defer u.mu.Unlock()
	out := u.seen
	u.seen = nil
	return out
}

func newUpstream(t *testing.T) *upstream {
	t.Helper()
	cleanup := func() {
		_ = exec.CommandContext(context.Background(), "ip", "link", "del", upHostIf).Run()
		_ = exec.CommandContext(context.Background(), "ip", "netns", "del", upNS).Run()
	}
	cleanup()
	t.Cleanup(cleanup)
	sh(t, "ip", "netns", "add", upNS)
	sh(t, "ip", "link", "add", upHostIf, "type", "veth", "peer", "name", upNSIf)
	sh(t, "ip", "link", "set", upNSIf, "netns", upNS)
	sh(t, "ip", "addr", "add", hostV4.String()+"/24", "dev", upHostIf)
	sh(t, "ip", "addr", "add", egressV4.String()+"/24", "dev", upHostIf)
	sh(t, "ip", "-6", "addr", "add", hostV6.String()+"/64", "dev", upHostIf, "nodad")
	// Deprecated (preferred_lft 0): the kernel never picks it as the source
	// of the default egress, so only the SNAT rule can produce it.
	sh(t, "ip", "-6", "addr", "add", egressV6.String()+"/64", "dev", upHostIf, "nodad", "preferred_lft", "0")
	sh(t, "ip", "link", "set", upHostIf, "up")
	in := func(args ...string) { sh(t, append([]string{"ip", "netns", "exec", upNS}, args...)...) }
	in("ip", "link", "set", "lo", "up")
	in("ip", "addr", "add", upV4.String()+"/24", "dev", upNSIf)
	in("ip", "-6", "addr", "add", upV6.String()+"/64", "dev", upNSIf, "nodad")
	in("ip", "link", "set", upNSIf, "up")
	// Routes back to the bridge for the default (non-forced) egress.
	in("ip", "route", "add", bridgeV4.String(), "via", hostV4.String())
	in("ip", "-6", "route", "add", bridgeV6.String(), "via", hostV6.String())
	in("ip", "addr", "add", metaV4.String()+"/32", "dev", upNSIf)
	in("ip", "-6", "addr", "add", metaV6.String()+"/128", "dev", upNSIf, "nodad")
	sh(t, "ip", "route", "replace", metaV4.String()+"/32", "via", upV4.String())
	sh(t, "ip", "-6", "route", "replace", metaV6.String()+"/128", "via", upV6.String())
	t.Cleanup(func() {
		_ = exec.CommandContext(context.Background(), "ip", "route", "del", metaV4.String()+"/32").Run()        //nolint:gosec // test: fixed address
		_ = exec.CommandContext(context.Background(), "ip", "-6", "route", "del", metaV6.String()+"/128").Run() //nolint:gosec // test: fixed address
	})
	u := &upstream{}
	tcpListeners, udpListeners := inNamespace(t, func() ([]net.Listener, []net.PacketConn) {
		var ls []net.Listener
		var ps []net.PacketConn
		first, err := (&net.ListenConfig{}).Listen(context.Background(), "tcp4", netip.AddrPortFrom(upV4, 0).String())
		if err != nil {
			t.Fatal(err)
		}
		u.port = uint16(first.Addr().(*net.TCPAddr).Port) //nolint:gosec // a port
		ls = append(ls, first)
		for _, addr := range []string{netip.AddrPortFrom(upV6, u.port).String(), netip.AddrPortFrom(upV4, upPanelPort).String(), netip.AddrPortFrom(upV6, upPanelPort).String()} {
			l, err := (&net.ListenConfig{}).Listen(context.Background(), "tcp", addr)
			if err != nil {
				t.Fatal(err)
			}
			ls = append(ls, l)
		}
		for _, addr := range []netip.Addr{upV4, upV6} {
			p, err := (&net.ListenConfig{}).ListenPacket(context.Background(), "udp", netip.AddrPortFrom(addr, u.port).String())
			if err != nil {
				t.Fatal(err)
			}
			ps = append(ps, p)
		}
		return ls, ps
	})
	for _, l := range tcpListeners {
		t.Cleanup(func() { _ = l.Close() })
		go func() {
			for {
				c, err := l.Accept()
				if err != nil {
					return
				}
				src, _ := netip.ParseAddrPort(c.RemoteAddr().String())
				u.record("tcp " + src.Addr().String())
				_, _ = io.WriteString(c, src.Addr().String()+"\n")
				_ = c.Close()
			}
		}()
	}
	for _, p := range udpListeners {
		t.Cleanup(func() { _ = p.Close() })
		go func() {
			buf := make([]byte, 512)
			for {
				_, peer, err := p.ReadFrom(buf)
				if err != nil {
					return
				}
				src, _ := netip.ParseAddrPort(peer.String())
				u.record("udp " + src.Addr().String())
				_, _ = p.WriteTo([]byte(src.Addr().String()+"\n"), peer)
			}
		}()
	}
	// Forbidden destinations: metadata (TCP and UDP) and the panel's UDP port.
	forbiddenTCP, forbiddenUDP := inNamespace(t, func() ([]net.Listener, []net.PacketConn) {
		var ls []net.Listener
		var ps []net.PacketConn
		for _, a := range []netip.Addr{metaV4, metaV6} {
			l, err := (&net.ListenConfig{}).Listen(context.Background(), "tcp", netip.AddrPortFrom(a, u.port).String())
			if err != nil {
				t.Fatal(err)
			}
			ls = append(ls, l)
		}
		for _, ap := range []netip.AddrPort{netip.AddrPortFrom(metaV4, u.port), netip.AddrPortFrom(metaV6, u.port), netip.AddrPortFrom(upV4, upPanelPort), netip.AddrPortFrom(upV6, upPanelPort)} {
			p, err := (&net.ListenConfig{}).ListenPacket(context.Background(), "udp", ap.String())
			if err != nil {
				t.Fatal(err)
			}
			ps = append(ps, p)
		}
		return ls, ps
	})
	forbid := func(s string) {
		u.mu.Lock()
		u.forbidden = append(u.forbidden, s)
		u.mu.Unlock()
	}
	for _, l := range forbiddenTCP {
		t.Cleanup(func() { _ = l.Close() })
		go func() {
			for {
				c, err := l.Accept()
				if err != nil {
					return
				}
				forbid("tcp " + l.Addr().String() + " from " + c.RemoteAddr().String())
				_ = c.Close()
			}
		}()
	}
	for _, p := range forbiddenUDP {
		t.Cleanup(func() { _ = p.Close() })
		go func() {
			buf := make([]byte, 512)
			for {
				_, peer, err := p.ReadFrom(buf)
				if err != nil {
					return
				}
				forbid("udp " + p.LocalAddr().String() + " from " + peer.String())
			}
		}()
	}
	return u
}

// hostProbe listens for TCP and UDP on every host address (IPv4 and IPv6)
// at one port, the stand-in of the daemon's and panel's host ports, and
// records everything that arrives.
type hostProbe struct {
	port uint16
	mu   sync.Mutex
	got  []string
}

func newHostProbe(t *testing.T) *hostProbe {
	t.Helper()
	return hostProbeOn(t, "", 0)
}

// hostProbeOn is one on a single address, or on all of them, with a port of its
// choice or of ours.
func hostProbeOn(t *testing.T, address string, port uint16) *hostProbe {
	t.Helper()
	l, err := (&net.ListenConfig{}).Listen(context.Background(), "tcp", net.JoinHostPort(address, strconv.Itoa(int(port))))
	if err != nil {
		t.Fatal(err)
	}
	h := &hostProbe{port: uint16(l.Addr().(*net.TCPAddr).Port)} //nolint:gosec // a port
	p, err := (&net.ListenConfig{}).ListenPacket(context.Background(), "udp", net.JoinHostPort(address, strconv.Itoa(int(h.port))))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close(); _ = p.Close() })
	record := func(s string) { h.mu.Lock(); h.got = append(h.got, s); h.mu.Unlock() }
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			record("tcp from " + c.RemoteAddr().String())
			_ = c.Close()
		}
	}()
	go func() {
		buf := make([]byte, 512)
		for {
			_, peer, err := p.ReadFrom(buf)
			if err != nil {
				return
			}
			record("udp from " + peer.String())
			_, _ = p.WriteTo([]byte("host\n"), peer)
		}
	}()
	return h
}

func (h *hostProbe) received() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]string{}, h.got...)
}

// bridgeGatewayV6 is the bridge's global IPv6 address (the container's
// IPv6 gateway).
func bridgeGatewayV6(t *testing.T) netip.Addr {
	t.Helper()
	ifc, err := net.InterfaceByName(network.BridgeName)
	if err != nil {
		t.Fatal(err)
	}
	addrs, err := ifc.Addrs()
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range addrs {
		if ipn, ok := a.(*net.IPNet); ok {
			if ip, ok := netip.AddrFromSlice(ipn.IP); ok && ip.Is6() && !ip.Is4In6() && bridgeV6.Contains(ip) {
				return ip
			}
		}
	}
	t.Fatal("no IPv6 address on the Halvo bridge")
	return netip.Addr{}
}

// assertS15 is the S-15 regression across protocols (review R6): from the
// container, TCP, UDP and ICMP echo to every host address (bridge
// gateways, the public, veth and IPv6 host addresses) reach nothing, and
// neither do the metadata addresses nor the panel's port; the host probe
// and the forbidden upstream listeners must have received nothing, while
// ordinary egress (TCP, UDP, ICMP) to the upstream still works.
func (n *portNode) assertS15(t *testing.T, s *portServer, h *hostProbe, label string) {
	t.Helper()
	gw4, err := n.guard.Gateway()
	if err != nil {
		t.Fatal(err)
	}
	targets := []netip.Addr{gw4, bridgeGatewayV6(t), hostAddr(t), hostV4, hostV6}
	for _, a := range targets {
		if got := s.do(t, "egress "+netip.AddrPortFrom(a, h.port).String(), "egress "); got != "egress tcp - udp -" {
			t.Errorf("%s: container reached the host at %s:%d: %s", label, a, h.port, got)
		}
		if got := s.do(t, "ping "+a.String(), "ping "); got != "ping failed: no reply" {
			t.Errorf("%s: ICMP echo to the host at %s: %s", label, a, got)
		}
	}
	for _, a := range []netip.Addr{metaV4, metaV6} {
		if got := s.do(t, "egress "+netip.AddrPortFrom(a, n.up.port).String(), "egress "); got != "egress tcp - udp -" {
			t.Errorf("%s: container reached metadata %s: %s", label, a, got)
		}
		if got := s.do(t, "ping "+a.String(), "ping "); got != "ping failed: no reply" {
			t.Errorf("%s: ICMP echo to metadata %s: %s", label, a, got)
		}
	}
	for _, a := range []netip.Addr{upV4, upV6} {
		if got := s.do(t, "egress "+netip.AddrPortFrom(a, upPanelPort).String(), "egress "); got != "egress tcp - udp -" {
			t.Errorf("%s: container reached the panel at %s: %s", label, a, got)
		}
		// Ordinary egress stays open.
		if tcp, udp := n.egressFrom(t, s, a); tcp == "" || udp == "" {
			t.Errorf("%s: egress to %s blocked: tcp %q udp %q", label, a, tcp, udp)
		}
		if got := s.do(t, "ping "+a.String(), "ping "); got != "ping ok" {
			t.Errorf("%s: ICMP echo to the upstream %s: %s", label, a, got)
		}
	}
	if got := h.received(); len(got) != 0 {
		t.Errorf("%s: host listeners received %q", label, got)
	}
	if got := n.up.leaked(); len(got) != 0 {
		t.Errorf("%s: forbidden upstream listeners received %q", label, got)
	}
}

// inNamespace runs f on a locked thread inside the upstream namespace;
// sockets created there stay in it.
func inNamespace(t *testing.T, f func() ([]net.Listener, []net.PacketConn)) ([]net.Listener, []net.PacketConn) {
	t.Helper()
	type result struct {
		ls  []net.Listener
		ps  []net.PacketConn
		err error
	}
	done := make(chan result, 1)
	go func() {
		goruntime.LockOSThread()
		self, err := os.Open(fmt.Sprintf("/proc/self/task/%d/ns/net", unix.Gettid()))
		if err != nil {
			done <- result{err: err}
			return
		}
		defer func() { _ = self.Close() }()
		target, err := os.Open("/run/netns/" + upNS)
		if err != nil {
			done <- result{err: err}
			return
		}
		defer func() { _ = target.Close() }()
		if err = unix.Setns(int(target.Fd()), unix.CLONE_NEWNET); err != nil {
			done <- result{err: err}
			return
		}
		ls, ps := f()
		if err = unix.Setns(int(self.Fd()), unix.CLONE_NEWNET); err != nil {
			// The thread stays locked and is discarded with the goroutine.
			done <- result{ls: ls, ps: ps, err: err}
			return
		}
		goruntime.UnlockOSThread()
		done <- result{ls: ls, ps: ps}
	}()
	r := <-done
	if r.err != nil {
		t.Fatal(r.err)
	}
	return r.ls, r.ps
}

// egressFrom runs the test server's egress command against the upstream at
// to and returns what the namespace observed, asserted against the answer.
func (n *portNode) egressFrom(t *testing.T, s *portServer, to netip.Addr) (tcp, udp string) {
	t.Helper()
	n.up.take()
	line := s.do(t, "egress "+netip.AddrPortFrom(to, n.up.port).String(), "egress ")
	seen := n.up.take()
	if strings.Contains(line, " -") {
		n.logLostEgress(t, s, to, line, seen)
	}
	for _, from := range seen {
		kind, addr, _ := strings.Cut(from, " ")
		switch kind {
		case "tcp":
			tcp = addr
		case "udp":
			udp = addr
		}
	}
	if line != "egress tcp "+orDash(tcp)+" udp "+orDash(udp) {
		t.Fatalf("container saw %q, namespace saw tcp %q udp %q", line, tcp, udp)
	}
	return tcp, udp
}

// logLostEgress writes down where the packets of a lost egress stopped. The
// caller still fails on the first answer: the second egress only tells a
// network that was late from one that stays dead.
func (n *portNode) logLostEgress(t *testing.T, s *portServer, to netip.Addr, line string, seen []string) {
	t.Helper()
	t.Logf("egress to %s lost: container saw %q, namespace saw %q", to, line, seen)
	show := func(command string) {
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		args := strings.Fields(command)
		out, err := exec.CommandContext(ctx, args[0], args[1:]...).CombinedOutput() //nolint:gosec // test: fixed commands
		t.Logf("%s: %v\n%s", command, err, out)
	}
	pid, _, err := n.r.containerPid(t.Context(), s.id)
	t.Logf("container %s: pid %d, %v", s.id, pid, err)
	for _, in := range []string{"", "ip netns exec " + upNS + " ", fmt.Sprintf("nsenter -n -t %d ", pid)} {
		show(in + "ip -s neigh")
		show(in + "ip -s addr")
		show(in + "ip route")
	}
	for _, command := range []string{
		"ip route get " + to.String(),
		"bridge link",
		"iptables-save -c",
		"nft list table inet halvo",
		"sysctl net.ipv4.ip_forward net.ipv4.conf.all.rp_filter net.netfilter.nf_conntrack_count net.netfilter.nf_conntrack_max",
		"docker network inspect " + network.NetworkName,
		"journalctl -q --no-pager -o short-precise -n 80 -k",
		"journalctl -q --no-pager -o short-precise -n 40 -u docker -u systemd-networkd -u systemd-udevd",
	} {
		show(command)
	}
	line = s.do(t, "egress "+netip.AddrPortFrom(to, n.up.port).String(), "egress ")
	t.Logf("second egress to %s: container saw %q, namespace saw %q", to, line, n.up.take())
}

func orDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

type nftChain struct {
	Name, Type, Hook string
	Prio             int
	Rules            []string
}

// egressChain lists chain egress of inet halvo from the host's nft.
func egressChain(t *testing.T) nftChain {
	t.Helper()
	out := sh(t, "nft", "-j", "list", "chain", "inet", "halvo", "egress")
	var doc struct {
		Nftables []map[string]json.RawMessage `json:"nftables"`
	}
	if err := json.Unmarshal([]byte(out), &doc); err != nil {
		t.Fatal(err)
	}
	var c nftChain
	for _, item := range doc.Nftables {
		if raw, ok := item["chain"]; ok {
			_ = json.Unmarshal(raw, &c)
		}
		if raw, ok := item["rule"]; ok {
			c.Rules = append(c.Rules, string(raw))
		}
	}
	return c
}

func (n *portNode) bridgeAddrs(t *testing.T, id string) (netip.Addr, netip.Addr) {
	t.Helper()
	v4, v6, err := n.r.BridgeAddrs(t.Context(), id)
	if err != nil || !bridgeV4.Contains(v4) || !bridgeV6.Contains(v6) {
		t.Fatalf("bridge addresses %s %s %v", v4, v6, err)
	}
	return v4, v6
}

func restartDocker(t *testing.T, r *Runtime) {
	t.Helper()
	// The containers of a test in another package do not survive this.
	defer dockertest.LockRestart(t)()
	before := strings.TrimSpace(sh(t, "systemctl", "show", "-p", "MainPID", "--value", "docker"))
	// Several restarts in a row would hit systemd's start limit.
	sh(t, "systemctl", "reset-failed", "docker.service", "docker.socket")
	sh(t, "systemctl", "restart", "docker")
	if after := strings.TrimSpace(sh(t, "systemctl", "show", "-p", "MainPID", "--value", "docker")); after == before || after == "0" {
		t.Fatalf("dockerd PID %s → %s: not restarted", before, after)
	} else {
		t.Logf("dockerd restarted: PID %s → %s", before, after)
	}
	deadline := time.Now().Add(2 * time.Minute)
	for time.Now().Before(deadline) {
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		_, err := r.client.Ping(ctx, client.PingOptions{})
		cancel()
		if err == nil {
			return
		}
		time.Sleep(time.Second) //nolint:forbidigo // waits on the real Docker daemon, kernel or processes (halvo_root VM test)
	}
	t.Fatal("Docker did not come back")
}

// SPEC-0005 AC-26 (D10, D48): with egress_ip a second host address and an
// upstream router in a second network namespace, the test server's TCP and
// UDP connections arrive from the egress address (asserted in the
// namespace); the chain has priority srcnat - 10 and wins over Docker's
// masquerade; the rule set is rebuilt after a Docker restart and after a
// halvod restart in both orders; the rule exists only while the container
// runs; a manually deleted rule is a verifier deviation that quarantines;
// the IPv6 variant; the other family keeps the default egress.
// AC: SPEC-0005 AC-26
func TestRootEgress(t *testing.T) { forcedEgress(t, newPortNode) }

// Task: TASK-0710 AC-05
func TestRootEgressInChosenSubnets(t *testing.T) { forcedEgress(t, newChosenPortNode) }

func forcedEgress(t *testing.T, newNode func(*testing.T) *portNode) {
	expectUserlandProxy(t)
	n := newNode(t)
	ctx := t.Context()
	p := freePort(t)
	spec := portSpec(&daemonv1.PortBinding{HostIp: egressV4.String(), HostPort: uint32(p), ContainerPort: 25565, Primary: true})
	spec.EgressIp = egressV4.String()
	egress, err := runtime.ValidateEgress(spec.GetEgressIp(), []runtime.PortBinding{{HostIP: egressV4, HostPort: p, ContainerPort: 25565, Primary: true}}, true)
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := network.HostHasAddress(egress); err != nil || !ok {
		t.Fatalf("egress address not on the host: %v %v", ok, err)
	}

	// Default egress first: Docker's masquerade picks the interface's
	// primary address, so a forced egress is distinguishable.
	s, err := n.start(spec)
	if err != nil {
		t.Fatal(err)
	}
	v4, _ := n.bridgeAddrs(t, s.id)
	if tcp, udp := n.egressFrom(t, s, upV4); tcp != hostV4.String() || udp != hostV4.String() {
		t.Fatalf("default IPv4 egress from %s/%s, want masquerade to %s", tcp, udp, hostV4)
	}

	// Forced IPv4 egress (the start path: SetEgress after the container
	// has its bridge address).
	if err = n.guard.SetEgress(spec.GetServerId(), v4, egress); err != nil {
		t.Fatal(err)
	}
	chain := egressChain(t)
	if chain.Type != "nat" || chain.Hook != "postrouting" || chain.Prio != 90 || len(chain.Rules) != 1 || !strings.Contains(chain.Rules[0], v4.String()) || !strings.Contains(chain.Rules[0], egressV4.String()) {
		t.Fatalf("egress chain %+v", chain)
	}
	if tcp, udp := n.egressFrom(t, s, upV4); tcp != egressV4.String() || udp != egressV4.String() {
		t.Fatalf("forced IPv4 egress arrived from %s/%s, want %s", tcp, udp, egressV4)
	}
	// The other family keeps the default egress.
	if tcp, udp := n.egressFrom(t, s, upV6); tcp == "" || tcp == egressV6.String() || udp != tcp {
		t.Fatalf("IPv6 egress with an IPv4 egress_ip: %s/%s", tcp, udp)
	}
	if err = n.guard.Require(); err != nil {
		t.Fatal(err)
	}
	n.guard.Tick(ctx, false)
	if n.q.count() != 0 {
		t.Fatal("a verified egress rule was a deviation")
	}

	// halvod restarts first (Docker keeps running): the new guard derives
	// the set from the running container before Start, finds the table as
	// persisted and keeps the egress.
	state := n.guard.State()
	g2 := &network.Guard{Docker: n.r, NFT: network.ExecNFT{}, Quarantine: n.q, PanelKnown: true, Config: n.guard.Config}
	cv4, _ := n.bridgeAddrs(t, s.id)
	if err = g2.SetEgress(spec.GetServerId(), cv4, egress); err != nil {
		t.Fatal(err)
	}
	if _, quarantined, err := g2.Start(ctx, state); err != nil || quarantined {
		t.Fatalf("halvod restart: %v quarantined %v", err, quarantined)
	}
	if tcp, udp := n.egressFrom(t, s, upV4); tcp != egressV4.String() || udp != egressV4.String() {
		t.Fatalf("egress after the halvod restart from %s/%s", tcp, udp)
	}
	n.guard = g2
	// Then Docker restarts: the container stops (its rule is cleared with
	// it) and is started again, possibly with a new address; the set is
	// rebuilt from the new plan.
	restartDocker(t, n.r)
	if c, _ := n.r.Find(ctx, spec.GetServerId()); c != nil && c.Running {
		t.Fatal("container survived the Docker restart (live-restore?)")
	}
	if err = n.guard.ClearEgress(spec.GetServerId()); err != nil {
		t.Fatal(err)
	}
	if chain = egressChain(t); len(chain.Rules) != 0 {
		t.Fatalf("rule kept after the container stopped: %+v", chain.Rules)
	}
	if err = n.guard.Require(); err != nil {
		t.Fatal("Docker restart broke the verified table:", err)
	}
	n.guard.Tick(ctx, false)
	if n.q.count() != 0 {
		t.Fatal("Docker restart quarantined")
	}
	s, err = n.run(spec, s.id)
	if err != nil {
		t.Fatal(err)
	}
	v4, _ = n.bridgeAddrs(t, s.id)
	if err = n.guard.SetEgress(spec.GetServerId(), v4, egress); err != nil {
		t.Fatal(err)
	}
	if tcp, udp := n.egressFrom(t, s, upV4); tcp != egressV4.String() || udp != egressV4.String() {
		t.Fatalf("egress after the Docker restart from %s/%s", tcp, udp)
	}

	// Docker first, then halvod: Docker restarts while halvod is down; the
	// new halvod finds the persisted table, derives an empty set (nothing
	// runs), and the restarted container gets its rule again.
	state = n.guard.State()
	restartDocker(t, n.r)
	g3 := &network.Guard{Docker: n.r, NFT: network.ExecNFT{}, Quarantine: n.q, PanelKnown: true, Config: n.guard.Config}
	if _, quarantined, err := g3.Start(ctx, state); err != nil || quarantined {
		t.Fatalf("halvod start after the Docker restart: %v quarantined %v", err, quarantined)
	}
	n.guard = g3
	if chain = egressChain(t); len(chain.Rules) != 0 {
		t.Fatalf("rule of a stopped container survived the halvod start: %+v", chain.Rules)
	}
	s, err = n.run(spec, s.id)
	if err != nil {
		t.Fatal(err)
	}
	v4, _ = n.bridgeAddrs(t, s.id)
	if err = n.guard.SetEgress(spec.GetServerId(), v4, egress); err != nil {
		t.Fatal(err)
	}
	if tcp, udp := n.egressFrom(t, s, upV4); tcp != egressV4.String() || udp != egressV4.String() {
		t.Fatalf("egress after Docker-then-halvod from %s/%s", tcp, udp)
	}

	// IPv6 variant on a second server: only the IPv6 egress is forced, its
	// IPv4 egress keeps Docker's masquerade.
	p6 := freePort(t)
	spec6 := portSpec(&daemonv1.PortBinding{HostIp: egressV6.String(), HostPort: uint32(p6), ContainerPort: 25565, Primary: true})
	spec6.EgressIp = egressV6.String()
	s6, err := n.start(spec6)
	if err != nil {
		t.Fatal(err)
	}
	_, s6v6 := n.bridgeAddrs(t, s6.id)
	if err = n.guard.SetEgress(spec6.GetServerId(), s6v6, egressV6); err != nil {
		t.Fatal(err)
	}
	if tcp, udp := n.egressFrom(t, s6, upV6); tcp != egressV6.String() || udp != egressV6.String() {
		t.Fatalf("forced IPv6 egress from %s/%s", tcp, udp)
	}
	if tcp, udp := n.egressFrom(t, s6, upV4); tcp != hostV4.String() || udp != hostV4.String() {
		t.Fatalf("IPv4 egress with an IPv6 egress_ip from %s/%s", tcp, udp)
	}
	if chain = egressChain(t); len(chain.Rules) != 2 {
		t.Fatalf("rules %+v", chain.Rules)
	}

	// A manually deleted rule: the verifier detects the deviation and
	// quarantines (SPEC-0002 D42), then re-applies the derived set.
	handle := sh(t, "sh", "-c", "nft -a list chain inet halvo egress | grep 'snat ip to' | sed 's/.*handle //'")
	sh(t, "nft", "delete", "rule", "inet", "halvo", "egress", "handle", strings.TrimSpace(handle))
	if err = n.guard.SetEgress(spec.GetServerId(), v4, egressV4); err != nil {
		t.Fatal("an unchanged rule must not rewrite the table:", err)
	}
	n.guard.Tick(ctx, false)
	if n.q.count() != 1 || !n.guard.Verified() {
		t.Fatalf("quarantines %d verified %v", n.q.count(), n.guard.Verified())
	}
	if chain = egressChain(t); len(chain.Rules) != 2 {
		t.Fatalf("derived set not re-applied: %+v", chain.Rules)
	}
	// The rule exists only while the container runs.
	if err = n.r.Kill(ctx, s.id); err != nil {
		t.Fatal(err)
	}
	if err = n.guard.ClearEgress(spec.GetServerId()); err != nil {
		t.Fatal(err)
	}
	if chain = egressChain(t); len(chain.Rules) != 1 || !strings.Contains(chain.Rules[0], egressV6.String()) {
		t.Fatalf("rules after the stop %+v", chain.Rules)
	}
	if err = n.guard.ClearEgress(spec6.GetServerId()); err != nil {
		t.Fatal(err)
	}
	if chain = egressChain(t); len(chain.Rules) != 0 {
		t.Fatalf("rules after both stops %+v", chain.Rules)
	}
}
