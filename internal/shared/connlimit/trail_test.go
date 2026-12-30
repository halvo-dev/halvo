package connlimit

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net"
	"net/http"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/halvo/halvo/internal/shared/httpserver"
)

// slowNetwork is the connection of a client that gets as many bytes as the test
// lets through, and all when let is closed.
type slowNetwork struct {
	net.Conn
	let  chan int
	left int
}

func (c *slowNetwork) Read(p []byte) (int, error) {
	for c.left == 0 {
		n, open := <-c.let
		if !open {
			n = math.MaxInt
		}
		c.left = n
	}
	n, err := c.Conn.Read(p[:min(len(p), c.left)])
	c.left -= n
	return n, err
}

// pass lets n more bytes through if the client has taken those of before, in a
// bubble.
func (c *slowNetwork) pass(n int) {
	synctest.Wait()
	select {
	case c.let <- n:
	default: // there is nothing for the client
	}
	synctest.Wait()
}

// answerTo is what a client gets in the end.
type answerTo struct {
	size int
	err  error
}

// getSlowly sends a request with HTTP/2 through a slow network.
func (s identified) getSlowly(path string) (*slowNetwork, chan answerTo) {
	s.t.Helper()
	network := &slowNetwork{Conn: s.inner.dialFrom(address), let: make(chan int)}
	protocols := new(http.Protocols)
	protocols.SetUnencryptedHTTP2(true)
	transport := &http.Transport{Protocols: protocols, DialContext: func(context.Context, string, string) (net.Conn, error) { return network, nil }}
	s.t.Cleanup(transport.CloseIdleConnections)
	req, err := http.NewRequestWithContext(s.t.Context(), http.MethodGet, "http://panel"+path, nil)
	if err != nil {
		s.t.Fatal(err)
	}
	got := make(chan answerTo, 1)
	go func() {
		res, err := transport.RoundTrip(req)
		if err != nil {
			got <- answerTo{err: err}
			return
		}
		n, err := io.Copy(io.Discard, res.Body)
		_ = res.Body.Close()
		got <- answerTo{int(n), err}
	}()
	synctest.Wait()
	return network, got
}

// With HTTP/2 the server still has the end of an answer in a buffer when the
// handler has returned. The address of the client needs places again and again
// while the network takes this end, and the client gets the whole answer.
//
// Task: TASK-0726 AC-02, TASK-0738 AC-02, AC-03 (S-08, S-09)
func TestAttackEndOfAnAnswerInTheServer(t *testing.T) {
	for _, tail := range []int{500, 2000, 3000, heldBack, heldBack + 1} {
		for name, in := range map[string]func(*Listener, http.Handler) http.Handler{"in progress": (*Listener).InProgress, "identified": (*Listener).Identified} {
			t.Run(fmt.Sprintf("%d %s", tail, name), func(t *testing.T) {
				returned := make(chan struct{})
				inServer(t, 8, large(tail, returned), in, func(t *testing.T, s identified) {
					network, got := s.getSlowly("/user/a?length")
					floods := 0
					for {
						if isClosed(returned) {
							synctest.Sleep(2 * lastLook) // the listener looks several times
							s.flood()
							floods++
						}
						select {
						case a := <-got:
							if a.err != nil || a.size != chunks+tail {
								t.Errorf("the client has %d of %d bytes, %v", a.size, chunks+tail, a.err)
							}
							if floods == 0 {
								t.Error("the client had the end at once")
							}
							synctest.Sleep(2 * lastLook)
							s.want("the client has everything", 0, map[string]int{})
							return
						default:
							network.pass(256)
						}
					}
				})
			})
		}
	}
}

