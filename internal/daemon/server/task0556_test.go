package server

import (
	"context"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/activity"
	"github.com/halvo/halvo/internal/daemon/runtime"
	"google.golang.org/protobuf/proto"
)

const (
	starting = daemonv1.ServerState_SERVER_STATE_STARTING
	running  = daemonv1.ServerState_SERVER_STATE_RUNNING
	offline  = daemonv1.ServerState_SERVER_STATE_OFFLINE
	stopping = daemonv1.ServerState_SERVER_STATE_STOPPING
	overdue  = "[halvo] no started line after 30 s"
)

// startedHook counts the calls of ResourceOptions.Started. It restarts the
// daemon.
func (h *harness) startedHook(t *testing.T) *int {
	t.Helper()
	calls := new(int)
	h.o.Resources.Started = func(string) { *calls++ }
	h.restartDaemon(t)
	return calls
}

// overdueLines counts the daemon's console line about a slow start. No other
// line may look like it.
func overdueLines(t *testing.T, h *harness) (n int) {
	t.Helper()
	for _, line := range tail(t, h.m, h.spec.GetServerId()) {
		if line == overdue {
			n++
		} else if strings.HasPrefix(line, "[halvo]") {
			t.Errorf("console line %q", line)
		}
	}
	return n
}

func (h *harness) wantStart(t *testing.T, c *daemonv1.Command, phase, code string) {
	t.Helper()
	if got := h.result(t, c); got.Phase != phase || got.ErrorCode != code {
		t.Fatalf("command %s %q, want %s %q", got.Phase, got.ErrorCode, phase, code)
	}
}

func (h *harness) wantState(t *testing.T, want daemonv1.ServerState) {
	t.Helper()
	if got := h.state(t); got != want {
		t.Fatalf("state %v, want %v", got, want)
	}
}

// A server that prints no started line within its start timeout is not stopped.
// Its start succeeds at the deadline, the console says why it is still starting,
// and the line that arrives later makes it running.
//
// Task: TASK-0556 AC-01
func TestSlowStartIsNotStopped(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, false)
		defer h.close()
		calls := h.startedHook(t)
		h.send(t, "create")
		c := h.send(t, "start")
		deadline := h.result(t, c).StartDeadline
		synctest.Sleep(time.Until(deadline) - time.Millisecond)
		h.wantStart(t, c, "waiting_ready", "")
		if n := overdueLines(t, h); n != 0 {
			t.Fatalf("%d lines before the deadline", n)
		}
		synctest.Sleep(time.Millisecond)
		h.wantStart(t, c, "done", "")
		if got := h.result(t, c); !got.CompletedAt.Equal(deadline) || !got.ReadyAt.IsZero() || got.ContainerID == "" {
			t.Fatalf("start at its deadline: %+v", got)
		}
		synctest.Sleep(24 * time.Hour)
		h.wantState(t, starting)
		if n := overdueLines(t, h); n != 1 || h.rt.count(&h.rt.stops) != 0 || h.rt.count(&h.rt.kills) != 0 || *calls != 0 {
			t.Fatalf("%d lines, %d stops, %d kills, %d started calls", n, h.rt.stops, h.rt.kills, *calls)
		}
		// Another start has nothing to wait for.
		second := h.send(t, "start")
		h.wantStart(t, second, "done", "")
		if n := overdueLines(t, h); n != 1 || h.rt.count(&h.rt.starts) != 1 {
			t.Fatalf("%d lines, %d starts after a second start", n, h.rt.starts)
		}
		h.rt.emit("Halvo test server ready")
		synctest.Wait()
		h.wantState(t, running)
		if h.serverRecord(t).ReadyAt.IsZero() || *calls != 1 {
			t.Fatalf("%d started calls, record %+v", *calls, h.serverRecord(t))
		}
		// The next start has its own deadline and its own line.
		h.send(t, "stop")
		h.wantState(t, offline)
		c = h.send(t, "start")
		synctest.Sleep(29 * time.Second)
		h.wantStart(t, c, "waiting_ready", "")
		synctest.Sleep(time.Second)
		h.wantStart(t, c, "done", "")
		if n := overdueLines(t, h); n != 2 {
			t.Fatalf("%d lines after two slow starts", n)
		}
	})
}

