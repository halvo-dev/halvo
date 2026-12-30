//go:build linux && halvo_rootless

package platform

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/idmap"
	"github.com/halvo/halvo/internal/daemon/image"
	"github.com/halvo/halvo/internal/daemon/mounts"
	"github.com/halvo/halvo/internal/daemon/network"
	"github.com/halvo/halvo/internal/daemon/platform/config"
	"github.com/halvo/halvo/internal/daemon/quota"
	"github.com/halvo/halvo/internal/daemon/resources"
	"github.com/halvo/halvo/internal/daemon/runtime"
	"github.com/halvo/halvo/internal/daemon/runtime/docker"
	"github.com/halvo/halvo/internal/shared/ids"
)

// These tests need root, a rootless Docker of the user halvo-docker as
// node.sh sets it up, and the image alpine:3 in it. test/install/rootless.sh
// provides them in a container.

const realImage = "docker.io/library/alpine:3"

type realNode struct {
	t        *testing.T
	c        config.Config
	rootless *rootlessDocker
	rt       *docker.Runtime
	host     *kitDocker
	policy   runtime.Policy
}

func newRealNode(t *testing.T) *realNode {
	t.Helper()
	if os.Geteuid() != 0 {
		t.Fatal("these tests need root")
	}
	socket := os.Getenv("HALVO_ROOTLESS_DOCKER")
	if socket == "" {
		t.Fatal("HALVO_ROOTLESS_DOCKER is not set, for example unix:///run/user/995/docker.sock")
	}
	c, err := config.Parse([]string{"doctor", "--docker-mode=rootless", "--docker-host=" + socket, "--state-dir", t.TempDir(), "--servers-dir", filepath.Join(t.TempDir(), "servers")})
	if err != nil {
		t.Fatal(err)
	}
	n := &realNode{t: t, c: c}
	if n.rootless, err = newRootless(c, true); err != nil {
		t.Fatal(err)
	}
	n.host = n.rootless.host.(*kitDocker)
	if n.policy, err = runtime.NewPolicy([]string{realImage}, image.DefaultPrefixes()); err != nil {
		t.Fatal(err)
	}
	n.rt, err = docker.New(t.Context(), docker.Config{Host: c.DockerHost, Rootless: n.rootless.adapter(), UID: c.UID, GID: c.GID, Policy: n.policy, LogMaxSize: "1m", LogMaxFile: 2})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = n.rt.Close() })
	return n
}

func taskName() string { return "halvo-" + ids.New(ids.Server) + "-install-" + ids.New(ids.Command) }

// docker runs the client of Docker against the rootless one.
func (n *realNode) docker(args ...string) (string, error) {
	n.t.Helper()
	ctx, cancel := context.WithTimeout(n.t.Context(), time.Minute)
	defer cancel()
	out, err := command(ctx, append([]string{"docker", "--host", n.c.DockerHost}, args...)...).CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

func (n *realNode) must(out string, err error) string {
	n.t.Helper()
	if err != nil {
		n.t.Fatalf("%v: %s", err, out)
	}
	return out
}

func (n *realNode) sh(name string, args ...string) string {
	n.t.Helper()
	out, err := command(n.t.Context(), append([]string{name}, args...)...).CombinedOutput()
	return n.must(strings.TrimSpace(string(out)), err)
}

// command is a fixed command of a test.
func command(ctx context.Context, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, "env")
	cmd.Args = append(cmd.Args, args...)
	return cmd
}

// after runs a command at the end of a test.
func (n *realNode) after(name string, args ...string) {
	n.t.Helper()
	if out, err := command(context.WithoutCancel(n.t.Context()), append([]string{name}, args...)...).CombinedOutput(); err != nil {
		n.t.Errorf("%s %v: %v: %s", name, args, err, out)
	}
}

// restart restarts the rootless Docker with these settings for RootlessKit and
// waits until it answers.
func (n *realNode) restart(env ...string) {
	n.t.Helper()
	p, err := findRootless(n.t.Context(), n.host.socket)
	if err != nil {
		n.t.Fatal(err)
	}
	uid := p.uid
	_ = p.Close()
	manager := fmt.Sprintf("--machine=%d@", uid)
	again := func() (string, error) {
		// Without the reset systemd stops after three restarts in a minute.
		out, err := command(context.WithoutCancel(n.t.Context()), "sh", "-c", `systemctl --user "$1" reset-failed docker.service && systemctl --user "$1" restart docker.service`, "sh", manager).CombinedOutput()
		return string(out), err
	}
	n.sh("systemctl", append([]string{"--user", manager, "set-environment", "HALVO_TEST=1"}, env...)...)
	n.t.Cleanup(func() {
		names := []string{"--user", manager, "unset-environment"}
		for _, e := range env {
			name, _, _ := strings.Cut(e, "=")
			names = append(names, name)
		}
		n.after("systemctl", append(names, "HALVO_TEST")...)
		if len(env) > 0 {
			if out, err := again(); err != nil {
				n.t.Errorf("%v: %s", err, out)
			}
		}
	})
	n.must(again()) // Type=notify: Docker answers when it returns
}

// guard is the guard of a daemon on this node.
func (n *realNode) guard() (*network.Guard, network.Config) {
	c := guardConfig(n.c.BridgeIPv4, n.c.BridgeIPv6, 8443)
	g := n.rootless.guard(n.rt, c, n.c.StateDir, slog.New(slog.DiscardHandler))
	g.PanelKnown = true
	return g, c
}

// protect writes the firewall, without which no container starts.
func (n *realNode) protect() *network.Guard {
	n.t.Helper()
	guard, _ := n.guard()
	if _, _, err := guard.Start(n.t.Context(), ""); err != nil {
		n.t.Fatal(err)
	}
	return guard
}

