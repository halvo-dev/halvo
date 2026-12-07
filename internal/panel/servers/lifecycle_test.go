package servers_test

import (
	"context"
	"net/http"
	"testing"
	"time"

	"google.golang.org/protobuf/types/known/timestamppb"

	genactivity "github.com/halvo/halvo/gen/activity"
	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/activity/activitytest"
	"github.com/halvo/halvo/internal/panel/infra"
	"github.com/halvo/halvo/internal/panel/nodelink"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/servers"
)

type apiServer struct {
	ID                    string     `json:"id"`
	Provisioning          string     `json:"provisioning"`
	ProvisioningErrorType *string    `json:"provisioning_error_type"`
	RuntimeState          string     `json:"runtime_state"`
	NodeOnline            bool       `json:"node_online"`
	NodeLastSeenAt        *time.Time `json:"node_last_seen_at"`
	LastCommand           *struct {
		ID        string  `json:"id"`
		Action    string  `json:"action"`
		Status    string  `json:"status"`
		ErrorType *string `json:"error_type"`
	} `json:"last_command"`
}

type fixture struct {
	t      *testing.T
	p      *paneltest.Panel
	d      *paneltest.Daemon
	owner  string // owner session (a normal user)
	admin  string
	srv    string
	create string
	stream *paneltest.Stream

	adminUser paneltest.User
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	p := paneltest.New(t, paneltest.Options{})
	adminUser := p.CreateUser("admin", true)
	f0 := adminUser
	ownerUser := p.CreateUser("owner", false)
	f := &fixture{t: t, p: p, admin: p.Login(adminUser), owner: p.Login(ownerUser), adminUser: f0}
	f.d = p.EnrollNode("life")
	f.d.MustHello(t)
	f.srv, f.create = p.CreateServer(f.admin, f.d.NodeID, ownerUser.ID)
	f.connect()
	return f
}

// connect opens a stream and waits until the panel registered it.
func (f *fixture) connect() {
	f.t.Helper()
	f.stream = f.d.Connect(f.t)
	if err := f.stream.Send(paneltest.Heartbeat()); err != nil {
		f.t.Fatal(err)
	}
	paneltest.Eventually(f.t, 10*time.Second, "stream registration", func() bool {
		return f.p.App.Registry.(*nodelink.MemRegistry).Connected(f.d.NodeID)
	})
}

func (f *fixture) get() apiServer {
	f.t.Helper()
	res := f.p.Do(paneltest.Request{Method: http.MethodGet, Path: "/api/client/servers/" + f.srv, Cookie: f.owner})
	if res.Status != http.StatusOK {
		f.t.Fatalf("get: %d %s", res.Status, res.Body)
	}
	var s apiServer
	res.JSON(f.t, &s)
	return s
}

func (f *fixture) deliver(cmdID string) servers.DeliveryOutcome {
	f.t.Helper()
	out, err := f.p.App.Servers.Deliver(context.Background(), cmdID)
	if err != nil {
		f.t.Fatal(err)
	}
	return out
}

func (f *fixture) expectCommand(cmdID string) *daemonv1.Command {
	f.t.Helper()
	m, err := f.stream.Next(f.t)
	if err != nil || m.GetCommand().GetCommandId() != cmdID {
		f.t.Fatalf("want command %s, got %v %v", cmdID, m, err)
	}
	return m.GetCommand()
}

// send sends msgs and waits until the stream processed them: the stream
// handles messages in order, so the ack of one more event behind them
// proves it. Every event among msgs is acked as well.
func (f *fixture) send(msgs ...*daemonv1.ConnectRequest) {
	f.t.Helper()
	acks := 1
	for _, m := range msgs {
		if m.GetStateChanged() != nil {
			acks++
		}
		if err := f.stream.Send(m); err != nil {
			f.t.Fatal(err)
		}
	}
	epoch, cur := f.p.Cursor(f.d.NodeID)
	// A duplicate of the cursor is acked without an effect; with no event
	// yet, the next event is a real (offline) one.
	next := uint64(cur) //nolint:gosec // test
	if next == 0 {
		next = 1
	}
	if err := f.stream.Send(paneltest.Event(uint64(epoch), next, f.srv, daemonv1.ServerState_SERVER_STATE_OFFLINE)); err != nil { //nolint:gosec // test
		f.t.Fatal(err)
	}
	for acks > 0 {
		m, err := f.stream.Next(f.t)
		if err != nil {
			f.t.Fatalf("sync: %v", err)
		}
		if m.GetEventAck() != nil {
			acks--
		}
	}
}

