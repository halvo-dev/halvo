package slots_test

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"github.com/halvo/halvo/internal/panel/compat/slots"
)

// A call holds one place of its name until it gives it back, or gives up its turn
// when the time is over or the request ends. No other name waits for it.
//
// Task: TASK-0529 (S-09)
func TestSlots(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := slots.New(2, 5*time.Second)
		a, err := s.Take(t.Context(), "u")
		if err != nil {
			t.Fatal(err)
		}
		func() { // a panic gives the place back
			defer func() { _ = recover() }()
			b, err := s.Take(t.Context(), "u")
			if err != nil {
				t.Fatal(err)
			}
			defer b()
			panic("x")
		}()
		b, err := s.Take(t.Context(), "u")
		if err != nil {
			t.Fatal(err)
		}
		start := time.Now()
		if _, err := s.Take(t.Context(), "u"); err == nil || time.Since(start) != 5*time.Second {
			t.Errorf("%v after %s", err, time.Since(start))
		}
		if other, err := s.Take(t.Context(), "v"); err != nil {
			t.Error("another user waits")
		} else {
			other()
		}
		cause := errors.New("gone")
		ctx, cancel := context.WithCancelCause(t.Context())
		go func() { synctest.Sleep(time.Second); cancel(cause) }()
		if _, err := s.Take(ctx, "u"); !errors.Is(err, cause) {
			t.Errorf("%v", err)
		}
		a()
		a() // twice frees one place only
		c, err := s.Take(t.Context(), "u")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.Take(t.Context(), "u"); err == nil {
			t.Error("a third place")
		}
		b()
		c()
		if n := s.Names(); n != 0 {
			t.Errorf("%d names left", n)
		}
	})
}