// listen accepts connections until the test ends.
func listen(t *testing.T, address string) netip.AddrPort {
	t.Helper()
	l, err := new(net.ListenConfig).Listen(t.Context(), "tcp", address)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			_ = c.Close()
		}
	}()
	return netip.MustParseAddrPort(l.Addr().String())
}

// reaches reports whether a container on the bridge of the servers can open a
// connection.
func (n *realNode) reaches(to netip.AddrPort) bool {
	n.t.Helper()
	out, err := n.docker("run", "--rm", "--network", network.NetworkName, "--user", "988:988", "--cap-drop", "ALL", realImage, "sh", "-c", fmt.Sprintf("nc -z -w 2 %s %d && echo open || echo closed", to.Addr(), to.Port()))
	switch n.must(out, err) {
	case "open":
		return true
	case "closed":
		return false
	}
	n.t.Fatalf("unexpected answer %q", out)
	return false
}

func cgroupOf(pid string) string { return "/proc/" + pid + "/cgroup" }

func limitFile(dir, name string) string { return filepath.Join(dir, name) }

// The conditions are read from the kernel and proven, and the ID mapping is the
// one of the running containers.
//
// Task: TASK-0585 AC-02
func TestRealRootlessConditions(t *testing.T) {
	n := newRealNode(t)
	if err := n.rootless.require(t.Context(), n.rt); err != nil {
		t.Fatal(err)
	}
	var root *rootlessDocker
	if err := root.require(t.Context(), n.rt); !errors.Is(err, errRootlessDocker) {
		t.Errorf("without --docker-mode rootless: %v", err)
	}
	m, err := n.rootless.mapping(t.Context(), n.rt, n.c)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []idmap.IDs{{UID: 0, GID: 0}, {UID: 1, GID: 1}, {UID: 988, GID: 988}} {
		want, err := m.HostIDs(id)
		if err != nil {
			t.Fatal(err)
		}
		name := n.must(n.docker("run", "-d", "--rm", "--user", fmt.Sprintf("%d:%d", id.UID, id.GID), realImage, "sleep", "60"))
		pid := n.must(n.docker("inspect", "-f", "{{.State.Pid}}", name))
		var st unix.Stat_t
		if err := unix.Stat("/proc/"+pid, &st); err != nil {
			t.Fatal(err)
		}
		if int(st.Uid) != want.UID || int(st.Gid) != want.GID || st.Uid == 0 {
			t.Errorf("container %v is %d:%d on this machine, want %v", id, st.Uid, st.Gid, want)
		}
		n.must(n.docker("rm", "-f", name))
	}
	facts, err := n.rootless.facts(t.Context(), hostFacts{Burst: true})
	if err != nil || !facts.ControllersKnown || !strings.Contains(" "+strings.Join(facts.Controllers, " ")+" ", " cpu ") || !facts.Burst {
		t.Errorf("%+v, %v", facts, err)
	}
	if check, ok := n.rootless.clientAddressCheck(t.Context(), n.rt); !ok || check.Status != "ok" {
		t.Errorf("%+v", check)
	}
}

// An ID of the containers that belongs to somebody on the machine is refused.
//
// Task: TASK-0585 AC-01
func TestAttackRealRootlessSharedIDs(t *testing.T) {
	n := newRealNode(t)
	m, err := n.rootless.mapping(t.Context(), n.rt, n.c)
	if err != nil {
		t.Fatal(err)
	}
	n.sh("groupadd", "-g", strconv.Itoa(m.GIDBase+5), "r585group")
	t.Cleanup(func() { n.after("groupdel", "r585group") })
	if err := n.rootless.require(t.Context(), n.rt); !errors.Is(err, errRootlessIDs) || !strings.Contains(err.Error(), "r585group") {
		t.Errorf("require = %v", err)
	}
	if _, err := n.rootless.mapping(t.Context(), n.rt, n.c); !errors.Is(err, idmap.ErrShared) {
		t.Errorf("mapping = %v", err)
	}
}

// halvod itself stays in the network namespace of the machine, whichever of its
// threads goes into the one of the containers.
//
// Task: TASK-0585 AC-02
func TestRealRootlessThreadsStayOutside(t *testing.T) {
	n := newRealNode(t)
	before, err := os.Readlink("/proc/self/ns/net")
	if err != nil {
		t.Fatal(err)
	}
	ns, err := n.host.open(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ns.Close() }()
	main := make(chan bool, 400)
	var calls sync.WaitGroup
	for range cap(main) {
		calls.Go(func() {
			if err := ns.do(func() error { main <- unix.Gettid() == unix.Getpid(); return nil }); err != nil {
				t.Error(err)
			}
		})
	}
	calls.Wait()
	close(main)
	for onMain := range main {
		if onMain {
			t.Error("the main thread went into the namespace")
		}
	}
	if after, err := os.Readlink("/proc/self/ns/net"); err != nil || after != before {
		t.Errorf("halvod is in %s, %v; it started in %s", after, err, before)
	}
}

// A RootlessKit that opens the way to 127.0.0.1 is refused by its command line,
// and one whose command line is right by the connection itself.
//
// Task: TASK-0585 AC-02
func TestAttackRealRootlessHostLoopback(t *testing.T) {
	n := newRealNode(t)
	n.restart("DOCKERD_ROOTLESS_ROOTLESSKIT_DISABLE_HOST_LOOPBACK=false")
	err := n.rootless.require(t.Context(), n.rt)
	if !errors.Is(err, errRootlessUnsafe) || !strings.Contains(err.Error(), "--disable-host-loopback") {
		t.Errorf("require = %v", err)
	}
	p, err := findRootless(t.Context(), n.host.socket)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = p.Close() }()
	ns, err := p.netns()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ns.Close() }()
	if err := ns.loopbackClosed(t.Context()); err == nil || !strings.Contains(err.Error(), "127.0.0.1") {
		t.Errorf("the connection through the gateway: %v", err)
	}
}

