//go:build linux && halvo_root

package docker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	goruntime "runtime"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// netprobeCommand makes the test binary a program of a tenant: it tries every
// netDial it gets at once and prints the outcomes. Without privileges, sockets
// can do more than the console of the test server offers: pick a device, a
// source port or, for IPv6, a source address that the node does not have.
const (
	netprobeCommand = "netprobe"
	// netprobeWait makes it the server itself: it starts with the attempts,
	// prints the start marker and the outcomes, and stays until its input ends.
	netprobeWait = "netprobe-wait"
	// netprobePath is where the servers of these tests find it.
	netprobePath = "/home/container/netprobe"
)

// netDial is one attempt. Proto is tcp, udp, icmp or dns (To is a name then), or
// serveEcho.
type netDial struct {
	Name, Proto, To, From, Device string
}

// The outcomes. An answer proves the way there and back. Without one, "sent"
// says that the datagram left the socket. A packet that a rule of the host
// drops is EPERM for a datagram, and only a missing answer for TCP.
const (
	outcomeAnswer = "answer"
	outcomeSent   = "sent"
	outcomeNone   = "no connection"
	outcomeDenied = "EPERM"
)

func netprobe(arg string, out io.Writer) {
	var dials []netDial
	if err := json.Unmarshal([]byte(arg), &dials); err != nil {
		_, _ = fmt.Fprintln(out, "netprobe failed:", err)
		return
	}
	results := make([]string, len(dials))
	var wg sync.WaitGroup
	for i, d := range dials {
		wg.Go(func() { results[i] = d.try() })
	}
	wg.Wait()
	b, _ := json.Marshal(results)
	_, _ = fmt.Fprintln(out, "netprobe "+string(b))
}

func netprobeServer(arg string) {
	var first strings.Builder
	netprobe(arg, &first)
	fmt.Print("Halvo test server ready\n" + first.String())
	_, _ = io.Copy(io.Discard, os.Stdin)
}

func (d netDial) try() string {
	if d.Proto == "dns" {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		addrs, err := (&net.Resolver{PreferGo: true}).LookupNetIP(ctx, "ip4", d.To)
		if err != nil || len(addrs) != 1 {
			return fmt.Sprint("dns failed: ", err)
		}
		return addrs[0].Unmap().String()
	}
	out, err := outcomeAnswer, error(nil)
	if d.Proto == serveEcho {
		err = d.serve()
	} else {
		out, err = d.socket()
	}
	var errno syscall.Errno
	switch {
	case errors.Is(err, unix.EPERM):
		return outcomeDenied
	case errors.Is(err, unix.EAGAIN), errors.Is(err, unix.EINPROGRESS), errors.Is(err, unix.ETIMEDOUT):
		return outcomeNone
	case errors.As(err, &errno):
		return unix.ErrnoName(errno)
	case err != nil:
		return err.Error()
	}
	return out
}

func (d netDial) socket() (string, error) {
	to, err := netip.ParseAddrPort(d.To)
	if err != nil {
		return "", err
	}
	domain, kind, proto := unix.AF_INET6, unix.SOCK_DGRAM, 0
	if to.Addr().Is4() {
		domain = unix.AF_INET
	}
	switch d.Proto {
	case "tcp":
		kind = unix.SOCK_STREAM
	case "icmp":
		proto = unix.IPPROTO_ICMPV6
		if domain == unix.AF_INET {
			proto = unix.IPPROTO_ICMP
		}
	}
	fd, err := unix.Socket(domain, kind|unix.SOCK_CLOEXEC, proto)
	if err != nil {
		return "", err
	}
	defer func() { _ = unix.Close(fd) }()
	wait := unix.Timeval{Sec: 1}
	for _, e := range []error{
		unix.SetsockoptInt(fd, unix.SOL_SOCKET, unix.SO_BROADCAST, 1),
		unix.SetsockoptInt(fd, unix.SOL_SOCKET, unix.SO_REUSEADDR, 1),
		unix.SetsockoptInt(fd, unix.SOL_SOCKET, unix.SO_REUSEPORT, 1),
		unix.SetsockoptTimeval(fd, unix.SOL_SOCKET, unix.SO_SNDTIMEO, &wait),
		unix.SetsockoptTimeval(fd, unix.SOL_SOCKET, unix.SO_RCVTIMEO, &wait),
	} {
		if e != nil {
			return "", e
		}
	}
	if d.Device != "" {
		if err = unix.BindToDevice(fd, d.Device); err != nil {
			return "", fmt.Errorf("device: %w", err)
		}
	}
	if d.From != "" {
		if domain == unix.AF_INET6 {
			if err = unix.SetsockoptInt(fd, unix.SOL_IPV6, unix.IPV6_FREEBIND, 1); err != nil {
				return "", err
			}
		}
		if err = unix.Bind(fd, sockaddr(netip.MustParseAddrPort(d.From))); err != nil {
			return "", fmt.Errorf("bind: %w", err)
		}
	}
	if err = unix.Connect(fd, sockaddr(to)); err != nil {
		return "", err
	}
	if d.Proto == "tcp" {
		return outcomeAnswer, nil
	}
	payload := []byte("halvo-test-server egress\n")
	if d.Proto == "icmp" {
		payload = []byte{8, 0, 0, 0, 0, 0, 0, 1} // the kernel sets the ID and the checksum
		if domain == unix.AF_INET6 {
			payload[0] = 128
		}
	}
	buf := make([]byte, 256)
	for range 2 {
		if _, err = unix.Write(fd, payload); err != nil {
			return "", err
		}
		if n, err := unix.Read(fd, buf); err == nil && n > 0 {
			return outcomeAnswer, nil
		}
	}
	return outcomeSent, nil
}

