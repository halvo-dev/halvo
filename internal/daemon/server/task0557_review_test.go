package server

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"connectrpc.com/connect/v2"
	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/activity"
	"github.com/halvo/halvo/internal/daemon/store"
	"google.golang.org/protobuf/proto"
)

// A stop, a kill or an install that arrives while the server waits for its
// start after a host restart wins, also when its effect does not come at once:
// Docker fails, or the daemon or the host restarts in between.
//
// Task: TASK-0557 AC-02
func TestTASK0557StopWinsOverTheWaitingStart(t *testing.T) {
	for _, action := range []string{"stop", "kill", "install"} {
		for _, between := range []string{"failing inspect", "daemon restart", "host restart"} {
			t.Run(action+"/"+between, func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					b := newBootHarness(t, 1)
					defer b.close()
					id := b.order[0]
					b.node.failed = id
					submitNode(t, b.harness, id, "create")
					submitNode(t, b.harness, id, "start")
					var crash atomic.Bool
					b.o.Hook = func(point string, c *store.Command) error {
						if point == "after:accepted" && c.Action == action && crash.Load() {
							return ErrCrash
						}
						return nil
					}
					b.restartHost(t, secondBoot)
					if !b.record(t, id).StartAfterBoot {
						t.Fatal("setup: the server does not wait")
					}
					b.node.fault.Store(between == "failing inspect")
					crash.Store(between != "failing inspect")
					c := lifecycleCommand(id, action, 1)
					if _, err := b.m.Submit(context.Background(), c); err != nil {
						t.Fatal(err)
					}
					synctest.Wait()
					if b.record(t, id).StartAfterBoot {
						t.Error("the server still waits after the command was accepted")
					}
					b.node.fault.Store(false)
					crash.Store(false)
					switch between {
					case "daemon restart":
						b.m.Close()
						b.start(t)
					case "host restart":
						b.restartHost(t, thirdBoot)
					}
					synctest.Sleep(time.Minute)
					b.net.down.Store(false)
					synctest.Sleep(time.Hour)
					if b.starts(id) != 1 || b.record(t, id).StartAfterBoot {
						t.Fatalf("%d starts, waiting %v", b.starts(id)-1, b.record(t, id).StartAfterBoot)
					}
					if got := b.result(t, c); got.Phase != "done" {
						t.Fatalf("%s: %+v", action, got)
					}
				})
			})
		}
	}
}

// A record that waits next to an open stop, kill, install or deletion does not
// start its server, and a boot start interrupted next to one does not wait
// again.
//
// Task: TASK-0557 AC-02
func TestTASK0557OpenStopDropsTheWaitingStart(t *testing.T) {
	for _, action := range []string{"stop", "kill", "install"} {
		for _, boot := range []string{firstBoot, secondBoot} {
			t.Run(action+"/"+boot[:4], func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					b := newBootHarness(t, 1)
					defer b.close()
					id := b.order[0]
					submitNode(t, b.harness, id, "create")
					b.m.Close()
					record, now := b.record(t, id), time.Now()
					record.StartAfterBoot = true
					if err := b.s.Commit(context.Background(), record, []*store.Command{
						{ID: bootStartPrefix + id + "-x", ServerID: id, Action: "start", Generation: 1, Phase: "pulling", ReceivedAt: now, ExecutionDeadline: now.Add(time.Hour)},
						{ID: "cmd_x", ServerID: id, Action: action, Generation: 1, Phase: "accepted", ReceivedAt: now.Add(time.Second), ExecutionDeadline: now.Add(time.Hour)},
					}, nil); err != nil {
						t.Fatal(err)
					}
					b.boot(t, boot)
					b.net.down.Store(true)
					b.start(t)
					if b.record(t, id).StartAfterBoot {
						t.Error("still waiting")
					}
					b.net.down.Store(false)
					synctest.Sleep(time.Hour)
					if b.starts(id) != 0 {
						t.Fatalf("%d starts", b.starts(id))
					}
				})
			})
		}
	}
}

