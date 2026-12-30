//go:build linux && halvo_root

package docker

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	goruntime "runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/network/macvlan"
	"github.com/halvo/halvo/internal/daemon/runtime"
	"github.com/halvo/halvo/internal/daemon/server"
	"github.com/halvo/halvo/internal/daemon/store"
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/moby/moby/client"
	"golang.org/x/sys/unix"
)

// The SPEC-0013 AC-02 topology (D29): a veth pair, halvo-mvp0 in the root
// netns as --macvlan-parent (the host's LAN address 192.168.77.10) and its
// peer in netns halvo-lan with the gateway 192.168.77.1, a LAN panel host
// 192.168.77.5, the metadata address 169.254.169.254 and an internet-like
// 203.0.113.10. The gateway routes (ip_forward, no redirects), so a server
// can reach the host's other address 10.98.7.1 and another macvlan server
// through it unless a layer drops it.
const (
	mvParent = "halvo-mvp0"
	mvPeer   = "halvo-mvp1"
	mvLAN    = "halvo-lan"
	mvDummy  = "halvo-mvh0"
)

var (
	mvPool  = &daemonv1.MacvlanPool{Subnet: "192.168.77.0/24", Gateway: "192.168.77.1", IpRange: "192.168.77.128/26"}
	mvAddrA = "192.168.77.130"
	mvAddrB = "192.168.77.131"
)

func mvNet(addr string) *daemonv1.ServerNetwork {
	return &daemonv1.ServerNetwork{Mode: daemonv1.NetworkMode_NETWORK_MODE_MACVLAN, AddressV4: addr, Gateway: "192.168.77.1"}
}

func run(args ...string) (string, error) {
	out, err := exec.CommandContext(context.Background(), args[0], args[1:]...).CombinedOutput() //nolint:gosec // test: fixed commands
	return string(out), err
}

// mvCleanup removes every object of the topology and the macvlan mode. A
// container that cannot be removed is reported (TASK-0236 helpers); the
// network, nft and link deletions fail by design when the object is already
// gone, so their errors stay discarded and mvVerifyClean checks the result.
func mvCleanup(t testing.TB, r *Runtime) {
	t.Helper()
	for _, label := range []string{"halvo.netns_for", "halvo.server_id"} {
		removeLabeled(t, r.client, label)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	_, _ = r.client.NetworkRemove(ctx, macvlan.NetworkName, client.NetworkRemoveOptions{})
	_, _ = run("nft", "delete", "table", macvlan.ParentFamily, macvlan.ParentTable)
	_, _ = run("ip", "link", "del", mvParent)
	_, _ = run("ip", "link", "del", mvDummy)
	_, _ = run("ip", "netns", "del", mvLAN)
}

// mvVerifyClean is AC-5's end check: nothing of the topology is left.
func mvVerifyClean(t *testing.T, r *Runtime) {
	t.Helper()
	for _, args := range [][]string{{"ip", "link", "show", mvParent}, {"ip", "link", "show", mvDummy}, {"nft", "list", "table", macvlan.ParentFamily, macvlan.ParentTable}} {
		if out, err := run(args...); err == nil {
			t.Errorf("left behind: %v\n%s", args, out)
		}
	}
	if out, _ := run("ip", "netns", "list"); strings.Contains(out, mvLAN) {
		t.Errorf("netns %s left behind", mvLAN)
	}
	if n, err := r.MacvlanNetwork(context.Background()); err != nil || n != nil {
		t.Errorf("network %s left behind: %v", macvlan.NetworkName, err)
	}
	if list, err := r.ListSandboxes(context.Background()); err != nil || len(list) != 0 {
		t.Errorf("sandboxes left behind: %v %v", list, err)
	}
}

func mvTopology(t *testing.T, r *Runtime) {
	t.Helper()
	mvCleanup(t, r)
	t.Cleanup(func() { mvCleanup(t, r) })
	for _, cmd := range [][]string{
		{"ip", "netns", "add", mvLAN},
		{"ip", "link", "add", mvParent, "type", "veth", "peer", "name", mvPeer},
		{"ip", "link", "set", mvPeer, "netns", mvLAN},
		{"ip", "addr", "add", "192.168.77.10/24", "dev", mvParent},
		{"ip", "link", "set", mvParent, "up"},
		// The host answers macvlan servers through the gateway (a parent
		// never reaches its own macvlan children at L2).
		{"ip", "route", "add", "192.168.77.128/26", "via", "192.168.77.1", "dev", mvParent},
		{"ip", "link", "add", mvDummy, "type", "dummy"},
		{"ip", "addr", "add", "10.98.7.1/32", "dev", mvDummy},
		{"ip", "link", "set", mvDummy, "up"},
		{"ip", "-n", mvLAN, "link", "set", "lo", "up"},
		{"ip", "-n", mvLAN, "link", "set", mvPeer, "up"},
		{"ip", "-n", mvLAN, "addr", "add", "192.168.77.1/24", "dev", mvPeer},
		{"ip", "-n", mvLAN, "addr", "add", "192.168.77.5/24", "dev", mvPeer},
		{"ip", "-n", mvLAN, "addr", "add", "203.0.113.10/32", "dev", "lo"},
		{"ip", "-n", mvLAN, "addr", "add", "169.254.169.254/32", "dev", "lo"},
		{"ip", "-n", mvLAN, "route", "add", "10.98.7.0/24", "via", "192.168.77.10"},
		{"ip", "netns", "exec", mvLAN, "sysctl", "-qw", "net.ipv4.ip_forward=1", "net.ipv4.conf.all.send_redirects=0", "net.ipv4.conf." + mvPeer + ".send_redirects=0", "net.ipv4.conf.all.rp_filter=0", "net.ipv4.conf." + mvPeer + ".rp_filter=0"},
	} {
		sh(t, cmd...)
	}
}

// listenIn listens on addr inside the named netns (or the root netns for
// ""), answering every connection with "ok".
func listenIn(t *testing.T, netns, addr string) {
	t.Helper()
	type result struct {
		l   net.Listener
		err error
	}
	ch := make(chan result, 1)
	go func() {
		if netns != "" {
			goruntime.LockOSThread()                              // never unlocked: the thread leaves with the goroutine
			f, err := os.Open(filepath.Join("/run/netns", netns)) //nolint:gosec // test: the fixed netns of the topology
			if err != nil {
				ch <- result{err: err}
				return
			}
			defer func() { _ = f.Close() }()
			if err = unix.Setns(int(f.Fd()), unix.CLONE_NEWNET); err != nil {
				ch <- result{err: err}
				return
			}
		}
		l, err := (&net.ListenConfig{}).Listen(context.Background(), "tcp4", addr)
		ch <- result{l, err}
	}()
	res := <-ch
	if res.err != nil {
		t.Fatalf("listen %s in %q: %v", addr, netns, res.err)
	}
	t.Cleanup(func() { _ = res.l.Close() })
	go func() {
		for {
			c, err := res.l.Accept()
			if err != nil {
				return
			}
			_, _ = c.Write([]byte("ok\n"))
			_ = c.Close()
		}
	}()
}

type quarantines struct {
	mu  sync.Mutex
	ids []string
}

func (q *quarantines) add(id string) { q.mu.Lock(); q.ids = append(q.ids, id); q.mu.Unlock() }
func (q *quarantines) reset()        { q.mu.Lock(); q.ids = nil; q.mu.Unlock() }
func (q *quarantines) list() []string {
	q.mu.Lock()
	defer q.mu.Unlock()
	return slices.Clone(q.ids)
}

// failingNS makes the guard apply fail on demand (a host address update
// that cannot be verified, D8).
type failingNS struct {
	macvlan.HostNamespaces
	fail    *atomic.Bool
	onGuard *atomic.Pointer[func()]
}

func (f failingNS) Open(pid int, owned func() error) (macvlan.Netns, error) {
	n, err := f.HostNamespaces.Open(pid, owned)
	if err != nil {
		return nil, err
	}
	return failingNetns{Netns: n, fail: f.fail, onGuard: f.onGuard}, nil
}

type failingNetns struct {
	macvlan.Netns
	fail    *atomic.Bool
	onGuard *atomic.Pointer[func()]
}

// NFT fails a guard apply on demand and runs onGuard just before one.
func (f failingNetns) NFT(ctx context.Context, stdin []byte, args ...string) ([]byte, error) {
	if len(args) > 0 && args[0] == "-f" && strings.Contains(string(stdin), "table "+macvlan.GuardFamily+" "+macvlan.GuardTable+" {\n") {
		if hook := f.onGuard.Load(); hook != nil {
			(*hook)()
		}
		if f.fail.Load() {
			return nil, errors.New("injected nft failure")
		}
	}
	return f.Netns.NFT(ctx, stdin, args...)
}

func mvHostAddrs() ([]netip.Addr, error) {
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return nil, err
	}
	var out []netip.Addr
	for _, a := range addrs {
		if ipn, ok := a.(*net.IPNet); ok {
			if ip, ok := netip.AddrFromSlice(ipn.IP); ok {
				out = append(out, ip.Unmap())
			}
		}
	}
	return out, nil
}