// The start part of a restart ends like a start.
//
// Task: TASK-0556 AC-01
func TestSlowRestartIsNotStopped(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, true)
		defer h.close()
		h.send(t, "create")
		h.send(t, "start")
		h.wantState(t, running)
		h.rt.mu.Lock()
		h.rt.ready = false
		h.rt.mu.Unlock()
		c := h.submit(t, lifecycleCommand(h.spec.GetServerId(), "restart", 1))
		h.wantStart(t, c, "waiting_ready", "")
		synctest.Sleep(time.Hour)
		h.wantStart(t, c, "done", "")
		h.wantState(t, starting)
		if n := overdueLines(t, h); n != 1 || h.rt.count(&h.rt.stops) != 1 || h.rt.count(&h.rt.kills) != 0 {
			t.Fatalf("%d lines, %d stops, %d kills", n, h.rt.stops, h.rt.kills)
		}
		h.rt.emit("Halvo test server ready")
		synctest.Wait()
		h.wantState(t, running)
	})
}

// An exit before the deadline fails the start as before; an exit after it is
// the exit of a server that was up.
//
// Task: TASK-0556 AC-01
func TestSlowStartThatExits(t *testing.T) {
	for name, tc := range map[string]struct {
		after time.Duration
		code  string
		lines int
	}{
		"before the deadline": {29 * time.Second, "process_exited", 0},
		"after the deadline":  {31 * time.Second, "", 1},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				h := newHarness(t, false)
				defer h.close()
				h.o.Activity = &activity.Recorder{Sink: h.s}
				h.restartDaemon(t)
				h.send(t, "create")
				c := h.send(t, "start")
				synctest.Sleep(tc.after)
				h.rt.exitNow(3)
				synctest.Wait()
				h.wantStart(t, c, "done", tc.code)
				if n := overdueLines(t, h); n != tc.lines {
					t.Fatalf("%d lines, want %d", n, tc.lines)
				}
				// The crash policy restarts it in both cases.
				if got := decisions(t, h); !slices.Equal(got, []string{activity.DecisionRestarted}) || h.rt.count(&h.rt.starts) != 2 {
					t.Fatalf("decisions %v, %d starts", got, h.rt.starts)
				}
			})
		})
	}
}

// lateWait reports the exit of a container only when released, as Docker can
// after the container already counts as stopped.
type lateWait struct {
	*fakeRuntime
	release chan struct{}
	// meanwhile runs once, while the daemon looks for the container.
	meanwhile atomic.Pointer[func()]
}

func (l *lateWait) Find(ctx context.Context, id string) (*runtime.Container, error) {
	if f := l.meanwhile.Swap(nil); f != nil {
		(*f)()
	}
	return l.fakeRuntime.Find(ctx, id)
}

func (l *lateWait) Wait(ctx context.Context, id string) (int32, error) {
	code, err := l.fakeRuntime.Wait(ctx, id)
	select {
	case <-l.release:
		return code, err
	case <-ctx.Done():
		return 0, ctx.Err()
	}
}

