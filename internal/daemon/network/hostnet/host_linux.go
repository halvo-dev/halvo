package hostnet

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"
)

const cgroupRoot = "/sys/fs/cgroup"

// System is systemd and the kernel of this node.
type System struct{}

// systemctl runs without a shell; the name of a slice is made of a validated
// server ID (S-12).
func systemctl(ctx context.Context, verb, name string) error {
	cmd := exec.CommandContext(ctx, "systemctl", verb, "--", name) //nolint:gosec // fixed program; the name is daemon-generated (S-12)
	cmd.Env = []string{"PATH=/usr/sbin:/usr/bin:/sbin:/bin", "LC_ALL=C"}
	out, err := cmd.CombinedOutput()
	if err != nil {
		line, _, _ := strings.Cut(strings.TrimSpace(string(out)), "\n")
		return fmt.Errorf("systemctl %s: %w: %.200s", verb, err, line)
	}
	return nil
}

// StartSlice creates the slice. It has no unit file: systemd makes one up.
func (System) StartSlice(ctx context.Context, name string) error {
	return systemctl(ctx, "start", name)
}

// StopSlice removes the slice.
func (System) StopSlice(ctx context.Context, name string) error {
	return systemctl(ctx, "stop", name)
}

// Cgroup identifies the cgroup at path.
func (System) Cgroup(path string) (Cgroup, bool, error) {
	dir := filepath.Join(cgroupRoot, path)
	var st unix.Stat_t
	if err := unix.Stat(dir, &st); err != nil {
		return Cgroup{}, false, err
	}
	events, err := os.ReadFile(filepath.Join(dir, "cgroup.events")) //nolint:gosec // daemon-generated path
	if err != nil {
		return Cgroup{}, false, err
	}
	return Cgroup{Dev: uint64(st.Dev), Ino: st.Ino}, !strings.Contains("\n"+string(events), "\npopulated 0\n"), nil //nolint:unconvert // the type of Dev depends on the architecture
}

// CgroupOf is the cgroup of a process, below the root.
func (System) CgroupOf(pid int) (string, error) {
	if pid <= 1 {
		return "", errors.New("no process")
	}
	b, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/cgroup")
	if err != nil {
		return "", err
	}
	for line := range strings.SplitSeq(string(b), "\n") {
		if path, ok := strings.CutPrefix(line, "0::/"); ok {
			return path, nil
		}
	}
	return "", errors.New("no cgroup v2")
}

// Idle reads the number of cgroups below path. A socket keeps the cgroup that it
// was made in as a dying one; so do other things for a while, like cached files.
func (System) Idle(path string) (bool, error) {
	stat, err := os.ReadFile(filepath.Join(cgroupRoot, path, "cgroup.stat")) //nolint:gosec // daemon-generated path
	text := "\n" + string(stat)
	return strings.Contains(text, "\nnr_descendants 0\n") && strings.Contains(text, "\nnr_dying_descendants 0\n"), err
}

// unprivilegedPort is the first port that a program without privileges can use.
func unprivilegedPort() int {
	b, err := os.ReadFile("/proc/sys/net/ipv4/ip_unprivileged_port_start")
	if port, e := strconv.Atoi(strings.TrimSpace(string(b))); err == nil && e == nil {
		return port
	}
	return 1024
}

// Bindable tries the address for TCP and UDP, as the game will. The daemon itself
// can use every port, the game cannot.
func (System) Bindable(ap netip.AddrPort) error {
	if first := unprivilegedPort(); int(ap.Port()) < first {
		return fmt.Errorf("%w: port %d needs privileges that no server has; the first port without them is %d", Code("allocation_unavailable"), ap.Port(), first)
	}
	suffix := "6"
	if ap.Addr().Is4() {
		suffix = "4"
	}
	l, err := net.ListenTCP("tcp"+suffix, net.TCPAddrFromAddrPort(ap))
	if err == nil {
		_ = l.Close()
		var u *net.UDPConn
		if u, err = net.ListenUDP("udp"+suffix, net.UDPAddrFromAddrPort(ap)); err == nil {
			_ = u.Close()
			return nil
		}
	}
	if errors.Is(err, syscall.EADDRINUSE) {
		return Code("allocation_in_use")
	}
	return fmt.Errorf("%w: %w", Code("allocation_unavailable"), err)
}

