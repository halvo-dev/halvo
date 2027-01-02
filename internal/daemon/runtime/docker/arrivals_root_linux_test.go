//go:build linux && halvo_root

package docker

import (
	"context"
	"net/netip"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"testing"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/network"
	"github.com/halvo/halvo/internal/daemon/runtime"
	"github.com/halvo/halvo/internal/shared/ids"
)

// operatorNetwork creates a network of the operator.
func (n *portNode) operatorNetwork(name string, options ...string) {
	n.t.Helper()
	remove := func() {
		_ = exec.CommandContext(context.Background(), "docker", "network", "rm", name).Run() //nolint:gosec // test: fixed name
	}
	remove()
	n.t.Cleanup(remove)
	sh(n.t, append(append([]string{"docker", "network", "create", "--ipv6"}, options...), name)...)
}

// operatorContainer runs a container of the operator with the netprobe. networks
// are its networks; the first one has its default route and its ports.
func (n *portNode) operatorContainer(name, vol string, networks []string, options ...string) *portServer {
	n.t.Helper()
	remove := func() {
		_ = exec.CommandContext(context.Background(), "docker", "rm", "-f", name).Run() //nolint:gosec // test: fixed name
	}
	remove()
	n.t.Cleanup(remove)
	args := append([]string{"docker", "create", "-i", "--name", name, "--network", networks[0], "-v", vol + ":/home/container:ro"}, options...)
	id := strings.TrimSpace(sh(n.t, append(args, "halvo/test-server:m1")...))
	for _, other := range networks[1:] {
		sh(n.t, "docker", "network", "connect", other, id)
	}
	c, err := n.run(portSpec(), id)
	if err != nil {
		n.t.Fatal(err)
	}
	return c
}

// addressesIn are the addresses of a container in a network of the operator.
func addressesIn(t *testing.T, id, name string) (netip.Addr, netip.Addr) {
	t.Helper()
	out := strings.Fields(sh(t, "docker", "inspect", "-f", `{{with index .NetworkSettings.Networks "`+name+`"}}{{.IPAddress}} {{.GlobalIPv6Address}}{{end}}`, id))
	if len(out) != 2 {
		t.Fatalf("addresses in %s: %q", name, out)
	}
	return netip.MustParseAddr(out[0]), netip.MustParseAddr(out[1])
}

// publishedServer starts a server that has the netprobe and these ports.
func (n *portNode) publishedServer(vol string, ports ...*daemonv1.PortBinding) *portServer {
	n.t.Helper()
	spec := portSpec(ports...)
	bindings, err := runtime.ValidateBindings(spec.GetPorts(), nil, true)
	if err != nil {
		n.t.Fatal(err)
	}
	c, err := n.r.Create(n.t.Context(), spec, runtime.Launch{Command: ids.New(ids.Command), Image: spec.GetImage(), Argv: []string{"/halvo-test-server"}, Network: true, HeapMiB: 32, Volume: vol, Ports: bindings})
	if err != nil {
		n.t.Fatal(err)
	}
	s, err := n.run(spec, c.ID)
	if err != nil {
		n.t.Fatal(err)
	}
	return s
}