// The container ended before the deadline, but the exit is not reported yet:
// the start still fails, and the late report does not hit the restart after it,
// not even when it comes while the daemon looks.
//
// Task: TASK-0556 AC-01
func TestStartDeadlineOfAnExitedContainer(t *testing.T) {
	for _, name := range []string{"stopped", "removed", "reported while the daemon looks"} {
		t.Run(name, func(t *testing.T) {
			removed := name == "removed"
			synctest.Test(t, func(t *testing.T) {
				h := newHarness(t, false)
				defer h.close()
				late := &lateWait{fakeRuntime: h.rt, release: make(chan struct{})}
				h.o.Runtime = late
				h.restartDaemon(t)
				// The restart after the crash waits a second, so it is still open.
				h.spec.CrashPolicy = &daemonv1.CrashPolicy{Enabled: true, CleanExitIsCrash: true, LockSeconds: proto.Uint32(0)}
				h.send(t, "create")
				c := h.send(t, "start")
				synctest.Sleep(20 * time.Second)
				h.rt.exitNow(3)
				if removed {
					if err := h.rt.Remove(t.Context(), ""); err != nil {
						t.Fatal(err)
					}
				}
				synctest.Wait()
				h.wantStart(t, c, "waiting_ready", "")
				release := sync.OnceFunc(func() { close(late.release) })
				if name == "reported while the daemon looks" {
					report := func() {
						release()
						<-time.After(time.Millisecond)
					}
					late.meanwhile.Store(&report)
				}
				synctest.Sleep(12 * time.Second)
				h.wantStart(t, c, "done", "process_exited")
				if n := overdueLines(t, h); n != 0 {
					t.Fatalf("%d lines about a server that ended", n)
				}
				release()
				synctest.Wait()
				want, starts := starting, 2
				if removed { // nothing is known about its exit, so it is no crash
					want, starts = offline, 1
				}
				h.wantState(t, want)
				if n := h.rt.count(&h.rt.starts); n != starts {
					t.Fatalf("%d starts, want %d", n, starts)
				}
			})
		})
	}
}

// The daemon restarts while a slow server is starting. The command keeps its
// result, the rebuilt console has the line once, and a started line counts,
// whether it was printed while the daemon was down or after that.
//
// Task: TASK-0556 AC-01
func TestSlowStartAcrossADaemonRestart(t *testing.T) {
	for _, tc := range []struct {
		name         string
		before, down time.Duration
		inDowntime   bool
	}{
		{"after the deadline", time.Hour, time.Minute, false},
		{"after the deadline, line in the downtime", time.Hour, time.Minute, true},
		{"deadline in the downtime", 10 * time.Second, time.Minute, false},
		{"deadline and line in the downtime", 10 * time.Second, time.Minute, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				h := newHarness(t, false)
				defer h.close()
				calls := h.startedHook(t)
				h.send(t, "create")
				c := h.send(t, "start")
				synctest.Sleep(tc.before)
				h.m.Close()
				synctest.Sleep(tc.down)
				if tc.inDowntime {
					h.rt.emit("Halvo test server ready")
				}
				h.restartDaemon(t)
				h.wantStart(t, c, "done", "")
				if !tc.inDowntime {
					h.wantState(t, starting)
					synctest.Sleep(time.Hour)
					if n := overdueLines(t, h); n != 1 {
						t.Fatalf("%d lines", n)
					}
					h.rt.emit("Halvo test server ready")
					synctest.Wait()
				} else if n := overdueLines(t, h); n != 0 {
					t.Fatalf("%d lines about a server that is ready", n)
				}
				h.wantState(t, running)
				if *calls != 1 || h.rt.count(&h.rt.starts) != 1 || h.rt.count(&h.rt.stops) != 0 {
					t.Fatalf("%d started calls, %d starts, %d stops", *calls, h.rt.starts, h.rt.stops)
				}
			})
		})
	}
}