// S-15 on a rootless node: a server reaches no address of the machine, no
// network that exists only there and no metadata service, but the network
// outside, and other servers over the bridge. Without the table it would.
//
// Task: TASK-0585 AC-02
func TestAttackRealRootlessS15(t *testing.T) {
	n := newRealNode(t)
	// A network behind a bridge of this machine, as another Docker has, and a
	// machine outside, reached over a pair of interfaces.
	n.sh("ip", "link", "add", "r585br", "type", "bridge")
	t.Cleanup(func() { n.after("ip", "link", "del", "r585br") })
	n.sh("ip", "addr", "add", "10.85.1.1/24", "dev", "r585br")
	n.sh("ip", "link", "set", "r585br", "up")
	for _, name := range []string{"r585in", "r585out"} {
		n.sh("ip", "netns", "add", name)
		t.Cleanup(func() { n.after("ip", "netns", "del", name) })
	}
	attach := func(ns, address string, bridge ...string) {
		n.sh("ip", "link", "add", "v"+ns, "type", "veth", "peer", "name", "eth0", "netns", ns)
		if len(bridge) > 0 {
			n.sh("ip", "link", "set", "v"+ns, "master", bridge[0])
		}
		n.sh("ip", "link", "set", "v"+ns, "up")
		n.sh("ip", "-n", ns, "addr", "add", address, "dev", "eth0")
		n.sh("ip", "-n", ns, "link", "set", "eth0", "up")
		n.sh("ip", "-n", ns, "link", "set", "lo", "up")
	}
	attach("r585in", "10.85.1.2/24", "r585br")
	attach("r585out", "203.0.113.2/24")
	n.sh("ip", "-n", "r585out", "addr", "add", "169.254.169.254/32", "dev", "eth0")
	n.sh("ip", "addr", "add", "203.0.113.1/24", "dev", "vr585out")
	n.sh("ip", "route", "add", "169.254.169.254/32", "dev", "vr585out")
	for _, name := range []string{"r585in", "r585out"} {
		server := command(t.Context(), "ip", "netns", "exec", name, "python3", "-m", "http.server", "7001")
		if err := server.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = server.Process.Kill(); _ = server.Wait() })
	}
	any4 := listen(t, "0.0.0.0:0")
	loopback := listen(t, "127.0.0.1:0")
	addrs, err := HostAddrs()
	if err != nil {
		t.Fatal(err)
	}
	host := addrs[slices.IndexFunc(addrs, func(a netip.Addr) bool {
		return a.Is4() && !a.IsLoopback() && a.IsGlobalUnicast() && a.String() != "10.85.1.1"
	})]
	blocked := map[string]netip.AddrPort{
		"an address of this machine":           netip.AddrPortFrom(host, any4.Port()),
		"another address of this machine":      netip.AddrPortFrom(netip.MustParseAddr("10.85.1.1"), any4.Port()),
		"the network of another Docker":        netip.MustParseAddrPort("10.85.1.2:7001"),
		"the metadata service":                 netip.MustParseAddrPort("169.254.169.254:7001"),
		"the gateway of RootlessKit":           netip.AddrPortFrom(netip.MustParseAddr("10.0.2.2"), any4.Port()),
		"127.0.0.1 through that gateway":       netip.AddrPortFrom(netip.MustParseAddr("10.0.2.2"), loopback.Port()),
		"RootlessKit's own address":            netip.AddrPortFrom(netip.MustParseAddr("10.0.2.100"), any4.Port()),
		"the bridge of the servers as gateway": netip.AddrPortFrom(n.c.BridgeIPv4.Addr().Next(), any4.Port()),
	}
	outside := netip.MustParseAddrPort("203.0.113.2:7001")

	guard, c := n.guard()
	if _, _, err := guard.Start(t.Context(), ""); err != nil {
		t.Fatal(err)
	}
	for name, to := range blocked {
		if n.reaches(to) {
			t.Errorf("a server reaches %s (%s)", name, to)
		}
	}
	if !n.reaches(outside) {
		t.Errorf("a server does not reach the network outside (%s)", outside)
	}
	peer := n.must(n.docker("run", "-d", "--rm", "--network", network.NetworkName, realImage, "nc", "-lk", "-p", "7002", "-e", "true"))
	t.Cleanup(func() { n.after("docker", "--host", n.c.DockerHost, "rm", "-f", peer) })
	if to := netip.MustParseAddrPort(n.must(n.docker("inspect", "-f", `{{(index .NetworkSettings.Networks "halvo").IPAddress}}`, peer)) + ":7002"); !n.reaches(to) {
		t.Errorf("a server does not reach another one (%s)", to)
	}
	// A database host is reachable on its port only (SPEC-0007 D41).
	database := listen(t, netip.AddrPortFrom(host, 0).String())
	if err := guard.SetContainerAccess(t.Context(), &daemonv1.NodeSettings{ContainerAccess: []*daemonv1.ContainerAccess{{Address: host.String(), Port: uint32(database.Port())}}, ProtectedTuples: []*daemonv1.ProtectedTuple{{Port: 8443}}}, nil); err != nil {
		t.Fatal(err)
	}
	if !n.reaches(database) {
		t.Errorf("a server does not reach the database host %s", database)
	}
	if to := blocked["an address of this machine"]; n.reaches(to) {
		t.Errorf("with a database host a server reaches %s", to)
	}
	if err := guard.SetContainerAccess(t.Context(), &daemonv1.NodeSettings{}, nil); err != nil {
		t.Fatal(err)
	}
	if n.reaches(database) {
		t.Errorf("a server reaches the database host %s after its access ended", database)
	}
	// A new address of this machine is blocked with the next check, without a
	// quarantine.
	n.sh("ip", "addr", "add", "10.85.7.1/32", "dev", "r585br")
	guard.Tick(t.Context(), false)
	if !guard.Verified() {
		t.Error("a new address of this machine counts as a deviation")
	}
	if to := netip.AddrPortFrom(netip.MustParseAddr("10.85.7.1"), any4.Port()); n.reaches(to) {
		t.Errorf("a server reaches the new address %s", to)
	}

	// The proof that these targets answer: without the tables most of them do.
	ns, err := n.host.OpenBridge(c.Bridge)(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ns.Close() }()
	if err := ns.Write(t.Context(), "delete table inet halvo_host\ndelete table inet halvo\n"); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"an address of this machine", "another address of this machine", "the network of another Docker"} {
		if !n.reaches(blocked[name]) {
			t.Errorf("without the firewall %s does not answer: the test proves nothing", name)
		}
	}
	if err := guard.Require(); err != nil {
		t.Errorf("before the check: %v", err)
	}
}

