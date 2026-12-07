package httpserver

import (
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

// bufferedListener hands out in-memory connections with a bounded buffer per
// direction. Unlike net.Pipe, a writer does not wait for the peer's read, so
// an HTTP/1.1 client that still uploads while it wants to send a TLS alert
// cannot wedge the fake clock of a synctest bubble on crypto/tls's mutex.
type bufferedListener struct {
	conns chan net.Conn
	done  chan struct{}
	once  sync.Once
}

func (l *bufferedListener) Accept() (net.Conn, error) {
	select {
	case c := <-l.conns:
		return c, nil
	case <-l.done:
		return nil, net.ErrClosed
	}
}

func (l *bufferedListener) Close() error { l.once.Do(func() { close(l.done) }); return nil }
func (l *bufferedListener) Addr() net.Addr {
	return &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 8443}
}

func (l *bufferedListener) dial(ctx context.Context) (net.Conn, error) {
	ab, ba := make(chan []byte, 16), make(chan []byte, 16)
	closed := make(chan struct{})
	once := new(sync.Once)
	server := &bufConn{in: ab, out: ba, closed: closed, once: once, rd: newDeadline(), wd: newDeadline()}
	client := &bufConn{in: ba, out: ab, closed: closed, once: once, rd: newDeadline(), wd: newDeadline()}
	select {
	case l.conns <- server:
		return client, nil
	case <-l.done:
		return nil, net.ErrClosed
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// deadline is a settable deadline whose waiters see every change.
type deadline struct {
	mu      sync.Mutex
	at      time.Time
	changed chan struct{}
}

func newDeadline() *deadline { return &deadline{changed: make(chan struct{})} }

func (d *deadline) set(t time.Time) {
	d.mu.Lock()
	d.at = t
	close(d.changed)
	d.changed = make(chan struct{})
	d.mu.Unlock()
}

// wait returns a channel that fires at the deadline and one that fires when
// the deadline changes.
func (d *deadline) wait() (<-chan time.Time, <-chan struct{}, func()) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.at.IsZero() {
		return nil, d.changed, func() {}
	}
	t := time.NewTimer(time.Until(d.at))
	return t.C, d.changed, func() { t.Stop() }
}

type bufConn struct {
	in, out  chan []byte
	pending  []byte
	closed   chan struct{}
	once     *sync.Once
	rd, wd   *deadline
	readMu   sync.Mutex
	writeMux sync.Mutex
}

func (c *bufConn) Read(p []byte) (int, error) {
	c.readMu.Lock()
	defer c.readMu.Unlock()
	for len(c.pending) == 0 {
		fire, changed, stop := c.rd.wait()
		select {
		case b := <-c.in:
			c.pending = b
		case <-c.closed:
			stop()
			select {
			case b := <-c.in:
				c.pending = b
			default:
				return 0, io.EOF
			}
		case <-fire:
			stop()
			return 0, os.ErrDeadlineExceeded
		case <-changed:
		}
		stop()
	}
	n := copy(p, c.pending)
	c.pending = c.pending[n:]
	return n, nil
}

func (c *bufConn) Write(p []byte) (int, error) {
	c.writeMux.Lock()
	defer c.writeMux.Unlock()
	b := append([]byte(nil), p...)
	for {
		fire, changed, stop := c.wd.wait()
		select {
		case <-c.closed:
			stop()
			return 0, io.ErrClosedPipe
		default:
		}
		select {
		case c.out <- b:
			stop()
			return len(p), nil
		case <-c.closed:
			stop()
			return 0, io.ErrClosedPipe
		case <-fire:
			stop()
			return 0, os.ErrDeadlineExceeded
		case <-changed:
			stop()
		}
	}
}

func (c *bufConn) Close() error                       { c.once.Do(func() { close(c.closed) }); return nil }
func (c *bufConn) LocalAddr() net.Addr                { return &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 8443} }
func (c *bufConn) RemoteAddr() net.Addr               { return &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 50000} }
func (c *bufConn) SetReadDeadline(t time.Time) error  { c.rd.set(t); return nil }
func (c *bufConn) SetWriteDeadline(t time.Time) error { c.wd.set(t); return nil }
func (c *bufConn) SetDeadline(t time.Time) error      { c.rd.set(t); c.wd.set(t); return nil }