type mvNode struct {
	t        *testing.T
	r        *Runtime
	q        *quarantines
	fail     *atomic.Bool
	onGuard  atomic.Pointer[func()]
	stateDir string
	panel    uint16
	ports    *portNode
}

func (n *mvNode) manager(parent string) *macvlan.Manager {
	m := n.unstarted(parent)
	if err := m.Start(n.t.Context()); err != nil {
		n.t.Fatalf("macvlan start: %v", err)
	}
	return m
}

func (n *mvNode) unstarted(parent string) *macvlan.Manager {
	m := &macvlan.Manager{Parent: parent, Docker: n.r, NS: failingNS{fail: n.fail, onGuard: &n.onGuard}, NFT: macvlan.ExecNFT{}, HostAddrs: mvHostAddrs,
		Panel:     func() ([]netip.Addr, uint16) { return []netip.Addr{netip.MustParseAddr("192.168.77.5")}, n.panel },
		HolderRef: "halvo/netns-holder:t0121-test", UID: 988, GID: 988, StateDir: n.stateDir, Quarantine: n.q.add,
		Holder: func() ([]byte, string, error) {
			exe, err := os.Executable()
			if err != nil {
				return nil, "", err
			}
			return macvlan.HolderRootfs(exe)
		}}
	m.SetPool(n.t.Context(), mvPool)
	return m
}

type mvServer struct {
	*portServer
	serverID, sandbox, addr string
	pid, sandboxPid         int
}

// server runs a guarded start: Prepare, create (container:<sandbox>),
// Created, start, Confirm (D4, D22).
func (n *mvNode) server(m *macvlan.Manager, addr string) *mvServer {
	t := n.t
	t.Helper()
	ctx := t.Context()
	spec := dockerSpec()
	spec.Network = mvNet(addr)
	sandbox, err := m.Prepare(ctx, spec.GetServerId(), spec.GetNetwork(), nil)
	if err != nil {
		t.Fatalf("prepare %s: %v", addr, err)
	}
	c, err := n.r.Create(ctx, spec, runtime.Launch{Command: ids.New(ids.Command), Image: spec.GetImage(), Argv: []string{"/halvo-test-server"}, HeapMiB: 32, NetworkContainer: sandbox})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if err = m.Created(ctx, spec.GetServerId(), c.NetworkContainer); err != nil {
		t.Fatalf("created: %v", err)
	}
	srv, err := n.ports.run(spec, c.ID)
	if err != nil {
		t.Fatal(err)
	}
	observed, err := n.r.Find(ctx, spec.GetServerId())
	if err != nil || observed == nil || !observed.Running {
		t.Fatalf("find: %v %v", observed, err)
	}
	if err = m.Confirm(ctx, spec.GetServerId(), observed.Pid); err != nil {
		t.Fatalf("confirm: %v", err)
	}
	st, err := n.r.InspectSandbox(ctx, sandbox)
	if err != nil || st == nil {
		t.Fatal(err)
	}
	return &mvServer{portServer: srv, serverID: spec.GetServerId(), sandbox: sandbox, addr: addr, pid: observed.Pid, sandboxPid: st.Pid}
}

