package connlimit

import (
	"bufio"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"errors"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"sync"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/halvo/halvo/internal/shared/httpserver"
)

// pipeListener hands out the server ends of net.Pipe pairs; inside a
// synctest bubble every block is durable. Neither channel has a buffer: a send
// returns when Accept took the value, so the accept loop sees connections and
// errors in the order of the test. An error left in a buffer during the
// loop's backoff would race the next connection.
type pipeListener struct {
	conns chan net.Conn
	errs  chan error
	done  chan struct{}
	once  sync.Once
}

func newPipeListener() *pipeListener {
	return &pipeListener{conns: make(chan net.Conn), errs: make(chan error), done: make(chan struct{})}
}

func (p *pipeListener) Accept() (net.Conn, error) {
	select {
	case c := <-p.conns:
		return c, nil
	case err := <-p.errs:
		return nil, err
	case <-p.done:
		return nil, net.ErrClosed
	}
}
func (p *pipeListener) Close() error   { p.once.Do(func() { close(p.done) }); return nil }
func (p *pipeListener) Addr() net.Addr { return &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)} }

// dial queues one connection and returns its client end.
func (p *pipeListener) dial() net.Conn {
	client, server := net.Pipe()
	p.conns <- server
	return client
}

func accept(t *testing.T, l net.Listener) chan net.Conn {
	t.Helper()
	out := make(chan net.Conn, 1)
	go func() {
		c, err := l.Accept()
		if err == nil {
			out <- c
		}
	}()
	return out
}

func readAll(c net.Conn) chan string {
	out := make(chan string, 1)
	go func() {
		b, _ := io.ReadAll(c)
		out <- string(b)
	}()
	return out
}

func TestRaiseNoFile(t *testing.T) {
	n, err := RaiseNoFile()
	if err != nil || n == 0 {
		t.Fatal(n, err)
	}
	var r syscall.Rlimit
	if err = syscall.Getrlimit(syscall.RLIMIT_NOFILE, &r); err != nil || r.Cur != n {
		t.Fatalf("limit in force %d, reported %d (%v)", r.Cur, n, err)
	}
}

// httpListener and sftpListener are the two shapes the callers use.
func httpListener(inner net.Listener, cap int, tlsConfig *tls.Config) *Listener {
	return New(inner, Options{Cap: cap, Wait: time.Second, Reject: ServiceUnavailable(tlsConfig)})
}

func sftpListener(inner net.Listener, cap int) *Listener { return New(inner, Options{Cap: cap}) }

const httpWait = time.Second

// SPEC-0014 AC-12, D3 (S-09): over the HTTP cap a connection waits 1 s
// and is then answered with 503; the held connection is untouched.
// AC: SPEC-0014 AC-12
func TestHTTPOverCapWaitsThen503(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		inner := newPipeListener()
		l := httpListener(inner, 1, nil)
		defer func() { _ = l.Close() }()
		first := accept(t, l)
		held := inner.dial()
		defer func() { _ = held.Close() }()
		a := <-first
		defer func() { _ = a.Close() }()
		next := accept(t, l)
		over := inner.dial()
		response := readAll(over)
		synctest.Sleep(httpWait - time.Millisecond)
		select {
		case <-response:
			t.Fatal("answered before the 1 s wait")
		case <-next:
			t.Fatal("accepted over the cap")
		default:
		}
		synctest.Sleep(2 * time.Millisecond)
		got := <-response
		if !strings.HasPrefix(got, "HTTP/1.1 503 Service Unavailable\r\n") || !strings.Contains(got, "Content-Length: 0\r\n") {
			t.Fatalf("response %q", got)
		}
		if l.Rejected() != 1 || l.Open() != 1 {
			t.Fatal(l.Rejected(), l.Open())
		}
		select {
		case <-next:
			t.Fatal("rejected connection accepted")
		default:
		}
	})
}

// A slot freed within the wait admits the waiting connection.
func TestHTTPWaitingConnectionGetsFreedSlot(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		inner := newPipeListener()
		l := httpListener(inner, 1, nil)
		defer func() { _ = l.Close() }()
		first := accept(t, l)
		c1 := inner.dial()
		defer func() { _ = c1.Close() }()
		a := <-first
		next := accept(t, l)
		c2 := inner.dial()
		defer func() { _ = c2.Close() }()
		synctest.Sleep(500 * time.Millisecond)
		_ = a.Close()
		_ = a.Close() // a second Close releases nothing
		synctest.Wait()
		b := <-next
		if l.Open() != 1 || l.Rejected() != 0 {
			t.Fatal(l.Open(), l.Rejected())
		}
		_ = b.Close()
		if l.Open() != 0 {
			t.Fatal(l.Open())
		}
	})
}

