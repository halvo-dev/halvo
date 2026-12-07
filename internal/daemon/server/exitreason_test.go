package server

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/store"
)

func lastEvent(t *testing.T, h *harness) *daemonv1.ServerStateChanged {
	t.Helper()
	events, err := h.s.Events(context.Background(), 0, 1000)
	if err != nil || len(events) == 0 {
		t.Fatal(events, err)
	}
	return events[len(events)-1]
}

// AC-42, D5, D19: a stop by the measurement ends with exit reason
// disk_quota_exceeded, a reserve stop with disk_reserve_reached; a user stop
// stays stopped.
func TestInternalStopExitReasons(t *testing.T) {
	for prefix, want := range map[string]daemonv1.ExitReason{
		"internal-stop:disk:":    daemonv1.ExitReason_EXIT_REASON_DISK_QUOTA_EXCEEDED,
		"internal-stop:reserve:": daemonv1.ExitReason_EXIT_REASON_DISK_RESERVE_REACHED,
	} {
		t.Run(prefix, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				h := newHarness(t, true)
				defer h.close()
				h.send(t, "create")
				h.send(t, "start")
				if err := h.m.InternalStop(context.Background(), h.spec.GetServerId(), prefix); err != nil {
					t.Fatal(err)
				}
				synctest.Wait()
				e := lastEvent(t, h)
				if e.GetState() != daemonv1.ServerState_SERVER_STATE_OFFLINE || e.GetExitReason() != want {
					t.Fatalf("event %v", e)
				}
			})
		})
	}
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, true)
		defer h.close()
		h.send(t, "create")
		h.send(t, "start")
		h.send(t, "stop")
		if e := lastEvent(t, h); e.GetExitReason() != daemonv1.ExitReason_EXIT_REASON_STOPPED {
			t.Fatalf("user stop %v", e)
		}
	})
}

// The stop reason is journaled before the stop: when the daemon crashes
// after the measurement's stop command and the server exits while it is
// down, the restarted daemon still reports disk_quota_exceeded.
func TestDiskStopReasonSurvivesRestart(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, true)
		defer h.close()
		h.send(t, "create")
		h.send(t, "start")
		h.m.options.Hook = func(p string, c *store.Command) error {
			if p == "before:stop" {
				return ErrCrash
			}
			return nil
		}
		if err := h.m.InternalStop(context.Background(), h.spec.GetServerId(), "internal-stop:disk:"); !errors.Is(err, ErrCrash) {
			t.Fatal("no injected crash", err)
		}
		h.m.Close()
		h.rt.exitNow(0) // the server stops while the daemon is down
		synctest.Wait()
		h.o.Hook = nil
		m, err := New(context.Background(), h.o)
		if err != nil {
			t.Fatal(err)
		}
		h.m = m
		synctest.Wait()
		e := lastEvent(t, h)
		if e.GetState() != daemonv1.ServerState_SERVER_STATE_OFFLINE || e.GetExitReason() != daemonv1.ExitReason_EXIT_REASON_DISK_QUOTA_EXCEEDED {
			t.Fatalf("after restart %v", e)
		}
	})
}