// The journal clears the mark together with the acceptance.
//
// Task: TASK-0557 AC-02
func TestTASK0557AcceptClearsTheWaitingStart(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBootHarness(t, 1)
		defer b.close()
		id := b.order[0]
		for action, waits := range map[string]bool{"stop": false, "kill": false, "install": false, "delete": false, "start": true, "restart": true, "backup": true} {
			if err := b.s.Commit(context.Background(), &store.Server{ID: id, BootID: firstBoot, StartAfterBoot: true}, nil, nil); err != nil {
				t.Fatal(err)
			}
			if _, fresh, err := b.s.Accept(context.Background(), &store.Command{ID: "cmd_" + action, ServerID: id, Action: action, ReceivedAt: time.Now()}, time.Now().Add(time.Hour)); err != nil || !fresh {
				t.Fatal(err)
			}
			if got := b.record(t, id); got.StartAfterBoot != waits || got.BootID != firstBoot {
				t.Errorf("%s: %+v, want waiting %v", action, got, waits)
			}
		}
	})
}

// A panel that refuses the spec is asked less and less often, and the log says
// so once. Only an hour of "not found" without another answer in between ends
// the wait: the panel also says that when its database fails.
//
// Task: TASK-0557 AC-02
func TestTASK0557RefusedSpecIsAskedSlowly(t *testing.T) {
	const waits, given = `"server waits after the host restart: the panel refuses its settings"`, `"server not started after the host restart"`
	setup := func(t *testing.T, code connect.Code) (*bootHarness, string, *atomic.Int64) {
		b := newBootHarness(t, 1)
		id, asked := b.order[0], &atomic.Int64{}
		submitNode(t, b.harness, id, "create")
		submitNode(t, b.harness, id, "start")
		spec := b.o.GetSpec
		b.o.GetSpec = func(ctx context.Context, id string) (*daemonv1.ServerSpec, error) {
			asked.Add(1)
			return spec(ctx, id)
		}
		b.restartHost(t, secondBoot)
		b.refuse(id, code)
		b.net.down.Store(false)
		return b, id, asked
	}
	for _, code := range []connect.Code{connect.CodeNotFound, connect.CodeFailedPrecondition, connect.CodePermissionDenied} {
		t.Run(code.String(), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				b, id, asked := setup(t, code)
				defer b.close()
				synctest.Sleep(50 * time.Minute)
				if n := asked.Load(); n < 10 || n > 20 || !b.record(t, id).StartAfterBoot {
					t.Fatalf("asked %d times in 50 minutes, waiting %v", n, b.record(t, id).StartAfterBoot)
				}
				if logs := b.logs.String(); strings.Count(logs, waits) != 1 || !strings.Contains(logs, code.String()) || strings.Contains(logs, given) {
					t.Fatalf("log: %s", logs)
				}
				synctest.Sleep(20 * time.Minute)
				want := 1
				if code == connect.CodeNotFound {
					want = 0
				}
				if logs := b.logs.String(); strings.Count(logs, given) != 1-want || strings.Count(logs, waits) != 1 || b.record(t, id).StartAfterBoot != (want == 1) {
					t.Fatalf("after 70 minutes: waiting %v, log %s", b.record(t, id).StartAfterBoot, logs)
				}
				b.refuse(id, 0)
				synctest.Sleep(6 * time.Minute)
				if got := b.starts(id) - 1; got != want {
					t.Fatalf("%d starts, want %d", got, want)
				}
			})
		})
	}
	t.Run("interrupted not_found", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			b, id, asked := setup(t, connect.CodeNotFound)
			defer b.close()
			for range 3 {
				synctest.Sleep(50 * time.Minute)
				b.refuse(id, connect.CodeUnavailable)
				synctest.Sleep(10 * time.Minute)
				before := asked.Load()
				synctest.Sleep(time.Minute)
				if n := asked.Load() - before; n < 10 {
					t.Fatalf("asked an unreachable panel %d times in a minute", n)
				}
				b.refuse(id, connect.CodeNotFound)
			}
			if !b.record(t, id).StartAfterBoot || strings.Contains(b.logs.String(), given) {
				t.Fatal("gave up without an hour of not_found")
			}
		})
	})
}

