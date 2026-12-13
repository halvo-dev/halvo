package nodelink_test

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"connectrpc.com/connect/v2"
	"google.golang.org/protobuf/types/known/timestamppb"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/infra"
	"github.com/halvo/halvo/internal/panel/nodelink"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/shared/ids"
)

const (
	offline  = daemonv1.ServerState_SERVER_STATE_OFFLINE
	starting = daemonv1.ServerState_SERVER_STATE_STARTING
	running  = daemonv1.ServerState_SERVER_STATE_RUNNING
	stopping = daemonv1.ServerState_SERVER_STATE_STOPPING
)

func obs(id string, st daemonv1.ServerState) *daemonv1.ServerObservation {
	return &daemonv1.ServerObservation{ServerId: id, ObservedGeneration: 1, State: st}
}

func ack(t *testing.T, s *paneltest.Stream) *daemonv1.EventAck {
	t.Helper()
	m, err := s.Next(t)
	if err != nil {
		t.Fatalf("waiting for ack: %v", err)
	}
	if m.GetEventAck() == nil {
		t.Fatalf("got %v, want an EventAck", m)
	}
	return m.GetEventAck()
}

func wantCode(t *testing.T, what string, err error, code connect.Code, detail string) {
	t.Helper()
	if connect.CodeOf(err) != code || (detail != "" && paneltest.ErrorCode(err) != detail) {
		t.Fatalf("%s: err = %v (detail %q), want %v %q", what, err, paneltest.ErrorCode(err), code, detail)
	}
}

// AC-18 (panel side): re-enrollment invalidates unused tokens, replaces the
// key on the same row, increments the epoch, keeps the servers attached and
// closes the old epoch's streams; the old key and the old epoch fail with
// node_auth_failed.
// AC: SPEC-0001 AC-18
func TestReenrollmentFencesOldEpoch(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	admin := p.Login(p.CreateUser("admin", true))
	ctx := context.Background()
	old := p.EnrollNode("node")
	old.MustHello(t)
	srv, _ := p.CreateServer(admin, old.NodeID, "")
	stream := old.Connect(t)
	if err := stream.Send(paneltest.Heartbeat()); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { return p.App.Registry.(*nodelink.MemRegistry).Connected(old.NodeID) })

	// The response was lost: an unused extra token exists; recovery issues
	// a new one and invalidates it.
	stale, err := p.App.Infra.IssueEnrollmentToken(ctx, old.NodeID)
	if err != nil {
		t.Fatal(err)
	}
	fresh, err := p.App.Infra.IssueEnrollmentToken(ctx, old.NodeID)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := p.EnrollWith(stale.Token); paneltest.ErrorCode(err) != "enrollment_token_invalid" {
		t.Fatalf("stale token: %v", err)
	}
	renewed, res, err := p.EnrollWith(fresh.Token)
	if err != nil {
		t.Fatal(err)
	}
	if res.GetNodeId() != old.NodeID || res.GetEnrollmentEpoch() != 2 {
		t.Fatalf("re-enroll: %v", res)
	}
	var key []byte
	var servers int
	_ = p.Pool.QueryRow(ctx, "SELECT public_key FROM infra.nodes WHERE id = $1", old.NodeID).Scan(&key)
	_ = p.Pool.QueryRow(ctx, "SELECT count(*) FROM servers.servers WHERE id = $1 AND node_id = $2", srv, old.NodeID).Scan(&servers)
	if string(key) == string([]byte(old.Key.Public().(ed25519.PublicKey))) || servers != 1 {
		t.Fatalf("key replaced=%v servers attached=%d", string(key) != string([]byte(old.Key.Public().(ed25519.PublicKey))), servers)
	}
	// The old stream is closed.
	wantCode(t, "old stream", stream.Closed(t), connect.CodeUnauthenticated, "node_auth_failed")
	// Old key on every RPC.
	for _, rpc := range []string{"Hello", "GetServer", "Connect"} {
		wantNodeAuthFailed(t, "old key "+rpc, call(t, old, rpc))
	}
	// New key but old epoch.
	renewed.Epoch = 1
	_, err = renewed.Hello(nil, nil)
	wantNodeAuthFailed(t, "Hello of the old epoch", err)
	renewed.Epoch = 2
	renewed.MustHello(t)
}