// D3: over the SFTP cap the new connection is closed at once.
func TestSFTPOverCapClosesAtOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		inner := newPipeListener()
		l := sftpListener(inner, 1)
		defer func() { _ = l.Close() }()
		first := accept(t, l)
		c1 := inner.dial()
		defer func() { _ = c1.Close() }()
		<-first
		over := inner.dial()
		got := readAll(over)
		synctest.Wait()
		select {
		case s := <-got:
			if s != "" {
				t.Fatalf("sent %q", s)
			}
		default:
			t.Fatal("over-cap SFTP connection left open")
		}
		if l.Rejected() != 1 {
			t.Fatal(l.Rejected())
		}
	})
}

// Waiting connections are bounded too: beyond Overflow a connection is
// closed at once instead of holding a descriptor.
func TestOverflowIsBounded(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		inner := newPipeListener()
		l := New(inner, Options{Cap: 1, Wait: time.Second, Overflow: 1})
		defer func() { _ = l.Close() }()
		first := accept(t, l)
		c1 := inner.dial()
		defer func() { _ = c1.Close() }()
		<-first
		waiting := inner.dial()
		defer func() { _ = waiting.Close() }()
		over := readAll(inner.dial())
		synctest.Wait()
		select {
		case <-over:
		default:
			t.Fatal("connection beyond the overflow bound kept")
		}
		if l.Rejected() != 1 {
			t.Fatal(l.Rejected())
		}
	})
}

// Review M1: a temporary accept error (EMFILE, ENFILE) is never handed to
// the consumer: the SFTP server leaves its accept loop on any error and
// would stop halvod. The listener backs off and accepts the next
// connection; this holds for HTTP too.
func TestTemporaryAcceptErrorsAreAbsorbed(t *testing.T) {
	for name, open := range map[string]func(net.Listener) *Listener{
		"sftp": func(l net.Listener) *Listener { return sftpListener(l, 4) },
		"http": func(l net.Listener) *Listener { return httpListener(l, 4, nil) },
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				inner := newPipeListener()
				l := open(inner)
				defer func() { _ = l.Close() }() // a failed check reports itself, not a deadlock
				next := make(chan accepted, 1)
				go func() {
					c, err := l.Accept()
					next <- accepted{c, err}
				}()
				inner.errs <- syscall.EMFILE
				synctest.Wait()
				inner.errs <- syscall.ENFILE
				synctest.Wait()
				select {
				case a := <-next:
					t.Fatalf("Accept returned %v during descriptor pressure", a.err)
				default:
				}
				c := inner.dial()
				defer func() { _ = c.Close() }()
				if a := <-next; a.err != nil || a.conn == nil {
					t.Fatal(a.err)
				}
				if l.Transient() != 2 {
					t.Fatal(l.Transient())
				}
				_ = l.Close()
				if _, err := l.Accept(); !errors.Is(err, net.ErrClosed) {
					t.Fatal(err)
				}
			})
		})
	}
}

// Review M1: a consumer that, like the SFTP server, ends on any Accept
// error keeps serving through descriptor pressure and a full cap: the
// over-cap connection is closed, later connections are served.
func TestSFTPConsumerSurvivesPressureAndFullCap(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		inner := newPipeListener()
		l := sftpListener(inner, 1)
		served := make(chan net.Conn, 4)
		stopped := make(chan error, 1)
		go func() {
			for {
				c, err := l.Accept()
				if err != nil {
					stopped <- err // the SFTP server's `break`
					return
				}
				served <- c
			}
		}()
		first := inner.dial()
		a := <-served
		inner.errs <- syscall.EMFILE
		synctest.Wait()
		over := readAll(inner.dial())
		synctest.Wait()
		if got := <-over; got != "" {
			t.Fatalf("over-cap connection got %q", got)
		}
		_ = first.Close()
		_ = a.Close()
		later := inner.dial()
		defer func() { _ = later.Close() }()
		<-served
		select {
		case err := <-stopped:
			t.Fatalf("consumer stopped: %v", err)
		default:
		}
		_ = l.Close()
		if err := <-stopped; !errors.Is(err, net.ErrClosed) {
			t.Fatal(err)
		}
	})
}