// Every stop method waits for the whole stop timeout and then ends with one
// SIGKILL, also when the daemon restarts in between.
//
// Task: TASK-0556 AC-01
func TestStopEscalatesAfterItsTimeout(t *testing.T) {
	signal := func(s daemonv1.StopSignal) *daemonv1.StopMethod {
		return &daemonv1.StopMethod{Method: &daemonv1.StopMethod_Signal{Signal: s}}
	}
	for name, tc := range map[string]struct {
		stop *daemonv1.StopMethod
		sent []daemonv1.StopSignal
	}{
		// The runtime resolves "unspecified" to the container's own stop signal.
		"native":  {&daemonv1.StopMethod{Method: &daemonv1.StopMethod_Native{Native: &daemonv1.NativeStop{}}}, []daemonv1.StopSignal{daemonv1.StopSignal_STOP_SIGNAL_UNSPECIFIED}},
		"SIGTERM": {signal(daemonv1.StopSignal_STOP_SIGNAL_SIGTERM), []daemonv1.StopSignal{daemonv1.StopSignal_STOP_SIGNAL_SIGTERM}},
		"SIGINT":  {signal(daemonv1.StopSignal_STOP_SIGNAL_SIGINT), []daemonv1.StopSignal{daemonv1.StopSignal_STOP_SIGNAL_SIGINT}},
		"SIGABRT": {signal(daemonv1.StopSignal_STOP_SIGNAL_SIGABRT), []daemonv1.StopSignal{daemonv1.StopSignal_STOP_SIGNAL_SIGABRT}},
		"SIGKILL": {signal(daemonv1.StopSignal_STOP_SIGNAL_SIGKILL), []daemonv1.StopSignal{daemonv1.StopSignal_STOP_SIGNAL_SIGKILL}},
		"command": {testSpec().GetStop(), nil},
	} {
		for _, restart := range []bool{false, true} {
			t.Run(name+map[bool]string{true: ", daemon restart"}[restart], func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					h := newHarness(t, true)
					defer h.close()
					h.spec.Stop, h.spec.StopTimeoutSeconds = proto.CloneOf(tc.stop), 600
					h.send(t, "create")
					h.send(t, "start")
					if err := h.m.Input(t.Context(), h.spec.GetServerId(), "ignore-stop"); err != nil {
						t.Fatal(err)
					}
					began := time.Now()
					c := h.send(t, "stop")
					if restart {
						synctest.Sleep(5 * time.Minute)
						h.restartDaemon(t)
					}
					synctest.Sleep(time.Until(began.Add(600*time.Second - time.Millisecond)))
					h.wantStart(t, c, "stopping", "")
					h.wantState(t, stopping)
					if h.rt.count(&h.rt.kills) != 0 || h.rt.count(&h.rt.stops) != 1 || !slices.Equal(h.rt.signals, tc.sent) {
						t.Fatalf("%d kills, %d stops, signals %v before the timeout", h.rt.kills, h.rt.stops, h.rt.signals)
					}
					synctest.Sleep(time.Millisecond)
					h.wantStart(t, c, "done", "")
					h.wantState(t, offline)
					if h.rt.count(&h.rt.kills) != 1 || h.rt.count(&h.rt.stops) != 1 {
						t.Fatalf("%d kills, %d stops", h.rt.kills, h.rt.stops)
					}
				})
			})
		}
	}
}

// A stop the daemon orders for the disk quota, the disk reserve or the network
// guard kills the server after 30 s at the latest, also when the egg has a
// longer stop timeout or a longer stop is already running. A deadline that is
// already shorter stays.
//
// Task: TASK-0556 AC-01, SPEC-0004 D5
func TestSafetyStopIsBounded(t *testing.T) {
	internal := func(prefix string) func(*testing.T, *harness) {
		return func(t *testing.T, h *harness) {
			if err := h.m.InternalStop(t.Context(), h.spec.GetServerId(), prefix); err != nil {
				t.Fatal(err)
			}
		}
	}
	for name, order := range map[string]func(*testing.T, *harness){
		"disk quota":          internal("internal-stop:disk:"),
		"disk reserve":        internal("internal-stop:reserve:"),
		"macvlan guard":       func(_ *testing.T, h *harness) { h.m.QuarantineNetwork(h.spec.GetServerId()) },
		"network rules fence": func(_ *testing.T, h *harness) { h.m.Quarantine(context.Background()) },
	} {
		for _, tc := range []struct {
			name    string
			timeout uint32
			action  string        // an ordinary stop or restart ...
			open    time.Duration // ... that began this long before
			want    time.Duration
			daemon  bool
		}{
			{name: "long timeout", timeout: 600, want: 30 * time.Second},
			{name: "short timeout", timeout: 10, want: 10 * time.Second},
			{name: "daemon restart", timeout: 600, want: 30 * time.Second, daemon: true},
			{name: "stop is running", timeout: 600, action: "stop", open: 100 * time.Second, want: 30 * time.Second},
			{name: "restart is running", timeout: 600, action: "restart", open: 100 * time.Second, want: 30 * time.Second},
			{name: "stop is running, daemon restart", timeout: 600, action: "stop", open: 100 * time.Second, want: 30 * time.Second, daemon: true},
			{name: "stop ends sooner", timeout: 600, action: "stop", open: 590 * time.Second, want: 10 * time.Second},
		} {
			t.Run(name+", "+tc.name, func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					h := newHarness(t, true)
					defer h.close()
					h.spec.StopTimeoutSeconds = tc.timeout
					h.send(t, "create")
					h.send(t, "start")
					if err := h.m.Input(t.Context(), h.spec.GetServerId(), "ignore-stop"); err != nil {
						t.Fatal(err)
					}
					if tc.action != "" {
						h.submit(t, lifecycleCommand(h.spec.GetServerId(), tc.action, 1))
						synctest.Sleep(tc.open)
					}
					// The monitors find the server, also while it stops.
					if got := h.m.Running(); !slices.Equal(got, []string{h.spec.GetServerId()}) {
						t.Fatalf("running %v", got)
					}
					began := time.Now()
					order(t, h)
					synctest.Sleep(tc.want / 2)
					order(t, h) // the monitors repeat it; that does not extend the time
					if tc.daemon {
						h.restartDaemon(t)
					}
					synctest.Sleep(time.Until(began.Add(tc.want - time.Millisecond)))
					h.wantState(t, stopping)
					if n := h.rt.count(&h.rt.kills); n != 0 {
						t.Fatalf("%d kills before %s", n, tc.want)
					}
					synctest.Sleep(time.Millisecond)
					if kills, stops := h.rt.count(&h.rt.kills), h.rt.count(&h.rt.stops); kills != 1 || stops != 1 {
						t.Fatalf("%d kills, %d stops after %s", kills, stops, tc.want)
					}
				})
			})
		}
	}
}