// S-15: a restart of Docker makes a new network namespace without the firewall.
// From that moment on nothing starts in it, not even on a connection that was
// checked before, until the firewall is there.
//
// Task: TASK-0585 AC-02
func TestAttackRealRootlessRestart(t *testing.T) {
	n := newRealNode(t)
	guard := n.protect()
	addrs, err := HostAddrs()
	if err != nil {
		t.Fatal(err)
	}
	host := addrs[slices.IndexFunc(addrs, func(a netip.Addr) bool { return a.Is4() && !a.IsLoopback() && a.IsGlobalUnicast() })]
	to := netip.AddrPortFrom(host, listen(t, "0.0.0.0:0").Port())
	id, err := n.rt.CreateTask(t.Context(), runtime.TaskRequest{Name: taskName(), Image: realImage, Network: true, User: "988:988", ReadonlyRootfs: true, MemoryBytes: 64 << 20, Pids: 32, CPUPercent: 100,
		Cmd: []string{"sh", "-c", fmt.Sprintf("nc -z -w 2 %s %d && echo open || echo closed", to.Addr(), to.Port())}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = n.rt.RemoveTask(context.WithoutCancel(t.Context()), id) })
	checked, err := n.rootless.adapter().Dial(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = checked.Close() }()

	n.restart()
	if !guard.Verified() {
		t.Fatal("the guard noticed the restart by itself: the test proves nothing")
	}
	if err := guard.Require(); !errors.Is(err, network.ErrUnavailable) {
		t.Errorf("Require() = %v", err)
	}
	if err := n.rt.StartTask(t.Context(), id); runtime.Code(err) != string(network.ErrUnavailable) {
		t.Errorf("StartTask = %v", err)
	}
	request := "POST /containers/" + id + "/start HTTP/1.1\r\nHost: docker\r\nContent-Length: 0\r\nConnection: close\r\n\r\n"
	_, _ = io.WriteString(checked, request)
	if b, _ := io.ReadAll(checked); len(b) != 0 {
		t.Errorf("the new Docker answers on a connection to the old one: %s", b)
	}
	if started := n.must(n.docker("inspect", "-f", "{{.State.Status}} {{.State.StartedAt}}", id)); started != "created 0001-01-01T00:00:00Z" {
		t.Errorf("the container ran: %s", started)
	}
	if !n.reaches(to) {
		t.Errorf("without the firewall %s does not answer: the test proves nothing", to)
	}

	guard.Tick(t.Context(), false)
	if err := guard.Require(); err != nil {
		t.Fatal(err)
	}
	if err := n.rt.StartTask(t.Context(), id); err != nil {
		t.Fatal(err)
	}
	if code, err := n.rt.WaitTask(t.Context(), id); err != nil || code != 0 {
		t.Errorf("%d, %v", code, err)
	}
	if out := n.must(n.docker("logs", id)); out != "closed" {
		t.Errorf("behind the firewall %s is %s", to, out)
	}
}

// The socket of a halvod for a Docker that runs as root leads to a rootless one
// after the start, whose packets the firewall of the machine never sees.
//
// Task: TASK-0585 AC-02
func TestAttackRealRootlessSwappedDocker(t *testing.T) {
	n := newRealNode(t)
	n.protect()
	var root *rootlessDocker
	guard := root.guard(n.rt, guardConfig(n.c.BridgeIPv4, n.c.BridgeIPv6, 8443), n.c.StateDir, slog.New(slog.DiscardHandler))
	guard.PanelKnown = true
	mode := guard.Mode
	// As if Docker had run as root at the start. The look for the bridge stays
	// off, or it would find the change without Mode.
	guard.Mode, guard.Interface = nil, nil
	if _, _, err := guard.Start(t.Context(), ""); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { n.after("nft", "delete", "table", "inet", network.TableName) })
	q := &countQuarantine{}
	guard.Mode, guard.Quarantine = mode, q
	guard.Tick(t.Context(), false)
	if err := guard.Require(); q.n != 1 || !errors.Is(err, network.ErrUnavailable) {
		t.Errorf("%d quarantines, Require() = %v", q.n, err)
	}
}

