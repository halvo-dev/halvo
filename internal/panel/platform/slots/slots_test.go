package slots_test

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/panel/platform/slots"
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

// No more than the queue wait for a user; the next one is told at once to come
// back, and takes no turn from anybody.
//
// Task: TASK-0751 AC-02 (S-07, S-09)
func TestQueue(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := slots.NewPlaces(1, 3, 5*time.Second).WithQueue(2)
		leave, err := p.Take(t.Context(), "u")
		if err != nil {
			t.Fatal(err)
		}
		got := make(chan error, 2)
		for range 2 {
			go func() {
				leave, err := p.Take(t.Context(), "u")
				if err == nil {
					leave()
				}
				got <- err
			}()
		}
		synctest.Wait()
		start := time.Now()
		for range 3 {
			if _, err := p.Take(t.Context(), "u"); problem.CodeOf(err) != apierrors.RateLimited || time.Since(start) != 0 {
				t.Errorf("one more: %v after %s", err, time.Since(start))
			}
		}
		if other, err := p.Take(t.Context(), "v"); err != nil {
			t.Errorf("another user: %v", err)
		} else {
			other()
		}
		leave()
		for range 2 {
			if err := <-got; err != nil {
				t.Errorf("one that waited: %v", err)
			}
		}
	})
}

// Try takes what is free now and leaves nothing behind when there is nothing.
//
// Task: TASK-0733 AC-01 (S-09)
func TestTry(t *testing.T) {
	t.Parallel()
	s := slots.New(1, time.Hour)
	release, ok := s.Try("u")
	if !ok {
		t.Fatal("no place in an empty one")
	}
	if _, ok := s.Try("u"); ok {
		t.Error("a second place")
	}
	if other, ok := s.Try("v"); !ok {
		t.Error("another user has none")
	} else {
		other()
	}
	release()
	if again, err := s.Take(t.Context(), "u"); err != nil {
		t.Error(err)
	} else {
		again()
	}
	if n := s.Names(); n != 0 {
		t.Errorf("%d names are left", n)
	}
}
