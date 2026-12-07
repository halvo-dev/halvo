package backups

import (
	"fmt"
	"slices"
	"testing"
	"time"
)

// AC: SPEC-0006 AC-65
// Task: TASK-0415 AC-04
func TestProfileDueDebounceAndDaily(t *testing.T) {
	now := time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)
	at := func(d time.Duration) *time.Time { v := now.Add(-d); return &v }
	same := [32]byte{1}
	other := [32]byte{2}
	for _, c := range []struct {
		name string
		l    profileLocation
		d    [32]byte
		want bool
	}{
		{"never written", profileLocation{}, same, true},
		{"changed within 10 min", profileLocation{lastWrittenAt: at(9 * time.Minute), lastDigest: same[:]}, other, false},
		{"changed after 10 min", profileLocation{lastWrittenAt: at(ProfileDebounce), lastDigest: same[:]}, other, true},
		{"unchanged after 23 h", profileLocation{lastWrittenAt: at(23 * time.Hour), lastDigest: same[:]}, same, false},
		{"unchanged after 24 h", profileLocation{lastWrittenAt: at(ProfileMaxAge), lastDigest: same[:]}, same, true},
		{"backing off", profileLocation{nextAttemptAt: at(-time.Second)}, same, false},
		{"backoff over", profileLocation{nextAttemptAt: at(0)}, same, true},
	} {
		if got := profileDue(now, c.l, c.d); got != c.want {
			t.Errorf("%s: due=%v", c.name, got)
		}
	}
}

// AC: SPEC-0006 AC-66
// Task: TASK-0415 AC-05
func TestProfileBackoffDoublesToOneHour(t *testing.T) {
	want := []time.Duration{time.Minute, 2 * time.Minute, 4 * time.Minute, 8 * time.Minute, 16 * time.Minute, 32 * time.Minute, time.Hour, time.Hour}
	for i, w := range want {
		if got := profileBackoff(i + 1); got != w {
			t.Errorf("failures=%d: %v, want %v", i+1, got, w)
		}
	}
	if profileBackoff(1000) != time.Hour {
		t.Error("unbounded backoff")
	}
}

// AC: SPEC-0006 AC-65
// Task: TASK-0415 AC-04
func TestProfileRetentionKeepsNewest30AndOldest(t *testing.T) {
	var names []string
	for i := 40; i > 0; i-- {
		names = append(names, fmt.Sprintf("f%02d", i))
	}
	extras := profileExtras(names)
	if len(extras) != 9 || extras[0] != "f10" || extras[8] != "f02" || slices.Contains(extras, "f01") || slices.Contains(extras, "f11") {
		t.Fatalf("extras %v", extras)
	}
	if profileExtras(names[:31]) != nil || profileExtras(nil) != nil {
		t.Fatal("deleted within retention")
	}
}
