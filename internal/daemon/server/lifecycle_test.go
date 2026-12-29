package server

import (
	"context"
	"errors"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/runtime"
	"github.com/halvo/halvo/internal/daemon/store"
	"github.com/halvo/halvo/internal/shared/ids"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// lifecycleCommand builds the SPEC-0005 commands (and the older ones with a
// generation).
func lifecycleCommand(server, action string, generation uint64) *daemonv1.Command {
	c := &daemonv1.Command{CommandId: ids.New(ids.Command), ExpiresAt: timestamppb.New(time.Now().Add(time.Hour))}
	switch action {
	case "start":
		c.Action = &daemonv1.Command_StartServer{StartServer: &daemonv1.StartServer{ServerId: server, Generation: generation}}
	case "install":
		c.Action = &daemonv1.Command_InstallServer{InstallServer: &daemonv1.InstallServer{ServerId: server, Generation: generation}}
	case "restart":
		c.Action = &daemonv1.Command_RestartServer{RestartServer: &daemonv1.RestartServer{ServerId: server, Generation: generation}}
	case "kill":
		c.Action = &daemonv1.Command_KillServer{KillServer: &daemonv1.KillServer{ServerId: server}}
	case "delete":
		c.Action = &daemonv1.Command_DeleteServer{DeleteServer: &daemonv1.DeleteServer{ServerId: server}}
	default:
		return command(server, action)
	}
	return c
}

func (h *harness) submit(t *testing.T, c *daemonv1.Command) *daemonv1.Command {
	t.Helper()
	if _, err := h.m.Submit(context.Background(), c); err != nil {
		t.Fatal(err)
	}
	synctest.Wait()
	select {
	case err := <-h.m.Errors:
		t.Fatal(err)
	default:
	}
	return c
}

func (h *harness) do(t *testing.T, action string, generation uint64) *store.Command {
	t.Helper()
	return h.result(t, h.submit(t, lifecycleCommand(h.spec.GetServerId(), action, generation)))
}

func (h *harness) running(t *testing.T) {
	t.Helper()
	h.send(t, "create")
	h.send(t, "start")
	if s := h.state(t); s != daemonv1.ServerState_SERVER_STATE_RUNNING {
		t.Fatal("not running", s)
	}
}

func (h *harness) slowStop(t *testing.T) {
	t.Helper()
	if err := h.m.Input(context.Background(), h.spec.GetServerId(), "ignore-stop"); err != nil {
		t.Fatal(err)
	}
	synctest.Wait()
}

func want(t *testing.T, c *store.Command, phase, code string) {
	t.Helper()
	if c.Phase != phase || c.ErrorCode != code {
		t.Fatalf("%s %s: phase=%s error=%q; want %s %q", c.Action, c.ID, c.Phase, c.ErrorCode, phase, code)
	}
}

// AC-29 (D31, D50): every cell of the restart matrix.
// AC: SPEC-0005 AC-29
func TestRestartMatrix(t *testing.T) {
	t.Run("offline starts only, with a freshly pulled spec and a StartOutcome", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			h := newHarness(t, true)
			defer h.close()
			h.send(t, "create")
			h.spec.Generation = 2 // the panel bumped the generation after create
			r := h.do(t, "restart", 2)
			want(t, r, "done", "")
			if h.state(t) != daemonv1.ServerState_SERVER_STATE_RUNNING || h.rt.stops != 0 || h.rt.starts != 1 {
				t.Fatal("restart of offline", h.state(t), h.rt.stops, h.rt.starts)
			}
			res := r.Result()
			if res.GetStart() == nil || res.GetStart().GetApplied() == nil || res.GetStart().GetAppliedPortSet().GetSha256() != PortSetHash(nil) {
				t.Fatal("restart result has no StartOutcome with applied and the port set", res)
			}
			servers, _ := h.s.Servers(context.Background())
			spec, _ := servers[0].ServerSpec()
			if spec.GetGeneration() != 2 {
				t.Fatal("restart did not run the pulled generation", spec.GetGeneration())
			}
		})
	})
	t.Run("running stops then starts", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			h := newHarness(t, true)
			defer h.close()
			h.running(t)
			h.spec.Generation = 3
			r := h.do(t, "restart", 3)
			want(t, r, "done", "")
			if h.rt.stops != 1 || h.rt.starts != 2 || h.state(t) != daemonv1.ServerState_SERVER_STATE_RUNNING || r.StoppedAt.IsZero() {
				t.Fatal("restart of running", h.rt.stops, h.rt.starts, h.state(t))
			}
			if r.Result().GetStart().GetApplied() == nil {
				t.Fatal("no StartOutcome")
			}
			servers, _ := h.s.Servers(context.Background())
			if spec, _ := servers[0].ServerSpec(); spec.GetGeneration() != 3 {
				t.Fatal("generation not visible", spec.GetGeneration())
			}
		})
	})
	t.Run("starting fails server_busy", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			h := newHarness(t, false)
			defer h.close()
			h.send(t, "create")
			h.send(t, "start")
			want(t, h.do(t, "restart", 1), "done", "server_busy")
		})
	})
	// TASK-0667 AC-01, AC-02: the start command ends at the start deadline and
	// leaves the server starting, so a restart is the way out.
	t.Run("starting without an open start stops then starts", func(t *testing.T) {
		for _, daemonRestart := range []bool{false, true} {
			synctest.Test(t, func(t *testing.T) {
				h := newHarness(t, false)
				defer h.close()
				h.send(t, "create")
				start := h.send(t, "start")
				synctest.Sleep(29 * time.Second)
				want(t, h.do(t, "restart", 1), "done", "server_busy")
				synctest.Sleep(2 * time.Second)
				want(t, h.result(t, start), "done", "")
				if daemonRestart {
					h.restartDaemon(t)
				}
				if h.state(t) != daemonv1.ServerState_SERVER_STATE_STARTING {
					t.Fatal("before the restart", h.state(t))
				}
				first := h.do(t, "restart", 1)
				if first.Phase != "waiting_ready" || first.StoppedAt.IsZero() || h.rt.stops != 1 || h.rt.starts != 2 {
					t.Fatal("restart of starting", first.Phase, h.rt.stops, h.rt.starts)
				}
				// It is an open start now.
				want(t, h.do(t, "restart", 1), "done", "server_busy")
				h.rt.emit("Halvo test server ready")
				synctest.Wait()
				first, err := h.s.Command(t.Context(), first.ID)
				if err != nil {
					t.Fatal(err)
				}
				want(t, first, "done", "")
				if h.rt.kills != 0 || h.rt.stops != 1 || h.rt.starts != 2 || h.state(t) != daemonv1.ServerState_SERVER_STATE_RUNNING {
					t.Fatal("after the restart", h.rt.kills, h.rt.stops, h.rt.starts, h.state(t))
				}
			})
		}
	})
	t.Run("starting after a crash fails server_busy until the daemon's own start is done", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			h := newHarness(t, false)
			defer h.close()
			h.send(t, "create")
			h.send(t, "start")
			h.rt.exitNow(3)
			synctest.Sleep(time.Second)
			want(t, h.do(t, "restart", 1), "done", "server_busy")
			synctest.Sleep(30 * time.Second)
			if r := h.do(t, "restart", 1); r.Phase != "waiting_ready" || h.rt.starts != 3 {
				t.Fatal("restart after the crash start", r.Phase, r.ErrorCode, h.rt.starts)
			}
		})
	})
	t.Run("stopping joins the open stop, then starts", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			h := newHarness(t, true)
			defer h.close()
			h.running(t)
			h.slowStop(t)
			stop := h.send(t, "stop")
			c := h.submit(t, lifecycleCommand(h.spec.GetServerId(), "restart", 1))
			if r := h.result(t, c); r.Phase != "stopping" {
				t.Fatal("restart did not join the stop", r.Phase)
			}
			synctest.Sleep(31 * time.Second) // the stop's kill deadline
			want(t, h.result(t, stop), "done", "")
			want(t, h.result(t, c), "done", "")
			if h.rt.kills != 1 || h.rt.starts != 2 || h.state(t) != daemonv1.ServerState_SERVER_STATE_RUNNING {
				t.Fatal("joined restart", h.rt.kills, h.rt.starts, h.state(t))
			}
		})
	})
	t.Run("second restart and a stop while a restart is open fail server_busy", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			h := newHarness(t, true)
			defer h.close()
			h.running(t)
			h.slowStop(t)
			first := h.do(t, "restart", 1)
			if first.Phase == "done" {
				t.Fatal("restart finished despite the slow stop")
			}
			want(t, h.do(t, "restart", 1), "done", "server_busy")
			want(t, h.result(t, h.send(t, "stop")), "done", "server_busy")
		})
	})
	t.Run("kill during the stop part cancels the restart", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			h := newHarness(t, true)
			defer h.close()
			h.running(t)
			h.slowStop(t)
			restart := h.submit(t, lifecycleCommand(h.spec.GetServerId(), "restart", 1))
			kill := h.do(t, "kill", 0)
			want(t, kill, "done", "")
			want(t, h.result(t, restart), "done", "start_canceled")
			if h.state(t) != daemonv1.ServerState_SERVER_STATE_OFFLINE || h.rt.kills != 1 || h.rt.starts != 1 {
				t.Fatal("kill during the stop part", h.state(t), h.rt.kills, h.rt.starts)
			}
		})
	})
	t.Run("kill during the start part cancels the restart", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			h := newHarness(t, false)
			defer h.close()
			h.send(t, "create")
			restart := h.submit(t, lifecycleCommand(h.spec.GetServerId(), "restart", 1))
			if h.state(t) != daemonv1.ServerState_SERVER_STATE_STARTING {
				t.Fatal("restart not in its start part", h.state(t))
			}
			want(t, h.do(t, "kill", 0), "done", "")
			want(t, h.result(t, restart), "done", "start_canceled")
			if h.state(t) != daemonv1.ServerState_SERVER_STATE_OFFLINE {
				t.Fatal("not offline after kill", h.state(t))
			}
		})
	})
}

