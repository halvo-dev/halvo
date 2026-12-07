package backoff_test

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	"github.com/halvo/halvo/internal/shared/backoff"
)

func TestSequence(t *testing.T) {
	b := backoff.New(time.Second, 30*time.Second)
	want := []time.Duration{1, 2, 4, 8, 16, 30, 30}
	for i, w := range want {
		if got := b.Next(); got != w*time.Second {
			t.Fatalf("step %d: %v, want %v", i, got, w*time.Second)
		}
	}
	b.Reset()
	if got := b.Next(); got != time.Second {
		t.Fatalf("after Reset: %v", got)
	}
	if got := backoff.New(time.Minute, time.Second).Next(); got != time.Minute {
		t.Fatalf("hi below lo: %v", got)
	}
}

func TestGrow(t *testing.T) {
	for _, c := range []struct{ d, want time.Duration }{
		{0, 5 * time.Millisecond}, {5 * time.Millisecond, 10 * time.Millisecond}, {700 * time.Millisecond, time.Second}, {time.Hour, time.Second},
	} {
		if got := backoff.Grow(c.d, 5*time.Millisecond, time.Second); got != c.want {
			t.Errorf("Grow(%v) = %v, want %v", c.d, got, c.want)
		}
	}
}

func TestWait(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		if !backoff.Wait(t.Context(), 3*time.Second) || time.Since(start) != 3*time.Second {
			t.Fatalf("waited %v", time.Since(start))
		}
		ctx, cancel := context.WithCancel(t.Context())
		go func() {
			synctest.Sleep(time.Second)
			cancel()
		}()
		start = time.Now()
		if backoff.Wait(ctx, time.Hour) || time.Since(start) != time.Second {
			t.Fatalf("canceled wait returned after %v", time.Since(start))
		}
		stop := make(chan struct{})
		close(stop)
		if backoff.WaitChan(stop, time.Hour) {
			t.Fatal("closed stop did not end the wait")
		}
		start = time.Now()
		if !backoff.WaitChan(nil, time.Minute) || time.Since(start) != time.Minute {
			t.Fatal("nil stop")
		}
	})
}