// A packet that is forwarded to a server needs a source that fits the way it
// came. Everybody who has the address that they send from reaches the published
// ports: the node, a machine outside, a container in another Docker network, a
// player with a private address whose answers go another way, and a container
// that answers on another network than it was asked on. The rules follow the
// networks of Docker without a quarantine, and without one of them the node is
// not as halvod left it.
//
// Task: TASK-0775 AC-02, AC-03
func TestRootBridgeArrivals(t *testing.T) {
	expectUserlandProxy(t)
	n := newPortNode(t)
	vol := probeVolume(t)
	both := []string{"tcp", "udp"}
	// The answers of the player and of the container with two networks take a way
	// that a strict reverse path filter of the node would not allow.
	hostSysctl(t, "net/ipv4/conf/all/rp_filter", "2")
	port := freePort(t)
	server := n.publishedServer(vol,
		&daemonv1.PortBinding{HostIp: hostV4.String(), HostPort: uint32(port), ContainerPort: 25565, Primary: true},
		&daemonv1.PortBinding{HostIp: hostV6.String(), HostPort: uint32(port), ContainerPort: uint32(port)})
	server.do(t, "listen 25565", "listen ok")
	server.do(t, "listen "+strconv.Itoa(int(port)), "listen ok")
	answers := map[string]string{netip.AddrPortFrom(hostV4, port).String(): "25565", netip.AddrPortFrom(hostV6, port).String(): strconv.Itoa(int(port))}
	published := []string{netip.AddrPortFrom(hostV4, port).String(), netip.AddrPortFrom(hostV6, port).String()}

	rules := func() string { t.Helper(); return sh(t, "nft", "-a", "list", "chain", "inet", "halvo", "forward") }
	tick := func(when string) {
		t.Helper()
		n.guard.Tick(t.Context(), false)
		if err := n.guard.Require(); err != nil || n.q.count() != 0 {
			t.Fatalf("%s: guard %v, quarantines %d", when, err, n.q.count())
		}
	}
	outside := func(who string) {
		t.Helper()
		for _, to := range published {
			if tcp, udp := reachFrom(t, upNS, netip.MustParseAddrPort(to)); tcp != "halvo-test-server tcp "+answers[to] || udp != "halvo-test-server udp "+answers[to] {
				t.Errorf("%s to %s: tcp %q udp %q", who, to, tcp, udp)
			}
		}
	}

	// Two networks that appear while halvod runs.
	const first, second, name = "halvo-it-first", "halvo-it-second", "halvo-it-operator"
	n.operatorNetwork(first)
	n.operatorNetwork(second)
	other := freePort(t)
	operator := n.operatorContainer(name, vol, []string{first, second},
		"-p", netip.AddrPortFrom(hostV4, other).String()+":9000/tcp", "-p", netip.AddrPortFrom(hostV4, other).String()+":9000/udp",
		"-p", netip.AddrPortFrom(hostV6, other).String()+":9000/tcp", "-p", netip.AddrPortFrom(hostV6, other).String()+":9000/udp")
	operator.do(t, "listen 9000", "listen ok")
	expectOutcomes(t, "a container in a new network", probeFrom(t, operator.id, dialsTo("the server", both, published...)), answered)
	a4, a6 := addressesIn(t, operator.id, first)
	b4, b6 := addressesIn(t, operator.id, second)
	tick("new networks")
	list, err := n.r.LocalNetworks(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range []netip.Addr{a4, a6, b4, b6} {
		found := false
		for _, l := range list {
			for _, p := range l.Subnets {
				found = found || p.Contains(a) && strings.Contains(rules(), " saddr "+p.String()+" ")
			}
		}
		if !found {
			t.Errorf("no rule for the network of %s:\n%s", a, rules())
		}
	}

	expectOutcomes(t, "a container in another network", probeFrom(t, operator.id, dialsTo("the server", both, published...)), answered)
	assertReach(t, netip.AddrPortFrom(hostV4, port), 25565)
	assertReach(t, netip.AddrPortFrom(hostV6, port), port)
	outside("a machine outside")

	// The container answers over its second network.
	gateways := strings.Fields(sh(t, "docker", "network", "inspect", "-f", `{{range .IPAM.Config}}{{.Gateway}} {{end}}`, second))
	pid := operator.hostPid(t)
	link := regexp.MustCompile(`(?m)^\d+: (\S+) .*` + regexp.QuoteMeta(b4.String()) + `/`).FindStringSubmatch(nsenter(t, pid, "ip", "-o", "addr", "show"))
	if link == nil || len(gateways) != 2 {
		t.Fatalf("the second network: interface %q, gateways %q", link, gateways)
	}
	for _, g := range gateways {
		family := "-4"
		if strings.Contains(g, ":") {
			family = "-6"
		}
		nsenter(t, pid, "ip", family, "route", "replace", "default", "via", g, "dev", link[1])
	}
	services := []string{netip.AddrPortFrom(hostV4, other).String(), netip.AddrPortFrom(hostV6, other).String()}
	expectOutcomes(t, "a server and a container with two networks", probeFrom(t, server.id, dialsTo("the container", both, services...)), answered)

	// A player with a private address: the packets arrive on one interface, and the
	// node answers over another one.
	const backHost, backUp = "hvit-back", "hvit-back-up"
	sh(t, "ip", "link", "add", backHost, "type", "veth", "peer", "name", backUp, "netns", upNS)
	t.Cleanup(func() { _ = exec.CommandContext(context.Background(), "ip", "link", "del", backHost).Run() })
	for _, cmd := range []string{
		// Link-local addresses without the check for duplicates, which takes a second.
		"ip link set " + backHost + " addrgenmode none",
		"ip -n " + upNS + " link set " + backUp + " addrgenmode none",
		"ip -6 addr add fe80::1/64 dev " + backHost + " nodad",
		"ip -n " + upNS + " -6 addr add fe80::2/64 dev " + backUp + " nodad",
		"ip addr add 10.97.0.1/24 dev " + backHost,
		"ip -6 addr add fd97::1/64 dev " + backHost + " nodad",
		"ip link set " + backHost + " up",
		"ip -n " + upNS + " addr add 10.97.0.2/24 dev " + backUp,
		"ip -n " + upNS + " -6 addr add fd97::2/64 dev " + backUp + " nodad",
		"ip -n " + upNS + " link set " + backUp + " up",
		"ip netns exec " + upNS + " sysctl -qw net.ipv4.conf.all.rp_filter=2",
		"ip -n " + upNS + " addr add 10.77.0.7/32 dev lo",
		"ip -n " + upNS + " -6 addr add fd77::7/128 dev lo nodad",
		"ip -n " + upNS + " route add " + hostV4.String() + "/32 dev " + upNSIf + " src 10.77.0.7",
		"ip -n " + upNS + " -6 route add " + hostV6.String() + "/128 dev " + upNSIf + " src fd77::7",
		"ip route add 10.77.0.7/32 via 10.97.0.2 dev " + backHost,
		"ip -6 route add fd77::7/128 via fd97::2 dev " + backHost,
	} {
		sh(t, strings.Fields(cmd)...)
	}
	outside("a player with a private address")

	// A network that leaves takes its rules with it.
	sh(t, "docker", "rm", "-f", name)
	sh(t, "docker", "network", "rm", second)
	tick("a network less")
	for _, l := range list {
		if l.Name != second {
			continue
		}
		for _, p := range l.Subnets {
			if strings.Contains(rules(), " saddr "+p.String()+" ") {
				t.Errorf("the rule for %s is left", p)
			}
		}
	}

	m := regexp.MustCompile(`oifname "` + network.BridgeName + `" fib saddr type [^#\n]* drop # handle (\d+)`).FindStringSubmatch(rules())
	if m == nil {
		t.Fatalf("no rule for the addresses of the node:\n%s", rules())
	}
	sh(t, "nft", "delete", "rule", "inet", "halvo", "forward", "handle", m[1])
	n.guard.Tick(t.Context(), false)
	if n.q.count() != 1 || !n.guard.Verified() {
		t.Errorf("without a rule: %d quarantines, verified %v", n.q.count(), n.guard.Verified())
	}
}
