package link

import (
	"context"
	"errors"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"connectrpc.com/connect/v2"
	"google.golang.org/protobuf/proto"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/gen/proto/halvo/daemon/v1/daemonv1connect"
	"github.com/halvo/halvo/internal/daemon/revocation"
	"github.com/halvo/halvo/internal/daemon/store"
	"github.com/halvo/halvo/internal/shared/ids"
)

// The panel was restored from an older dump: its answer to Hello names event 1,
// the daemon has 3 confirmed and 4 left. A panel takes only the next number, so
// the one that is left arrives as 2. The operations have no number in Hello: the
// panel answers the event with the last one it has, and gets it again as the
// next one. An ordinary reconnect repeats what was not confirmed (TASK-0713).
func TestEventsGoOnAfterThePanelWentBack(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newLinkHarness(t)
		defer h.close()
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		last := ids.New(ids.Server)
		for _, id := range []string{"a", "b", "c", last} {
			if err := h.store.Commit(ctx, nil, nil, &daemonv1.ServerStateChanged{ServerId: id, State: daemonv1.ServerState_SERVER_STATE_RUNNING}); err != nil {
				t.Fatal(err)
			}
			if err := h.store.CommitOperation(ctx, nil, &daemonv1.OperationEvent{Event: &daemonv1.OperationEvent_Lease{Lease: &daemonv1.LeaseEvent{AttemptId: id}}}); err != nil {
				t.Fatal(err)
			}
		}
		if err := errors.Join(h.store.Ack(ctx, 1, 3), h.store.AckOperation(ctx, 1, 3)); err != nil {
			t.Fatal(err)
		}
		panel := uint64(1) // the last event of the restored panel
		answer := h.hello
		h.hello = func(request *daemonv1.HelloRequest) (*daemonv1.HelloResponse, error) {
			response, err := answer(request)
			if err == nil {
				response.AckedEventSeq = panel
			}
			return response, err
		}
		done := make(chan error, 1)
		dial := func() *peer {
			go func() { done <- h.client.session(ctx) }()
			return <-h.peers
		}
		next := func(p *peer) (state *daemonv1.ServerStateChanged, operation *daemonv1.OperationEvent) {
			t.Helper()
			for {
				synctest.Wait()
				select {
				case m := <-p.outgoing:
					if m.GetStateChanged() != nil || m.GetOperationEvent() != nil {
						return m.GetStateChanged(), m.GetOperationEvent()
					}
				default:
					return nil, nil
				}
			}
		}
		answerOperation := func(p *peer, seq uint64) {
			p.incoming <- &daemonv1.ConnectResponse{Msg: &daemonv1.ConnectResponse_OperationEventAck{OperationEventAck: &daemonv1.OperationEventAck{Epoch: 1, Seq: seq}}}
		}
		p := dial()
		if state, _ := next(p); state.GetSeq() != 2 || state.GetServerId() != last {
			t.Fatalf("the event that is left: %v, want number 2", state)
		}
		if _, operation := next(p); operation.GetSeq() != 4 {
			t.Fatalf("the operation: %v, want number 4", operation)
		}
		answerOperation(p, 1)
		if _, operation := next(p); operation.GetSeq() != 2 || operation.GetLease().GetAttemptId() != last {
			t.Fatalf("the operation again: %v, want number 2", operation)
		}
		answerOperation(p, 1) // the late answer to another one: nothing new
		if state, operation := next(p); state != nil || operation != nil {
			t.Fatalf("sent once more: %v %v", state, operation)
		}
		answerOperation(p, 2)
		synctest.Wait()

		// An ordinary reconnect: the same numbers, and nothing goes back.
		p.fail <- errors.New("connection lost")
		if err := <-done; err == nil || errors.Is(err, context.Canceled) {
			t.Fatalf("a lost connection ends the session with %v", err)
		}
		p = dial()
		if state, _ := next(p); state.GetSeq() != 2 {
			t.Fatalf("after a reconnect: %v, want number 2", state)
		}
		p.incoming <- &daemonv1.ConnectResponse{Msg: &daemonv1.ConnectResponse_EventAck{EventAck: &daemonv1.EventAck{Epoch: 1, Seq: 2}}}
		synctest.Sleep(time.Second)
		if seq, ack, err := h.store.Cursor(ctx); err != nil || seq != 2 || ack != 2 {
			t.Fatalf("cursor (%d, %d), %v", seq, ack, err)
		}
		if left, err := h.store.OperationEvents(ctx, 0, 128); err != nil || len(left) != 0 {
			t.Fatalf("operations left: %v, %v", left, err)
		}
		cancel()
		if err := <-done; err != nil && !errors.Is(err, context.Canceled) {
			t.Error(err)
		}
	})
}

