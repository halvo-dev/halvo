package server

import (
	"context"
	"errors"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/datadir"
	"github.com/halvo/halvo/internal/daemon/store"
)

// asyncImages and asyncStorage make the start phases asynchronous as in the
// daemon (pulling and configuring run outside the actor).
type asyncImages struct {
	mu    sync.Mutex
	pulls int
}

func (i *asyncImages) Ensure(_ context.Context, _, ref string) (string, string, error) {
	i.mu.Lock()
	i.pulls++
	i.mu.Unlock()
	return ref, "", nil
}

type asyncStorage struct {
	mu       sync.Mutex
	prepares int
	// hang blocks Prepare without honoring its context until released;
	// with honorCtx it also ends with its context (a daemon stop).
	hang     chan struct{}
	honorCtx bool
}

func (s *asyncStorage) Prepare(ctx context.Context, _ string, _ int64) error {
	s.mu.Lock()
	s.prepares++
	hang, honor := s.hang, s.honorCtx
	s.mu.Unlock()
	if hang != nil && honor {
		select {
		case <-hang:
		case <-ctx.Done():
			return ctx.Err()
		}
	} else if hang != nil {
		<-hang
	}
	return nil
}
func (*asyncStorage) Blocked(string) datadir.Failure { return "" }

func newAsyncHarness(t *testing.T) (*harness, *asyncImages, *asyncStorage) {
	t.Helper()
	h := newHarness(t, true)
	h.m.Close()
	images, storage := &asyncImages{}, &asyncStorage{}
	h.o.Egg.Images, h.o.Egg.Storage = images, storage
	m, err := New(context.Background(), h.o)
	if err != nil {
		t.Fatal(err)
	}
	h.m = m
	return h, images, storage
}

// Regression (TASK-0046 E2E, AC-36): a restart of a running server whose
// generation is newer than its container stops it, applies the new spec
// through the asynchronous start phases (pulling, configuring) and starts
// it; the result carries the StartOutcome. Before the fix the completions
// of the restart's start phases were dropped and the restart hung.
func TestRestartNewerGenerationRunsAsyncStartPhases(t *testing.T) {
	for _, bump := range []bool{true, false} {
		synctest.Test(t, func(t *testing.T) {
			h, images, storage := newAsyncHarness(t)
			defer h.close()
			h.running(t)
			pulls := images.pulls
			gen := uint64(1)
			if bump {
				gen = 2
				h.spec.Generation = 2
				h.spec.Environment["HALVO_TEST_GREETING"] = "Halvo test server" // same banner, new generation
			}
			r := h.do(t, "restart", gen)
			want(t, r, "done", "")
			if h.state(t) != daemonv1.ServerState_SERVER_STATE_RUNNING || h.rt.starts != 2 || h.rt.stops != 1 {
				t.Fatal("restart", h.state(t), h.rt.starts, h.rt.stops)
			}
			if images.pulls != pulls+1 || storage.prepares < 2 {
				t.Fatal("the start part skipped its phases", images.pulls-pulls, storage.prepares)
			}
			if r.Result().GetStart().GetApplied() == nil || r.Result().GetStart().GetAppliedPortSet() == nil {
				t.Fatal("no StartOutcome", r.Result())
			}
			servers, _ := h.s.Servers(context.Background())
			if spec, _ := servers[0].ServerSpec(); spec.GetGeneration() != gen {
				t.Fatal("generation", spec.GetGeneration(), gen)
			}
		})
	}
}

