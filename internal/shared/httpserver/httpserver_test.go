package httpserver

import (
	"bufio"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/binary"
	"errors"
	"io"
	"log/slog"
	"math/big"
	"net"
	"net/http"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connecthttp"
	"google.golang.org/protobuf/types/known/wrapperspb"
)

// pipeListener is an in-memory listener: every dial is a net.Pipe, so the
// whole HTTP/2 stack runs inside a synctest bubble with a fake clock.
type pipeListener struct {
	conns chan net.Conn
	done  chan struct{}
	once  sync.Once
}

func newPipeListener() *pipeListener {
	return &pipeListener{conns: make(chan net.Conn), done: make(chan struct{})}
}

func (l *pipeListener) Accept() (net.Conn, error) {
	select {
	case c := <-l.conns:
		return c, nil
	case <-l.done:
		return nil, net.ErrClosed
	}
}

func (l *pipeListener) Close() error {
	l.once.Do(func() { close(l.done) })
	return nil
}

func (l *pipeListener) Addr() net.Addr { return &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 8443} }

func (l *pipeListener) dial(ctx context.Context) (net.Conn, error) {
	server, client := net.Pipe()
	select {
	case l.conns <- server:
		return client, nil
	case <-l.done:
		return nil, net.ErrClosed
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

var quiet = slog.New(slog.DiscardHandler)

// serve starts s on a pipe listener and returns an HTTP/2 client for it.
func serve(t *testing.T, s *Server, tlsClient *tls.Config) (*http.Client, *pipeListener) {
	t.Helper()
	l := newPipeListener()
	served := make(chan error, 1)
	go func() { served <- s.Serve(l) }()
	protocols := new(http.Protocols)
	if tlsClient == nil {
		protocols.SetUnencryptedHTTP2(true)
	} else {
		protocols.SetHTTP2(true)
	}
	tr := &http.Transport{
		Protocols:       protocols,
		TLSClientConfig: tlsClient,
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
		// Let closing connections finish their linger inside the bubble.
		synctest.Sleep(time.Second)
	})
	return &http.Client{Transport: tr}, l
}

var echoSpec = connect.Spec{StreamType: connect.StreamTypeBidi, Procedure: "/halvo.test.v1.Echo/Stream"}

// echo returns every received message until the client closes its side.
func echo(_ context.Context, _ connect.Spec, stream connect.ServerStream) error {
	for {
		var m wrapperspb.BytesValue
		if err := stream.Receive(&m); err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}
		if err := stream.Send(&m); err != nil {
			return err
		}
	}
}

// echoServer mounts the echo stream twice: at / with the stream route class
// and at /rest/ with the REST route class.
func echoServer(t *testing.T) *Server {
	t.Helper()
	cs := connect.NewServer()
	cs.Register(connect.Method{Spec: echoSpec, Handler: echo})
	streamMux := http.NewServeMux()
	connecthttp.Mount(streamMux, cs, StreamOptions()...)
	restMux := http.NewServeMux()
	connecthttp.Mount(restMux, cs, StreamOptions()...)
	top := http.NewServeMux()
	top.Handle("/", Stream()(streamMux))
	top.Handle("/rest/", http.StripPrefix("/rest", REST(RouteLimits{})(restMux)))
	s, err := New(Config{Handler: top, Dev: true, Logger: quiet})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func openStream(t *testing.T, hc *http.Client, base string) connect.ClientStream {
	t.Helper()
	// The client has no send limit here, so the server-side limit is what
	// the tests exercise.
	tr := connecthttp.NewTransport(hc, base, connecthttp.WithReadMaxBytes(StreamMessageLimit))
	stream, err := connect.NewClient(tr).CallClientStream(t.Context(), echoSpec)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = stream.Close() })
	return stream
}

func roundTrip(stream connect.ClientStream, size int) error {
	if err := stream.Send(wrapperspb.Bytes(make([]byte, size))); err != nil {
		return err
	}
	var got wrapperspb.BytesValue
	if err := stream.Receive(&got); err != nil {
		return err
	}
	if len(got.GetValue()) != size {
		return errors.New("echo size mismatch")
	}
	return nil
}