// The end of an answer keeps a connection only until the time that the server
// has for the answer is over, however the handler has set it.
//
// Task: TASK-0726 AC-01, TASK-0738 AC-03 (S-08)
func TestAttackEndOfAnAnswerNotTaken(t *testing.T) {
	const tail = 2000
	for _, tc := range []struct {
		name  string
		limit func(w http.ResponseWriter)
		takes time.Duration // since the end of the handler
	}{
		{"the deadline of the server", func(http.ResponseWriter) {}, httpserver.WriteTimeout},
		{"an earlier one", func(w http.ResponseWriter) {
			_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(5 * time.Second))
		}, 5 * time.Second},
		{"none", func(w http.ResponseWriter) { _ = http.NewResponseController(w).SetWriteDeadline(time.Time{}) }, noDeadline},
	} {
		t.Run(tc.name, func(t *testing.T) {
			returned := make(chan struct{})
			answer := large(tail, returned)
			handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				tc.limit(w)
				answer.ServeHTTP(w, r)
			})
			inServer(t, 8, handler, (*Listener).Identified, func(t *testing.T, s identified) {
				network, _ := s.getSlowly("/user/a?length")
				defer close(network.let)
				for !isClosed(returned) {
					network.pass(256)
				}
				synctest.Sleep(tc.takes - time.Millisecond)
				s.want("before the deadline", 1, map[string]int{"a": 1})
				synctest.Sleep(lastLook + time.Millisecond)
				s.want("after it", 0, map[string]int{})
			})
		})
	}
}

func isClosed(done <-chan struct{}) bool {
	select {
	case <-done:
		return true
	default:
		return false
	}
}

// Every request of a user on the listener of a node has its end counted by the
// listener, as the node does not count it any more: with ends that nobody takes,
// a user keeps as many connections of an address as with KeepForUser.
//
// Task: TASK-0726 AC-01 (S-08, S-09)
func TestAttackEndsOfAUser(t *testing.T) {
	returned := make(chan struct{}, 100)
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		done := make(chan struct{})
		large(2000, done).ServeHTTP(w, r)
		returned <- struct{}{}
	})
	inServer(t, 40, handler, (*Listener).InProgress, func(t *testing.T, s identified) {
		var conns []net.Conn
		for range 20 {
			network, _ := s.getSlowly("/user/a?length")
			defer close(network.let)
			for len(returned) == 0 {
				network.pass(256)
			}
			<-returned
			conns = append(conns, network.Conn)
		}
		s.want("nobody takes the ends", 10, map[string]int{"a": 10})
		network, _ := s.getSlowly("/?length") // of nobody
		defer close(network.let)
		for len(returned) == 0 {
			network.pass(256)
		}
		s.flood()
		if n := open(conns); n != 10 {
			t.Errorf("%d connections stay, want 10", n)
		}
		if n := open([]net.Conn{network.Conn}); n != 0 {
			t.Error("the end of an answer to nobody keeps its connection")
		}
	})
}

// A connection of HTTP/2 can be busy all the time, with a download or with the
// requests of others behind a proxy. The places of a request on it come back all
// the same when its answer is out.
//
// Task: TASK-0738 AC-02, AC-03 (S-09)
func TestEndOfAnAnswerOnABusyConnection(t *testing.T) {
	var stop chan struct{}
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user := strings.TrimPrefix(r.URL.Path, "/user/")
		KeepForUser(r.Context(), user)
		if user != "busy" {
			_, _ = w.Write(make([]byte, chunks))
			return
		}
		for {
			select {
			case <-stop:
				return
			case <-time.After(time.Millisecond):
				_, _ = io.WriteString(w, "x")
				_ = http.NewResponseController(w).Flush()
			}
		}
	})
	inServer(t, 100, handler, (*Listener).Identified, func(t *testing.T, s identified) {
		stop = make(chan struct{})
		transport := s.transport(true)
		get := func(user string) io.ReadCloser {
			req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://panel/user/"+user, nil)
			if err != nil {
				t.Fatal(err)
			}
			res, err := transport.RoundTrip(req)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = res.Body.Close() })
			return res.Body
		}
		busy := get("busy")
		read := make(chan error, 1)
		go func() { _, err := io.Copy(io.Discard, busy); read <- err }()
		for _, user := range []string{"a", "b"} {
			body := get(user)
			if n, err := io.Copy(io.Discard, body); n != chunks || err != nil {
				t.Errorf("%d bytes, %v", n, err)
			}
			_ = body.Close()
		}
		synctest.Sleep(100 * time.Millisecond)
		s.want("the answers are out", 1, map[string]int{"busy": 1})
		close(stop)
		if err := <-read; err != nil {
			t.Error(err)
		}
		_ = busy.Close()
		if n := s.listener.Open(); n != 1 {
			t.Errorf("%d connections, want one for all", n)
		}
	})
}