// Regression: a crash inside the restart's start part (journaled at
// pulling) resumes after a daemon restart and ends running.
func TestRestartCrashInStartPhaseResumes(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h, _, _ := newAsyncHarness(t)
		defer h.close()
		h.running(t)
		h.spec.Generation = 2
		h.m.options.Hook = func(p string, c *store.Command) error {
			if p == "before:configuring" && c.Action == "restart" {
				return ErrCrash
			}
			return nil
		}
		c := lifecycleCommand(h.spec.GetServerId(), "restart", 2)
		if _, err := h.m.Submit(context.Background(), c); err != nil {
			t.Fatal(err)
		}
		if err := <-h.m.Errors; !errors.Is(err, ErrCrash) {
			t.Fatal(err)
		}
		h.m.Close()
		before := h.result(t, c)
		if before.Phase != "pulling" || before.StoppedAt.IsZero() {
			t.Fatal("journal after the crash", before.Phase, before.StoppedAt)
		}
		h.o.Hook = nil
		m, err := New(context.Background(), h.o)
		if err != nil {
			t.Fatal(err)
		}
		h.m = m
		synctest.Wait()
		after := h.result(t, c)
		want(t, after, "done", "")
		if !after.ExecutionDeadline.Equal(before.ExecutionDeadline) || !after.StartDeadline.Equal(before.StartDeadline) || !after.KillDeadline.Equal(before.KillDeadline) {
			t.Fatal("a deadline moved across the crash")
		}
		if h.state(t) != daemonv1.ServerState_SERVER_STATE_RUNNING || after.Result().GetStart() == nil {
			t.Fatal("resumed restart", h.state(t), after.Result())
		}
	})
}

// D50: a restart whose start part hangs before its container exists fails
// start_timeout by its execution deadline (at the earlier start_deadline,
// R3) instead of staying accepted.
func TestRestartHangFailsAtExecutionDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h, _, storage := newAsyncHarness(t)
		defer h.close()
		h.running(t)
		hang := make(chan struct{})
		storage.mu.Lock()
		storage.hang = hang
		storage.mu.Unlock()
		defer close(hang)
		r := h.do(t, "restart", 1)
		if r.Phase != "configuring" {
			t.Fatal("not hanging in configuring", r.Phase)
		}
		synctest.Sleep(time.Until(r.ExecutionDeadline) + time.Second)
		got, err := h.s.Command(context.Background(), r.ID)
		if err != nil {
			t.Fatal(err)
		}
		want(t, got, "done", "start_timeout")
		if h.state(t) != daemonv1.ServerState_SERVER_STATE_OFFLINE {
			t.Fatal("state", h.state(t))
		}
	})
}

// Codex review R3 (regression): a restart paused in configuring ends at its
// persisted start_deadline, not at the later execution deadline.
func TestRestartStartPartEndsAtStartDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h, _, storage := newAsyncHarness(t)
		defer h.close()
		h.running(t)
		hang := make(chan struct{})
		defer close(hang)
		storage.mu.Lock()
		storage.hang = hang
		storage.mu.Unlock()
		c := h.do(t, "restart", 1)
		synctest.Sleep(time.Until(c.StartDeadline) + time.Second)
		got, err := h.s.Command(context.Background(), c.ID)
		if err != nil {
			t.Fatal(err)
		}
		if got.Phase != "done" {
			t.Fatalf("restart still %s after persisted start_deadline; execution_deadline remains %s away", got.Phase, time.Until(got.ExecutionDeadline))
		}
	})
}

// R3 across a crash: a restart journaled in configuring whose daemon stops
// resumes after its start_deadline passed and fails start_timeout at once;
// both absolute deadlines are unchanged.
func TestRestartStartDeadlineAcrossCrash(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h, _, storage := newAsyncHarness(t)
		defer h.close()
		h.running(t)
		hang := make(chan struct{})
		defer close(hang)
		storage.mu.Lock()
		storage.hang, storage.honorCtx = hang, true
		storage.mu.Unlock()
		before := h.do(t, "restart", 1)
		if before.Phase != "configuring" || before.StartDeadline.IsZero() {
			t.Fatal("restart not paused in configuring", before.Phase)
		}
		h.m.Close()
		synctest.Sleep(time.Until(before.StartDeadline) + time.Second)
		m, err := New(context.Background(), h.o)
		if err != nil {
			t.Fatal(err)
		}
		h.m = m
		synctest.Wait()
		after, err := h.s.Command(context.Background(), before.ID)
		if err != nil {
			t.Fatal(err)
		}
		want(t, after, "done", "start_timeout")
		if !after.StartDeadline.Equal(before.StartDeadline) || !after.ExecutionDeadline.Equal(before.ExecutionDeadline) {
			t.Fatal("a deadline moved")
		}
	})
}