// The settings of Docker are a pipe, which only its user can put there.
//
// Task: TASK-0585 AC-02
func TestAttackRealRootlessDaemonJSONPipe(t *testing.T) {
	n := newRealNode(t)
	settings := func() rootlessFacts {
		t.Helper()
		done := make(chan rootlessFacts, 1)
		go func() {
			f, err := n.host.Facts(t.Context())
			if err != nil {
				t.Error(err)
			}
			done <- f
		}()
		select {
		case f := <-done:
			return f
		case <-time.After(20 * time.Second):
			t.Fatal("the settings of Docker hold halvod up")
			return rootlessFacts{}
		}
	}
	before := settings()
	if before.Userland != resources.UserlandDisabled {
		t.Fatalf("%+v", before)
	}
	as := []string{"-u", "halvo-docker", "--"}
	n.sh("runuser", append(as, "mv", before.Settings, before.Settings+".keep")...)
	t.Cleanup(func() { n.after("runuser", append(as, "mv", before.Settings+".keep", before.Settings)...) })
	n.sh("runuser", append(as, "mkfifo", before.Settings)...)
	if f := settings(); f.Userland != resources.UserlandUnknown {
		t.Errorf("%+v", f)
	}
}

// The user of Docker fills a table: the listing ends at the limit, and the
// firewall comes back.
//
// Task: TASK-0585 AC-02
func TestAttackRealRootlessHugeListing(t *testing.T) {
	n := newRealNode(t)
	guard, c := n.guard()
	q := &countQuarantine{}
	guard.Quarantine = q
	if _, _, err := guard.Start(t.Context(), ""); err != nil {
		t.Fatal(err)
	}
	ns, err := n.host.OpenBridge(c.Bridge)(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ns.Close() }()
	var b strings.Builder
	b.WriteString("table inet halvo_host {\n chain forward {\n")
	for i := range 40000 {
		fmt.Fprintf(&b, "  ip daddr 1.2.%d.%d drop comment \"%s\"\n", i>>8&255, i&255, strings.Repeat("x", 100))
	}
	b.WriteString(" }\n}\n")
	if err := ns.Write(t.Context(), b.String()); err != nil {
		t.Fatal(err)
	}
	if _, err := ns.ListHost(t.Context()); !errors.Is(err, errOutput) {
		t.Errorf("ListHost = %v", err)
	}
	guard.Tick(t.Context(), false)
	if q.n != 1 || !guard.Verified() {
		t.Errorf("%d quarantines, verified %v", q.n, guard.Verified())
	}
}

type countQuarantine struct{ n int }

func (q *countQuarantine) Quarantine(context.Context) { q.n++ }

// Whatever happens to the tables, or a new network namespace after a restart of
// Docker, quarantines the servers; then the tables are back.
//
// Task: TASK-0585 AC-02
func TestAttackRealRootlessQuarantine(t *testing.T) {
	n := newRealNode(t)
	guard, c := n.guard()
	q := &countQuarantine{}
	guard.Quarantine = q
	if _, _, err := guard.Start(t.Context(), ""); err != nil {
		t.Fatal(err)
	}
	inside := func(script string) func() {
		return func() {
			ns, err := n.host.OpenBridge(c.Bridge)(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = ns.Close() }()
			if err := ns.Write(t.Context(), script); err != nil {
				t.Fatal(err)
			}
		}
	}
	for _, step := range []struct {
		name string
		do   func()
	}{
		{"the table of the host is gone", inside("delete table inet halvo_host\n")},
		{"its rules are gone", inside("flush table inet halvo_host\n")},
		{"the table of the host is switched off", inside("add table inet halvo_host { flags dormant; }\n")},
		{"the table of the guard is switched off", inside("add table inet halvo { flags dormant; }\n")},
		{"another rule comes first", inside("insert rule inet halvo_host forward accept\n")},
		{"the table of the guard is gone", inside("delete table inet halvo\n")},
		{"Docker was restarted", func() { n.restart() }},
	} {
		before := q.n
		step.do()
		guard.Tick(t.Context(), false)
		if q.n != before+1 {
			t.Errorf("%s: %d quarantines, want one", step.name, q.n-before)
		}
		if !guard.Verified() {
			t.Fatalf("%s: the firewall did not come back", step.name)
		}
		guard.Tick(t.Context(), false)
		if q.n != before+1 {
			t.Errorf("%s: another quarantine after the tables were back", step.name)
		}
	}
	// A new halvod finds the tables as this one left them; a change in between
	// is one more.
	for _, step := range []struct {
		name string
		do   func()
		want int
	}{
		{"halvod was restarted", func() {}, 0},
		{"a rule was added while halvod was down", inside("insert rule inet halvo_host forward accept\n"), 1},
	} {
		previous, _, err := guard.Start(t.Context(), "")
		if err != nil {
			t.Fatal(err)
		}
		step.do()
		before := q.n
		guard, _ = n.guard()
		guard.Quarantine = q
		if _, _, err := guard.Start(t.Context(), previous); err != nil || !guard.Verified() || q.n != before+step.want {
			t.Errorf("%s: %v, %d quarantines, want %d", step.name, err, q.n-before, step.want)
		}
	}
	// With the way to 127.0.0.1 open it does not come back.
	n.restart("DOCKERD_ROOTLESS_ROOTLESSKIT_DISABLE_HOST_LOOPBACK=false")
	guard.Tick(t.Context(), false)
	if err := guard.Require(); !errors.Is(err, network.ErrUnavailable) {
		t.Errorf("servers may start behind a RootlessKit without --disable-host-loopback: %v", err)
	}
}

