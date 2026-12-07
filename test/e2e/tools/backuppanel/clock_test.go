package main

import (
	"testing"
	"time"
)

func TestServersClockOffset(t *testing.T) {
	for _, bad := range []string{"", "-1", "1.5", "2592001", "x"} {
		if _, err := parseServersClockOffset(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
	d, err := parseServersClockOffset("90000")
	if err != nil || d != 25*time.Hour {
		t.Fatalf("90000 s: %v %v", d, err)
	}
	var c serversClock
	if drift := time.Since(c.Now()); drift < -time.Second || drift > time.Second {
		t.Fatalf("zero offset is not the wall clock: %v", drift)
	}
	c.offset.Store(int64(d))
	if ahead := time.Until(c.Now()); ahead < 25*time.Hour-time.Minute || ahead > 25*time.Hour+time.Minute {
		t.Fatalf("offset clock ahead by %v", ahead)
	}
}
