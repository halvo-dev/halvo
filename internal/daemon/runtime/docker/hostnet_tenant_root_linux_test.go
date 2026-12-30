//go:build linux && halvo_root

package docker

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// tenantCommand makes the test binary the program of a tenant who knows how the
// guard of the host mode works. Its argument is one of the verbs of tenantMain.
// It prints "ready" once it is set up, then one line per result.
const tenantCommand = "netprobe-tenant"

// tenantTime is how long a verb waits for what comes in.
const tenantTime = 2 * time.Second

func tenantMain(args []string, in io.Reader) error {
	ready := func() { fmt.Println("ready") }
	at := func(i int) netip.AddrPort { return netip.MustParseAddrPort(args[i]) }
	switch args[0] {
	case "answer": // <address>: replies to the datagrams that come in
		fd, err := bound(unix.SOCK_DGRAM, at(1))
		if err != nil {
			return err
		}
		ready()
		answer(fd, 3)
	case "open": // <address> <to>: a datagram with the source address of another socket
		local := at(1)
		fd, err := bound(unix.SOCK_DGRAM, netip.AddrPortFrom(netip.MustParseAddr("127.0.0.2"), local.Port()))
		if err != nil {
			return err
		}
		ready()
		return unix.Sendmsg(fd, []byte("halvo-test-server open\n"), unix.PktInfo4(&unix.Inet4Pktinfo{Spec_dst: local.Addr().As4()}), sockaddr(at(2)), 0)
	case "full": // <address>: a listener that takes no more connections
		fd, err := bound(unix.SOCK_STREAM, at(1))
		if err != nil {
			return err
		}
		if err = unix.Listen(fd, 0); err != nil {
			return err
		}
		for range 3 {
			if err = begin(netip.AddrPort{}, at(1)); err != nil {
				return err
			}
		}
		ready()
		_, _ = io.Copy(io.Discard, in)
	case "syn": // <address> <to>: the first packet of a connection, and the port is free again
		if err := begin(at(1), at(2)); err != nil {
			return err
		}
		ready()
	case "dial": // <from> <to>
		fd, err := bound(unix.SOCK_STREAM, at(1))
		if err != nil {
			return err
		}
		ready()
		return connect(fd, at(2))
	case "give": // <name> <address>: passes a socket and a listener on
		listener, err := bound(unix.SOCK_STREAM, at(2))
		if err != nil {
			return err
		}
		if err = unix.Listen(listener, 4); err != nil {
			return err
		}
		fd, err := unix.Socket(unix.AF_INET, unix.SOCK_STREAM, 0)
		if err != nil {
			return err
		}
		u, err := unix.Socket(unix.AF_UNIX, unix.SOCK_DGRAM, 0)
		if err != nil {
			return err
		}
		ready()
		return unix.Sendmsg(u, []byte("x"), unix.UnixRights(fd, listener), &unix.SockaddrUnix{Name: "@" + args[1]}, 0)
	case "take": // <name> <to>: uses them once its input ends
		u, err := unix.Socket(unix.AF_UNIX, unix.SOCK_DGRAM, 0)
		if err == nil {
			err = unix.Bind(u, &unix.SockaddrUnix{Name: "@" + args[1]})
		}
		if err != nil {
			return err
		}
		ready()
		oob := make([]byte, unix.CmsgSpace(8))
		_, n, _, _, err := unix.Recvmsg(u, make([]byte, 1), oob, 0)
		if err != nil {
			return err
		}
		messages, err := unix.ParseSocketControlMessage(oob[:n])
		if err != nil || len(messages) != 1 {
			return fmt.Errorf("no sockets: %w", err)
		}
		fds, err := unix.ParseUnixRights(&messages[0])
		if err != nil {
			return err
		}
		fmt.Println("taken")
		_, _ = io.Copy(io.Discard, in)
		err = connect(fds[0], at(2))
		fmt.Println("connected:", err)
		wait := unix.NsecToTimeval(int64(2 * tenantTime))
		_ = unix.SetsockoptTimeval(fds[1], unix.SOL_SOCKET, unix.SO_RCVTIMEO, &wait)
		if c, from, err := unix.Accept(fds[1]); err == nil {
			_, _ = unix.Write(c, []byte("halvo-test-server taken\n"))
			_ = unix.Close(c)
			fmt.Println("accepted", from.(*unix.SockaddrInet4).Port)
		}
	case "sctp": // <to>
		fd, err := unix.Socket(unix.AF_INET, unix.SOCK_STREAM, unix.IPPROTO_SCTP)
		if err != nil {
			return err
		}
		ready()
		return connect(fd, at(1))
	case "sctp-listen": // <address>
		fd, err := unix.Socket(unix.AF_INET, unix.SOCK_STREAM, unix.IPPROTO_SCTP)
		if err == nil {
			err = errors.Join(unix.Bind(fd, sockaddr(at(1))), unix.Listen(fd, 4))
		}
		if err != nil {
			return err
		}
		ready()
		_, _ = io.Copy(io.Discard, in)
	case "protocol": // <number>: the sockets that send packets of an IP protocol
		proto, err := strconv.Atoi(args[1])
		if err != nil {
			return err
		}
		ready()
		for _, k := range []struct {
			name string
			kind int
		}{{"raw", unix.SOCK_RAW}, {"datagram", unix.SOCK_DGRAM}} {
			_, err := unix.Socket(unix.AF_INET, k.kind, proto)
			var errno unix.Errno
			_ = errors.As(err, &errno)
			fmt.Println(k.name, unix.ErrnoName(errno))
		}
	default:
		return errors.New("no such verb")
	}
	return nil
}

