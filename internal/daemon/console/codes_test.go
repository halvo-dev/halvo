package console

import (
	"fmt"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/halvo/halvo/gen/ws"
)

const (
	hytale    = ws.ServerFeatureDetectedFeatureHytaleOauth
	hytaleURL = "https://oauth.accounts.hytale.com/oauth2/device/verify?user_code="
)

// hytalePrompt is recorded console output of a server that asks for a device
// sign-in; the code is an example.
func hytalePrompt(code string) string {
	return "\x1b[33m[2026/12/27 10:00:00   WARN]  [HytaleServer]\x1b[0m No server tokens configured. Use /auth login to authenticate.\r\n" +
		"[2026/12/27 10:00:01   INFO]  [AuthManager] DEVICE AUTHORIZATION\r\n" +
		"[2026/12/27 10:00:01   INFO]  [AuthManager] Visit: https://oauth.accounts.hytale.com/oauth2/device/verify\r\n" +
		"[2026/12/27 10:00:01   INFO]  [AuthManager] Enter code: " + code + "\r\n" +
		"\x1b[32m[2026/12/27 10:00:01   INFO]  [AuthManager] Or visit: " + hytaleURL + code + "\x1b[0m\r\n" +
		"[2026/12/27 10:00:01   INFO]  [AuthManager] Waiting for authorization (expires in 900 seconds)...\r\n"
}

// userCodes drains queue and returns the codes of its feature_detected events.
func userCodes(t *testing.T, queue <-chan ws.ServerMessage) []string {
	t.Helper()
	codes := []string{}
	for len(queue) > 0 {
		m, ok := (<-queue).(ws.ServerFeatureDetected)
		if !ok {
			continue
		}
		if err := m.Validate(); err != nil || m.Feature != hytale || m.Params == nil {
			t.Fatalf("event %+v: %v", m, err)
		}
		codes = append(codes, m.Params.UserCode)
	}
	return codes
}

type codeHarness struct {
	*Pipeline
	t   *testing.T
	now time.Time
}

func newCodeHarness(t *testing.T) *codeHarness {
	h := &codeHarness{t: t, now: time.Unix(1_800_000_000, 0)}
	h.Pipeline = NewPipeline(func() time.Time { return h.now })
	h.Features("c1@t1", []ws.ServerFeatureDetectedFeature{hytale})
	return h
}

func (h *codeHarness) print(code string) {
	h.t.Helper()
	if err := h.Scan(strings.NewReader(hytalePrompt(code)), nil, nil); err != nil {
		h.t.Fatal(err)
	}
}

// replay replays the output with codes from a container log part that starts
// age ago.
func (h *codeHarness) replay(age time.Duration, codes ...string) {
	h.t.Helper()
	var log strings.Builder
	for _, code := range codes {
		log.WriteString(hytalePrompt(code))
	}
	if err := h.Replay(strings.NewReader(log.String()), h.now.Add(-age), nil, nil); err != nil {
		h.t.Fatal(err)
	}
}

// late returns the codes a client that connects now starts with.
func (h *codeHarness) late() []string {
	h.t.Helper()
	_, _, queue, release := h.Subscribe()
	defer release()
	return userCodes(h.t, queue)
}

func (h *codeHarness) expect(step string, got []string, want ...string) {
	h.t.Helper()
	if !slices.Equal(got, want) {
		h.t.Fatalf("%s: codes %q, want %q", step, got, want)
	}
}