// AC-29: kill during a slow stop ends offline at once, bypassing the stop's
// kill deadline, and fails the waiting stop with start_canceled.
// AC: SPEC-0005 AC-29
func TestKillBypassesSlowStop(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, true)
		defer h.close()
		h.running(t)
		h.slowStop(t)
		stop := h.send(t, "stop")
		open := h.result(t, stop)
		kill := h.do(t, "kill", 0)
		want(t, kill, "done", "")
		if !kill.CompletedAt.Before(open.KillDeadline) {
			t.Fatal("kill waited for the stop's kill deadline")
		}
		want(t, h.result(t, stop), "done", "start_canceled")
		if h.state(t) != daemonv1.ServerState_SERVER_STATE_OFFLINE || h.rt.kills != 1 {
			t.Fatal("kill", h.state(t), h.rt.kills)
		}
		// A kill of an offline server succeeds at once.
		want(t, h.do(t, "kill", 0), "done", "")
		if h.rt.kills != 1 {
			t.Fatal("killed an offline server")
		}
	})
}

// AC-29: a crash after the durable stopped resumes with a start from a
// freshly pulled spec; the absolute deadlines are unchanged.
// AC: SPEC-0005 AC-29
func TestRestartCrashAfterStoppedResumes(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, true)
		defer h.close()
		h.running(t)
		h.m.options.Hook = func(p string, c *store.Command) error {
			if p == "before:applying_start" && c.Action == "restart" {
				return ErrCrash
			}
			return nil
		}
		c := lifecycleCommand(h.spec.GetServerId(), "restart", 1)
		if _, err := h.m.Submit(context.Background(), c); err != nil {
			t.Fatal(err)
		}
		if err := <-h.m.Errors; !errors.Is(err, ErrCrash) {
			t.Fatal(err)
		}
		h.m.Close()
		before := h.result(t, c)
		if before.Phase != "stopped" || before.StoppedAt.IsZero() || before.StartDeadline.IsZero() || before.KillDeadline.IsZero() {
			t.Fatal("journal after the crash", before)
		}
		h.spec.Generation = 2
		synctest.Sleep(5 * time.Second)
		h.o.Hook = nil
		m, err := New(context.Background(), h.o)
		if err != nil {
			t.Fatal(err)
		}
		h.m = m
		synctest.Wait()
		after := h.result(t, c)
		want(t, after, "done", "")
		if !after.KillDeadline.Equal(before.KillDeadline) || !after.ExecutionDeadline.Equal(before.ExecutionDeadline) || !after.StartDeadline.Equal(before.StartDeadline) || !after.StoppedAt.Equal(before.StoppedAt) {
			t.Fatal("a deadline moved across the restart", before, after)
		}
		servers, _ := h.s.Servers(context.Background())
		if spec, _ := servers[0].ServerSpec(); spec.GetGeneration() != 2 || h.state(t) != daemonv1.ServerState_SERVER_STATE_RUNNING {
			t.Fatal("resume did not start with the pulled spec", spec.GetGeneration(), h.state(t))
		}
	})
}

