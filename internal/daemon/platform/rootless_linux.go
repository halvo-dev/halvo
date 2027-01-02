//go:build linux

package platform

import (
	"bufio"
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	goruntime "runtime"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sys/unix"

	"github.com/halvo/halvo/internal/daemon/idmap"
	"github.com/halvo/halvo/internal/daemon/network"
)

// loopbackTimeout bounds the test of --disable-host-loopback. A refused
// connection answers at once.
const loopbackTimeout = 2 * time.Second

// rootlessProcess is the dockerd behind a socket and its RootlessKit. The PID
// file descriptors tell whether a PID still means the same process.
type rootlessProcess struct {
	dockerd, kit     int
	dockerdFD, kitFD int
	uid, gid         uint32
	options          rootlessKit
}

func (p *rootlessProcess) Close() error {
	_ = unix.Close(p.kitFD)
	return unix.Close(p.dockerdFD)
}

// alive reports that no PID was reused since they were opened.
func (p *rootlessProcess) alive() error {
	for _, fd := range []int{p.dockerdFD, p.kitFD} {
		if err := unix.PidfdSendSignal(fd, 0, nil, 0); err != nil { // signal 0 only looks
			return fmt.Errorf("rootless Docker ended while it was examined: %w", err)
		}
	}
	return nil
}

// findRootless asks the kernel who listens on the socket of Docker, and looks
// for the RootlessKit above it.
func findRootless(ctx context.Context, socket string) (*rootlessProcess, error) {
	conn, err := dialRootless(ctx, socket)
	if err != nil {
		return nil, err
	}
	defer func() { _ = conn.Close() }()
	return rootlessBehind(conn)
}

func dialRootless(ctx context.Context, socket string) (*net.UnixConn, error) {
	conn, err := new(net.Dialer).DialContext(ctx, "unix", socket)
	if err != nil {
		return nil, fmt.Errorf("the socket of rootless Docker: %w", err)
	}
	return conn.(*net.UnixConn), nil
}

// rootlessBehind is findRootless for an open connection.
func rootlessBehind(conn *net.UnixConn) (*rootlessProcess, error) {
	raw, err := conn.SyscallConn()
	if err != nil {
		return nil, err
	}
	var peer *unix.Ucred
	if cerr := raw.Control(func(fd uintptr) { peer, err = unix.GetsockoptUcred(int(fd), unix.SOL_SOCKET, unix.SO_PEERCRED) }); cerr != nil || err != nil {
		return nil, errors.Join(cerr, err)
	}
	p := &rootlessProcess{dockerd: int(peer.Pid), uid: peer.Uid, gid: peer.Gid}
	if p.dockerdFD, err = unix.PidfdOpen(p.dockerd, 0); err != nil {
		return nil, fmt.Errorf("the process behind the socket of rootless Docker: %w", err)
	}
	// The outermost RootlessKit is the one outside the namespaces: it starts
	// itself again inside them.
	for pid, depth := p.dockerd, 0; depth < 8; depth++ {
		if pid, err = parentPID(pid); err != nil || pid <= 1 {
			break
		}
		exe, err := os.Readlink(procFile(pid, "exe"))
		if name := filepath.Base(exe); err == nil && (name == "rootlesskit" || name == "docker-rootlesskit") {
			p.kit = pid
		}
	}
	if p.kit == 0 {
		_ = unix.Close(p.dockerdFD)
		return nil, errors.New("rootless Docker does not run below RootlessKit; set it up with dockerd-rootless.sh")
	}
	if p.kitFD, err = unix.PidfdOpen(p.kit, 0); err != nil {
		_ = unix.Close(p.dockerdFD)
		return nil, fmt.Errorf("RootlessKit: %w", err)
	}
	line, err := readForeign(procFile(p.kit, "cmdline"), maxProcFile)
	if err == nil {
		err = p.alive()
	}
	if err != nil {
		_ = p.Close()
		return nil, fmt.Errorf("RootlessKit: %w", err)
	}
	p.options = parseRootlessKit(strings.Split(strings.TrimSuffix(string(line), "\x00"), "\x00"))
	return p, nil
}

// maxProcFile bounds the command line and the environment of a process.
const maxProcFile = 1 << 20

// readForeign reads a file whose path or content the user of Docker controls.
// It waits for nobody at a pipe and follows no link at the end of the path.
func readForeign(path string, limit int) ([]byte, error) {
	fd, err := unix.Open(path, unix.O_RDONLY|unix.O_NONBLOCK|unix.O_NOFOLLOW|unix.O_NOCTTY|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: path, Err: err}
	}
	f := os.NewFile(uintptr(fd), path)
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a regular file", path)
	}
	b, err := io.ReadAll(io.LimitReader(f, int64(limit)+1))
	if err != nil {
		return nil, err
	}
	if len(b) > limit {
		return nil, fmt.Errorf("%s is larger than %d bytes", path, limit)
	}
	return b, nil
}

