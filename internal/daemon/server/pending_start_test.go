package server

import (
	"context"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/activity"
	"github.com/halvo/halvo/internal/daemon/runtime"
	"github.com/halvo/halvo/internal/daemon/store"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"
)

const (
	afterCrash       = daemonv1.PendingStartReason_PENDING_START_REASON_CRASH_BACKOFF
	afterHostRestart = daemonv1.PendingStartReason_PENDING_START_REASON_HOST_RESTART
)

// waitsFor builds the waiting start of a report; a zero time is none.
func waitsFor(reason daemonv1.PendingStartReason, at time.Time) *daemonv1.PendingStart {
	p := &daemonv1.PendingStart{Reason: reason}
	if !at.IsZero() {
		p.NextAttemptAt = timestamppb.New(at)
	}
	return p
}

// wantPending compares the waiting start that the daemon reports for a server,
// after a connect and as a change.
func wantPending(t *testing.T, m *Manager, when, id string, want *daemonv1.PendingStart) {
	t.Helper()
	synctest.Wait()
	for _, r := range m.ServerRuntime(true) {
		if r.GetServerId() != id {
			continue
		}
		if got := r.GetPendingStart(); !proto.Equal(got, want) {
			t.Fatalf("%s: waiting start %v, want %v", when, got, want)
		}
		return
	}
	t.Fatalf("%s: no report", when)
}

// The restart after a crash is reported with its time while it waits, also by
// the next daemon, and no longer once it ran, was canceled or was replaced.
//
// Task: TASK-0653 AC-01
func TestPendingStartAfterACrash(t *testing.T) {
	for _, action := range []string{"wait", "daemon restart", "stop", "kill", "start"} {
		t.Run(action, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				h := crashHarness(t, crashPolicyOf(0, 0))
				defer h.close()
				id := h.spec.GetServerId()
				h.send(t, "create")
				h.send(t, "start")
				wantPending(t, h.m, "running", id, nil)
				h.crash(t, 1)
				synctest.Sleep(time.Second)
				h.crash(t, 1)
				due := time.Now().Add(2 * time.Second)
				if changed := h.m.ServerRuntime(false); len(changed) != 1 || !proto.Equal(changed[0].GetPendingStart(), waitsFor(afterCrash, due)) {
					t.Fatalf("changed reports %v", changed)
				}
				synctest.Sleep(time.Second)
				switch action {
				case "wait":
				case "daemon restart":
					h.restartDaemon(t)
				default:
					if got := h.do(t, action, 1); got.Phase != "done" || got.ErrorCode != "" {
						t.Fatalf("%+v", got)
					}
					wantPending(t, h.m, action, id, nil)
				}
				if action == "wait" || action == "daemon restart" {
					wantPending(t, h.m, action, id, waitsFor(afterCrash, due))
				}
				synctest.Sleep(time.Minute)
				wantPending(t, h.m, "in the end", id, nil)
			})
		})
	}
}

// While the restart pulls its image the server is still offline and a stop
// still cancels it, but there is no time to wait for. A restart that fails is
// over.
//
// Task: TASK-0653 AC-01
func TestPendingStartEndsWithARefusedCrashStart(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		e := newEggHarness(t, true)
		defer e.close()
		id := e.spec.GetServerId()
		e.spec.CrashPolicy = crashPolicyOf(0, 0)
		e.installed(t)
		e.send(t, "start")
		e.images.mu.Lock()
		e.images.delay, e.images.fail = 10*time.Second, runtime.Failure("image_pull_failed")
		e.images.mu.Unlock()
		e.crash(t, 1)
		wantPending(t, e.m, "backoff", id, waitsFor(afterCrash, time.Now().Add(time.Second)))
		synctest.Sleep(2 * time.Second)
		wantPending(t, e.m, "pulling", id, waitsFor(afterCrash, time.Time{}))
		synctest.Sleep(time.Minute)
		if e.state(t) != daemonv1.ServerState_SERVER_STATE_OFFLINE {
			t.Fatalf("setup: the start did not fail: %v", e.state(t))
		}
		wantPending(t, e.m, "refused", id, nil)
	})
}