// AC-29: the D50 deadlines are fixed at acceptance (kill and execution) and
// on the entry into the start part (start).
// AC: SPEC-0005 AC-29
func TestRestartDeadlines(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, true)
		defer h.close()
		h.running(t)
		h.slowStop(t)
		accepted := time.Now()
		r := h.do(t, "restart", 1)
		stop := time.Duration(h.spec.GetStopTimeoutSeconds()) * time.Second
		start := time.Duration(h.spec.GetStartupTimeoutSeconds()) * time.Second
		if !r.KillDeadline.Equal(accepted.Add(stop)) || !r.ExecutionDeadline.Equal(accepted.Add(stop+start+RestartSlack)) {
			t.Fatal("deadlines at acceptance", r.KillDeadline.Sub(accepted), r.ExecutionDeadline.Sub(accepted))
		}
		// The stop part ends at the kill deadline; start_deadline is set once
		// on the entry into the start part.
		synctest.Sleep(stop + time.Second)
		var done *store.Command
		for _, c := range []string{r.ID} {
			done, _ = h.s.Command(context.Background(), c)
		}
		if done.Phase != "done" || !done.KillDeadline.Equal(r.KillDeadline) || !done.StartDeadline.Equal(done.StoppedAt.Add(start)) {
			t.Fatal("start part deadlines", done)
		}
	})
}

