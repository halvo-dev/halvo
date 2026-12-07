package link

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connecthttp"
	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/gen/proto/halvo/daemon/v1/daemonv1connect"
	"github.com/halvo/halvo/internal/daemon/enroll"
	"github.com/halvo/halvo/internal/daemon/store"
	"github.com/halvo/halvo/internal/shared/httpserver"
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/halvo/halvo/internal/shared/secret"
	"github.com/halvo/halvo/internal/shared/tokens"
)

// TASK-0110: a TCP connection cut mid-frame surfaced as a local CodeInternal
// "protocol error: incomplete envelope: unexpected EOF"; Transient called it
// permanent, Run returned it and halvod exited.
func TestTransientClassification(t *testing.T) {
	local := func(code connect.Code, msg string, cause error) error {
		return connect.NewError(code, msg).WithCause(cause)
	}
	remote := func(code connect.Code, msg string) error {
		return connect.NewError(code, msg).WithRemote()
	}
	resetOp := &net.OpError{Op: "read", Net: "tcp", Err: os.NewSyscallError("read", syscall.ECONNRESET)}
	pipeOp := &net.OpError{Op: "write", Net: "tcp", Err: os.NewSyscallError("write", syscall.EPIPE)}
	// net/http bundles HTTP/2 with unexported error types; these mirror their
	// messages.
	rst := errors.New("stream error: stream ID 3; INTERNAL_ERROR; received from peer")
	goAway := errors.New("http2: server sent GOAWAY and closed the connection; LastStreamID=1, ErrCode=NO_ERROR, debug=\"\"")
	lost := errors.New("http2: client connection lost")
	for _, tc := range []struct {
		name string
		err  error
		want bool
	}{
		{"clean end of stream", nil, true},
		{"io.EOF", io.EOF, true},
		{"unavailable", connect.NewError(connect.CodeUnavailable, "dial tcp: connection refused"), true},
		{"deadline exceeded", connect.NewError(connect.CodeDeadlineExceeded, "panel heartbeat timeout"), true},
		{"canceled", connect.NewError(connect.CodeCanceled, "context canceled"), true},
		{"event sequence gap", remote(connect.CodeFailedPrecondition, "event sequence gap"), true},
		{"rate limited", remote(connect.CodeResourceExhausted, "rate limited"), true},
		{"outbound queue full", connect.NewError(connect.CodeResourceExhausted, "outbound queue full"), true},
		// Interrupted transports (local errors).
		{"incomplete envelope unexpected EOF", local(connect.CodeInternal, "protocol error: incomplete envelope: unexpected EOF", io.ErrUnexpectedEOF), true},
		{"incomplete envelope without cause", connect.NewError(connect.CodeInternal, "protocol error: incomplete envelope: read tcp: i/o error"), true},
		{"truncated message", local(connect.CodeInternal, "protocol error: promised 100 bytes in enveloped message, got 3 bytes", io.ErrUnexpectedEOF), true},
		{"connect end without trailer", local(connect.CodeInternal, "protocol error: unexpected EOF", io.ErrUnexpectedEOF), true},
		{"bare unexpected EOF", io.ErrUnexpectedEOF, true},
		{"wrapped unexpected EOF", fmt.Errorf("read: %w", io.ErrUnexpectedEOF), true},
		{"connection reset", local(connect.CodeUnknown, "read enveloped message: "+resetOp.Error(), resetOp), true},
		{"broken pipe", local(connect.CodeUnknown, "write message: "+pipeOp.Error(), pipeOp), true},
		{"bare connection reset", syscall.ECONNRESET, true},
		{"connection aborted", local(connect.CodeUnknown, "read", syscall.ECONNABORTED), true},
		{"closed network connection", local(connect.CodeUnknown, "read", net.ErrClosed), true},
		{"HTTP/2 stream reset", local(connect.CodeInternal, rst.Error(), rst), true},
		{"HTTP/2 stream reset during read", local(connect.CodeUnknown, "read enveloped message: "+rst.Error(), rst), true},
		{"HTTP/2 stream reset in url.Error", &url.Error{Op: "Post", URL: "https://panel/x", Err: rst}, true},
		{"HTTP/2 GOAWAY", local(connect.CodeUnknown, "read enveloped message: "+goAway.Error(), goAway), true},
		{"HTTP/2 connection lost", local(connect.CodeInternal, "protocol error: incomplete envelope: "+lost.Error(), lost), true},
		// Panel faults: stream replacement and its own internal errors.
		{"stream replaced", remote(connect.CodeAborted, "stream replaced"), true},
		{"panel internal error", remote(connect.CodeInternal, "internal error"), true},
		{"panel unknown error", remote(connect.CodeUnknown, "boom"), true},
		// Permanent: authentication, policy, node deleted, version, protocol.
		{"authentication refused", remote(connect.CodeUnauthenticated, "node authentication failed"), false},
		{"local hello mismatch", connect.NewError(connect.CodeUnauthenticated, "node_auth_failed"), false},
		{"permission denied", remote(connect.CodePermissionDenied, "forbidden"), false},
		{"node deleted", remote(connect.CodeNotFound, "node not found"), false},
		{"version mismatch", remote(connect.CodeInvalidArgument, "unsupported contract_version or version"), false},
		{"unimplemented", remote(connect.CodeUnimplemented, "unknown procedure"), false},
		{"HTTP/1 bidi", connect.NewError(connect.CodeUnimplemented, "response is HTTP/1.1: bidi streams require at least HTTP/2"), false},
		{"invalid frame", connect.NewError(connect.CodeInvalidArgument, "invalid frame"), false},
		{"invalid envelope flags", connect.NewError(connect.CodeInternal, "protocol error: invalid envelope flags 4"), false},
		{"invalid gRPC error message", connect.NewError(connect.CodeInternal, "protocol error: invalid error message \"x\""), false},
		{"unmarshal failure", local(connect.CodeInvalidArgument, "unmarshal message: proto: cannot parse", errors.New("proto: cannot parse")), false},
		{"insecure transport", local(connect.CodePermissionDenied, "transport protocol insecure", errors.New("stream error: stream ID 1; INADEQUATE_SECURITY; received from peer")), false},
		{"already exists", remote(connect.CodeAlreadyExists, "exists"), false},
		{"data loss", remote(connect.CodeDataLoss, "lost"), false},
		{"local failure", errors.New("store: disk full"), false},
		{"local internal failure", connect.NewError(connect.CodeInternal, "ack failed"), false},
		// A remote verdict never becomes transient through its text.
		{"remote denial quoting EOF", remote(connect.CodePermissionDenied, "incomplete envelope: unexpected EOF"), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := Transient(tc.err); got != tc.want {
				t.Fatalf("Transient(%v) = %v, want %v", tc.err, got, tc.want)
			}
		})
	}
}

