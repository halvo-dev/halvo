package cron

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"os"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// AC: SPEC-0007 AC-02
func TestParse(t *testing.T) {
	for _, s := range []string{"* * * * *", "0,15,30,45 1-20/3 1,30 jan-dec mon-fri", "@hourly", "@daily", "@weekly", "@monthly", "@yearly", "*/59 */23 */31 */12 7", "*/60 * * * *", "0 0 * * SUN"} {
		if _, err := Parse(s); err != nil {
			t.Errorf("%s: %v", s, err)
		}
	}
	for _, s := range []string{"", "* * * *", "* * * * * *", "@reboot", "@annually", "60 * * * *", "-1 * * * *", "0 24 * * *", "0 0 0 * *", "0 0 * 13 *", "0 0 * * 8", "*/0 * * * *", "1/2 * * * *", "2-1 * * * *", "1,,2 * * * *", "0 0 L * *", "0 0 * * mon#2", strings.Repeat("0,", 32) + "0 * * * *", strings.Repeat("0", 129) + " * * * *"} {
		if _, err := Parse(s); err == nil {
			t.Errorf("accepted %q", s)
		}
	}
}

func must(t *testing.T, s string) Expr {
	t.Helper()
	e, err := Parse(s)
	if err != nil {
		t.Fatal(err)
	}
	return e
}
func instant(s string) time.Time {
	v, err := time.Parse(time.RFC3339, s)
	if err != nil {
		panic(err)
	}
	return v
}

// AC: SPEC-0007 AC-02
func TestDSTAndLeapBound(t *testing.T) {
	for _, tc := range []struct{ zone, expr, after, want string }{
		{"Europe/Berlin", "30 2 * * *", "2026-03-28T02:00:00Z", "2026-03-29T01:00:00Z"},
		{"Europe/Berlin", "30 2 * * *", "2026-10-24T02:00:00Z", "2026-10-25T00:30:00Z"},
		{"Europe/Berlin", "30 2 * * *", "2026-10-25T00:30:00Z", "2026-10-26T01:30:00Z"},
		{"Europe/Berlin", "30 2 * * *", "2026-10-25T01:00:00Z", "2026-10-26T01:30:00Z"},
		{"America/New_York", "30 2 * * *", "2026-03-07T08:00:00Z", "2026-03-08T07:00:00Z"},
		{"America/New_York", "30 1 * * *", "2026-10-31T08:00:00Z", "2026-11-01T05:30:00Z"},
		{"America/New_York", "30 1 * * *", "2026-11-01T06:00:00Z", "2026-11-02T06:30:00Z"},
		{"UTC", "0 0 29 2 *", "2096-02-29T00:00:00Z", "2104-02-29T00:00:00Z"},
	} {
		t.Run(tc.zone+tc.after, func(t *testing.T) {
			loc, err := time.LoadLocation(tc.zone)
			if err != nil {
				t.Fatal(err)
			}
			e := must(t, tc.expr)
			got, ok := e.Next(instant(tc.after), loc)
			if !ok || !got.Equal(instant(tc.want)) {
				t.Fatalf("Next = %v %v, want %s", got, ok, tc.want)
			}
			prev, ok := e.Prev(got, loc)
			if !ok || !prev.Equal(got) {
				t.Fatalf("Prev at slot = %v %v", prev, ok)
			}
		})
	}
	if _, ok := must(t, "0 0 30 2 *").Next(instant("2026-01-01T00:00:00Z"), time.UTC); ok {
		t.Fatal("February 30 matched")
	}
	loc, _ := time.LoadLocation("Europe/Berlin")
	v, ok := must(t, "30 2 * * *").Prev(instant("2026-10-25T01:15:00Z"), loc)
	if !ok || !v.Equal(instant("2026-10-25T00:30:00Z")) {
		t.Fatalf("fold Prev %v %v", v, ok)
	}
}

