package console

import (
	"fmt"
	"slices"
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

// A client gets the crash report of the server's latest exit after the
// backlog, a connected one gets it live, once per crash. A report that breaks
// the contract is none.
//
// Task: TASK-0557 AC-01
func TestTASK0557CrashReportIsHeldAndSentOnce(t *testing.T) {
	p := NewPipeline(nil)
	received := func(live <-chan ws.ServerMessage) (out []string) {
		for len(live) > 0 {
			if r, ok := (<-live).(ws.ServerCrashReport); ok {
				out = append(out, r.CrashedAt)
			}
		}
		return out
	}
	connect := func() []string {
		_, _, live, release := p.Subscribe()
		defer release()
		return received(live)
	}
	report := func(second int) *ws.ServerCrashReport {
		return &ws.ServerCrashReport{CrashedAt: fmt.Sprintf("2026-12-27T12:00:%02dZ", second), Reason: ws.ServerCrashReportReasonExited, RestartDecision: ws.ServerCrashReportRestartDecisionRestarted}
	}
	_, _, live, release := p.Subscribe()
	defer release()
	first, second := report(1), report(2)
	p.CrashReport(first)
	p.CrashReport(report(1)) // the daemon looked at the same crash again
	if got := received(live); !slices.Equal(got, []string{first.CrashedAt}) {
		t.Fatalf("live %v", got)
	}
	if got := connect(); !slices.Equal(got, []string{first.CrashedAt}) {
		t.Fatalf("on connect %v", got)
	}
	p.CrashReport(second)
	if got, late := received(live), connect(); !slices.Equal(got, []string{second.CrashedAt}) || !slices.Equal(late, got) {
		t.Fatalf("next crash: live %v, on connect %v", got, late)
	}
	invalid := report(3)
	invalid.Lines = make([]string, ws.ServerCrashReportLinesMaxItems+1)
	for _, none := range []*ws.ServerCrashReport{nil, invalid} {
		p.CrashReport(second)
		received(live)
		p.CrashReport(none)
		if got, late := received(live), connect(); len(got)+len(late) != 0 {
			t.Fatalf("%v: live %v, on connect %v", none, got, late)
		}
	}
	(*Pipeline)(nil).CrashReport(first)
}

// Task: TASK-0557 AC-01
func TestTASK0557MaskCodes(t *testing.T) {
	const url = "https://oauth.accounts.hytale.com/oauth2/device/verify?user_code="
	for line, want := range map[string]string{
		"":                                     "",
		"Done (1.2s)!":                         "Done (1.2s)!",
		"user_code=ABCD":                       "user_code=[redacted]",
		"\x1b[33mEnter code: AB-CD\x1b[0m now": "Enter code: [redacted] now",
		url:                                    url,
		url + "&x=1":                           url + "&x=1",
		url + "ABCD-EFGH":                      url + "[redacted]",
		"a " + url + "AB1&b " + url + "CD2.":   "a " + url + "[redacted]&b " + url + "[redacted].",
		url + strings.Repeat("A", 33) + "\"":   url + "[redacted]\"",
	} {
		if got := MaskCodes(line); got != want {
			t.Errorf("%q: %q, want %q", line, got, want)
		}
	}
}

// A client whose queue is full is disconnected instead of missing the report:
// it gets it when it connects again.
//
// Task: TASK-0557 AC-01
func TestTASK0557CrashReportIsNeverDropped(t *testing.T) {
	p := NewPipeline(nil)
	_, _, live, release := p.Subscribe()
	defer release()
	for i := range cap(live) {
		p.Line(fmt.Sprint(i))
	}
	p.CrashReport(&ws.ServerCrashReport{CrashedAt: "2026-12-27T12:00:00Z", Reason: ws.ServerCrashReportReasonExited, RestartDecision: ws.ServerCrashReportRestartDecisionRestarted})
	for range cap(live) {
		<-live
	}
	select {
	case m, open := <-live:
		if open {
			t.Fatalf("one message more than the queue holds: %#v", m)
		}
	default:
		t.Fatal("still connected without the report")
	}
}