// A container gets directories below the private ones of halvod, with the
// owners of the ID mapping, and nothing stays mounted after it.
//
// Task: TASK-0585 AC-01
func TestRealRootlessBinds(t *testing.T) {
	n := newRealNode(t)
	n.protect()
	m, err := n.rootless.mapping(t.Context(), n.rt, n.c)
	if err != nil {
		t.Fatal(err)
	}
	owner, err := m.HostIDs(idmap.IDs{UID: 988, GID: 988})
	if err != nil {
		t.Fatal(err)
	}
	scripts := filepath.Join(n.c.StateDir, "install-scripts")
	data, script := filepath.Join(n.c.ServersDir, "srv1", "data"), filepath.Join(scripts, "script")
	if err := errors.Join(os.MkdirAll(data, 0o700), os.Mkdir(scripts, 0o700)); err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(os.Chown(data, owner.UID, owner.GID), os.WriteFile(script, []byte("cp /mnt/install/script /mnt/server/copy\nid -u\n"), 0o600), os.Chown(script, owner.UID, owner.GID)); err != nil {
		t.Fatal(err)
	}
	task := runtime.TaskRequest{Name: taskName(), Image: realImage, Cmd: []string{"sh", "/mnt/install/script"}, User: "988:988", ReadonlyRootfs: true, MemoryBytes: 64 << 20, Pids: 32, CPUPercent: 100,
		Mounts: []runtime.Mount{{Source: data, Target: "/mnt/server"}, {Source: script, Target: "/mnt/install/script", ReadOnly: true}}}
	id, err := n.rt.CreateTask(t.Context(), task)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = n.rt.RemoveTask(context.WithoutCancel(t.Context()), id) })
	mounted, err := n.host.binds.mounted()
	if err != nil || len(mounted) != 2 {
		t.Fatalf("%v, %v", mounted, err)
	}
	// As after a restart of the machine: the mounts are gone, the container and
	// the mount points are not.
	for _, path := range mounted {
		if err := unix.Unmount(path, unix.MNT_DETACH); err != nil {
			t.Fatal(err)
		}
	}
	if err := n.rt.StartTask(t.Context(), id); err != nil {
		t.Fatal(err)
	}
	code, err := n.rt.WaitTask(t.Context(), id)
	out, oerr := n.rt.TaskOutput(t.Context(), id, false)
	if err != nil || oerr != nil || code != 0 {
		t.Fatalf("%d, %v, %v", code, err, oerr)
	}
	defer func() { _ = out.Close() }()
	if b, err := io.ReadAll(out); err != nil || !bytes.Contains(b, []byte("988")) {
		t.Errorf("%q, %v", b, err)
	}
	var st unix.Stat_t
	if err := unix.Stat(filepath.Join(data, "copy"), &st); err != nil || int(st.Uid) != owner.UID || int(st.Gid) != owner.GID {
		t.Errorf("a file of the server belongs to %d:%d, %v; want %v", st.Uid, st.Gid, err, owner)
	}
	if err := n.rt.RemoveTask(t.Context(), id); err != nil {
		t.Fatal(err)
	}
	if mounted, err = n.host.binds.mounted(); err != nil || len(mounted) != 0 {
		t.Errorf("still mounted: %v, %v", mounted, err)
	}
	if left, err := os.ReadDir(rootlessBindDir); err != nil || len(left) != 0 {
		t.Errorf("left in %s: %v, %v", rootlessBindDir, left, err)
	}
	if _, err := os.Stat(filepath.Join(data, "copy")); err != nil {
		t.Errorf("the files of the server: %v", err)
	}
}

// The admin mounts of a server are at their targets behind a rootless Docker,
// and one that is not is reported: here the staging point of the second mount is
// another directory by the time of the check.
//
// Task: TASK-0558 AC-02, TASK-0585 AC-01
func TestRealRootlessAdminMountsAreChecked(t *testing.T) {
	n := newRealNode(t)
	n.protect()
	root, err := os.MkdirTemp("/srv", "mounts-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(root) })
	server, data := ids.New(ids.Server), filepath.Join(n.c.ServersDir, "srv1", "data")
	if err := errors.Join(os.MkdirAll(data, 0o700), os.Mkdir(filepath.Join(root, "maps"), 0o700), os.Mkdir(filepath.Join(root, "tools"), 0o700), os.Mkdir(filepath.Join(root, "other"), 0o700)); err != nil {
		t.Fatal(err)
	}
	n.sh("chmod", "-R", "0755", root)
	n.c.MountRoots = []string{root}
	mapping, err := n.rootless.mapping(t.Context(), n.rt, n.c)
	if err != nil {
		t.Fatal(err)
	}
	owner, err := mapping.HostIDs(idmap.IDs{UID: int(n.c.UID), GID: int(n.c.GID)})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chown(data, owner.UID, owner.GID); err != nil {
		t.Fatal(err)
	}
	stager, err := newMounts(t.Context(), n.c, 0, n.rt, n.rt.RootDir, mapping, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = stager.Release(server) })
	specs := []*daemonv1.Mount{
		{MountId: ids.New(ids.Mount), SourcePath: filepath.Join(root, "maps"), TargetPath: "/mnt/maps", ReadOnly: true},
		{MountId: ids.New(ids.Mount), SourcePath: filepath.Join(root, "tools"), TargetPath: "/mnt/tools", ReadOnly: true},
	}
	at := map[string]string{specs[0].GetMountId(): "/mnt/maps", specs[1].GetMountId(): "/mnt/tools"}
	staged := []string{specs[0].GetMountId(), specs[1].GetMountId()}
	binds, skipped := stager.Prepare(server, specs, at, nil)
	if len(binds) != 2 || len(skipped) != 0 {
		t.Fatalf("%v, %v", binds, skipped)
	}
	spec := &daemonv1.ServerSpec{ServerId: server, Generation: 1, Runtime: daemonv1.EggRuntime_EGG_RUNTIME_NONE, Cpu: &daemonv1.CpuPlacement{Mode: daemonv1.CpuMode_CPU_MODE_SHARED}, Image: realImage, StartupArgv: []string{"sleep", "60"},
		Limits: &daemonv1.ServerLimits{MemoryBytes: 128 << 20, CpuPercent: 100, DiskBytes: 256 << 20, Pids: 64}, Stop: &daemonv1.StopMethod{Method: &daemonv1.StopMethod_StdinCommand{StdinCommand: "stop"}}, StopTimeoutSeconds: 30, StartupTimeoutSeconds: 30,
		Started: &daemonv1.StartedDetection{Substrings: []string{"ready"}}, ContainerPort: 25565, Mounts: specs}
	created, err := n.rt.Create(t.Context(), spec, runtime.Launch{Command: ids.New(ids.Command), Argv: spec.GetStartupArgv(), Volume: data, Mounts: binds})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = n.rt.Remove(context.WithoutCancel(t.Context()), created.ID) })
	if err := n.rt.Start(t.Context(), created.ID); err != nil {
		t.Fatal(err)
	}
	seen, err := n.rt.Find(t.Context(), server)
	if err != nil || seen == nil || seen.Pid == 0 {
		t.Fatalf("%+v, %v", seen, err)
	}
	if got := stager.Verify(server, seen.Pid, staged, seen.Mounts); len(got) != 0 {
		t.Errorf("mounts at their targets: %v, among %v", got, seen.Mounts)
	}
	specs[1].SourcePath = filepath.Join(root, "other")
	if binds, skipped = stager.Prepare(server, specs, at, nil); len(binds) != 2 || len(skipped) != 0 {
		t.Fatalf("%v, %v", binds, skipped)
	}
	if got := stager.Verify(server, seen.Pid, staged, seen.Mounts); len(got) != 1 || got[0].GetMountId() != staged[1] || got[0].GetReason() != mounts.ReasonInvalid {
		t.Errorf("another directory at the staging point: %v", got)
	}
}

