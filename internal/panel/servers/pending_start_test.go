package servers_test

import (
	"context"
	"net/http"
	"testing"
	"time"

	"google.golang.org/protobuf/types/known/timestamppb"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/servers"
)

const (
	afterCrash       = daemonv1.PendingStartReason_PENDING_START_REASON_CRASH_BACKOFF
	afterHostRestart = daemonv1.PendingStartReason_PENDING_START_REASON_HOST_RESTART

	isOffline = daemonv1.ServerState_SERVER_STATE_OFFLINE
	isRunning = daemonv1.ServerState_SERVER_STATE_RUNNING
)

// pendingReport is a ServerRuntimeReport with a waiting start; a zero time is
// none.
func pendingReport(server string, reason daemonv1.PendingStartReason, at time.Time) *daemonv1.ServerRuntimeReport {
	p := &daemonv1.PendingStart{Reason: reason}
	if !at.IsZero() {
		p.NextAttemptAt = timestamppb.New(at)
	}
	return &daemonv1.ServerRuntimeReport{ServerId: server, PendingStart: p}
}

func runtimeMessage(r *daemonv1.ServerRuntimeReport) *daemonv1.ConnectRequest {
	return &daemonv1.ConnectRequest{Msg: &daemonv1.ConnectRequest_ServerRuntime{ServerRuntime: r}}
}

// waiting is Server.pending_start as "reason" or "reason time", "null", or
// "absent".
func waiting(t *testing.T, server map[string]any) string {
	t.Helper()
	v, sent := server["pending_start"]
	if !sent {
		return "absent"
	}
	if v == nil {
		return "null"
	}
	p, _ := v.(map[string]any)
	reason, _ := p["reason"].(string)
	at, sent := p["next_attempt_at"]
	if !sent || len(p) != 2 {
		t.Fatalf("pending_start %v", p)
	}
	if at, ok := at.(string); ok {
		return reason + " " + at
	}
	return reason
}

func (w *lw) wantWaiting(when, server, want string) {
	w.t.Helper()
	if got := waiting(w.t, w.server(server)); got != want {
		w.t.Errorf("%s: pending_start %s, want %s", when, got, want)
	}
}

// stored reads what the database keeps of a waiting start.
func (w *lw) stored(server string) string {
	w.t.Helper()
	return str(w.text(`SELECT coalesce(pending_start, '-') || CASE WHEN pending_start_at IS NULL THEN '' ELSE ' at' END FROM servers.servers WHERE id = $1`, server))
}

// v113World is a node with NodeLink v1.13, as the release that negotiates it
// will have.
func v113World(t *testing.T) *lw {
	t.Helper()
	negotiateV113(t)
	w := newLW(t)
	w.d.Contract = "v1.13"
	w.d.MustHello(t)
	return w
}

// The latest report of a server's own node is stored and served: with its time
// only while that lies ahead, and only for an offline server.
//
// Task: TASK-0653 AC-01
func TestServerPendingStart(t *testing.T) {
	w := v113World(t)
	srv := w.ownedServer(nil)
	w.wantWaiting("before a report", srv, "null")
	at := w.p.Clock.Now().UTC().Truncate(time.Second).Add(32 * time.Second)
	shown := "crash_backoff " + at.Format(time.RFC3339)
	w.mustProcess(runtimeMessage(pendingReport(srv, afterCrash, at)))
	w.wantWaiting("a crash", srv, shown)

	// Another node neither sets nor clears it (S-04).
	other := w.p.EnrollNode("other")
	other.Contract = "v1.13"
	other.MustHello(t)
	for _, r := range []*daemonv1.ServerRuntimeReport{pendingReport(srv, afterHostRestart, time.Time{}), {ServerId: srv}} {
		if _, err := w.p.App.NodeLink.Process(context.Background(), other.NodeID, int64(other.Epoch), runtimeMessage(r)); err != nil { //nolint:gosec // epoch ≥ 1
			t.Fatal(err)
		}
		w.wantWaiting("a report of another node", srv, shown)
	}

	// What the node cannot mean is dropped like every invalid report.
	invalid := pendingReport(srv, afterCrash, time.Time{})
	invalid.PendingStart.NextAttemptAt = &timestamppb.Timestamp{Nanos: -1}
	for _, r := range []*daemonv1.ServerRuntimeReport{invalid, pendingReport(srv, 0, at), pendingReport(srv, 99, at)} {
		w.mustProcess(runtimeMessage(r))
		w.wantWaiting("an invalid report", srv, shown)
	}

	w.p.Clock.Advance(32 * time.Second)
	w.wantWaiting("a time that passed", srv, "crash_backoff")
	w.mustProcess(runtimeMessage(pendingReport(srv, afterHostRestart, time.Time{})))
	w.wantWaiting("no time", srv, "host_restart")
	w.mustProcess(runtimeMessage(pendingReport(srv, afterHostRestart, w.p.Clock.Now().Add(servers.MaxPendingStartWait+time.Second))))
	w.wantWaiting("a time of a wrong clock", srv, "host_restart")
	w.mustProcess(runtimeMessage(&daemonv1.ServerRuntimeReport{ServerId: srv}))
	w.wantWaiting("the end", srv, "null")
}