// With HTTP/2 the end of an answer goes through several goroutines of the server
// after the handler has returned. When no CPU is free, it takes them a while to
// write it. The request keeps its connection until then, but not for long when
// nothing comes: the client may have ended the stream.
//
// Task: TASK-0726 AC-02, TASK-0738 AC-02, AC-03 (S-08, S-09)
func TestAttackEndOfAnAnswerThatComesLate(t *testing.T) {
	for _, query := range []string{"", "?length"} {
		for _, late := range []time.Duration{2 * lastLook, time.Minute} {
			t.Run(fmt.Sprint(query, late), func(t *testing.T) {
				returned := make(chan struct{})
				in := func(l *Listener, h http.Handler) http.Handler {
					h = l.Identified(h)
					return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
						h.ServeHTTP(w, r)
						<-time.After(late)
					})
				}
				inServer(t, 8, large(2000, returned), in, func(t *testing.T, s identified) {
					network, got := s.getSlowly("/user/a" + query)
					close(network.let)
					<-returned
					if late > time.Second {
						synctest.Sleep(time.Second)
						s.want("nothing comes", 0, map[string]int{})
						return
					}
					synctest.Sleep(late - time.Millisecond)
					s.flood()
					if a := <-got; a.err != nil || a.size != chunks+2000 {
						t.Errorf("the client has %d of %d bytes, %v", a.size, chunks+2000, a.err)
					}
				})
			})
		}
	}
}

// The end of an answer can be with the operating system. The request keeps its
// connection until the client has it, or until the write deadline.
//
// Task: TASK-0726 AC-02, TASK-0738 AC-02, AC-03 (S-08, S-09)
func TestEndOfAnAnswerInTheQueue(t *testing.T) {
	for _, http2 := range []bool{false, true} {
		for _, taken := range []bool{true, false} {
			t.Run(fmt.Sprintf("HTTP/2 %t taken %t", http2, taken), func(t *testing.T) {
				const limit = 20 * time.Second
				answer := large(2000, make(chan struct{}))
				handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(limit))
					answer.ServeHTTP(w, r)
				})
				inServer(t, 8, handler, (*Listener).Identified, func(t *testing.T, s identified) {
					var queue atomic.Uint64
					queue.Store(1000)
					s.listener.unsent = func(net.Conn) uint64 { return queue.Load() }
					start := time.Now()
					req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://panel/user/a?length", nil)
					if err != nil {
						t.Fatal(err)
					}
					res, err := s.transport(http2).RoundTrip(req)
					if err != nil {
						t.Fatal(err)
					}
					defer func() { _ = res.Body.Close() }()
					if n, err := io.Copy(io.Discard, res.Body); n != chunks+2000 || err != nil {
						t.Fatalf("%d bytes, %v", n, err)
					}
					after := limit
					if taken {
						after = 5 * time.Second
					}
					synctest.Sleep(after - time.Since(start) - time.Millisecond)
					s.want("the end is in the queue", 1, map[string]int{"a": 1})
					if taken {
						queue.Store(0)
					}
					synctest.Sleep(lastLook + time.Millisecond)
					s.want("afterwards", 0, map[string]int{})
				})
			})
		}
	}
}