// A hostile user of Docker answers with any mount when halvod asks for the ones
// of a container. halvod mounts none that it did not give to a container
// itself, so nothing private becomes readable for that user.
//
// Task: TASK-0585 AC-01
func TestAttackRealRootlessForeignBinds(t *testing.T) {
	n := newRealNode(t)
	n.protect()
	private := filepath.Join(t.TempDir(), "private")
	other := filepath.Join(n.c.ServersDir, "other")
	for _, dir := range []string{private, other} {
		// Readable for everybody, below directories that only root may pass.
		if err := errors.Join(os.MkdirAll(dir, 0o700), os.WriteFile(filepath.Join(dir, "secret"), []byte("only root"), 0o600)); err != nil {
			t.Fatal(err)
		}
		n.sh("chmod", "-R", "a+rX", dir)
		n.sh("chmod", "0700", filepath.Dir(dir))
	}
	id := n.must(n.docker("create", "--mount", "type=bind,src=/usr/share,dst=/x", realImage, "true"))
	t.Cleanup(func() { n.after("docker", "--host", n.c.DockerHost, "rm", "-f", id) })
	for _, source := range []string{private, other} {
		staged := rootlessBindDir + source + "/" + bindName
		lying := &httputil.ReverseProxy{
			Rewrite: func(r *httputil.ProxyRequest) { r.Out.URL.Scheme, r.Out.URL.Host = "http", "docker" },
			Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return new(net.Dialer).DialContext(ctx, "unix", n.host.socket)
			}},
			ModifyResponse: func(r *http.Response) error {
				if !strings.HasSuffix(r.Request.URL.Path, "/json") {
					return nil
				}
				b, err := io.ReadAll(r.Body)
				if err != nil {
					return err
				}
				b = bytes.ReplaceAll(b, []byte(`"/usr/share"`), []byte(strconv.Quote(staged)))
				r.Body, r.ContentLength = io.NopCloser(bytes.NewReader(b)), int64(len(b))
				r.Header.Set("Content-Length", strconv.Itoa(len(b)))
				return nil
			},
		}
		engine := httptest.NewServer(lying)
		defer engine.Close()
		rt, err := docker.New(t.Context(), docker.Config{Host: "tcp://" + engine.Listener.Addr().String(), Rootless: n.rootless.adapter(), UID: n.c.UID, GID: n.c.GID, Policy: n.policy, LogMaxSize: "1m", LogMaxFile: 1})
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = rt.Close() }()
		if err := rt.Start(t.Context(), id); err == nil || !strings.Contains(err.Error(), staged) {
			t.Errorf("Start with %s = %v", staged, err)
		}
		if out, err := command(t.Context(), "runuser", "-u", "halvo-docker", "--", "cat", staged+"/secret").CombinedOutput(); err == nil {
			t.Errorf("the user of Docker reads %s: %s", source, out)
		}
	}
}

// The cgroup of a container belongs to root as with every Docker, and its
// limits can still be changed while it runs.
//
// Task: TASK-0585 AC-01
func TestRealRootlessLiveLimits(t *testing.T) {
	n := newRealNode(t)
	n.protect()
	id, err := n.rt.CreateTask(t.Context(), runtime.TaskRequest{Name: taskName(), Image: realImage, Cmd: []string{"sleep", "60"}, User: "988:988", ReadonlyRootfs: true, MemoryBytes: 64 << 20, Pids: 32, CPUPercent: 100})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = n.rt.RemoveTask(context.WithoutCancel(t.Context()), id) })
	if err := n.rt.StartTask(t.Context(), id); err != nil {
		t.Fatal(err)
	}
	sealed := func(when string) {
		t.Helper()
		if left, err := n.rt.Unsealed(t.Context()); err != nil || left != 0 {
			t.Errorf("%s: %d cgroups do not belong to root, %v", when, left, err)
		}
	}
	sealed("after the start")
	if err := n.rt.Update(t.Context(), id, runtime.Resources{MemoryBytes: 96 << 20, MemorySwap: 96 << 20, NanoCPUs: 5e8}, false); err != nil {
		t.Fatal(err)
	}
	sealed("after the change")
	pid := n.must(n.docker("inspect", "-f", "{{.State.Pid}}", id))
	own, err := os.ReadFile(cgroupOf(pid))
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(cgroupRoot, strings.TrimPrefix(strings.TrimSpace(string(own)), "0::"))
	for file, want := range map[string]string{"memory.max": "100663296", "cpu.max": "50000 100000", "pids.max": "32"} {
		if got, err := os.ReadFile(limitFile(dir, file)); err != nil || strings.TrimSpace(string(got)) != want {
			t.Errorf("%s = %q, %v; want %s", file, got, err, want)
		}
	}
}