// serveTLS starts s (TLS, HTTP/1.1 and HTTP/2) on a buffered in-memory
// listener and returns a client that speaks only the given protocol.
func serveTLS(t *testing.T, s *Server, client *tls.Config, h2 bool) *http.Client {
	t.Helper()
	l := &bufferedListener{conns: make(chan net.Conn), done: make(chan struct{})}
	served := make(chan error, 1)
	go func() { served <- s.Serve(l) }()
	protocols := new(http.Protocols)
	if h2 {
		protocols.SetHTTP2(true)
	} else {
		protocols.SetHTTP1(true)
	}
	tr := &http.Transport{
		Protocols:       protocols,
		TLSClientConfig: client,
		DialContext:     func(ctx context.Context, _, _ string) (net.Conn, error) { return l.dial(ctx) },
	}
	t.Cleanup(func() {
		tr.CloseIdleConnections()
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		if err := s.Shutdown(ctx); err != nil {
			_ = s.Close()
		}
		if err := <-served; !errors.Is(err, http.ErrServerClosed) {
			t.Errorf("Serve: %v", err)
		}
		synctest.Sleep(time.Second)
	})
	return &http.Client{Transport: tr}
}

// result is what a test handler reports about its own body or writes.
type result struct {
	bytes   int64
	err     error
	elapsed time.Duration // of the failing call, or of the whole transfer
}

const (
	steadyChunk   = 1 << 10
	steadySeconds = 40 // longer than the 30 s server-wide timeouts and REST deadline
)

type transferRoutes struct {
	uploads, downloads, stalls chan result
}

// transferServer mounts the test routes: /upload and /rest-upload read the
// whole body; /download writes 1 KiB per second for 40 s; /flood writes as
// fast as the client reads.
func transferServer(t *testing.T) (*Server, *transferRoutes, *tls.Config) {
	t.Helper()
	cert, pool := testCert(t)
	rt := &transferRoutes{uploads: make(chan result, 4), downloads: make(chan result, 4), stalls: make(chan result, 4)}
	upload := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		var n int64
		buf := make([]byte, 4<<10)
		var err error
		for {
			began := time.Now()
			var k int
			k, err = r.Body.Read(buf)
			n += int64(k)
			if err != nil {
				if !errors.Is(err, io.EOF) {
					rt.uploads <- result{bytes: n, err: err, elapsed: time.Since(began)}
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				break
			}
		}
		rt.uploads <- result{bytes: n, elapsed: time.Since(start)}
		w.WriteHeader(http.StatusNoContent)
	})
	download := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		start := time.Now()
		var n int64
		for i := 0; i < steadySeconds; i++ {
			k, err := w.Write([]byte(strings.Repeat("d", steadyChunk)))
			n += int64(k)
			if err != nil {
				rt.downloads <- result{bytes: n, err: err}
				return
			}
			_ = http.NewResponseController(w).Flush() // a failed flush shows up in the next write
			time.Sleep(time.Second)                   //nolint:forbidigo // the bubble's fake clock paces a handler goroutine, where synctest.Sleep's Wait is not allowed
		}
		rt.downloads <- result{bytes: n, elapsed: time.Since(start)}
	})
	flood := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		chunk := []byte(strings.Repeat("f", 32<<10))
		var n int64
		for {
			began := time.Now()
			k, err := w.Write(chunk)
			n += int64(k)
			if err != nil {
				rt.stalls <- result{bytes: n, err: err, elapsed: time.Since(began)}
				return
			}
			if n > 1<<30 {
				rt.stalls <- result{bytes: n}
				return
			}
		}
	})
	mux := http.NewServeMux()
	mux.Handle("PUT /upload", Transfer()(upload))
	mux.Handle("GET /download", Transfer()(download))
	mux.Handle("GET /flood", Transfer()(flood))
	mux.Handle("PUT /rest-upload", REST(RouteLimits{MaxBodyBytes: 1 << 20})(upload))
	s, err := New(Config{Handler: mux, TLSConfig: &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12}, Logger: quiet})
	if err != nil {
		t.Fatal(err)
	}
	return s, rt, &tls.Config{RootCAs: pool, ServerName: "halvo.test", MinVersion: tls.VersionTLS12}
}

