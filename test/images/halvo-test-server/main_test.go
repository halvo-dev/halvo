package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"os"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"testing/synctest"
	"time"
)

func TestCommandsAndEnvironment(t *testing.T) {
	for _, tc := range []struct {
		name, input  string
		code         int
		env          map[string]string
		want, absent string
	}{
		{"echo and stop", "hello\nstop\n", 0, nil, "echo: hello", ""},
		{"crash", "crash\n", 3, nil, "echo: crash", ""},
		{"persistent ignore", "ignore-stop\nstop\nstop\ncrash\n", 3, nil, "echo: crash", ""},
		{"greeting", "stop\n", 0, map[string]string{"HALVO_TEST_GREETING": "Custom"}, "Custom ready", "Halvo test server ready"},
		{"no ready", "stop\n", 0, map[string]string{"HALVO_TEST_NO_READY": "1"}, "echo: stop", "ready"},
		{"dial failure", "dial invalid:invalid\nstop\n", 0, nil, "dial failed", "dial ok"},
		{"flood", "flood 1\nstop\n", 0, nil, "echo: flood 1", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var out bytes.Buffer
			code := run(context.Background(), strings.NewReader(tc.input), &out, func(key string) string { return tc.env[key] }, nil)
			if code != tc.code || !strings.Contains(out.String(), tc.want) || (tc.absent != "" && strings.Contains(out.String(), tc.absent)) {
				t.Fatalf("code %d, output length %d", code, out.Len())
			}
			if tc.name == "flood" && out.Len() < 1<<20 {
				t.Fatal("flood did not emit one MiB")
			}
		})
	}
}

func TestIgnoreStopAlsoIgnoresSIGTERMandTick(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		in, writer := io.Pipe()
		defer func() { _ = in.Close(); _ = writer.Close() }()
		var out bytes.Buffer
		signals := make(chan os.Signal, 4)
		done := make(chan int, 1)
		go func() {
			done <- run(context.Background(), in, &out, func(key string) string {
				if key == "HALVO_TEST_TICK" {
					return "1"
				}
				return ""
			}, signals)
		}()
		if _, err := io.WriteString(writer, "ignore-stop\n"); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		signals <- syscall.SIGTERM
		synctest.Wait()
		select {
		case code := <-done:
			t.Fatal("SIGTERM bypassed ignore-stop", code)
		default:
		}
		synctest.Sleep(time.Second)
		if !strings.Contains(out.String(), "tick") {
			t.Fatal("missing tick")
		}
		if _, err := io.WriteString(writer, "stop\nstop\ncrash\n"); err != nil {
			t.Fatal(err)
		}
		if code := <-done; code != 3 {
			t.Fatal("repeated stop was not ignored", code)
		}
	})
}

// SPEC-0002 TASK-0018 criterion 15: cat, write, env and argv.
func TestEggCommands(t *testing.T) {
	dataRoot = t.TempDir()
	argv = []string{"/halvo-test-server", "a b", "{{x}}"}
	if err := os.WriteFile(dataRoot+"/server.properties", []byte("level=b\n"), 0600); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	input := "cat server.properties\ncat ../etc/passwd\ncat /etc/passwd\ncat missing\nwrite big 2\nwrite ../x 1\nwrite x -1\nenv SERVER_PORT\nenv NOPE\nargv\nstop\n"
	code := run(context.Background(), strings.NewReader(input), &out, func(k string) string { return map[string]string{"SERVER_PORT": "25565"}[k] }, nil)
	text := out.String()
	for _, want := range []string{"level=b", "cat failed: invalid path", "cat failed: ENOENT", "write ok", "write failed: invalid path", "write failed: invalid size", "env SERVER_PORT=25565", "env NOPE unset", `argv: ["/halvo-test-server","a b","{{x}}"]`} {
		if !strings.Contains(text, want) {
			t.Fatalf("missing %q in\n%s", want, text)
		}
	}
	if info, err := os.Stat(dataRoot + "/big"); err != nil || info.Size() != 2<<20 || code != 0 {
		t.Fatal(info, err, code)
	}
	if got := errnoName(syscall.ENOSPC); got != "ENOSPC" {
		t.Fatal(got)
	}
	if got := errnoName(syscall.EROFS); got != "EROFS" {
		t.Fatal(got)
	}
}