// bound is a socket on an address, with the timeouts of a verb.
func bound(kind int, ap netip.AddrPort) (int, error) {
	domain := unix.AF_INET6
	if ap.Addr().Is4() {
		domain = unix.AF_INET
	}
	fd, err := unix.Socket(domain, kind|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		return 0, err
	}
	wait := unix.NsecToTimeval(int64(tenantTime))
	return fd, errors.Join(
		unix.SetsockoptInt(fd, unix.SOL_SOCKET, unix.SO_REUSEADDR, 1),
		unix.SetsockoptTimeval(fd, unix.SOL_SOCKET, unix.SO_SNDTIMEO, &wait),
		unix.SetsockoptTimeval(fd, unix.SOL_SOCKET, unix.SO_RCVTIMEO, &wait),
		unix.Bind(fd, sockaddr(ap)))
}

// answer replies to the first datagrams that come in. Two programs that answer
// each other end with that.
func answer(fd, replies int) {
	buf := make([]byte, 256)
	for until := time.Now().Add(tenantTime); replies > 0 && time.Now().Before(until); {
		n, from, err := unix.Recvfrom(fd, buf, 0)
		if err != nil {
			continue
		}
		replies--
		fmt.Printf("from %s: %q, reply: %v\n", peer(from), strings.TrimSpace(string(buf[:n])), unix.Sendto(fd, []byte("halvo-test-server reply\n"), 0, from))
	}
}

func peer(from unix.Sockaddr) netip.AddrPort {
	switch a := from.(type) {
	case *unix.SockaddrInet4:
		return netip.AddrPortFrom(netip.AddrFrom4(a.Addr), uint16(a.Port)) //nolint:gosec // a port
	case *unix.SockaddrInet6:
		return netip.AddrPortFrom(netip.AddrFrom16(a.Addr), uint16(a.Port)) //nolint:gosec // a port
	}
	return netip.AddrPort{}
}

// begin sends the first packet of a TCP connection and gives up at once.
func begin(from, to netip.AddrPort) error {
	fd, err := unix.Socket(unix.AF_INET, unix.SOCK_STREAM|unix.SOCK_NONBLOCK, 0)
	if err != nil {
		return err
	}
	if from.IsValid() {
		defer func() { _ = unix.Close(fd) }()
		if err = unix.Bind(fd, sockaddr(from)); err != nil {
			return err
		}
	}
	if err = unix.Connect(fd, sockaddr(to)); errors.Is(err, unix.EINPROGRESS) {
		return nil
	}
	return err
}

func connect(fd int, to netip.AddrPort) error {
	wait := unix.NsecToTimeval(int64(tenantTime))
	if err := unix.SetsockoptTimeval(fd, unix.SOL_SOCKET, unix.SO_SNDTIMEO, &wait); err != nil {
		return err
	}
	if err := unix.Connect(fd, sockaddr(to)); err != nil {
		return err
	}
	fmt.Println("reached", to)
	return nil
}

// tenant is a verb that runs in a server.
type tenant struct {
	t     *testing.T
	name  string
	in    io.Closer
	lines chan string
	got   []string
}

// tenant starts a verb in the container of a server and returns when it is ready.
func (s *hostNetServer) tenant(t *testing.T, args ...string) *tenant {
	t.Helper()
	line := strings.Join(args, " ")
	cmd := exec.CommandContext(t.Context(), "docker", "exec", "-i", s.id, netprobePath, tenantCommand, line) //nolint:gosec // test: fixed program
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	cmd.Stderr = os.Stderr
	if err = cmd.Start(); err != nil {
		t.Fatal(err)
	}
	p := &tenant{t: t, name: line, in: in, lines: make(chan string, 64)}
	go func() {
		defer close(p.lines)
		for sc := bufio.NewScanner(out); sc.Scan(); {
			p.lines <- sc.Text()
		}
		_ = cmd.Wait()
	}()
	t.Cleanup(func() { _ = in.Close() })
	p.expect("ready")
	return p
}

func (p *tenant) expect(want string) {
	p.t.Helper()
	select {
	case line := <-p.lines:
		if line != want {
			p.t.Fatalf("%s: %q, want %q", p.name, line, want)
		}
	case <-time.After(portConsoleTimeout):
		p.t.Fatalf("%s: no answer", p.name)
	}
}

// end closes the input of the verb and returns what it printed.
func (p *tenant) end() []string {
	p.t.Helper()
	_ = p.in.Close()
	for {
		select {
		case line, ok := <-p.lines:
			if !ok {
				p.t.Logf("%s: %q", p.name, p.got)
				return p.got
			}
			p.got = append(p.got, line)
		case <-time.After(portConsoleTimeout):
			p.t.Fatalf("%s: does not end", p.name)
		}
	}
}

// reached are the lines that prove an answer or a connection.
func reached(lines []string) []string {
	return slices.DeleteFunc(slices.Clone(lines), func(l string) bool {
		return !strings.HasPrefix(l, "from ") && !strings.HasPrefix(l, "reached ") && !strings.HasPrefix(l, "accepted ")
	})
}