func (f *fixture) power(action string) (int, string, string) {
	f.t.Helper()
	res := f.p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/client/servers/" + f.srv + "/power", Cookie: f.owner,
		Body: map[string]string{"action": action}})
	var body struct {
		CommandID string `json:"command_id"`
	}
	if res.Status == http.StatusAccepted {
		res.JSON(f.t, &body)
	}
	return res.Status, res.Code(), body.CommandID
}

// AC-32: CommandAccepted moves last_command to accepted; results update
// last_command and provisioning, never runtime_state; a failed power command
// shows its error type; node_online and node_last_seen_at for the owner.
// AC: SPEC-0001 AC-32
func TestCommandLifecycle(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	p := f.p
	if s := f.get(); s.Provisioning != "pending" || s.LastCommand.Status != "pending" || s.LastCommand.Action != "create" || !s.NodeOnline || s.NodeLastSeenAt == nil {
		t.Fatalf("after create: %+v", s)
	}
	// Delivery: sent, then resent after 60 s without CommandAccepted.
	out := f.deliver(f.create)
	if out.Done || out.Retry != servers.ResendAfter {
		t.Fatalf("deliver: %+v", out)
	}
	f.expectCommand(f.create)
	if f.get().LastCommand.Status != "sent" {
		t.Fatal("not sent")
	}
	p.Clock.Advance(servers.ResendAfter)
	f.deliver(f.create)
	f.expectCommand(f.create)
	f.send(paneltest.Heartbeat()) // keep the node online at the new time

	deadline := p.Clock.Now().Add(10 * time.Minute)
	f.send(paneltest.Accepted(f.create, deadline))
	if s := f.get(); s.LastCommand.Status != "accepted" {
		t.Fatalf("after CommandAccepted: %+v", s.LastCommand)
	}
	if out := f.deliver(f.create); !out.Done {
		t.Fatal("delivery continued after CommandAccepted")
	}
	// An event sets runtime_state; the create result sets provisioning only.
	f.send(paneltest.Result(f.create, ""))
	s := f.get()
	if s.Provisioning != "ready" || s.LastCommand.Status != "succeeded" || s.RuntimeState != "offline" {
		t.Fatalf("after create result: %+v", s)
	}
	// A duplicate result is idempotent.
	f.send(paneltest.Result(f.create, "runtime_failed"))
	if s := f.get(); s.Provisioning != "ready" || s.LastCommand.Status != "succeeded" {
		t.Fatalf("duplicate result changed state: %+v", s)
	}

	// Power start, accepted, then a failed result: last_command shows the
	// error type; runtime_state stays as the events left it.
	status, _, start := f.power("start")
	if status != http.StatusAccepted {
		t.Fatalf("power: %d", status)
	}
	f.deliver(start)
	cmd := f.expectCommand(start)
	if cmd.GetStartServer().GetServerId() != f.srv || !cmd.GetExpiresAt().AsTime().Equal(p.Clock.Now().Add(servers.PowerExpiry)) {
		t.Fatalf("start command %v", cmd)
	}
	ev := paneltest.Event(1, 2, f.srv, daemonv1.ServerState_SERVER_STATE_STARTING)
	f.send(paneltest.Accepted(start, p.Clock.Now().Add(40*time.Second)), ev, paneltest.Result(start, "start_timeout"))
	s = f.get()
	if s.LastCommand.ID != start || s.LastCommand.Status != "failed" || s.LastCommand.ErrorType == nil ||
		*s.LastCommand.ErrorType != "urn:halvo:problem:start_timeout" {
		t.Fatalf("failed power command: %+v", s.LastCommand)
	}
	if s.RuntimeState != "offline" && s.RuntimeState != "starting" {
		t.Fatalf("runtime_state %s", s.RuntimeState)
	}
	// A successful power result must not change runtime_state either.
	before := p.Server(f.srv).RuntimeState
	_, _, stop := f.power("stop")
	f.send(paneltest.Accepted(stop, p.Clock.Now().Add(time.Minute)), paneltest.Result(stop, ""))
	if got := p.Server(f.srv).RuntimeState; got != before {
		t.Fatalf("power result changed runtime_state %s → %s", before, got)
	}

	// SPEC-0008 D5, D9: the create and API power actions with source api.
	ownerID := activitytest.AssertOne(t, p.Pool, genactivity.ServerPowerStart, activitytest.Server(f.srv), activitytest.Props(map[string]any{"command_id": start, "source": "api"})).ActorID
	activitytest.AssertOne(t, p.Pool, genactivity.ServerPowerStop, activitytest.Server(f.srv), activitytest.Actor(genactivity.UserActor, ownerID), activitytest.Admin(false), activitytest.Prop("source", "api"), activitytest.Prop("command_id", stop))
	var egg *string
	_ = p.Pool.QueryRow(context.Background(), "SELECT egg_id FROM servers.servers WHERE id = $1", f.srv).Scan(&egg)
	created := activitytest.AssertOne(t, p.Pool, genactivity.AdminServerCreate, activitytest.Server(f.srv), activitytest.HasSubject("server", f.srv),
		activitytest.HasSubject("node", f.d.NodeID), activitytest.Actor(genactivity.UserActor, f.adminUser.ID), activitytest.Prop("node_id", f.d.NodeID))
	if egg == nil || created.Subject("egg") != *egg || created.Properties["egg_id"] != *egg {
		t.Fatalf("admin:server.create egg: %s", created)
	}

	// node_online flips when the node goes offline (D20).
	p.Clock.Advance(infra.OnlineWindow)
	if s := f.get(); s.NodeOnline || s.RuntimeState != "unknown" || s.NodeLastSeenAt == nil {
		t.Fatalf("offline node: %+v", s)
	}
}

