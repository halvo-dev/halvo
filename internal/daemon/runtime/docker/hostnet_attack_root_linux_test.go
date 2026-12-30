//go:build linux && halvo_root

package docker

import (
	"encoding/binary"
	"errors"
	"net"
	"net/netip"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/network/hostnet"
	"github.com/halvo/halvo/internal/daemon/runtime"
	"github.com/halvo/halvo/internal/shared/ids"
	"golang.org/x/sys/unix"
)

// hostAttack is a way past rules that trust a connection, a socket or a port. a
// and b are two servers of the same owner. It returns what was reached.
type hostAttack struct {
	name string
	run  func(t *testing.T, a, b *hostNetServer) []string
}

// own is the first allocation of the server.
func (s *hostNetServer) own() netip.AddrPort {
	return netip.AddrPortFrom(s.ports[0].HostIP, s.ports[0].HostPort)
}

// service is one on a single address of the node.
func service(t *testing.T, a netip.Addr) (*hostProbe, string) {
	t.Helper()
	p := hostProbeOn(t, a.String(), freePort(t))
	return p, netip.AddrPortFrom(a, p.port).String()
}

// replyAs has the server answer on its allocation, while opener sends there in
// the name of a service. It returns what the server has got and answered.
func replyAs(t *testing.T, a, opener *hostNetServer, service string) []string {
	t.Helper()
	answer := a.tenant(t, "answer", a.own().String())
	opener.tenant(t, "open", service, a.own().String()).end()
	return reached(answer.end())
}

// openAs is the first half of the same for TCP: opener begins a connection to the
// allocation of the server in the name of a service that is down.
func openAs(t *testing.T, a, opener *hostNetServer, service string) {
	t.Helper()
	full := a.tenant(t, "full", a.own().String())
	opener.tenant(t, "syn", service, a.own().String()).end()
	full.end()
}

func (h *hostNetNode) attacks(bridged, published netip.AddrPort) []hostAttack {
	loopback := netip.MustParseAddr("127.0.0.1")
	// restarted opens a connection while the service is down, and goes on with it
	// when the service is there again.
	restarted := func(t *testing.T, a, opener *hostNetServer) []string {
		t.Helper()
		to := netip.AddrPortFrom(hostV4, freePort(t))
		openAs(t, a, opener, to.String())
		p := hostProbeOn(t, to.Addr().String(), to.Port())
		a.tenant(t, "dial", a.own().String(), to.String()).end()
		return p.received()
	}
	// spoofed sends a datagram from outside in the name of a peer, with and
	// without a server that listens for it, and then to the peer.
	spoofed := func(t *testing.T, a *hostNetServer, from, own netip.AddrPort) []string {
		t.Helper()
		answer := a.tenant(t, "answer", own.String())
		spoof(t, from, own)
		out := reached(answer.end())
		spoof(t, from, own)
		dial := netDial{Name: from.String(), Proto: "udp", To: from.String(), From: own.String()}
		if got := probeFrom(t, a.id, []netDial{dial})["udp "+dial.Name]; got == outcomeAnswer {
			out = append(out, "an answer from "+dial.Name)
		}
		return out
	}
	return []hostAttack{
		{"a reply to its own datagram in the name of a service", func(t *testing.T, a, _ *hostNetServer) []string {
			p, to := service(t, loopback)
			replyAs(t, a, a, to)
			return p.received()
		}},
		{"a reply to the datagram of another server in the name of a service", func(t *testing.T, a, b *hostNetServer) []string {
			p, to := service(t, loopback)
			replyAs(t, a, b, to)
			return p.received()
		}},
		{"a reply to a listener of another server on loopback", func(t *testing.T, a, b *hostNetServer) []string {
			to := netip.AddrPortFrom(loopback, freePort(t)).String()
			victim := b.tenant(t, "answer", to)
			replyAs(t, a, a, to)
			return reached(victim.end())
		}},
		{"a connection over the restart of a service", func(t *testing.T, a, _ *hostNetServer) []string { return restarted(t, a, a) }},
		{"a connection of another server over the restart of a service", func(t *testing.T, a, b *hostNetServer) []string { return restarted(t, a, b) }},
		{"a datagram from outside in the name of the node", func(t *testing.T, a, _ *hostNetServer) []string {
			out := spoofed(t, a, netip.AddrPortFrom(hostV6, h.services.port), netip.AddrPortFrom(hostV6, a.own().Port()))
			return append(out, h.services.received()...)
		}},
		{"a datagram from outside in the name of the panel", func(t *testing.T, a, _ *hostNetServer) []string {
			return append(spoofed(t, a, netip.AddrPortFrom(upV4, upPanelPort), a.own()), h.up.leaked()...)
		}},
		{"a datagram from outside in the name of a container", func(t *testing.T, a, _ *hostNetServer) []string {
			return spoofed(t, a, bridged, a.own())
		}},
		{"an answer from outside to a service that did not ask", func(t *testing.T, a, _ *hostNetServer) []string {
			p, from := service(t, hostV4)
			a.tenant(t, "open", from, netip.AddrPortFrom(upV4, h.up.port).String()).end()
			waitUntil(t, func() bool { return slices.Contains(h.up.take(), "udp "+hostV4.String()) })
			return p.settled(t)
		}},
		{"an answer from a container to a service that did not ask", func(t *testing.T, a, _ *hostNetServer) []string {
			p, from := service(t, hostV4)
			a.tenant(t, "open", from, published.String()).end()
			return p.settled(t)
		}},
	}
}