// The operating system tells how much the other side does not have yet.
//
// Task: TASK-0738 AC-02
func TestUnsent(t *testing.T) {
	inner, err := new(net.ListenConfig).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = inner.Close() }()
	c, err := new(net.Dialer).DialContext(t.Context(), "tcp", inner.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()
	_ = c.(*net.TCPConn).SetReadBuffer(16 << 10)
	server, err := largeQueue{inner}.Accept()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = server.Close() }()
	counted := &keyed{Conn: server}
	if n := unsent(counted); n != 0 {
		t.Errorf("%d bytes before the first write", n)
	}
	size := int64(0)
	for err == nil { // until both sides are full
		var n int
		_ = server.SetWriteDeadline(time.Now().Add(100 * time.Millisecond))
		n, err = server.Write(make([]byte, 64<<10))
		size += int64(n)
	}
	if !isTimeout(err) {
		t.Fatal(err)
	}
	if n := unsent(counted); n == 0 || n > uint64(size) {
		t.Errorf("%d bytes of %d that nobody reads", n, size)
	}
	if _, err := io.CopyN(io.Discard, c, size); err != nil {
		t.Fatal(err)
	}
	_ = c.(*net.TCPConn).CloseWrite() // confirms them, too
	_ = server.SetReadDeadline(time.Now().Add(20 * time.Second))
	if _, err := server.Read(make([]byte, 1)); !errors.Is(err, io.EOF) {
		t.Fatal(err)
	}
	if n := unsent(counted); n != 0 {
		t.Errorf("%d bytes after everything has been read", n)
	}
	a, b := net.Pipe()
	defer func() { _, _ = a.Close(), b.Close() }()
	if n := unsent(a); n != 0 {
		t.Errorf("%d bytes of a connection that does not tell", n)
	}
}

// On a real connection the end of an answer is with the operating system when
// the handler has returned. A client with HTTP/2 goes on sending, and would lose
// what it has not taken yet if its connection were closed.
//
// Task: TASK-0726 AC-02, TASK-0738 AC-02 (S-09)
func TestAttackEndOfAnAnswerInTheSystem(t *testing.T) {
	const share = 8
	for _, http2 := range []bool{false, true} {
		t.Run(fmt.Sprintf("HTTP/2 %t", http2), func(t *testing.T) {
			raw, err := new(net.ListenConfig).Listen(t.Context(), "tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			l := New(largeQueue{raw}, Options{Cap: 1000, PerKey: share})
			returned := make(chan struct{})
			answer := l.Identified(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if !KeepForUser(r.Context(), "a") {
					t.Error("the connection is closed")
				}
				size, _ := strconv.Atoi(r.URL.RawQuery)
				w.Header().Set("Content-Length", fmt.Sprint(size))
				_, _ = w.Write(make([]byte, size))
			}))
			srv, err := httpserver.New(httpserver.Config{Dev: true, Logger: slog.New(slog.DiscardHandler), Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				answer.ServeHTTP(w, r)
				close(returned)
			})})
			if err != nil {
				t.Fatal(err)
			}
			served := make(chan struct{})
			go func() { defer close(served); _ = srv.Serve(l) }()
			defer func() { _ = srv.Close(); <-served }()

			dial := func() net.Conn {
				c, err := new(net.Dialer).DialContext(t.Context(), "tcp", raw.Addr().String())
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = c.Close() })
				return c
			}
			slow, takes := lazyClient(t, raw.Addr().String())
			size := 2*takes + 64<<10
			network := &slowNetwork{Conn: slow, let: make(chan int)}
			protocols := new(http.Protocols)
			protocols.SetHTTP1(!http2)
			protocols.SetUnencryptedHTTP2(http2)
			transport := &http.Transport{Protocols: protocols, DialContext: func(context.Context, string, string) (net.Conn, error) { return network, nil }}
			defer transport.CloseIdleConnections()
			req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, fmt.Sprintf("http://%s/?%d", raw.Addr(), size), nil)
			if err != nil {
				t.Fatal(err)
			}
			got := make(chan answerTo, 1)
			go func() {
				res, err := transport.RoundTrip(req)
				if err != nil {
					got <- answerTo{err: err}
					return
				}
				n, err := io.Copy(io.Discard, res.Body)
				_ = res.Body.Close()
				got <- answerTo{int(n), err}
			}()
			select {
			case <-returned: // the client has read nothing yet
			case <-time.After(20 * time.Second):
				t.Fatal("the handler does not return: the queue is too small for this test")
			}
			var others []net.Conn
			for range share {
				others = append(others, dial())
			}
			// The address has needed one place more than it has: that of the
			// connection that has been waiting for the longest.
			_ = others[0].SetReadDeadline(time.Now().Add(20 * time.Second))
			if _, err := others[0].Read(make([]byte, 1)); err == nil || isTimeout(err) {
				t.Errorf("the other connection stays, %v", err)
			}
			l.keysMu.Lock()
			if owner := l.keys["127.0.0.1"]; owner == nil || owner.shared != 1 {
				t.Error("the connection of the answer is not kept")
			}
			l.keysMu.Unlock()
			close(network.let)
			if a := <-got; a.err != nil || a.size != size {
				t.Errorf("the client has %d of %d bytes, %v", a.size, size, a.err)
			}
		})
	}
}

