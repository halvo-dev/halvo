package connlimit

import (
	"io"
	"net"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

// pipeListener hands out the server ends of net.Pipe pairs.
type pipeListener struct {
	conns chan net.Conn
	done  chan struct{}
}

func newPipeListener() *pipeListener {
	return &pipeListener{conns: make(chan net.Conn), done: make(chan struct{})}
}

func (p *pipeListener) Accept() (net.Conn, error) {
	select {
	case c := <-p.conns:
		return c, nil
	case <-p.done:
		return nil, net.ErrClosed
	}
}
func (p *pipeListener) Close() error   { close(p.done); return nil }
func (p *pipeListener) Addr() net.Addr { return &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)} }

func (p *pipeListener) dial() net.Conn {
	client, server := net.Pipe()
	p.conns <- server
	return client
}

func readAll(c net.Conn) chan string {
	out := make(chan string, 1)
	go func() {
		b, _ := io.ReadAll(c)
		out <- string(b)
	}()
	return out
}

func TestFromNoFile(t *testing.T) {
	for n, want := range map[uint64][2]int{1024: {409, 204}, 65536: {26214, 13107}, 0: {1, 1}, 1: {1, 1}, 1 << 62: {419430, 209715}} {
		if got := FromNoFile(n); got.HTTP != want[0] || got.SFTP != want[1] || got.NoFile != n {
			t.Errorf("%d: %+v", n, got)
		}
	}
	l, err := Raise()
	if err != nil || l.NoFile == 0 || l.HTTP < 1 || l.SFTP < 1 {
		t.Fatal(l, err)
	}
	if HTTPPerKey(1638) != 64 || HTTPPerKey(26214) != 262 {
		t.Fatal(HTTPPerKey(1638), HTTPPerKey(26214))
	}
	// Half of the cap for a trusted proxy, never less than for a client.
	if HTTPPerProxy(1) != 64 || HTTPPerProxy(409) != 204 || HTTPPerProxy(26214) != 13107 {
		t.Fatal(HTTPPerProxy(1), HTTPPerProxy(409), HTTPPerProxy(26214))
	}
}

// SPEC-0014 AC-12, D3 (S-09): over the HTTP cap a connection waits 1 s
// and is then answered with 503.
// AC: SPEC-0014 AC-12
func TestHTTPOverCapWaitsThen503(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		inner := newPipeListener()
		l := HTTP(inner, 1, nil, nil)
		defer func() { _ = l.Close() }()
		go func() { _, _ = l.Accept() }()
		held := inner.dial()
		defer func() { _ = held.Close() }()
		response := readAll(inner.dial())
		synctest.Sleep(HTTPWait - time.Millisecond)
		select {
		case <-response:
			t.Fatal("answered before the 1 s wait")
		default:
		}
		synctest.Sleep(2 * time.Millisecond)
		if got := <-response; !strings.HasPrefix(got, "HTTP/1.1 503 Service Unavailable\r\n") {
			t.Fatalf("response %q", got)
		}
	})
}

// GA-03 (TASK-0231): the daemon's HTTP cap closes a connection that has
// been idle for HTTPIdle while the cap is full, like the panel's (review
// M2); before, an idle keep-alive kept its slot until IdleTimeout (120 s)
// and the waiting connection was answered 503.
func TestHTTPReapsIdleUnderPressure(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		inner := newPipeListener()
		l := HTTP(inner, 1, nil, nil)
		defer func() { _ = l.Close() }()
		accepted := make(chan net.Conn, 2)
		go func() {
			for {
				c, err := l.Accept()
				if err != nil {
					return
				}
				accepted <- c
			}
		}()
		idle := inner.dial()
		defer func() { _ = idle.Close() }()
		first := <-accepted
		defer func() { _ = first.Close() }()
		synctest.Sleep(HTTPIdle + time.Millisecond)
		waiting := inner.dial()
		defer func() { _ = waiting.Close() }()
		synctest.Sleep(HTTPWait + time.Millisecond)
		select {
		case c := <-accepted:
			_ = c.Close()
		default:
			t.Fatal("the waiting connection did not get the idle connection's slot")
		}
	})
}

// SFTP sessions idle legitimately: an idle session keeps its slot and the
// connection over the cap is closed.
func TestSFTPKeepsIdleSessions(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		inner := newPipeListener()
		l := SFTP(inner, 1)
		defer func() { _ = l.Close() }()
		go func() { _, _ = l.Accept() }()
		held := inner.dial()
		defer func() { _ = held.Close() }()
		synctest.Sleep(time.Hour)
		over := readAll(inner.dial())
		synctest.Wait()
		if got := <-over; got != "" {
			t.Fatalf("sent %q", got)
		}
		if l.Open() != 1 || l.Rejected() != 1 {
			t.Fatal(l.Open(), l.Rejected())
		}
	})
}
