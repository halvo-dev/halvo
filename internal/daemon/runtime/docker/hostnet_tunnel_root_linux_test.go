//go:build linux && halvo_root

package docker

import (
	"bytes"
	"context"
	"crypto/ecdh"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
)

// The other traffic of the node under the rules of the host mode: tunnels of the
// kernel that a server uses together with the node, and connections that a server
// closes first. The kernel sends the outer packets of a tunnel for the program
// that uses it, so the rules see them as packets of the server.
//
// Task: TASK-0559 AC-02
// Threat: T-N03
func TestRootHostNetworkTunnels(t *testing.T) {
	h := newHostNetNode(t)
	ctx := t.Context()
	pick := func(a string) netip.AddrPort { return netip.AddrPortFrom(netip.MustParseAddr(a), freePort(t)) }
	port := serveTunnels(t)
	ends := [2]netip.Addr{hostV4, upV4}

	loopback, otherLoopback := pick("127.0.0.1"), pick("127.0.0.1")
	a := h.server(testServerArgv, pick(hostV4.String()), loopback)
	b := h.server(testServerArgv, pick(hostV4.String()), otherLoopback)
	h.m.Tick(ctx)

	// both has the server and the node use a tunnel, in both orders. The kernel
	// decides about a connection when it sees the first packet, so it forgets the
	// one of the tunnel in between.
	dial := func(end netip.Addr) netDial {
		return netDial{Name: "through the tunnel", Proto: "udp", To: netip.AddrPortFrom(end, port).String()}
	}
	server := func(t *testing.T, end netip.Addr, when string) {
		t.Helper()
		expectOutcomes(t, "server, "+when, probeFrom(t, a.id, []netDial{dial(end)}), answered)
	}
	node := func(t *testing.T, end netip.Addr, when string) {
		t.Helper()
		if got := dial(end).try(); got != outcomeAnswer {
			t.Errorf("node, %s: %s", when, got)
		}
	}
	both := func(t *testing.T, end netip.Addr) {
		t.Helper()
		server(t, end, "first")
		node(t, end, "after the server")
		forgetConnections(t)
		node(t, end, "first")
		server(t, end, "after the node")
		forgetConnections(t)
		server(t, end, "first after a break")
		node(t, end, "after the server and a break")
	}

	t.Run("WireGuard", func(t *testing.T) {
		wg := newWireGuard(t, ends, 101)
		both(t, wg.far)
		// The node keeps what it knows about the tunnel when the rules change.
		c := h.server(testServerArgv, pick(hostV4.String()))
		h.m.Tick(ctx)
		forgetConnections(t)
		both(t, wg.far)
		h.remove(c)
		// Another start of the daemon.
		h.m = h.manager(true)
		for _, s := range []*hostNetServer{a, b} {
			if err := h.m.Reattach(ctx, s.serverID, s.ports, s.launch.Slice, s.pid); err != nil {
				t.Fatal(err)
			}
		}
		forgetConnections(t)
		both(t, wg.far)

		// A firewall that only lets answers in. The packets of the server are no
		// question to it, but the handshake is, and the kernel sends that itself.
		for _, rule := range [][]string{{"-m", "conntrack", "--ctstate", "ESTABLISHED,RELATED", "-j", "ACCEPT"}, {"-j", "DROP"}} {
			rule = append([]string{"INPUT", "-i", upHostIf, "-p", "udp"}, rule...)
			sh(t, append([]string{"iptables", "-w", "-A"}, rule...)...)
			undo(t, append([]string{"iptables", "-w", "-D"}, rule...)...)
		}
		forgetConnections(t)
		wg.renew(t)
		server(t, wg.far, "first behind a firewall")
		node(t, wg.far, "after the server behind a firewall")
	})
	for _, kind := range []string{"gre", "ipip"} {
		t.Run(kind, func(t *testing.T) { both(t, newTunnel(t, kind, ends, 102)) })
	}
	for name, encap := range map[string]bool{"IPsec": false, "IPsec over UDP": true} {
		t.Run(name, func(t *testing.T) { both(t, newIPsec(t, ends, 103, encap)) })
	}

	t.Run("the exceptions in the hands of a server", func(t *testing.T) {
		for _, proto := range []int{unix.IPPROTO_IPIP, unix.IPPROTO_IPV6, unix.IPPROTO_GRE, unix.IPPROTO_ESP, unix.IPPROTO_AH} {
			if got := strings.Join(a.tenant(t, "protocol", strconv.Itoa(proto)).end(), " "); got != "raw EPERM datagram EPROTONOSUPPORT" {
				t.Errorf("protocol %d: %s", proto, got)
			}
		}
		wg := newWireGuard(t, ends, 104)
		node(t, wg.far, "alone")
		from := func(name, addr string, source uint16, to netip.AddrPort) netDial {
			return netDial{Name: name, Proto: "udp", To: to.String(), From: netip.AddrPortFrom(netip.MustParseAddr(addr), source).String()}
		}
		remote := netip.AddrPortFrom(upV4, port)
		var taken []netDial
		for _, addr := range []string{"0.0.0.0", "127.0.0.2", hostV4.String()} {
			taken = append(taken, from("the port of WireGuard on "+addr, addr, wg.port, remote))
		}
		expectOutcomes(t, "in use", probeFrom(t, a.id, taken), func(_, outcome string) bool { return outcome == "EADDRINUSE" })
		wg.remove(t)

		// The table still knows the port. With it, and with the one of IPsec, a
		// server gets less than with any other: no answer from anywhere.
		service := netip.AddrPortFrom(hostV4, h.services.port)
		h.forget()
		for name, source := range map[string]uint16{"the port of WireGuard": wg.port, "the port of IPsec": 4500} {
			t.Run(name, func(t *testing.T) {
				attempts := []netDial{
					from("the node", hostV4.String(), source, service),
					from("loopback", "127.0.0.2", source, netip.AddrPortFrom(netip.MustParseAddr("127.0.0.1"), h.services.port)),
				}
				expectOutcomes(t, "a service", probeFrom(t, a.id, attempts), dropped)
				expectOutcomes(t, "outside", probeFrom(t, a.id, []netDial{from("a remote", hostV4.String(), source, remote)}), func(_, outcome string) bool { return outcome == outcomeSent })
				// A program of the node has the port now, and a server sends in its
				// name to get a reply through to it.
				p := hostProbeOn(t, "127.0.0.1", source)
				answer := a.tenant(t, "answer", a.own().String())
				b.tenant(t, "open", netip.AddrPortFrom(netip.MustParseAddr("127.0.0.1"), source).String(), a.own().String()).end()
				answer.end()
				if got := p.received(); len(got) != 0 {
					t.Errorf("a service was reached: %v", got)
				}
			})
		}
		h.quiet("the exceptions")

		// As the allocation of a server, such a port works.
		for _, source := range []uint16{wg.port, 4500} {
			ap := netip.AddrPortFrom(hostV4, source)
			s := h.server(testServerArgv, pick(hostV4.String()), ap)
			s.do(t, "listen "+strconv.Itoa(int(source)), "listen ok")
			want := " " + strconv.Itoa(int(source))
			if tcp, udp := reachFrom(t, upNS, ap); tcp != "halvo-test-server tcp"+want || udp != "halvo-test-server udp"+want {
				t.Errorf("the allocation %s: tcp %q udp %q", ap, tcp, udp)
			}
			h.remove(s)
			h.withdraw(ap)
		}
	})

	t.Run("a server closes first", func(t *testing.T) {
		to, closed := serveUntilClosed(t)
		for range 5 {
			if got := reached(a.tenant(t, "dial", netip.AddrPortFrom(hostV4, 0).String(), to.String()).end()); len(got) != 1 {
				t.Fatalf("no connection: %v", got)
			}
			<-closed
		}
		// The remote end waits for the last answer of the node (LAST-ACK).
		waitUntil(t, func() bool { return len(tcpStates(t, to.Port())) == 0 })
	})

	t.Run("loopback allocations", func(t *testing.T) {
		// A server sends to itself in the name of the other one. What it sends there
		// afterwards is a reply on a connection that conntrack knows.
		h.forget()
		victim := b.tenant(t, "answer", otherLoopback.String())
		if got := replyAs(t, a, a, otherLoopback.String()); len(got) != 1 {
			t.Fatalf("the server has sent no reply, this proves nothing: %q", got)
		}
		if got := reached(victim.end()); len(got) != 0 {
			t.Errorf("a reply over UDP reached the other server: %q", got)
		}
		openAs(t, a, a, otherLoopback.String())
		for s, ap := range map[*hostNetServer]netip.AddrPort{a: loopback, b: otherLoopback} {
			s.do(t, "listen "+strconv.Itoa(int(ap.Port())), "listen ok")
			assertReach(t, ap, ap.Port())
		}
		if got := reached(a.tenant(t, "dial", a.own().String(), otherLoopback.String()).end()); len(got) != 0 {
			t.Errorf("a reply over TCP reached the other server: %q", got)
		}
		h.forget()
		dials := func(ap netip.AddrPort) []netDial {
			return []netDial{{Name: "loopback", Proto: "tcp", To: ap.String()}, {Name: "loopback", Proto: "udp", To: ap.String()}}
		}
		expectOutcomes(t, "the own one", probeFrom(t, a.id, dials(loopback)), answered)
		expectOutcomes(t, "the one of another server", probeFrom(t, a.id, dials(otherLoopback)), dropped)
		expectOutcomes(t, "the one of another server", probeFrom(t, b.id, dials(loopback)), dropped)
	})
	if got := h.q.list(); len(got) != 0 {
		t.Fatalf("quarantined without a reason: %v", got)
	}
}

