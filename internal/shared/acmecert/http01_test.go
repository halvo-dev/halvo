package acmecert_test

import (
	"bufio"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/halvo/halvo/internal/shared/acmecert"
)

const challengePath = "/.well-known/acme-challenge/"

// memNet is the network of the HTTP-01 listener in a synctest bubble: it
// counts the listeners and hands out net.Pipe connections.
type memNet struct {
	mu     sync.Mutex
	opened int
	open   *memListener
	addr   string
}

type memListener struct {
	n     *memNet
	conns chan net.Conn
	done  chan struct{}
	once  sync.Once
}

type memConn struct {
	net.Conn
	remote string
}

func (c memConn) RemoteAddr() net.Addr {
	return &net.TCPAddr{IP: net.ParseIP(c.remote), Port: 40000}
}

func (n *memNet) listen(_ context.Context, _, address string) (net.Listener, error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.open != nil {
		return nil, errors.New("opened twice")
	}
	n.open = &memListener{n: n, conns: make(chan net.Conn), done: make(chan struct{})}
	n.opened, n.addr = n.opened+1, address
	return n.open, nil
}

func (l *memListener) Accept() (net.Conn, error) {
	select {
	case c := <-l.conns:
		return c, nil
	case <-l.done:
		return nil, net.ErrClosed
	}
}

func (l *memListener) Close() error {
	l.once.Do(func() {
		close(l.done)
		l.n.mu.Lock()
		l.n.open = nil
		l.n.mu.Unlock()
	})
	return nil
}

func (l *memListener) Addr() net.Addr { return &net.TCPAddr{IP: net.IPv4zero, Port: 80} }

func (n *memNet) listening() bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.open != nil
}

// dial connects from the address ip; it fails when nothing listens.
func (n *memNet) dial(ip string) (net.Conn, error) {
	n.mu.Lock()
	l := n.open
	n.mu.Unlock()
	if l == nil {
		return nil, errors.New("connection refused")
	}
	client, server := net.Pipe()
	select {
	case l.conns <- memConn{server, ip}:
		return client, nil
	case <-l.done:
		return nil, errors.New("connection refused")
	}
}

type answer struct {
	status   int
	location string
	closes   bool // the server ends the connection
	body     string
}

// send writes one raw request and returns the answer. The server has let go
// of the connection when it returns, so a sequence of requests of one client
// does not run into the limit per client.
func (n *memNet) send(t *testing.T, method, target string) answer {
	t.Helper()
	c, err := n.dial("192.0.2.1")
	if err != nil {
		t.Fatalf("%s %s: %v", method, target, err)
	}
	defer func() { _ = c.Close(); synctest.Wait() }()
	if _, err = io.WriteString(c, method+" "+target+" HTTP/1.1\r\nHost: "+testDomain+"\r\n\r\n"); err != nil {
		t.Fatalf("%s %s: %v", method, target, err)
	}
	res, err := http.ReadResponse(bufio.NewReader(c), &http.Request{Method: method})
	if err != nil {
		t.Fatalf("%s %s: %v", method, target, err)
	}
	body, _ := io.ReadAll(res.Body)
	_ = res.Body.Close()
	return answer{res.StatusCode, res.Header.Get("Location"), res.Close, string(body)}
}

func http01Issuer(t *testing.T, ca *fakeCA, n *memNet) *acmecert.Issuer {
	t.Helper()
	i, err := acmecert.New(acmecert.Config{CacheDir: t.TempDir(), DirectoryURL: caURL + "/dir", HTTPClient: ca.client(),
		Challenges: []string{acmecert.HTTP01}, HTTPListen: ":80", Listen: n.listen})
	if err != nil {
		t.Fatal(err)
	}
	return i
}