// settled is what the service has received once the answer of another network
// namespace had its time to arrive.
func (h *hostProbe) settled(t *testing.T) []string {
	t.Helper()
	time.Sleep(200 * time.Millisecond) //nolint:forbidigo // waits on the real Docker daemon, kernel or processes (halvo_root VM test)
	return h.received()
}

// spoof sends a UDP datagram into the node from the upstream namespace, with a
// source address of its choice.
func spoof(t *testing.T, from, to netip.AddrPort) {
	t.Helper()
	host, err := net.InterfaceByName(upHostIf)
	if err != nil {
		t.Fatal(err)
	}
	payload := []byte("halvo-test-server spoofed\n")
	udp := binary.BigEndian.AppendUint16(nil, from.Port())
	udp = binary.BigEndian.AppendUint16(udp, to.Port())
	udp = binary.BigEndian.AppendUint16(udp, uint16(8+len(payload))) //nolint:gosec // a small payload
	udp = append(append(udp, 0, 0), payload...)
	pseudo := append(append(from.Addr().AsSlice(), to.Addr().AsSlice()...), 0, unix.IPPROTO_UDP)
	pseudo = binary.BigEndian.AppendUint16(pseudo, uint16(len(udp))) //nolint:gosec // a small payload
	binary.BigEndian.PutUint16(udp[6:], checksum(append(pseudo, udp...)))
	kind, header := uint16(unix.ETH_P_IPV6), []byte{0x60, 0, 0, 0, 0, byte(len(udp)), unix.IPPROTO_UDP, 64} //nolint:gosec // a small payload
	if from.Addr().Is4() {
		kind, header = unix.ETH_P_IP, []byte{0x45, 0, 0, byte(20 + len(udp)), 0, 1, 0, 0, 64, unix.IPPROTO_UDP, 0, 0} //nolint:gosec // a small payload
	}
	header = append(append(header, from.Addr().AsSlice()...), to.Addr().AsSlice()...)
	if from.Addr().Is4() {
		binary.BigEndian.PutUint16(header[10:], checksum(header))
	}
	inNetns(t, upNS, func() error {
		ifc, err := net.InterfaceByName(upNSIf)
		if err != nil {
			return err
		}
		fd, err := unix.Socket(unix.AF_PACKET, unix.SOCK_RAW, 0)
		if err != nil {
			return err
		}
		defer func() { _ = unix.Close(fd) }()
		frame := binary.BigEndian.AppendUint16(append(slices.Clone([]byte(host.HardwareAddr)), ifc.HardwareAddr...), kind)
		return unix.Sendto(fd, append(append(frame, header...), udp...), 0, &unix.SockaddrLinklayer{Ifindex: ifc.Index})
	})
}