// TestStreamRouteOutlivesRESTLimits is the AC-22 server part (D17): a stream
// lives longer than 30 s with more than 1 MiB of valid frames and stays
// open; a single frame over 1 MiB fails; 45 s without a frame closes it;
// the same traffic on a REST route is cut by its body limit and deadline.
// AC: SPEC-0001 AC-22
func TestStreamRouteOutlivesRESTLimits(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		hc, _ := serve(t, echoServer(t), nil)
		base := "http://127.0.0.1:8443"

		stream := openStream(t, hc, base)
		start := time.Now()
		total := 0
		for i := 0; i < 40; i++ { // 40 s, 41 × 64 KiB > 2.5 MiB
			synctest.Sleep(time.Second)
			if err := roundTrip(stream, 64<<10); err != nil {
				t.Fatalf("message %d at %v: %v", i, time.Since(start), err)
			}
			total += 64 << 10
		}
		if time.Since(start) <= 35*time.Second || total <= 1<<20 {
			t.Fatalf("stream lived %v with %d bytes; want > 35 s and > 1 MiB", time.Since(start), total)
		}
		// Every received message renews the 45 s read deadline.
		synctest.Sleep(44 * time.Second)
		if err := roundTrip(stream, 16); err != nil {
			t.Fatalf("stream closed after 44 s idle: %v", err)
		}
		// 45 s without any frame closes the stream.
		idleFrom := time.Now()
		var m wrapperspb.BytesValue
		err := stream.Receive(&m)
		if err == nil || errors.Is(err, io.EOF) {
			t.Fatalf("idle stream: Receive = %v, want an error", err)
		}
		if got := time.Since(idleFrom); got != StreamReadDeadline {
			t.Fatalf("idle stream closed after %v, want %v", got, StreamReadDeadline)
		}

		// A single frame over 1 MiB fails; one just below passes.
		big := openStream(t, hc, base)
		if err := roundTrip(big, StreamMessageLimit-16); err != nil {
			t.Fatalf("frame below 1 MiB: %v", err)
		}
		err = roundTrip(big, StreamMessageLimit+1)
		if connect.CodeOf(err) != connect.CodeResourceExhausted {
			t.Fatalf("frame over 1 MiB: err = %v (code %v), want resource_exhausted", err, connect.CodeOf(err))
		}

		// REST route, same traffic: the 64 KiB body limit cuts the first frame.
		rest := openStream(t, hc, base+"/rest")
		if err := roundTrip(rest, 64<<10); err == nil {
			t.Fatal("REST route accepted a 64 KiB frame")
		}
		// REST route, small frames: the 30 s total deadline cuts the stream.
		slow := openStream(t, hc, base+"/rest")
		restStart := time.Now()
		var restErr error
		for restErr == nil && time.Since(restStart) < time.Minute {
			restErr = roundTrip(slow, 1<<10)
			synctest.Sleep(5 * time.Second)
		}
		if restErr == nil {
			t.Fatal("REST route kept a stream open for a minute")
		}
		if got := time.Since(restStart); got < DefaultDeadline || got > DefaultDeadline+5*time.Second {
			t.Fatalf("REST stream cut after %v, want at the %v deadline", got, DefaultDeadline)
		}
	})
}

func TestEnvelopeReaderBackstop(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var readErr error
		h := Stream()(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
			_, readErr = io.Copy(io.Discard, r.Body)
		}))
		s, err := New(Config{Handler: h, Dev: true, Logger: quiet})
		if err != nil {
			t.Fatal(err)
		}
		hc, _ := serve(t, s, nil)
		frame := func(n int) []byte {
			b := make([]byte, 5+n)
			binary.BigEndian.PutUint32(b[1:5], uint32(n)) //nolint:gosec // test sizes are small and positive
			return b
		}
		body := append(frame(10), frame(0)...)
		body = append(body, frame(StreamMessageLimit+10)...)
		req, _ := http.NewRequestWithContext(t.Context(), http.MethodPost, "http://127.0.0.1:8443/", strings.NewReader(string(body)))
		resp, err := hc.Do(req)
		if err == nil {
			_ = resp.Body.Close()
		}
		if !errors.Is(readErr, ErrMessageTooLarge) {
			t.Fatalf("raw oversized frame: read error = %v, want ErrMessageTooLarge", readErr)
		}
	})
}

func TestRESTBodyLimits(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		read := func(w http.ResponseWriter, r *http.Request) {
			if _, err := io.Copy(io.Discard, r.Body); err != nil {
				var mbe *http.MaxBytesError
				if errors.As(err, &mbe) {
					w.WriteHeader(http.StatusBadRequest)
					return
				}
			}
			w.WriteHeader(http.StatusNoContent)
		}
		mux := http.NewServeMux()
		mux.Handle("/api/", REST(RouteLimits{})(http.HandlerFunc(read)))
		mux.Handle("/login", REST(RouteLimits{MaxBodyBytes: LoginBodyLimit})(http.HandlerFunc(read)))
		s, err := New(Config{Handler: mux, Dev: true, Logger: quiet})
		if err != nil {
			t.Fatal(err)
		}
		hc, _ := serve(t, s, nil)
		for _, c := range []struct {
			path string
			size int
			want int
		}{
			{"/api/x", DefaultBodyLimit, 204},
			{"/api/x", DefaultBodyLimit + 1, 400},
			{"/login", LoginBodyLimit, 204},
			{"/login", LoginBodyLimit + 1, 400},
		} {
			req, _ := http.NewRequestWithContext(t.Context(), http.MethodPost, "http://127.0.0.1:8443"+c.path, strings.NewReader(strings.Repeat("x", c.size)))
			resp, err := hc.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			_ = resp.Body.Close()
			if resp.StatusCode != c.want {
				t.Errorf("POST %s with %d bytes: %d, want %d", c.path, c.size, resp.StatusCode, c.want)
			}
		}
	})
}

