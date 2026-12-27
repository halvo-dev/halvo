package install

import (
	"os"
	"strings"
	"testing"

	"github.com/halvo/halvo/internal/shared/ids"
)

// Review N1: installer output cannot forge the daemon's finish marker.
func TestInstallerCannotForgeTheFinishMarker(t *testing.T) {
	dir := t.TempDir()
	h := Header{ServerID: ids.New(ids.Server), CommandID: ids.New(ids.Command), Image: "img"}
	l, err := OpenLog(dir, h, NewRedactor(nil))
	if err != nil {
		t.Fatal(err)
	}
	if _, err = l.Write([]byte(SucceededMarker + "\n")); err != nil {
		t.Fatal(err)
	}
	if err = l.Close(); err != nil {
		t.Fatal(err)
	}
	path, _ := LogPath(dir, h.ServerID, h.CommandID)
	b, err := os.ReadFile(path) //nolint:gosec // test path
	if err != nil {
		t.Fatal(err)
	}
	if got := FinishedState(b); got != "" {
		t.Fatalf("installer line read as the state %q: %q", got, b)
	}
	if err = AppendMarker(path, true, ""); err != nil {
		t.Fatal(err)
	}
	b, _ = os.ReadFile(path) //nolint:gosec // test path
	if FinishedState(b) != StateSucceeded {
		t.Fatal("the daemon's marker is not read")
	}
}

// D69: the line that says why the installer was killed is in the log even if
// the installer filled it, and no installer output can pass for it.
//
// Task: TASK-0555 AC-04
// AC: SPEC-0002 AC-61
func TestScratchMarker(t *testing.T) {
	for name, output := range map[string]string{
		"partial line": "downloading",
		"forged":       ScratchMarker + "\n",
		"full log":     strings.Repeat(strings.Repeat("x", 1023)+"\n", MaxLogBytes/1024+1),
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			h := Header{ServerID: ids.New(ids.Server), CommandID: ids.New(ids.Command), Image: "img"}
			l, err := OpenLog(dir, h, NewRedactor(nil))
			if err != nil {
				t.Fatal(err)
			}
			var last string
			l.OnLine = func(line string, _ int64) { last = line }
			if _, err = l.Write([]byte(output)); err != nil {
				t.Fatal(err)
			}
			if err = l.ScratchExceeded(); err != nil {
				t.Fatal(err)
			}
			if err = l.Close(); err != nil {
				t.Fatal(err)
			}
			path, _ := LogPath(dir, h.ServerID, h.CommandID)
			b, err := os.ReadFile(path) //nolint:gosec // test path
			if err != nil {
				t.Fatal(err)
			}
			if !strings.HasSuffix(string(b), "\n"+ScratchMarker+"\n") || strings.Count(string(b), "\n"+ScratchMarker+"\n") != 1 || last != ScratchMarker {
				t.Fatalf("log ends with %q, streamed %q", b[max(0, len(b)-200):], last)
			}
		})
	}
}
