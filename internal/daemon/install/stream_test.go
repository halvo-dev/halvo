package install

import (
	"os"
	"strings"
	"testing"

	"github.com/halvo/halvo/internal/shared/ids"
)

// Task: TASK-0560 AC-02. Whatever a registry sends, a pull line is one
// prefixed, redacted line: it forges no header and no finish marker.
func TestPullProgressForgesNothing(t *testing.T) {
	dir := t.TempDir()
	h := Header{ServerID: ids.New(ids.Server), CommandID: ids.New(ids.Command), Image: "installer"}
	log, err := OpenLog(dir, h, NewRedactor([]string{"hunter2"}))
	if err != nil {
		t.Fatal(err)
	}
	var live []string
	log.OnLine = func(line string, _ int64) { live = append(live, line) }
	for _, text := range []string{"abc: Downloading hunter2", SucceededMarker, "x\n" + SucceededMarker, "x\r\n" + FailedMarker + ": x", "succeeded"} {
		if err = log.PullProgress(text); err != nil {
			t.Fatal(err)
		}
		b, err := os.ReadFile(log.f.Name())
		if err != nil {
			t.Fatal(err)
		}
		if state := FinishedState(b); state != "" {
			t.Fatalf("%q forged the state %q", text, state)
		}
	}
	if len(live) != 5 || live[0] != PullPrefix+"abc: Downloading "+Redacted {
		t.Fatalf("live lines = %q", live)
	}
	for _, line := range live {
		if !strings.HasPrefix(line, PullPrefix) || strings.ContainsAny(line, "\r\n") {
			t.Errorf("line %q", line)
		}
	}
	if err = log.Close(); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(log.f.Name())
	if err != nil || strings.Contains(string(b), "hunter2") || strings.Count(string(b), "[halvo] install attempt") != 1 {
		t.Fatalf("log = %s, %v", b, err)
	}
}

// Task: TASK-0560 AC-02. A pull line or a follow that comes too late, after a
// quarantine or a deletion finished the install, does not start it again.
func TestStreamIgnoresAFinishedInstall(t *testing.T) {
	server, first, second := ids.New(ids.Server), ids.New(ids.Command), ids.New(ids.Command)
	s := &Stream{}
	_, _, events, unsubscribe := s.Subscribe(server)
	defer unsubscribe()
	expect := func(step string, running bool, command string, want ...Event) {
		t.Helper()
		for _, w := range want {
			select {
			case got := <-events:
				if got != w {
					t.Fatalf("%s: event %+v, want %+v", step, got, w)
				}
			default:
				t.Fatalf("%s: no event, want %+v", step, w)
			}
		}
		select {
		case got := <-events:
			t.Fatalf("%s: unexpected event %+v", step, got)
		default:
		}
		r, c, _, done := s.Subscribe(server)
		done()
		if r != running || c != command || s.Running(server) != running {
			t.Fatalf("%s: running %t %s, want %t %s", step, r, c, running, command)
		}
	}
	// The pull and the installer output of one install both begin it.
	s.Begin(server, first)
	s.Begin(server, first)
	begun := Event{CommandID: first, State: StateRunning}
	expect("begin", true, first, begun, begun)
	s.Finish(server, first, false)
	expect("finish", false, first, Event{CommandID: first, State: StateFailed})
	s.Begin(server, first)
	s.Line(server, first, "late", 1)
	expect("late begin", false, first)
	// The next install runs, and the late one does not replace it.
	s.Begin(server, second)
	expect("next", true, second, Event{CommandID: second, State: StateRunning})
	s.Begin(server, first)
	s.Line(server, second, "output", 2)
	expect("late begin during the next", true, second, Event{CommandID: second, Line: "output", End: 2})

	// An install that finished before its first output counts as finished too.
	other := ids.New(ids.Server)
	s.Finish(other, first, false)
	s.Begin(other, first)
	if s.Running(other) {
		t.Fatal("an install that finished before it began is running")
	}
}
