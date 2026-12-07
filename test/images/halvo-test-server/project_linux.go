//go:build linux

package main

import (
	"net/netip"
	"os"
	"syscall"
	"unsafe"
)

// fsxattr is struct fsxattr of <linux/fs.h>.
type fsxattr struct {
	xflags, extsize, nextents, projid, cowextsize uint32
	pad                                           [8]byte
}

// FS_IOC_FSGETXATTR and FS_IOC_FSSETXATTR (asm-generic numbering: amd64,
// arm64 — the test image's platforms).
const (
	fsIocGetxattr = 0x801c581f
	fsIocSetxattr = 0x401c5820
)

func setProject(f *os.File, id uint32) error {
	var x fsxattr
	if _, _, e := syscall.Syscall(syscall.SYS_IOCTL, f.Fd(), fsIocGetxattr, uintptr(unsafe.Pointer(&x))); e != 0 { //nolint:gosec // ioctl ABI
		return e
	}
	x.projid = id
	if _, _, e := syscall.Syscall(syscall.SYS_IOCTL, f.Fd(), fsIocSetxattr, uintptr(unsafe.Pointer(&x))); e != 0 { //nolint:gosec // ioctl ABI
		return e
	}
	return nil
}

// ping sends one ICMP (or ICMPv6) echo request to a literal address over an
// unprivileged datagram ICMP socket (no CAP_NET_RAW; Docker allows it with
// net.ipv4.ping_group_range) and waits 2 s for the echo reply (SPEC-0005
// S-15 regression).
func ping(target netip.Addr) string {
	family, proto, request, reply := syscall.AF_INET6, syscall.IPPROTO_ICMPV6, byte(128), byte(129)
	var sa syscall.Sockaddr = &syscall.SockaddrInet6{Addr: target.As16()}
	if target.Is4() {
		family, proto, request, reply = syscall.AF_INET, syscall.IPPROTO_ICMP, 8, 0
		sa = &syscall.SockaddrInet4{Addr: target.As4()}
	}
	fd, err := syscall.Socket(family, syscall.SOCK_DGRAM|syscall.SOCK_CLOEXEC, proto)
	if err != nil {
		return "ping unsupported: " + errnoName(err)
	}
	defer func() { _ = syscall.Close(fd) }()
	tv := syscall.Timeval{Sec: 2}
	if err = syscall.SetsockoptTimeval(fd, syscall.SOL_SOCKET, syscall.SO_RCVTIMEO, &tv); err != nil {
		return "ping unsupported: " + errnoName(err)
	}
	// The kernel sets the identifier and the checksum of a ping socket.
	msg := []byte{request, 0, 0, 0, 0, 0, 0, 1, 'h', 'a', 'l', 'v', 'o'}
	if err = syscall.Sendto(fd, msg, 0, sa); err != nil {
		return "ping failed: " + errnoName(err)
	}
	buf := make([]byte, 512)
	for {
		n, _, err := syscall.Recvfrom(fd, buf, 0)
		if err != nil {
			return "ping failed: no reply"
		}
		if n >= 8 && buf[0] == reply {
			return "ping ok"
		}
	}
}