// AC-28 (D30): a suspended spec refuses start, restart and install, and a
// running server whose pulled spec is suspended is stopped.
// AC: SPEC-0005 AC-28
func TestSuspendedSpec(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, true)
		defer h.close()
		h.send(t, "create")
		h.spec.Suspended, h.spec.Generation = true, 2
		for _, action := range []string{"start", "restart", "install"} {
			want(t, h.do(t, action, 2), "done", "server_suspended")
		}
		if h.rt.starts != 0 {
			t.Fatal("a suspended spec started")
		}
	})
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, true)
		defer h.close()
		h.running(t)
		h.spec.Suspended, h.spec.Generation = true, 2
		want(t, h.do(t, "start", 2), "done", "server_suspended")
		if h.state(t) != daemonv1.ServerState_SERVER_STATE_OFFLINE || h.rt.stops != 1 {
			t.Fatal("running suspended server not stopped", h.state(t), h.rt.stops)
		}
	})
}

// The journal carries the restart's outcome like a start's (D50).
func TestRestartResultCarriesStartOutcome(t *testing.T) {
	out, _ := proto.Marshal(&daemonv1.StartOutcome{ArgvTruncated: true})
	for _, action := range []string{"start", "restart"} {
		c := &store.Command{ID: ids.New(ids.Command), Action: action, Phase: "done", Outcome: daemonv1.CommandOutcome_COMMAND_OUTCOME_SUCCEEDED, StartOutcome: out}
		if !c.Result().GetStart().GetArgvTruncated() {
			t.Fatal(action, "result without StartOutcome")
		}
	}
}

// Codex review R4 (regression): an occupied host binding at Docker start
// (allocation_in_use from the runtime, container removed) is the start's
// result, not runtime_failed through observation recovery.
type bindFailRuntime struct{ *fakeRuntime }

func (f bindFailRuntime) Start(ctx context.Context, id string) error {
	_ = f.Remove(ctx, id)
	return runtime.Failure("allocation_in_use")
}
func TestStartBindFailureKeepsCatalogCode(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, true)
		defer h.close()
		h.m.Close()
		h.o.Runtime = bindFailRuntime{h.rt}
		m, err := New(context.Background(), h.o)
		if err != nil {
			t.Fatal(err)
		}
		h.m = m
		h.send(t, "create")
		c := h.send(t, "start")
		got := h.result(t, c)
		if got.ErrorCode != "allocation_in_use" {
			t.Fatalf("want allocation_in_use, got %s (phase=%s)", got.ErrorCode, got.Phase)
		}
	})
}

// toggledBindRuntime fails Docker starts with a catalog code once armed and
// removes the container, as the Docker runtime does for a bind failure.
type toggledBindRuntime struct {
	*fakeRuntime
	mu   *sync.Mutex
	code *string
}