// addrConn gives a pipe end a TCP remote address.
type addrConn struct {
	net.Conn
	remote net.Addr
}

func (c addrConn) RemoteAddr() net.Addr { return c.remote }

func (p *pipeListener) dialFrom(ip string) net.Conn {
	client, server := net.Pipe()
	p.conns <- addrConn{Conn: server, remote: &net.TCPAddr{IP: net.ParseIP(ip), Port: 40000}}
	return client
}

// Review m3 (S-08): one client (IPv4 address or IPv6 /64) holds at most
// PerKey connections; beyond that a new one is closed at once, while
// another client still gets a slot; a closed connection frees its share.
func TestPerClientBound(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		inner := newPipeListener()
		l := New(inner, Options{Cap: 10, Wait: time.Second, PerKey: 2})
		defer func() { _ = l.Close() }()
		var held []net.Conn
		for _, ip := range []string{"192.0.2.1", "192.0.2.1"} {
			next := accept(t, l)
			held = append(held, inner.dialFrom(ip))
			held = append(held, <-next)
		}
		over := readAll(inner.dialFrom("192.0.2.1"))
		synctest.Wait()
		select {
		case <-over:
		default:
			t.Fatal("third connection of one client kept")
		}
		// The same /64 is one client; another IPv6 /64 and another IPv4
		// address are not.
		next := accept(t, l)
		other := inner.dialFrom("2001:db8:1::1")
		defer func() { _ = other.Close() }()
		<-next
		next = accept(t, l)
		other2 := inner.dialFrom("192.0.2.2")
		defer func() { _ = other2.Close() }()
		<-next
		if l.Rejected() != 1 {
			t.Fatal(l.Rejected())
		}
		_ = held[1].Close() // the daemon side of the first connection
		next = accept(t, l)
		again := inner.dialFrom("192.0.2.1")
		defer func() { _ = again.Close() }()
		synctest.Wait()
		select {
		case <-next:
		default:
			t.Fatal("freed share not reused")
		}
		for _, c := range held {
			_ = c.Close()
		}
	})
}

// Share raises the bound of one address: a trusted proxy carries many visitors.
// It is asked for each new connection, and the neighbours of the address in its
// IPv6 /64 have the bound of a client, however many connections the proxy has.
//
// Task: TASK-0583 AC-01
func TestShareOfOneAddress(t *testing.T) {
	for _, tc := range []struct {
		proxy, neighbour string
		after            int // connections of the proxy as a client: the neighbour used up its /64
	}{{"192.0.2.1", "192.0.2.2", 2}, {"2001:db8:1::1", "2001:db8:1::2", 0}} {
		synctest.Test(t, func(t *testing.T) {
			share := 4
			inner := newPipeListener()
			l := New(inner, Options{Cap: 20, Wait: time.Second, PerKey: 2, Share: func(client netip.Addr) int {
				switch client.String() {
				case tc.proxy:
					return share
				case "198.51.100.9":
					return 1
				}
				return 0
			}})
			defer func() { _ = l.Close() }()
			accepted := 0
			go func() {
				for {
					c, err := l.Accept()
					if err != nil {
						return
					}
					accepted++
					defer func() { _ = c.Close() }()
				}
			}()
			connect := func(what, ip string, n, want int) {
				t.Helper()
				before := accepted
				for range n {
					c := inner.dialFrom(ip)
					defer func() { _ = c.Close() }()
				}
				synctest.Wait()
				if got := accepted - before; got != want {
					t.Errorf("%s: %d of %d connections from %s, want %d", what, got, n, ip, want)
				}
			}
			connect("the neighbour first", tc.neighbour, 1, 1)
			connect("the proxy", tc.proxy, 5, 4)
			connect("the neighbour after it", tc.neighbour, 2, 1)
			share = 6
			connect("a larger share", tc.proxy, 5, 2)
			connect("a share below the bound of a client", "198.51.100.9", 3, 2)
			share = 0
			held := l.Open()
			connect("no share any more", tc.proxy, 3, tc.after)
			if l.Open() != held+tc.after {
				t.Errorf("%d connections are open, want the %d of before and %d", l.Open(), held, tc.after)
			}
		})
	}
}

