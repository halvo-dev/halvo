package fileops

import (
	"testing"
	"time"
)

// Task: TASK-0582 AC-01
func TestPullLimitsAreReadPerPull(t *testing.T) {
	timeout, size := 2*time.Minute, int64(1<<20)
	c := PullConfig{Timeout: time.Hour, MaxBytes: 1, Limits: func() (time.Duration, int64) { return timeout, size }}
	if c.timeout() != 2*time.Minute || c.maxBytes() != 1<<20 {
		t.Fatal(c.timeout(), c.maxBytes())
	}
	timeout, size = time.Minute, 2<<20
	if c.timeout() != time.Minute || c.maxBytes() != 2<<20 {
		t.Fatal(c.timeout(), c.maxBytes())
	}
	if c = (PullConfig{}); c.timeout() != PullTimeout || c.maxBytes() != PullMaxBytes {
		t.Fatal(c.timeout(), c.maxBytes())
	}
}
