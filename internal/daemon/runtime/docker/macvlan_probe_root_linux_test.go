//go:build linux && halvo_root

package docker

import (
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"os"
	"strings"
	"syscall"
	"testing"

	"github.com/halvo/halvo/internal/daemon/network/macvlan"
	"golang.org/x/sys/unix"
)

// TestMain lets the test binary serve as the netns holder (D4: the holder
// image is built from the running binary, here the test binary) and as the
// in-netns privilege probe of the macvlan root tests, and as the netprobe of the
// servers behind other networks.
func TestMain(m *testing.M) {
	if len(os.Args) == 2 {
		switch os.Args[1] {
		case macvlan.HoldCommand:
			macvlan.Hold()
			os.Exit(0)
		case "probe-eperm":
			probeEPERM()
			os.Exit(0)
		}
	}
	if len(os.Args) == 3 && os.Args[1] == tenantCommand {
		if err := tenantMain(strings.Fields(os.Args[2]), os.Stdin); err != nil {
			fmt.Println("failed:", err)
		}
		os.Exit(0)
	}
	if len(os.Args) == 3 && (os.Args[1] == netprobeCommand || os.Args[1] == netprobeWait) {
		if os.Args[1] == netprobeWait {
			netprobeServer(os.Args[2])
		} else {
			netprobe(os.Args[2], os.Stdout)
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

// probeEPERM tries, without capabilities, what a tenant would need to
// escape the guard (AC-02): a raw socket, `ip addr add` (RTM_NEWADDR) and
// `nft flush`/delete (an nf_tables batch); each line reports the errno.
func probeEPERM() {
	report := func(what string, err error) {
		switch {
		case errors.Is(err, unix.EPERM):
			fmt.Println(what + " EPERM")
		case err == nil:
			fmt.Println(what + " ALLOWED")
		default:
			fmt.Println(what + " " + err.Error())
		}
	}
	fd, err := unix.Socket(unix.AF_INET, unix.SOCK_RAW, unix.IPPROTO_ICMP)
	if err == nil {
		_ = unix.Close(fd)
	}
	report("raw", err)
	// Review F13: AF_PACKET (the path to ARP and L2 spoofing) and
	// IP_TRANSPARENT (non-local sources).
	fd, err = unix.Socket(unix.AF_PACKET, unix.SOCK_RAW, int(htons(unix.ETH_P_ALL)))
	if err == nil {
		_ = unix.Close(fd)
	}
	report("packet", err)
	if fd, err = unix.Socket(unix.AF_INET, unix.SOCK_DGRAM, 0); err == nil {
		err = unix.SetsockoptInt(fd, unix.SOL_IP, unix.IP_TRANSPARENT, 1)
		_ = unix.Close(fd)
	}
	report("transparent", err)
	ifindex := 0
	if i, e := net.InterfaceByName("eth0"); e == nil {
		ifindex = i.Index
	}
	addr := make([]byte, 0, 64)
	addr = append(addr, byte(unix.AF_INET), 24, 0, 0)
	addr = binary.NativeEndian.AppendUint32(addr, uint32(ifindex))
	addr = append(addr, rtattr(unix.IFA_LOCAL, []byte{192, 168, 77, 250})...)
	addr = append(addr, rtattr(unix.IFA_ADDRESS, []byte{192, 168, 77, 250})...)
	report("addr", netlinkAck(unix.NETLINK_ROUTE, [][]byte{nlmsg(unix.RTM_NEWADDR, unix.NLM_F_REQUEST|unix.NLM_F_ACK|unix.NLM_F_CREATE|unix.NLM_F_EXCL, 1, addr)}))
	gen := func(family byte, resID uint16) []byte {
		b := []byte{family, 0, 0, 0}
		binary.BigEndian.PutUint16(b[2:], resID)
		return b
	}
	const subsys = 10 // NFNL_SUBSYS_NFTABLES
	del := append(gen(unix.NFPROTO_INET, 0), rtattr(1, append([]byte(macvlan.GuardTable), 0))...)
	report("nft", netlinkAck(unix.NETLINK_NETFILTER, [][]byte{
		nlmsg(0x10, unix.NLM_F_REQUEST, 1, gen(unix.AF_UNSPEC, subsys)),
		nlmsg(subsys<<8|2, unix.NLM_F_REQUEST|unix.NLM_F_ACK, 2, del), // NFT_MSG_DELTABLE
		nlmsg(0x11, unix.NLM_F_REQUEST, 3, gen(unix.AF_UNSPEC, subsys)),
	}))
}

func htons(v uint16) uint16 { return v<<8 | v>>8 }

func rtattr(kind uint16, data []byte) []byte {
	n := 4 + len(data)
	b := make([]byte, 4, (n+3)&^3)
	binary.NativeEndian.PutUint16(b, uint16(n)) //nolint:gosec // bounded test attribute
	binary.NativeEndian.PutUint16(b[2:], kind)
	b = append(b, data...)
	for len(b)%4 != 0 {
		b = append(b, 0)
	}
	return b
}

func nlmsg(kind uint16, flags int, seq uint32, payload []byte) []byte {
	b := make([]byte, 16, 16+len(payload))
	binary.NativeEndian.PutUint32(b, uint32(16+len(payload))) //nolint:gosec // bounded test message
	binary.NativeEndian.PutUint16(b[4:], kind)
	binary.NativeEndian.PutUint16(b[6:], uint16(flags)) //nolint:gosec // netlink flags fit 16 bits
	binary.NativeEndian.PutUint32(b[8:], seq)
	return append(b, payload...)
}

// netlinkAck sends the messages and returns the first error the kernel
// acknowledges (nil for a zero error).
func netlinkAck(proto int, msgs [][]byte) error {
	fd, err := unix.Socket(unix.AF_NETLINK, unix.SOCK_RAW|unix.SOCK_CLOEXEC, proto)
	if err != nil {
		return err
	}
	defer func() { _ = unix.Close(fd) }()
	tv := unix.NsecToTimeval(2e9)
	_ = unix.SetsockoptTimeval(fd, unix.SOL_SOCKET, unix.SO_RCVTIMEO, &tv)
	var all []byte
	for _, m := range msgs {
		all = append(all, m...)
	}
	if err = unix.Sendto(fd, all, 0, &unix.SockaddrNetlink{Family: unix.AF_NETLINK}); err != nil {
		return err
	}
	buf := make([]byte, 1<<16)
	n, _, err := unix.Recvfrom(fd, buf, 0)
	if err != nil {
		return err
	}
	parsed, err := syscall.ParseNetlinkMessage(buf[:n])
	if err != nil {
		return err
	}
	for _, m := range parsed {
		if m.Header.Type == unix.NLMSG_ERROR && len(m.Data) >= 4 {
			if code := int32(binary.NativeEndian.Uint32(m.Data)); code != 0 { //nolint:gosec // errno
				return syscall.Errno(-code) //nolint:gosec // a negative errno from the kernel
			}
			return nil
		}
	}
	return errors.New("no acknowledgement")
}