// The report of a crash can overtake the state change. The page shows the
// waiting start once the server is offline.
//
// Task: TASK-0653 AC-01
func TestPendingStartBeforeTheStateChange(t *testing.T) {
	w := v113World(t)
	srv := w.ownedServer(nil)
	w.mustProcess(paneltest.Event(w.d.Epoch, 1, srv, isRunning))
	w.mustProcess(runtimeMessage(pendingReport(srv, afterCrash, time.Time{})))
	w.wantWaiting("still running", srv, "null")
	w.mustProcess(paneltest.Event(w.d.Epoch, 2, srv, isOffline))
	w.wantWaiting("offline", srv, "crash_backoff")
}

// A waiting start ends when the server runs, is stopped, suspended or deleted,
// when the node does not know the server any more and when it goes back to a
// version without the field, also without another report. A report that the
// node sent before it learned of a suspension or deletion does not bring it
// back.
//
// Task: TASK-0653 AC-01
func TestPendingStartIsCleared(t *testing.T) {
	w := v113World(t)
	pending := func() string {
		srv := w.ownedServer(nil)
		w.exec("UPDATE servers.servers SET install_state = 'succeeded' WHERE id = $1", srv)
		w.mustProcess(runtimeMessage(pendingReport(srv, afterCrash, w.p.Clock.Now().Add(time.Minute))))
		if got := w.stored(srv); got != "crash_backoff at" {
			t.Fatalf("setup: stored %s", got)
		}
		return srv
	}
	cleared := func(when, srv string) {
		t.Helper()
		if got := w.stored(srv); got != "-" {
			t.Errorf("%s: %s is still stored", when, got)
		}
	}
	late := func(when, srv string) {
		t.Helper()
		w.mustProcess(runtimeMessage(pendingReport(srv, afterCrash, w.p.Clock.Now().Add(time.Minute))))
		cleared(when, srv)
	}

	srv := pending()
	w.mustProcess(paneltest.Event(w.d.Epoch, 1, srv, daemonv1.ServerState_SERVER_STATE_STARTING))
	cleared("starting", srv)

	for _, action := range []string{"stop", "kill"} {
		srv = pending()
		refused := commandID(t, w.power(w.admin, srv, action))
		w.mustProcess(paneltest.Result(refused, "server_not_running"))
		if got := w.stored(srv); got != "crash_backoff at" {
			t.Errorf("a failed %s: stored %s", action, got)
		}
		w.mustProcess(paneltest.Result(commandID(t, w.power(w.admin, srv, action)), ""))
		cleared(action, srv)
	}

	srv = pending()
	okStatus(t, "suspend", w.do(w.admin, http.MethodPost, w.adminPath(srv, "/suspension"), map[string]bool{"suspended": true}), http.StatusOK)
	cleared("suspended", srv)
	late("a late report of a suspended server", srv)

	srv = pending()
	w.mustDelete(srv, false)
	cleared("deleted", srv)
	late("a late report of a deleted server", srv)

	kept, unknown := pending(), pending()
	hello := func() {
		t.Helper()
		if _, err := w.d.Hello([]*daemonv1.ServerObservation{{ServerId: kept, State: isOffline, ObservedGeneration: 1}}, nil); err != nil {
			t.Fatal(err)
		}
	}
	hello()
	cleared("unknown to the node", unknown)
	if got := w.stored(kept); got != "crash_backoff at" {
		t.Errorf("a reconnect: stored %s", got)
	}
	w.d.Contract = "v1.12"
	hello()
	cleared("back to v1.12", kept)
	w.wantWaiting("back to v1.12", kept, "absent")
}