// Every contract vector emits exactly its code, and nothing when the feature
// is not enabled.
// Task: TASK-0572 AC-01
// AC: SPEC-0013 AC-08
func TestCodeVectors(t *testing.T) {
	captured := 0
	for i, v := range loadFeatureVectors(t) {
		for _, enabled := range []bool{true, false} {
			p := NewPipeline(nil)
			ids := slices.Clone(allFeatures)
			if !enabled {
				ids = slices.DeleteFunc(ids, func(id ws.ServerFeatureDetectedFeature) bool { return id == hytale })
			}
			p.Features("start", ids)
			_, _, queue, release := p.Subscribe()
			if err := p.Scan(strings.NewReader(v.raw(t)+"\n"), nil, nil); err != nil {
				t.Fatal(err)
			}
			got := ""
			for len(queue) > 0 {
				if m, ok := (<-queue).(ws.ServerFeatureDetected); ok && m.Params != nil {
					got += m.Params.UserCode
				}
			}
			release()
			want := v.Params.UserCode
			if !enabled {
				want = ""
			}
			if got != want {
				t.Errorf("vector %d %q, enabled %t: code %q, want %q", i, v.Line, enabled, got, want)
			}
			if got != "" {
				captured++
			}
		}
	}
	if captured < 5 {
		t.Fatalf("only %d vectors captured a code", captured)
	}
}

// One event per distinct code, at most one per 30 s. A newer code inside the
// interval is not lost: the next line or stats sample after it sends the
// newest one.
// Task: TASK-0572 AC-01
// AC: SPEC-0013 AC-08
func TestCodeOncePerIntervalAndCode(t *testing.T) {
	h := newCodeHarness(t)
	_, _, queue, release := h.Subscribe()
	defer release()
	h.print("AAAA-1111")
	h.print("AAAA-1111")
	h.expect("first", userCodes(t, queue), "AAAA-1111")
	h.now = h.now.Add(10 * time.Second)
	h.print("BBBB-2222")
	h.print("CCCC-3333")
	h.now = h.now.Add(codeInterval - 10*time.Second - time.Nanosecond)
	h.Line("tick")
	h.expect("inside the interval", userCodes(t, queue))
	h.now = h.now.Add(time.Nanosecond)
	h.Line("tick")
	h.expect("after the interval", userCodes(t, queue), "CCCC-3333")
	h.now = h.now.Add(time.Hour)
	h.print("AAAA-1111")
	h.print("CCCC-3333")
	h.expect("known codes", userCodes(t, queue))

	h.print("DDDD-4444")
	h.print("EEEE-5555")
	h.expect("next", userCodes(t, queue), "DDDD-4444")
	h.now = h.now.Add(codeInterval)
	h.Stats(ws.ServerStats{SampledAt: h.now.UTC().Format(time.RFC3339), DiskState: ws.ServerStatsDiskStateOk})
	h.expect("a quiet server", userCodes(t, queue), "EEEE-5555")

	// A held code does not outlive its lifetime either.
	h.print("FFFF-6666")
	h.now = h.now.Add(codeLifetime)
	h.Line("tick")
	h.expect("expired while held", userCodes(t, queue))
	h.print("FFFF-6666")
	h.expect("printed again", userCodes(t, queue), "FFFF-6666")
}

// Task: TASK-0572 AC-01
// AC: SPEC-0013 AC-08
func TestCodeCountPerStart(t *testing.T) {
	h := newCodeHarness(t)
	_, _, queue, release := h.Subscribe()
	defer release()
	want := []string{}
	for i := range maxCodes + 5 {
		if i < maxCodes {
			want = append(want, fmt.Sprintf("CODE-%d", i))
		}
		h.print(fmt.Sprintf("CODE-%d", i))
		h.now = h.now.Add(codeInterval)
	}
	h.expect("one start", userCodes(t, queue), want...)
	if n := len(h.features.codes.sent); n != 20 {
		t.Fatalf("%d codes kept", n)
	}
	h.Features("c1@t2", []ws.ServerFeatureDetectedFeature{hytale})
	h.print("CODE-0")
	h.expect("the next start", userCodes(t, queue), "CODE-0")
}

