// Command halvo-test-server is the static, deliberately small integration
// fixture of M1 and SPEC-0002: besides echo, stop and crash it reads and
// writes files of its volume, prints environment values and its argv.
// SPEC-0004 adds fill (write until the quota stops it), alloc and
// alloc-child (memory for the OOM tests) and chproj (a project-ID change
// from inside the container). SPEC-0005 adds listen (TCP and UDP on a port,
// for port publishing) and egress (one TCP and one UDP exchange with an
// upstream listener, for the forced outgoing address) and ping (one ICMP echo, for the S-15
// regression).
package main

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"os/signal"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

// dataRoot is the server volume (/home/container); argv is the process argv.
// Tests replace both.
var (
	dataRoot = "/home/container"
	argv     = os.Args
)

// volumePath maps a relative path into dataRoot; ".." and absolute paths are
// refused.
func volumePath(p string) (string, bool) {
	if p == "" || strings.HasPrefix(p, "/") {
		return "", false
	}
	clean := path.Clean(p)
	if clean == ".." || strings.HasPrefix(clean, "../") {
		return "", false
	}
	return filepath.Join(dataRoot, clean), true
}

func errnoName(err error) string {
	var errno syscall.Errno
	if errors.As(err, &errno) {
		for name, e := range map[string]syscall.Errno{"ENOSPC": syscall.ENOSPC, "EROFS": syscall.EROFS, "EACCES": syscall.EACCES, "EPERM": syscall.EPERM, "ENOENT": syscall.ENOENT, "EDQUOT": syscall.EDQUOT} {
			if errno == e {
				return name
			}
		}
		return "errno " + strconv.Itoa(int(errno))
	}
	return "error"
}

// writeSyncMiB bounds the file's dirty and in-flight writeback pages. They
// count against the container's memory limit and cannot be reclaimed until
// written back: on the loop-backed XFS test tier an unsynced 300 MiB write
// stayed in writeback as a whole and was OOM-killed under 384 MiB (the loop
// device also charges its backing file's page cache to the same cgroup).
const writeSyncMiB = 16

// writeFile writes mib MiB of zeros, syncing every writeSyncMiB MiB, or
// stops at the first failure.
func writeFile(name string, mib int) string {
	full, ok := volumePath(name)
	if !ok {
		return "write failed: invalid path"
	}
	f, err := os.OpenFile(full, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0600) //nolint:gosec // test fixture: path confined to the volume
	if err != nil {
		return "write failed: " + errnoName(err)
	}
	chunk := make([]byte, 1<<20)
	for i := 0; i < mib; i++ {
		if _, err = f.Write(chunk); err == nil && (i+1)%writeSyncMiB == 0 {
			err = f.Sync()
		}
		if err != nil {
			_ = f.Close()
			return "write failed: " + errnoName(err)
		}
	}
	if err = f.Sync(); err != nil {
		_ = f.Close()
		return "write failed: " + errnoName(err)
	}
	if err = f.Close(); err != nil {
		return "write failed: " + errnoName(err)
	}
	return "write ok"
}

func catFile(name string) string {
	full, ok := volumePath(name)
	if !ok {
		return "cat failed: invalid path"
	}
	f, err := os.Open(full) //nolint:gosec // test fixture: path confined to the volume
	if err != nil {
		return "cat failed: " + errnoName(err)
	}
	defer func() { _ = f.Close() }()
	b, err := io.ReadAll(io.LimitReader(f, 64<<10))
	if err != nil {
		return "cat failed: " + errnoName(err)
	}
	return strings.TrimSuffix(string(b), "\n")
}

type lockedWriter struct {
	mu  sync.Mutex
	out io.Writer
}

func (w *lockedWriter) Write(b []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.out.Write(b)
}