func procFile(pid int, name string) string { return "/proc/" + strconv.Itoa(pid) + "/" + name }

func cgroupFile(dir, name string) string { return filepath.Join(cgroupRoot, dir, name) }

func parentPID(pid int) (int, error) {
	b, err := os.ReadFile(procFile(pid, "status"))
	if err != nil {
		return 0, err
	}
	for line := range strings.Lines(string(b)) {
		if value, ok := strings.CutPrefix(line, "PPid:"); ok {
			return strconv.Atoi(strings.TrimSpace(value))
		}
	}
	return 0, errors.New("no parent process")
}

// mapping is the ID mapping of the containers, from the kernel.
func (p *rootlessProcess) mapping() (idmap.Mapping, error) {
	uids, err := os.ReadFile(procFile(p.dockerd, "uid_map"))
	if err != nil {
		return idmap.Mapping{}, err
	}
	gids, err := os.ReadFile(procFile(p.dockerd, "gid_map"))
	if err != nil {
		return idmap.Mapping{}, err
	}
	m, err := idmap.Rootless(string(uids), string(gids))
	if err != nil {
		return idmap.Mapping{}, err
	}
	return m, p.alive()
}

// controllers are the cgroup controllers that systemd hands to the user of
// Docker. The limits of the servers can use no others.
func (p *rootlessProcess) controllers() ([]string, error) {
	b, err := os.ReadFile(procFile(p.dockerd, "cgroup"))
	if err != nil {
		return nil, err
	}
	dir, err := delegatedCgroup(string(b), p.uid)
	if err != nil {
		return nil, err
	}
	b, err = os.ReadFile(cgroupFile(dir, "cgroup.controllers"))
	if err != nil {
		return nil, err
	}
	return strings.Fields(string(b)), p.alive()
}

// netns opens the network namespace of the containers. With --detach-netns it
// is a file that exists only in the mount namespace of dockerd.
func (p *rootlessProcess) netns() (*rootlessNS, error) {
	path, flags := procFile(p.dockerd, "ns/net"), unix.O_RDONLY|unix.O_CLOEXEC
	if p.options.DetachNetns {
		// O_NONBLOCK: the directory belongs to the user of Docker, who could
		// put a pipe there. What it is gets checked below.
		path, flags = filepath.Join(procFile(p.dockerd, "root"), p.options.StateDir, "netns"), flags|unix.O_NOFOLLOW|unix.O_NONBLOCK
	}
	fd, err := unix.Open(path, flags, 0)
	if err != nil {
		return nil, fmt.Errorf("the network namespace of rootless Docker: %w", err)
	}
	ns := &rootlessNS{fd: fd}
	if err = ns.check(p); err == nil {
		err = p.alive()
	}
	if err != nil {
		_ = ns.Close()
		return nil, fmt.Errorf("the network namespace of rootless Docker: %w", err)
	}
	return ns, nil
}

// rootlessNS is an open network namespace.
type rootlessNS struct {
	fd int
	id netnsID
}

func (n *rootlessNS) ID() netnsID  { return n.id }
func (n *rootlessNS) Close() error { return unix.Close(n.fd) }

// check makes sure that the file is a network namespace, not the one of this
// machine, and that it belongs to the user namespace of dockerd.
func (n *rootlessNS) check(p *rootlessProcess) error {
	fd := n.fd
	var fs unix.Statfs_t
	if err := unix.Fstatfs(fd, &fs); err != nil || fs.Type != unix.NSFS_MAGIC {
		return errors.Join(errors.New("not a namespace"), err)
	}
	if kind, err := unix.IoctlRetInt(fd, unix.NS_GET_NSTYPE); err != nil || kind != unix.CLONE_NEWNET {
		return errors.Join(errors.New("not a network namespace"), err)
	}
	var st, own unix.Stat_t
	if err := errors.Join(unix.Fstat(fd, &st), unix.Stat("/proc/self/ns/net", &own)); err != nil {
		return err
	}
	if st.Dev == own.Dev && st.Ino == own.Ino {
		return errors.New("it is the one of this machine")
	}
	owner, err := unix.IoctlRetInt(fd, unix.NS_GET_USERNS)
	if err != nil {
		return fmt.Errorf("its owner: %w", err)
	}
	defer func() { _ = unix.Close(owner) }()
	var user, docker unix.Stat_t
	if err := errors.Join(unix.Fstat(owner, &user), unix.Stat(procFile(p.dockerd, "ns/user"), &docker)); err != nil {
		return err
	}
	if user.Dev != docker.Dev || user.Ino != docker.Ino {
		return errors.New("it belongs to another user namespace than Docker")
	}
	n.id = netnsID{Dev: st.Dev, Ino: st.Ino}
	return nil
}

