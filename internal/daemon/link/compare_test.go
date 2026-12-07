package link

import (
	"context"
	"testing"
	"time"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/runtime"
	"github.com/halvo/halvo/internal/shared/ids"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// Task: TASK-0453 AC-04
func TestUnknownCommandStillReturnsLegacyValidationFailure(t *testing.T) {
	c := &daemonv1.Command{CommandId: ids.New(ids.Command), ExpiresAt: timestamppb.New(time.Now().Add(time.Minute))}
	raw, err := proto.Marshal(c)
	if err != nil {
		t.Fatal(err)
	}
	// An unknown length-delimited future oneof field (1000), as seen by an
	// older binary after protobuf decoding: no known action, retained bytes.
	raw = append(raw, 0xc2, 0x3e, 0x00)
	if err = proto.Unmarshal(raw, c); err != nil {
		t.Fatal(err)
	}
	var got *daemonv1.ConnectRequest
	d := &dispatcher{ctx: context.Background(), send: func(r *daemonv1.ConnectRequest) { got = r }}
	d.submit(c)
	r := got.GetCommandResult()
	if r.GetCommandId() != c.CommandId || r.GetOutcome() != daemonv1.CommandOutcome_COMMAND_OUTCOME_FAILED || r.GetErrorCode() != "validation_failed" || r.GetCompletedAt() == nil || r.GetCompareBackup() != nil {
		t.Fatal(r)
	}
}

// Task: TASK-0453 AC-04
func TestEverySupportedComparisonRefusalCarriesCapability(t *testing.T) {
	c := &daemonv1.Command{CommandId: ids.New(ids.Command), ExpiresAt: timestamppb.New(time.Now().Add(time.Minute)), Action: &daemonv1.Command_CompareBackup{CompareBackup: &daemonv1.CompareBackup{}}}
	var got *daemonv1.ConnectRequest
	d := &dispatcher{ctx: context.Background(), send: func(r *daemonv1.ConnectRequest) { got = r }}
	d.submit(c)
	if r := got.GetCommandResult(); r.GetErrorCode() != "validation_failed" || r.GetCompareBackup() == nil || r.GetCompareBackup().GetComplete() {
		t.Fatal(r)
	}
	for _, code := range []string{"validation_failed", "backup_wrong_node", "server_suspended", "rate_limited", "backup_repository_busy", "backup_failed"} {
		r := commandFailure(c, runtime.Failure(code)).GetCommandResult()
		if r.GetOutcome() != daemonv1.CommandOutcome_COMMAND_OUTCOME_FAILED || r.GetErrorCode() != code || r.GetCompareBackup() == nil {
			t.Fatal(r)
		}
	}
}