func run(ctx context.Context, in io.Reader, out io.Writer, env func(string) string, signals <-chan os.Signal) int {
	writer := &lockedWriter{out: out}
	greeting := env("HALVO_TEST_GREETING")
	if greeting == "" {
		greeting = "Halvo test server"
	}
	if env("HALVO_TEST_NO_READY") != "1" {
		_, _ = fmt.Fprintln(writer, greeting+" ready")
	}
	done := make(chan struct{})
	defer close(done)
	if env("HALVO_TEST_TICK") == "1" {
		go func() {
			ticker := time.NewTicker(time.Second)
			defer ticker.Stop()
			for {
				select {
				case <-done:
					return
				case <-ctx.Done():
					return
				case <-ticker.C:
					_, _ = fmt.Fprintln(writer, "tick")
				}
			}
		}()
	}
	lines := make(chan string)
	go func() {
		scanner := bufio.NewScanner(in)
		scanner.Buffer(make([]byte, 4096), 65536)
		for scanner.Scan() {
			select {
			case lines <- scanner.Text():
			case <-done:
				return
			case <-ctx.Done():
				return
			}
		}
		close(lines)
	}()
	ignore := false
	for {
		select {
		case <-ctx.Done():
			return 0
		case sig := <-signals:
			if sig != syscall.SIGTERM || !ignore {
				return 0
			}
		case line, ok := <-lines:
			if !ok {
				return 0
			}
			_, _ = fmt.Fprintln(writer, "echo: "+line)
			switch {
			case line == "stop":
				if !ignore {
					return 0
				}
			case line == "crash":
				return 3
			case line == "ignore-stop":
				ignore = true
			case strings.HasPrefix(line, "flood "):
				n, err := strconv.Atoi(strings.TrimPrefix(line, "flood "))
				if err != nil || n < 0 || n > 1024 {
					continue
				}
				state := sha256.Sum256([]byte("Halvo deterministic log rotation fixture"))
				var raw [768]byte
				var chunk [1024]byte
				for i := 0; i < n*1024; i++ {
					select {
					case <-ctx.Done():
						return 0
					default:
					}
					for offset := 0; offset < len(raw); offset += len(state) {
						state = sha256.Sum256(state[:])
						copy(raw[offset:], state[:])
					}
					base64.RawStdEncoding.Encode(chunk[:], raw[:])
					chunk[1023] = 10
					if _, err = writer.Write(chunk[:]); err != nil {
						return 1
					}
				}
			case strings.HasPrefix(line, "swap-loop "):
				name := strings.TrimPrefix(line, "swap-loop ")
				if full, ok := volumePath(name); ok {
					go swapLoop(ctx, done, full)
					_, _ = fmt.Fprintln(writer, "swap-loop started")
				} else {
					_, _ = fmt.Fprintln(writer, "swap-loop failed: invalid path")
				}
			case strings.HasPrefix(line, "cat "):
				_, _ = fmt.Fprintln(writer, catFile(strings.TrimPrefix(line, "cat ")))
			case strings.HasPrefix(line, "write "):
				fields := strings.Fields(strings.TrimPrefix(line, "write "))
				mib := -1
				if len(fields) == 2 {
					mib, _ = strconv.Atoi(fields[1])
				}
				if mib < 0 || mib > 1<<20 {
					_, _ = fmt.Fprintln(writer, "write failed: invalid size")
					continue
				}
				_, _ = fmt.Fprintln(writer, writeFile(fields[0], mib))
			case strings.HasPrefix(line, "env "):
				name := strings.TrimPrefix(line, "env ")
				if value, ok := lookupEnv(env, name); ok {
					_, _ = fmt.Fprintln(writer, "env "+name+"="+value)
				} else {
					_, _ = fmt.Fprintln(writer, "env "+name+" unset")
				}
			case strings.HasPrefix(line, "fill "):
				mib, err := strconv.Atoi(strings.TrimPrefix(line, "fill "))
				if err != nil || mib < 0 || mib > 1<<20 {
					_, _ = fmt.Fprintln(writer, "fill failed: invalid size")
					continue
				}
				_, _ = fmt.Fprintln(writer, fill(mib))
			case strings.HasPrefix(line, "alloc-child "):
				mib, err := strconv.Atoi(strings.TrimPrefix(line, "alloc-child "))
				if err != nil || mib < 0 || mib > 1<<20 {
					_, _ = fmt.Fprintln(writer, "alloc-child failed: invalid size")
					continue
				}
				_, _ = fmt.Fprintln(writer, allocChild(ctx, mib))
			case strings.HasPrefix(line, "alloc "):
				mib, err := strconv.Atoi(strings.TrimPrefix(line, "alloc "))
				if err != nil || mib < 0 || mib > 1<<20 {
					_, _ = fmt.Fprintln(writer, "alloc failed: invalid size")
					continue
				}
				alloc(mib)
				_, _ = fmt.Fprintln(writer, "alloc ok "+strconv.Itoa(mib))
			case line == "chproj":
				_, _ = fmt.Fprintln(writer, chproj())
			case line == "argv":
				b, _ := json.Marshal(argv)
				_, _ = fmt.Fprintln(writer, "argv: "+string(b))
			case strings.HasPrefix(line, "listen "):
				_, _ = fmt.Fprintln(writer, listen(ctx, strings.TrimPrefix(line, "listen ")))
			case strings.HasPrefix(line, "ping "):
				if a, err := netip.ParseAddr(strings.TrimPrefix(line, "ping ")); err != nil {
					_, _ = fmt.Fprintln(writer, "ping failed: invalid address")
				} else {
					_, _ = fmt.Fprintln(writer, ping(a))
				}
			case strings.HasPrefix(line, "egress "):
				_, _ = fmt.Fprintln(writer, egress(ctx, strings.TrimPrefix(line, "egress ")))
			case strings.HasPrefix(line, "dial "):
				dialer := net.Dialer{Timeout: 2 * time.Second}
				conn, err := dialer.DialContext(ctx, "tcp", strings.TrimPrefix(line, "dial "))
				if err != nil {
					_, _ = fmt.Fprintln(writer, "dial failed: connection unavailable")
				} else {
					_ = conn.Close()
					_, _ = fmt.Fprintln(writer, "dial ok")
				}
			case strings.HasPrefix(line, "probe-revocation "):
				go probeRevocation(ctx, done, writer, strings.TrimPrefix(line, "probe-revocation "))
			}
		}
	}
}