// AC-20, S-04, D27: GetServer, events, CommandAccepted, CommandResult and
// Hello observations and command entries for another node's server or
// command are dropped and change nothing; CommandAccepted and CommandStatus
// of an old epoch are dropped too.
// AC: SPEC-0001 AC-20
func TestNodeBinding(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	admin := p.Login(p.CreateUser("admin", true))
	a := p.EnrollNode("node-a")
	b := p.EnrollNode("node-b")
	a.MustHello(t)
	b.MustHello(t)
	srvA, cmdA := p.CreateServer(admin, a.NodeID, "")
	srvB, _ := p.CreateServer(admin, b.NodeID, "")
	ctx := context.Background()

	// GetServer: own server works, another node's is not_found.
	if _, err := b.Client().GetServer(ctx, &daemonv1.GetServerRequest{ServerId: srvB}); err != nil {
		t.Fatalf("own GetServer: %v", err)
	}
	_, err := b.Client().GetServer(ctx, &daemonv1.GetServerRequest{ServerId: srvA})
	wantCode(t, "foreign GetServer", err, connect.CodeNotFound, "not_found")
	_, err = b.Client().GetServer(ctx, &daemonv1.GetServerRequest{ServerId: "garbage"})
	wantCode(t, "malformed GetServer", err, connect.CodeNotFound, "not_found")

	before := p.Snapshot()
	unchanged := func(what string) {
		t.Helper()
		if after := p.Snapshot(); after != before {
			t.Fatalf("%s changed state:\nbefore %s\nafter  %s", what, before, after)
		}
	}

	// Hello of B with A's server and A's command (open and finished):
	// dropped. B's own server stays as it is listed.
	_, err = b.Hello([]*daemonv1.ServerObservation{obs(srvB, offline), obs(srvA, running)}, []*daemonv1.CommandStatus{
		{CommandId: cmdA, Open: true, ExecutionDeadline: timestamppb.New(p.Clock.Now().Add(time.Minute))},
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := p.Server(srvA); got.RuntimeState != "unknown" || *got.CommandStatus != "pending" {
		t.Fatalf("foreign Hello changed server A: %+v", got)
	}
	_, err = b.Hello([]*daemonv1.ServerObservation{obs(srvB, offline)}, []*daemonv1.CommandStatus{
		{CommandId: cmdA, Result: paneltest.ResultMsg(cmdA, "")},
		{CommandId: "cmd_01m834d12we2fb9r23srjpmns9", Result: paneltest.ResultMsg("cmd_01m834d12we2fb9r23srjpmns9", "")},
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := p.Server(srvA); got.Provisioning != "pending" || *got.CommandStatus != "pending" {
		t.Fatalf("foreign Hello result changed server A: %+v", got)
	}
	before = p.Snapshot()

	// Stream of B: every message about A is dropped.
	s := b.Connect(t)
	for name, msg := range map[string]*daemonv1.ConnectRequest{
		"CommandAccepted": paneltest.Accepted(cmdA, p.Clock.Now().Add(time.Minute)),
		"CommandResult":   paneltest.Result(cmdA, ""),
		"unknown command": paneltest.Result("cmd_01m834d12we2fb9r23srjpmns9", ""),
	} {
		if err := s.Send(msg); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
	}
	// A heartbeat round trip is not observable, so send an own event and
	// wait for its ack: the stream processes messages in order.
	if err := s.Send(paneltest.Event(1, 1, srvB, offline)); err != nil {
		t.Fatal(err)
	}
	if a := ack(t, s); a.GetSeq() != 1 {
		t.Fatalf("ack %v", a)
	}
	if got := p.Server(srvA); got.Provisioning != "pending" || *got.CommandStatus != "pending" || got.RuntimeState != "unknown" {
		t.Fatalf("foreign stream messages changed server A: %+v", got)
	}
	// An event about A's server: A unchanged, the cursor of B moves on.
	if err := s.Send(paneltest.Event(1, 2, srvA, running)); err != nil {
		t.Fatal(err)
	}
	if a := ack(t, s); a.GetSeq() != 2 {
		t.Fatalf("ack %v", a)
	}
	if got := p.Server(srvA); got.RuntimeState != "unknown" {
		t.Fatalf("foreign event changed server A: %+v", got)
	}

	// Old epoch: A is re-enrolled; a CommandAccepted or CommandStatus of
	// A's own command from epoch 1 is dropped without any change.
	fresh, _ := p.App.Infra.IssueEnrollmentToken(ctx, a.NodeID)
	a2, _, err := p.EnrollWith(fresh.Token)
	if err != nil {
		t.Fatal(err)
	}
	before = p.Snapshot()
	_, err = p.App.NodeLink.Process(ctx, a.NodeID, 1, paneltest.Accepted(cmdA, p.Clock.Now().Add(time.Minute)))
	wantNodeAuthFailed(t, "CommandAccepted of the old epoch", err)
	_, err = p.App.NodeLink.Process(ctx, a.NodeID, 1, paneltest.Result(cmdA, ""))
	wantNodeAuthFailed(t, "CommandResult of the old epoch", err)
	_, err = p.App.NodeLink.Process(ctx, a.NodeID, 1, paneltest.Event(1, 1, srvA, running))
	wantNodeAuthFailed(t, "event of the old epoch", err)
	a2.Epoch = 1
	_, err = a2.Hello(nil, []*daemonv1.CommandStatus{{CommandId: cmdA, Open: true}})
	wantNodeAuthFailed(t, "CommandStatus in a Hello of the old epoch", err)
	unchanged("old-epoch messages")
}

// AC-21: online after Hello, offline 45 s after the last heartbeat, online
// again after a reconnect; a second Connect stream replaces the first.
// AC: SPEC-0001 AC-21
func TestOnlineAndStreamReplacement(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	d := p.EnrollNode("live")
	ctx := context.Background()
	status := func() string {
		n, err := p.App.Infra.GetNode(ctx, nil, d.NodeID)
		if err != nil {
			t.Fatal(err)
		}
		return n.Status(p.Clock.Now())
	}
	d.MustHello(t)
	if status() != infra.StatusOnline {
		t.Fatal("not online after Hello")
	}
	p.Clock.Advance(infra.OnlineWindow - time.Second)
	if status() != infra.StatusOnline {
		t.Fatal("offline too early")
	}
	first := d.Connect(t)
	// A heartbeat on the stream renews last_seen_at. The clock moves on
	// first, so the touch of the stream's opening (at the earlier time)
	// cannot satisfy the wait below before the heartbeat is processed.
	waitFor(t, func() bool {
		n, _ := p.App.Infra.GetNode(ctx, nil, d.NodeID)
		return n.LastSeenAt != nil && n.LastSeenAt.Equal(p.Clock.Now())
	})
	p.Clock.Advance(time.Second)
	if err := first.Send(paneltest.Heartbeat()); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool {
		n, _ := p.App.Infra.GetNode(ctx, nil, d.NodeID)
		return n.LastSeenAt != nil && n.LastSeenAt.Equal(p.Clock.Now())
	})
	p.Clock.Advance(infra.OnlineWindow - time.Second)
	if status() != infra.StatusOnline {
		t.Fatal("heartbeat did not renew liveness")
	}
	p.Clock.Advance(time.Second)
	if status() != infra.StatusOffline {
		t.Fatal("still online 45 s after the last heartbeat")
	}
	// Reconnect: Hello, then a new stream that replaces the first.
	d.MustHello(t)
	if status() != infra.StatusOnline {
		t.Fatal("not online after reconnect")
	}
	second := d.Connect(t)
	wantCode(t, "replaced stream", first.Closed(t), connect.CodeAborted, "")
	if err := second.Send(paneltest.Heartbeat()); err != nil {
		t.Fatal(err)
	}
	if reg, ok := p.App.Registry.(*nodelink.MemRegistry); !ok || !reg.Connected(d.NodeID) {
		t.Fatal("second stream not registered")
	}
	// The registry delivers to the active stream only.
	if err := p.App.Registry.Send(ctx, d.NodeID, &daemonv1.Command{CommandId: "cmd_x"}); err != nil {
		t.Fatal(err)
	}
	if m, err := second.Next(t); err != nil || m.GetCommand().GetCommandId() != "cmd_x" {
		t.Fatalf("command on the new stream: %v %v", m, err)
	}
	// Connect without a Hello of the current epoch is refused.
	fresh := p.EnrollNode("no-hello")
	s, err := fresh.Client().Connect(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	_ = s.SendHeaders()
	_, err = s.Receive()
	wantCode(t, "Connect before Hello", err, connect.CodeFailedPrecondition, "")
}

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	paneltest.Eventually(t, 10*time.Second, "condition", cond)
}

// Task: TASK-0493
func TestStreamThrottlesUnknownCommandWarnings(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	admin := p.Login(p.CreateUser("admin", true))
	a, b := p.EnrollNode("stream-a"), p.EnrollNode("stream-b")
	a.MustHello(t)
	b.MustHello(t)
	serverA, createA := p.CreateServer(admin, a.NodeID, "")
	serverB, _ := p.CreateServer(admin, b.NodeID, "")
	streamA, streamB := a.Connect(t), b.Connect(t)
	accepted := func(id string) *daemonv1.ConnectRequest {
		return paneltest.Accepted(id, p.Clock.Now().Add(time.Hour))
	}
	send := func(stream *paneltest.Stream, server string, seq uint64, messages ...*daemonv1.ConnectRequest) {
		t.Helper()
		for _, msg := range messages {
			if err := stream.Send(msg); err != nil {
				t.Fatal(err)
			}
		}
		if err := stream.Send(paneltest.Event(1, seq, server, offline)); err != nil {
			t.Fatal(err)
		}
		if got := ack(t, stream).GetSeq(); got != seq {
			t.Fatalf("ack = %d, want %d", got, seq)
		}
	}
	type warning struct {
		Message    string   `json:"msg"`
		Level      string   `json:"level"`
		Node       string   `json:"node_id"`
		Kind       string   `json:"kind"`
		Count      int      `json:"count"`
		Sample     []string `json:"sample_ids"`
		Suppressed int      `json:"suppressed"`
	}
	warnings := func(want int) []warning {
		t.Helper()
		var found []warning
		for line := range strings.SplitSeq(strings.TrimSpace(p.Logs.String()), "\n") {
			var record warning
			if err := json.Unmarshal([]byte(line), &record); err != nil {
				t.Fatalf("decode log line: %v", err)
			}
			if strings.HasSuffix(record.Message, "for an unknown command or a command of another node dropped") {
				t.Fatalf("stream logged an individual unknown command: %s", line)
			}
			if record.Message == "unknown NodeLink stream commands dropped" {
				found = append(found, record)
			}
		}
		if len(found) != want {
			t.Fatalf("got %d summary warnings, want %d: %+v", len(found), want, found)
		}
		return found
	}
	check := func(got warning, nodeID, kind string, count, suppressed int, sample []string) {
		t.Helper()
		if got.Level != "WARN" || got.Node != nodeID || got.Kind != kind || got.Count != count || got.Suppressed != suppressed || !slices.Equal(got.Sample, sample) {
			t.Fatalf("got %+v, want WARN for %s with kind %s, count %d, %d suppressed and sample %v", got, nodeID, kind, count, suppressed, sample)
		}
	}

	first := ids.New(ids.Command)
	send(streamA, serverA, 1, accepted(first))
	check(warnings(1)[0], a.NodeID, "CommandAccepted", 1, 0, []string{first})
	var suppressedIDs []string
	var messages []*daemonv1.ConnectRequest
	for i := range 6 {
		id := ids.New(ids.Command)
		suppressedIDs = append(suppressedIDs, id)
		if i%2 == 0 {
			messages = append(messages, paneltest.Result(id, ""))
		} else {
			messages = append(messages, accepted(id))
		}
	}
	p.Clock.Advance(59 * time.Second)
	send(streamA, serverA, 2, messages...)
	warnings(1)

	other := ids.New(ids.Command)
	send(streamB, serverB, 1, paneltest.Result(other, ""))
	check(warnings(2)[1], b.NodeID, "CommandResult", 1, 0, []string{other})
	p.Clock.Advance(time.Second)
	send(streamA, serverA, 3, paneltest.Result(ids.New(ids.Command), ""))
	check(warnings(3)[2], a.NodeID, "mixed", 7, 6, suppressedIDs[:5])

	// An incompatible result for an owned command still closes the stream.
	bad := paneltest.Result(createA, "")
	bad.GetCommandResult().Console = &daemonv1.ConsoleCommandOutcome{State: daemonv1.ConsoleWriteState_CONSOLE_WRITE_STATE_WRITTEN, BytesWritten: 1}
	if err := streamA.Send(bad); err != nil {
		t.Fatal(err)
	}
	wantCode(t, "refused owned stream command", streamA.Closed(t), connect.CodeInvalidArgument, "validation_failed")
	warnings(3)
}

// AC-22: Hello bounds (100/101 servers, 1000/1001 commands), a message over
// 1 MiB and an inbound burst beyond the per-node budget close the stream.
// AC: SPEC-0001 AC-22
func TestNodeLinkLimits(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	d := p.EnrollNode("limits")
	servers := func(n int) []*daemonv1.ServerObservation {
		out := make([]*daemonv1.ServerObservation, n)
		for i := range out {
			out[i] = obs("srv_01m834d12we2ev08cr3baqwge8", offline)
		}
		return out
	}
	if _, err := d.Hello(servers(nodelink.MaxHelloServers), nil); err != nil {
		t.Fatalf("100 servers: %v", err)
	}
	_, err := d.Hello(servers(nodelink.MaxHelloServers+1), nil)
	wantCode(t, "101 servers", err, connect.CodeInvalidArgument, "validation_failed")

	// Repeat a pending settings command. Its open status takes one lookup
	// instead of falling through every command handler and logging a miss.
	registry := p.App.Registry
	conn := registry.Attach(d.NodeID, 1)
	err = p.App.NodeSettings.Deliver(t.Context(), d.NodeID)
	registry.Detach(conn)
	if err != nil {
		t.Fatalf("deliver node settings: %v", err)
	}
	var commandID string
	select {
	case cmd := <-conn.Out():
		commandID = cmd.GetCommandId()
	default:
		t.Fatal("no pending settings command")
	}
	commands := make([]*daemonv1.CommandStatus, nodelink.MaxHelloCommands+1)
	for i := range commands {
		commands[i] = &daemonv1.CommandStatus{CommandId: commandID, Open: true}
	}
	if _, err := d.Hello(nil, commands[:nodelink.MaxHelloCommands]); err != nil {
		t.Fatalf("1000 commands: %v", err)
	}
	const droppedCommand = "Hello command entry for an unknown command or a command of another node dropped"
	if dropped := strings.Count(p.Logs.String(), droppedCommand); dropped != 0 {
		t.Fatalf("1000-command limit fixture reconciled %d unknown commands", dropped)
	}
	_, err = d.Hello(nil, commands)
	wantCode(t, "1001 commands", err, connect.CodeInvalidArgument, "validation_failed")
	_, err = d.Hello([]*daemonv1.ServerObservation{{ServerId: "srv_x", State: daemonv1.ServerState_SERVER_STATE_UNSPECIFIED}}, nil)
	wantCode(t, "unspecified state", err, connect.CodeInvalidArgument, "")

	// One frame over 1 MiB.
	d.NoSendLimit = true
	s := d.Connect(t)
	big := &daemonv1.ConnectRequest{Msg: &daemonv1.ConnectRequest_CommandAccepted{CommandAccepted: &daemonv1.CommandAccepted{
		CommandId: strings.Repeat("x", 1<<20+1),
	}}}
	_ = s.Send(big)
	if err := s.Closed(t); err == nil {
		t.Fatal("a frame over 1 MiB did not close the stream")
	}

	// Burst beyond the budget (clock frozen: no refill).
	d.NoSendLimit = false
	s = d.Connect(t)
	var sendErr error
	for i := 0; i < nodelink.InboundBurst+1 && sendErr == nil; i++ {
		sendErr = s.Send(paneltest.Heartbeat())
	}
	wantCode(t, "inbound burst", s.Closed(t), connect.CodeResourceExhausted, "rate_limited")
	// Unset oneof. The node's budget is spent and survives the reconnect,
	// so let it refill first.
	p.Clock.Advance(5 * time.Second)
	d.MustHello(t)
	s = d.Connect(t)
	_ = s.Send(&daemonv1.ConnectRequest{})
	wantCode(t, "unset message", s.Closed(t), connect.CodeInvalidArgument, "")
}

// AC-22: the assertion is checked before the request body is read.
// AC: SPEC-0001 AC-22
func TestAssertionBeforeBody(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	var read atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Body = readFlag{read: &read, body: r.Body}
		p.App.Handler.ServeHTTP(w, r)
	}))
	defer srv.Close()
	req, _ := http.NewRequestWithContext(context.Background(), http.MethodPost, srv.URL+"/halvo.daemon.v1.NodeLink/Hello", strings.NewReader("\x0a\x04test"))
	req.Header.Set("Content-Type", "application/proto")
	req.Header.Set("Authorization", "Bearer forged")
	res, err := srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = res.Body.Close()
	if res.StatusCode != http.StatusUnauthorized {
		t.Fatalf("status %d", res.StatusCode)
	}
	if read.Load() {
		t.Fatal("the body was read before the assertion was rejected")
	}
}