func TestClientKey(t *testing.T) {
	for addr, want := range map[net.Addr]string{
		&net.TCPAddr{IP: net.ParseIP("192.0.2.7")}:            "192.0.2.7",
		&net.TCPAddr{IP: net.ParseIP("::ffff:192.0.2.7")}:     "192.0.2.7",
		&net.TCPAddr{IP: net.ParseIP("2001:db8:1:2:3:4:5:6")}: "2001:db8:1:2::/64",
		&net.UnixAddr{Name: "@x", Net: "unix"}:                "",
	} {
		if got := clientKey(addr); got != want {
			t.Errorf("%v: %q, want %q", addr, got, want)
		}
	}
}

// A permanent accept error ends the listener with that error.
func TestPermanentAcceptError(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		inner := newPipeListener()
		l := sftpListener(inner, 4)
		defer func() { _ = l.Close() }()
		boom := errors.New("boom")
		inner.errs <- boom
		if _, err := l.Accept(); !errors.Is(err, boom) {
			t.Fatal(err)
		}
	})
}

func selfSigned(t *testing.T) tls.Certificate {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "halvo-test"}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour), DNSNames: []string{"localhost"}}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}
}

// With TLS the 503 is sent over TLS as HTTP/1.1, even to an h2 client.
func TestHTTPOverCapAnswersOverTLS(t *testing.T) {
	cert := selfSigned(t)
	synctest.Test(t, func(t *testing.T) {
		inner := newPipeListener()
		l := httpListener(inner, 1, &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12, NextProtos: []string{"h2", "http/1.1"}})
		defer func() { _ = l.Close() }()
		first := accept(t, l)
		c1 := inner.dial()
		defer func() { _ = c1.Close() }()
		<-first
		client := tls.Client(inner.dial(), &tls.Config{InsecureSkipVerify: true, NextProtos: []string{"h2", "http/1.1"}}) //nolint:gosec // test certificate
		done := make(chan [2]string, 1)
		go func() {
			defer func() { _ = client.Close() }()
			if client.HandshakeContext(t.Context()) != nil || client.ConnectionState().NegotiatedProtocol != "http/1.1" {
				close(done)
				return
			}
			// Read to the close_notify: net.Pipe has no buffer.
			b, err := io.ReadAll(client)
			if err != nil {
				close(done)
				return
			}
			res, err := http.ReadResponse(bufio.NewReader(strings.NewReader(string(b))), nil)
			if err != nil {
				close(done)
				return
			}
			_ = res.Body.Close()
			done <- [2]string{res.Status, res.Header.Get("Retry-After")}
		}()
		synctest.Sleep(httpWait + time.Millisecond)
		res, ok := <-done
		if !ok || res[0] != "503 Service Unavailable" || res[1] != "1" {
			t.Fatalf("response %v", res)
		}
	})
}

// End to end on a real loopback socket with the shared HTTP server: the
// cap holds while a connection is open, and the 503 arrives after the wait.
func TestHTTPServerBehindCap(t *testing.T) {
	raw, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv, err := httpserver.New(httpserver.Config{Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "ok") }), Dev: true})
	if err != nil {
		t.Fatal(err)
	}
	l := httpListener(raw, 1, nil)
	go func() { _ = srv.Serve(l) }()
	t.Cleanup(func() { _ = srv.Close() })
	hold, err := (&net.Dialer{}).DialContext(t.Context(), "tcp", l.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = hold.Close() }()
	if _, err = io.WriteString(hold, "GET / HTTP/1.1\r\nHost: x\r\n\r\n"); err != nil {
		t.Fatal(err)
	}
	if line, err := bufio.NewReader(hold).ReadString('\n'); err != nil || !strings.HasPrefix(line, "HTTP/1.1 200") {
		t.Fatal(line, err)
	}
	client := &http.Client{Transport: &http.Transport{DisableKeepAlives: true}}
	get := func() (*http.Response, error) {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://"+l.Addr().String()+"/", nil)
		if err != nil {
			return nil, err
		}
		return client.Do(req)
	}
	res, err := get()
	if err != nil {
		t.Fatal(err)
	}
	_ = res.Body.Close()
	if res.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("status %d over the cap", res.StatusCode)
	}
	_ = hold.Close()
	for range 100 {
		res, err = get()
		if err == nil {
			_ = res.Body.Close()
			if res.StatusCode == http.StatusOK {
				return
			}
		}
	}
	t.Fatal("the freed slot never admitted a request")
}

