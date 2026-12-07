package console

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/halvo/halvo/gen/ws"
)

// AC: SPEC-0001 AC-43
func TestSlowClientDoesNotBlockAndGetsOneNoticePerSecond(t *testing.T) {
	now := time.Now()
	p := NewPipeline(func() time.Time { return now })
	_, _, blocked, release := p.Subscribe()
	defer release()
	_, _, fast, releaseFast := p.Subscribe()
	defer releaseFast()
	for i := 0; i < 1000; i++ {
		p.Line(fmt.Sprint(i))
		<-fast
	}
	if len(blocked) != 256 {
		t.Fatal("unbounded client queue", len(blocked))
	}
	for len(blocked) > 0 {
		<-blocked
	}
	now = now.Add(time.Second)
	p.Line("resume")
	<-fast
	message := <-blocked
	notice, ok := message.(ws.ServerNotice)
	if !ok || notice.Count != 744 || notice.Code != ws.ServerNoticeCodeOutputDropped {
		t.Fatalf("drop notice: %#v", message)
	}
	for len(blocked) > 0 {
		<-blocked
	}
	for i := 0; i < 5; i++ {
		p.Line("line")
		<-fast
	}
	for len(blocked) > 0 {
		if _, ok := (<-blocked).(ws.ServerNotice); ok {
			t.Fatal("more than one notice in a second")
		}
	}
	_, backlog, _, closeBacklog := p.Subscribe()
	defer closeBacklog()
	if len(backlog) > 500 {
		t.Fatal("ring overflow")
	}
}

func TestScannerBoundsAndReadinessBeforeThrottle(t *testing.T) {
	now := time.Now()
	p := NewPipeline(func() time.Time { return now })
	for i := 0; i < 4000; i++ {
		p.Line("fill")
	}
	ready := 0
	if err := p.Scan(strings.NewReader(strings.Repeat("a", 70000)+"\nready\n"), mustDetector("ready"), func() { ready++ }); err != nil {
		t.Fatal(err)
	}
	if ready != 1 {
		t.Fatal("throttle or overlong line hid readiness", ready)
	}
	now = now.Add(time.Second)
	for i := 0; i < 500; i++ {
		p.Line(strings.Repeat("x", 65536))
	}
	_, lines, _, release := p.Subscribe()
	defer release()
	total := 0
	for _, line := range lines {
		total += len(line)
	}
	if total > 1<<20 || len(lines) > 500 {
		t.Fatal("unbounded backlog", total, len(lines))
	}
}

func mustDetector(substring string) *Detector {
	d, err := NewDetector([]string{substring}, nil, false)
	if err != nil {
		panic(err)
	}
	return d
}

// AC-32: started detection by substring, RE2 regex and strip_ansi.
// AC: SPEC-0002 AC-32
func TestDetector(t *testing.T) {
	d, err := NewDetector([]string{"Done ("}, []string{`^\[\d\d:\d\d:\d\d INFO\]: Listening on`}, true)
	if err != nil {
		t.Fatal(err)
	}
	for line, want := range map[string]bool{
		"[12:00:00 INFO]: Done (3.2s)! For help":         true,
		"\x1b[32m[12:00:00 INFO]: Listening on /0.0.0.0": true,
		"\x1b]0;title\x07Done (":                         true,
		"Do\x1b[0mne (":                                  true,
		"[12:00:00 INFO]: Starting":                      false,
		"x [12:00:00 INFO]: Listening on":                false,
	} {
		if got := d.Match(line); got != want {
			t.Errorf("Match(%q) = %v", line, got)
		}
	}
	raw, err := NewDetector([]string{"Done ("}, nil, false)
	if err != nil || raw.Match("Do\x1b[0mne (") {
		t.Fatal("matched through an escape without strip_ansi")
	}
	if _, err = NewDetector(nil, []string{"(("}, false); err == nil {
		t.Fatal("bad regex compiled")
	}
	var none *Detector
	if none.Match("anything") {
		t.Fatal("nil detector matched")
	}
}
