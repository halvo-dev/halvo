package nodelink_test

import (
	"math"
	"testing"

	"google.golang.org/protobuf/types/known/timestamppb"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/shared/ids"
)

// A command entry with a malformed ID is discarded alone, like the stream drops
// a message with one: a NUL byte that reaches PostgreSQL fails the query and
// with it the whole Hello, and the node stays offline.
// Task: TASK-0646 AC-01
func TestHelloDiscardsMalformedIDsAlone(t *testing.T) {
	t.Parallel()
	const nul = "cmd_\x00"
	invalid := &timestamppb.Timestamp{Seconds: math.MaxInt64}
	badResult := paneltest.ResultMsg(nul, "")
	badResult.Outcome = daemonv1.CommandOutcome_COMMAND_OUTCOME_UNSPECIFIED
	for _, tc := range []struct {
		name string
		// entry gets the attempt of an open backup operation.
		entry func(attempt string) *daemonv1.CommandStatus
	}{
		{"open", func(string) *daemonv1.CommandStatus { return &daemonv1.CommandStatus{CommandId: nul, Open: true} }},
		{"open with an invalid deadline", func(string) *daemonv1.CommandStatus {
			return &daemonv1.CommandStatus{CommandId: nul, Open: true, ExecutionDeadline: invalid}
		}},
		{"finished", func(string) *daemonv1.CommandStatus {
			return &daemonv1.CommandStatus{CommandId: nul, Result: paneltest.ResultMsg(nul, "")}
		}},
		{"finished with an invalid result", func(string) *daemonv1.CommandStatus {
			return &daemonv1.CommandStatus{CommandId: nul, Result: badResult}
		}},
		{"fenced", func(attempt string) *daemonv1.CommandStatus {
			return &daemonv1.CommandStatus{CommandId: nul, AttemptId: attempt, Fenced: true}
		}},
		{"fenced with a receipt", func(attempt string) *daemonv1.CommandStatus {
			return &daemonv1.CommandStatus{CommandId: nul, AttemptId: attempt, Fenced: true, Result: paneltest.ResultMsg(nul, "backup_failed")}
		}},
		{"fenced with a malformed attempt", func(string) *daemonv1.CommandStatus {
			return &daemonv1.CommandStatus{CommandId: ids.New(ids.Command), AttemptId: "bat_\x00", Fenced: true}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w := newOrderWorld(t)
			finished, _ := w.operation(t, w.srvs[0], w.d.NodeID, "uncertain")
			open, attempt := w.operation(t, w.srvs[1], w.d.NodeID, "uncertain")
			entry := tc.entry(attempt)
			if _, err := w.d.Hello(nil, []*daemonv1.CommandStatus{
				{CommandId: w.creates[1], Open: true},
				entry,
				{CommandId: w.creates[0], Open: true},
				{CommandId: finished, Result: paneltest.ResultMsg(finished, "backup_failed")},
			}); err != nil {
				t.Fatalf("Hello: %v\n%s", err, w.p.Logs.String())
			}
			for _, id := range w.creates {
				if st, _ := w.p.Command(id); st != "accepted" {
					t.Errorf("command %s: %s, want accepted", id, st)
				}
			}
			for id, want := range map[string]string{finished: "failed", open: "uncertain"} {
				if n := w.count(t, `SELECT count(*) FROM backups.operation_commands WHERE id = $1 AND state = $2`, id, want); n != 1 {
					t.Errorf("backup operation %s is not %s", id, want)
				}
			}
			malformed := 1
			if ids.Valid(ids.Command, entry.GetCommandId()) {
				malformed = 0
			}
			if got := helloDropWarnings(t, w.p, 1)[0]; got.Count != 1 || got.Malformed != malformed || got.Invalid != 1-malformed {
				t.Errorf("unexpected summary: %+v", got)
			}
		})
	}
}
