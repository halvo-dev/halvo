package link

import (
	"context"
	"crypto/ed25519"
	"errors"
	"io"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"connectrpc.com/connect/v2"
	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/gen/proto/halvo/daemon/v1/daemonv1connect"
	"github.com/halvo/halvo/internal/daemon/enroll"
	"github.com/halvo/halvo/internal/daemon/store"
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/halvo/halvo/internal/shared/secret"
	"github.com/halvo/halvo/internal/shared/tokens"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"
)

type replay struct {
	mu   sync.Mutex
	seen map[string]bool
}

func (r *replay) Record(_ context.Context, node, jti string, _ time.Time) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	key := node + jti
	if r.seen[key] {
		return tokens.ErrReplay
	}
	r.seen[key] = true
	return nil
}

type testBackend struct {
	observations []*daemonv1.ServerObservation
	commands     []*daemonv1.CommandStatus
	seq          uint64
}

// aServer is the server of a node whose test does not say which it has. A node
// without one has observations that are empty and not nil.
var aServer = &daemonv1.ServerObservation{ServerId: ids.New(ids.Server), ObservedGeneration: 1, State: daemonv1.ServerState_SERVER_STATE_RUNNING}

func (b testBackend) HelloSnapshot(context.Context) (*daemonv1.HelloRequest, error) {
	if b.observations == nil {
		b.observations = []*daemonv1.ServerObservation{aServer}
	}
	return &daemonv1.HelloRequest{Servers: b.observations, Commands: b.commands, LastEventSeq: b.seq}, nil
}
func (b testBackend) Reports(context.Context) ([]*daemonv1.ConnectRequest, error) { return nil, nil }
func (b testBackend) Submit(_ context.Context, c *daemonv1.Command) (*daemonv1.ConnectRequest, error) {
	return &daemonv1.ConnectRequest{Msg: &daemonv1.ConnectRequest_CommandAccepted{CommandAccepted: &daemonv1.CommandAccepted{CommandId: c.GetCommandId(), ExecutionDeadline: timestamppb.New(time.Now().Add(time.Minute))}}}, nil
}

type fakeStream struct {
	ctx     context.Context
	send    func(any) error
	receive func(any) error
	done    chan struct{}
	once    sync.Once
}

func (s *fakeStream) SendHeaders() error  { return nil }
func (s *fakeStream) Send(m any) error    { return s.send(m) }
func (s *fakeStream) Receive(m any) error { return s.receive(m) }
func (s *fakeStream) CloseSend() error    { return nil }
func (s *fakeStream) Close() error        { s.once.Do(func() { close(s.done) }); return nil }

type openTransport struct {
	open func(context.Context, connect.Spec) (connect.ClientStream, error)
}

func (t openTransport) NewClientStream(ctx context.Context, spec connect.Spec) (connect.ClientStream, error) {
	return t.open(ctx, spec)
}

type peer struct {
	stream   *fakeStream
	incoming chan *daemonv1.ConnectResponse
	outgoing chan *daemonv1.ConnectRequest
	fail     chan error
}
type linkHarness struct {
	client   *Client
	store    *store.Store
	state    enroll.State
	verifier *tokens.NodeAssertionVerifier
	peers    chan *peer
	hello    func(*daemonv1.HelloRequest) (*daemonv1.HelloResponse, error)
	settings *daemonv1.NodeSettings
	// beforeSpec runs while a GetServer is under way.
	beforeSpec func()
	// rpc answers the other unary procedures (SPEC-0003 RPCs).
	rpc       func(procedure string, request proto.Message) (proto.Message, error)
	calls     []string
	mu        sync.Mutex
	lifetimes []time.Duration
}

func newLinkHarness(t *testing.T) *linkHarness {
	t.Helper()
	return enrolledLinkHarness(t, t.TempDir(), 1)
}