// cutPanel serves NodeLink on a real h2c listener. The first Connect stream
// gets a response whose first envelope stops after two prefix bytes, then the
// panel closes the TCP connection under it: a network break mid-frame.
type cutPanel struct {
	wirePanel
	connects  atomic.Int32
	reconnect chan struct{}
}

func (p *cutPanel) Connect(ctx context.Context, _ daemonv1connect.NodeLinkConnectServerStream) error {
	select {
	case p.reconnect <- struct{}{}:
	default:
	}
	<-ctx.Done()
	return nil
}

type connKey struct{}

func TestRunReconnectsAfterConnectionCutMidFrame(t *testing.T) {
	pub, key, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	panel := &cutPanel{reconnect: make(chan struct{}, 1)}
	srv := connect.NewServer()
	daemonv1connect.RegisterNodeLinkHandler(srv, panel)
	mux := http.NewServeMux()
	connecthttp.Mount(mux, srv, httpserver.StreamOptions()...)
	cut := make(chan error, 1)
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != daemonv1connect.NodeLinkConnectProcedure || panel.connects.Add(1) > 1 {
			mux.ServeHTTP(w, r)
			return
		}
		conn, ok := r.Context().Value(connKey{}).(net.Conn)
		if !ok {
			cut <- errors.New("no connection in context")
			return
		}
		w.Header().Set("Content-Type", "application/connect+proto")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte{0, 0}) // two of five envelope prefix bytes
		if err := http.NewResponseController(w).Flush(); err != nil {
			cut <- err
			return
		}
		// Let the client read the partial prefix before the break.
		time.Sleep(100 * time.Millisecond) //nolint:forbidigo // real HTTP/2 connection; the client exposes no hook for having read the prefix
		cut <- conn.Close()
	})
	ts := httptest.NewUnstartedServer(handler)
	ts.Config.Protocols = new(http.Protocols)
	ts.Config.Protocols.SetUnencryptedHTTP2(true)
	ts.Config.ConnContext = func(ctx context.Context, c net.Conn) context.Context {
		return context.WithValue(ctx, connKey{}, c)
	}
	ts.Start()
	defer ts.Close()

	db, err := store.Open(context.Background(), t.TempDir(), 1)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	state := enroll.State{NodeID: ids.New(ids.Node), Epoch: 1, Panel: ts.URL, PanelOrigin: ts.URL, SigningKeys: tokens.KeySet{"current": pub}}
	panel.hello = &daemonv1.HelloResponse{EnrollmentEpoch: 1, PanelOrigin: ts.URL, SigningKeys: []*daemonv1.SigningKey{{Kid: "current", PublicKey: pub}}, HeartbeatIntervalSeconds: 15}
	c, err := New(state, secret.FromBytes(key), true, db)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	c.Backend = testBackend{}
	c.Jitter = func(time.Duration) time.Duration { return 10 * time.Millisecond }

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- c.Run(ctx) }()
	select {
	case err := <-cut:
		if err != nil {
			t.Fatalf("cut the connection: %v", err)
		}
	case err := <-done:
		t.Fatalf("link stopped before the cut: %v", err)
	case <-time.After(10 * time.Second):
		t.Fatal("the first Connect stream did not open within 10 s")
	}
	select {
	case <-panel.reconnect:
	case err := <-done:
		t.Fatalf("link stopped after the connection cut instead of reconnecting: %v", err)
	case <-time.After(10 * time.Second):
		t.Fatal("the link did not reconnect within 10 s of the cut")
	}
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("link stopped with %v, want context.Canceled", err)
	}
}