// SPEC-0017 D12, T-I05: the issuer's listener exists only while an order is
// pending and is gone after every end of it. While it is open it answers
// the pending token and nothing else.
// Task: TASK-0583 AC-03
func TestHTTP01ListenerExistsOnlyDuringAnOrder(t *testing.T) {
	for _, tc := range []struct {
		name string
		// result is the CA's verdict; nil never answers.
		result  *bool
		cancel  bool
		wantErr error
		after   time.Duration
	}{
		{name: "issued", result: new(true)},
		{name: "refused by the CA", result: new(false)},
		{name: "the CA never decides", wantErr: context.DeadlineExceeded, after: acmecert.HTTP01Window},
		{name: "shutdown", cancel: true, wantErr: context.Canceled},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				n := &memNet{}
				ca := newFakeCA(t, "tok_EN-1", nil)
				answered := false
				check := func(token string) bool {
					a := n.send(t, http.MethodGet, challengePath+token)
					if a.status != http.StatusOK || !strings.HasPrefix(a.body, token+".") || a.location != "" || !a.closes {
						t.Errorf("challenge answer: %+v", a)
					}
					answered = true
					return *tc.result
				}
				if tc.result != nil {
					ca.validate = check
				}
				ca.finalizing = func() {
					if n.listening() {
						t.Error("still listening after the CA validated the domain")
					}
				}
				i := http01Issuer(t, ca, n)
				if n.listening() || n.opened != 0 {
					t.Fatal("listening without an order")
				}
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				start := time.Now()
				var err error
				done := make(chan struct{})
				go func() { defer close(done); _, _, err = i.Obtain(ctx, testDomain) }()
				if tc.result == nil {
					synctest.Wait()
					if !n.listening() || n.addr != ":80" {
						t.Fatalf("not listening while the order is pending (%q)", n.addr)
					}
					if tc.cancel {
						cancel()
					}
				}
				<-done
				if n.listening() || n.opened != 1 {
					t.Fatalf("listening %v after the order, opened %d times", n.listening(), n.opened)
				}
				if tc.result != nil && (*tc.result != (err == nil) || !answered) {
					t.Fatalf("Obtain: %v, asked %v", err, answered)
				}
				if tc.wantErr != nil && !errors.Is(err, tc.wantErr) {
					t.Fatalf("Obtain: %v, want %v", err, tc.wantErr)
				}
				if took := time.Since(start); tc.after != 0 && took != tc.after {
					t.Fatalf("the listener was open for %s, want %s", took, tc.after)
				}
				if _, ok := i.HTTP01Response(challengePath + "tok_EN-1"); ok {
					t.Fatal("the answer outlives the order")
				}
			})
		})
	}
}

// SPEC-0017 D12, T-I05: the listener closes at the end of the order's time
// and at a shutdown even while a request to the CA hangs.
// Task: TASK-0583 AC-03
func TestHTTP01ListenerDoesNotWaitForTheCA(t *testing.T) {
	for name, end := range map[string]func(cancel func()){
		"timeout":  func(func()) { synctest.Sleep(acmecert.HTTP01Window) },
		"shutdown": func(cancel func()) { cancel() },
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				n := &memNet{}
				answer := make(chan struct{})
				i := http01Issuer(t, newFakeCA(t, "token", func(string) bool { <-answer; return false }), n)
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				done := make(chan struct{})
				go func() { defer close(done); _, _, _ = i.Obtain(ctx, testDomain) }()
				synctest.Wait()
				if !n.listening() {
					t.Fatal("not listening while the order is pending")
				}
				end(cancel)
				synctest.Wait()
				if n.listening() {
					t.Error("the listener waits for the CA's answer")
				}
				close(answer)
				<-done
			})
		})
	}
}

// SPEC-0017 D12, T-I05: only GET of the pending token's exact path gets an
// answer; everything else is a 404 without a redirect.
// Task: TASK-0583 AC-03
func TestHTTP01ListenerAnswersOnePath(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		n := &memNet{}
		longest := strings.Repeat("a", 128)
		ca := newFakeCA(t, longest, func(token string) bool {
			for _, tc := range [][2]string{
				{"GET", "/"}, {"GET", "/index.html"}, {"GET", challengePath}, {"GET", "/.well-known/acme-challenge"},
				{"GET", challengePath + "other"}, {"GET", challengePath + token + "/"}, {"GET", challengePath + token + "a"},
				{"GET", challengePath + "%61" + token[1:]}, {"GET", "/" + challengePath + token},
				{"GET", "/x/.." + challengePath + token}, {"GET", challengePath + "../acme-challenge/" + token},
				{"GET", challengePath + token[1:] + "="}, {"GET", challengePath + "a.b"},
				{"HEAD", challengePath + token}, {"POST", challengePath + token}, {"PUT", challengePath + token},
				{"OPTIONS", challengePath + token}, {"OPTIONS", "*"},
			} {
				if a := n.send(t, tc[0], tc[1]); a.status != http.StatusNotFound || a.location != "" {
					t.Errorf("%s %s: %+v", tc[0], tc[1], a)
				}
			}
			if a := n.send(t, "GET", challengePath+token); a.status != http.StatusOK || !strings.HasPrefix(a.body, token+".") {
				t.Errorf("the longest token: %+v", a)
			}
			return true
		})
		if _, _, err := http01Issuer(t, ca, n).Obtain(t.Context(), testDomain); err != nil {
			t.Fatal(err)
		}
	})
	// A CA's token outside the pattern is never answered.
	for _, token := range []string{strings.Repeat("a", 129), "with.dot", "with+plus"} {
		synctest.Test(t, func(t *testing.T) {
			n := &memNet{}
			ca := newFakeCA(t, token, func(token string) bool {
				return n.send(t, "GET", challengePath+token).status == http.StatusOK
			})
			if _, _, err := http01Issuer(t, ca, n).Obtain(t.Context(), testDomain); err == nil {
				t.Errorf("token %q answered", token)
			}
		})
	}
}