// TASK-0192 AC-01, AC-02: gap slots collapse onto the transition, while
// folds retain their first occurrence, in both search directions.
// AC: SPEC-0007 AC-02
func TestDSTSlotBoundaries(t *testing.T) {
	for _, tc := range []struct{ name, zone, expr, previous, slot, next string }{
		{"Berlin gap", "Europe/Berlin", "30 2 * * *", "2026-03-28T01:30:00Z", "2026-03-29T01:00:00Z", "2026-03-30T00:30:00Z"},
		{"New York gap", "America/New_York", "30 2 * * *", "2026-03-07T07:30:00Z", "2026-03-08T07:00:00Z", "2026-03-09T06:30:00Z"},
		{"Lord Howe half-hour gap", "Australia/Lord_Howe", "15 2 * * *", "2026-10-02T15:45:00Z", "2026-10-03T15:30:00Z", "2026-10-04T15:15:00Z"},
		{"Auckland gap", "Pacific/Auckland", "30 2 * * *", "2026-09-25T14:30:00Z", "2026-09-26T14:00:00Z", "2026-09-27T13:30:00Z"},
		{"Santiago midnight gap", "America/Santiago", "30 0 * * *", "2026-09-05T04:30:00Z", "2026-09-06T04:00:00Z", "2026-09-07T03:30:00Z"},
		{"Apia skipped date", "Pacific/Apia", "30 2 * * *", "2011-12-29T12:30:00Z", "2011-12-30T10:00:00Z", "2011-12-30T12:30:00Z"},
		{"Apia restricted skipped date", "Pacific/Apia", "30 2 30 12 *", "2010-12-30T12:30:00Z", "2011-12-30T10:00:00Z", "2012-12-29T12:30:00Z"},
		{"Berlin existing minute before gap", "Europe/Berlin", "30 1 * * *", "2026-03-28T00:30:00Z", "2026-03-29T00:30:00Z", "2026-03-29T23:30:00Z"},
		{"Berlin existing minute after gap", "Europe/Berlin", "30 3 * * *", "2026-03-28T02:30:00Z", "2026-03-29T01:30:00Z", "2026-03-30T01:30:00Z"},
		{"excluded gap weekday", "Europe/Berlin", "30 2 * * mon", "2026-03-23T01:30:00Z", "2026-03-30T00:30:00Z", "2026-04-06T00:30:00Z"},
		{"gap minute list", "Europe/Berlin", "0,15,30,59 2 * * *", "2026-03-28T01:59:00Z", "2026-03-29T01:00:00Z", "2026-03-30T00:00:00Z"},
		{"gap and existing slot coincide", "Europe/Berlin", "0,30 2,3 * * *", "2026-03-28T02:30:00Z", "2026-03-29T01:00:00Z", "2026-03-29T01:30:00Z"},
		{"gap weekday OR day", "Europe/Berlin", "30 2 1 3 sun", "2026-03-22T01:30:00Z", "2026-03-29T01:00:00Z", "2027-03-01T01:30:00Z"},
		{"Berlin fold", "Europe/Berlin", "30 2 * * *", "2026-10-24T00:30:00Z", "2026-10-25T00:30:00Z", "2026-10-26T01:30:00Z"},
		{"New York fold", "America/New_York", "30 1 * * *", "2026-10-31T05:30:00Z", "2026-11-01T05:30:00Z", "2026-11-02T06:30:00Z"},
		{"Lord Howe half-hour fold", "Australia/Lord_Howe", "45 1 * * *", "2026-04-03T14:45:00Z", "2026-04-04T14:45:00Z", "2026-04-05T15:15:00Z"},
		{"Auckland fold", "Pacific/Auckland", "30 2 * * *", "2026-04-03T13:30:00Z", "2026-04-04T13:30:00Z", "2026-04-05T14:30:00Z"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			loc, err := time.LoadLocation(tc.zone)
			if err != nil {
				t.Fatal(err)
			}
			e := must(t, tc.expr)
			previous, slot, next := instant(tc.previous), instant(tc.slot), instant(tc.next)
			for _, check := range []struct {
				name      string
				ref, want time.Time
				prev      bool
			}{
				{"Next before slot", previous, slot, false},
				{"Next immediately before slot", slot.Add(-time.Nanosecond), slot, false},
				{"Next at slot", slot, next, false},
				{"Prev immediately before slot", slot.Add(-time.Nanosecond), previous, true},
				{"Prev at slot", slot, slot, true},
				{"Prev after slot", slot.Add(5 * time.Minute), slot, true},
				{"Prev before next slot", next.Add(-time.Nanosecond), slot, true},
			} {
				var got time.Time
				var ok bool
				if check.prev {
					got, ok = e.Prev(check.ref, loc)
				} else {
					got, ok = e.Next(check.ref, loc)
				}
				if !ok || !got.Equal(check.want) {
					t.Errorf("%s(%v) = %v/%v, want %v", check.name, check.ref, got, ok, check.want)
				}
			}
		})
	}
}

