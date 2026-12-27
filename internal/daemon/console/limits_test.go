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

// Task: TASK-0560 AC-01. The flood holds at the default and at the Wings
// value: burst twice the rate, then the rate, at most the backlog and 1 MiB,
// and readiness is detected in a throttled line.
func TestFloodFollowsLimits(t *testing.T) {
	for _, tc := range []struct {
		name                     string
		rate, backlog            uint32
		wantRate, wantBacklogged int
	}{
		{"default", 0, 0, 2000, 500},
		{"explicit default", 2000, 500, 2000, 500},
		{"Wings", 20000, 5000, 20000, 5000},
		{"smallest", 1, 1, 1, 1},
		{"above the contract", 1 << 31, 1 << 31, 20000, 5000},
	} {
		t.Run(tc.name, func(t *testing.T) {
			now := time.Now()
			limits := &Limits{}
			limits.Set(tc.rate, tc.backlog)
			p := NewLimitedPipeline(func() time.Time { return now }, limits)
			accepted := func(lines int) int {
				before := p.throttled
				p.lastThrottle = now // keep the count of refused lines
				for range lines {
					p.Line("flood")
				}
				return lines - int(p.throttled-before)
			}
			if got := accepted(50000); got != 2*tc.wantRate {
				t.Fatalf("burst accepted %d lines, want %d", got, 2*tc.wantRate)
			}
			ready := false
			if err := p.Scan(strings.NewReader("ready\n"), mustDetector("ready"), func() { ready = true }); err != nil || !ready {
				t.Fatal("throttle hid readiness", err)
			}
			now = now.Add(time.Second)
			if got := accepted(50000); got != tc.wantRate {
				t.Fatalf("one second accepted %d lines, want %d", got, tc.wantRate)
			}
			now = now.Add(time.Hour)
			accepted(50000)
			if got := p.BufferedLines(); got != min(tc.wantBacklogged, 2*tc.wantRate) {
				t.Fatalf("backlog = %d lines, want %d", got, tc.wantBacklogged)
			}
			now = now.Add(time.Hour)
			for range 100 {
				p.Line(strings.Repeat("x", 65536))
			}
			if p.bytes > MaxBacklogBytes || p.BufferedLines() > 16 {
				t.Fatalf("backlog = %d bytes in %d lines", p.bytes, p.BufferedLines())
			}
		})
	}
}

// Task: TASK-0560 AC-01. A changed setting reaches a pipeline in use.
func TestChangedLimitsApplyToALivePipeline(t *testing.T) {
	now := time.Now()
	limits := &Limits{}
	p := NewLimitedPipeline(func() time.Time { return now }, limits)
	for i := range 600 {
		p.Line(fmt.Sprint(i))
	}
	limits.Set(10, 3)
	if got := p.Tail(100); !slices.Equal(got, []string{"597", "598", "599"}) {
		t.Fatalf("a smaller backlog kept %v", got)
	}
	_, backlog, live, release := p.Subscribe()
	defer release()
	if len(backlog) != 3 {
		t.Fatalf("backlog = %v", backlog)
	}
	for range 100 {
		p.Line("new rate")
	}
	output := 0
	for len(live) > 0 {
		if _, ok := (<-live).(ws.ServerOutput); ok {
			output++
		}
	}
	if output != 20 {
		t.Fatalf("%d lines passed, want the new burst of 20", output)
	}
	limits.Set(0, 0)
	p.Tail(0) // takes the new rate over; it counts from here
	now = now.Add(time.Second)
	for range 5000 {
		p.Line("default rate")
	}
	if got := p.BufferedLines(); got != 500 {
		t.Fatalf("backlog after the reset to the default = %d", got)
	}
}

func TestTail(t *testing.T) {
	var none *Pipeline
	if none.Tail(10) != nil {
		t.Fatal("nil pipeline has a tail")
	}
	p := NewPipeline(nil)
	if got := p.Tail(100); got == nil || len(got) != 0 {
		t.Fatalf("empty tail = %#v", got)
	}
	for i := range 5 {
		p.Line(fmt.Sprint(i))
	}
	for n, want := range map[int][]string{-1: {}, 0: {}, 2: {"3", "4"}, 5: {"0", "1", "2", "3", "4"}, 100: {"0", "1", "2", "3", "4"}} {
		if got := p.Tail(n); !slices.Equal(got, want) {
			t.Errorf("Tail(%d) = %v, want %v", n, got, want)
		}
	}
}