// A start or restart of the panel that fails because the guard is still closed
// does not take the place of the daemon's own start.
//
// Task: TASK-0557 AC-02
func TestTASK0557EarlyStartKeepsTheWaitingStart(t *testing.T) {
	for _, action := range []string{"start", "restart"} {
		t.Run(action, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				b := newBootHarness(t, 1)
				defer b.close()
				id := b.order[0]
				submitNode(t, b.harness, id, "create")
				submitNode(t, b.harness, id, "start")
				b.restartHost(t, secondBoot)
				c := lifecycleCommand(id, action, 1)
				if _, err := b.m.Submit(context.Background(), c); err != nil {
					t.Fatal(err)
				}
				synctest.Wait()
				if got := b.result(t, c); got.ErrorCode != "network_unavailable" {
					t.Fatalf("setup: %+v", got)
				}
				synctest.Sleep(time.Minute)
				b.net.down.Store(false)
				synctest.Sleep(time.Hour)
				if b.starts(id) != 2 || b.record(t, id).StartAfterBoot || b.record(t, id).State != daemonv1.ServerState_SERVER_STATE_RUNNING {
					t.Fatalf("%d starts, %+v", b.starts(id)-1, b.record(t, id))
				}
			})
		})
	}
}

// A guard that closes while the daemon's own start pulls or configures makes
// the server wait again. A stop or a kill meanwhile keeps it down.
//
// Task: TASK-0557 AC-02
func TestTASK0557GuardClosesDuringTheBootStart(t *testing.T) {
	for _, phase := range []string{"pulling", "configuring"} {
		for _, then := range []string{"nothing", "stop", "kill"} {
			t.Run(phase+"/"+then, func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					e := newEggHarness(t, true)
					defer e.close()
					b := &bootHarness{harness: e.harness, logs: &syncBuffer{}}
					e.o.BootIDFile, e.o.Logger = filepath.Join(t.TempDir(), "boot_id"), slog.New(slog.NewJSONHandler(b.logs, nil))
					var closing atomic.Bool
					var manager atomic.Pointer[Manager]
					e.o.Hook = func(point string, c *store.Command) error {
						if point == "before:"+phase && isBootStart(c) && closing.CompareAndSwap(true, false) {
							e.net.down.Store(true)
							manager.Load().Quarantine(context.Background())
						}
						return nil
					}
					b.boot(t, firstBoot)
					e.restart(t)
					e.installed(t)
					e.send(t, "start")
					e.m.Close()
					e.rt.exitNow(143)
					b.boot(t, secondBoot)
					closing.Store(true)
					e.images.mu.Lock()
					e.images.delay = 10 * time.Second
					e.images.mu.Unlock()
					e.net.down.Store(true)
					e.restart(t)
					manager.Store(e.m)
					e.net.down.Store(false)
					synctest.Sleep(time.Minute)
					if closing.Load() || !e.serverRecord(t).StartAfterBoot || e.rt.count(&e.rt.starts) != 1 {
						t.Fatalf("not waiting again: guard closed %v, %+v", !closing.Load(), e.serverRecord(t))
					}
					want := 2
					if then != "nothing" {
						want = 1
						if got := e.do(t, then, 1); got.Phase != "done" || got.ErrorCode != "" {
							t.Fatalf("%+v", got)
						}
					}
					e.net.down.Store(false)
					synctest.Sleep(time.Hour)
					if got := e.rt.count(&e.rt.starts); got != want || e.serverRecord(t).StartAfterBoot || strings.Contains(b.logs.String(), "server not started") {
						t.Fatalf("%d starts, want %d; log %s", got-1, want-1, b.logs.String())
					}
				})
			})
		}
	}
}

