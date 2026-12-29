package link

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/revocation"
	"github.com/halvo/halvo/internal/daemon/store"
	"github.com/halvo/halvo/internal/shared/ids"
)

// The panel was restored from a dump, after which the node was enrolled more than
// once: the number of the next enrollment is lower than the one before, or the
// same. The node starts with it as after every enrollment. Its first event has
// number 1, the panel gives it the whole revocation log, and nobody gets in
// before that, also no console; then the versions of the panel decide.
//
// Task: TASK-0715 AC-01, S-03
func TestOneEnrollmentIsEnoughAfterThePanelWentBack(t *testing.T) {
	for name, epoch := range map[string]uint64{"a lower number": 4, "the same number": 9, "a higher number": 10} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			user, srv := ids.New(ids.User), ids.New(ids.Server)
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				event := func(h *linkHarness) *daemonv1.ServerStateChanged {
					e := &daemonv1.ServerStateChanged{ServerId: srv, State: daemonv1.ServerState_SERVER_STATE_RUNNING}
					if err := errors.Join(h.store.Commit(ctx, nil, nil, e), h.store.CommitOperation(ctx, nil, &daemonv1.OperationEvent{})); err != nil {
						t.Fatal(err)
					}
					return e
				}
				before := enrolledLinkHarness(t, dir, 9)
				old := withAuthority(t, before)
				for range 4 {
					event(before)
				}
				if err := errors.Join(before.store.Ack(ctx, 9, 3), before.store.AckOperation(ctx, 9, 3),
					old.Apply(ctx, []store.RevocationEntry{{Seq: 5, UserID: user, AuthVersion: 5}, {Seq: 6, ServerID: srv, GrantGeneration: 4}}, 6, nil)); err != nil {
					t.Fatal(err)
				}
				old.Close()
				before.close()

				h := enrolledLinkHarness(t, dir, epoch)
				defer h.close()
				a := withAuthority(t, h)
				revoked := revocation.Session{UserID: user, ServerID: srv, AuthVersion: 2, GrantGeneration: 9, IgnoreStale: true}
				good := revocation.Session{UserID: user, ServerID: srv, AuthVersion: 3, GrantGeneration: 1}
				h.hello = func(req *daemonv1.HelloRequest) (*daemonv1.HelloResponse, error) {
					if req.GetEnrollmentEpoch() != epoch || req.GetLastEventSeq() != 0 || req.GetRevocationCursor() != 0 {
						t.Errorf("Hello says number %d, event %d, revocation %d", req.GetEnrollmentEpoch(), req.GetLastEventSeq(), req.GetRevocationCursor())
					}
					for _, s := range []revocation.Session{revoked, good} {
						for _, s.IgnoreStale = range []bool{false, true} {
							if a.Check(s) == nil {
								t.Errorf("%+v is accepted before the versions of the panel are there", s)
							}
						}
					}
					return &daemonv1.HelloResponse{EnrollmentEpoch: epoch, PanelOrigin: h.state.PanelOrigin, HeartbeatIntervalSeconds: 15,
						SigningKeys:    []*daemonv1.SigningKey{{Kid: "current", PublicKey: h.state.SigningKeys["current"]}},
						RevocationHead: 3, Revocations: []*daemonv1.RevocationEntry{userRevocation(3, user, 3)}}, nil
				}
				done := make(chan error, 1)
				go func() { done <- h.client.session(ctx) }()
				var p *peer
				select {
				case p = <-h.peers:
				case err := <-done:
					t.Fatal("the first session:", err)
				}
				synctest.Wait()
				if r, g := a.Check(revoked), a.Check(good); !errors.Is(r, revocation.ErrRevoked) || g != nil || a.Cursor() != 3 {
					t.Errorf("with the versions of the panel: revoked %v, good %v, cursor %d", r, g, a.Cursor())
				}
				if e := event(h); e.GetSeq() != 1 || e.GetEpoch() != epoch {
					t.Errorf("the first event is %v", e)
				}
				synctest.Sleep(time.Second)
				var state, operation uint64
				for len(p.outgoing) > 0 {
					m := <-p.outgoing
					state, operation = max(state, m.GetStateChanged().GetSeq()), max(operation, m.GetOperationEvent().GetSeq())
				}
				if state != 1 || operation != 1 {
					t.Errorf("the panel got event %d and operation %d, want the first ones", state, operation)
				}
				p.incoming <- &daemonv1.ConnectResponse{Msg: &daemonv1.ConnectResponse_EventAck{EventAck: &daemonv1.EventAck{Epoch: epoch, Seq: 1}}}
				synctest.Sleep(time.Second)
				if seq, ack, err := h.store.Cursor(ctx); err != nil || seq != 1 || ack != 1 {
					t.Errorf("cursor (%d, %d), %v", seq, ack, err)
				}
				cancel()
				if err := <-done; err != nil && !errors.Is(err, context.Canceled) {
					t.Error(err)
				}
			})
		})
	}
}
