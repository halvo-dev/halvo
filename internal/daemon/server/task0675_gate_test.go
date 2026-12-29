package server

import (
	"testing"
	"testing/synctest"
	"time"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/network"
)

// newGateHarness is an installed server on a node whose bridge can be held, as
// during its recreation.
func newGateHarness(t *testing.T) *eggHarness {
	t.Helper()
	e := newEggHarness(t, true)
	e.o.Resources.Placement = &Placement{}
	e.restart(t)
	e.installed(t)
	return e
}

func (e *eggHarness) hold(t *testing.T) (release func()) {
	t.Helper()
	release, ok := e.net.gate.Hold()
	if !ok {
		t.Fatal("a container is starting")
	}
	return release
}

// containers counts the started servers and installers.
func (e *eggHarness) containers() int {
	e.rt.mu.Lock()
	defer e.rt.mu.Unlock()
	e.tasks.mu.Lock()
	defer e.tasks.mu.Unlock()
	return e.rt.starts + len(e.tasks.starts)
}

// A server start and an install wait while the bridge is recreated, longer than
// the time that Docker has for a start, and go on then. They end with
// network_unavailable when the wait has no end. Other servers can be placed
// meanwhile.
//
// Task: TASK-0675 AC-02, AC-03
func TestStartsWaitForTheBridge(t *testing.T) {
	for name, command := range map[string]func(e *eggHarness) *daemonv1.Command{
		"server":    func(e *eggHarness) *daemonv1.Command { return command(e.spec.GetServerId(), "start") },
		"installer": func(e *eggHarness) *daemonv1.Command { return installCommand(e.spec.GetServerId(), false) },
	} {
		t.Run(name, func(t *testing.T) {
			for _, held := range []time.Duration{time.Second, 15 * time.Second, network.StartWait - time.Second, time.Hour} {
				synctest.Test(t, func(t *testing.T) {
					e := newGateHarness(t)
					defer e.close()
					e.tasks.onStart = func(*fakeTask) (int32, string, bool) { return 0, "", true }
					release := e.hold(t)
					c := command(e)
					e.submit(t, c)
					synctest.Wait()
					placed := e.o.Resources.Placement.mu.TryLock()
					if placed {
						e.o.Resources.Placement.mu.Unlock()
					}
					synctest.Sleep(min(held, network.StartWait) - time.Millisecond)
					if got := e.result(t, c); got.Phase == "done" || e.containers() != 0 || !placed {
						t.Fatalf("held for %v: %+v, %d containers started, other servers can be placed: %t", held, got, e.containers(), placed)
					}
					if held < network.StartWait {
						release()
						synctest.Sleep(time.Second)
						if got := e.result(t, c); got.ErrorCode != "" || e.containers() == 0 {
							t.Fatalf("held for %v: %+v, %d containers started", held, got, e.containers())
						}
						e.hold(t)()
						return
					}
					synctest.Sleep(time.Second)
					if got := e.result(t, c); got.Phase != "done" || got.ErrorCode != "network_unavailable" || e.containers() != 0 || e.state(t) != daemonv1.ServerState_SERVER_STATE_OFFLINE {
						t.Fatalf("at the end of the bound: %+v, %d containers started, %v", got, e.containers(), e.state(t))
					}
					release()
					again := command(e)
					e.submit(t, again)
					synctest.Sleep(time.Second)
					if got := e.result(t, again); got.ErrorCode != "" || e.containers() == 0 {
						t.Fatalf("afterwards: %+v, %d containers started", got, e.containers())
					}
				})
			}
		})
	}
}

// A fixup has no network, so it neither waits nor loses an attempt.
//
// Task: TASK-0675 AC-02
func TestAFixupDoesNotWaitForTheBridge(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		e := newGateHarness(t)
		defer e.close()
		e.tasks.onStart = func(task *fakeTask) (int32, string, bool) {
			return 0, "", task.req.Labels["halvo.role"] != "installer"
		}
		c := installCommand(e.spec.GetServerId(), false)
		e.submit(t, c)
		synctest.Wait()
		defer e.hold(t)()
		e.tasks.finish(InstallerName(e.spec.GetServerId(), c.GetCommandId()), 0)
		synctest.Wait()
		if got := e.result(t, c); got.Phase != "done" || got.ErrorCode != "" || got.FixupAttempt != 1 {
			t.Fatalf("%+v", got)
		}
	})
}

// A daemon that stops while a start waits leaves the start open, and the next one
// goes on with it.
//
// Task: TASK-0675 AC-03
func TestAWaitingStartSurvivesTheDaemon(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		e := newGateHarness(t)
		defer e.close()
		release := e.hold(t)
		c := e.send(t, "start")
		e.m.Close()
		if got := e.result(t, c); got.Phase == "done" {
			t.Fatalf("after the stop: %+v", got)
		}
		release()
		e.restart(t)
		synctest.Sleep(time.Second)
		if got := e.result(t, c); got.ErrorCode != "" || e.containers() != 1 || e.state(t) != daemonv1.ServerState_SERVER_STATE_RUNNING {
			t.Fatalf("after the restart: %+v, %d containers started, %v", got, e.containers(), e.state(t))
		}
	})
}

// A server with an address of its own is not on the bridge and starts at once.
//
// Task: TASK-0675 AC-02
func TestAMacvlanServerDoesNotWaitForTheBridge(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		mv := &fakeMacvlan{}
		h := macvlanHarness(t, mv)
		defer h.close()
		h.m.Close()
		net := &fakeNetwork{}
		h.o.Egg.Network = net
		m, err := New(t.Context(), h.o)
		if err != nil {
			t.Fatal(err)
		}
		h.m = m
		h.send(t, "create")
		release, ok := net.gate.Hold()
		if !ok {
			t.Fatal("a container is starting")
		}
		defer release()
		if got := h.result(t, h.send(t, "start")); got.Phase != "done" || got.ErrorCode != "" || h.state(t) != daemonv1.ServerState_SERVER_STATE_RUNNING {
			t.Fatalf("%+v, %v", got, h.state(t))
		}
	})
}