func (n *rootlessNS) Write(ctx context.Context, script string) error {
	cmd := exec.CommandContext(ctx, "nsenter", enterNetns, "nft", "-f", "-")
	cmd.Stdin = strings.NewReader(script)
	if _, err := n.nft(ctx, cmd); err != nil {
		return network.ScriptError(script, err)
	}
	return nil
}

func (n *rootlessNS) List(ctx context.Context) ([]byte, error) {
	return n.nft(ctx, exec.CommandContext(ctx, "nsenter", enterNetns, "nft", "-j", "list", "table", "inet", guardTable))
}

func (n *rootlessNS) ListHost(ctx context.Context) ([]byte, error) {
	return n.nft(ctx, exec.CommandContext(ctx, "nsenter", enterNetns, "nft", "-j", "list", "table", "inet", hostTable))
}

// enterNetns names the first of exec.Cmd.ExtraFiles: the namespace is entered
// through the open file, never through a path that can have changed.
const enterNetns = "--net=/proc/self/fd/3"

func (n *rootlessNS) nft(ctx context.Context, cmd *exec.Cmd) ([]byte, error) {
	fd, err := unix.FcntlInt(uintptr(n.fd), unix.F_DUPFD_CLOEXEC, 3)
	if err != nil {
		return nil, err
	}
	netns := os.NewFile(uintptr(fd), "netns")
	defer func() { _ = netns.Close() }()
	cmd.Env = []string{"PATH=/usr/sbin:/usr/bin:/sbin:/bin", "LC_ALL=C"}
	cmd.ExtraFiles = []*os.File{netns}
	out, err := runBounded(cmd, maxListing)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, fmt.Errorf("rootless: nft in the network namespace of Docker: %w", err)
	}
	return out, nil
}

// maxListing bounds the listing of a table, to which the user of Docker can add
// rules.
const maxListing = 4 << 20

// runBounded runs cmd and ends it as soon as it writes more than limit bytes.
func runBounded(cmd *exec.Cmd, limit int) ([]byte, error) {
	out, errOut := &boundedOutput{cmd: cmd, limit: limit}, &boundedOutput{cmd: cmd, limit: 64 << 10}
	cmd.Stdout, cmd.Stderr = out, errOut
	err := cmd.Run()
	if out.over || errOut.over {
		return nil, errOutput
	}
	if err != nil {
		first, _, _ := strings.Cut(strings.TrimSpace(errOut.buf.String()), "\n")
		return nil, fmt.Errorf("%w: %s", err, first)
	}
	return out.buf.Bytes(), nil
}

var errOutput = errors.New("too much output")

// boundedOutput has only the method Write: with the ReadFrom of its buffer
// io.Copy would pass it by.
type boundedOutput struct {
	buf   bytes.Buffer
	cmd   *exec.Cmd
	limit int
	over  bool
}

func (b *boundedOutput) Write(p []byte) (int, error) {
	if b.buf.Len()+len(p) > b.limit {
		b.over = true
		_ = b.cmd.Process.Kill()
		return 0, errOutput
	}
	return b.buf.Write(p)
}

// do runs fn on a thread in the namespace, which ends with it.
func (n *rootlessNS) do(fn func() error) error {
	result := make(chan error, 1)
	go n.enter(fn, result)
	return <-result
}

func (n *rootlessNS) enter(fn func() error, result chan<- error) {
	goruntime.LockOSThread()
	if unix.Gettid() == unix.Getpid() {
		// The main thread never ends, and /proc/self shows its namespaces: it
		// stays here, occupied, while another thread does the work.
		defer goruntime.UnlockOSThread()
		done := make(chan error, 1)
		go n.enter(fn, done)
		result <- <-done
		return
	}
	// Never unlocked: the thread must not come back.
	if err := unix.Setns(n.fd, unix.CLONE_NEWNET); err != nil {
		result <- fmt.Errorf("setns: %w", err)
		return
	}
	result <- fn()
}

// hasBridge reports whether the bridge of the servers is in the namespace.
func (n *rootlessNS) hasBridge(name string) error {
	return n.do(func() error {
		if _, err := net.InterfaceByName(name); err != nil {
			return fmt.Errorf("the bridge %s of the servers is not in the network namespace of rootless Docker: %w", name, err)
		}
		return nil
	})
}

// loopbackClosed proves --disable-host-loopback: halvod listens on 127.0.0.1,
// and nothing in the namespace may reach it through the gateway.
func (n *rootlessNS) loopbackClosed(ctx context.Context) error {
	listener, err := new(net.ListenConfig).Listen(ctx, "tcp4", "127.0.0.1:0")
	if err != nil {
		return err
	}
	defer func() { _ = listener.Close() }()
	at, err := netip.ParseAddrPort(listener.Addr().String())
	if err != nil {
		return err
	}
	return n.do(func() error {
		routes, err := readForeign("/proc/thread-self/net/route", maxProcFile)
		if err != nil {
			return err
		}
		gateway, err := defaultGateway(string(routes))
		if err != nil {
			return err
		}
		return refusesConnection(netip.AddrPortFrom(gateway, at.Port()), loopbackTimeout)
	})
}