// The revocation log goes back with the database, too. The node takes the
// versions of the panel, although it has seen higher ones: otherwise it refuses
// every new credential of such a user or server, and a later entry of the panel
// can have a number that the node believes to have. It also does this when the
// log has grown past the node's cursor again, and only the events tell. An
// ordinary reconnect repeats nothing (TASK-0713).
func TestRevocationsGoOnAfterThePanelWentBack(t *testing.T) {
	user, srv := ids.New(ids.User), ids.New(ids.Server)
	for name, tc := range map[string]struct {
		events, head uint64 // of the panel
		entries      []*daemonv1.RevocationEntry
		snapshot     bool // the panel asks for it
		want         bool
	}{
		"the log is shorter":           {events: 3, head: 4, snapshot: true, want: true},
		"only an entry behind a gap":   {events: 3, head: 7, entries: []*daemonv1.RevocationEntry{userRevocation(7, user, 3)}, want: true},
		"the log has grown past it":    {events: 1, head: 9, entries: []*daemonv1.RevocationEntry{userRevocation(9, user, 3)}, want: true},
		"an ordinary reconnect":        {events: 3, head: 8},
		"an ordinary reconnect, later": {events: 4, head: 9, entries: []*daemonv1.RevocationEntry{userRevocation(9, user, 6)}},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				h := newLinkHarness(t)
				defer h.close()
				a := withAuthority(t, h)
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				for range 4 {
					if err := h.store.Commit(ctx, nil, nil, &daemonv1.ServerStateChanged{ServerId: srv, State: daemonv1.ServerState_SERVER_STATE_RUNNING}); err != nil {
						t.Fatal(err)
					}
				}
				// The node has the entries up to 6, and 8 without 7.
				if err := errors.Join(h.store.Ack(ctx, 1, 3),
					a.Apply(ctx, []store.RevocationEntry{{Seq: 5, UserID: user, AuthVersion: 5}, {Seq: 6, ServerID: srv, GrantGeneration: 4}}, 6, nil),
					a.Apply(ctx, []store.RevocationEntry{{Seq: 8, UserID: user, AuthVersion: 5}}, 0, nil)); err != nil {
					t.Fatal(err)
				}
				original := h.hello
				h.hello = func(req *daemonv1.HelloRequest) (*daemonv1.HelloResponse, error) {
					res, err := original(req)
					res.AckedEventSeq, res.RevocationHead, res.Revocations, res.SnapshotRequired = tc.events, tc.head, tc.entries, tc.snapshot
					return res, err
				}
				snapshots := 0
				h.rpc = func(procedure string, _ proto.Message) (proto.Message, error) {
					if procedure != daemonv1connect.NodeLinkGetRevocationSnapshotProcedure {
						return nil, connect.NewError(connect.CodeUnimplemented, "x")
					}
					snapshots++
					for _, console := range []bool{false, true} {
						if a.Fresh() || a.Check(revocation.Session{UserID: user, ServerID: srv, AuthVersion: 9, GrantGeneration: 9, IgnoreStale: console}) == nil {
							t.Errorf("a credential is accepted before the versions of the panel are there (console %t)", console)
						}
					}
					return &daemonv1.GetRevocationSnapshotResponse{Users: []*daemonv1.UserVersion{{UserId: user, AuthVersion: 3}}, Servers: []*daemonv1.ServerVersion{{ServerId: srv, GrantGeneration: 2}}, Head: tc.head}, nil
				}
				done := make(chan error, 1)
				go func() { done <- h.client.session(ctx) }()
				<-h.peers
				synctest.Wait()
				av, gg := a.Watermark(user, srv)
				wantAV, wantGG := uint64(5), uint64(4)
				if tc.want {
					wantAV, wantGG = 3, 2
				} else if len(tc.entries) > 0 {
					wantAV = 6
				}
				if (snapshots == 1) != tc.want || av != wantAV || gg != wantGG || a.Cursor() != tc.head || !a.Fresh() {
					t.Fatalf("snapshots %d, versions %d and %d, want %d and %d, cursor %d, fresh %t", snapshots, av, gg, wantAV, wantGG, a.Cursor(), a.Fresh())
				}
				cancel()
				if err := <-done; err != nil && !errors.Is(err, context.Canceled) {
					t.Error(err)
				}
			})
		})
	}
}