// stop removes the server container, then its sandbox (D7). A failed
// removal is reported, not discarded (TASK-0236).
func (n *mvNode) stop(m *macvlan.Manager, s *mvServer) {
	removeContainer(n.t, n.r.client, s.id)
	m.Release(s.serverID)
}

func (s *mvServer) dial(t *testing.T, ap string) bool {
	t.Helper()
	line := s.do(t, "dial "+ap, "dial ")
	return line == "dial ok"
}

func nsenter(t *testing.T, pid int, args ...string) string {
	t.Helper()
	return sh(t, append([]string{"nsenter", "--net=/proc/" + strconv.Itoa(pid) + "/ns/net"}, args...)...)
}

// sendUDP sends three datagrams from inside a netns (as root) from local
// (an "ip:port"; port 0 = ephemeral) to dst, with SO_BROADCAST and, for a
// source the netns does not own, IP_TRANSPARENT (review F4: IP_FREEBIND
// does not let a non-local source through the route lookup).
func sendUDP(t *testing.T, pid int, local, dst string, transparent bool) error {
	t.Helper()
	src, err := netip.ParseAddrPort(local)
	if err != nil {
		t.Fatal(err)
	}
	to, err := netip.ParseAddrPort(dst)
	if err != nil {
		t.Fatal(err)
	}
	ch := make(chan error, 1)
	go func() {
		goruntime.LockOSThread() // never unlocked
		f, err := os.Open("/proc/" + strconv.Itoa(pid) + "/ns/net")
		if err != nil {
			ch <- err
			return
		}
		defer func() { _ = f.Close() }()
		if err = unix.Setns(int(f.Fd()), unix.CLONE_NEWNET); err != nil {
			ch <- err
			return
		}
		fd, err := unix.Socket(unix.AF_INET, unix.SOCK_DGRAM|unix.SOCK_CLOEXEC, 0)
		if err != nil {
			ch <- err
			return
		}
		defer func() { _ = unix.Close(fd) }()
		opts := [][2]int{{unix.SOL_SOCKET, unix.SO_BROADCAST}, {unix.SOL_SOCKET, unix.SO_REUSEADDR}}
		if transparent {
			opts = append(opts, [2]int{unix.SOL_IP, unix.IP_TRANSPARENT})
		}
		for _, o := range opts {
			if err = unix.SetsockoptInt(fd, o[0], o[1], 1); err != nil {
				ch <- err
				return
			}
		}
		if err = unix.Bind(fd, &unix.SockaddrInet4{Addr: src.Addr().As4(), Port: int(src.Port())}); err != nil {
			ch <- err
			return
		}
		var sendErr error
		for range 3 {
			if e := unix.Sendto(fd, []byte("halvo-probe"), 0, &unix.SockaddrInet4{Addr: to.Addr().As4(), Port: int(to.Port())}); e != nil {
				sendErr = e // a guard drop reports EPERM to the sender
			}
		}
		ch <- sendErr
	}()
	return <-ch
}

// observer counts UDP frames arriving at the LAN side (netdev ingress on
// halvo-mvp1 in halvo-lan) by destination port and, for spoofing, by source.
type observer struct{ t *testing.T }

func (o observer) reset(ports []int) {
	o.t.Helper()
	var b strings.Builder
	b.WriteString("table netdev halvo_obs {}\ndelete table netdev halvo_obs\ntable netdev halvo_obs {\n\tchain ingress {\n\t\ttype filter hook ingress device \"" + mvPeer + "\" priority filter; policy accept;\n")
	b.WriteString("\t\tip saddr 192.168.77.200 udp dport 40030 counter\n")
	for _, p := range ports {
		fmt.Fprintf(&b, "\t\tudp dport %d counter\n", p)
	}
	b.WriteString("\t}\n}\n")
	f := filepath.Join(o.t.TempDir(), "obs.nft")
	if err := os.WriteFile(f, []byte(b.String()), 0o600); err != nil {
		o.t.Fatal(err)
	}
	sh(o.t, "ip", "netns", "exec", mvLAN, "nft", "-f", f)
}

// seen returns the packet count of a rule ("udp dport N" or the spoof rule).
func (o observer) seen(match string) int {
	o.t.Helper()
	out := sh(o.t, "ip", "netns", "exec", mvLAN, "nft", "list", "table", "netdev", "halvo_obs")
	for line := range strings.SplitSeq(out, "\n") {
		line = strings.TrimSpace(line)
		if rest, ok := strings.CutPrefix(line, match+" counter packets "); ok {
			n, _ := strconv.Atoi(strings.Fields(rest)[0])
			return n
		}
	}
	o.t.Fatalf("no counter %q in:\n%s", match, out)
	return 0
}