// The restart of a crash that was open when the host went down ends with it:
// the start after the host restart, with the panel's current spec, takes over.
//
// Task: TASK-0557 AC-02
func TestTASK0557HostRestartEndsTheCrashStart(t *testing.T) {
	for name, c := range map[string]struct {
		change func(*daemonv1.ServerSpec)
		starts int
	}{
		"unchanged":    {func(*daemonv1.ServerSpec) {}, 1},
		"no autostart": {func(s *daemonv1.ServerSpec) { s.Autostart = proto.Bool(false) }, 0},
		"suspended":    {func(s *daemonv1.ServerSpec) { s.Suspended = true }, 0},
	} {
		for _, phase := range []string{"accepted", "pulling"} {
			t.Run(name+"/"+phase, func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					b := newBootHarness(t, 1)
					defer b.close()
					id := b.order[0]
					b.specs[id].CrashPolicy = crashPolicyOf(0, 0)
					submitNode(t, b.harness, id, "create")
					b.m.Close()
					record := b.record(t, id)
					record.Crash = &store.Crash{At: time.Now(), ExitCode: 1, Decision: activity.DecisionRestarted, Backoff: crashBackoffMax}
					open := &store.Command{ID: crashStartPrefix + id + "-x", ServerID: id, Action: "start", Generation: 1, Phase: phase, ReceivedAt: time.Now(), ExecutionDeadline: time.Now().Add(time.Hour)}
					if err := b.s.Commit(context.Background(), record, []*store.Command{open}, nil); err != nil {
						t.Fatal(err)
					}
					c.change(b.specs[id])
					b.specs[id].Generation++
					b.boot(t, secondBoot)
					b.start(t) // the guard is open at once
					if got, err := b.s.Command(context.Background(), open.ID); err != nil || got.Phase != "done" || got.ErrorCode != "start_canceled" {
						t.Fatalf("the crash start: %+v, %v", got, err)
					}
					synctest.Sleep(2 * crashBackoffMax)
					if b.starts(id) != c.starts || b.record(t, id).StartAfterBoot {
						t.Fatalf("%d starts, want %d; %+v", b.starts(id), c.starts, b.record(t, id))
					}
				})
			})
		}
	}
}

// Below the default window the restarts of crashes that do not lock pause, too,
// and the pause does not count as time without a crash. From the default on
// there is none.
//
// Task: TASK-0557 AC-01
func TestTASK0557ShortWindowBacksOff(t *testing.T) {
	for name, c := range map[string]struct {
		lock   uint32
		up     time.Duration // between a restart and the next crash
		pauses []time.Duration
	}{
		"1 s":  {1, 1100 * time.Millisecond, []time.Duration{time.Second, 2 * time.Second, 4 * time.Second, 8 * time.Second, 16 * time.Second, 32 * time.Second, time.Minute, time.Minute}},
		"59 s": {59, time.Minute, []time.Duration{time.Second, 2 * time.Second, 4 * time.Second}},
		"60 s": {60, time.Minute, []time.Duration{0, 0, 0}},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				h := crashHarness(t, crashPolicyOf(c.lock, 0))
				defer h.close()
				h.send(t, "create")
				h.send(t, "start")
				var got []time.Duration
				for range c.pauses {
					synctest.Sleep(c.up)
					starts, crashed := h.rt.count(&h.rt.starts), time.Now()
					if decision := h.crash(t, 1); decision != activity.DecisionRestarted {
						t.Fatalf("after %v: %s", got, decision)
					}
					for h.rt.count(&h.rt.starts) == starts && time.Since(crashed) < time.Hour {
						synctest.Sleep(100 * time.Millisecond)
					}
					got = append(got, time.Since(crashed))
				}
				if !slices.Equal(got, c.pauses) {
					t.Fatalf("pauses %v, want %v", got, c.pauses)
				}
				// The server ran less than the window since its restart.
				synctest.Sleep(time.Duration(c.lock)*time.Second - time.Millisecond)
				if decision := h.crash(t, 1); decision != activity.DecisionCrashLocked {
					t.Fatalf("a crash inside the window: %s", decision)
				}
			})
		})
	}
}

// Only the pause that passed is left out of the window: a start of the panel
// ends it early.
//
// Task: TASK-0557 AC-01
func TestTASK0557EndedPauseCountsAsUptime(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := crashHarness(t, crashPolicyOf(30, 0))
		defer h.close()
		h.send(t, "create")
		h.send(t, "start")
		for range 6 { // pauses of 1 to 32 s
			synctest.Sleep(time.Minute)
			h.crash(t, 1)
		}
		h.send(t, "start")
		synctest.Sleep(40 * time.Second)
		if got := h.crash(t, 1); got != activity.DecisionRestarted {
			t.Fatalf("a crash 40 s after the start: %s", got)
		}
	})
}

// refuse lets the panel answer GetSpec for one server with a code, as the real
// client returns it; 0 answers again.
func (b *bootHarness) refuse(id string, code connect.Code) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.refused[id] = nil
	if code != 0 {
		b.refused[id] = connect.NewError(code, "refused")
	}
}