// lazyClient connects to address. takes is how much the system of the client
// accepts before the client reads: little, but a system may round it up.
func lazyClient(t *testing.T, address string) (c net.Conn, takes int) {
	t.Helper()
	with := func(raw syscall.RawConn, do func(fd int) error) error {
		var failed error
		err := raw.Control(func(fd uintptr) { failed = do(int(fd)) })
		return errors.Join(err, failed)
	}
	dialer := net.Dialer{Control: func(_, _ string, raw syscall.RawConn) error {
		return with(raw, func(fd int) error { return syscall.SetsockoptInt(fd, syscall.SOL_SOCKET, syscall.SO_RCVBUF, 16<<10) })
	}}
	c, err := dialer.DialContext(t.Context(), "tcp", address)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	raw, err := c.(*net.TCPConn).SyscallConn()
	if err != nil {
		t.Fatal(err)
	}
	if err := with(raw, func(fd int) (err error) {
		takes, err = syscall.GetsockoptInt(fd, syscall.SOL_SOCKET, syscall.SO_RCVBUF)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return c, takes
}

func isTimeout(err error) bool {
	var ne net.Error
	return errors.As(err, &ne) && ne.Timeout()
}

// largeQueue gives each connection a send queue as large as a system lets grow
// by itself.
type largeQueue struct{ net.Listener }

func (l largeQueue) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	if err == nil {
		_ = c.(*net.TCPConn).SetWriteBuffer(1 << 20)
	}
	return c, err
}

// While the cap of all addresses is full, a connection makes room when nothing
// happens on it, but not when a request of somebody with an identity keeps it: a
// node has nothing to say between two heartbeats.
//
// Task: TASK-0726 AC-02, TASK-0738 AC-02 (S-08, S-09)
func TestIdentitiesStayWhileTheCapIsFull(t *testing.T) {
	for _, tc := range []struct {
		name  string
		in    func(*Listener, http.Handler) http.Handler
		stays []string
	}{
		{"identified", (*Listener).Identified, []string{"/node", "/user/a"}},
		{"in progress", (*Listener).InProgress, []string{"/node", "/user/a"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				const limit = 6
				inner := newPipeListener()
				l := New(inner, Options{Cap: limit, Wait: time.Second, PerKey: 4, IdleUnderPressure: 10 * time.Second, Reject: ServiceUnavailable(nil)})
				srv, err := httpserver.New(httpserver.Config{Handler: tc.in(l, byPath), Dev: true, Logger: slog.New(slog.DiscardHandler)})
				if err != nil {
					t.Fatal(err)
				}
				served := make(chan struct{})
				go func() { defer close(served); _ = srv.Serve(l) }()
				defer func() { _ = srv.Close(); <-served; synctest.Sleep(time.Minute) }()
				conns := map[string]net.Conn{}
				paths := []string{"/node", "/user/a", "/nobody", "/user/over"}
				for i, path := range paths {
					c := inner.dialFrom(fmt.Sprintf("192.0.2.%d", i+1))
					defer func() { _ = c.Close() }()
					if _, err := io.WriteString(c, slow(path)); err != nil {
						t.Fatal(err)
					}
					conns[path] = c
				}
				synctest.Wait()
				if !finish(conns["/user/over"]) {
					t.Fatal("no answer")
				}
				synctest.Sleep(11 * time.Second)
				for i := range 2 * limit {
					c := inner.dialFrom(fmt.Sprintf("198.51.100.%d", i+1))
					defer func() { _ = c.Close() }()
				}
				synctest.Wait()
				for _, path := range paths {
					if stays := !ended(conns[path]); stays != slices.Contains(tc.stays, path) {
						t.Errorf("%s stays: %t", path, stays)
					}
				}
				if l.Reaped() != 2 {
					t.Errorf("%d connections were closed, want two", l.Reaped())
				}
				for _, path := range tc.stays {
					if !finish(conns[path]) {
						t.Errorf("%s has no answer", path)
					}
				}
			})
		})
	}
}

