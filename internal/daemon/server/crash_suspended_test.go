package server

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"connectrpc.com/connect/v2"
	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/activity"
	"github.com/halvo/halvo/internal/daemon/runtime"
	"google.golang.org/protobuf/proto"
)

// panelAnswer is what the panel answers when the daemon asks for a spec.
type panelAnswer struct {
	mu        sync.Mutex
	err       error
	delay     time.Duration
	suspended bool
	changes   uint64
}

// answers lets p answer the daemon of h.
func (h *harness) answers(t *testing.T) *panelAnswer {
	t.Helper()
	p, get := &panelAnswer{}, h.o.GetSpec
	h.o.GetSpec = func(ctx context.Context, id string) (*daemonv1.ServerSpec, error) {
		p.mu.Lock()
		err, delay, suspended, changes := p.err, p.delay, p.suspended, p.changes
		p.mu.Unlock()
		select {
		case <-time.After(delay):
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		if err != nil {
			return nil, err
		}
		spec, err := get(ctx, id)
		if err == nil {
			spec.Suspended = suspended
			spec.Generation += changes
		}
		return spec, err
	}
	h.restartDaemon(t)
	return p
}

// suspend changes the server in the panel; the daemon is not told.
func (p *panelAnswer) suspend(suspended bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.suspended = suspended
	p.changes++
}

// fail makes the panel fail with err; nil ends that.
func (p *panelAnswer) fail(err error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.err = err
}

// backsOff crashes the server until its restart waits 2 s.
func (h *harness) backsOff(t *testing.T) (starts int) {
	t.Helper()
	h.send(t, "create")
	h.send(t, "start")
	h.crash(t, 1)
	synctest.Sleep(time.Second)
	if got := h.crash(t, 1); got != activity.DecisionRestarted {
		t.Fatalf("setup: the second crash is %s", got)
	}
	return h.rt.count(&h.rt.starts)
}

// A server that is suspended while it waits for its restart after a crash gets
// no process. Unsuspended it stays offline until somebody starts it.
//
// Task: TASK-0671 AC-01, AC-02
func TestSuspendedDuringBackoffDoesNotStart(t *testing.T) {
	for name, down := range map[string]time.Duration{"same daemon": -1, "daemon restart": 0, "daemon back after the backoff": time.Minute} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				h := crashHarness(t, crashPolicyOf(0, 0))
				defer h.close()
				var log bytes.Buffer
				h.o.Logger = slog.New(slog.NewTextHandler(&log, nil))
				panel := h.answers(t)
				starts := h.backsOff(t)
				panel.suspend(true)
				if down >= 0 {
					h.m.Close()
					synctest.Sleep(down)
					h.restartDaemon(t)
				}
				offline := func(when string) {
					t.Helper()
					synctest.Sleep(time.Minute)
					if got := h.rt.count(&h.rt.starts); got != starts || h.state(t) != daemonv1.ServerState_SERVER_STATE_OFFLINE {
						t.Fatalf("%s: %d starts, want %d; the server is %v", when, got, starts, h.state(t))
					}
					wantPending(t, h.m, when, h.spec.GetServerId(), nil)
				}
				offline("suspended")
				if !strings.Contains(log.String(), "server not started after its crash") || !strings.Contains(log.String(), "error_code=server_suspended") {
					t.Errorf("the log does not say why: %s", log.String())
				}
				panel.suspend(false)
				offline("unsuspended")
				if got := h.do(t, "start", h.spec.GetGeneration()+2); got.ErrorCode != "" {
					t.Fatalf("started by hand: %s", got.ErrorCode)
				}
				if h.state(t) != daemonv1.ServerState_SERVER_STATE_RUNNING {
					t.Fatalf("started by hand: the server is %v", h.state(t))
				}
			})
		})
	}
}

// The restart of a crash without a backoff asks as well: the server was
// suspended while it ran, and the stop of the panel has not arrived.
//
// Task: TASK-0671 AC-01
func TestSuspendedBeforeCrashDoesNotStart(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := crashHarness(t, crashPolicyOf(60, 0))
		defer h.close()
		panel := h.answers(t)
		h.send(t, "create")
		h.send(t, "start")
		starts := h.rt.count(&h.rt.starts)
		panel.suspend(true)
		h.crash(t, 1)
		synctest.Sleep(time.Minute)
		if got := h.rt.count(&h.rt.starts); got != starts || h.state(t) != daemonv1.ServerState_SERVER_STATE_OFFLINE {
			t.Fatalf("%d starts, want %d; the server is %v", got, starts, h.state(t))
		}
	})
}

// A crash start that follows another start asks when its turn comes, not only
// at the end of its backoff.
//
// Task: TASK-0671 AC-01
func TestSuspendedWhileAnotherStartFails(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		e := newEggHarness(t, true)
		defer e.close()
		e.spec.CrashPolicy = crashPolicyOf(0, 0)
		panel := e.answers(t)
		e.installed(t)
		e.send(t, "start")
		starts := e.rt.count(&e.rt.starts)
		e.crash(t, 1) // backoff 1 s
		e.images.mu.Lock()
		e.images.delay, e.images.fail = 10*time.Second, runtime.Failure("image_pull_failed")
		e.images.mu.Unlock()
		e.submit(t, command(e.spec.GetServerId(), "start"))
		synctest.Sleep(5 * time.Second) // the crash start waits for this one
		panel.suspend(true)
		e.images.mu.Lock()
		e.images.delay, e.images.fail = 0, nil
		e.images.mu.Unlock()
		synctest.Sleep(time.Minute)
		if got := e.rt.count(&e.rt.starts); got != starts || e.state(t) != daemonv1.ServerState_SERVER_STATE_OFFLINE {
			t.Fatalf("%d starts, want %d; the server is %v", got, starts, e.state(t))
		}
	})
}