// steadyBody sends 1 KiB per second for 40 s, or stalls for stall after the
// first KiB when stall > 0.
func steadyBody(stall time.Duration) (io.ReadCloser, int64) {
	pr, pw := io.Pipe()
	go func() {
		for i := 0; i < steadySeconds; i++ {
			if _, err := pw.Write([]byte(strings.Repeat("u", steadyChunk))); err != nil {
				return
			}
			if stall > 0 {
				time.Sleep(stall) //nolint:forbidigo // the bubble's fake clock paces a body goroutine, where synctest.Sleep's Wait is not allowed
				_ = pw.CloseWithError(errors.New("client gave up"))
				return
			}
			time.Sleep(time.Second) //nolint:forbidigo // the bubble's fake clock paces a body goroutine, where synctest.Sleep's Wait is not allowed
		}
		_ = pw.Close()
	}()
	return pr, steadySeconds * steadyChunk
}

func put(t *testing.T, hc *http.Client, path string, body io.ReadCloser, length int64) (*http.Response, error) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPut, "https://halvo.test"+path, body)
	if err != nil {
		t.Fatal(err)
	}
	req.ContentLength = length
	return hc.Do(req)
}

// SPEC-0003 AC-14 (D40): over TLS with HTTP/1.1 and with HTTP/2, a 40 s
// steady upload and download outlive the 30 s server-wide timeouts, a 31 s
// stall in a body fails at the 30 s read deadline, a reader that stops on a
// download fails at the 30 s write deadline, and a REST route keeps its 30 s
// total deadline.
// AC: SPEC-0003 AC-14
func TestTransferRouteClass(t *testing.T) {
	for _, proto := range []struct {
		name string
		h2   bool
	}{{"HTTP/1.1", false}, {"HTTP/2", true}} {
		t.Run(proto.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				s, rt, client := transferServer(t)
				hc := serveTLS(t, s, client, proto.h2)
				wantMajor := 1
				if proto.h2 {
					wantMajor = 2
				}

				// Steady upload, 40 s.
				body, n := steadyBody(0)
				resp, err := put(t, hc, "/upload", body, n)
				if err != nil {
					t.Fatal(err)
				}
				_ = resp.Body.Close()
				got := <-rt.uploads
				if resp.StatusCode != http.StatusNoContent || resp.ProtoMajor != wantMajor || got.err != nil || got.bytes != n || got.elapsed < 39*time.Second {
					t.Fatalf("steady upload: %d %s, %+v", resp.StatusCode, resp.Proto, got)
				}

				// Steady download, 40 s.
				req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, "https://halvo.test/download", nil)
				resp, err = hc.Do(req)
				if err != nil {
					t.Fatal(err)
				}
				read, err := io.Copy(io.Discard, resp.Body)
				_ = resp.Body.Close()
				got = <-rt.downloads
				if err != nil || read != steadySeconds*steadyChunk || got.err != nil || got.elapsed < 39*time.Second {
					t.Fatalf("steady download: read %d, %v, %+v", read, err, got)
				}

				// A 31 s stall in the body: the handler's read fails at 30 s.
				body, n = steadyBody(31 * time.Second)
				resp, err = put(t, hc, "/upload", body, n)
				if err == nil {
					_ = resp.Body.Close()
				}
				got = <-rt.uploads
				if !errors.Is(got.err, os.ErrDeadlineExceeded) || got.elapsed != TransferReadDeadline || got.bytes != steadyChunk {
					t.Fatalf("stalled body: %+v, want os.ErrDeadlineExceeded after %v", got, TransferReadDeadline)
				}

				// A reader that stops: the blocked write fails at 30 s.
				ctx, cancel := context.WithCancel(t.Context())
				req, _ = http.NewRequestWithContext(ctx, http.MethodGet, "https://halvo.test/flood", nil)
				resp, err = hc.Do(req)
				if err != nil {
					t.Fatal(err)
				}
				got = <-rt.stalls // the client never reads the body
				cancel()
				_ = resp.Body.Close()
				// The write deadline fires at 30 s. On HTTP/1.1 the failing
				// Write returns after crypto/tls closed the connection, which
				// bounds its close_notify by its own 5 s write deadline.
				linger := time.Duration(0)
				if !proto.h2 {
					linger = 5 * time.Second
				}
				if !errors.Is(got.err, os.ErrDeadlineExceeded) && !proto.h2 || got.err == nil || got.elapsed != TransferWriteDeadline+linger {
					t.Fatalf("stalled reader: %+v (%v), want a write error after %v", got, got.err, TransferWriteDeadline+linger)
				}

				// The same steady upload on a REST route is cut at 30 s.
				body, n = steadyBody(0)
				start := time.Now()
				resp, err = put(t, hc, "/rest-upload", body, n)
				if err == nil {
					_ = resp.Body.Close()
				}
				got = <-rt.uploads
				_ = body.Close() // ends the sender goroutine
				if got.err == nil || got.bytes >= n {
					t.Fatalf("REST route accepted a 40 s upload: %+v", got)
				}
				if cut := time.Since(start); cut < DefaultDeadline-time.Second || cut > DefaultDeadline+time.Second {
					t.Fatalf("REST upload cut after %v, want at the %v deadline", cut, DefaultDeadline)
				}
			})
		})
	}
}

