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

// The bytes of a name and those of the panel are bounded, and who waits gets
// what becomes free. Who needs too much for now holds nobody back.
//
// Task: TASK-0753 AC-01 (S-07, S-09)
func TestAttackBudget(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := slots.NewBudget(8, 20, 5*time.Second, 2)
		take := func(name string, size int64) func() {
			t.Helper()
			start := time.Now()
			leave, err := b.Take(t.Context(), name, size)
			if err != nil || time.Since(start) != 0 {
				t.Fatalf("%d of %s: %v after %s", size, name, err, time.Since(start))
			}
			return leave
		}
		refused := func(what, name string, size int64, after time.Duration) {
			t.Helper()
			start := time.Now()
			_, err := b.Take(t.Context(), name, size)
			p, _ := errors.AsType[*problem.Error](err)
			if p == nil || p.Code != apierrors.RateLimited || p.RetryAfter <= 0 || time.Since(start) != after {
				t.Errorf("%s: %v after %s", what, err, time.Since(start))
			}
		}
		four, three := take("a", 4), take("a", 3)
		refused("more than the part of a name", "a", 2, 5*time.Second)
		one := take("a", 1)
		all := take("b", 100) // counts as the whole part of b
		refused("a byte more of b", "b", 1, 5*time.Second)
		rest := take("c", 3)
		refused("more than the panel has", "c", 2, 5*time.Second)
		last := take("d", 1)
		refused("the panel is full", "e", 1, 5*time.Second)

		// Two of a wait, the next one does not. The first needs more than becomes
		// free, the second does not wait for it.
		got, end := make(chan int64, 2), make(chan struct{})
		for _, size := range []int64{5, 3} {
			go func() {
				leave, err := b.Take(t.Context(), "a", size)
				if err != nil {
					t.Errorf("%d: %v", size, err)
					return
				}
				got <- size
				<-end
				leave()
			}()
			synctest.Wait()
		}
		refused("a third one that waits", "a", 1, 0)
		three()
		three() // twice frees them once
		synctest.Wait()
		if len(got) != 1 || <-got != 3 {
			t.Error("the bytes that are free went to nobody")
		}
		end <- struct{}{}
		four()
		synctest.Wait()
		if len(got) != 1 {
			t.Error("the first one still waits")
		}
		close(end)
		synctest.Wait()

		cause := errors.New("gone")
		ctx, cancel := context.WithCancelCause(t.Context())
		go func() { synctest.Sleep(time.Second); cancel(cause) }()
		if _, err := b.Take(ctx, "b", 1); !errors.Is(err, cause) {
			t.Errorf("a request that ends: %v", err)
		}
		for _, leave := range []func(){one, all, rest, last} {
			leave()
		}
		if b.Names() != 0 {
			t.Errorf("%d names are left", b.Names())
		}
		for _, name := range []string{"a", "b"} { // nothing is lost
			defer take(name, 8)()
		}
		defer take("c", 4)()
	})
}