// The snapshot of a restored panel fails, and halvod is started again before the
// next one. No console gets in until the versions of the panel are there. The
// second session finds no trace of the restore in its numbers any more; it takes
// the log from the beginning (TASK-0713, S-03).
func TestConsoleWaitsForTheVersionsOfARestoredPanel(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newLinkHarness(t)
		defer h.close()
		a := withAuthority(t, h)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		user, srv := ids.New(ids.User), ids.New(ids.Server)
		if err := errors.Join(h.store.Commit(ctx, nil, nil, &daemonv1.ServerStateChanged{ServerId: srv, State: daemonv1.ServerState_SERVER_STATE_RUNNING}), h.store.Ack(ctx, 1, 1),
			a.Apply(ctx, []store.RevocationEntry{{Seq: 5, UserID: user, AuthVersion: 5}}, 5, nil)); err != nil {
			t.Fatal(err)
		}
		original := h.hello
		var cursors []uint64
		h.hello = func(req *daemonv1.HelloRequest) (*daemonv1.HelloResponse, error) {
			res, err := original(req)
			cursors = append(cursors, req.GetRevocationCursor())
			res.RevocationHead = 3
			if len(cursors) > 1 {
				res.Revocations = []*daemonv1.RevocationEntry{userRevocation(3, user, 4)}
			}
			return res, err
		}
		h.rpc = func(string, proto.Message) (proto.Message, error) {
			return nil, connect.NewError(connect.CodeUnavailable, "the panel stops")
		}
		revoked := revocation.Session{UserID: user, ServerID: srv, AuthVersion: 3, GrantGeneration: 1, IgnoreStale: true}
		good := revoked
		good.AuthVersion = 4
		if err := h.client.session(ctx); connect.CodeOf(err) != connect.CodeUnavailable {
			t.Fatal("the session with the failed snapshot:", err)
		}
		if a.Check(revoked) == nil || a.Check(good) == nil {
			t.Error("a console is accepted without the versions of the panel")
		}
		again, err := revocation.New(ctx, h.store, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer again.Close()
		h.client.Revocations = again
		if again.Check(revoked) == nil || again.Check(good) == nil {
			t.Error("a console is accepted without the versions of the panel after a restart of halvod")
		}
		done := make(chan error, 1)
		go func() { done <- h.client.session(ctx) }()
		<-h.peers
		synctest.Wait()
		if r, g := again.Check(revoked), again.Check(good); !errors.Is(r, revocation.ErrRevoked) || g != nil || !slices.Equal(cursors, []uint64{5, 0}) {
			t.Errorf("with the versions: revoked %v, good %v, cursors %v", r, g, cursors)
		}
		cancel()
		if err := <-done; err != nil && !errors.Is(err, context.Canceled) {
			t.Error(err)
		}
	})
}