// enrolledLinkHarness is a node that was enrolled anew, with this number, on the
// state directory dir.
func enrolledLinkHarness(t *testing.T, dir string, epoch uint64) *linkHarness {
	t.Helper()
	pub, key, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	node := ids.New(ids.Node)
	db, err := store.OpenEnrolled(context.Background(), dir, store.Enrollment{Epoch: epoch, Key: pub}, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	state := enroll.State{NodeID: node, Epoch: epoch, Panel: "http://127.0.0.1:8080", PanelOrigin: "http://127.0.0.1:8080", SigningKeys: tokens.KeySet{"current": pub}}
	c, err := New(state, secret.FromBytes(key), true, db)
	if err != nil {
		t.Fatal(err)
	}
	verifier, err := tokens.NewNodeAssertionVerifier(func(context.Context, string) (ed25519.PublicKey, error) { return pub, nil }, &replay{seen: map[string]bool{}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	h := &linkHarness{client: c, store: db, state: state, verifier: verifier, peers: make(chan *peer, 16)}
	h.hello = func(*daemonv1.HelloRequest) (*daemonv1.HelloResponse, error) {
		_, ack, e := db.Cursor(context.Background())
		return &daemonv1.HelloResponse{EnrollmentEpoch: epoch, AckedEventSeq: ack, PanelOrigin: state.PanelOrigin, SigningKeys: []*daemonv1.SigningKey{{Kid: "current", PublicKey: pub}}, HeartbeatIntervalSeconds: 15}, e
	}
	rpc := daemonv1connect.NewNodeLinkClient(connect.NewClient(openTransport{open: h.open}))
	c.unary = rpc
	c.stream = rpc
	c.Backend = testBackend{}
	return h
}
func (h *linkHarness) close() { h.client.Close(); _ = h.store.Close() }
func (h *linkHarness) open(ctx context.Context, spec connect.Spec) (connect.ClientStream, error) {
	info, ok := connect.CallInfoForClientContext(ctx)
	if !ok {
		return nil, errors.New("missing metadata")
	}
	raw := info.RequestHeader().Get("Authorization")
	assertion, ok := strings.CutPrefix(raw, "Bearer ")
	if !ok {
		return nil, errors.New("missing bearer assertion")
	}
	if _, err := h.verifier.Verify(ctx, assertion); err != nil {
		return nil, err
	}
	h.mu.Lock()
	h.calls = append(h.calls, spec.Procedure)
	h.mu.Unlock()
	s := &fakeStream{ctx: ctx, done: make(chan struct{})}
	if spec.Procedure != daemonv1connect.NodeLinkConnectProcedure {
		var request proto.Message
		s.send = func(m any) error { request = proto.Clone(m.(proto.Message)); return nil }
		s.receive = func(m any) error {
			switch spec.Procedure {
			case daemonv1connect.NodeLinkHelloProcedure:
				response, err := h.hello(request.(*daemonv1.HelloRequest))
				if err != nil {
					return err
				}
				proto.Merge(m.(proto.Message), response)
			case daemonv1connect.NodeLinkGetServerProcedure:
				if h.beforeSpec != nil {
					h.beforeSpec()
				}
				proto.Merge(m.(proto.Message), &daemonv1.GetServerResponse{
					Server:       &daemonv1.ServerSpec{ServerId: request.(*daemonv1.GetServerRequest).GetServerId()},
					NodeSettings: h.settings,
				})
			default:
				if h.rpc == nil {
					return connect.NewError(connect.CodeUnimplemented, "unimplemented")
				}
				response, err := h.rpc(spec.Procedure, request)
				if err != nil {
					return err
				}
				proto.Merge(m.(proto.Message), response)
			}
			return nil
		}
		return s, nil
	}
	if deadline, ok := ctx.Deadline(); ok {
		h.mu.Lock()
		h.lifetimes = append(h.lifetimes, time.Until(deadline))
		h.mu.Unlock()
	}
	p := &peer{stream: s, incoming: make(chan *daemonv1.ConnectResponse, 16), outgoing: make(chan *daemonv1.ConnectRequest, 2048), fail: make(chan error, 1)}
	s.send = func(m any) error {
		select {
		case p.outgoing <- proto.Clone(m.(*daemonv1.ConnectRequest)).(*daemonv1.ConnectRequest):
			return nil
		case <-ctx.Done():
			return ctx.Err()
		case <-s.done:
			return io.EOF
		}
	}
	s.receive = func(m any) error {
		select {
		case response := <-p.incoming:
			proto.Merge(m.(proto.Message), response)
			return nil
		case err := <-p.fail:
			return err
		case <-ctx.Done():
			return ctx.Err()
		case <-s.done:
			return io.EOF
		}
	}
	h.peers <- p
	return s, nil
}

func TestTASK0508GetSpecWithUnsupportedNodeSettings(t *testing.T) {
	h := newLinkHarness(t)
	defer h.close()
	h.settings = &daemonv1.NodeSettings{ChownOnStart: true, PullDisabled: true, DnsServers: []string{"192.0.2.53"}, ConsoleLinesPerSecond: 20000, ConsoleBacklogLines: 5000}
	var applied *daemonv1.NodeSettings
	h.client.Settings = func(_ context.Context, s *daemonv1.NodeSettings) { applied = s }
	spec, err := h.client.GetSpec(t.Context(), ids.New(ids.Server))
	if err != nil || spec == nil || !applied.GetPullDisabled() || !applied.GetChownOnStart() || len(applied.GetDnsServers()) != 1 || applied.GetDnsServers()[0] != "192.0.2.53" ||
		applied.GetConsoleLinesPerSecond() != 20000 || applied.GetConsoleBacklogLines() != 5000 { // TASK-0560 AC-01
		t.Fatalf("GetSpec = %v, %v, settings = %v", spec, err, applied)
	}
}

func TestFreshAssertionsHelloOrderedReplayAndHeartbeat(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newLinkHarness(t)
		defer h.close()
		serverA, serverB := ids.New(ids.Server), ids.New(ids.Server)
		for _, id := range []string{serverA, serverB, serverA} {
			if err := h.store.Commit(context.Background(), nil, nil, &daemonv1.ServerStateChanged{ServerId: id, State: daemonv1.ServerState_SERVER_STATE_RUNNING}); err != nil {
				t.Fatal(err)
			}
		}
		if err := h.store.Ack(context.Background(), 1, 1); err != nil {
			t.Fatal(err)
		}
		h.client.Backend = testBackend{seq: 3, observations: []*daemonv1.ServerObservation{{ServerId: serverA}, {ServerId: serverB}}, commands: []*daemonv1.CommandStatus{{CommandId: ids.New(ids.Command), Open: true}, {CommandId: ids.New(ids.Command), Result: &daemonv1.CommandResult{Outcome: daemonv1.CommandOutcome_COMMAND_OUTCOME_SUCCEEDED}}}}
		originalHello := h.hello
		h.hello = func(request *daemonv1.HelloRequest) (*daemonv1.HelloResponse, error) {
			if request.GetEnrollmentEpoch() != 1 || request.GetLastEventSeq() != 3 || len(request.GetServers()) != 2 || len(request.GetCommands()) != 2 {
				t.Error("incomplete Hello", request)
			}
			return originalHello(request)
		}
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		done := make(chan error, 1)
		go func() { done <- h.client.session(ctx) }()
		p := <-h.peers
		for _, seq := range []uint64{2, 3} {
			message := <-p.outgoing
			if message.GetStateChanged().GetSeq() != seq {
				t.Fatalf("event replay: %v", message)
			}
		}
		p.incoming <- &daemonv1.ConnectResponse{Msg: &daemonv1.ConnectResponse_EventAck{EventAck: &daemonv1.EventAck{Epoch: 1, Seq: 2}}}
		synctest.Wait()
		p.fail <- connect.NewError(connect.CodeFailedPrecondition, "gap")
		if err := <-done; !Transient(err) {
			t.Fatal(err)
		}
		go func() { done <- h.client.session(ctx) }()
		p = <-h.peers
		if message := <-p.outgoing; message.GetStateChanged().GetSeq() != 3 {
			t.Fatal("did not replay unacknowledged event", message)
		}
		p.incoming <- &daemonv1.ConnectResponse{Msg: &daemonv1.ConnectResponse_Heartbeat{Heartbeat: &daemonv1.Heartbeat{SentAt: timestamppb.Now()}}}
		synctest.Sleep(15 * time.Second)
		if message := <-p.outgoing; message.GetHeartbeat() == nil {
			t.Fatal("missing 15s heartbeat", message)
		}
		if _, err := h.client.GetSpec(ctx, serverA); err != nil {
			t.Fatal(err)
		}
		cancel()
		if err := <-done; !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
		h.mu.Lock()
		defer h.mu.Unlock()
		if len(h.calls) != 5 {
			t.Fatal("missing fresh authenticated RPC", h.calls)
		}
		for _, lifetime := range h.lifetimes {
			if lifetime != 24*time.Hour {
				t.Fatal("wrong stream lifetime", lifetime)
			}
		}
	})
}

func TestReconnectBackoffOnlyForTransientErrors(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newLinkHarness(t)
		defer h.close()
		var attempts []time.Time
		var delays []time.Duration
		h.hello = func(*daemonv1.HelloRequest) (*daemonv1.HelloResponse, error) {
			attempts = append(attempts, time.Now())
			if len(attempts) <= 3 {
				return nil, connect.NewError(connect.CodeUnavailable, "transient")
			}
			return nil, connect.NewError(connect.CodeUnauthenticated, "node_auth_failed")
		}
		h.client.Jitter = func(d time.Duration) time.Duration { delays = append(delays, d); return d }
		if err := h.client.Run(context.Background()); connect.CodeOf(err) != connect.CodeUnauthenticated {
			t.Fatal(err)
		}
		if len(attempts) != 4 || len(delays) != 3 {
			t.Fatal(attempts, delays)
		}
		for i, want := range []time.Duration{time.Second, 2 * time.Second, 4 * time.Second} {
			if delays[i] != want || attempts[i+1].Sub(attempts[i]) != want {
				t.Fatal("wrong backoff", delays, attempts)
			}
		}
		for _, code := range []connect.Code{connect.CodeInvalidArgument, connect.CodeUnauthenticated, connect.CodePermissionDenied, connect.CodeNotFound} {
			if Transient(connect.NewError(code, "permanent")) {
				t.Fatal("permanent error retried", code)
			}
		}
	})
}

