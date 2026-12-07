package main

import (
	"bytes"
	"context"
	"net"
	"net/netip"
	"strings"
	"testing"
	"time"
)

// The probe reads the first line of a TCP server that speaks first, sends a
// datagram to a UDP server and reads its answer, and reports a closed port
// and bad usage with their exit codes.
func TestProbe(t *testing.T) {
	ctx := t.Context()
	tcp, err := (&net.ListenConfig{}).Listen(ctx, "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tcp.Close() }()
	go func() {
		for {
			conn, err := tcp.Accept()
			if err != nil {
				return
			}
			_, _ = conn.Write([]byte("halvo-test-server tcp 25565\n"))
			_ = conn.Close()
		}
	}()
	udp, err := (&net.ListenConfig{}).ListenPacket(ctx, "udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = udp.Close() }()
	go func() {
		buf := make([]byte, 2048)
		for {
			n, peer, err := udp.ReadFrom(buf)
			if err != nil {
				return
			}
			if strings.HasPrefix(string(buf[:n]), "halvo-e2e portprobe") {
				_, _ = udp.WriteTo([]byte("halvo-test-server udp 25565\n"), peer)
			}
		}
	}()

	for _, c := range []struct{ network, addr, want string }{
		{"tcp", tcp.Addr().String(), "answer halvo-test-server tcp 25565\n"},
		{"udp", udp.LocalAddr().String(), "answer halvo-test-server udp 25565\n"},
	} {
		var out, errOut bytes.Buffer
		if code := run(ctx, []string{"-timeout", "5s", c.network, c.addr}, &out, &errOut); code != exitOK || out.String() != c.want {
			t.Fatalf("%s: exit %d, stdout %q, stderr %q", c.network, code, out.String(), errOut.String())
		}
	}

	// A port nobody listens on: refused (TCP) or no answer (UDP).
	closed, err := (&net.ListenConfig{}).Listen(ctx, "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := closed.Addr().String()
	_ = closed.Close()
	for _, network := range []string{"tcp", "udp"} {
		var out, errOut bytes.Buffer
		start := time.Now()
		if code := run(ctx, []string{"-timeout", "500ms", network, addr}, &out, &errOut); code != exitNoAnswer || out.Len() != 0 {
			t.Fatalf("%s closed port: exit %d, stdout %q", network, code, out.String())
		}
		if time.Since(start) > 5*time.Second {
			t.Fatalf("%s closed port: the timeout was not kept", network)
		}
	}

	for _, args := range [][]string{{}, {"tcp"}, {"sctp", "127.0.0.1:1"}, {"tcp", "localhost:1"}, {"-timeout", "0s", "tcp", "127.0.0.1:1"}, {"-source", "localhost", "tcp", "127.0.0.1:1"}} {
		var out, errOut bytes.Buffer
		if code := run(ctx, args, &out, &errOut); code != exitUsage {
			t.Fatalf("%q: exit %d, want usage", args, code)
		}
	}
}

func TestProbeHonorsContext(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := probe(ctx, "tcp", netip.MustParseAddrPort("127.0.0.1:1"), netip.Addr{}); err == nil {
		t.Fatal("a canceled probe answered")
	}
}

// -source binds the connection to the given local address (TASK-0126).
func TestProbeFromSource(t *testing.T) {
	ctx := t.Context()
	l, err := (&net.ListenConfig{}).Listen(ctx, "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = l.Close() }()
	peers := make(chan string, 1)
	go func() {
		conn, err := l.Accept()
		if err != nil {
			return
		}
		peers <- conn.RemoteAddr().(*net.TCPAddr).IP.String()
		_, _ = conn.Write([]byte("hello\n"))
		_ = conn.Close()
	}()
	var out, errOut bytes.Buffer
	if code := run(ctx, []string{"-timeout", "5s", "-source", "127.0.0.1", "tcp", l.Addr().String()}, &out, &errOut); code != exitOK || out.String() != "answer hello\n" {
		t.Fatalf("exit %d, stdout %q, stderr %q", code, out.String(), errOut.String())
	}
	if got := <-peers; got != "127.0.0.1" {
		t.Fatalf("connected from %s", got)
	}
}
