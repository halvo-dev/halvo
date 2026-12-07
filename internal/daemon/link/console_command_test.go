package link

import (
	"context"
	"testing"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/runtime"
)

func TestConsoleAdmissionFailureAlwaysHasWireOutcome(t *testing.T) {
	c := &daemonv1.Command{CommandId: "cmd", Action: &daemonv1.Command_SendConsoleCommand{SendConsoleCommand: &daemonv1.SendConsoleCommand{}}}
	for _, code := range []string{"validation_failed", "not_found", "server_not_running", "server_busy", "rate_limited"} {
		r := commandFailure(c, runtime.Failure(code)).GetCommandResult()
		want := code
		if code == "server_busy" || code == "rate_limited" {
			want = "validation_failed"
		}
		if r.GetErrorCode() != want || r.GetConsole().GetState() != daemonv1.ConsoleWriteState_CONSOLE_WRITE_STATE_NOT_WRITTEN || r.GetOutcome() != daemonv1.CommandOutcome_COMMAND_OUTCOME_FAILED {
			t.Fatal(r)
		}
	}
}

func TestConsoleLostAcceptanceDoesNotClaimNotWritten(t *testing.T) {
	c := &daemonv1.Command{Action: &daemonv1.Command_SendConsoleCommand{SendConsoleCommand: &daemonv1.SendConsoleCommand{}}}
	r := commandFailure(c, context.DeadlineExceeded).GetCommandResult()
	if r.GetErrorCode() != "console_write_uncertain" || r.GetConsole().GetState() != daemonv1.ConsoleWriteState_CONSOLE_WRITE_STATE_UNCERTAIN {
		t.Fatal(r)
	}
}

func TestConsoleUnsetPayloadStillHasRefusalOutcome(t *testing.T) {
	c := &daemonv1.Command{Action: &daemonv1.Command_SendConsoleCommand{}}
	r := commandFailure(c, runtime.Failure("validation_failed")).GetCommandResult()
	if r.GetConsole().GetState() != daemonv1.ConsoleWriteState_CONSOLE_WRITE_STATE_NOT_WRITTEN {
		t.Fatal(r)
	}
}