// Suspension keeps the stop timeout of the egg.
//
// Task: TASK-0556 AC-01, SPEC-0004 D5
func TestSuspensionWaitsForTheStopTimeout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, true)
		defer h.close()
		h.spec.StopTimeoutSeconds = 600
		h.send(t, "create")
		h.send(t, "start")
		if err := h.m.Input(t.Context(), h.spec.GetServerId(), "ignore-stop"); err != nil {
			t.Fatal(err)
		}
		h.spec.Suspended, h.spec.Generation = true, 2
		c := h.submit(t, lifecycleCommand(h.spec.GetServerId(), "start", 2))
		h.wantStart(t, c, "done", "server_suspended")
		synctest.Sleep(600*time.Second - time.Millisecond)
		h.wantState(t, stopping)
		if n := h.rt.count(&h.rt.kills); n != 0 {
			t.Fatalf("%d kills before the stop timeout", n)
		}
		synctest.Sleep(time.Millisecond)
		h.wantState(t, offline)
		if n := h.rt.count(&h.rt.kills); n != 1 {
			t.Fatalf("%d kills", n)
		}
	})
}

// The line about a slow start names the time the container has run. A start
// that lost time before its container ran succeeds at its deadline, and the
// line waits until the number is right.
//
// Task: TASK-0556 AC-01
func TestSlowStartLineCountsFromTheContainer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h, _, storage := newAsyncHarness(t)
		defer h.close()
		h.running(t)
		h.rt.mu.Lock()
		h.rt.ready = false
		h.rt.mu.Unlock()
		hang := make(chan struct{})
		storage.mu.Lock()
		storage.hang = hang
		storage.mu.Unlock()
		c := h.submit(t, lifecycleCommand(h.spec.GetServerId(), "restart", 1))
		synctest.Sleep(25 * time.Second)
		close(hang)
		synctest.Wait()
		h.wantState(t, starting)
		h.wantStart(t, c, "waiting_ready", "")
		synctest.Sleep(5 * time.Second)
		h.wantStart(t, c, "done", "")
		synctest.Sleep(25*time.Second - time.Millisecond)
		if n := overdueLines(t, h); n != 0 {
			t.Fatalf("%d lines before the container has run for 30 s", n)
		}
		synctest.Sleep(time.Millisecond)
		if n := overdueLines(t, h); n != 1 {
			t.Fatalf("%d lines after 30 s", n)
		}
		synctest.Sleep(time.Hour)
		if n := overdueLines(t, h); n != 1 {
			t.Fatalf("%d lines after an hour", n)
		}
		h.wantState(t, starting)
	})
}