// probeRevocation keeps exchanging bytes on one established connection until
// the host firewall revokes it. Its deadlines bound the real-kernel test.
func probeRevocation(ctx context.Context, done <-chan struct{}, out io.Writer, address string) {
	conn, err := (&net.Dialer{Timeout: 2 * time.Second}).DialContext(ctx, "tcp", address)
	if err != nil {
		_, _ = fmt.Fprintln(out, "probe failed")
		return
	}
	defer func() { _ = conn.Close() }()
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	for first := true; ; first = false {
		_ = conn.SetDeadline(time.Now().Add(2 * time.Second))
		var b [1]byte
		_, err = conn.Write([]byte{42})
		if err == nil {
			_, err = io.ReadFull(conn, b[:])
		}
		if err != nil || b[0] != 42 {
			_, _ = fmt.Fprintln(out, "probe blocked")
			return
		}
		if first {
			_, _ = fmt.Fprintln(out, "probe ready")
		}
		select {
		case <-ctx.Done():
			return
		case <-done:
			return
		case <-ticker.C:
		}
	}
}

// listenPort parses a port of 1–65535 in decimal.
func listenPort(s string) (int, bool) {
	p, err := strconv.Atoi(s)
	if err != nil || p < 1 || p > 65535 || strconv.Itoa(p) != s {
		return 0, false
	}
	return p, true
}

