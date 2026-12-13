package nodelink_test

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"google.golang.org/protobuf/types/known/timestamppb"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/shared/ids"
)

type helloDropWarning struct {
	Message    string   `json:"msg"`
	Level      string   `json:"level"`
	Node       string   `json:"node_id"`
	Count      int      `json:"count"`
	Sample     []string `json:"sample_ids"`
	Suppressed int      `json:"suppressed"`
	Malformed  int      `json:"malformed_ids"`
	Invalid    int      `json:"invalid_entries"`
}

func helloDropWarnings(t *testing.T, p *paneltest.Panel, want int) []helloDropWarning {
	t.Helper()
	var found []helloDropWarning
	for line := range strings.SplitSeq(strings.TrimSpace(p.Logs.String()), "\n") {
		var record helloDropWarning
		if err := json.Unmarshal([]byte(line), &record); err != nil {
			t.Fatalf("decode log line: %v", err)
		}
		switch {
		case record.Message == "invalid Hello command entry discarded (summary)":
			found = append(found, record)
		case record.Message == "invalid Hello command entry discarded",
			strings.HasSuffix(record.Message, "with a malformed command ID dropped"),
			strings.HasSuffix(record.Message, "for an unknown command or a command of another node dropped"):
			t.Fatalf("Hello logged an individual discarded command: %s", line)
		}
	}
	if len(found) != want {
		t.Fatalf("got %d summary warnings, want %d: %+v", len(found), want, found)
	}
	return found
}

// Task: TASK-0493 AC-01, AC-02, AC-03
func TestHelloThrottlesUnknownCommandWarnings(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	a := p.EnrollNode("unknown-commands-a")
	b := p.EnrollNode("unknown-commands-b")

	var sample []string
	var entries []*daemonv1.CommandStatus
	for i := range 7 {
		id := ids.New(ids.Command)
		if i < 5 {
			sample = append(sample, id)
		}
		entry := &daemonv1.CommandStatus{CommandId: id, Open: i%2 == 0}
		if !entry.GetOpen() {
			entry.Result = paneltest.ResultMsg(id, "")
		}
		entries = append(entries, entry)
	}
	hello := func(node *paneltest.Daemon, commands []*daemonv1.CommandStatus) {
		t.Helper()
		if _, err := node.Hello(nil, commands); err != nil {
			t.Fatalf("Hello from %s: %v", node.NodeID, err)
		}
	}
	check := func(got helloDropWarning, nodeID string, count int, ids []string, suppressed int) {
		t.Helper()
		if got.Level != "WARN" || got.Node != nodeID || got.Count != count || !slices.Equal(got.Sample, ids) || got.Suppressed != suppressed || got.Malformed != 0 || got.Invalid != 0 {
			t.Fatalf("got %+v, want WARN for %s with count %d, sample %v and %d suppressed", got, nodeID, count, ids, suppressed)
		}
	}

	hello(a, nil)
	helloDropWarnings(t, p, 0)
	hello(a, entries)
	check(helloDropWarnings(t, p, 1)[0], a.NodeID, len(entries), sample, 0)
	hello(a, entries)
	p.Clock.Advance(59 * time.Second)
	hello(a, entries)
	helloDropWarnings(t, p, 1)

	hello(b, entries[:1])
	check(helloDropWarnings(t, p, 2)[1], b.NodeID, 1, sample[:1], 0)
	p.Clock.Advance(time.Second)
	hello(a, entries[:2])
	check(helloDropWarnings(t, p, 3)[2], a.NodeID, 2, sample[:2], 2)
}

// Task: TASK-0493 AC-01, AC-02
func TestHelloThrottlesMalformedCommandIDs(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	d := p.EnrollNode("malformed-ids")
	entries := []*daemonv1.CommandStatus{
		{CommandId: "malformed-open", Open: true},
		{CommandId: "malformed-finished", Result: paneltest.ResultMsg("malformed-finished", "")},
	}
	for i, want := range []int{1, 1, 2} {
		if i == 2 {
			p.Clock.Advance(time.Minute)
		}
		if _, err := d.Hello(nil, entries); err != nil {
			t.Fatal(err)
		}
		got := helloDropWarnings(t, p, want)[want-1]
		if got.Count != 2 || got.Malformed != 2 || got.Invalid != 0 || len(got.Sample) != 0 || got.Suppressed != want-1 {
			t.Fatalf("Hello %d: unexpected malformed-ID summary: %+v", i, got)
		}
	}
	if strings.Contains(p.Logs.String(), "malformed-open") || strings.Contains(p.Logs.String(), "malformed-finished") {
		t.Fatal("raw malformed command ID reached the log")
	}
}

// Task: TASK-0493 AC-01, AC-02
func TestHelloThrottlesInvalidUnknownCommandEntries(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	d := p.EnrollNode("invalid-entries")
	firstInvalid, secondInvalid, unknown := ids.New(ids.Command), ids.New(ids.Command), ids.New(ids.Command)
	entries := []*daemonv1.CommandStatus{
		{CommandId: firstInvalid}, // Finished without a result.
		{CommandId: secondInvalid},
		{CommandId: unknown, Open: true},
	}
	for i, want := range []int{1, 1, 2} {
		if i == 2 {
			p.Clock.Advance(time.Minute)
		}
		if _, err := d.Hello(nil, entries); err != nil {
			t.Fatal(err)
		}
		got := helloDropWarnings(t, p, want)[want-1]
		if got.Count != 3 || got.Invalid != 2 || got.Malformed != 0 || got.Suppressed != want-1 || !slices.Equal(got.Sample, []string{firstInvalid, secondInvalid, unknown}) {
			t.Fatalf("Hello %d: unexpected mixed summary: %+v", i, got)
		}
	}
}

// TASK-0110 E2E: one Hello command entry the panel cannot validate refused
// the whole Hello with InvalidArgument and kept the node offline. Each entry
// is now checked on its own: valid ones are applied, invalid ones (refused
// before or while they are applied) are discarded alone and counted in the
// Hello warning.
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
	// An earlier unknown entry has already used this node's summary slot.
	if _, err := d.Hello(nil, entries[:1]); err != nil {
		t.Fatal(err)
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
	got := helloDropWarnings(t, p, 1)[0]
	if got.Count != 1 || got.Invalid != 1 || !slices.Equal(got.Sample, []string{unknown}) {
		t.Fatalf("unexpected invalid-entry summary: %+v", got)
	}
	logs := p.Logs.String()
	if n := strings.Count(logs, "invalid Hello command entry discarded (refused owned commands)"); n != 1 ||
		!strings.Contains(logs, `"sample_commands":[{"command_id":"`+wrongOutcome+`","action":"create"}]`) {
		t.Fatalf("want one separate refusal warning with the owned command and action:\n%s", logs)
	}
}
