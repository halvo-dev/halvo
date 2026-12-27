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
	h.print("BBBB-2222") // like a history replay: at once and unwatched
	h.expect("late", h.late(), "BBBB-2222")
	h.Features("c1@t1", []ws.ServerFeatureDetectedFeature{hytale}) // a re-attach
	h.print("AAAA-1111")
	h.print("BBBB-2222")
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
	for i := range maxCodes - 1 { // without a client, so each one is sent
		printLong(fmt.Sprintf("CODE-%d", i))
	}
	latest := fmt.Sprintf("CODE-%d", maxCodes-2)
	_, _, queue, release := h.Subscribe()
	defer release()
	printLong("HELD-1111")
	h.expect("live", userCodes(t, queue), latest)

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