// SPEC-0013 AC-02 (D22–D24, D27(4), D29, D32(2)) on a veth parent with a
// gateway netns, as root, with the real Docker, nft and kernel.
// AC: SPEC-0013 AC-02
func TestRootMacvlanGuard(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Fatal("halvo_root tests must run as root")
	}
	for _, tool := range []string{"nft", "nsenter", "ip"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Fatalf("%s is required", tool)
		}
	}
	ports := newPortNode(t) // Docker, the test-server image, the bridge guard
	r := ports.r
	mvTopology(t, r)
	t.Cleanup(func() {
		mvCleanup(t, r)
		mvVerifyClean(t, r)
	})
	n := &mvNode{t: t, r: r, q: &quarantines{}, fail: &atomic.Bool{}, stateDir: t.TempDir(), panel: 18443, ports: ports}
	const hostPort, panelOther, lbPort, bPort = "18101", "18444", "25575", "25576"
	listenIn(t, "", "10.98.7.1:"+hostPort)
	listenIn(t, "", "192.168.77.10:"+hostPort)
	listenIn(t, mvLAN, "192.168.77.5:18443")
	listenIn(t, mvLAN, "192.168.77.5:"+panelOther)
	listenIn(t, mvLAN, "169.254.169.254:80")
	listenIn(t, mvLAN, "203.0.113.10:8080")

	// Negative 2 (T-P04): without --macvlan-parent nothing is created.
	off := n.manager("")
	if _, err := off.Prepare(t.Context(), ids.New(ids.Server), mvNet(mvAddrA), nil); !errors.Is(err, macvlan.ErrUnavailable) {
		t.Fatalf("without the flag: %v", err)
	}
	if nw, _ := r.MacvlanNetwork(t.Context()); nw != nil {
		t.Fatal("network created without the flag")
	}

	// D28: the pool is installed when it arrives, before any start (D23).
	m := n.manager(mvParent)
	if out := sh(t, "nft", "list", "table", macvlan.ParentFamily, macvlan.ParentTable); !strings.Contains(out, `hook egress device "`+mvParent+`"`) {
		t.Fatalf("parent filter:\n%s", out)
	}
	a := n.server(m, mvAddrA)
	b := n.server(m, mvAddrB)
	b.do(t, "listen "+bPort, "listen ok")
	a.do(t, "listen "+lbPort, "listen ok")
	// The routed pool-to-pool path: the LAN gateway routes A ⇄ B (D29).
	nsenter(t, a.pid, "ip", "route", "add", mvAddrB+"/32", "via", "192.168.77.1")
	nsenter(t, b.pid, "ip", "route", "add", mvAddrA+"/32", "via", "192.168.77.1")

	blocked := map[string]string{
		"host address via the gateway": "10.98.7.1:" + hostPort,
		"panel port":                   "192.168.77.5:18443",
		"metadata":                     "169.254.169.254:80",
		"server B via the gateway":     mvAddrB + ":" + bPort,
	}
	open := map[string]string{
		"internet-like":          "203.0.113.10:8080",
		"panel host, other port": "192.168.77.5:" + panelOther,
		"loopback (RCON)":        "127.0.0.1:" + lbPort,
		"own address":            mvAddrA + ":" + lbPort,
		"embedded DNS":           "127.0.0.11:53",
	}
	expectBlocked := func(phase string) {
		t.Helper()
		for name, ap := range blocked {
			if a.dial(t, ap) {
				t.Errorf("%s: %s (%s) reachable", phase, name, ap)
			}
		}
		if !a.dial(t, "203.0.113.10:8080") {
			t.Errorf("%s: internet-like target unreachable", phase)
		}
	}
	saveParent := sh(t, "nft", "list", "table", macvlan.ParentFamily, macvlan.ParentTable)
	saveGuard := nsenter(t, a.sandboxPid, "nft", "list", "table", macvlan.GuardFamily, macvlan.GuardTable)
	saveGuardB := nsenter(t, b.sandboxPid, "nft", "list", "table", macvlan.GuardFamily, macvlan.GuardTable)
	restore := func(table, script string, pid int) {
		t.Helper()
		f := filepath.Join(t.TempDir(), "ruleset.nft")
		if err := os.WriteFile(f, []byte(script), 0o600); err != nil {
			t.Fatal(err)
		}
		if pid == 0 {
			sh(t, "nft", "-f", f)
		} else {
			nsenter(t, pid, "nft", "-f", f)
		}
	}

	t.Run("both layers", func(t *testing.T) {
		expectBlocked("both layers")
		if a.dial(t, "192.168.77.10:"+hostPort) {
			t.Error("the host's parent address is reachable")
		}
		for name, ap := range open {
			if !a.dial(t, ap) {
				t.Errorf("%s (%s) unreachable", name, ap)
			}
		}
	})
	t.Run("guard alone", func(t *testing.T) {
		sh(t, "nft", "delete", "table", macvlan.ParentFamily, macvlan.ParentTable)
		expectBlocked("guard alone")
		restore(macvlan.ParentTable, saveParent, 0)
	})
	t.Run("parent filter alone", func(t *testing.T) {
		nsenter(t, a.sandboxPid, "nft", "delete", "table", macvlan.GuardFamily, macvlan.GuardTable)
		expectBlocked("parent filter alone")
		restore(macvlan.GuardTable, saveGuard, a.sandboxPid)
	})
	t.Run("positive control without either layer", func(t *testing.T) {
		// B's own guard drops its answer to A (another pool address), so
		// both guards and the parent filter go for the control.
		nsenter(t, a.sandboxPid, "nft", "delete", "table", macvlan.GuardFamily, macvlan.GuardTable)
		nsenter(t, b.sandboxPid, "nft", "delete", "table", macvlan.GuardFamily, macvlan.GuardTable)
		sh(t, "nft", "delete", "table", macvlan.ParentFamily, macvlan.ParentTable)
		for name, ap := range blocked {
			if !a.dial(t, ap) {
				t.Errorf("%s (%s) unreachable without the layers: the topology does not prove the drop", name, ap)
			}
		}
		restore(macvlan.ParentTable, saveParent, 0)
		restore(macvlan.GuardTable, saveGuard, a.sandboxPid)
		restore(macvlan.GuardTable, saveGuardB, b.sandboxPid)
		m.Tick(t.Context())
		if q := n.q.list(); len(q) != 0 {
			t.Fatalf("restored tables quarantined %v", q)
		}
	})
	// D33 (review F1) and anti-spoof (D24, review F4): datagrams sent from
	// inside A's netns, counted on the LAN side, with both layers, each
	// layer alone and (positive control) neither.
	type lanCase struct {
		name, local, dst, match string
		transparent             bool
	}
	cases := []lanCase{
		{"limited broadcast", mvAddrA + ":0", "255.255.255.255:40001", "udp dport 40001", false},
		{"subnet broadcast", mvAddrA + ":0", "192.168.77.255:40002", "udp dport 40002", false},
		{"rogue DHCP offer", mvAddrA + ":67", "255.255.255.255:68", "udp dport 68", false},
		{"mDNS multicast", mvAddrA + ":0", "224.0.0.251:5353", "udp dport 5353", false},
		{"LLMNR multicast", mvAddrA + ":0", "224.0.0.252:5355", "udp dport 5355", false},
		{"DHCP server port 67", mvAddrA + ":67", "192.168.77.5:40020", "udp dport 40020", false},
		{"DHCP client port 68", mvAddrA + ":68", "192.168.77.5:40021", "udp dport 40021", false},
		{"NetBIOS name port 137", mvAddrA + ":137", "192.168.77.5:40022", "udp dport 40022", false},
		{"NetBIOS datagram port 138", mvAddrA + ":138", "192.168.77.5:40023", "udp dport 40023", false},
		{"mDNS port 5353", mvAddrA + ":5353", "192.168.77.5:40024", "udp dport 40024", false},
		{"LLMNR port 5355", mvAddrA + ":5355", "192.168.77.5:40025", "udp dport 40025", false},
		{"panel port over UDP", mvAddrA + ":0", "192.168.77.5:18443", "udp dport 18443", false},
	}
	spoof := lanCase{"spoofed source", "192.168.77.200:0", "192.168.77.5:40030", "ip saddr 192.168.77.200 udp dport 40030", true}
	unicast := lanCase{"unicast", mvAddrA + ":0", "192.168.77.5:40010", "udp dport 40010", false}
	obsPorts := []int{40001, 40002, 68, 5353, 5355, 40020, 40021, 40022, 40023, 40024, 40025, 18443, 40010}
	obs := observer{t}
	probe := func(phase string, want map[string]bool) {
		t.Helper()
		obs.reset(obsPorts)
		for _, c := range append(append(slices.Clone(cases), spoof), unicast) {
			_ = sendUDP(t, a.sandboxPid, c.local, c.dst, c.transparent)
		}
		// Every datagram was sent before the unicast one, which always
		// arrives: once it is counted, the others had their chance.
		waitUntil(t, func() bool { return obs.seen(unicast.match) > 0 })
		for _, c := range append(append(slices.Clone(cases), spoof), unicast) {
			arrived := obs.seen(c.match) > 0
			if arrived != want[c.name] {
				t.Errorf("%s: %s arrived %v, want %v", phase, c.name, arrived, want[c.name])
			}
		}
	}
	only := func(names ...string) map[string]bool {
		w := map[string]bool{}
		for _, n := range names {
			w[n] = true
		}
		return w
	}
	t.Run("D33 LAN services and anti-spoof", func(t *testing.T) {
		probe("both layers", only("unicast"))
		sh(t, "nft", "delete", "table", macvlan.ParentFamily, macvlan.ParentTable)
		probe("guard alone", only("unicast"))
		restore(macvlan.ParentTable, saveParent, 0)
		nsenter(t, a.sandboxPid, "nft", "delete", "table", macvlan.GuardFamily, macvlan.GuardTable)
		// The spoofed source is outside ip_range and the LAN host is not a
		// protected destination: only the guard stops it (D24).
		probe("parent filter alone", only("unicast", "spoofed source"))
		sh(t, "nft", "delete", "table", macvlan.ParentFamily, macvlan.ParentTable)
		all := only("unicast", "spoofed source")
		for _, c := range cases {
			all[c.name] = true
		}
		probe("positive control without either layer", all)
		restore(macvlan.ParentTable, saveParent, 0)
		restore(macvlan.GuardTable, saveGuard, a.sandboxPid)
		m.Tick(t.Context())
		if q := n.q.list(); len(q) != 0 {
			t.Fatalf("restored tables quarantined %v", q)
		}
	})
	t.Run("IPv6 off, no SLAAC or RA", func(t *testing.T) {
		if out := nsenter(t, a.sandboxPid, "ip", "-6", "addr", "show"); strings.TrimSpace(out) != "" {
			t.Errorf("IPv6 addresses in the sandbox netns:\n%s", out)
		}
		for _, key := range []string{"net.ipv6.conf.all.disable_ipv6", "net.ipv6.conf.eth0.disable_ipv6", "net.ipv6.conf.default.disable_ipv6"} {
			if v := strings.TrimSpace(nsenter(t, a.sandboxPid, "sysctl", "-n", key)); v != "1" {
				t.Errorf("%s = %s", key, v)
			}
		}
		for _, key := range []string{"net.ipv6.conf.all.accept_ra", "net.ipv6.conf.all.autoconf"} {
			if v := strings.TrimSpace(nsenter(t, a.sandboxPid, "sysctl", "-n", key)); v != "0" {
				t.Errorf("%s = %s", key, v)
			}
		}
	})
	t.Run("no capability to change the guard", func(t *testing.T) {
		out := sh(t, "docker", "exec", macvlan.SandboxPrefix+a.serverID, "/halvod", "probe-eperm")
		for _, want := range []string{"raw EPERM", "packet EPERM", "transparent EPERM", "addr EPERM", "nft EPERM"} {
			if !strings.Contains(out, want) {
				t.Errorf("want %q in:\n%s", want, out)
			}
		}
	})
	t.Run("host address change", func(t *testing.T) {
		sh(t, "ip", "addr", "add", "10.98.7.2/32", "dev", mvDummy)
		listenIn(t, "", "10.98.7.2:"+hostPort)
		notified := make(chan struct{}, 1)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		if err := macvlan.WatchAddresses(ctx, func() {
			select {
			case notified <- struct{}{}:
			default:
			}
		}); err != nil {
			t.Fatal(err)
		}
		sh(t, "ip", "addr", "add", "10.98.7.3/32", "dev", mvDummy)
		select {
		case <-notified:
		case <-time.After(5 * time.Second):
			t.Fatal("no netlink notification for a new host address")
		}
		obs := observer{t}
		// D8: while the guard is rewritten the server is fenced: the fence
		// table is in its netns and nothing but loopback leaves; after the
		// guard verified the fence is gone and traffic flows again.
		obs.reset([]int{40041, 40042})
		// The probe runs at the tick's first guard rewrite: every affected
		// server (A and B) is fenced before any guard is rewritten, and each
		// fence goes only after its own guard verified.
		var fenced string
		var first sync.Once
		hook := func() {
			first.Do(func() {
				fenced, _ = run("nsenter", "--net=/proc/"+strconv.Itoa(a.sandboxPid)+"/ns/net", "nft", "list", "table", macvlan.GuardFamily, macvlan.FenceTable)
				_ = sendUDP(t, a.sandboxPid, mvAddrA+":0", "192.168.77.5:40041", false)
			})
		}
		n.onGuard.Store(&hook)
		m.Tick(t.Context())
		n.onGuard.Store(nil)
		if q := n.q.list(); len(q) != 0 {
			t.Fatalf("a verified update quarantined %v", q)
		}
		if !strings.Contains(fenced, "policy drop") {
			t.Errorf("no fence while the guard was rewritten:\n%s", fenced)
		}
		if out, err := run("nsenter", "--net=/proc/"+strconv.Itoa(a.sandboxPid)+"/ns/net", "nft", "list", "table", macvlan.GuardFamily, macvlan.FenceTable); err == nil {
			t.Errorf("fence kept after the guard verified:\n%s", out)
		}
		_ = sendUDP(t, a.sandboxPid, mvAddrA+":0", "192.168.77.5:40042", false)
		waitUntil(t, func() bool { return obs.seen("udp dport 40042") > 0 })
		if obs.seen("udp dport 40041") != 0 {
			t.Error("traffic left a fenced server during the rewrite")
		}
		if a.dial(t, "10.98.7.2:"+hostPort) {
			t.Error("the new host address is reachable")
		}
		if out := nsenter(t, a.sandboxPid, "nft", "list", "table", macvlan.GuardFamily, macvlan.GuardTable); !strings.Contains(out, "10.98.7.2") {
			t.Errorf("guard not updated:\n%s", out)
		}
		// An update that cannot be verified keeps the fence and quarantines
		// (D8).
		n.fail.Store(true)
		sh(t, "ip", "addr", "add", "10.98.7.4/32", "dev", mvDummy)
		m.Tick(t.Context())
		n.fail.Store(false)
		if q := n.q.list(); !slices.Contains(q, a.serverID) || !slices.Contains(q, b.serverID) {
			t.Fatalf("failed update quarantined %v", q)
		}
		if out := nsenter(t, a.sandboxPid, "nft", "list", "table", macvlan.GuardFamily, macvlan.FenceTable); !strings.Contains(out, "policy drop") {
			t.Errorf("fence lifted although the guard did not verify:\n%s", out)
		}
	})
	n.stop(m, a)
	n.stop(m, b)

	t.Run("host-side tampering quarantines", func(t *testing.T) {
		n.q.reset()
		c := n.server(m, "192.168.77.132")
		c.do(t, "listen 25577", "listen ok")
		nsenter(t, c.sandboxPid, "nft", "flush", "chain", macvlan.GuardFamily, macvlan.GuardTable, "output")
		m.Tick(t.Context())
		if q := n.q.list(); !slices.Equal(q, []string{c.serverID}) {
			t.Fatalf("guard tamper: %v", q)
		}
		// D33 (review F3): the interface is down at once, before any stop;
		// the server keeps only its loopback.
		if out := nsenter(t, c.sandboxPid, "ip", "-o", "link", "show", "eth0"); strings.Contains(out, ",UP") || strings.Contains(out, "<UP") {
			t.Errorf("eth0 still up after the quarantine: %s", out)
		}
		if c.dial(t, "203.0.113.10:8080") {
			t.Error("a quarantined server still reaches the LAN")
		}
		if !c.dial(t, "127.0.0.1:25577") {
			t.Error("loopback lost by the quarantine")
		}
		n.stop(m, c)
		d := n.server(m, "192.168.77.133")
		e := n.server(m, "192.168.77.134")
		sh(t, "nft", "delete", "table", macvlan.ParentFamily, macvlan.ParentTable)
		m.Tick(t.Context())
		waitUntil(t, func() bool {
			q := n.q.list()
			return slices.Contains(q, d.serverID) && slices.Contains(q, e.serverID)
		})
		if _, err := run("nft", "list", "table", macvlan.ParentFamily, macvlan.ParentTable); err != nil {
			t.Fatal("parent filter not written again")
		}
		n.stop(m, d)
		n.stop(m, e)
	})
	t.Run("daemon restart re-verifies, sandbox kill quarantines", func(t *testing.T) {
		s := n.server(m, "192.168.77.135")
		// The restarted daemon reports to its own collector.
		restarted := &quarantines{}
		previous := n.q
		n.q = restarted
		m2 := n.manager(mvParent)
		n.q = previous
		if err := m2.Reattach(t.Context(), s.serverID, mvNet(s.addr), s.sandbox, s.pid); err != nil {
			t.Fatalf("reattach: %v", err)
		}
		m2.Tick(t.Context())
		if q := restarted.list(); len(q) != 0 {
			t.Fatalf("reattached server quarantined: %v", q)
		}
		sh(t, "docker", "kill", macvlan.SandboxPrefix+s.serverID)
		waitUntil(t, func() bool { return slices.Contains(restarted.list(), s.serverID) })
		n.stop(m2, s)
		m.Release(s.serverID) // the instance before the "restart" forgets it too
		// A guard changed while the daemon was down fails the reattach.
		s = n.server(m2, "192.168.77.136")
		nsenter(t, s.sandboxPid, "nft", "delete", "rule", macvlan.GuardFamily, macvlan.GuardTable, "output", "handle", guardHandle(t, s.sandboxPid))
		m3 := n.manager(mvParent)
		if err := m3.Reattach(t.Context(), s.serverID, mvNet(s.addr), s.sandbox, s.pid); !errors.Is(err, macvlan.ErrGuardFailed) {
			t.Fatalf("tampered guard reattached: %v", err)
		}
		n.stop(m3, s)
	})
	t.Run("restarted sandbox is detected before the server starts", func(t *testing.T) {
		spec := dockerSpec()
		spec.Network = mvNet("192.168.77.137")
		sandbox, err := m.Prepare(t.Context(), spec.GetServerId(), spec.GetNetwork(), nil)
		if err != nil {
			t.Fatal(err)
		}
		sh(t, "docker", "restart", "-t", "1", macvlan.SandboxPrefix+spec.GetServerId())
		if err = m.Created(t.Context(), spec.GetServerId(), sandbox); !errors.Is(err, macvlan.ErrGuardFailed) {
			t.Fatalf("restarted sandbox accepted: %v", err)
		}
		m.Release(spec.GetServerId())
	})
	t.Run("pidfd race fails closed", func(t *testing.T) {
		for _, at := range []int{1, 2} {
			cmd := exec.CommandContext(t.Context(), "sleep", "60")
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			calls := 0
			_, err := macvlan.HostNamespaces{}.Open(cmd.Process.Pid, func() error {
				calls++
				if calls == at {
					_ = cmd.Process.Kill()
					_, _ = cmd.Process.Wait()
				}
				return nil
			})
			if !errors.Is(err, macvlan.ErrGuardFailed) {
				t.Fatalf("exit at check %d: %v", at, err)
			}
		}
	})
	t.Run("deviating network fails closed", func(t *testing.T) {
		m.SetPool(t.Context(), nil)
		if nw, _ := r.MacvlanNetwork(t.Context()); nw != nil {
			t.Fatal("unused network kept after the pool was removed")
		}
		sh(t, "docker", "network", "create", "-d", "macvlan", "-o", "parent="+mvParent, "-o", "macvlan_mode=bridge", "--subnet", "192.168.77.0/24", "--gateway", "192.168.77.1", macvlan.NetworkName)
		m4 := n.unstarted(mvParent)
		if err := m4.Start(t.Context()); !errors.Is(err, macvlan.ErrGuardFailed) {
			t.Fatalf("start with a deviating network: %v", err)
		}
		if _, err := m4.Prepare(t.Context(), ids.New(ids.Server), mvNet("192.168.77.138"), nil); !errors.Is(err, macvlan.ErrGuardFailed) {
			t.Fatalf("deviating network adopted: %v", err)
		}
		sh(t, "docker", "network", "rm", macvlan.NetworkName)
		m4.SetPool(t.Context(), nil)
	})
}