// Once the server is up, its next exit is the crash policy's: the wait for the
// start after the host restart is over at once.
//
// Task: TASK-0557 AC-02
func TestTASK0557CrashRightAfterTheBootStart(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBootHarness(t, 1)
		defer b.close()
		id := b.order[0]
		b.specs[id].CrashPolicy = &daemonv1.CrashPolicy{}
		submitNode(t, b.harness, id, "create")
		submitNode(t, b.harness, id, "start")
		b.restartHost(t, secondBoot)
		b.net.down.Store(false)
		synctest.Sleep(bootStartRetry)
		if b.starts(id) != 2 || b.record(t, id).StartAfterBoot {
			t.Fatalf("setup: %d starts, waiting %v", b.starts(id)-1, b.record(t, id).StartAfterBoot)
		}
		b.node.servers[id].exitNow(1)
		synctest.Sleep(time.Hour)
		if got := decisions(t, b.harness); b.starts(id) != 2 || !slices.Equal(got, []string{activity.DecisionPolicyDisabled}) {
			t.Fatalf("%d starts, decisions %v", b.starts(id)-1, got)
		}
	})
}

// A boot start that a daemon restart interrupted does not go on with the spec
// it had: the panel is asked again.
//
// Task: TASK-0557 AC-02
func TestTASK0557InterruptedBootStartAsksThePanelAgain(t *testing.T) {
	for _, phase := range []string{"accepted", "pulling", "configuring"} {
		t.Run(phase, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				b := newBootHarness(t, 1)
				defer b.close()
				id := b.order[0]
				submitNode(t, b.harness, id, "create")
				b.m.Close()
				record := b.record(t, id)
				record.StartAfterBoot = true
				open := &store.Command{ID: bootStartPrefix + id + "-x", ServerID: id, Action: "start", Generation: 1, Phase: phase, ReceivedAt: time.Now(), ExecutionDeadline: time.Now().Add(time.Hour)}
				if err := b.s.Commit(context.Background(), record, []*store.Command{open}, nil); err != nil {
					t.Fatal(err)
				}
				b.specs[id].Autostart = proto.Bool(false)
				b.specs[id].Generation++
				b.start(t)
				synctest.Sleep(time.Hour)
				if b.starts(id) != 0 || b.record(t, id).StartAfterBoot {
					t.Fatalf("%d starts, waiting %v", b.starts(id), b.record(t, id).StartAfterBoot)
				}
			})
		})
	}
}

// A server whose deletion began is never started by the daemon itself, also
// when only the stored record says so: the attempt that wrote it has ended.
//
// Task: TASK-0557 AC-01, AC-02
func TestTASK0557HalfDeletedServerStaysDown(t *testing.T) {
	fence := func(t *testing.T, s *store.Store, id string) {
		t.Helper()
		if err := s.SetDeletion(context.Background(), &store.Deletion{ServerID: id, Phase: PhaseFenced, Attempts: 1}); err != nil {
			t.Fatal(err)
		}
	}
	t.Run("host restart", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			b := newBootHarness(t, 1)
			defer b.close()
			id := b.order[0]
			submitNode(t, b.harness, id, "create")
			submitNode(t, b.harness, id, "start")
			fence(t, b.s, id)
			b.restartHost(t, secondBoot)
			b.net.down.Store(false)
			synctest.Sleep(time.Hour)
			if b.starts(id) != 1 || b.record(t, id).StartAfterBoot || !strings.Contains(b.logs.String(), "server_deleting") {
				t.Fatalf("%d starts, waiting %v, log %s", b.starts(id)-1, b.record(t, id).StartAfterBoot, b.logs.String())
			}
		})
	})
	t.Run("crash", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			h := crashHarness(t, crashPolicyOf(0, 0))
			defer h.close()
			h.send(t, "create")
			h.send(t, "start")
			h.restartDaemon(t) // the actor knows of no deletion yet
			fence(t, h.s, h.spec.GetServerId())
			starts := h.rt.count(&h.rt.starts)
			h.crash(t, 1)
			synctest.Sleep(time.Hour)
			if got := h.rt.count(&h.rt.starts); got != starts {
				t.Fatalf("%d starts after the crash", got-starts)
			}
		})
	})
	t.Run("journal error", func(t *testing.T) {
		// Only the deletion record is unreadable.
		dir := t.TempDir()
		s, err := store.Open(t.Context(), dir, 1)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = s.Close() }()
		a := &actor{manager: &Manager{ctx: t.Context(), options: Options{Store: s}}, record: &store.Server{ID: "srv_1"}, spec: &daemonv1.ServerSpec{}}
		raw, err := sql.Open("sqlite", "file:"+filepath.Join(dir, "daemon.db"))
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = raw.Close() }()
		if _, err = raw.ExecContext(t.Context(), "INSERT INTO deletions(server_id,data) VALUES (?,?)", a.record.ID, "{"); err != nil {
			t.Fatal(err)
		}
		code, err := a.internalStartRefusal()
		var journal journalError
		if code != "" || !errors.As(err, &journal) || a.deletionChecked {
			t.Fatalf("code %q, error %v, checked %v", code, err, a.deletionChecked)
		}
	})
}