// refusesConnection connects on this thread; package net would use another one,
// outside the namespace.
func refusesConnection(to netip.AddrPort, timeout time.Duration) error {
	fd, err := unix.Socket(unix.AF_INET, unix.SOCK_STREAM|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		return err
	}
	defer func() { _ = unix.Close(fd) }()
	limit := unix.NsecToTimeval(timeout.Nanoseconds())
	if err := unix.SetsockoptTimeval(fd, unix.SOL_SOCKET, unix.SO_SNDTIMEO, &limit); err != nil {
		return err
	}
	if unix.Connect(fd, &unix.SockaddrInet4{Port: int(to.Port()), Addr: to.Addr().As4()}) == nil {
		return errors.New("servers can reach the services on 127.0.0.1 of this machine through the gateway of RootlessKit, although it runs with --disable-host-loopback; update slirp4netns and restart Docker")
	}
	return nil
}

// defaultGateway reads the IPv4 default route of /proc/net/route.
func defaultGateway(routes string) (netip.Addr, error) {
	s := bufio.NewScanner(strings.NewReader(routes))
	for s.Scan() {
		f := strings.Fields(s.Text())
		if len(f) < 8 || f[1] != "00000000" || f[7] != "00000000" {
			continue
		}
		if b, err := hex.DecodeString(f[2]); err == nil && len(b) == 4 && !bytes.Equal(b, make([]byte, 4)) {
			return netip.AddrFrom4([4]byte{b[3], b[2], b[1], b[0]}), nil // little-endian
		}
	}
	return netip.Addr{}, errors.New("no default route in the network namespace of rootless Docker")
}

// hostPrefixes are the addresses of this machine and the networks of bridges
// that lead nowhere else, such as those of another Docker. A bridge with the
// default route is the way to the network outside and stays open.
func hostPrefixes() ([]netip.Prefix, error) {
	interfaces, err := net.Interfaces()
	if err != nil {
		return nil, err
	}
	uplinks, err := uplinkNames()
	if err != nil {
		return nil, err
	}
	var out []netip.Prefix
	for _, i := range interfaces {
		addrs, err := i.Addrs()
		if err != nil {
			return nil, err
		}
		_, err = os.Stat(filepath.Join(sysRoot, "class/net", i.Name, "bridge"))
		inner := err == nil && !uplinks[i.Name]
		for _, a := range addrs {
			n, ok := a.(*net.IPNet)
			if !ok {
				continue
			}
			addr, ok := netip.AddrFromSlice(n.IP)
			if !ok {
				return nil, fmt.Errorf("the address %s of %s", a, i.Name)
			}
			addr = addr.Unmap()
			out = append(out, netip.PrefixFrom(addr, addr.BitLen()))
			if ones, bits := n.Mask.Size(); inner && bits == addr.BitLen() && ones > 0 {
				out = append(out, netip.PrefixFrom(addr, ones).Masked())
			}
		}
	}
	return out, nil
}

// uplinkNames are the interfaces with a default route.
func uplinkNames() (map[string]bool, error) {
	out := map[string]bool{}
	for _, table := range []struct {
		file                     string
		fields, device, dst, len int
		zero                     string
	}{
		{"/proc/net/route", 8, 0, 1, 7, "00000000"},
		{"/proc/net/ipv6_route", 10, 9, 0, 1, "00"},
	} {
		b, err := os.ReadFile(table.file)
		if errors.Is(err, os.ErrNotExist) {
			continue // no IPv6
		}
		if err != nil {
			return nil, err
		}
		for line := range strings.Lines(string(b)) {
			f := strings.Fields(line)
			if len(f) >= table.fields && strings.Trim(f[table.dst], "0") == "" && f[table.len] == table.zero && f[table.device] != "lo" {
				out[f[table.device]] = true
			}
		}
	}
	return out, nil
}

// sees makes sure that path is the same file for dockerd as for halvod.
func (p *rootlessProcess) sees(path string) error {
	var here, there unix.Stat_t
	if err := unix.Lstat(path, &here); err != nil {
		return err
	}
	if err := unix.Lstat(filepath.Join(procFile(p.dockerd, "root"), path), &there); err != nil || here.Dev != there.Dev || here.Ino != there.Ino {
		return errors.Join(fmt.Errorf("rootless Docker does not see the mounts of this machine below %s: make its mount shared (mount --make-rshared /) and restart Docker", filepath.Dir(path)), err)
	}
	return p.alive()
}