func guardHandle(t *testing.T, pid int) string {
	t.Helper()
	out := nsenter(t, pid, "nft", "-a", "list", "chain", macvlan.GuardFamily, macvlan.GuardTable, "output")
	for line := range strings.SplitSeq(out, "\n") {
		if strings.Contains(line, "169.254.0.0/16") {
			if _, h, ok := strings.Cut(line, "# handle "); ok {
				return strings.TrimSpace(h)
			}
		}
	}
	t.Fatalf("no handle in:\n%s", out)
	return ""
}

func waitUntil(t *testing.T, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatal("condition not reached")
		}
		time.Sleep(50 * time.Millisecond) //nolint:forbidigo // waits on the real Docker daemon, kernel or processes (halvo_root VM test)
	}
}

func lastServerEvent(t *testing.T, db *store.Store, id string) *daemonv1.ServerStateChanged {
	t.Helper()
	events, err := db.Events(context.Background(), 0, 100000)
	if err != nil {
		t.Fatal(err)
	}
	for i := len(events) - 1; i >= 0; i-- {
		if events[i].GetServerId() == id {
			return events[i]
		}
	}
	return nil
}

func serverState(t *testing.T, db *store.Store, id string) daemonv1.ServerState {
	t.Helper()
	servers, err := db.Servers(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range servers {
		if s.ID == id {
			return s.State
		}
	}
	return daemonv1.ServerState_SERVER_STATE_UNSPECIFIED
}

// SPEC-0013 D4, D6, D7, D22, D32(1) through the server actor with the real
// Docker: the guard is verified in the sandbox netns while no server
// process exists (a blocking hook at macvlan:guarded), the server runs in
// the guarded netns, a guard quarantine stops it with
// EXIT_REASON_NETWORK_GUARD_FAILED, a daemon restart re-verifies it before
// it is reported running, and a deviation made while the daemon was down
// kills it with the same reason.
func TestRootMacvlanActor(t *testing.T) {
	n := newEggNode(t)
	n.m.Close()
	mvTopology(t, n.r)
	t.Cleanup(func() {
		mvCleanup(t, n.r)
		mvVerifyClean(t, n.r)
	})
	listenIn(t, "", "10.98.7.1:18101")
	listenIn(t, mvLAN, "203.0.113.10:8080")
	node := &mvNode{t: t, r: n.r, q: &quarantines{}, fail: &atomic.Bool{}, stateDir: t.TempDir(), panel: 18443}
	spec := eggServerSpec("echo ok\n", nil)
	spec.Network = mvNet("192.168.77.140")
	id := spec.GetServerId()
	var hookMu sync.Mutex
	var hookErr error
	guarded := 0
	daemon := func() (*macvlan.Manager, *server.Manager) {
		mv := node.manager(mvParent)
		o := n.o
		o.Macvlan = mv
		o.Hook = func(point string, _ *store.Command) error {
			if point != "macvlan:guarded" {
				return nil
			}
			hookMu.Lock()
			defer hookMu.Unlock()
			guarded++
			st, err := n.r.InspectSandbox(context.Background(), macvlan.SandboxPrefix+id)
			if err != nil || st == nil || !st.Running {
				hookErr = errors.Join(hookErr, fmt.Errorf("no running sandbox at the guarded point: %w", err))
				return nil
			}
			out, err := exec.CommandContext(context.Background(), "nsenter", "--net=/proc/"+strconv.Itoa(st.Pid)+"/ns/net", "nft", "list", "table", macvlan.GuardFamily, macvlan.GuardTable).CombinedOutput() //nolint:gosec // test
			if err != nil || !strings.Contains(string(out), "ip saddr != 192.168.77.140 drop") {
				hookErr = errors.Join(hookErr, fmt.Errorf("guard not installed before the server: %w %s", err, out))
			}
			if c, _ := n.r.Find(context.Background(), id); c != nil && c.Running {
				hookErr = errors.Join(hookErr, errors.New("the server runs before its guard verified"))
			}
			return nil
		}
		m, err := server.New(context.Background(), o)
		if err != nil {
			t.Fatal(err)
		}
		mv.SetQuarantine(func(id string) { node.q.add(id); m.QuarantineNetwork(id) })
		n.m = m
		return mv, m
	}
	mv, m := daemon()
	if got := n.wait(n.submit(spec, cmd("create", id, 1, false)), 3*time.Minute); got.ErrorCode != "" {
		t.Fatal(got)
	}
	start := func() {
		t.Helper()
		if got := n.wait(n.submit(spec, cmd("start", id, 1, false)), 2*time.Minute); got.ErrorCode != "" {
			t.Fatalf("start: %+v", got)
		}
	}
	start()
	hookMu.Lock()
	if guarded != 1 || hookErr != nil {
		t.Fatalf("guarded hook %d: %v", guarded, hookErr)
	}
	hookMu.Unlock()
	c, err := n.r.Find(t.Context(), id)
	if err != nil || c == nil || !c.Running {
		t.Fatalf("server container: %+v %v", c, err)
	}
	st, _ := n.r.InspectSandbox(t.Context(), macvlan.SandboxPrefix+id)
	if st == nil || c.NetworkContainer != st.ID {
		t.Fatalf("server joined %q, sandbox %+v", c.NetworkContainer, st)
	}
	if got := n.console(id, "dial 203.0.113.10:8080", "dial "); got != "dial ok" {
		t.Fatalf("internet-like target: %q", got)
	}
	if got := n.console(id, "dial 10.98.7.1:18101", "dial "); got == "dial ok" {
		t.Fatal("host address reachable from the server")
	}

	// A guard quarantine (host-side tampering) stops the server (D6).
	sh(t, "nsenter", "--net=/proc/"+strconv.Itoa(st.Pid)+"/ns/net", "nft", "flush", "chain", macvlan.GuardFamily, macvlan.GuardTable, "output")
	mv.Tick(t.Context())
	waitUntil(t, func() bool { return serverState(t, n.db, id) == daemonv1.ServerState_SERVER_STATE_OFFLINE })
	if e := lastServerEvent(t, n.db, id); e.GetExitReason() != daemonv1.ExitReason_EXIT_REASON_NETWORK_GUARD_FAILED {
		t.Fatalf("quarantine event %v", e)
	}
	waitUntil(t, func() bool { s, _ := n.r.InspectSandbox(t.Context(), macvlan.SandboxPrefix+id); return s == nil })

	// A daemon restart re-verifies a running server (D7).
	start()
	m.Close()
	mv, m = daemon()
	if got := n.console(id, "dial 203.0.113.10:8080", "dial "); got != "dial ok" {
		t.Fatalf("after the restart: %q", got)
	}
	st, _ = n.r.InspectSandbox(t.Context(), macvlan.SandboxPrefix+id)
	if st == nil || serverState(t, n.db, id) != daemonv1.ServerState_SERVER_STATE_RUNNING {
		t.Fatal("server not running after the restart")
	}
	// The restarted manager holds a verified box for the same sandbox.
	if err = mv.Created(t.Context(), id, st.ID); err != nil {
		t.Fatalf("not reattached: %v", err)
	}
	node.q.reset()
	mv.Tick(t.Context())
	if q := node.q.list(); len(q) != 0 {
		t.Fatalf("reattached server quarantined: %v", q)
	}
	if got := n.console(id, "dial 203.0.113.10:8080", "dial "); got != "dial ok" {
		t.Fatalf("after reattach: %q", got)
	}

	// A deviation made while the daemon was down kills it before it is
	// reported running.
	m.Close()
	st, _ = n.r.InspectSandbox(t.Context(), macvlan.SandboxPrefix+id)
	sh(t, "nsenter", "--net=/proc/"+strconv.Itoa(st.Pid)+"/ns/net", "nft", "delete", "rule", macvlan.GuardFamily, macvlan.GuardTable, "output", "handle", guardHandle(t, st.Pid))
	_, m = daemon()
	waitUntil(t, func() bool { return serverState(t, n.db, id) == daemonv1.ServerState_SERVER_STATE_OFFLINE })
	if e := lastServerEvent(t, n.db, id); e.GetExitReason() != daemonv1.ExitReason_EXIT_REASON_NETWORK_GUARD_FAILED {
		t.Fatalf("reattach failure event %v", e)
	}
	if c, _ := n.r.Find(t.Context(), id); c != nil && c.Running {
		t.Fatal("the unverified server still runs")
	}
	m.Close()
}