// listen serves TCP and UDP on every container address at port until the
// server exits: a TCP connection gets "halvo-test-server tcp <port>\n" and
// is closed; a UDP datagram is answered with "halvo-test-server udp
// <port>\n".
func listen(ctx context.Context, arg string) string {
	port, ok := listenPort(arg)
	if !ok {
		return "listen failed: invalid port"
	}
	address := ":" + strconv.Itoa(port)
	tcp, err := (&net.ListenConfig{}).Listen(ctx, "tcp", address)
	if err != nil {
		return "listen failed: tcp " + errnoName(err)
	}
	udp, err := (&net.ListenConfig{}).ListenPacket(ctx, "udp", address)
	if err != nil {
		_ = tcp.Close()
		return "listen failed: udp " + errnoName(err)
	}
	context.AfterFunc(ctx, func() { _ = tcp.Close(); _ = udp.Close() })
	tcpReply := []byte("halvo-test-server tcp " + arg + "\n")
	udpReply := []byte("halvo-test-server udp " + arg + "\n")
	go func() {
		for {
			conn, err := tcp.Accept()
			if err != nil {
				return
			}
			_ = conn.SetDeadline(time.Now().Add(2 * time.Second))
			_, _ = conn.Write(tcpReply)
			_ = conn.Close()
		}
	}()
	go func() {
		buf := make([]byte, 2048)
		for {
			_, peer, err := udp.ReadFrom(buf)
			if err != nil {
				return
			}
			_, _ = udp.WriteTo(udpReply, peer)
		}
	}()
	return "listen ok " + arg
}

// egress exchanges one line with an upstream listener at a literal
// address:port over TCP and over UDP: it sends "halvo-test-server
// egress\n" and reports the first line of each answer ("egress tcp <answer>
// udp <answer>", "-" for no answer within 2 s). No name is resolved.
func egress(ctx context.Context, arg string) string {
	ap, err := netip.ParseAddrPort(arg)
	if err != nil {
		return "egress failed: invalid address"
	}
	return "egress tcp " + exchange(ctx, "tcp", ap) + " udp " + exchange(ctx, "udp", ap)
}

func exchange(ctx context.Context, network string, ap netip.AddrPort) string {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	conn, err := (&net.Dialer{}).DialContext(ctx, network, ap.String())
	if err != nil {
		return "-"
	}
	defer func() { _ = conn.Close() }()
	deadline, _ := ctx.Deadline()
	_ = conn.SetDeadline(deadline)
	if _, err = io.WriteString(conn, "halvo-test-server egress\n"); err != nil {
		return "-"
	}
	buf := make([]byte, 256)
	n, err := conn.Read(buf)
	if n == 0 && err != nil {
		return "-"
	}
	answer, _, _ := strings.Cut(string(buf[:n]), "\n")
	if answer == "" || strings.ContainsAny(answer, " \t\r") {
		return "-"
	}
	return answer
}

// lookupEnv distinguishes unset from empty for the process environment;
// a test environment function treats empty as unset.
func lookupEnv(env func(string) string, name string) (string, bool) {
	if v := env(name); v != "" {
		return v, true
	}
	return os.LookupEnv(name)
}

// fill appends 1 MiB chunks of random-free data to fill.bin until mib MiB
// are written or a write fails (EDQUOT/ENOSPC at the quota, SPEC-0004
// AC-09); every chunk is synced so the quota sees it.
func fill(mib int) string {
	full, _ := volumePath("fill.bin")
	f, err := os.OpenFile(full, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0600) //nolint:gosec // test fixture: path confined to the volume
	if err != nil {
		return "fill failed: " + errnoName(err) + " after 0 MiB"
	}
	defer func() { _ = f.Close() }()
	chunk := make([]byte, 1<<20)
	for i := range chunk {
		chunk[i] = byte(i)
	}
	for i := 0; i < mib; i++ {
		if _, err = f.Write(chunk); err == nil {
			err = f.Sync()
		}
		if err != nil {
			return "fill failed: " + errnoName(err) + " after " + strconv.Itoa(i) + " MiB"
		}
	}
	return "fill ok " + strconv.Itoa(mib)
}

