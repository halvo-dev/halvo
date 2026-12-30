package hostnet

import (
	"net/netip"
	"os"
	"testing"

	"golang.org/x/sys/unix"
)

// A port that the daemon needs is found at the process that holds it, whichever
// kind of TCP it uses and whether it listens or not. UDP has ports of its own.
//
// Task: TASK-0559 AC-02
func TestHoldsPort(t *testing.T) {
	loopback := addr("127.0.0.1")
	for name, tt := range map[string]struct {
		kind, proto int
		want        bool
	}{
		"TCP":           {unix.SOCK_STREAM, unix.IPPROTO_TCP, true},
		"Multipath TCP": {unix.SOCK_STREAM, unix.IPPROTO_MPTCP, true},
		"UDP":           {unix.SOCK_DGRAM, unix.IPPROTO_UDP, false},
	} {
		fd, err := unix.Socket(unix.AF_INET, tt.kind|unix.SOCK_CLOEXEC, tt.proto)
		if err != nil && tt.proto == unix.IPPROTO_MPTCP {
			t.Logf("this kernel has no Multipath TCP: %v", err)
			continue
		}
		if err != nil {
			t.Fatal(name, err)
		}
		defer func() { _ = unix.Close(fd) }()
		if err = unix.Bind(fd, &unix.SockaddrInet4{Addr: loopback.As4()}); err != nil {
			t.Fatal(name, err)
		}
		sa, err := unix.Getsockname(fd)
		if err != nil {
			t.Fatal(name, err)
		}
		port := uint16(sa.(*unix.SockaddrInet4).Port) //nolint:gosec // a port
		for want, held := range map[netip.AddrPort]bool{
			netip.AddrPortFrom(loopback, port):                          tt.want,
			netip.AddrPortFrom(netip.IPv4Unspecified(), port):           tt.want,
			netip.AddrPortFrom(addr("127.0.0.2"), port):                 false,
			netip.AddrPortFrom(netip.IPv4Unspecified(), max(port, 2)-1): false,
		} {
			if got := holds(t.Context(), os.Getpid(), want); got != held {
				t.Errorf("%s on %d: holds %s: %v, want %v", name, port, want, got, held)
			}
		}
	}
}
