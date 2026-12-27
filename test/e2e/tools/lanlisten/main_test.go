package main

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"net/netip"
	"slices"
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

// answer reads the one line a listener on addr sends.
func answer(t *testing.T, addr string) (string, error) {
	t.Helper()
	conn, err := dial(t, addr)
	if err != nil {
		return "", err
	}
	defer func() { _ = conn.Close() }()
	if err := conn.SetDeadline(time.Now().Add(2 * time.Second)); err != nil {
		return "", err
	}
	return bufio.NewReader(conn).ReadString('\n')
}

// freeAddrs returns n distinct loopback addresses that were free just now.
func freeAddrs(t *testing.T, n int) []string {
	t.Helper()
	addrs := make([]string, n)
	for i := range addrs {
		l := listen(t)
		defer func() { _ = l.Close() }() // all open until the last one is chosen
		addrs[i] = l.Addr().String()
	}
	return addrs
}

// running is a run that printed "ready".
type running struct {
	addrs  []string
	stdin  *io.PipeWriter
	stderr *syncBuffer
	done   <-chan int
}

// startAttempts bounds how often start picks new addresses.
const startAttempts = 20

// start runs lanlisten on n free addresses and waits for "ready". run binds
// only ports it is given, so nothing reserves them until then: when another
// process took one meanwhile (exitBind), start repeats with new addresses.
func start(t *testing.T, n int, args ...string) running {
	t.Helper()
	var last string
	for range startAttempts {
		addrs := freeAddrs(t, n)
		stdinR, stdinW := io.Pipe()
		stdoutR, stdoutW := io.Pipe()
		stderr, done := &syncBuffer{}, make(chan int, 1)
		go func() {
			done <- run(context.Background(), slices.Concat(args, addrs), stdinR, stdoutW, stderr)
			_ = stdoutW.Close()
		}()
		// "ready" comes only after every address is bound.
		line, err := bufio.NewReader(stdoutR).ReadString('\n')
		if err == nil && line == "ready\n" {
			go func() { _, _ = io.Copy(io.Discard, stdoutR) }()
			return running{addrs: addrs, stdin: stdinW, stderr: stderr, done: done}
		}
		if !errors.Is(err, io.EOF) || line != "" {
			t.Fatalf("first stdout line %q, %v; stderr: %s", line, err, stderr.String())
		}
		last = stderr.String()
		if code := <-done; code != exitBind {
			t.Fatalf("exit %d before ready; stderr: %s", code, last)
		}
	}
	t.Fatalf("no free addresses in %d attempts; stderr: %s", startAttempts, last)
	return running{}
}

func (r running) wantExitOK(t *testing.T, when string) {
	t.Helper()
	select {
	case code := <-r.done:
		if code != exitOK {
			t.Fatalf("exit %d; stderr: %s", code, r.stderr.String())
		}
	case <-time.After(10 * time.Second):
		t.Fatal("did not exit after " + when)
	}
}

// Task: TASK-0631 AC-03
func TestAnswersEveryAddressUntilStdinCloses(t *testing.T) {
	r := start(t, 2, "-max", "1m")
	for _, addr := range r.addrs {
		if line, err := answer(t, addr); err != nil || line != Banner(netip.MustParseAddrPort(addr)) {
			t.Fatalf("answer of %s: %q, %v", addr, line, err)
		}
	}
	if err := r.stdin.Close(); err != nil {
		t.Fatal(err)
	}
	r.wantExitOK(t, "stdin EOF")
	// The ports are free again; another process may listen there by now, but
	// it does not answer with the banner.
	for _, addr := range r.addrs {
		if line, err := answer(t, addr); err == nil && line == Banner(netip.MustParseAddrPort(addr)) {
			t.Fatalf("%s still answers after the exit", addr)
		}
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
	start(t, 1, "-max", "200ms").wantExitOK(t, "-max") // stdin stays open
}