// Task: TASK-0560 AC-01. What the backlog drops is garbage: a server that
// fills the backlog with short lines, then prints long ones and stops keeps no
// more memory than the backlog accounts for.
func TestEvictedLinesAreFreed(t *testing.T) {
	for _, backlog := range []uint32{500, 5000} {
		t.Run(fmt.Sprint(backlog), func(t *testing.T) {
			now := time.Now()
			limits := &Limits{}
			limits.Set(20000, backlog)
			p := NewLimitedPipeline(func() time.Time { return now }, limits)
			before := heapInUse()
			// Stop right after the array has grown past a full backlog: the
			// long lines then fit without another reallocation.
			full, spare := 0, cap(p.lines)
			for full <= int(backlog) || cap(p.lines) <= spare {
				spare = cap(p.lines)
				p.Line("x")
				full++
			}
			for range cap(p.lines) - len(p.lines) {
				now = now.Add(time.Millisecond)
				p.Line(strings.Repeat("x", 65536))
			}
			if p.bytes > MaxBacklogBytes || len(p.lines) != 16 {
				t.Fatalf("backlog = %d lines, %d bytes", len(p.lines), p.bytes)
			}
			// 1 MiB is accounted; the rest is room for the runtime.
			if held := heapInUse() - before; held > 4<<20 {
				t.Errorf("the pipeline holds %d bytes for a backlog of %d", held, p.bytes)
			}
			if got := cap(p.lines) + p.dropped; got > 2*len(p.lines)+spareLines {
				t.Errorf("the array has %d slots for %d lines", got, len(p.lines))
			}
			runtime.KeepAlive(p)
		})
	}
}

// Task: TASK-0560 AC-01. A dropped slot of an array that stays in use holds no
// line: it can be 64 KiB.
func TestDroppedSlotsAreCleared(t *testing.T) {
	now := time.Now()
	limits := &Limits{}
	p := NewLimitedPipeline(func() time.Time { return now }, limits)
	for range 100 {
		p.Line("x")
	}
	array := p.lines
	limits.Set(20000, 90)
	if got := p.Tail(100); len(got) != 90 || p.dropped != 10 || &array[10] != &p.lines[0] {
		t.Fatalf("%d lines, %d slots dropped", len(got), p.dropped)
	}
	for i, line := range array {
		if (line == "") != (i < 10) {
			t.Errorf("slot %d = %q", i, line)
		}
	}
}

// Task: TASK-0560 AC-01. The array stays in proportion to the backlog at every
// step, also when the backlog setting shrinks, and no line is lost.
func TestBacklogArrayStaysBounded(t *testing.T) {
	now := time.Now()
	limits := &Limits{}
	p := NewLimitedPipeline(func() time.Time { return now }, limits)
	n := 0
	for _, backlog := range []uint32{5000, 1, 300, 16, 5000} {
		limits.Set(20000, backlog)
		for range 12000 {
			now = now.Add(time.Millisecond)
			p.Line(fmt.Sprint(n))
			n++
			if got := cap(p.lines) + p.dropped; got > 2*len(p.lines)+spareLines {
				t.Fatalf("backlog %d: the array has %d slots for %d lines", backlog, got, len(p.lines))
			}
		}
		got := p.Tail(int(backlog))
		if len(got) != int(backlog) {
			t.Fatalf("backlog %d: %d lines", backlog, len(got))
		}
		for i, line := range got {
			if want := fmt.Sprint(n - len(got) + i); line != want {
				t.Fatalf("backlog %d: line %d = %q, want %q", backlog, i, line, want)
			}
		}
	}
}

func heapInUse() int64 {
	runtime.GC()
	runtime.GC()
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	return int64(m.HeapAlloc) //nolint:gosec // far below 2^63
}
