package nodelink_test

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"testing/synctest"
	"time"

	"connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connecthttp"

	"github.com/halvo/halvo/gen/proto/halvo/daemon/v1/daemonv1connect"
	"github.com/halvo/halvo/internal/panel/nodelink"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/shared/httpserver"
)

// TASK-0301: a stopping panel closes its NodeLink streams at once, so the
// HTTP server's graceful shutdown ends within a second instead of waiting
// its whole deadline for a stream that never ends on its own; the node gets
// Unavailable (a transient error it reconnects after). The "before" case
// shows the old behavior: without closing the streams, the shutdown runs
// into its 10 s deadline.
// Task: TASK-0301 AC-01
// Task: TASK-0301 AC-03
func TestShutdownClosesStreamsWithinTheDeadline(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	reg, ok := p.App.Registry.(*nodelink.MemRegistry)
	if !ok {
		t.Fatalf("registry %T", p.App.Registry)
	}
	t.Run("before", func(t *testing.T) {
		d := p.EnrollNode("before")
		d.MustHello(t)
		shutdownWithStream(t, p, d, reg, false)
	})
	t.Run("after", func(t *testing.T) {
		d := p.EnrollNode("after")
		d.MustHello(t)
		shutdownWithStream(t, p, d, reg, true)
	})
}

func shutdownWithStream(t *testing.T, p *paneltest.Panel, d *paneltest.Daemon, reg *nodelink.MemRegistry, closeStreams bool) {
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
		auth := func(next connect.ClientFunc) connect.ClientFunc {
			return func(ctx context.Context, spec connect.Spec) (connect.ClientStream, error) {
				if info, ok := connect.CallInfoForClientContext(ctx); ok {
					info.RequestHeader().Set("Authorization", "Bearer "+d.SignAssertion())
				}
				return next(ctx, spec)
			}
		}
		client := daemonv1connect.NewNodeLinkClient(connect.NewClient(
			connecthttp.NewTransport(&http.Client{Transport: tr}, "http://127.0.0.1:1", httpserver.StreamOptions()...), auth))
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		stream, err := client.Connect(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = stream.Close() }()
		if err := stream.Send(paneltest.Heartbeat()); err != nil {
			t.Fatal(err)
		}
		for !reg.Connected(d.NodeID) {
			synctest.Sleep(10 * time.Millisecond)
		}
		// TASK-0625: the handler must finish its queries before the shutdown.
		// The panel's pgxpool comes from paneltest.New, outside this bubble,
		// and puddle counts its open connections in a sync.WaitGroup: the
		// bubble may borrow idle connections but never open or close one. A
		// query still running when reg.Shutdown cancels the stream's context
		// makes pgx close its connection, and puddle's WaitGroup.Done for it
		// runs in the bubble ("WaitGroup.Add called from inside and outside
		// synctest bubble"). Connected turns true at Attach, before the
		// handler's TouchNode and the heartbeat's; Wait returns only once no
		// goroutine of the bubble is in a database call (network I/O never
		// blocks durably).
		synctest.Wait()
		recvErr := make(chan error, 1)
		go func() {
			for {
				if _, err := stream.Receive(); err != nil {
					recvErr <- err
					return
				}
			}
		}()

		start := time.Now()
		shutCtx, stop := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer stop()
		if !closeStreams {
			err := srv.Shutdown(shutCtx)
			if took := time.Since(start); !errors.Is(err, context.DeadlineExceeded) || took < 10*time.Second {
				t.Fatalf("shutdown without closing the streams: %v after %v, want the 10 s deadline", err, took)
			}
			t.Logf("before: shutdown with an open NodeLink stream took %v (%v)", time.Since(start), err)
			_ = srv.Close()
			if err := <-served; !errors.Is(err, http.ErrServerClosed) {
				t.Errorf("serve: %v", err)
			}
			tr.CloseIdleConnections()
			return
		}
		if n := reg.Shutdown(); n != 1 {
			t.Fatalf("closed %d streams, want 1", n)
		}
		if err := srv.Shutdown(shutCtx); err != nil {
			t.Fatalf("shutdown: %v after %v", err, time.Since(start))
		}
		took := time.Since(start)
		if took > time.Second {
			t.Fatalf("shutdown took %v, want ≤ 1 s", took)
		}
		t.Logf("after: shutdown with the NodeLink stream closed first took %v", took)
		select {
		case err := <-recvErr:
			if connect.CodeOf(err) != connect.CodeUnavailable {
				t.Fatalf("stream ended with %v, want unavailable", err)
			}
		case <-time.After(time.Second):
			t.Fatal("the node's stream is still open after the shutdown")
		}
		if err := <-served; !errors.Is(err, http.ErrServerClosed) {
			t.Errorf("serve: %v", err)
		}
		tr.CloseIdleConnections()
	})
}

// A stream attached after Shutdown (accepted just before the listener
// closed) is closed at once; the registry no longer routes to it.
// Task: TASK-0301 AC-03
func TestRegistryAttachAfterShutdownIsClosed(t *testing.T) {
	reg := nodelink.NewMemRegistry()
	first := reg.Attach("node_a", 1)
	if n := reg.Shutdown(); n != 1 {
		t.Fatalf("closed %d streams, want 1", n)
	}
	select {
	case <-first.Done():
	default:
		t.Fatal("attached stream still open after Shutdown")
	}
	late := reg.Attach("node_b", 1)
	select {
	case <-late.Done():
	default:
		t.Fatal("stream attached after Shutdown is open")
	}
	if reg.Connected("node_a") || reg.Connected("node_b") {
		t.Fatal("registry still routes to a closed stream")
	}
	reg.Detach(late)
	reg.Detach(first)
}