// rawConn opens an HTTP/1 connection to a plaintext server on a pipe.
func rawConn(t *testing.T, h http.Handler) net.Conn {
	t.Helper()
	s, err := New(Config{Handler: h, Dev: true, Logger: quiet})
	if err != nil {
		t.Fatal(err)
	}
	_, l := serve(t, s, nil)
	c, err := l.dial(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return c
}

func untilClosed(c net.Conn) time.Duration {
	start := time.Now()
	_, _ = io.Copy(io.Discard, c)
	return time.Since(start)
}

func TestReadHeaderTimeoutAndHeaderLimit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ok := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })

		slow := rawConn(t, ok)
		go func() { _, _ = io.WriteString(slow, "GET / HTTP/1.1\r\nHost: x\r\n") }()
		if got := untilClosed(slow); got != ReadHeaderTimeout {
			t.Fatalf("partial header closed after %v, want %v", got, ReadHeaderTimeout)
		}

		big := rawConn(t, ok)
		go func() {
			_, _ = io.WriteString(big, "GET / HTTP/1.1\r\nHost: x\r\nX-Big: "+strings.Repeat("a", 2*MaxHeaderBytes)+"\r\n\r\n")
		}()
		resp, err := http.ReadResponse(bufio.NewReader(big), nil)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusRequestHeaderFieldsTooLarge {
			t.Fatalf("oversized header: %d, want 431", resp.StatusCode)
		}
	})
}

func TestIdleTimeout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := rawConn(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) }))
		go func() { _, _ = io.WriteString(c, "GET / HTTP/1.1\r\nHost: x\r\n\r\n") }()
		br := bufio.NewReader(c)
		resp, err := http.ReadResponse(br, nil)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		start := time.Now()
		_, _ = io.Copy(io.Discard, br)
		if got := time.Since(start); got != IdleTimeout {
			t.Fatalf("idle keep-alive closed after %v, want %v", got, IdleTimeout)
		}
	})
}

func testCert(t *testing.T) (tls.Certificate, *x509.CertPool) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "halvo.test"},
		DNSNames:     []string{"halvo.test"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	pool.AddCert(cert)
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key, Leaf: cert}, pool
}

func TestTLSHandshakeTimeoutAndHTTP2(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		cert, pool := testCert(t)
		h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.TLS == nil || r.ProtoMajor != 2 {
				w.WriteHeader(http.StatusTeapot)
				return
			}
			w.WriteHeader(http.StatusNoContent)
		})
		s, err := New(Config{Handler: h, TLSConfig: &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12}, Logger: quiet})
		if err != nil {
			t.Fatal(err)
		}
		hc, l := serve(t, s, &tls.Config{RootCAs: pool, ServerName: "halvo.test", MinVersion: tls.VersionTLS12})

		req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, "https://halvo.test/", nil)
		resp, err := hc.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusNoContent || resp.ProtoMajor != 2 {
			t.Fatalf("TLS request: %d %s, want 204 over HTTP/2", resp.StatusCode, resp.Proto)
		}

		// A client that never sends a ClientHello is dropped after 10 s,
		// not after ReadHeaderTimeout.
		c, err := l.dial(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = c.Close() }()
		if got := untilClosed(c); got != TLSHandshakeTimeout {
			t.Fatalf("silent TLS client dropped after %v, want %v", got, TLSHandshakeTimeout)
		}
	})
}

func TestConfigRules(t *testing.T) {
	ok := http.NewServeMux()
	if _, err := New(Config{Handler: ok}); err == nil {
		t.Error("plain HTTP outside dev mode accepted")
	}
	if _, err := New(Config{Dev: true}); err == nil {
		t.Error("nil handler accepted")
	}
	if _, err := New(Config{Handler: ok, TLSConfig: &tls.Config{MinVersion: tls.VersionTLS12}}); err == nil {
		t.Error("TLS config without certificate accepted")
	}
	s, err := New(Config{Handler: ok, Dev: true, Logger: quiet})
	if err != nil {
		t.Fatal(err)
	}
	hs := s.srv
	if hs.MaxHeaderBytes != 16<<10 || hs.ReadHeaderTimeout != 5*time.Second || hs.ReadTimeout != 30*time.Second ||
		hs.WriteTimeout != 30*time.Second || hs.IdleTimeout != 120*time.Second {
		t.Fatalf("server limits: %+v", hs)
	}
	if !hs.Protocols.UnencryptedHTTP2() || hs.Protocols.HTTP2() {
		t.Fatalf("dev protocols = %v", hs.Protocols)
	}

	// Plain HTTP needs a loopback listener, even in dev mode.
	var lc net.ListenConfig
	l, err := lc.Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	pub := &addrListener{Listener: l, addr: &net.TCPAddr{IP: net.IPv4(192, 0, 2, 1), Port: 80}}
	if err := s.Serve(pub); err == nil || errors.Is(err, http.ErrServerClosed) {
		t.Fatalf("plain HTTP on a non-loopback listener: %v", err)
	}
	if got := len(StreamOptions()); got != 2 {
		t.Fatalf("StreamOptions has %d options, want read and send limit", got)
	}
}

type addrListener struct {
	net.Listener
	addr net.Addr
}

func (l *addrListener) Addr() net.Addr { return l.addr }
