package link

import (
	"context"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/runtime"
	"github.com/halvo/halvo/internal/shared/ids"
	"google.golang.org/protobuf/types/known/timestamppb"
)

type refusingBackend struct {
	testBackend
	seen []*daemonv1.Command
	err  error
}

func (b *refusingBackend) Submit(_ context.Context, c *daemonv1.Command) (*daemonv1.ConnectRequest, error) {
	b.seen = append(b.seen, c)
	return nil, b.err
}

// A list outside the contract's bounds never reaches the server's actor; a
// refusal by the actor is a failed result. Neither carries an outcome: no path
// was processed.
//
// Task: TASK-0622 AC-02 AC-06
func TestAttackDeleteServerFilesDispatch(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		backend := &refusingBackend{err: runtime.Failure("server_transferring")}
		var got []*daemonv1.CommandResult
		d := &dispatcher{ctx: t.Context(), backend: backend, send: func(r *daemonv1.ConnectRequest) { got = append(got, r.GetCommandResult()) }}
		for _, tc := range []struct {
			paths []string
			code  string
			sent  int
		}{
			{nil, "validation_failed", 0},
			{slices.Repeat([]string{"a"}, 21), "validation_failed", 0},
			{slices.Repeat([]string{"a"}, 20), "server_transferring", 1},
		} {
			got, backend.seen = nil, nil
			c := &daemonv1.Command{CommandId: ids.New(ids.Command), ExpiresAt: timestamppb.New(time.Now().Add(time.Minute)), Action: &daemonv1.Command_DeleteServerFiles{DeleteServerFiles: &daemonv1.DeleteServerFiles{ServerId: ids.New(ids.Server), Paths: tc.paths}}}
			d.submit(c)
			synctest.Wait()
			if len(got) != 1 || got[0].GetCommandId() != c.GetCommandId() || got[0].GetErrorCode() != tc.code || got[0].GetOutcome() != daemonv1.CommandOutcome_COMMAND_OUTCOME_FAILED || got[0].GetDeleteServerFiles() != nil {
				t.Fatal(len(tc.paths), got)
			}
			if len(backend.seen) != tc.sent {
				t.Fatal(len(tc.paths), "paths reached the actor")
			}
		}
		d.wg.Wait()
	})
}