// A late subscriber gets only the latest code, not after 15 minutes and not
// after the next start; without a client no code waits for the interval.
// Task: TASK-0572 AC-01
// AC: SPEC-0013 AC-08
func TestCodeLateSubscriber(t *testing.T) {
	h := newCodeHarness(t)
	h.expect("no code", h.late())
	h.print("AAAA-1111")
	h.print("BBBB-2222")
	h.expect("late", h.late(), "BBBB-2222")
	h.Features("c1@t1", []ws.ServerFeatureDetectedFeature{hytale}) // a re-attach
	h.replay(time.Minute, "AAAA-1111", "BBBB-2222")
	h.now = h.now.Add(codeLifetime - time.Nanosecond)
	h.expect("reconnect", h.late(), "BBBB-2222")
	h.now = h.now.Add(time.Nanosecond)
	h.expect("after its lifetime", h.late())
	h.print("CCCC-3333")
	h.expect("a new code", h.late(), "CCCC-3333")
	for _, start := range []string{"c1@t2", ""} {
		h.Features(start, []ws.ServerFeatureDetectedFeature{hytale})
		h.expect("the next start "+start, h.late())
		h.print("DDDD-4444")
	}
	h.expect("disarmed", h.late())
}

// A held code reaches a client that connects during the interval once.
// Task: TASK-0572 AC-01
func TestCodeHeldForLateSubscriber(t *testing.T) {
	h := newCodeHarness(t)
	_, _, first, release := h.Subscribe()
	defer release()
	h.print("AAAA-1111")
	h.print("BBBB-2222")
	_, _, second, releaseSecond := h.Subscribe()
	defer releaseSecond()
	h.now = h.now.Add(codeInterval)
	_, _, third, releaseThird := h.Subscribe()
	defer releaseThird()
	h.Line("tick")
	h.expect("first", userCodes(t, first), "AAAA-1111", "BBBB-2222")
	h.expect("second", userCodes(t, second), "AAAA-1111", "BBBB-2222")
	h.expect("third", userCodes(t, third), "BBBB-2222")
}

// The code follows its line, also when the throttle drops the line.
// Task: TASK-0572 AC-01
func TestCodeOrderAndThrottle(t *testing.T) {
	h := newCodeHarness(t)
	_, _, queue, release := h.Subscribe()
	defer release()
	h.Line(hytaleURL + "AAAA-1111")
	if m, ok := (<-queue).(ws.ServerOutput); !ok {
		t.Fatalf("first message %#v", m)
	}
	h.expect("after the line", userCodes(t, queue), "AAAA-1111")
	release()
	for range 5000 {
		h.Line("fill")
	}
	_, _, queue, release = h.Subscribe()
	defer release()
	h.now = h.now.Add(codeInterval)
	for range 5000 {
		h.Line("fill")
	}
	for len(queue) > 0 {
		<-queue
	}
	lines := h.BufferedLines()
	h.Line(hytaleURL + "BBBB-2222")
	h.expect("throttled", userCodes(t, queue), "BBBB-2222")
	if h.BufferedLines() != lines {
		t.Fatal("the line was not throttled")
	}
}

// Codes and the backlog limits do not affect each other: a code is replayed,
// and a held one still sent, after changed limits dropped its line, and
// neither keeps the dropped line (up to 64 KiB) in memory.
// Task: TASK-0572 AC-01
func TestCodeOutlivesItsDroppedLine(t *testing.T) {
	h := newCodeHarness(t)
	limits := &Limits{}
	h.Pipeline = NewLimitedPipeline(func() time.Time { return h.now }, limits)
	h.Features("c1@t1", []ws.ServerFeatureDetectedFeature{hytale})
	printLong := func(code string) { h.Line(hytaleURL + code + strings.Repeat(" ", 60000)) }
	before := heapInUse()
	_, _, queue, release := h.Subscribe()
	defer release()
	latest := ""
	for i := range maxCodes - 1 {
		h.now = h.now.Add(codeInterval)
		latest = fmt.Sprintf("CODE-%d", i)
		printLong(latest)
		h.expect("live", userCodes(t, queue), latest)
	}
	printLong("HELD-1111")

	limits.Set(10, 1)
	h.Line("fill")
	if got := h.Tail(10); !slices.Equal(got, []string{"fill"}) {
		t.Fatalf("backlog = %d lines", len(got))
	}
	h.expect("replayed without its line", h.late(), latest)
	h.expect("held", userCodes(t, queue))
	// The dropped lines are 1.2 MB; the rest is room for the runtime.
	if held := heapInUse() - before; held > 400_000 {
		t.Errorf("the pipeline holds %d bytes for one short line", held)
	}

	limits.Set(20, 2)
	h.now = h.now.Add(codeInterval)
	h.expect("late after the interval", h.late(), "HELD-1111")
	h.expect("live after the interval", userCodes(t, queue), "HELD-1111")
	runtime.KeepAlive(h)
}