// Without an answer of the panel a crashed server starts with the settings the
// node holds, as docs/operator/cold-boot.md says. The suspension it knows of
// still counts.
//
// Task: TASK-0671 AC-03
func TestCrashStartWithoutPanel(t *testing.T) {
	for name, err := range map[string]error{
		"unreachable": connect.NewError(connect.CodeUnavailable, "no panel"),
		"refused":     connect.NewError(connect.CodeNotFound, "server not found"),
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				h := crashHarness(t, crashPolicyOf(0, 0))
				defer h.close()
				var log bytes.Buffer
				h.o.Logger = slog.New(slog.NewTextHandler(&log, nil))
				panel := h.answers(t)
				starts := h.backsOff(t)
				panel.suspend(true)
				panel.fail(err)
				synctest.Sleep(2 * time.Second)
				if got := h.rt.count(&h.rt.starts); got != starts+1 || h.state(t) != daemonv1.ServerState_SERVER_STATE_RUNNING {
					t.Fatalf("without the panel: %d starts, want %d; the server is %v", got, starts+1, h.state(t))
				}
				if !strings.Contains(log.String(), "crashed server starts with its stored settings") {
					t.Errorf("the log does not say so: %s", log.String())
				}

				panel.fail(nil)
				h.crash(t, 1) // the panel says suspended
				synctest.Sleep(time.Minute)
				panel.fail(err)
				h.restartDaemon(t)
				synctest.Sleep(time.Minute)
				if got := h.rt.count(&h.rt.starts); got != starts+1 || h.state(t) != daemonv1.ServerState_SERVER_STATE_OFFLINE {
					t.Fatalf("known as suspended: %d starts, want %d; the server is %v", got, starts+1, h.state(t))
				}
			})
		})
	}
}

// A server is suspended while the panel waits for the answer about new limits.
// The node is not told, and it keeps the spec of before the limits, whose next
// generation is also the one of the suspension or of its end. Neither its own
// start after a crash nor a start of the panel uses that spec.
//
// Task: TASK-0724 AC-02
func TestSuspendedAroundAnUpdate(t *testing.T) {
	for name, tt := range map[string]struct {
		before  bool   // suspended before the update reaches the node
		base    uint64 // the generation that the update starts from
		crashes bool   // or the node finds the suspension and stops the server
	}{
		"limits, then suspended":            {false, 1, true},
		"suspended, then limits of before":  {true, 1, true},
		"suspended, then limits since then": {true, 2, false},
	} {
		for _, restarted := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, daemon restarted %v", name, restarted), func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					h := crashHarness(t, crashPolicyOf(60, 0))
					defer h.close()
					panel := h.answers(t)
					h.send(t, "create")
					h.send(t, "start")
					starts := h.rt.count(&h.rt.starts)
					if tt.before {
						panel.suspend(true)
					}
					limits := proto.Clone(h.spec.GetLimits()).(*daemonv1.ServerLimits)
					limits.MemoryBytes *= 2
					update := updateCommand(h.spec.GetServerId(), limits, nil)
					update.GetUpdateResources().BaseGeneration, update.GetUpdateResources().NewGeneration = tt.base, tt.base+1
					want(t, h.result(t, h.submit(t, update)), "done", "")
					if !tt.before {
						panel.suspend(true)
					}
					if restarted {
						h.restartDaemon(t)
					}
					if tt.crashes {
						h.crash(t, 1)
					}
					offline := func(when string) {
						t.Helper()
						synctest.Sleep(time.Minute)
						if got := h.rt.count(&h.rt.starts); got != starts || h.state(t) != daemonv1.ServerState_SERVER_STATE_OFFLINE {
							t.Fatalf("%s: %d starts, want %d; the server is %v", when, got, starts, h.state(t))
						}
					}
					offline("suspended")
					panel.suspend(false) // generation 3
					offline("unsuspended")
					want(t, h.do(t, "start", 3), "done", "")
					h.wantState(t, daemonv1.ServerState_SERVER_STATE_RUNNING)
				})
			})
		}
	}
}

// A stop that arrives while the panel is asked cancels the restart.
//
// Task: TASK-0671 AC-01
func TestStopWhileThePanelIsAsked(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := crashHarness(t, crashPolicyOf(0, 0))
		defer h.close()
		panel := h.answers(t)
		starts := h.backsOff(t)
		panel.mu.Lock()
		panel.delay = time.Second
		panel.mu.Unlock()
		synctest.Sleep(2500 * time.Millisecond)
		h.submit(t, command(h.spec.GetServerId(), "stop"))
		synctest.Sleep(time.Minute)
		if got := h.rt.count(&h.rt.starts); got != starts || h.state(t) != daemonv1.ServerState_SERVER_STATE_OFFLINE {
			t.Fatalf("%d starts, want %d; the server is %v", got, starts, h.state(t))
		}
	})
}