// Review M2 (GA-03): while the cap is full, a handed-out connection without
// traffic for IdleUnderPressure is closed and its slot goes to the waiting
// connection; a connection with recent traffic is kept.
func TestIdleUnderPressure(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		inner := newPipeListener()
		l := New(inner, Options{Cap: 1, Wait: httpWait, IdleUnderPressure: 10 * time.Second, Reject: ServiceUnavailable(nil)})
		defer func() { _ = l.Close() }()
		first := accept(t, l)
		busy := inner.dial()
		defer func() { _ = busy.Close() }()
		a := <-first
		defer func() { _ = a.Close() }()
		// Traffic 9 s in keeps it: at 11 s it was active 2 s ago.
		synctest.Sleep(9 * time.Second)
		go func() { _, _ = busy.Write([]byte("x")) }()
		if _, err := a.Read(make([]byte, 1)); err != nil {
			t.Fatal(err)
		}
		synctest.Sleep(2 * time.Second)
		next := accept(t, l)
		refused := readAll(inner.dial())
		synctest.Sleep(httpWait + time.Millisecond)
		if got := <-refused; !strings.HasPrefix(got, "HTTP/1.1 503") {
			t.Fatalf("response %q", got)
		}
		if l.Reaped() != 0 {
			t.Fatal("active connection reaped")
		}
		// Idle for 10 s now: the next connection over the cap frees it.
		synctest.Sleep(10 * time.Second)
		waiting := inner.dial()
		defer func() { _ = waiting.Close() }()
		synctest.Wait()
		select {
		case c := <-next:
			defer func() { _ = c.Close() }()
		default:
			t.Fatal("waiting connection did not get the idle connection's slot")
		}
		if l.Reaped() != 1 || l.Open() != 1 {
			t.Fatal(l.Reaped(), l.Open())
		}
		if _, err := busy.Read(make([]byte, 1)); err == nil {
			t.Fatal("reaped connection still open")
		}
	})
}

// Without IdleUnderPressure an idle connection keeps its slot (SFTP).
func TestNoIdleReapingByDefault(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		inner := newPipeListener()
		l := New(inner, Options{Cap: 1, Wait: httpWait})
		defer func() { _ = l.Close() }()
		first := accept(t, l)
		held := inner.dial()
		defer func() { _ = held.Close() }()
		a := <-first
		defer func() { _ = a.Close() }()
		synctest.Sleep(time.Hour)
		over := readAll(inner.dial())
		synctest.Sleep(httpWait + time.Millisecond)
		<-over
		if l.Reaped() != 0 || l.Open() != 1 || l.Rejected() != 1 {
			t.Fatal(l.Reaped(), l.Open(), l.Rejected())
		}
	})
}

func TestAccessors(t *testing.T) {
	inner := newPipeListener()
	l := New(inner, Options{Cap: 7, PerKey: 3})
	defer func() { _ = l.Close() }()
	if l.Cap() != 7 || l.PerKey() != 3 || l.Addr() == nil {
		t.Fatal(l.Cap(), l.PerKey())
	}
	if d := New(newPipeListener(), Options{}); d.Cap() != 1 {
		t.Fatal(d.Cap())
	} else {
		_ = d.Close()
	}
}

// Review M2 (panel): with RejectOverKey a connection beyond its client's
// share is answered by Reject at once, while the cap has room.
func TestRejectOverKey(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		inner := newPipeListener()
		l := New(inner, Options{Cap: 10, Wait: httpWait, PerKey: 1, RejectOverKey: true, Reject: ServiceUnavailable(nil)})
		defer func() { _ = l.Close() }()
		next := accept(t, l)
		held := inner.dialFrom("192.0.2.1")
		defer func() { _ = held.Close() }()
		a := <-next
		defer func() { _ = a.Close() }()
		over := readAll(inner.dialFrom("192.0.2.1"))
		synctest.Wait()
		select {
		case got := <-over:
			if !strings.HasPrefix(got, "HTTP/1.1 503") {
				t.Fatalf("response %q", got)
			}
		default:
			t.Fatal("over-share connection not answered at once")
		}
		if l.Rejected() != 1 || l.Open() != 1 {
			t.Fatal(l.Rejected(), l.Open())
		}
	})
}
