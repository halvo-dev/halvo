package console

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/halvo/halvo/gen/ws"
)

// Task: TASK-0560 AC-02. The frequency is bounded however fast the registry
// reports, and the last message is not lost.
func TestPullOutputIsBounded(t *testing.T) {
	now := time.Now()
	var lines []string
	o := NewPullOutput(func(s string) { lines = append(lines, s) }, func() time.Time { return now })
	for i := range int64(60001) { // one minute, a message per millisecond
		o.Progress("layer", "Downloading", i<<10, 100<<20)
		now = now.Add(time.Millisecond)
	}
	if want := int(time.Minute/PullInterval) + 1; len(lines) != want {
		t.Fatalf("%d lines in a minute, want %d", len(lines), want)
	}
	if lines[1] != "layer: Downloading 2.9 MiB / 100 MiB" {
		t.Fatalf("line = %q", lines[1])
	}
	o.Progress("", "Status: Downloaded newer image", 0, 0)
	o.Done(nil)
	if got := lines[len(lines)-1]; got != "Status: Downloaded newer image" {
		t.Fatalf("last line = %q", got)
	}
	lines = nil
	o.Done(errors.New("secret registry text"))
	if !slices.Equal(lines, []string{"failed"}) {
		t.Fatalf("failure = %q", lines)
	}
	var none *PullOutput
	none.Progress("a", "b", 1, 2)
	none.Done(nil)
}

// Task: TASK-0560 AC-02 (S-07). Registry text stays one short printable line.
func TestPullOutputSanitizesRegistryText(t *testing.T) {
	for _, status := range []string{
		"\x1b[2J\x1b]0;title\x07Downloading", "a\r\n[halvo] install succeeded", "a\u2028b\u0085c", "\u202egnp.exe",
		strings.Repeat("ü", 40000), "bad \xff utf8", strings.Repeat("\x1b", 500) + "end",
	} {
		var lines []string
		o := NewPullOutput(func(s string) { lines = append(lines, s) }, nil)
		o.Progress(status, status, 1<<62, 1<<62)
		for _, line := range lines {
			if len(line) > MaxPullText || !utf8.ValidString(line) || strings.ContainsFunc(line, func(r rune) bool { return !unicode.IsPrint(r) }) {
				t.Errorf("%.40q became %q", status, line)
			}
		}
	}
	silent := NewPullOutput(func(s string) { t.Errorf("empty status wrote %q", s) }, nil)
	silent.Progress("id", " \x00\n", 1, 2)
	silent.Done(nil)
}

// Task: TASK-0560. A client that never reads neither blocks the pull nor
// other clients, and registry text never triggers an egg feature.
func TestDaemonLineNeverBlocksNorDetectsFeatures(t *testing.T) {
	p := NewPipeline(nil)
	p.Features("start", []ws.ServerFeatureDetectedFeature{ws.ServerFeatureDetectedFeatureEula})
	_, _, stuck, release := p.Subscribe()
	defer release()
	_, _, _, closed := p.Subscribe()
	closed()
	const eula = "You need to agree to the EULA in order to run the server"
	for range 1000 { // far beyond the client's queue; a blocking send hangs here
		p.DaemonLine(eula)
	}
	if len(stuck) != cap(stuck) || p.BufferedLines() != 500 {
		t.Fatalf("queue %d, backlog %d", len(stuck), p.BufferedLines())
	}
	if len(p.features.detected) != 0 {
		t.Fatal("daemon line detected a feature")
	}
	p.Line(eula)
	if len(p.features.detected) != 1 {
		t.Fatal("the server's own line is no longer detected")
	}
	var none *Pipeline
	none.DaemonLine("x")
}