// Transfer has no body limit: a body larger than the REST default passes.
func TestTransferHasNoBodyLimit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, rt, client := transferServer(t)
		hc := serveTLS(t, s, client, true)
		size := int64(4 * DefaultBodyLimit)
		resp, err := put(t, hc, "/upload", io.NopCloser(strings.NewReader(strings.Repeat("x", int(size)))), size)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if got := <-rt.uploads; resp.StatusCode != http.StatusNoContent || got.bytes != size {
			t.Fatalf("large body: %d %+v", resp.StatusCode, got)
		}
		resp, err = put(t, hc, "/rest-upload", io.NopCloser(strings.NewReader(strings.Repeat("x", 2<<20))), 2<<20)
		if err == nil {
			_ = resp.Body.Close()
		}
		if got := <-rt.uploads; got.err == nil {
			t.Fatalf("REST route accepted 2 MiB over its 1 MiB limit: %+v", got)
		}
	})
}

// The transfer class also works over a real loopback TCP listener with TLS
// (a short smoke test; the timing cases above run on the fake clock).
func TestTransferOverRealListener(t *testing.T) {
	s, rt, client := transferServer(t)
	var lc net.ListenConfig
	ln, err := lc.Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	served := make(chan error, 1)
	go func() { served <- s.Serve(ln) }()
	t.Cleanup(func() {
		_ = s.Close()
		if err := <-served; !errors.Is(err, http.ErrServerClosed) {
			t.Errorf("Serve: %v", err)
		}
	})
	for _, h2 := range []bool{false, true} {
		protocols := new(http.Protocols)
		if h2 {
			protocols.SetHTTP2(true)
		} else {
			protocols.SetHTTP1(true)
		}
		tr := &http.Transport{Protocols: protocols, TLSClientConfig: client}
		hc := &http.Client{Transport: tr}
		size := int64(3 << 20)
		req, _ := http.NewRequestWithContext(t.Context(), http.MethodPut, "https://"+ln.Addr().String()+"/upload", strings.NewReader(strings.Repeat("r", int(size))))
		req.Host = "halvo.test"
		resp, err := hc.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		got := <-rt.uploads
		if resp.StatusCode != http.StatusNoContent || got.bytes != size || resp.ProtoMajor != map[bool]int{false: 1, true: 2}[h2] {
			t.Fatalf("h2=%v: %d %s %+v", h2, resp.StatusCode, resp.Proto, got)
		}
		tr.CloseIdleConnections()
	}
}