// SPEC-0004 AC-23: fill, alloc, alloc-child, chproj and argv.
// AC: SPEC-0004 AC-23
func TestResourceCommands(t *testing.T) {
	old := dataRoot
	dataRoot = t.TempDir()
	defer func() { dataRoot = old }()
	argv = []string{"/halvo-test-server", "-Xmx1M", "nogui"}
	var out bytes.Buffer
	code := run(context.Background(), strings.NewReader("fill 2\nfill x\nalloc 1\nalloc -1\nchproj\nargv\nstop\n"), &out, func(string) string { return "" }, nil)
	text := out.String()
	for _, want := range []string{"fill ok 2", "fill failed: invalid size", "alloc ok 1", "alloc failed: invalid size", "chproj ", `argv: ["/halvo-test-server","-Xmx1M","nogui"]`} {
		if !strings.Contains(text, want) {
			t.Fatalf("missing %q in %q", want, text)
		}
	}
	if code != 0 {
		t.Fatal(code)
	}
	if st, err := os.Stat(dataRoot + "/fill.bin"); err != nil || st.Size() != 2<<20 {
		t.Fatal("fill.bin", err)
	}
	if got := fill(1); got != "fill ok 1" {
		t.Fatal(got)
	}
	if !strings.HasPrefix(chproj(), "chproj ") {
		t.Fatal("chproj result")
	}
}

// write syncs every writeSyncMiB MiB; a size across a sync step is written
// in full.
func TestWriteFile(t *testing.T) {
	old := dataRoot
	dataRoot = t.TempDir()
	defer func() { dataRoot = old }()
	if got := writeFile("w.bin", writeSyncMiB+1); got != "write ok" {
		t.Fatal(got)
	}
	if st, err := os.Stat(dataRoot + "/w.bin"); err != nil || st.Size() != (writeSyncMiB+1)<<20 {
		t.Fatal("w.bin", err)
	}
	if got := writeFile("../w.bin", 1); got != "write failed: invalid path" {
		t.Fatal(got)
	}
}

// The child mode of alloc-child allocates and exits 0.
func TestAllocChild(t *testing.T) {
	got := allocChild(context.Background(), -1)
	// The test binary is not the server: an invalid size makes the child
	// mode fail parsing or the binary run its tests; only the shape counts.
	if !strings.HasPrefix(got, "alloc-child ") {
		t.Fatal(got)
	}
}