// Holders returns the servers in network mode HOST that hold a TCP port of the
// node which the daemon needs for a listener on ap, whether they listen on it or
// have only bound it. A socket that no process has open is not found. ctx bounds
// the search: a server decides how many descriptors there are (S-07).
func Holders(ctx context.Context, ap netip.AddrPort) ([]string, error) {
	root := filepath.Join(cgroupRoot, ParentPath)
	dirs, err := os.ReadDir(root)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []string
	for _, d := range dirs {
		id, ok := SliceServer(d.Name())
		if !ok || !d.IsDir() {
			continue
		}
		pids, err := processes(filepath.Join(root, d.Name()))
		if err != nil {
			return out, err
		}
		for _, pid := range pids {
			if ctx.Err() != nil {
				return out, ctx.Err()
			}
			if holds(ctx, pid, ap) {
				out = append(out, id)
				break
			}
		}
	}
	return out, nil
}

func processes(dir string) ([]int, error) {
	var pids []int
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return nil // it ended meanwhile
			}
			return err
		}
		if d.IsDir() || d.Name() != "cgroup.procs" {
			return nil
		}
		b, err := os.ReadFile(path) //nolint:gosec // below the daemon's own slices
		if err != nil {
			return nil //nolint:nilerr // the container ended meanwhile
		}
		for _, line := range strings.Fields(string(b)) {
			if pid, e := strconv.Atoi(line); e == nil && pid > 1 {
				pids = append(pids, pid)
			}
		}
		return nil
	})
	return pids, err
}

// holds reports whether a socket of the process is bound to the port. The
// socket is asked itself: the tables in /proc/net show no socket that is bound
// but does not listen.
func holds(ctx context.Context, pid int, want netip.AddrPort) bool {
	fds, err := os.Open("/proc/" + strconv.Itoa(pid) + "/fd")
	if err != nil {
		return false
	}
	defer func() { _ = fds.Close() }()
	pidfd, err := unix.PidfdOpen(pid, 0)
	if err != nil {
		return false
	}
	defer func() { _ = unix.Close(pidfd) }()
	for {
		names, err := fds.Readdirnames(256)
		for _, name := range names {
			fd, e := strconv.Atoi(name)
			if e != nil {
				continue
			}
			if target, e := os.Readlink(filepath.Join(fds.Name(), name)); e != nil || !strings.HasPrefix(target, "socket:[") {
				continue
			}
			if bound, ok := boundTo(pidfd, fd); ok && bound.Port() == want.Port() && overlaps(bound.Addr(), want.Addr()) {
				return true
			}
		}
		if err != nil || ctx.Err() != nil {
			return false // the end of the list, or the process ended
		}
	}
}

func overlaps(a, b netip.Addr) bool {
	a, b = a.Unmap(), b.Unmap()
	return a.IsUnspecified() || b.IsUnspecified() || a == b
}

// boundTo is the local address of a TCP socket of another process.
func boundTo(pidfd, fd int) (netip.AddrPort, bool) {
	own, err := unix.PidfdGetfd(pidfd, fd, 0)
	if err != nil {
		return netip.AddrPort{}, false
	}
	defer func() { _ = unix.Close(own) }()
	// Multipath TCP holds the same ports; a listener of a Go program is one by
	// default where the kernel has it.
	if proto, err := unix.GetsockoptInt(own, unix.SOL_SOCKET, unix.SO_PROTOCOL); err != nil || proto != unix.IPPROTO_TCP && proto != unix.IPPROTO_MPTCP {
		return netip.AddrPort{}, false
	}
	sa, err := unix.Getsockname(own)
	if err != nil {
		return netip.AddrPort{}, false
	}
	switch v := sa.(type) {
	case *unix.SockaddrInet4:
		return netip.AddrPortFrom(netip.AddrFrom4(v.Addr), uint16(v.Port)), true //nolint:gosec // a port
	case *unix.SockaddrInet6:
		return netip.AddrPortFrom(netip.AddrFrom16(v.Addr), uint16(v.Port)), true //nolint:gosec // a port
	}
	return netip.AddrPort{}, false
}