// AC-32: a lost final result is reconciled from the next Hello; a result
// that never arrives becomes command_lost 60 s after the execution deadline
// and a late result replaces it.
// AC: SPEC-0001 AC-32
func TestLostResults(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	p := f.p
	ctx := context.Background()
	f.send(paneltest.Accepted(f.create, p.Clock.Now().Add(time.Minute)), paneltest.Result(f.create, ""))

	// Lost final result, reconciled from Hello.
	_, _, stop := f.power("stop")
	f.send(paneltest.Accepted(stop, p.Clock.Now().Add(time.Minute)))
	if _, err := f.d.Hello(nil, []*daemonv1.CommandStatus{{CommandId: stop, Result: paneltest.ResultMsg(stop, "")}}); err != nil {
		t.Fatal(err)
	}
	if st, _ := p.Command(stop); st != "succeeded" {
		t.Fatalf("reconciled: %s", st)
	}

	// No result at all: command_lost at deadline + 60 s, then a late result.
	f.connect()
	_, _, start := f.power("start")
	deadline := p.Clock.Now().Add(40 * time.Second)
	f.send(paneltest.Accepted(start, deadline))
	p.Clock.Set(deadline.Add(servers.LostGrace - time.Second))
	f.send(paneltest.Heartbeat())
	if err := p.App.Servers.Sweep(ctx); err != nil {
		t.Fatal(err)
	}
	if st, _ := p.Command(start); st != "accepted" {
		t.Fatalf("lost too early: %s", st)
	}
	p.Clock.Set(deadline.Add(servers.LostGrace))
	if err := p.App.Servers.Sweep(ctx); err != nil {
		t.Fatal(err)
	}
	if st, code := p.Command(start); st != "failed" || code == nil || *code != "command_lost" {
		t.Fatalf("not lost: %s %v", st, code)
	}
	if s := f.get(); s.LastCommand.ErrorType == nil || *s.LastCommand.ErrorType != "urn:halvo:problem:command_lost" {
		t.Fatalf("last_command %+v", s.LastCommand)
	}
	f.send(paneltest.Result(start, ""))
	if st, code := p.Command(start); st != "succeeded" || code != nil {
		t.Fatalf("late result: %s %v", st, code)
	}
}

// AC-32, D25: an open observation from the node's current Hello keeps the
// command alive while the node is online; when the node disappears right
// after that Hello, the command becomes command_lost at deadline + 60 s and
// a late result after the reconnect replaces it.
// AC: SPEC-0001 AC-32
func TestStaleOpenObservation(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	p := f.p
	ctx := context.Background()
	f.send(paneltest.Accepted(f.create, p.Clock.Now().Add(time.Minute)), paneltest.Result(f.create, ""))
	_, _, start := f.power("start")
	deadline := p.Clock.Now().Add(20 * time.Second)
	open := []*daemonv1.CommandStatus{{CommandId: start, Open: true, ExecutionDeadline: timestamppb.New(deadline)}}

	// Online and listed open in the current Hello: not lost.
	p.Clock.Set(deadline.Add(servers.LostGrace - 10*time.Second))
	if _, err := f.d.Hello(nil, open); err != nil {
		t.Fatal(err)
	}
	if st, _ := p.Command(start); st != "accepted" {
		t.Fatalf("Hello open entry: %s", st)
	}
	p.Clock.Set(deadline.Add(servers.LostGrace))
	if err := p.App.Servers.Sweep(ctx); err != nil {
		t.Fatal(err)
	}
	if st, _ := p.Command(start); st != "accepted" {
		t.Fatalf("lost although listed open by an online node: %s", st)
	}
	// The node disappears right after that Hello: once it is offline, the
	// open observation no longer counts.
	p.Clock.Advance(infra.OnlineWindow)
	if err := p.App.Servers.Sweep(ctx); err != nil {
		t.Fatal(err)
	}
	if st, code := p.Command(start); st != "failed" || *code != "command_lost" {
		t.Fatalf("stale open observation: %s %v", st, code)
	}
	// Reconnect with the late result.
	if _, err := f.d.Hello(nil, []*daemonv1.CommandStatus{{CommandId: start, Result: paneltest.ResultMsg(start, "")}}); err != nil {
		t.Fatal(err)
	}
	if st, code := p.Command(start); st != "succeeded" || code != nil {
		t.Fatalf("late result after reconnect: %s %v", st, code)
	}
}

