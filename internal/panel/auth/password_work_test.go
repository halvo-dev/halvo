package auth

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"

	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/shared/secret"
)

// TASK-0185 AC-01, AC-03: hashes and verifications share a bounded queue;
// cancellation while IDKey is running must not release its slot early.
func TestPasswordWorkBoundAndCancellation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		work := newPasswordWork(2, 3)
		var running, peak atomic.Int32
		barrier := make(chan struct{})
		var wg sync.WaitGroup
		for range 5 {
			wg.Go(func() {
				release, err := work.acquire(t.Context())
				if err != nil {
					t.Error(err)
					return
				}
				defer release()
				n := running.Add(1)
				for old := peak.Load(); n > old; old = peak.Load() {
					if peak.CompareAndSwap(old, n) {
						break
					}
				}
				<-barrier
				running.Add(-1)
			})
		}
		synctest.Wait()
		if running.Load() != 2 {
			t.Fatalf("running = %d, want 2", running.Load())
		}
		_, err := work.acquire(t.Context())
		var pe *problem.Error
		if !errors.As(err, &pe) || pe.Code != apierrors.RateLimited || pe.RetryAfter <= 0 {
			t.Fatalf("overflow: %v", err)
		}
		close(barrier)
		wg.Wait()
		if peak.Load() != 2 {
			t.Fatalf("peak = %d", peak.Load())
		}

		work = newPasswordWork(1, 1)
		release, err := work.acquire(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan error, 1)
		go func() { _, err := work.acquire(ctx); done <- err }()
		synctest.Wait()
		cancel()
		if err := <-done; !errors.Is(err, context.Canceled) {
			t.Fatalf("waiting cancellation: %v", err)
		}
		if len(work.active) != 1 {
			t.Fatal("cancellation released another request's slot")
		}
		release()
		if len(work.requests) != 0 || len(work.active) != 0 {
			t.Fatal("admission leaked")
		}
	})
}

type blockingPasswordHasher struct {
	started chan struct{}
	finish  chan struct{}
}

func (h blockingPasswordHasher) Hash(secret.Secret) (string, error) {
	close(h.started)
	<-h.finish
	return "hash", nil
}

func (h blockingPasswordHasher) Verify(secret.Secret, string) (bool, error) { return false, nil }

func TestPasswordWorkHoldsCanceledHash(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		work := newPasswordWork(1, 0)
		h := blockingPasswordHasher{started: make(chan struct{}), finish: make(chan struct{})}
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan struct{})
		go func() { _, _ = work.hash(ctx, h, secret.New("password")); close(done) }()
		<-h.started
		cancel()
		synctest.Wait()
		if len(work.active) != 1 {
			t.Fatal("running hash lost its slot on cancellation")
		}
		if _, err := work.acquire(t.Context()); err == nil {
			t.Fatal("admitted work before hash returned")
		}
		close(h.finish)
		<-done
		if len(work.active) != 0 {
			t.Fatal("hash slot leaked")
		}
		if _, err := work.hash(ctx, h, secret.New("password")); !errors.Is(err, context.Canceled) {
			t.Fatalf("already canceled hash: %v", err)
		}
	})
}

// TASK-0185 AC-01, AC-03 (review F4, F6): initialization needs only a
// hash slot; cancellation while waiting for DB admission frees all gates.
func TestPasswordWorkStartupAndDatabaseCancellation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		work := newPasswordWork(1, 0)
		release, err := work.reserve(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		h := blockingPasswordHasher{started: make(chan struct{}), finish: make(chan struct{})}
		done := make(chan error, 1)
		go func() { _, err := work.startupHash(t.Context(), h, secret.New("dummy")); done <- err }()
		<-h.started
		if len(work.active) != 1 || len(work.requests) != 1 {
			t.Fatal("startup admission changed request capacity")
		}
		close(h.finish)
		if err := <-done; err != nil {
			t.Fatal(err)
		}
		release()

		attempts := newPasswordAttempts()
		var releases []func()
		for range cap(attempts.database) {
			release, err := attempts.activateDatabase(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			releases = append(releases, release)
		}
		ctx, cancel := context.WithCancel(t.Context())
		go func() {
			release, err := attempts.reserveAttempt(ctx, []byte("source"))
			if err == nil {
				_, err = attempts.activateDatabase(ctx)
				release()
			}
			done <- err
		}()
		synctest.Wait()
		if len(attempts.sources) != 1 || len(attempts.requests) != 1 {
			t.Fatal("waiting attempt did not reserve capacity")
		}
		cancel()
		if err := <-done; !errors.Is(err, context.Canceled) {
			t.Fatalf("DB admission cancellation: %v", err)
		}
		for _, release := range releases {
			release()
		}
		if len(attempts.sources) != 0 || len(attempts.requests) != 0 || len(attempts.database) != 0 || len(work.active) != 0 {
			t.Fatal("cancellation leaked admission resources")
		}
	})
}

// Independent panel Services admit the same source separately but their
// password writers retain the process-wide CPU/memory bound.
func TestPasswordWorkIndependentServicesShareHashBound(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// synctest can observe semaphore waits only on bubble-owned channels.
		// Keep the production capacities and restore the idle singleton.
		original := passwordWork
		passwordWork = newPasswordWork(cap(original.active), cap(original.requests)-cap(original.active))
		defer func() { passwordWork = original }()
		finish := make(chan struct{})
		h := &sharedServiceHasher{finish: finish}
		services := []*Service{
			{hasher: h, passwordAttempts: newPasswordAttempts()},
			{hasher: h, passwordAttempts: newPasswordAttempts()},
		}
		for _, svc := range services {
			release, err := svc.passwordAttempts.reserveAttempt(t.Context(), []byte("same source"))
			if err != nil {
				t.Fatal(err)
			}
			defer release()
		}
		var wg sync.WaitGroup
		for i := range 8 {
			wg.Go(func() {
				if _, err := services[i%2].hashPassword(t.Context(), secret.New("password")); err != nil {
					t.Error(err)
				}
			})
		}
		synctest.Wait()
		if h.running.Load() != 4 || len(passwordWork.requests) != 8 {
			t.Fatalf("running=%d requests=%d", h.running.Load(), len(passwordWork.requests))
		}
		close(finish)
		wg.Wait()
		if h.peak.Load() != 4 || len(passwordWork.requests) != 0 {
			t.Fatalf("peak=%d requests=%d", h.peak.Load(), len(passwordWork.requests))
		}
	})
}

type sharedServiceHasher struct {
	finish  chan struct{}
	running atomic.Int32
	peak    atomic.Int32
}

func (h *sharedServiceHasher) Hash(secret.Secret) (string, error) {
	n := h.running.Add(1)
	for old := h.peak.Load(); n > old; old = h.peak.Load() {
		if h.peak.CompareAndSwap(old, n) {
			break
		}
	}
	<-h.finish
	h.running.Add(-1)
	return "hash", nil
}
func (*sharedServiceHasher) Verify(secret.Secret, string) (bool, error) { return false, nil }