// needModule skips a test when the kernel does not have a kind of tunnel. In CI
// it fails: a runner without it would prove nothing and nobody would notice.
func needModule(t *testing.T, kind string, err error, out string) {
	t.Helper()
	if err == nil {
		return
	}
	if !strings.Contains(out, "Unknown device type") && !strings.Contains(out, "not supported") {
		t.Fatalf("%s: %v\n%s", kind, err, out)
	}
	if os.Getenv("GITHUB_EVENT_NAME") != "" {
		t.Fatalf("the kernel of this runner has no module for %s: %s", kind, out)
	}
	t.Skipf("NOT TESTED: the kernel has no module for %s: %s", kind, strings.TrimSpace(out))
}

// undo runs a command when the test is over.
func undo(t *testing.T, args ...string) {
	t.Helper()
	t.Cleanup(func() {
		if out, err := run(args...); err != nil {
			t.Errorf("%v: %v\n%s", args, err, out)
		}
	})
}

// inUp prefixes a command that runs in the upstream namespace.
func inUp(args ...string) []string {
	return append([]string{"ip", "netns", "exec", upNS}, args...)
}

// serveTunnels answers datagrams on every address of the upstream namespace, also
// on those of a tunnel that comes later.
func serveTunnels(t *testing.T) uint16 {
	t.Helper()
	_, conns := inNamespace(t, func() ([]net.Listener, []net.PacketConn) {
		p, err := (&net.ListenConfig{}).ListenPacket(context.Background(), "udp4", "0.0.0.0:0")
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
		buf := make([]byte, 512)
		for {
			_, peer, err := conns[0].ReadFrom(buf)
			if errors.Is(err, net.ErrClosed) {
				return
			}
			if err == nil {
				_, _ = conns[0].WriteTo([]byte("halvo-test-server tunnel\n"), peer)
			}
		}
	}()
	return uint16(conns[0].LocalAddr().(*net.UDPAddr).Port) //nolint:gosec // a port
}

// serveUntilClosed takes connections in the upstream namespace and closes each
// when the other side has done so.
func serveUntilClosed(t *testing.T) (netip.AddrPort, <-chan struct{}) {
	t.Helper()
	listeners, _ := inNamespace(t, func() ([]net.Listener, []net.PacketConn) {
		l, err := (&net.ListenConfig{}).Listen(context.Background(), "tcp4", netip.AddrPortFrom(upV4, 0).String())
		if err != nil {
			t.Error(err)
			return nil, nil
		}
		return []net.Listener{l}, nil
	})
	if len(listeners) != 1 {
		t.FailNow()
	}
	t.Cleanup(func() { _ = listeners[0].Close() })
	closed := make(chan struct{}, 16)
	go func() {
		for {
			c, err := listeners[0].Accept()
			if err != nil {
				return
			}
			_, _ = io.Copy(io.Discard, c)
			_ = c.Close()
			closed <- struct{}{}
		}
	}()
	return netip.MustParseAddrPort(listeners[0].Addr().String()), closed
}

// tcpStates are the states of the connections of a port in the upstream
// namespace, without its listener.
func tcpStates(t *testing.T, port uint16) []string {
	t.Helper()
	var out []string
	inNetns(t, upNS, func() error {
		b, err := os.ReadFile("/proc/thread-self/net/tcp")
		for line := range strings.Lines(string(b)) {
			f := strings.Fields(line)
			if len(f) > 3 && strings.HasSuffix(f[1], fmt.Sprintf(":%04X", port)) && f[3] != "0A" {
				out = append(out, f[3])
			}
		}
		return err
	})
	return out
}

// newTunnel is a tunnel device between the node and the upstream namespace. It
// returns the address of the far end in 10.99.<net>.0/24.
func newTunnel(t *testing.T, kind string, ends [2]netip.Addr, net int) netip.Addr {
	t.Helper()
	near, far := fmt.Sprintf("10.99.%d.1", net), fmt.Sprintf("10.99.%d.2", net)
	const dev = "hvit-tun"
	args := func(local, remote netip.Addr) []string {
		return []string{"ip", "link", "add", dev, "type", kind, "local", local.String(), "remote", remote.String()}
	}
	out, err := run(args(ends[0], ends[1])...)
	needModule(t, kind, err, out)
	undo(t, "ip", "link", "del", dev)
	sh(t, inUp(args(ends[1], ends[0])...)...)
	undo(t, inUp("ip", "link", "del", dev)...)
	upTunnel(t, dev, near, far)
	return netip.MustParseAddr(far)
}

func upTunnel(t *testing.T, dev, near, far string) {
	t.Helper()
	for _, c := range [][]string{{"ip", "addr", "add", near + "/24", "dev", dev}, {"ip", "link", "set", dev, "up"},
		inUp("ip", "addr", "add", far+"/24", "dev", dev), inUp("ip", "link", "set", dev, "up")} {
		sh(t, c...)
	}
}

// newIPsec is an ESP tunnel, on its own or in UDP on port 4500 (RFC 3948).
func newIPsec(t *testing.T, ends [2]netip.Addr, net int, encap bool) netip.Addr {
	t.Helper()
	inner := [2]string{fmt.Sprintf("10.99.%d.1", net), fmt.Sprintf("10.99.%d.2", net)}
	node := func(args ...string) []string { return args }
	for i, in := range []func(...string) []string{node, inUp} {
		here, there := ends[i].String(), ends[1-i].String()
		state := func(src, dst, spi string) []string {
			args := []string{"ip", "xfrm", "state", "add", "src", src, "dst", dst, "proto", "esp", "spi", spi, "reqid", "559", "mode", "tunnel",
				"enc", "cbc(aes)", "0x00112233445566778899aabbccddeeff", "auth", "hmac(sha256)", "0x00112233445566778899aabbccddeeff00112233445566778899aabbccddeeff"}
			if encap {
				args = append(args, "encap", "espinudp", "4500", "4500", "0.0.0.0")
			}
			return in(args...)
		}
		policy := func(verb, dir, src, dst string) []string {
			args := []string{"ip", "xfrm", "policy", verb, "src", src, "dst", dst, "dir", dir}
			if verb == "add" {
				outer := [2]string{here, there}
				if dir == "in" {
					outer = [2]string{there, here}
				}
				args = append(args, "tmpl", "src", outer[0], "dst", outer[1], "proto", "esp", "reqid", "559", "mode", "tunnel")
			}
			return in(args...)
		}
		spis := [2]string{"0x5591", "0x5592"}
		out, err := run(state(here, there, spis[i])...)
		needModule(t, "IPsec", err, out)
		undo(t, in("ip", "xfrm", "state", "deleteall", "reqid", "559")...)
		sh(t, state(there, here, spis[1-i])...)
		sh(t, policy("add", "out", inner[i], inner[1-i])...)
		undo(t, policy("delete", "out", inner[i], inner[1-i])...)
		sh(t, policy("add", "in", inner[1-i], inner[i])...)
		undo(t, policy("delete", "in", inner[1-i], inner[i])...)
		sh(t, in("ip", "addr", "add", inner[i]+"/32", "dev", "lo")...)
		undo(t, in("ip", "addr", "del", inner[i]+"/32", "dev", "lo")...)
		sh(t, in("ip", "route", "add", inner[1-i], "via", there, "src", inner[i])...)
		undo(t, in("ip", "route", "del", inner[1-i])...)
	}
	if encap {
		// The socket of the program that negotiates the keys.
		open := func() error {
			fd, err := unix.Socket(unix.AF_INET, unix.SOCK_DGRAM|unix.SOCK_CLOEXEC, 0)
			if err != nil {
				return err
			}
			t.Cleanup(func() { _ = unix.Close(fd) })
			return errors.Join(unix.Bind(fd, &unix.SockaddrInet4{Port: 4500}), unix.SetsockoptInt(fd, unix.IPPROTO_UDP, unix.UDP_ENCAP, unix.UDP_ENCAP_ESPINUDP))
		}
		if err := open(); err != nil {
			t.Fatal(err)
		}
		inNetns(t, upNS, open)
	}
	return netip.MustParseAddr(inner[1])
}

// wireGuard is a tunnel between the node and the upstream namespace.
type wireGuard struct {
	port uint16
	far  netip.Addr
	ends [2]netip.Addr
	keys [2]*ecdh.PrivateKey
	gone bool
}

const wireGuardDev = "hvit-wg"

func newWireGuard(t *testing.T, ends [2]netip.Addr, net int) *wireGuard {
	t.Helper()
	near, far := fmt.Sprintf("10.99.%d.1", net), fmt.Sprintf("10.99.%d.2", net)
	w := &wireGuard{port: freePort(t), far: netip.MustParseAddr(far), ends: ends}
	add := []string{"ip", "link", "add", wireGuardDev, "type", "wireguard"}
	out, err := run(add...)
	needModule(t, "WireGuard", err, out)
	t.Cleanup(func() { w.remove(t) })
	sh(t, inUp(add...)...)
	w.renew(t)
	upTunnel(t, wireGuardDev, near, far)
	return w
}

func (w *wireGuard) remove(t *testing.T) {
	t.Helper()
	if !w.gone {
		w.gone = true
		for _, args := range [][]string{{"ip", "link", "del", wireGuardDev}, inUp("ip", "link", "del", wireGuardDev)} {
			if out, err := run(args...); err != nil {
				t.Errorf("%v: %v\n%s", args, err, out)
			}
		}
	}
}

// renew gives both ends new keys, so the next packet needs a new handshake.
func (w *wireGuard) renew(t *testing.T) {
	t.Helper()
	for i := range w.keys {
		key, err := ecdh.X25519().GenerateKey(rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		w.keys[i] = key
	}
	if err := w.configure(0); err != nil {
		t.Fatal(err)
	}
	inNetns(t, upNS, func() error { return w.configure(1) })
}

// configure sets up one end in the network namespace of this thread.
func (w *wireGuard) configure(end int) error {
	family, err := wireGuardFamily()
	if err != nil {
		return err
	}
	// A sockaddr_in: the family in the byte order of the machine, the rest in the
	// one of the network.
	endpoint := binary.NativeEndian.AppendUint16(nil, unix.AF_INET)
	endpoint = binary.BigEndian.AppendUint16(endpoint, w.port)
	endpoint = append(append(endpoint, w.ends[1-end].AsSlice()...), make([]byte, 8)...)
	everything := slices.Concat(
		attribute(unix.WGALLOWEDIP_A_FAMILY, binary.NativeEndian.AppendUint16(nil, unix.AF_INET)),
		attribute(unix.WGALLOWEDIP_A_IPADDR, make([]byte, 4)),
		attribute(unix.WGALLOWEDIP_A_CIDR_MASK, []byte{0}))
	peer := slices.Concat(
		attribute(unix.WGPEER_A_PUBLIC_KEY, w.keys[1-end].PublicKey().Bytes()),
		attribute(unix.WGPEER_A_ENDPOINT, endpoint),
		attribute(unix.WGPEER_A_ALLOWEDIPS|unix.NLA_F_NESTED, attribute(unix.NLA_F_NESTED, everything)))
	_, err = netlink(unix.NETLINK_GENERIC, family, []byte{unix.WG_CMD_SET_DEVICE, 1, 0, 0}, slices.Concat(
		attribute(unix.WGDEVICE_A_IFNAME, append([]byte(wireGuardDev), 0)),
		attribute(unix.WGDEVICE_A_PRIVATE_KEY, w.keys[end].Bytes()),
		attribute(unix.WGDEVICE_A_LISTEN_PORT, binary.NativeEndian.AppendUint16(nil, w.port)),
		attribute(unix.WGDEVICE_A_FLAGS, binary.NativeEndian.AppendUint32(nil, unix.WGDEVICE_F_REPLACE_PEERS)),
		attribute(unix.WGDEVICE_A_PEERS|unix.NLA_F_NESTED, attribute(unix.NLA_F_NESTED, peer))))
	return err
}

func wireGuardFamily() (uint16, error) {
	reply, err := netlink(unix.NETLINK_GENERIC, unix.GENL_ID_CTRL, []byte{unix.CTRL_CMD_GETFAMILY, 1, 0, 0},
		attribute(unix.CTRL_ATTR_FAMILY_NAME, []byte("wireguard\x00")))
	if err != nil {
		return 0, err
	}
	for len(reply) > 4 {
		size, kind := binary.NativeEndian.Uint16(reply), binary.NativeEndian.Uint16(reply[2:])
		if size < 4 || int(size) > len(reply) {
			break
		}
		if kind == unix.CTRL_ATTR_FAMILY_ID && size >= 6 {
			return binary.NativeEndian.Uint16(reply[4:]), nil
		}
		reply = reply[min(int(size+3)&^3, len(reply)):]
	}
	return 0, errors.New("netlink: no family wireguard")
}

// forgetConnections empties the connection tracking of the node, as if every
// connection had been idle for long enough.
func forgetConnections(t *testing.T) {
	t.Helper()
	const deleteMessage = 2 // IPCTNL_MSG_CT_DELETE
	if _, err := netlink(unix.NETLINK_NETFILTER, unix.NFNL_SUBSYS_CTNETLINK<<8|deleteMessage, make([]byte, 4), nil); err != nil {
		t.Fatal("conntrack:", err)
	}
}

// attribute is one netlink attribute, padded to four bytes.
func attribute(kind int, data []byte) []byte {
	out := binary.NativeEndian.AppendUint16(nil, uint16(4+len(data))) //nolint:gosec // short
	out = binary.NativeEndian.AppendUint16(out, uint16(kind))         //nolint:gosec // a constant
	return append(append(out, data...), make([]byte, -len(data)&3)...)
}

// netlink sends one request with a header of four bytes and returns the
// attributes of the answer, if there is one.
func netlink(protocol int, kind uint16, header, attributes []byte) ([]byte, error) {
	fd, err := unix.Socket(unix.AF_NETLINK, unix.SOCK_RAW|unix.SOCK_CLOEXEC, protocol)
	if err != nil {
		return nil, err
	}
	defer func() { _ = unix.Close(fd) }()
	size := unix.SizeofNlMsghdr + len(header) + len(attributes)
	msg := binary.NativeEndian.AppendUint32(nil, uint32(size)) //nolint:gosec // short
	msg = binary.NativeEndian.AppendUint16(msg, kind)
	msg = binary.NativeEndian.AppendUint16(msg, unix.NLM_F_REQUEST|unix.NLM_F_ACK)
	msg = append(msg, make([]byte, 8)...) // sequence and port
	msg = slices.Concat(msg, header, attributes)
	if err = unix.Sendto(fd, msg, 0, &unix.SockaddrNetlink{Family: unix.AF_NETLINK}); err != nil {
		return nil, err
	}
	var out []byte
	for buf := make([]byte, 1<<16); ; {
		n, _, err := unix.Recvfrom(fd, buf, 0)
		if err != nil {
			return nil, err
		}
		if n < unix.SizeofNlMsghdr+4 {
			return nil, errors.New("netlink: short answer")
		}
		if binary.NativeEndian.Uint16(buf[4:]) != unix.NLMSG_ERROR {
			out = bytes.Clone(buf[unix.SizeofNlMsghdr+4 : n])
			continue
		}
		if code := binary.NativeEndian.Uint32(buf[unix.SizeofNlMsghdr:]); code != 0 {
			return nil, unix.Errno(-code) // a negative errno
		}
		return out, nil
	}
}