func (f toggledBindRuntime) Start(ctx context.Context, id string) error {
	f.mu.Lock()
	code := *f.code
	f.mu.Unlock()
	if code == "" {
		return f.fakeRuntime.Start(ctx, id)
	}
	_ = f.Remove(ctx, id)
	return runtime.Failure(code)
}

// R4: the restart start part and allocation_unavailable keep their catalog
// code too; the server ends offline without observation recovery and the
// next start works.
func TestRestartBindFailureKeepsCatalogCode(t *testing.T) {
	for _, code := range []string{"allocation_in_use", "allocation_unavailable"} {
		synctest.Test(t, func(t *testing.T) {
			h := newHarness(t, true)
			defer h.close()
			h.m.Close()
			var mu sync.Mutex
			armed := ""
			h.o.Runtime = toggledBindRuntime{fakeRuntime: h.rt, mu: &mu, code: &armed}
			m, err := New(context.Background(), h.o)
			if err != nil {
				t.Fatal(err)
			}
			h.m = m
			h.running(t)
			mu.Lock()
			armed = code
			mu.Unlock()
			want(t, h.do(t, "restart", 1), "done", code)
			if h.state(t) != daemonv1.ServerState_SERVER_STATE_OFFLINE {
				t.Fatal("state after the refused start", h.state(t))
			}
			servers, _ := h.s.Servers(context.Background())
			if servers[0].ObservationFailed || servers[0].ContainerID != "" || len(servers[0].Ports) != 0 {
				t.Fatal("record after the refused start", servers[0])
			}
			mu.Lock()
			armed = ""
			mu.Unlock()
			want(t, h.do(t, "start", 1), "done", "")
		})
	}
}

// A restart that could not start the server again leaves it running.
//
// Task: TASK-0558 AC-03
func TestRestartWithAnUnknownTimezone(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		e := newEggHarness(t, true)
		defer e.close()
		zones := "Asia/Tokyo"
		e.o.Egg.KnownZone = func(name string) bool { return name == zones }
		e.restart(t)
		e.installed(t)
		e.send(t, "start")
		e.wantState(t, running)
		restart := func(zone string) *daemonv1.Command {
			e.spec.Timezone, e.spec.Generation = new(zone), e.spec.GetGeneration()+1
			c := &daemonv1.Command{CommandId: ids.New(ids.Command), ExpiresAt: command(e.spec.GetServerId(), "stop").GetExpiresAt(), Action: &daemonv1.Command_RestartServer{RestartServer: &daemonv1.RestartServer{ServerId: e.spec.GetServerId(), Generation: e.spec.GetGeneration()}}}
			e.submit(t, c)
			synctest.Wait()
			return c
		}
		starts := e.rt.starts
		want(t, e.result(t, restart("Mars/Base")), "done", codeZoneUnknown)
		e.wantState(t, running)
		if e.rt.stops != 0 || e.rt.kills != 0 || e.rt.starts != starts {
			t.Fatalf("stops %d, kills %d, starts %d → %d", e.rt.stops, e.rt.kills, starts, e.rt.starts)
		}
		// The daemon ends at point and starts again.
		crash := func(point, zone string) {
			e.m.options.Hook = func(p string, c *store.Command) error {
				if p == point && c.Action == "restart" {
					return ErrCrash
				}
				return nil
			}
			c := restart(zone)
			if err := <-e.m.Errors; !errors.Is(err, ErrCrash) {
				t.Fatal(err)
			}
			zones = "" // unknown at the latest now
			e.restart(t)
			synctest.Wait()
			want(t, e.result(t, c), "done", codeZoneUnknown)
			zones = "Asia/Tokyo"
		}
		crash("after:accepted", "Mars/Base")
		e.wantState(t, running)
		if e.rt.stops != 0 || e.rt.kills != 0 || e.rt.starts != starts {
			t.Fatalf("after a crash: stops %d, kills %d, starts %d → %d", e.rt.stops, e.rt.kills, starts, e.rt.starts)
		}
		want(t, e.result(t, restart("Asia/Tokyo")), "done", "")
		e.wantState(t, running)
		if e.rt.starts != starts+1 {
			t.Fatalf("starts %d → %d", starts, e.rt.starts)
		}
		// Once the stop has begun it goes on: the process may have the signal.
		crash("before:stop", "Asia/Tokyo")
		e.wantState(t, daemonv1.ServerState_SERVER_STATE_OFFLINE)
	})
}
