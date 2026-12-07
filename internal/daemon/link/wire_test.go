package link

import (
	"context"
	"crypto/ed25519"
	"errors"
	"net/http"
	"net/http/httptest"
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

// wirePanel is a NodeLink server on a real h2c listener: it answers Hello and
// reports when its Connect handler starts and what the first frame was.
type wirePanel struct {
	daemonv1connect.UnimplementedNodeLinkHandler
	hello   *daemonv1.HelloResponse
	started chan bool // true when the handler started before any frame arrived
}

func (p *wirePanel) Hello(context.Context, *daemonv1.HelloRequest) (*daemonv1.HelloResponse, error) {
	return p.hello, nil
}

func (p *wirePanel) Connect(ctx context.Context, s daemonv1connect.NodeLinkConnectServerStream) error {
	got := make(chan struct{})
	go func() {
		if _, err := s.Receive(); err == nil {
			close(got)
		}
	}()
	select {
	case <-got:
		p.started <- false
	default:
		p.started <- true
	}
	<-ctx.Done()
	return nil
}

// TASK-0013: the panel registers a node for command delivery when its Connect
// handler starts. The daemon opened the stream lazily, so the handler started
// only with the first heartbeat, 15 s after Hello; for those 15 s the node
// was online but every command failed with "node not connected". In the E2E
// run the create command reached the daemon 13.6 s late. The stream must open
// on the wire right after Hello, before the daemon has anything to send.
func TestConnectStreamOpensBeforeTheFirstFrame(t *testing.T) {
	pub, key, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	panel := &wirePanel{started: make(chan bool, 1)}
	srv := connect.NewServer()
	daemonv1connect.RegisterNodeLinkHandler(srv, panel)
	mux := http.NewServeMux()
	connecthttp.Mount(mux, srv, httpserver.StreamOptions()...)
	ts := httptest.NewUnstartedServer(mux)
	ts.Config.Protocols = new(http.Protocols)
	ts.Config.Protocols.SetUnencryptedHTTP2(true)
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

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- c.Run(ctx) }()
	// The first heartbeat is due 15 s after Hello; a stream that opens only
	// with a frame misses this bound.
	select {
	case beforeFrame := <-panel.started:
		if !beforeFrame {
			t.Fatal("the Connect handler started only after the first frame")
		}
	case err := <-done:
		t.Fatalf("link stopped: %v", err)
	case <-time.After(10 * time.Second):
		t.Fatal("the Connect stream did not open within 10 s of Hello")
	}
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("link stopped with %v, want context.Canceled", err)
	}
}