// A connection is among the open ones before a new one can take its place.
// Otherwise it could be closed in between, and stay among them for good.
//
// Task: TASK-0726 AC-01 (S-08)
func TestAConnectionIsOpenBeforeItWaits(t *testing.T) {
	inner := newPipeListener()
	l := New(inner, Options{Cap: 10, PerKey: 4, IdleUnderPressure: time.Second})
	defer func() { _ = l.Close() }()
	l.InProgress(http.NotFoundHandler())
	l.keysMu.Lock()
	delivered := make(chan struct{})
	far, server := net.Pipe()
	defer func() { _ = far.Close() }()
	owner := &client{key: address, bound: 4, conns: 1, users: map[string]int{}}
	l.slots <- struct{}{}
	go func() {
		defer close(delivered)
		l.deliverConn(&keyed{Conn: server, l: l, client: owner})
	}()
	count := func() int {
		l.openMu.Lock()
		defer l.openMu.Unlock()
		return len(l.open)
	}
	for until := time.Now().Add(10 * time.Second); count() == 0; {
		if time.Now().After(until) {
			l.keysMu.Unlock()
			t.Fatal("the connection can lose its place before it is among the open ones")
		}
		runtime.Gosched()
	}
	l.keysMu.Unlock()
	c, err := l.Accept()
	if err != nil {
		t.Fatal(err)
	}
	<-delivered
	_ = c.Close()
	if n := count(); n != 0 {
		t.Errorf("%d connections are open", n)
	}
}

// Only a node that has proven its identity marks its connection, for all later
// requests on it.
//
// Task: TASK-0738 AC-01 (S-04, S-09)
func TestSeenNode(t *testing.T) {
	if SeenNode(t.Context()) {
		t.Error("without a listener")
	}
	var seen []bool
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = append(seen, SeenNode(r.Context()))
		byPath(w, r)
	})
	inIdentified(t, 8, handler, func(t *testing.T, s identified) {
		transport := s.transport(false)
		for _, path := range []string{"/", "/user/a", "/node", "/"} {
			req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://panel"+path, nil)
			if err != nil {
				t.Fatal(err)
			}
			res, err := transport.RoundTrip(req)
			if err != nil {
				t.Fatal(err)
			}
			_, _ = io.Copy(io.Discard, res.Body)
			_ = res.Body.Close()
		}
		if n := s.listener.Open(); n != 1 || !slices.Equal(seen, []bool{false, false, false, true}) {
			t.Errorf("%d connections, seen %v", n, seen)
		}
	})
}
