package nodelink_test

import (
	"context"
	"errors"
	"net"
	"net/http"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connecthttp"

	"github.com/halvo/halvo/gen/proto/halvo/daemon/v1/daemonv1connect"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/shared/httpserver"
)

// pipeListener serves in-memory connections; it reports a loopback address
// so the dev-mode plain HTTP check of httpserver accepts it.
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

func (l *pipeListener) Close() error { l.once.Do(func() { close(l.done) }); return nil }

func (l *pipeListener) Addr() net.Addr { return &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 1} }

func (l *pipeListener) dial(ctx context.Context, _, _ string) (net.Conn, error) {
	client, server := net.Pipe()
	select {
	case l.conns <- server:
		return client, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-l.done:
		return nil, net.ErrClosed
	}
}

// AC-22, D17: a Connect stream through the shared server configuration
// lives longer than 30 s (ReadTimeout/WriteTimeout do not apply) and
// carries more than 1 MiB cumulatively in valid frames, and stays open;
// 45 s without any frame close it. The bubble's fake clock makes the test
// deterministic; the database calls are real.
// AC: SPEC-0001 AC-22
func TestLongLivedStream(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	d := p.EnrollNode("long")
	d.MustHello(t)

	synctest.Test(t, func(t *testing.T) {
		ln := newPipeListener()
		srv, err := httpserver.New(httpserver.Config{Handler: p.App.Handler, Dev: true, Logger: p.Logs.Logger()})
		if err != nil {
			t.Fatal(err)
		}
		served := make(chan error, 1)
		go func() { served <- srv.Serve(ln) }()

		h2 := new(http.Protocols)
		h2.SetUnencryptedHTTP2(true)
		tr := &http.Transport{Protocols: h2, DialContext: ln.dial}
		hc := &http.Client{Transport: tr}
		auth := func(next connect.ClientFunc) connect.ClientFunc {
			return func(ctx context.Context, spec connect.Spec) (connect.ClientStream, error) {
				if info, ok := connect.CallInfoForClientContext(ctx); ok {
					info.RequestHeader().Set("Authorization", "Bearer "+d.SignAssertion())
				}
				return next(ctx, spec)
			}
		}
		client := daemonv1connect.NewNodeLinkClient(connect.NewClient(
			connecthttp.NewTransport(hc, "http://127.0.0.1:1", httpserver.StreamOptions()...), auth))
		ctx, cancel := context.WithCancel(t.Context())
		stream, err := client.Connect(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() {
			cancel()
			_ = stream.Close()
			tr.CloseIdleConnections()
			_ = srv.Close()
			if err := <-served; err != nil && !errors.Is(err, http.ErrServerClosed) {
				t.Errorf("serve: %v", err)
			}
		}()
		recvErr := make(chan error, 1)
		go func() {
			for {
				if _, err := stream.Receive(); err != nil {
					recvErr <- err
					return
				}
			}
		}()

		// 40 s of frames every 5 s, 160 KiB each: 8 × 160 KiB > 1 MiB in
		// total, each frame far below the 1 MiB message limit. The large
		// frames are CommandAccepted for an unknown command (dropped).
		start := time.Now()
		padding := strings.Repeat("x", 160<<10)
		sent := 0
		var lastFrame time.Time
		for time.Since(start) < 40*time.Second {
			msg := paneltest.Accepted(padding, p.Clock.Now())
			if err := stream.Send(msg); err != nil {
				t.Fatalf("send after %v: %v", time.Since(start), err)
			}
			sent += len(padding)
			if err := stream.Send(paneltest.Heartbeat()); err != nil {
				t.Fatal(err)
			}
			lastFrame = time.Now()
			synctest.Sleep(5 * time.Second)
			select {
			case err := <-recvErr:
				t.Fatalf("stream closed after %v: %v", time.Since(start), err)
			default:
			}
		}
		if sent <= 1<<20 || time.Since(start) <= 30*time.Second {
			t.Fatalf("sent %d bytes in %v", sent, time.Since(start))
		}

		// 45 s without any frame: the rolling read deadline closes it.
		var closeErr error
		select {
		case closeErr = <-recvErr:
		case <-time.After(2 * time.Minute):
			t.Fatal("idle stream still open after 2 min")
		}
		if idle := time.Since(lastFrame); idle < 45*time.Second || idle > 46*time.Second {
			t.Fatalf("idle stream closed after %v (err %v), want 45 s", idle, closeErr)
		}
		if closeErr == nil || errors.Is(closeErr, context.Canceled) {
			t.Fatalf("close error %v", closeErr)
		}
	})
}
