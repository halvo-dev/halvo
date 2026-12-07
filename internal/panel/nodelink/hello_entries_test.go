package nodelink_test

import (
	"strings"
	"testing"
	"time"

	"google.golang.org/protobuf/types/known/timestamppb"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/shared/ids"
)

// TASK-0110 E2E: one Hello command entry the panel cannot validate refused
// the whole Hello with InvalidArgument and kept the node offline. Each entry
// is now checked on its own: valid ones are applied, invalid ones (refused
// before or while they are applied) are discarded alone with a log line that
// names the command and its action.
func TestHelloDiscardsInvalidCommandEntriesAlone(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	admin := p.Login(p.CreateUser("admin", true))
	d := p.EnrollNode("mixed-entries")
	d.MustHello(t)
	_, valid := p.CreateServer(admin, d.NodeID, "")
	_, wrongOutcome := p.CreateServer(admin, d.NodeID, "")
	deadline := timestamppb.New(p.Clock.Now().Add(time.Hour))
	status := func(id string) string {
		t.Helper()
		var s string
		if err := p.Pool.QueryRow(t.Context(), `SELECT status FROM servers.commands WHERE id=$1`, id).Scan(&s); err != nil {
			t.Fatal(err)
		}
		return s
	}
	before := status(wrongOutcome)
	// Valid by itself, refused while applied: a console outcome on a create.
	console := paneltest.ResultMsg(wrongOutcome, "")
	console.Console = &daemonv1.ConsoleCommandOutcome{State: daemonv1.ConsoleWriteState_CONSOLE_WRITE_STATE_WRITTEN, BytesWritten: 1}
	unknown := ids.New(ids.Command)
	fenced := ids.New(ids.Command)
	entries := []*daemonv1.CommandStatus{
		{CommandId: unknown}, // finished without a result
		{CommandId: wrongOutcome, Result: console, ExecutionDeadline: deadline},
		{CommandId: valid, Open: true, ExecutionDeadline: deadline},
		// D63: a fenced attempt with its receipt is valid.
		{CommandId: fenced, Fenced: true, AttemptId: fenced, Result: paneltest.ResultMsg(fenced, "backup_failed")},
	}
	for i := range 2 {
		if _, err := d.Hello(nil, entries); err != nil {
			t.Fatalf("Hello %d with mixed entries: %v\n%s", i, err, p.Logs.String())
		}
	}
	if got := status(valid); got != "accepted" {
		t.Fatalf("valid entry: status %s, want accepted", got)
	}
	if got := status(wrongOutcome); got != before {
		t.Fatalf("discarded entry changed its command: %s, was %s", got, before)
	}
	logs := p.Logs.String()
	for _, want := range []string{`"command_id":"` + unknown + `","action":"unknown"`, `"command_id":"` + wrongOutcome + `","action":"create"`} {
		if !strings.Contains(logs, want) {
			t.Fatalf("no discard line with %q:\n%s", want, logs)
		}
	}
	if strings.Contains(logs, `"command_id":"`+valid+`"`) || strings.Contains(logs, `"command_id":"`+fenced+`"`) {
		t.Fatalf("a valid entry was discarded:\n%s", logs)
	}
	if n := strings.Count(logs, "invalid Hello command entry discarded"); n != 4 {
		t.Fatalf("%d discard lines, want 2 per Hello:\n%s", n, logs)
	}
}
