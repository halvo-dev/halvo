package server

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/halvo/halvo/internal/daemon/runtime"
)

func TestBlockedInputIsBoundedDropsExpiredLinesAndPrioritizesStop(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var calls atomic.Int32
		writer := newInputWriter(context.Background(), func(ctx context.Context, line string) error { calls.Add(1); <-ctx.Done(); return ctx.Err() }, func() error { return nil })
		defer writer.close()
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		first := make(chan error, 1)
		go func() { first <- writer.console(ctx, "blocked") }()
		synctest.Wait()
		stale, drop := context.WithCancel(context.Background())
		drop()
		if err := writer.console(stale, "stale"); !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
		expired := make(chan error, 8)
		for i := 0; i < 8; i++ {
			go func() { expired <- writer.console(ctx, "queued") }()
		}
		synctest.Wait()
		if err := writer.console(context.Background(), "overflow"); !errors.Is(err, runtime.Failure("rate_limited")) {
			t.Fatal("queue must reject immediately", err)
		}
		stopped := make(chan error, 1)
		if err := writer.control(func(context.Context) error { stopped <- nil; return nil }, func(error) {}); err != nil {
			t.Fatal(err)
		}
		if err := <-stopped; err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		synctest.Sleep(time.Second)
		if calls.Load() != 1 {
			t.Fatal("stale input was written", calls.Load())
		}
		if err := <-first; err == nil {
			t.Fatal("blocked write succeeded")
		}
		for i := 0; i < 8; i++ {
			if err := <-expired; err == nil {
				t.Fatal("expired input succeeded")
			}
		}
	})
}

func TestExpiredQueuedInputIsDroppedWithoutDisablingHealthyWriter(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var calls atomic.Int32
		release := make(chan struct{})
		writer := newInputWriter(context.Background(), func(ctx context.Context, line string) error {
			calls.Add(1)
			if line == "first" {
				select {
				case <-release:
				case <-ctx.Done():
					return ctx.Err()
				}
			}
			return nil
		}, func() error { return nil })
		defer writer.close()
		first := make(chan error, 1)
		go func() { first <- writer.console(context.Background(), "first") }()
		synctest.Wait()
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		expired := make(chan error, 1)
		go func() { expired <- writer.console(ctx, "expired") }()
		synctest.Wait()
		synctest.Sleep(time.Second)
		if err := <-expired; !errors.Is(err, context.DeadlineExceeded) {
			t.Fatal(err)
		}
		close(release)
		if err := <-first; err != nil {
			t.Fatal(err)
		}
		if err := writer.console(context.Background(), "fresh"); err != nil {
			t.Fatal(err)
		}
		if calls.Load() != 2 {
			t.Fatal("expired queued line reached stdin", calls.Load())
		}
	})
}

func TestConsoleCommandBudgetIsSharedByAllCallersOfServer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, true)
		defer h.close()
		h.send(t, "create")
		h.send(t, "start")
		for range 8 {
			if err := h.m.Input(context.Background(), h.spec.GetServerId(), "hello"); err != nil {
				t.Fatal(err)
			}
		}
		if err := h.m.Input(context.Background(), h.spec.GetServerId(), "over budget"); !errors.Is(err, runtime.Failure("rate_limited")) {
			t.Fatal("server command budget was not enforced", err)
		}
		synctest.Sleep(200 * time.Millisecond)
		if err := h.m.Input(context.Background(), h.spec.GetServerId(), "refilled"); err != nil {
			t.Fatal("server command budget did not refill", err)
		}
	})
}

func TestStdinTimeoutDoesNotDisableLaterCommands(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var closed atomic.Int32
		writer := newInputWriter(context.Background(), func(ctx context.Context, line string) error {
			if line == "blocked" {
				<-ctx.Done()
				return ctx.Err()
			}
			return nil
		}, func() error { closed.Add(1); return nil })
		defer writer.close()
		if err := writer.console(context.Background(), "blocked"); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatal(err)
		}
		if err := writer.console(context.Background(), "fresh"); err != nil {
			t.Fatal("writer did not recover", err)
		}
		if closed.Load() != 0 {
			t.Fatal("timeout closed healthy stdin")
		}
	})
}