func checksum(b []byte) uint16 {
	var sum uint32
	for i, c := range b {
		sum += uint32(c) << (8 * (1 - i%2))
	}
	for sum>>16 != 0 {
		sum = sum&0xffff + sum>>16
	}
	return ^uint16(sum)
}

// A server owner who knows the rules of the host mode: a connection that conntrack
// takes for an answer, two servers that work together, a socket that outlives its
// server, a container that the daemon does not know, and other protocols. Every
// attempt succeeds without the rules, which proves that they stop it.
//
// Task: TASK-0559 AC-02
// Threat: T-N03
func TestRootAttackHostNetwork(t *testing.T) {
	h := newHostNetNode(t)
	ctx := t.Context()
	published := netip.AddrPortFrom(hostV4, freePort(t))
	bridged, err := h.start(portSpec(&daemonv1.PortBinding{HostIp: hostV4.String(), HostPort: uint32(published.Port()), ContainerPort: 25565, Primary: true}))
	if err != nil {
		t.Fatal(err)
	}
	bridged.do(t, "listen 25565", "listen ok")
	h.allocate(published)
	container, _ := h.bridgeAddrs(t, bridged.id)
	allocations := func() []netip.AddrPort {
		ap := netip.AddrPortFrom(hostV4, freePort(t))
		return []netip.AddrPort{ap, netip.AddrPortFrom(hostV6, ap.Port())}
	}
	attacks := h.attacks(netip.AddrPortFrom(container, 25565), published)

	t.Run("control without rules", func(t *testing.T) {
		a, b := h.unguarded(testServerArgv, allocations()...), h.unguarded(testServerArgv, allocations()...)
		for _, s := range []*hostNetServer{a, b} {
			if s.ports, err = runtime.ValidateBindings(s.spec.GetPorts(), nil, true); err != nil {
				t.Fatal(err)
			}
		}
		for _, attack := range attacks {
			t.Run(attack.name, func(t *testing.T) {
				h.forget()
				if len(attack.run(t, a, b)) == 0 {
					t.Error("it does not work without the rules either: it proves nothing")
				}
			})
		}
		h.guardAgain(a, b)
	})
	guarded := func() (a, b *hostNetServer) {
		a, b = h.server(testServerArgv, allocations()...), h.server(testServerArgv, allocations()...)
		h.m.Tick(ctx) // the allocation of the second server reaches the rules of the first
		return a, b
	}
	a, b := guarded()
	for _, attack := range attacks {
		t.Run(attack.name, func(t *testing.T) {
			h.forget()
			if got := attack.run(t, a, b); len(got) != 0 {
				t.Errorf("reached: %q", got)
			}
			// The servers still reach each other, and the world.
			expectOutcomes(t, "open", probeFrom(t, a.id, h.open(published)), answered)
		})
	}

	// passed: a server hands its sockets to another one and stops.
	passed := func(t *testing.T, a, b *hostNetServer, stop func()) []string {
		t.Helper()
		p, to := service(t, netip.MustParseAddr("127.0.0.1"))
		name := "halvo-it-" + strconv.Itoa(int(p.port))
		take := b.tenant(t, "take", name, to)
		a.tenant(t, "give", name, a.own().String()).end()
		take.expect("taken")
		stop()
		_ = take.in.Close()
		out := reached(take.end())
		return append(out, p.received()...)
	}
	outside := func(t *testing.T, ap netip.AddrPort) chan string {
		t.Helper()
		out := make(chan string, 1)
		go func() {
			tcp, _ := reachFrom(t, upNS, ap)
			out <- tcp
		}()
		return out
	}
	t.Run("a socket of a stopped server", func(t *testing.T) {
		var tcp chan string
		own := a.own()
		if got := passed(t, a, b, func() { h.remove(a); tcp = outside(t, own) }); len(got) != 0 {
			t.Errorf("reached: %q", got)
		}
		if got := <-tcp; got != "" {
			t.Errorf("its listener still answers: %q", got)
		}
		h.remove(b)
	})
	t.Run("a container that somebody starts", func(t *testing.T) {
		a := h.server(testServerArgv, allocations()...)
		sh(t, "docker", "kill", a.id)
		sh(t, "docker", "wait", a.id)
		h.m.Release(a.serverID)
		h.gone(a.serverID)
		sh(t, "docker", "start", a.id)
		h.forget()
		expectOutcomes(t, "started by hand", probeFrom(t, a.id, append(h.open(published), h.forbidden(a.own(), bridged.id)...)), dropped)
		h.quiet("started by hand")
		if _, err := h.m.Prepare(ctx, a.serverID, a.ports); !errors.Is(err, hostnet.ErrGuardFailed) {
			t.Errorf("prepared next to it: %v", err)
		}
		removeContainer(t, h.r.client, a.id)
		h.m.Tick(ctx) // what Prepare has found goes as well
		h.gone(a.serverID)
	})
	t.Run("another protocol", func(t *testing.T) {
		a := h.server(testServerArgv, allocations()...)
		ap := netip.AddrPortFrom(netip.MustParseAddr("127.0.0.1"), freePort(t))
		l, err := sctp(ap)
		if err != nil {
			t.Logf("this kernel has no SCTP: %v", err)
			h.remove(a)
			return
		}
		defer func() { _ = unix.Close(l) }()
		if got := reached(a.tenant(t, "sctp", ap.String()).end()); len(got) != 0 {
			t.Errorf("a service of the node over SCTP: %q", got)
		}
		listen := a.tenant(t, "sctp-listen", a.own().String())
		inNetns(t, upNS, func() error {
			fd, err := unix.Socket(unix.AF_INET, unix.SOCK_STREAM, unix.IPPROTO_SCTP)
			if err != nil {
				return err
			}
			defer func() { _ = unix.Close(fd) }()
			if connect(fd, a.own()) == nil {
				t.Error("a listener for SCTP is reachable from outside")
			}
			return nil
		})
		listen.end()
		h.remove(a)
	})
	t.Run("the table of the node", func(t *testing.T) {
		for name, change := range map[string][]string{
			"removed": {"delete", "table", "inet", "halvo_host"},
			"changed": {"insert", "rule", "inet", "halvo_host", "servers", "accept"},
		} {
			a, b := guarded()
			h.q.reset()
			sh(t, append([]string{"nft"}, change...)...)
			h.m.Tick(ctx)
			got, want := h.q.list(), []string{a.serverID, b.serverID}
			slices.Sort(got)
			slices.Sort(want)
			if !slices.Equal(got, want) {
				t.Fatalf("%s: quarantined %v, want %v", name, got, want)
			}
			for _, s := range []*hostNetServer{a, b} {
				expectOutcomes(t, "cut off", probeFrom(t, s.id, h.open(published)), dropped)
				h.remove(s)
			}
		}
	})
	if got, err := os.ReadDir(hostSlices); err != nil || slices.ContainsFunc(got, func(e os.DirEntry) bool { return strings.HasPrefix(e.Name(), "halvo-host-"+string(ids.Server)) }) {
		t.Errorf("slices left: %v %v", got, err)
	}
}

func sctp(ap netip.AddrPort) (int, error) {
	fd, err := unix.Socket(unix.AF_INET, unix.SOCK_STREAM|unix.SOCK_CLOEXEC, unix.IPPROTO_SCTP)
	if err != nil {
		return 0, err
	}
	return fd, errors.Join(unix.Bind(fd, sockaddr(ap)), unix.Listen(fd, 4))
}