// The limit of a start counts the codes a client got: codes printed while
// nobody watches only replace each other, and a late client gets the newest.
// Task: TASK-0572 AC-01
// AC: SPEC-0013 AC-08
func TestCodeLimitCountsDeliveredCodes(t *testing.T) {
	h := newCodeHarness(t)
	for i := range maxCodes + 5 {
		h.print(fmt.Sprintf("GONE-%d", i))
	}
	h.expect("unwatched", h.late(), "GONE-24")
	h.expect("again", h.late(), "GONE-24")
	h.replay(time.Minute, "OLDD-1111")
	h.expect("a replay of an older code", h.late(), "GONE-24")

	_, _, queue, release := h.Subscribe()
	defer release()
	want := []string{"GONE-24"}
	for i := range maxCodes + 5 {
		h.now = h.now.Add(codeInterval)
		h.print(fmt.Sprintf("SEEN-%d", i))
		if len(want) < maxCodes {
			want = append(want, fmt.Sprintf("SEEN-%d", i))
		}
	}
	h.expect("one start", userCodes(t, queue), want...)
}

// The interval bounds what a watching client gets. Once it left, the next one
// gets the newest code at once instead of the one before it.
// Task: TASK-0572 AC-01
func TestCodeNewestAfterTheClientLeft(t *testing.T) {
	h := newCodeHarness(t)
	_, _, queue, release := h.Subscribe()
	h.print("AAAA-1111")
	h.print("BBBB-2222")
	h.expect("watched", userCodes(t, queue), "AAAA-1111")
	release()
	h.now = h.now.Add(time.Second)
	h.expect("late", h.late(), "BBBB-2222")
	_, _, queue, release = h.Subscribe()
	defer release()
	h.print("CCCC-3333")
	h.expect("inside the interval", userCodes(t, queue), "BBBB-2222")
	h.now = h.now.Add(codeInterval)
	h.Line("tick")
	h.expect("after the interval", userCodes(t, queue), "CCCC-3333")
}

// The lifetime of a replayed code counts from the time of its log part, not
// from the replay.
// Task: TASK-0572 AC-01
// AC: SPEC-0013 AC-08
func TestCodeLifetimeInAReplay(t *testing.T) {
	h := newCodeHarness(t)
	h.replay(codeLifetime, "AAAA-1111")
	h.expect("expired", h.late())
	h.replay(codeLifetime-time.Minute, "BBBB-2222")
	h.expect("alive", h.late(), "BBBB-2222")
	h.now = h.now.Add(time.Minute - time.Nanosecond)
	h.expect("at its end", h.late(), "BBBB-2222")
	h.now = h.now.Add(time.Nanosecond)
	h.expect("after its lifetime", h.late())
	h.print("CCCC-3333")
	h.replay(codeLifetime, "DDDD-4444")
	h.expect("an expired one does not replace a new one", h.late(), "CCCC-3333")
}