// A start that somebody asked for is not reported while it pulls its image,
// also after a crash that the daemon does not restart.
//
// Task: TASK-0653 AC-01
func TestManualStartIsNoPendingStart(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		e := newEggHarness(t, true)
		defer e.close()
		id := e.spec.GetServerId()
		e.spec.CrashPolicy = crashPolicyOf(60, 0)
		e.installed(t)
		e.send(t, "start")
		e.crash(t, 1) // starts again at once
		if got := e.crash(t, 1); got != activity.DecisionCrashLocked {
			t.Fatalf("setup: the second crash is %s", got)
		}
		wantPending(t, e.m, "locked", id, nil)
		e.images.mu.Lock()
		e.images.delay = 10 * time.Second
		e.images.mu.Unlock()
		e.submit(t, command(id, "start"))
		synctest.Sleep(5 * time.Second)
		open := slices.DeleteFunc(e.openCommands(t), func(c *store.Command) bool { return c.Phase == "done" })
		if len(open) != 1 || isCrashStart(open[0]) || e.state(t) != daemonv1.ServerState_SERVER_STATE_OFFLINE {
			t.Fatalf("setup: %d open, the server is %v", len(open), e.state(t))
		}
		wantPending(t, e.m, "pulling", id, nil)
		synctest.Sleep(time.Minute)
		wantPending(t, e.m, "running", id, nil)
	})
}

// Once the process of the restart exists nothing waits any more, although the
// start is not finished before the server says that it is up.
//
// Task: TASK-0653 AC-01
func TestPendingStartEndsWithTheProcess(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := crashHarness(t, crashPolicyOf(0, 0))
		defer h.close()
		id := h.spec.GetServerId()
		h.send(t, "create")
		h.send(t, "start")
		h.rt.mu.Lock()
		h.rt.ready = false
		h.rt.mu.Unlock()
		h.crash(t, 1)
		synctest.Sleep(2 * time.Second)
		if h.state(t) != daemonv1.ServerState_SERVER_STATE_STARTING {
			t.Fatalf("setup: the server is %v", h.state(t))
		}
		wantPending(t, h.m, "starting", id, nil)
	})
}

// The start after a host restart is reported for as long as it waits: without a
// time until the panel's settings are here, then with its place in the row. It
// ends with the running server, a stop, a kill or a refusal, and a daemon
// restart keeps it.
//
// Task: TASK-0653 AC-01
func TestPendingStartAfterAHostRestart(t *testing.T) {
	for _, action := range []string{"wait", "daemon restart", "stop", "kill", "refused"} {
		t.Run(action, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				b := newBootHarness(t, 2)
				defer b.close()
				for _, id := range b.order {
					submitNode(t, b.harness, id, "create")
					submitNode(t, b.harness, id, "start")
				}
				b.restartHost(t, secondBoot)
				synctest.Sleep(time.Hour)
				for _, id := range b.order {
					wantPending(t, b.m, "without the panel", id, waitsFor(afterHostRestart, time.Time{}))
				}
				id := b.order[0]
				switch action {
				case "daemon restart":
					b.m.Close()
					b.start(t)
					wantPending(t, b.m, action, id, waitsFor(afterHostRestart, time.Time{}))
				case "stop", "kill":
					if _, err := b.m.Submit(context.Background(), lifecycleCommand(id, action, 1)); err != nil {
						t.Fatal(err)
					}
					wantPending(t, b.m, action, id, nil)
				case "refused":
					b.o.Admission.Free = func(context.Context) (uint64, error) { return 1, nil }
					b.o.Admission.Release(id)
				}
				b.net.down.Store(false)
				synctest.Sleep(bootStartRetry)
				if action == "wait" {
					now := 0
					for _, id := range b.order {
						for _, r := range b.m.ServerRuntime(true) {
							if p := r.GetPendingStart(); r.GetServerId() == id && p != nil {
								if d := time.Until(p.GetNextAttemptAt().AsTime()); p.GetReason() != afterHostRestart || d <= 0 || d > BootStartInterval {
									t.Errorf("in the row: %v, due in %v", p, d)
								}
								now++
							}
						}
					}
					if now != 1 {
						t.Errorf("%d servers wait in the row, want 1", now)
					}
				}
				synctest.Sleep(time.Hour)
				for _, id := range b.order {
					wantPending(t, b.m, "in the end", id, nil)
				}
				want := daemonv1.ServerState_SERVER_STATE_RUNNING
				if action != "wait" && action != "daemon restart" {
					want = daemonv1.ServerState_SERVER_STATE_OFFLINE
				}
				if got := b.record(t, id).State; got != want {
					t.Errorf("the server is %v, want %v", got, want)
				}
			})
		})
	}
}