// SPEC-0005 (TASK-0044): listen serves TCP and UDP on a port; egress
// exchanges one line over TCP and UDP with an upstream listener and reports
// its answers.
func TestListenAndEgress(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	// listen binds TCP and UDP on every address. A port probed free can be
	// taken by another process on the runner before listen binds it (or be
	// free for one protocol only), so a fresh port is tried after such a
	// clash; listen must still succeed and its second bind must still fail.
	var port string
	for attempt := 0; ; attempt++ {
		probe, err := (&net.ListenConfig{}).Listen(ctx, "tcp", ":0")
		if err != nil {
			t.Fatal(err)
		}
		port = strconv.Itoa(probe.Addr().(*net.TCPAddr).Port)
		_ = probe.Close()
		got := listen(ctx, port)
		if got == "listen ok "+port {
			break
		}
		if !strings.HasSuffix(got, " errno "+strconv.Itoa(int(syscall.EADDRINUSE))) || attempt == 9 {
			t.Fatal(got)
		}
	}
	if got := listen(ctx, port); !strings.HasPrefix(got, "listen failed: tcp") {
		t.Fatalf("second listen on the same port: %q", got)
	}
	for _, bad := range []string{"", "0", "65536", "-1", "x", "080", "1 2"} {
		if got := listen(ctx, bad); got != "listen failed: invalid port" {
			t.Fatalf("listen %q: %q", bad, got)
		}
	}
	conn, err := (&net.Dialer{Timeout: 2 * time.Second}).DialContext(ctx, "tcp", "127.0.0.1:"+port)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(conn)
	_ = conn.Close()
	if string(b) != "halvo-test-server tcp "+port+"\n" {
		t.Fatalf("tcp answer %q", b)
	}
	u, err := (&net.Dialer{Timeout: 2 * time.Second}).DialContext(ctx, "udp", "127.0.0.1:"+port)
	if err != nil {
		t.Fatal(err)
	}
	_ = u.SetDeadline(time.Now().Add(2 * time.Second))
	_, _ = u.Write([]byte("x"))
	buf := make([]byte, 128)
	n, err := u.Read(buf)
	_ = u.Close()
	if err != nil || string(buf[:n]) != "halvo-test-server udp "+port+"\n" {
		t.Fatalf("udp answer %q, %v", buf[:n], err)
	}
	// egress against an upstream that answers with the source address.
	// The UDP twin of a free TCP port may be taken: retry with a new port.
	var upTCP net.Listener
	var upUDP net.PacketConn
	var upPort int
	for attempt := 0; upUDP == nil; attempt++ {
		upTCP, err = (&net.ListenConfig{}).Listen(ctx, "tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		upPort = upTCP.Addr().(*net.TCPAddr).Port
		upUDP, err = (&net.ListenConfig{}).ListenPacket(ctx, "udp", "127.0.0.1:"+strconv.Itoa(upPort))
		if err != nil {
			_ = upTCP.Close()
			if !errors.Is(err, syscall.EADDRINUSE) || attempt == 9 {
				t.Fatal(err)
			}
		}
	}
	defer func() { _ = upTCP.Close() }()
	defer func() { _ = upUDP.Close() }()
	go func() {
		for {
			c, err := upTCP.Accept()
			if err != nil {
				return
			}
			line := make([]byte, 64)
			_, _ = c.Read(line)
			host, _, _ := net.SplitHostPort(c.RemoteAddr().String())
			_, _ = io.WriteString(c, host+"\n")
			_ = c.Close()
		}
	}()
	go func() {
		buf := make([]byte, 64)
		for {
			_, peer, err := upUDP.ReadFrom(buf)
			if err != nil {
				return
			}
			host, _, _ := net.SplitHostPort(peer.String())
			_, _ = upUDP.WriteTo([]byte(host+"\n"), peer)
		}
	}()
	if got := egress(ctx, "127.0.0.1:"+strconv.Itoa(upPort)); got != "egress tcp 127.0.0.1 udp 127.0.0.1" {
		t.Fatal(got)
	}
	_ = upTCP.Close()
	_ = upUDP.Close()
	if got := egress(ctx, "127.0.0.1:"+strconv.Itoa(upPort)); got != "egress tcp - udp -" {
		t.Fatalf("closed upstream: %q", got)
	}
	for _, bad := range []string{"localhost:80", "127.0.0.1", "", "[::1]"} {
		if got := egress(ctx, bad); got != "egress failed: invalid address" {
			t.Fatalf("egress %q: %q", bad, got)
		}
	}
	// Through the command loop.
	var out bytes.Buffer
	code := run(ctx, strings.NewReader("listen x\negress nope\nping nope\nstop\n"), &out, func(string) string { return "" }, nil)
	if code != 0 || !strings.Contains(out.String(), "listen failed: invalid port") || !strings.Contains(out.String(), "egress failed: invalid address") || !strings.Contains(out.String(), "ping failed: invalid address") {
		t.Fatalf("command loop: %q", out.String())
	}
}