func TestIdleTimeoutAndEpochFencing(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newLinkHarness(t)
		defer h.close()
		done := make(chan error, 1)
		go func() { done <- h.client.session(context.Background()) }()
		p := <-h.peers
		go func() {
			for {
				select {
				case <-p.outgoing:
				case <-p.stream.done:
					return
				}
			}
		}()
		if err := <-done; connect.CodeOf(err) != connect.CodeDeadlineExceeded {
			t.Fatal("45s idle deadline", err)
		}
		original := h.hello
		h.hello = func(r *daemonv1.HelloRequest) (*daemonv1.HelloResponse, error) {
			res, err := original(r)
			res.EnrollmentEpoch = 2
			return res, err
		}
		if err := h.client.session(context.Background()); connect.CodeOf(err) != connect.CodeUnauthenticated {
			t.Fatal("foreign epoch accepted", err)
		}
	})
}

func TestRotatesStreamAfter24Hours(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newLinkHarness(t)
		defer h.close()
		done := make(chan error, 1)
		started := time.Now()
		go func() { done <- h.client.session(context.Background()) }()
		p := <-h.peers
		go func() {
			for {
				select {
				case request := <-p.outgoing:
					if request.GetHeartbeat() != nil {
						select {
						case p.incoming <- &daemonv1.ConnectResponse{Msg: &daemonv1.ConnectResponse_Heartbeat{Heartbeat: &daemonv1.Heartbeat{SentAt: timestamppb.Now()}}}:
						case <-p.stream.done:
							return
						}
					}
				case <-p.stream.done:
					return
				}
			}
		}()
		if err := <-done; err != nil {
			t.Fatal(err)
		}
		if elapsed := time.Since(started); elapsed != 24*time.Hour {
			t.Fatal("stream rotation deadline", elapsed)
		}
	})
}