// closed reports whether the server closed c without an answer.
func closed(c net.Conn) bool {
	_ = c.SetReadDeadline(time.Now().Add(time.Millisecond))
	_, err := c.Read(make([]byte, 1))
	return errors.Is(err, io.EOF)
}

// SPEC-0017 D12, S-08, T-I05: a connection that sends nothing or trickles
// its header is closed after 5 s, one client gets 8 connections and all
// clients together 64; at that limit idle connections make room for the CA.
// Task: TASK-0583 AC-03
func TestHTTP01ListenerLimits(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		n := &memNet{}
		ca := newFakeCA(t, "token", nil)
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan struct{})
		i := http01Issuer(t, ca, n)
		go func() { defer close(done); _, _, _ = i.Obtain(ctx, testDomain) }()
		synctest.Wait()
		dial := func(ip string) net.Conn {
			c, err := n.dial(ip)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = c.Close() })
			synctest.Wait()
			return c
		}

		slow := dial("192.0.2.1")
		if _, err := io.WriteString(slow, "GET "+challengePath+"token HTTP/1.1\r\n"); err != nil {
			t.Fatal(err)
		}
		synctest.Sleep(4 * time.Second)
		if _, err := io.WriteString(slow, "X-Slow: 1\r\n"); err != nil {
			t.Fatalf("closed before 5 s: %v", err)
		}
		synctest.Sleep(2 * time.Second)
		if _, err := io.WriteString(slow, "X-Slow: 2\r\n"); err == nil {
			t.Fatal("a slow header is still accepted after 6 s")
		}

		var held []net.Conn
		for range 8 {
			held = append(held, dial("192.0.2.2"))
		}
		if c := dial("192.0.2.2"); !closed(c) {
			t.Fatal("a ninth connection of one client was accepted")
		}
		for i := range 56 {
			held = append(held, dial("198.51.100."+string(rune('1'+i/8))))
		}
		for k, c := range held {
			if closed(c) {
				t.Fatalf("connection %d of 64 closed", k+1)
			}
		}
		// All 64 are taken, and idle for more than a second: the CA's
		// connection gets the slot of one.
		synctest.Sleep(1100 * time.Millisecond)
		if a := n.send(t, "GET", challengePath+"token"); a.status != http.StatusOK || !strings.HasPrefix(a.body, "token.") {
			t.Fatalf("the CA behind 64 idle connections: %+v", a)
		}
		for k, c := range held {
			if !closed(c) {
				t.Fatalf("idle connection %d did not make room at the limit of 64", k+1)
			}
		}
		// Without that pressure a connection that sends nothing ends too.
		silent := dial("192.0.2.3")
		synctest.Sleep(4 * time.Second)
		if closed(silent) {
			t.Fatal("a silent connection was closed before 5 s")
		}
		synctest.Sleep(2 * time.Second)
		if !closed(silent) {
			t.Fatal("a silent connection is still open after 6 s")
		}
		cancel()
		<-done
	})
}

// SPEC-0017 D12: an address in use fails before the CA is asked, says so,
// and is told apart from other errors.
// Task: TASK-0583 AC-03
func TestHTTP01AddressInUse(t *testing.T) {
	var lc net.ListenConfig
	other, err := lc.Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = other.Close() }()
	addr := other.Addr().String()
	ca := newFakeCA(t, "token", func(string) bool { return true })
	i, err := acmecert.New(acmecert.Config{CacheDir: t.TempDir(), DirectoryURL: caURL + "/dir", HTTPClient: ca.client(),
		Challenges: []string{acmecert.HTTP01}, HTTPListen: addr})
	if err != nil {
		t.Fatal(err)
	}
	_, _, err = i.Obtain(t.Context(), testDomain)
	listenErr, ok := errors.AsType[*acmecert.ListenError](err)
	if !ok || !listenErr.Busy() || listenErr.Addr != addr || err.Error() != "the HTTP-01 address "+addr+" is in use by another program" {
		t.Fatalf("busy address: %v", err)
	}
	if ca.count() != 0 {
		t.Fatalf("%d requests to the CA although nothing could answer it", ca.count())
	}
	if e := (&acmecert.ListenError{Addr: ":80", Err: errors.New("permission denied")}); e.Busy() || !strings.Contains(e.Error(), ":80 cannot be opened: permission denied") {
		t.Fatal(e)
	}
}

func TestHTTPListenNeedsTheChallenge(t *testing.T) {
	if _, err := acmecert.New(acmecert.Config{CacheDir: t.TempDir(), HTTPListen: ":80"}); err == nil {
		t.Fatal("a listener without the HTTP-01 challenge was accepted")
	}
}