// refusingPanel refuses the first Hellos with InvalidArgument, as a panel
// did for a snapshot entry it could not validate (TASK-0110 E2E), and then
// accepts them; Connect signals the recovered link.
type refusingPanel struct {
	wirePanel
	code      connect.Code
	refuse    int32
	hellos    atomic.Int32
	connected chan struct{}
}

func (p *refusingPanel) Hello(context.Context, *daemonv1.HelloRequest) (*daemonv1.HelloResponse, error) {
	if p.hellos.Add(1) <= p.refuse {
		return nil, connect.NewError(p.code, "invalid command entry")
	}
	return p.hello, nil
}

func (p *refusingPanel) Connect(ctx context.Context, _ daemonv1connect.NodeLinkConnectServerStream) error {
	select {
	case p.connected <- struct{}{}:
	default:
	}
	<-ctx.Done()
	return nil
}

// A Hello refused with InvalidArgument keeps the node retrying with backoff
// instead of exiting; an authentication refusal stays permanent.
func TestRunRetriesHelloRefusedAsInvalid(t *testing.T) {
	pub, key, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	run := func(t *testing.T, p *refusingPanel) (*Client, *lockedWriter) {
		t.Helper()
		srv := connect.NewServer()
		daemonv1connect.RegisterNodeLinkHandler(srv, p)
		mux := http.NewServeMux()
		connecthttp.Mount(mux, srv, httpserver.StreamOptions()...)
		ts := httptest.NewUnstartedServer(mux)
		ts.Config.Protocols = new(http.Protocols)
		ts.Config.Protocols.SetUnencryptedHTTP2(true)
		ts.Start()
		t.Cleanup(ts.Close)
		db, err := store.Open(context.Background(), t.TempDir(), 1)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = db.Close() })
		state := enroll.State{NodeID: ids.New(ids.Node), Epoch: 1, Panel: ts.URL, PanelOrigin: ts.URL, SigningKeys: tokens.KeySet{"current": pub}}
		p.hello = &daemonv1.HelloResponse{EnrollmentEpoch: 1, PanelOrigin: ts.URL, SigningKeys: []*daemonv1.SigningKey{{Kid: "current", PublicKey: pub}}, HeartbeatIntervalSeconds: 15}
		c, err := New(state, secret.FromBytes(key), true, db)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(c.Close)
		logs := &lockedWriter{w: &bytes.Buffer{}}
		c.Logger = slog.New(slog.NewTextHandler(logs, nil))
		c.Backend = testBackend{}
		c.Jitter = func(time.Duration) time.Duration { return 10 * time.Millisecond }
		return c, logs
	}

	t.Run("invalid argument retries", func(t *testing.T) {
		p := &refusingPanel{code: connect.CodeInvalidArgument, refuse: 3, connected: make(chan struct{}, 1)}
		c, logs := run(t, p)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		done := make(chan error, 1)
		go func() { done <- c.Run(ctx) }()
		select {
		case <-p.connected:
		case err := <-done:
			t.Fatalf("link stopped after a refused Hello instead of retrying: %v", err)
		case <-time.After(10 * time.Second):
			t.Fatal("the link did not recover within 10 s")
		}
		if n := p.hellos.Load(); n != 4 {
			t.Fatalf("%d Hellos, want 3 refused and 1 accepted", n)
		}
		cancel()
		if err := <-done; !errors.Is(err, context.Canceled) {
			t.Fatalf("link stopped with %v, want context.Canceled", err)
		}
		out := logs.String()
		if !strings.Contains(out, "level=ERROR") || !strings.Contains(out, "panel refused the Hello") || strings.Contains(out, "failed permanently") {
			t.Fatalf("logs:\n%s", out)
		}
	})

	t.Run("authentication stays permanent", func(t *testing.T) {
		p := &refusingPanel{code: connect.CodeUnauthenticated, refuse: 100, connected: make(chan struct{}, 1)}
		c, _ := run(t, p)
		err := c.Run(context.Background())
		if connect.CodeOf(err) != connect.CodeUnauthenticated {
			t.Fatalf("Run = %v, want a permanent Unauthenticated", err)
		}
		if n := p.hellos.Load(); n != 1 {
			t.Fatalf("%d Hellos after an authentication refusal, want 1", n)
		}
	})
}

// lockedWriter serializes the link's log writes for the test's reader.
type lockedWriter struct {
	mu sync.Mutex
	w  *bytes.Buffer
}

func (l *lockedWriter) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.w.Write(p)
}

func (l *lockedWriter) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.w.String()
}
