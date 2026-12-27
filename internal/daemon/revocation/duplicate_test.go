package revocation

import (
	"context"
	"sync"
	"testing"
	"time"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/store"
	"github.com/halvo/halvo/internal/shared/ids"
)

// The panel may deliver a revocation twice at once: right after the commit and
// through its job. Both copies can arrive in one batch or be applied at the
// same time. The old session ends once, a session with the new version stays,
// and every copy gets the same successful answer.
//
// Task: TASK-0659 AC-03
func TestRevocationDeliveredTwiceEndsSessionsOnce(t *testing.T) {
	const copies = 8
	for name, deliver := range map[string]func(t *testing.T, a *Authority, s *store.Store, cmd *daemonv1.Command) []*daemonv1.ConnectRequest{
		"in one batch": func(t *testing.T, a *Authority, _ *store.Store, cmd *daemonv1.Command) (out []*daemonv1.ConnectRequest) {
			batch := make([]*store.Command, copies)
			for i := range batch {
				var err error
				if batch[i], err = Record(cmd); err != nil {
					t.Fatal(err)
				}
			}
			records, err := a.ApplyCommands(context.Background(), batch)
			if err != nil {
				t.Fatal(err)
			}
			for _, r := range records {
				out = append(out, Result(r))
			}
			return out
		},
		"at the same time": func(t *testing.T, a *Authority, s *store.Store, cmd *daemonv1.Command) []*daemonv1.ConnectRequest {
			sub := &Submitter{Authority: a, Journal: s}
			out := make([]*daemonv1.ConnectRequest, copies)
			start := make(chan struct{})
			var all sync.WaitGroup
			for i := range out {
				all.Go(func() {
					<-start
					var err error
					if out[i], err = sub.Submit(context.Background(), cmd); err != nil {
						t.Error(err)
					}
				})
			}
			close(start)
			all.Wait()
			return out
		},
	} {
		t.Run(name, func(t *testing.T) {
			s := openStore(t, t.TempDir())
			a := newAuthority(t, s)
			a.HelloApplied()
			user := ids.New(ids.User)
			before, after := &closeRecorder{}, &closeRecorder{}
			defer a.Register(Session{UserID: user, AuthVersion: 1, GrantGeneration: 1, Close: before.close})()
			defer a.Register(Session{UserID: user, AuthVersion: 2, GrantGeneration: 1, Close: after.close})()
			answers := deliver(t, a, s, revokeCommand(1, user, time.Now().Add(time.Minute)))
			if before.count() != 1 || after.count() != 0 {
				t.Errorf("the old session was ended %d times, the new one %d times", before.count(), after.count())
			}
			if len(answers) != copies {
				t.Fatalf("%d answers", len(answers))
			}
			for _, x := range answers {
				got, first := x.GetCommandResult(), answers[0].GetCommandResult()
				if got.GetOutcome() != daemonv1.CommandOutcome_COMMAND_OUTCOME_SUCCEEDED || got.GetCommandId() != first.GetCommandId() ||
					!got.GetCompletedAt().AsTime().Equal(first.GetCompletedAt().AsTime()) {
					t.Errorf("answered %v, first %v", got, first)
				}
			}
			if version, _ := a.Watermark(user, ""); version != 2 || a.Cursor() != 1 {
				t.Errorf("version %d, cursor %d", version, a.Cursor())
			}
		})
	}
}
