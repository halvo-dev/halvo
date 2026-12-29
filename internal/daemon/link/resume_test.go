package link

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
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
		connect := func() *peer {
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
		p := connect()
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
		<-done
		p = connect()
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
		<-done
	})
}