func sockaddr(ap netip.AddrPort) unix.Sockaddr {
	if ap.Addr().Is4() {
		return &unix.SockaddrInet4{Port: int(ap.Port()), Addr: ap.Addr().As4()}
	}
	out := &unix.SockaddrInet6{Port: int(ap.Port()), Addr: ap.Addr().As16()}
	if ifc, err := net.InterfaceByName(ap.Addr().Zone()); err == nil {
		out.ZoneId = uint32(ifc.Index) //nolint:gosec // an interface index
	}
	return out
}

// probeVolume is a data directory with the test binary as netprobePath.
func probeVolume(t *testing.T) string {
	t.Helper()
	dir := hostDir(t)
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	in, err := os.Open(exe) //nolint:gosec // the test binary
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = in.Close() }()
	out, err := os.OpenFile(filepath.Join(dir, filepath.Base(netprobePath)), os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0o755) //nolint:gosec // executed by the container user
	if err != nil {
		t.Fatal(err)
	}
	if _, err = io.Copy(out, in); err != nil {
		t.Fatal(err)
	}
	if err = errors.Join(out.Close(), os.Chmod(dir, 0o755)); err != nil { //nolint:gosec // read by the container user
		t.Fatal(err)
	}
	return dir
}

func encodeDials(t *testing.T, dials []netDial) string {
	t.Helper()
	b, err := json.Marshal(dials)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// outcomes are the results of dials by name, from a line of the netprobe.
func outcomes(t *testing.T, dials []netDial, line string) map[string]string {
	t.Helper()
	text, ok := strings.CutPrefix(line, "netprobe ")
	var list []string
	if err := json.Unmarshal([]byte(text), &list); !ok || err != nil || len(list) != len(dials) {
		t.Fatalf("netprobe: %q", line)
	}
	out := map[string]string{}
	for i, d := range dials {
		out[d.Proto+" "+d.Name] = list[i]
	}
	return out
}

// probeFrom runs the dials in a running container, as its user and in its
// cgroup.
func probeFrom(t *testing.T, id string, dials []netDial) map[string]string {
	t.Helper()
	line := sh(t, "docker", "exec", id, netprobePath, netprobeCommand, encodeDials(t, dials))
	return outcomes(t, dials, strings.TrimSpace(line))
}

// expectOutcomes compares every outcome with what want accepts.
func expectOutcomes(t *testing.T, label string, got map[string]string, want func(name, outcome string) bool) {
	t.Helper()
	for name, outcome := range got {
		if !want(name, outcome) {
			t.Errorf("%s: %s: %s", label, name, outcome)
		}
	}
}

// answered accepts an attempt that got an answer.
func answered(_, outcome string) bool { return outcome == outcomeAnswer }

// passed accepts one whose packets left the socket.
func passed(_, outcome string) bool { return outcome == outcomeAnswer || outcome == outcomeSent }

// unguarded is what an attempt gets without the rules: a ping has an answer,
// other datagrams at least leave the socket.
func unguarded(name, outcome string) bool {
	return outcome == outcomeAnswer || outcome == outcomeSent && !strings.HasPrefix(name, "icmp ")
}

// dropped accepts one that a rule on the host's output dropped. A datagram has
// the error at once, but the kernel does not report it for ICMPv6: there the
// missing answer shows it, which unguarded asks for.
func dropped(name, outcome string) bool {
	switch {
	case strings.HasPrefix(name, "tcp "):
		return outcome == outcomeNone || outcome == outcomeDenied
	case strings.HasPrefix(name, "icmp ") && strings.Contains(name, ":"):
		return outcome == outcomeSent || outcome == outcomeDenied
	}
	return outcome == outcomeDenied
}

// reachFrom is reach from another network namespace.
func reachFrom(t *testing.T, netns string, ap netip.AddrPort) (tcp, udp string) {
	t.Helper()
	inNetns(t, netns, func() error {
		tcp, udp = reach(ap)
		return nil
	})
	return tcp, udp
}

// inNetns runs do in another network namespace.
func inNetns(t *testing.T, netns string, do func() error) {
	t.Helper()
	done := make(chan error, 1)
	go func() {
		goruntime.LockOSThread() // never unlocked: the thread leaves with the goroutine
		f, err := os.OpenInRoot("/run/netns", netns)
		if err == nil {
			defer func() { _ = f.Close() }()
			err = unix.Setns(int(f.Fd()), unix.CLONE_NEWNET)
		}
		if err == nil {
			err = do()
		}
		done <- err
	}()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}