// A port below 1024 is refused by Docker with a reason, and the start fails.
//
// Task: TASK-0585 AC-02
func TestRealRootlessPrivilegedPort(t *testing.T) {
	n := newRealNode(t)
	b, err := os.ReadFile("/proc/sys/net/ipv4/ip_unprivileged_port_start")
	if err != nil || strings.TrimSpace(string(b)) != "1024" {
		t.Fatalf("ip_unprivileged_port_start is %q, %v: the installer must not change it", b, err)
	}
	out, err := n.docker("run", "--rm", "-p", "80:80", realImage, "true")
	if err == nil || !strings.Contains(out, "privileged port") {
		t.Errorf("port 80: %v, %s", err, out)
	}
	n.must(n.docker("run", "--rm", "-p", "25565:25565", realImage, "true"))
}

// projects is the quota.Store of these tests.
type projects map[string]uint32

func (p projects) Project(_ context.Context, id string) (uint32, bool, error) {
	project, ok := p[id]
	return project, ok, nil
}
func (p projects) Insert(_ context.Context, id string, project uint32) error {
	p[id] = project
	return nil
}
func (p projects) Projects(context.Context) (map[string]uint32, error) { return p, nil }
func (p projects) DeleteProject(_ context.Context, id string) error    { delete(p, id); return nil }

// Project quotas hold as with userns-remap: not even root in a container can
// take a file out of the project of the server's directory or write past its
// limit.
//
// Task: TASK-0585 AC-02
func TestAttackRealRootlessQuota(t *testing.T) {
	n := newRealNode(t)
	n.protect()
	dir := t.TempDir()
	disk, mount := filepath.Join(dir, "disk"), filepath.Join(dir, "mount")
	servers := filepath.Join(mount, "servers")
	n.sh("mkdir", mount)
	n.sh("truncate", "-s", "2G", disk)
	n.sh("mkfs.xfs", "-q", disk)
	n.sh("mount", "-o", "loop,prjquota", disk, mount)
	t.Cleanup(func() { _ = unix.Unmount(mount, unix.MNT_DETACH) })
	n.sh("mkdir", "-m", "0700", servers)
	n.host.binds.roots = []string{mount}
	m, err := n.rootless.mapping(t.Context(), n.rt, n.c)
	if err != nil {
		t.Fatal(err)
	}
	owner, err := m.HostIDs(idmap.IDs{UID: int(n.c.UID), GID: int(n.c.GID)})
	if err != nil {
		t.Fatal(err)
	}
	q, report, err := quota.Detect(t.Context(), quota.Config{ServersDir: servers, FirstID: 1000000, LastID: 1000099, ProjidPath: filepath.Join(dir, "projid"), Owner: owner, UsernsRemap: m.Remapped, Store: projects{}})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = q.Close() }()
	if q.Mode() != quota.ModeProjectQuota {
		t.Fatalf("%v, %+v", q.Mode(), report)
	}
	id := ids.New(ids.Server)
	if err := q.Provision(t.Context(), id, 8<<20); err != nil {
		t.Fatal(err)
	}
	program := os.Getenv("HALVO_ROOTLESS_ATTACKER")
	if program == "" {
		t.Fatal("HALVO_ROOTLESS_ATTACKER is not set: the program of testdata/leaveproject")
	}
	attacker := filepath.Join(mount, "attacker") // /tmp can be noexec
	n.sh("install", "-m", "0755", program, attacker)
	for _, user := range []string{"0:0", fmt.Sprintf("%d:%d", n.c.UID, n.c.GID)} {
		task, err := n.rt.CreateTask(t.Context(), runtime.TaskRequest{Name: taskName(), Image: realImage, Cmd: []string{"/mnt/attacker"}, User: user, CapAdd: []string{"CHOWN", "DAC_OVERRIDE", "FOWNER"}, ReadonlyRootfs: true, MemoryBytes: 256 << 20, Pids: 64, CPUPercent: 100, Tmpfs: map[string]string{"/tmp": "size=8m"},
			Mounts: []runtime.Mount{{Source: q.Dir(id), Target: "/mnt/server"}, {Source: attacker, Target: "/mnt/attacker", ReadOnly: true}}})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = n.rt.RemoveTask(context.WithoutCancel(t.Context()), task) })
		if err := n.rt.StartTask(t.Context(), task); err != nil {
			t.Fatal(err)
		}
		code, err := n.rt.WaitTask(t.Context(), task)
		if out, _ := n.docker("logs", task); err != nil || code != 0 || !strings.Contains(out, "attack ran") {
			t.Errorf("as %s: %d, %v: %s", user, code, err, out)
		}
		if err := n.rt.RemoveTask(t.Context(), task); err != nil {
			t.Fatal(err)
		}
	}
	if status, err := q.Verify(t.Context(), id, 8<<20); err != nil {
		t.Errorf("%v, %v", status, err)
	}
}
