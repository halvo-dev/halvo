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