// held keeps alloc's memory referenced.
var held [][]byte

// alloc allocates mib MiB and touches every page (the server process may be
// OOM-killed by the container limit, SPEC-0004 AC-19).
func alloc(mib int) {
	for i := 0; i < mib; i++ {
		b := make([]byte, 1<<20)
		for j := 0; j < len(b); j += 4096 {
			b[j] = 1
		}
		held = append(held, b)
	}
}

// allocArg runs the alloc-child child mode.
const allocArg = "--halvo-test-alloc"

// allocChild runs a child process that allocates mib MiB (an OOM kill of
// the child must not end the server, SPEC-0004 AC-19).
func allocChild(ctx context.Context, mib int) string {
	exe, err := os.Executable()
	if err != nil {
		return "alloc-child failed: no executable"
	}
	cmd := exec.CommandContext(ctx, exe, allocArg, strconv.Itoa(mib)) //nolint:gosec // test fixture: its own executable
	if err = cmd.Run(); err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			if status, ok := exit.Sys().(syscall.WaitStatus); ok && status.Signaled() {
				return "alloc-child killed: " + status.Signal().String()
			}
		}
		return "alloc-child failed: " + err.Error()
	}
	return "alloc-child ok " + strconv.Itoa(mib)
}

// chproj creates chproj.bin and sets its project ID to 0 with
// FS_IOC_FSSETXATTR (the tenant's attempt to move a file out of its
// project; with userns-remap the kernel refuses it, SPEC-0004 AC-09, D3).
func chproj() string {
	full, _ := volumePath("chproj.bin")
	f, err := os.OpenFile(full, os.O_RDWR|os.O_CREATE, 0600) //nolint:gosec // test fixture: path confined to the volume
	if err != nil {
		return "chproj failed: " + errnoName(err)
	}
	defer func() { _ = f.Close() }()
	if err = setProject(f, 0); err != nil {
		return "chproj failed: " + errnoName(err)
	}
	return "chproj ok"
}

func main() {
	if len(os.Args) == 3 && os.Args[1] == allocArg {
		mib, err := strconv.Atoi(os.Args[2])
		if err != nil {
			os.Exit(2)
		}
		alloc(mib)
		os.Exit(0)
	}
	signals := make(chan os.Signal, 4)
	signal.Notify(signals, syscall.SIGTERM, syscall.SIGINT)
	defer signal.Stop(signals)
	os.Exit(run(context.Background(), os.Stdin, os.Stdout, os.Getenv, signals))
}

// swapLoop races a backup reader with a directory/symlink exchange. Only
// fixture-owned names are changed; cancellation restores the real directory.
func swapLoop(ctx context.Context, done <-chan struct{}, dir string) {
	if os.MkdirAll(dir, 0700) != nil {
		return
	}
	for {
		select {
		case <-ctx.Done():
			return
		case <-done:
			return
		default:
		}
		if swapCycle(dir, nil) != nil {
			return
		}
	}
}

// swapCycle has a deterministic observation seam for the race fixture test.
func swapCycle(dir string, observe func() error) (err error) {
	parked := dir + ".halvo-swap"
	if _, e := os.Lstat(parked); !errors.Is(e, os.ErrNotExist) {
		return errors.New("swap name already exists")
	}
	if err = os.Rename(dir, parked); err != nil {
		return err
	}
	if err = os.Symlink("/etc", dir); err != nil {
		_ = os.Rename(parked, dir)
		return err
	}
	defer func() {
		remove := os.Remove(dir)
		restore := os.Rename(parked, dir)
		err = errors.Join(err, remove, restore)
	}()
	if observe != nil {
		return observe()
	}
	return nil
}