// Slots found by TestRandomAgainstBruteForce that a search once missed.
func TestNextRegressions(t *testing.T) {
	for _, tc := range []struct{ zone, expr, after, want string }{
		// A cheap search lost its wall-clock budget to scheduler delay.
		{"Europe/Berlin", "10-50/20 */3 31 jan,mar,nov */2", "2026-07-18T09:38:08Z", "2027-01-30T23:10:00Z"},
	} {
		t.Run(tc.expr, func(t *testing.T) {
			loc, err := time.LoadLocation(tc.zone)
			if err != nil {
				t.Fatal(err)
			}
			e := must(t, tc.expr)
			got, ok := e.Next(instant(tc.after), loc)
			if !ok || !got.Equal(instant(tc.want)) {
				t.Fatalf("Next = %v %v, want %s", got, ok, tc.want)
			}
			prev, ok := e.Prev(got, loc)
			if !ok || !prev.Equal(got) {
				t.Fatalf("Prev at slot = %v %v", prev, ok)
			}
		})
	}
}

// The search bound is work, not wall time: oversubscribed Ps deschedule
// goroutines mid-search for longer than any time budget, which must not turn
// an existing slot into a miss.
func TestSearchIgnoresSchedulerDelay(t *testing.T) {
	loc, err := time.LoadLocation("Europe/Berlin")
	if err != nil {
		t.Fatal(err)
	}
	e := must(t, "10-50/20 */3 31 jan,mar,nov */2")
	ref, want := instant("2026-07-18T09:38:08Z"), instant("2027-01-30T23:10:00Z")
	var wg sync.WaitGroup
	var mu sync.Mutex
	misses := 0
	for range 8 * runtime.GOMAXPROCS(0) {
		wg.Go(func() {
			for range 50 {
				got, ok := e.Next(ref, loc)
				if !ok || !got.Equal(want) {
					mu.Lock()
					misses++
					mu.Unlock()
				}
			}
		})
	}
	wg.Wait()
	if misses > 0 {
		t.Fatalf("%d searches missed %v under scheduler load", misses, want)
	}
}

// randomSeed reads HALVO_CRON_SEED or draws a fresh seed. Seed 0 reproduces
// the original fixed corpus.
func randomSeed(t *testing.T) uint64 {
	t.Helper()
	var draw [8]byte
	if _, err := rand.Read(draw[:]); err != nil {
		t.Fatal(err)
	}
	seed := binary.BigEndian.Uint64(draw[:])
	if text := os.Getenv("HALVO_CRON_SEED"); text != "" {
		var err error
		if seed, err = strconv.ParseUint(text, 10, 64); err != nil {
			t.Fatalf("HALVO_CRON_SEED: %v", err)
		}
	}
	t.Logf("HALVO_CRON_SEED=%d", seed)
	return seed
}

// Full grammar checked against an independent UTC-minute oracle over a
// two-year horizon, at random references plus both DST transitions. Rerun a
// failure with HALVO_CRON_SEED set to the logged seed.
// AC: SPEC-0007 AC-02
func TestRandomAgainstBruteForce(t *testing.T) {
	corpus := randomSeed(t)
	start := instant("2025-01-01T00:00:00Z")
	anchors := []string{"2026-03-29T00:55:31Z", "2026-10-25T00:55:31Z", "2026-10-25T01:15:31Z", "2026-03-08T06:55:31Z", "2026-11-01T05:55:31Z", "2026-11-01T06:15:31Z"}
	fixed := []string{"* * * * *", "*/15 1-3 * * *", "0,30 1-3 * * sun", "10-50/20 * */2 * mon-fri", "0 0 1 jan-dec/2 mon", "0 0 * * 7"}
	for zoneIndex, zone := range []string{"UTC", "Europe/Berlin", "America/New_York"} {
		loc, err := time.LoadLocation(zone)
		if err != nil {
			t.Fatal(err)
		}
		timeline := oracleTimeline(start, start.AddDate(4, 0, 0), loc)
		for i := zoneIndex; i < 1000; i += 3 {
			label := fmt.Sprintf("cron/full/%d", i)
			if corpus != 0 {
				label = fmt.Sprintf("cron/full/%d/%d", corpus, i)
			}
			seed := sha256.Sum256([]byte(label))
			text := fullGrammarExpression(seed, i)
			days := (int(seed[5])*256 + int(seed[6])) % 730
			ref := start.Add(time.Duration(days)*24*time.Hour + time.Duration(seed[7]%24)*time.Hour + time.Duration(seed[8]%60)*time.Minute + time.Duration(seed[9]%60)*time.Second)
			if i < 24 {
				ref = instant(anchors[(i/3)%len(anchors)])
				text = fixed[(i/3+zoneIndex)%len(fixed)]
			}
			assertOracleSequence(t, text, loc, start, ref, ref.AddDate(2, 0, 0), timeline)
		}
	}
}