// AC-33: power errors and the delivery windows of commands.
// AC: SPEC-0001 AC-33
func TestPowerErrorsAndExpiry(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	p := f.p
	ctx := context.Background()

	// provisioning pending → server_not_ready.
	if st, code, _ := f.power("start"); st != http.StatusConflict || code != "server_not_ready" {
		t.Fatalf("pending: %d %s", st, code)
	}
	f.send(paneltest.Accepted(f.create, p.Clock.Now().Add(time.Minute)), paneltest.Result(f.create, ""))
	// start while stopping → server_busy; stop while stopping is fine.
	f.send(paneltest.Event(1, 2, f.srv, daemonv1.ServerState_SERVER_STATE_STOPPING))
	if p.Server(f.srv).RuntimeState != "stopping" {
		t.Fatal("setup")
	}
	if st, code, _ := f.power("start"); st != http.StatusConflict || code != "server_busy" {
		t.Fatalf("start while stopping: %d %s", st, code)
	}
	if st, _, _ := f.power("stop"); st != http.StatusAccepted {
		t.Fatalf("stop while stopping: %d", st)
	}
	// A power command not delivered within 60 s expires.
	f.stream.Close()
	waitDetached(t, f)
	_, _, start2 := f.power("stop")
	if out := f.deliver(start2); out.Done || out.Retry <= 0 || out.Retry > servers.PowerExpiry {
		t.Fatalf("undelivered: %+v", out)
	}
	p.Clock.Advance(servers.PowerExpiry)
	if out := f.deliver(start2); !out.Done {
		t.Fatal("delivery did not stop at expiry")
	}
	if st, code := p.Command(start2); st != "expired" || *code != "command_expired" {
		t.Fatalf("power expiry: %s %v", st, code)
	}
	// node offline → node_offline; nothing is queued.
	p.Clock.Advance(infra.OnlineWindow)
	_, cmds, _ := counts(t, p.Pool)
	if st, code, _ := f.power("start"); st != http.StatusConflict || code != "node_offline" {
		t.Fatalf("offline: %d %s", st, code)
	}
	if _, after, _ := counts(t, p.Pool); after != cmds {
		t.Fatal("a command was queued for an offline node")
	}

	// A CreateServer not accepted within 72 h: provisioning failed with
	// command_expired (by the sweep).
	srv2, create2 := p.CreateServer(f.admin, f.d.NodeID, "")
	p.Clock.Advance(servers.CreateExpiry - time.Second)
	if err := p.App.Servers.Sweep(ctx); err != nil {
		t.Fatal(err)
	}
	if st, _ := p.Command(create2); st != "pending" {
		t.Fatalf("expired early: %s", st)
	}
	p.Clock.Advance(time.Second)
	if err := p.App.Servers.Sweep(ctx); err != nil {
		t.Fatal(err)
	}
	row := p.Server(srv2)
	if row.Provisioning != "failed" || row.ProvisioningError == nil || *row.ProvisioningError != "command_expired" || *row.CommandStatus != "expired" {
		t.Fatalf("create after 72 h: %+v", row)
	}
	// Power on a failed provisioning → server_not_ready.
	f.d.MustHello(t)
	f.admin = p.Login(f.adminUser) // the old session expired over the 72 h
	f.srv = srv2
	res := p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/client/servers/" + srv2 + "/power", Cookie: f.admin, Body: map[string]string{"action": "start"}})
	if res.Status != http.StatusConflict || res.Code() != "server_not_ready" {
		t.Fatalf("failed provisioning: %d %s", res.Status, res.Body)
	}
}

func waitDetached(t *testing.T, f *fixture) {
	t.Helper()
	paneltest.Eventually(t, 10*time.Second, "stream detach", func() bool {
		return f.p.App.Registry.Send(context.Background(), f.d.NodeID, &daemonv1.Command{CommandId: "cmd_probe"}) != nil
	})
}