// The parts of a replay follow each other without a gap. A part that can hold
// a live code is short; everything older, and a replay without a capture
// feature, is one part.
// Task: TASK-0572 AC-01
func TestReplayParts(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	for _, tt := range []struct {
		name    string
		feature ws.ServerFeatureDetectedFeature
		age     time.Duration
		parts   int
	}{
		{"no capture feature", ws.ServerFeatureDetectedFeatureEula, 10 * time.Hour, 1},
		{"an old start", hytale, 10 * time.Hour, 4},
		{"a new start", hytale, time.Minute, 1},
		{"nothing to read", hytale, -time.Minute, 1},
	} {
		t.Run(tt.name, func(t *testing.T) {
			p := NewPipeline(func() time.Time { return now })
			p.Features("c1@t1", []ws.ServerFeatureDetectedFeature{tt.feature})
			since, parts := now.Add(-tt.age), 0
			for {
				end := p.ReplayPart(since, now, now)
				parts++
				if since.Add(codeLifetime).After(now) && end.Sub(since) > replayStep {
					t.Fatalf("a part of %v can hold a live code", end.Sub(since))
				}
				if !end.Before(now) {
					break
				}
				if !end.After(since) || parts > 10 {
					t.Fatalf("part %d ends at %v", parts, end)
				}
				since = end.Add(time.Nanosecond)
			}
			if parts != tt.parts {
				t.Errorf("%d parts, want %d", parts, tt.parts)
			}
		})
	}
}

// colors are the terminal sequences that a program can print anywhere in a
// line without a visible change.
var colors = map[string]string{
	"plain":       "",
	"color":       "\x1b[1;32m",
	"8-bit color": "\u009b32m",
	"title":       "\x1b]0;server\x07",
	"link":        "\x1b]8;;https://example.com\x1b\\",
	"charset":     "\x1b(B",
	"control":     "\x07",
	"zero width":  "\u200b",
}

// A sign-in code is never stored (SPEC-0013 D35): no recorded prompt keeps it
// or a part of it, wherever a color sequence stands in the line.
//
// Task: TASK-0557 AC-01
func TestTASK0557MaskCodesOfRecordedPrompts(t *testing.T) {
	type prompt struct{ line, code string }
	var prompts []prompt
	for _, line := range strings.Split(hytalePrompt("ABCD-EFGH"), "\r\n") {
		prompts = append(prompts, prompt{line, "ABCD-EFGH"})
	}
	codes := 0
	for _, v := range loadFeatureVectors(t) {
		if v.Params.UserCode != "" {
			prompts = append(prompts, prompt{v.raw(t), v.Params.UserCode})
			codes++
		}
	}
	if codes < 5 {
		t.Fatalf("only %d vectors with a code", codes)
	}
	// A link that shows another text than its target.
	prompts = append(prompts, prompt{"\x1b]8;;" + hytaleURL + "ABCD-EFGH\x07Sign in\x1b]8;;\x07", "ABCD-EFGH"},
		prompt{"\x1b]8;;" + hytaleURL + "ABCD-EFGH", "ABCD-EFGH"})
	for _, p := range prompts {
		for name, sequence := range colors {
			for at := range len(p.line) + 1 {
				got := MaskCodes(p.line[:at] + sequence + p.line[at:])
				for part := range strings.SplitSeq(p.code, "-") {
					if strings.Contains(got, part) || strings.Contains(StripANSI(got), part) || strings.Contains(visible(got), part) {
						t.Fatalf("%s at %d of %q: %q", name, at, p.line, got)
					}
				}
			}
		}
	}
}

// Lines without a code keep every byte, their colors too.
//
// Task: TASK-0557 AC-01
func TestTASK0557MaskCodesKeepsOrdinaryLines(t *testing.T) {
	lines := []string{
		"", "Done (1.2s)!", "\x1b[33m[10:00:00 WARN]\x1b[0m: Can't keep up!", "tab\there", "\x1b]0;title\x07> ", "50%\r100%",
		"Process finished with exit code 1", "exit code: 137", "Error code: E-1234", "status code=404", "Enter codeword: x", "Enter code: ", "Enter code:",
		hytaleURL, hytaleURL + "&x=1",
	}
	for i, line := range strings.Split(hytalePrompt(""), "\r\n") {
		if i != 4 { // the colored line with the URL and no code
			lines = append(lines, line)
		}
	}
	for _, line := range lines {
		if got := MaskCodes(line); got != line {
			t.Errorf("%q became %q", line, got)
		}
	}
}
