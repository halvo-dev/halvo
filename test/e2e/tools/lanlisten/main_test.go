package main

import (
	"bufio"
	"bytes"
	"context"
	"io"
	"net"
	"net/netip"
	"strings"
	"sync"
	"testing"
	"time"
)

// syncBuffer is a bytes.Buffer safe for the run goroutine and the test.
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

func listen(t *testing.T) net.Listener {
	t.Helper()
	l, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	return l
}

func dial(t *testing.T, addr string) (net.Conn, error) {
	t.Helper()
	return (&net.Dialer{Timeout: 2 * time.Second}).DialContext(t.Context(), "tcp", addr)
}

func freeAddr(t *testing.T) string {
	t.Helper()
	l, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	return addr
}

func TestAnswersEveryAddressUntilStdinCloses(t *testing.T) {
	a, b := freeAddr(t), freeAddr(t)
	stdinR, stdinW := io.Pipe()
	stdoutR, stdoutW := io.Pipe()
	var stderr syncBuffer
	done := make(chan int, 1)
	go func() {
		done <- run(context.Background(), []string{"-max", "1m", a, b}, stdinR, stdoutW, &stderr)
		_ = stdoutW.Close()
	}()

	// "ready" comes only after every address is bound.
	if line, err := bufio.NewReader(stdoutR).ReadString('\n'); err != nil || line != "ready\n" {
		t.Fatalf("first stdout line %q, %v; stderr: %s", line, err, stderr.String())
	}
	go func() { _, _ = io.Copy(io.Discard, stdoutR) }()
	for _, addr := range []string{a, b} {
		conn, err := dial(t, addr)
		if err != nil {
			t.Fatalf("dial %s: %v", addr, err)
		}
		line, err := bufio.NewReader(conn).ReadString('\n')
		_ = conn.Close()
		if err != nil || line != Banner(netip.MustParseAddrPort(addr)) {
			t.Fatalf("answer of %s: %q, %v", addr, line, err)
		}
	}
	if err := stdinW.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case code := <-done:
		if code != exitOK {
			t.Fatalf("exit %d; stderr: %s", code, stderr.String())
		}
	case <-time.After(10 * time.Second):
		t.Fatal("did not exit after stdin EOF")
	}
	if conn, err := dial(t, a); err == nil {
		_ = conn.Close()
		t.Fatal("still listening after the exit")
	}
}

func TestUsageAndBindErrors(t *testing.T) {
	busy := listen(t)
	defer func() { _ = busy.Close() }()
	for _, c := range []struct {
		name string
		args []string
		want int
	}{
		{"no address", nil, exitUsage},
		{"not an address", []string{"localhost:80"}, exitUsage},
		{"port zero", []string{"127.0.0.1:0"}, exitUsage},
		{"lifetime too long", []string{"-max", "3h", "127.0.0.1:1"}, exitUsage},
		{"address in use", []string{busy.Addr().String()}, exitBind},
	} {
		t.Run(c.name, func(t *testing.T) {
			var out, errOut syncBuffer
			if got := run(context.Background(), c.args, strings.NewReader(""), &out, &errOut); got != c.want {
				t.Fatalf("exit %d, want %d (stderr %q)", got, c.want, errOut.String())
			}
			if strings.Contains(out.String(), "ready") {
				t.Fatal("ready printed on an error")
			}
		})
	}
}

func TestMaxLifetimeEndsTheRun(t *testing.T) {
	stdinR, _ := io.Pipe() // never closed: only -max ends the run
	var out, errOut syncBuffer
	if got := run(context.Background(), []string{"-max", "200ms", freeAddr(t)}, stdinR, &out, &errOut); got != exitOK {
		t.Fatalf("exit %d (stderr %q)", got, errOut.String())
	}
}