func FuzzCronParse(f *testing.F) {
	for _, s := range []string{"* * * * *", "@daily", "0 0 29 2 *", "0 0 30 2 *", "*/0 * * * *", "0 0 * * sun", "*/2 1-3 * * 7", "0,30 * 1-28/3 jan-dec/2 mon-fri"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		if len(s) > 640 {
			return
		}
		e, err := Parse(s)
		if err != nil {
			return
		}
		expected, ok := oracleParse(s)
		if !ok {
			t.Fatalf("accepted input lacks oracle semantics: %q", s)
		}
		seed := sha256.Sum256([]byte(s))
		zone := []string{"UTC", "Europe/Berlin", "America/New_York"}[int(seed[0])%3]
		loc, err := time.LoadLocation(zone)
		if err != nil {
			t.Fatal(err)
		}
		references := []string{"2026-03-29T00:55:00Z", "2026-10-25T01:15:00Z", "2026-03-08T06:55:00Z", "2026-11-01T06:15:00Z", "2025-07-01T12:00:00Z"}
		ref := instant(references[int(seed[1])%len(references)]).Add(time.Duration(seed[2])*time.Minute + time.Duration(seed[3]%60)*time.Second)
		next, hasNext := e.Next(ref, loc)
		if hasNext {
			if !next.After(ref) {
				t.Fatal("Next did not advance")
			}
			prev, ok := e.Prev(next, loc)
			if !ok || !prev.Equal(next) {
				t.Fatalf("Prev(Next) mismatch: %s %s", s, zone)
			}
		}
		if prev, ok := e.Prev(ref, loc); ok {
			if prev.After(ref) {
				t.Fatal("Prev advanced")
			}
			following, ok := e.Next(prev, loc)
			// Each search has its own bounded horizon. A previous slot can
			// be so old that its successor is outside that horizon even when
			// the reference's own Next succeeds (e.g. Jan 1 on Sundays).
			withinBound := hasNext && !next.After(prev.AddDate(8, 0, 0))
			if ok && !following.After(ref) || !ok && withinBound {
				t.Fatalf("Next(Prev) mismatch: %s %s", s, zone)
			}
		}
		dense := 0
		for _, allowed := range expected.allow[0] {
			if allowed {
				dense++
			}
		}
		if dense >= 30 {
			want := bruteShort(expected, ref, loc)
			if !want.IsZero() {
				if !hasNext || !next.Equal(want) {
					t.Fatalf("dense oracle mismatch: %s %s %v/%v want %v", s, zone, next, hasNext, want)
				}
			} else if hasNext && !next.After(ref.Add(3*24*time.Hour)) {
				t.Fatal("unexpected dense slot")
			}
		}
	})
}

func BenchmarkSearch(b *testing.B) {
	for _, expression := range []string{"* * * * *", "0 0 30 2 *", "0 0 29 2 *"} {
		b.Run(expression, func(b *testing.B) {
			e, err := Parse(expression)
			if err != nil {
				b.Fatal(err)
			}
			ref := instant("2096-03-01T00:00:00Z")
			b.ReportAllocs()
			for b.Loop() {
				e.Next(ref, time.UTC)
				e.Prev(ref, time.UTC)
			}
		})
	}
}

// The fields of an expression are those that Parse reads, also of a macro.
//
// Task: TASK-0531 AC-01
func TestFields(t *testing.T) {
	for in, want := range map[string]string{"30 4 * * *": "30|4|*|*|*", " 1\t2 3  4 5 ": "1|2|3|4|5", "@weekly": "0|0|*|*|0", "@never": "@never", "": ""} {
		if got := strings.Join(Fields(in), "|"); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
}