// A server that moves leaves the waiting start behind, at the commit and at the
// way back, and the node that it left cannot set one.
//
// Task: TASK-0653 AC-01
func TestPendingStartStaysBehindOnATransfer(t *testing.T) {
	negotiateV113(t)
	w := newTW(t)
	for _, d := range []*paneltest.Daemon{w.src, w.dst} {
		d.Contract = "v1.13"
		d.MustHello(t)
	}
	w.exec(`UPDATE servers.servers SET runtime_state='offline' WHERE id=$1`, w.srv)
	report := func(d *paneltest.Daemon) {
		t.Helper()
		if _, err := w.p.App.NodeLink.Process(context.Background(), d.NodeID, int64(d.Epoch), runtimeMessage(pendingReport(w.srv, afterHostRestart, w.p.Clock.Now().Add(time.Minute)))); err != nil { //nolint:gosec // epoch ≥ 1
			t.Fatal(err)
		}
	}
	stored := func(when string, want int) {
		t.Helper()
		if got := w.n(`SELECT num_nonnulls(pending_start, pending_start_at) FROM servers.servers WHERE id=$1`, w.srv); got != want {
			t.Errorf("%s: %d columns set, want %d", when, got, want)
		}
	}
	id := w.mustStart()
	w.toVerified(id)
	report(w.src)
	stored("before the move", 2)
	w.advance(id)
	stored("moved", 0)
	report(w.src)
	stored("a late report of the source", 0)
	report(w.dst)
	stored("a report of the target", 2)
	w.result(w.dst, w.cmd(id, "commit_command_id"), "not_found", nil)
	w.advance(id)
	wantStatus(t, "revert", w.p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/application/servers/" + w.srv + "/transfer/revert", Cookie: w.admin}), http.StatusAccepted, "")
	w.advance(id)
	w.result(w.dst, w.cleanupCmd(id, w.dst.NodeID), "", cancelState(daemonv1.CancelTransferState_CANCEL_TRANSFER_STATE_PUBLISHED))
	w.advance(id)
	if w.nodeOf(w.srv) != w.src.NodeID {
		t.Fatal("setup: not reverted")
	}
	stored("moved back", 0)
}

// A node below v1.13 reports nothing: the field is absent, whatever it sends
// and whatever is stored.
//
// Task: TASK-0653 AC-02
func TestPendingStartOfAnOlderNode(t *testing.T) {
	w := v113World(t)
	srv := w.ownedServer(nil)
	w.d.Contract = "v1.12"
	w.d.MustHello(t)
	w.exec("UPDATE servers.servers SET runtime_state = 'offline', pending_start = 'crash_backoff' WHERE id = $1", srv)
	w.wantWaiting("v1.12", srv, "absent")
	stream := w.d.Connect(t)
	for _, m := range []*daemonv1.ConnectRequest{runtimeMessage(pendingReport(srv, afterHostRestart, time.Time{})), paneltest.Event(w.d.Epoch, 1, srv, isOffline)} {
		if err := stream.Send(m); err != nil {
			t.Fatal(err)
		}
	}
	if m, err := stream.Next(t); err != nil || m.GetEventAck().GetSeq() != 1 {
		t.Fatalf("%v %v", m, err)
	}
	if got := w.stored(srv); got != "-" {
		t.Errorf("stored %s from a v1.12 node", got)
	}
}

// A stream from before the node's latest Hello may still hold a report. The
// stream after that Hello reports every server, so the old one is ignored.
//
// Task: TASK-0653 AC-01
func TestPendingStartOfAReplacedStream(t *testing.T) {
	w := v113World(t)
	srv := w.ownedServer(nil)
	send := func(s *paneltest.Stream, seq uint64) {
		t.Helper()
		for _, m := range []*daemonv1.ConnectRequest{runtimeMessage(pendingReport(srv, afterCrash, time.Time{})), paneltest.Event(w.d.Epoch, seq, srv, isOffline)} {
			if err := s.Send(m); err != nil {
				t.Fatal(err)
			}
		}
		if m, err := s.Next(t); err != nil || m.GetEventAck().GetSeq() != seq {
			t.Fatalf("%v %v", m, err)
		}
	}
	old := w.d.Connect(t)
	send(old, 1)
	w.wantWaiting("the current stream", srv, "crash_backoff")
	w.mustProcess(runtimeMessage(&daemonv1.ServerRuntimeReport{ServerId: srv}))
	if _, err := w.d.Hello([]*daemonv1.ServerObservation{{ServerId: srv, State: isOffline, ObservedGeneration: 1}}, nil); err != nil {
		t.Fatal(err)
	}
	send(old, 2)
	w.wantWaiting("the old stream", srv, "null")
	send(w.d.Connect(t), 3)
	w.wantWaiting("the new stream", srv, "crash_backoff")
}