// The clock can be behind the stored time of the last crash, for example after
// a reboot without a battery clock. lock_seconds 0 never locks, and for another
// window the time between the crashes is unknown, so the server restarts.
//
// Task: TASK-0557 AC-01
func TestTASK0557ClockBehindTheLastCrash(t *testing.T) {
	for _, lock := range []uint32{0, 1, 30, 60, 3600} {
		t.Run(fmt.Sprint(lock), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				h := crashHarness(t, crashPolicyOf(lock, 0))
				defer h.close()
				h.send(t, "create")
				h.send(t, "start")
				h.m.Close()
				record := h.serverRecord(t)
				record.Crash = &store.Crash{At: time.Now().Add(24 * time.Hour), Decision: activity.DecisionRestarted, Backoff: time.Second}
				if err := h.s.Commit(context.Background(), record, nil, nil); err != nil {
					t.Fatal(err)
				}
				h.restartDaemon(t)
				if got := h.crash(t, 1); got != activity.DecisionRestarted {
					t.Fatalf("clock a day behind: %s", got)
				}
				// The new time counts from here on.
				synctest.Sleep(10 * time.Second)
				want := activity.DecisionRestarted
				if lock > 1 {
					want = activity.DecisionCrashLocked
				}
				if got := h.crash(t, 1); got != want {
					t.Fatalf("the next crash: %s, want %s", got, want)
				}
			})
		})
	}
}

// dyingNode ends the daemon around the start of a container in Docker.
type dyingNode struct {
	*testNode
	before, after atomic.Bool
}

func (n *dyingNode) Start(ctx context.Context, id string) error {
	if n.before.Load() {
		return ErrCrash
	}
	err := n.testNode.Start(ctx, id)
	if n.after.Load() {
		return ErrCrash
	}
	return err
}

// The wait ends when the server's process started, not before: a daemon that
// died just before that still owes the start, however late the firewall is.
//
// Task: TASK-0557 AC-02
func TestTASK0557DaemonDiesDuringTheBootStart(t *testing.T) {
	for name, c := range map[string]struct {
		started bool // the process started before the daemon died
		exited  bool // and ended before the next daemon
		starts  int  // in the end, after the host restart
	}{
		"before the start": {false, false, 1},
		"after the start":  {true, false, 1},
		"after the exit":   {true, true, 1},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				b := newBootHarness(t, 1)
				defer b.close()
				id := b.order[0]
				b.specs[id].CrashPolicy = &daemonv1.CrashPolicy{} // no restart after a crash
				submitNode(t, b.harness, id, "create")
				submitNode(t, b.harness, id, "start")
				node := &dyingNode{testNode: b.node}
				node.before.Store(!c.started)
				node.after.Store(c.started)
				b.o.Runtime = node
				b.restartHost(t, secondBoot)
				b.net.down.Store(false)
				synctest.Sleep(bootStartRetry)
				b.m.Close()
				node.before.Store(false)
				node.after.Store(false)
				if c.exited {
					b.node.servers[id].exitNow(1)
				}
				b.net.down.Store(true) // the firewall is late again
				b.start(t)
				if got := b.record(t, id).StartAfterBoot; got == c.started {
					t.Fatalf("waiting %v", got)
				}
				synctest.Sleep(time.Minute)
				b.net.down.Store(false)
				synctest.Sleep(time.Hour)
				if got := b.starts(id) - 1; got != c.starts || b.record(t, id).StartAfterBoot {
					t.Fatalf("%d starts, want %d; waiting %v", got, c.starts, b.record(t, id).StartAfterBoot)
				}
			})
		})
	}
}
