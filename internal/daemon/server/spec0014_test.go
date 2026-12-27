package server

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"testing/synctest"
	"time"
	"unicode"
	"unicode/utf8"

	gen "github.com/halvo/halvo/gen/activity"
	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/gen/ws"
	"github.com/halvo/halvo/internal/daemon/activity"
	"github.com/halvo/halvo/internal/daemon/backup"
	"github.com/halvo/halvo/internal/daemon/console"
	"github.com/halvo/halvo/internal/daemon/datadir"
	"github.com/halvo/halvo/internal/daemon/fs"
	"github.com/halvo/halvo/internal/daemon/runtime"
	"github.com/halvo/halvo/internal/daemon/store"
	"github.com/halvo/halvo/internal/shared/ids"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// SPEC-0014 D56 (AC-05): a config file whose parser this daemon does not
// know is skipped with config_patch_failed in the log; the other files are
// patched and the start succeeds.
// AC: SPEC-0014 AC-05
func TestUnknownConfigParserIsSkipped(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		e := newEggHarness(t, true)
		defer e.close()
		var logs syncBuffer
		e.o.Logger = slog.New(slog.NewJSONHandler(&logs, nil))
		e.restart(t)
		e.spec.ConfigFiles = append(e.spec.ConfigFiles, &daemonv1.ConfigFile{Path: "config/unknown.cfg", Parser: 99, Create: true, Edits: []*daemonv1.ConfigEdit{{Key: "section.key", Value: "x", Type: daemonv1.ConfigValueType_CONFIG_VALUE_TYPE_STRING}}})
		e.installed(t)
		dir := e.volumes.Mountpoint(e.spec.GetServerId())
		if err := os.WriteFile(filepath.Join(dir, "server.properties"), []byte("level=a\n"), 0600); err != nil {
			t.Fatal(err)
		}
		c := e.send(t, "start")
		synctest.Wait()
		if got := e.result(t, c); got.Phase != "done" || got.ErrorCode != "" {
			t.Fatalf("start %+v", got)
		}
		if b, _ := os.ReadFile(filepath.Join(dir, "server.properties")); string(b) != "level=b\nserver-port=25565\n" { //nolint:gosec // test path
			t.Fatalf("known file not patched: %q", b)
		}
		if _, err := os.Stat(filepath.Join(dir, "config", "unknown.cfg")); !os.IsNotExist(err) {
			t.Fatal("the unknown parser's file was created", err)
		}
		out := logs.String()
		if !strings.Contains(out, `"error_code":"config_patch_failed"`) || !strings.Contains(out, `"path":"config/unknown.cfg"`) {
			t.Fatalf("no config_patch_failed warning: %s", out)
		}
	})
}

// serverRecord is the journaled record of the harness server.
func (h *harness) serverRecord(t *testing.T) *store.Server {
	t.Helper()
	servers, err := h.s.Servers(context.Background())
	if err != nil || len(servers) != 1 {
		t.Fatalf("servers: %v %v", servers, err)
	}
	return servers[0]
}

// crashHarness records activity like activityHarness but keeps the spec's
// crash policy (unset reads as enabled, clean_exit_is_crash).
func crashHarness(t *testing.T, policy *daemonv1.CrashPolicy) *harness {
	t.Helper()
	h := newHarness(t, true)
	h.m.Close()
	h.spec.CrashPolicy = policy
	h.o.Activity = &activity.Recorder{Sink: h.s}
	h.restartDaemon(t)
	return h
}

func (h *harness) restartDaemon(t *testing.T) {
	t.Helper()
	h.m.Close()
	m, err := New(context.Background(), h.o)
	if err != nil {
		t.Fatal(err)
	}
	h.m = m
	synctest.Wait()
}

// decisions lists the restart_decision of every buffered server:crashed.
func decisions(t *testing.T, h *harness) []string {
	t.Helper()
	batch, _, err := h.s.ActivityBatch(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, ev := range batch.GetEvents() {
		if ev.GetEvent() != string(gen.ServerCrashed) {
			continue
		}
		v, err := activity.Values(ev)
		if err != nil {
			t.Fatal(err)
		}
		d, _ := v["restart_decision"].(string)
		out = append(out, d)
	}
	return out
}

// SPEC-0014 AC-05, D1, D37, D63: an unrequested exit restarts the server
// through the normal start path; a crash within 60 s of the previous one
// leaves it offline and crash-locked, and the lock and the last crash time
// survive a daemon restart; a manual start clears the lock.
// AC: SPEC-0014 AC-05
func TestCrashRestartAndPersistedLock(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := crashHarness(t, nil)
		defer h.close()
		h.send(t, "create")
		h.send(t, "start")
		starts := h.rt.count(&h.rt.starts)
		h.rt.exitNow(3)
		synctest.Wait()
		if h.state(t) != daemonv1.ServerState_SERVER_STATE_RUNNING || h.rt.count(&h.rt.starts) != starts+1 {
			t.Fatalf("not restarted: %v starts %d→%d", h.state(t), starts, h.rt.count(&h.rt.starts))
		}
		first := h.serverRecord(t).Crash
		if first == nil || first.Decision != activity.DecisionRestarted || first.Locked || first.ExitCode != 3 || first.OOM {
			t.Fatalf("first crash %+v", first)
		}
		// The daemon restarts between the two crashes: the lock is decided
		// from the journaled crash time.
		h.restartDaemon(t)
		synctest.Sleep(30 * time.Second)
		h.rt.exitNow(4)
		synctest.Wait()
		second := h.serverRecord(t).Crash
		if h.state(t) != daemonv1.ServerState_SERVER_STATE_OFFLINE || h.rt.count(&h.rt.starts) != starts+1 || second == nil || !second.Locked || second.Decision != activity.DecisionCrashLocked || second.ExitCode != 4 {
			t.Fatalf("second crash within 60 s: %v starts %d crash %+v", h.state(t), h.rt.count(&h.rt.starts), second)
		}
		if got := decisions(t, h); !slices.Equal(got, []string{activity.DecisionRestarted, activity.DecisionCrashLocked}) {
			t.Fatalf("restart decisions %v", got)
		}
		// The lock survives a daemon restart and nothing starts on its own.
		h.restartDaemon(t)
		synctest.Sleep(2 * time.Minute)
		if rec := h.serverRecord(t); !rec.Crash.Locked || h.state(t) != daemonv1.ServerState_SERVER_STATE_OFFLINE || h.rt.count(&h.rt.starts) != starts+1 {
			t.Fatalf("lock lost over a daemon restart: %+v %v", rec.Crash, h.state(t))
		}
		// A manual start clears the lock; a crash more than 60 s after the
		// previous one restarts again.
		h.send(t, "start")
		if rec := h.serverRecord(t); rec.Crash.Locked || h.state(t) != daemonv1.ServerState_SERVER_STATE_RUNNING {
			t.Fatalf("manual start: %+v %v", rec.Crash, h.state(t))
		}
		synctest.Sleep(61 * time.Second)
		h.rt.exitNow(5)
		synctest.Wait()
		if rec := h.serverRecord(t); rec.Crash.Decision != activity.DecisionRestarted || h.state(t) != daemonv1.ServerState_SERVER_STATE_RUNNING {
			t.Fatalf("third crash: %+v %v", rec.Crash, h.state(t))
		}
	})
}

// D1, D38: crash_policy.enabled = false leaves the server offline with
// policy_disabled; a clean exit is a crash only with clean_exit_is_crash;
// an OOM kill is a crash.
func TestCrashPolicyCleanExitAndOOM(t *testing.T) {
	t.Run("disabled", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			h := crashHarness(t, &daemonv1.CrashPolicy{Enabled: false, CleanExitIsCrash: true})
			defer h.close()
			h.send(t, "create")
			h.send(t, "start")
			h.rt.exitNow(1)
			synctest.Wait()
			if rec := h.serverRecord(t); h.state(t) != daemonv1.ServerState_SERVER_STATE_OFFLINE || rec.Crash == nil || rec.Crash.Decision != activity.DecisionPolicyDisabled || rec.Crash.Locked {
				t.Fatalf("%v %+v", h.state(t), rec.Crash)
			}
		})
	})
	t.Run("clean exit is no crash", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			h := crashHarness(t, &daemonv1.CrashPolicy{Enabled: true, CleanExitIsCrash: false})
			defer h.close()
			h.send(t, "create")
			h.send(t, "start")
			h.rt.exitNow(0)
			synctest.Wait()
			if rec := h.serverRecord(t); h.state(t) != daemonv1.ServerState_SERVER_STATE_OFFLINE || rec.Crash != nil || len(decisions(t, h)) != 0 {
				t.Fatalf("clean exit: %v %+v", h.state(t), rec.Crash)
			}
		})
	})
	t.Run("clean exit is a crash by default", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			h := crashHarness(t, nil)
			defer h.close()
			h.send(t, "create")
			h.send(t, "start")
			h.rt.exitNow(0)
			synctest.Wait()
			if rec := h.serverRecord(t); h.state(t) != daemonv1.ServerState_SERVER_STATE_RUNNING || rec.Crash == nil || rec.Crash.ExitCode != 0 || rec.Crash.Decision != activity.DecisionRestarted {
				t.Fatalf("clean exit: %v %+v", h.state(t), rec.Crash)
			}
		})
	})
	t.Run("oom", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			h := crashHarness(t, nil)
			defer h.close()
			h.send(t, "create")
			h.send(t, "start")
			h.rt.mu.Lock()
			h.rt.process.container.OOMKilled = true
			h.rt.exitLocked(137)
			h.rt.mu.Unlock()
			synctest.Wait()
			if rec := h.serverRecord(t); rec.Crash == nil || !rec.Crash.OOM || rec.Crash.ExitCode != 137 || rec.Crash.Decision != activity.DecisionRestarted {
				t.Fatalf("oom: %+v", rec.Crash)
			}
		})
	})
}

// D38: an exit with a journaled stop reason is never a crash, never
// restarted and never crash-locked: the panel's stop, kill, restart and
// delete (schedules send the same commands) and every internal stop the
// daemon journals (disk quota, disk reserve, loop-volume migration,
// suspension, transfer, start timeout fence); a daemon shutdown stops
// nothing.
func TestJournaledStopIsNoCrash(t *testing.T) {
	for _, reason := range []string{"stop", "kill", "restart", "delete", "internal-stop:disk:", "internal-stop:reserve:", "internal-stop:migration:", "internal-stop:suspended:", "internal-stop:transfer:", "shutdown"} {
		t.Run(reason, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				h := crashHarness(t, nil)
				defer h.close()
				h.send(t, "create")
				h.send(t, "start")
				switch {
				case reason == "shutdown":
					h.restartDaemon(t)
				case strings.HasPrefix(reason, "internal-stop:"):
					if err := h.m.InternalStop(context.Background(), h.spec.GetServerId(), reason); err != nil {
						t.Fatal(err)
					}
					synctest.Wait()
				case reason == "stop":
					h.send(t, "stop")
				default:
					h.submit(t, lifecycleCommand(h.spec.GetServerId(), reason, 1))
				}
				synctest.Sleep(time.Minute)
				if got := decisions(t, h); len(got) != 0 {
					t.Fatalf("%s recorded as a crash: %v", reason, got)
				}
				servers, err := h.s.Servers(context.Background())
				if err != nil {
					t.Fatal(err)
				}
				for _, s := range servers {
					if s.Crash != nil {
						t.Fatalf("%s journaled a crash: %+v", reason, s.Crash)
					}
				}
				for _, c := range h.openCommands(t) {
					if isCrashStart(c) {
						t.Fatalf("%s queued a crash start", reason)
					}
				}
			})
		})
	}
}

// openCommands lists every journaled command, internal ones included.
func (h *harness) openCommands(t *testing.T) []*store.Command {
	t.Helper()
	commands, err := h.s.Commands(context.Background(), time.Time{}, 1000)
	if err != nil {
		t.Fatal(err)
	}
	return commands
}

// Negative case 1: a stop request racing with a crash never auto-restarts,
// whichever of the two the actor sees first.
func TestStopRacingWithCrashNeverRestarts(t *testing.T) {
	for i := range 16 {
		t.Run(strconv.Itoa(i), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				h := crashHarness(t, nil)
				defer h.close()
				h.send(t, "create")
				h.send(t, "start")
				starts := h.rt.count(&h.rt.starts)
				h.m.mu.Lock()
				a := h.m.actors[h.spec.GetServerId()]
				h.m.mu.Unlock()
				// Hold the actor, then queue the exit and the stop together.
				hold, release := make(chan struct{}), make(chan struct{})
				go func() {
					_ = a.call(context.Background(), func() error { close(hold); <-release; return nil })
				}()
				<-hold
				h.rt.exitNow(3)
				synctest.Wait()
				stop := command(h.spec.GetServerId(), "stop")
				replied := make(chan error, 1)
				go func() { _, err := h.m.Submit(context.Background(), stop); replied <- err }()
				synctest.Wait()
				close(release)
				if err := <-replied; err != nil {
					t.Fatal(err)
				}
				synctest.Sleep(time.Minute)
				if h.state(t) != daemonv1.ServerState_SERVER_STATE_OFFLINE || h.rt.count(&h.rt.starts) != starts {
					t.Fatalf("restarted after a racing stop: %v starts %d→%d", h.state(t), starts, h.rt.count(&h.rt.starts))
				}
				for _, c := range h.openCommands(t) {
					if isCrashStart(c) && c.Phase != "done" {
						t.Fatalf("open crash start %+v", c)
					}
				}
			})
		})
	}
}

// D38: a reinstall stops a running server through its journaled internal
// stop; that exit is no crash.
func TestReinstallStopIsNoCrash(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		e := newEggHarness(t, true)
		defer e.close()
		e.installed(t)
		e.send(t, "start")
		if e.state(t) != daemonv1.ServerState_SERVER_STATE_RUNNING {
			t.Fatal("not running")
		}
		starts := e.rt.count(&e.rt.starts)
		e.submit(t, installCommand(e.spec.GetServerId(), true))
		synctest.Wait()
		synctest.Sleep(time.Minute)
		if rec := e.serverRecord(t); rec.Crash != nil || e.rt.count(&e.rt.starts) != starts || e.rt.count(&e.rt.stops) == 0 {
			t.Fatalf("reinstall stop counted as a crash: %+v starts %d→%d", rec.Crash, starts, e.rt.count(&e.rt.starts))
		}
	})
}

// dropAttachments ends every attach stream of the container while it keeps
// running (a lost stream, SPEC-0014 D2).
func (f *fakeRuntime) dropAttachments() {
	f.mu.Lock()
	attachments := append([]*fakeAttachment(nil), f.process.attachments...)
	f.mu.Unlock()
	for _, a := range attachments {
		_ = a.Close()
	}
}

func (f *fakeRuntime) attachCount() int { f.mu.Lock(); defer f.mu.Unlock(); return f.attaches }

// count reads one of the fake's counters under its lock (a kill runs on
// its own goroutine).
func (f *fakeRuntime) count(n *int) int { f.mu.Lock(); defer f.mu.Unlock(); return *n }

// consoleStates drains the console_state messages of a subscription.
func consoleStates(queue <-chan ws.ServerMessage) []ws.ServerConsoleStateState {
	var out []ws.ServerConsoleStateState
	for {
		select {
		case m := <-queue:
			if s, ok := m.(ws.ServerConsoleState); ok {
				out = append(out, s.State)
			}
		default:
			return out
		}
	}
}

// SPEC-0014 AC-05, D2: a lost attach stream of a running container is
// reattached after 1 s, 2 s and 4 s, at most 3 times per 5 minutes; then the
// console is detached while the state still follows Docker, and the next
// attempt after the window reattaches it.
// AC: SPEC-0014 AC-05
func TestReattachBackoffThenDetached(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, true)
		defer h.close()
		h.spec.CrashPolicy = &daemonv1.CrashPolicy{}
		h.send(t, "create")
		h.send(t, "start")
		pipeline, _ := h.m.Pipeline(h.spec.GetServerId())
		_, _, queue, unsubscribe := pipeline.Subscribe()
		defer unsubscribe()
		base := h.rt.attachCount()
		h.rt.mu.Lock()
		h.rt.attachErrors = 3
		h.rt.mu.Unlock()
		h.rt.dropAttachments()
		synctest.Wait()
		for _, step := range []struct {
			wait     time.Duration
			attaches int
		}{{999 * time.Millisecond, 0}, {time.Millisecond, 1}, {2 * time.Second, 2}, {4 * time.Second, 3}} {
			synctest.Sleep(step.wait)
			if got := h.rt.attachCount() - base; got != step.attaches {
				t.Fatalf("after %v: %d attempts, want %d", step.wait, got, step.attaches)
			}
		}
		if !pipeline.Detached() || !slices.Equal(consoleStates(queue), []ws.ServerConsoleStateState{ws.ServerConsoleStateStateDetached}) {
			t.Fatal("not detached after three failed attempts")
		}
		if h.state(t) != daemonv1.ServerState_SERVER_STATE_RUNNING {
			t.Fatal("a detached console changed the state", h.state(t))
		}
		// No fourth attempt within the window; the next one after it.
		synctest.Sleep(4*time.Minute + 50*time.Second)
		if got := h.rt.attachCount() - base; got != 3 {
			t.Fatalf("attempt within the 5-minute window: %d", got)
		}
		h.rt.emit("during the gap")
		synctest.Sleep(10 * time.Second)
		if got := h.rt.attachCount() - base; got != 4 || pipeline.Detached() {
			t.Fatalf("no reattach after the window: %d detached %v", got, pipeline.Detached())
		}
		if !slices.Equal(consoleStates(queue), []ws.ServerConsoleStateState{ws.ServerConsoleStateStateAttached}) {
			t.Fatal("no attached console_state")
		}
		// The gap's output came from the log; live output and stdin use the
		// new stream.
		if err := h.m.Input(context.Background(), h.spec.GetServerId(), "hello"); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		lines := strings.Join(pipelineLines(pipeline), "\n")
		if strings.Count(lines, "during the gap") != 1 || !strings.Contains(lines, "echo: hello") {
			t.Fatalf("console after the reattach: %q", lines)
		}
		// The state still follows Docker: the exit ends the server.
		h.rt.exitNow(0)
		synctest.Wait()
		if h.state(t) != daemonv1.ServerState_SERVER_STATE_OFFLINE {
			t.Fatal("exit not observed", h.state(t))
		}
	})
}

// D2: an exit that ends the stream is no stream loss; a detached console
// follows the container's exit and is attached again for the next start.
func TestDetachedConsoleFollowsExit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, true)
		defer h.close()
		h.spec.CrashPolicy = &daemonv1.CrashPolicy{}
		h.send(t, "create")
		h.send(t, "start")
		pipeline, _ := h.m.Pipeline(h.spec.GetServerId())
		base := h.rt.attachCount()
		h.rt.mu.Lock()
		h.rt.attachErrors = 10
		h.rt.mu.Unlock()
		h.rt.dropAttachments()
		synctest.Sleep(8 * time.Second)
		if !pipeline.Detached() {
			t.Fatal("not detached")
		}
		h.rt.exitNow(3)
		synctest.Wait()
		if h.state(t) != daemonv1.ServerState_SERVER_STATE_OFFLINE || pipeline.Detached() {
			t.Fatalf("exit while detached: %v detached %v", h.state(t), pipeline.Detached())
		}
		synctest.Sleep(10 * time.Minute)
		if got := h.rt.attachCount() - base; got != 3 {
			t.Fatalf("reattach attempts after the exit: %d", got)
		}
		h.rt.mu.Lock()
		h.rt.attachErrors = 0
		h.rt.mu.Unlock()
		h.send(t, "start")
		if h.state(t) != daemonv1.ServerState_SERVER_STATE_RUNNING || pipeline.Detached() {
			t.Fatal("next start", h.state(t))
		}
	})
}

// pipelineLines is the console backlog.
func pipelineLines(p *console.Pipeline) []string {
	_, lines, _, unsubscribe := p.Subscribe()
	unsubscribe()
	return lines
}

// SPEC-0014 AC-05, D37 (review M1 of TASK-0128): ServerRuntimeReport is
// built for every known server; after a connect all are sent, then only the
// changed ones. Fields 3–6 describe the last crash only: a requested stop
// leaves them unchanged, and the decision is never NOT_A_CRASH.
// AC: SPEC-0014 AC-05
func TestServerRuntimeReports(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := crashHarness(t, nil)
		defer h.close()
		h.send(t, "create")
		h.send(t, "start")
		all := h.m.ServerRuntime(true)
		if len(all) != 1 || all[0].GetServerId() != h.spec.GetServerId() || all[0].GetLastCrashAt() != nil || all[0].GetRestartDecision() != daemonv1.RestartDecision_RESTART_DECISION_UNSPECIFIED || all[0].GetIoWeightState() != daemonv1.IoWeightState_IO_WEIGHT_STATE_UNSUPPORTED {
			t.Fatalf("initial reports %v", all)
		}
		if changed := h.m.ServerRuntime(false); len(changed) != 0 {
			t.Fatalf("unchanged reports sent again: %v", changed)
		}
		if orphans, err := h.m.Orphans(context.Background()); err != nil || len(orphans) != 0 {
			t.Fatalf("a known server's container is no orphan: %v %v", orphans, err)
		}
		crashedAt := time.Now()
		h.rt.exitNow(7)
		synctest.Wait()
		select {
		case <-h.m.ServerRuntimeChanged():
		default:
			t.Fatal("no change signal")
		}
		changed := h.m.ServerRuntime(false)
		if len(changed) != 1 || !changed[0].GetLastCrashAt().AsTime().Equal(crashedAt) || changed[0].GetLastExitCode() != 7 || changed[0].GetRestartDecision() != daemonv1.RestartDecision_RESTART_DECISION_RESTARTED || changed[0].GetCrashLocked() || changed[0].GetLastOom() {
			t.Fatalf("crash report %v", changed)
		}
		crash := proto.Clone(changed[0]).(*daemonv1.ServerRuntimeReport)
		h.send(t, "stop")
		h.send(t, "start")
		if r := h.m.ServerRuntime(true); len(r) != 1 || !proto.Equal(r[0], crash) {
			t.Fatalf("a requested stop changed the crash fields: %v", r)
		}
		// A crash within 60 s locks; the report says so.
		h.rt.exitNow(9)
		synctest.Wait()
		synctest.Sleep(time.Second)
		h.rt.exitNow(9)
		synctest.Wait()
		if r := h.m.ServerRuntime(false); len(r) != 1 || !r[0].GetCrashLocked() || r[0].GetRestartDecision() != daemonv1.RestartDecision_RESTART_DECISION_CRASH_LOCKED {
			t.Fatalf("locked report %v", r)
		}
		// console_detached follows the attach state.
		h.send(t, "start")
		h.rt.mu.Lock()
		h.rt.attachErrors = 3
		h.rt.mu.Unlock()
		h.rt.dropAttachments()
		synctest.Sleep(8 * time.Second)
		if r := h.m.ServerRuntime(false); len(r) != 1 || !r[0].GetConsoleDetached() || r[0].GetCrashLocked() {
			t.Fatalf("detached report %v", r)
		}
		// A deleted server has no report any more.
		h.submit(t, lifecycleCommand(h.spec.GetServerId(), "delete", 1))
		synctest.Sleep(time.Minute)
		if r := h.m.ServerRuntime(true); len(r) != 0 {
			t.Fatalf("report of a deleted server %v", r)
		}
	})
}

// SPEC-0014 AC-05, D23, D49: on a node whose data device supports IO
// weights the container is created with the spec's io_weight (0 reads as
// 500) and reported applied; a changed weight is pending until the next
// container; an unsupported node applies none.
// AC: SPEC-0014 AC-05
func TestIOWeightAppliedPendingUnsupported(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, true)
		defer h.close()
		h.m.Close()
		var supported atomic.Bool
		supported.Store(true)
		h.o.Resources.IOWeight = supported.Load
		h.spec.IoWeight = 300
		h.restartDaemon(t)
		h.send(t, "create")
		h.send(t, "start")
		state := func() daemonv1.IoWeightState {
			t.Helper()
			r := h.m.ServerRuntime(true)
			if len(r) != 1 {
				t.Fatalf("reports %v", r)
			}
			return r[0].GetIoWeightState()
		}
		h.rt.mu.Lock()
		last := h.rt.launches[len(h.rt.launches)-1]
		h.rt.mu.Unlock()
		if last.IOWeight != 300 || state() != daemonv1.IoWeightState_IO_WEIGHT_STATE_APPLIED || h.serverRecord(t).IOWeight != 300 {
			t.Fatalf("applied: launch %d state %v", last.IOWeight, state())
		}
		// A new generation with another weight is pending until a restart.
		h.spec.IoWeight, h.spec.Generation = 0, 2
		h.submit(t, lifecycleCommand(h.spec.GetServerId(), "start", 2))
		if state() != daemonv1.IoWeightState_IO_WEIGHT_STATE_PENDING {
			t.Fatalf("changed weight: %v", state())
		}
		h.submit(t, lifecycleCommand(h.spec.GetServerId(), "restart", 2))
		h.rt.mu.Lock()
		last = h.rt.launches[len(h.rt.launches)-1]
		h.rt.mu.Unlock()
		if last.IOWeight != 500 || state() != daemonv1.IoWeightState_IO_WEIGHT_STATE_APPLIED {
			t.Fatalf("after the restart: launch %d state %v", last.IOWeight, state())
		}
		// Unsupported: no weight at create, reported unsupported.
		supported.Store(false)
		h.submit(t, lifecycleCommand(h.spec.GetServerId(), "restart", 2))
		h.rt.mu.Lock()
		last = h.rt.launches[len(h.rt.launches)-1]
		h.rt.mu.Unlock()
		if last.IOWeight != 0 || state() != daemonv1.IoWeightState_IO_WEIGHT_STATE_UNSUPPORTED {
			t.Fatalf("unsupported: launch %d state %v", last.IOWeight, state())
		}
		// Review L3: a weight Docker discards (no io controller for its
		// cgroup) is reported pending, never applied.
		supported.Store(true)
		h.rt.mu.Lock()
		h.rt.discardIOWeight = true
		h.rt.mu.Unlock()
		h.submit(t, lifecycleCommand(h.spec.GetServerId(), "restart", 2))
		if state() != daemonv1.IoWeightState_IO_WEIGHT_STATE_PENDING || h.serverRecord(t).IOWeight != 0 {
			t.Fatalf("discarded weight reported %v", state())
		}
	})
}

// Labeled is the fake inventory: the process container and the extras.
func (f *fakeRuntime) Labeled(context.Context) ([]runtime.Labeled, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := append([]runtime.Labeled(nil), f.labeled...)
	if f.process != nil {
		out = append(out, runtime.Labeled{ID: f.process.container.ID, Name: "halvo-" + f.process.container.ServerID, ServerID: f.process.container.ServerID})
	}
	return out, nil
}

// SPEC-0014 AC-05, D2, negative case 2: a labeled container whose server
// the daemon does not know is reported as an orphan and never marked
// offline, stopped or deleted; a known server's container is no orphan;
// over-long label values are cut to the contract bounds.
// AC: SPEC-0014 AC-05
func TestOrphansReportedAndUntouched(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, err := store.Open(context.Background(), t.TempDir(), 1)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = s.Close() }()
		unknown := ids.New(ids.Server)
		rt := &fakeRuntime{ready: true, labeled: []runtime.Labeled{
			{ID: strings.Repeat("c", 80), Name: strings.Repeat("n", 200), ServerID: "not-a-server-id-but-a-very-long-label"},
			// Review M2: control, format and invalid bytes in Docker values.
			{ID: "ctl\x1b[2J", Name: "evil\x1b]0;x\x07name\u202e\x7f" + strings.Repeat("é", 70), ServerID: "srv\x00\xff\u0085x"},
		}}
		rt.process = &fakeProcess{container: runtime.Container{ID: "orphan-container", ServerID: unknown, Generation: 1, Running: true, Pid: 7, StartedAt: time.Now()}, exit: make(chan struct{})}
		spec := testSpec()
		o := Options{Store: s, Runtime: rt, Policy: testPolicy(spec.GetImage()), Admission: runtime.NewAdmission(func(context.Context) (uint64, error) { return 1 << 50, nil }, 1<<30, 30<<20), GetSpec: func(_ context.Context, id string) (*daemonv1.ServerSpec, error) {
			if id != spec.GetServerId() {
				return nil, runtime.Failure("not_found")
			}
			return proto.Clone(spec).(*daemonv1.ServerSpec), nil
		}}
		m, err := New(context.Background(), o)
		if err != nil {
			t.Fatal(err)
		}
		defer m.Close()
		synctest.Sleep(5 * time.Minute)
		orphans, err := m.Orphans(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if len(orphans) != 3 {
			t.Fatalf("orphans %v", orphans)
		}
		// The panel's rule (TASK-0136 infra.ValidateNodeRuntime): bounded,
		// valid UTF-8, no C0 control or DEL; the daemon also drops C1 and
		// format characters.
		printable := func(s string) bool {
			return utf8.ValidString(s) && strings.IndexFunc(s, func(r rune) bool { return unicode.IsControl(r) || unicode.Is(unicode.Cf, r) }) < 0
		}
		byID := map[string]*daemonv1.OrphanContainer{}
		for _, o := range orphans {
			if len(o.GetContainerId()) > 64 || len(o.GetName()) > 128 || len(o.GetServerId()) > 30 {
				t.Fatalf("unbounded orphan %v", o)
			}
			if !printable(o.GetContainerId()) || !printable(o.GetName()) || !printable(o.GetServerId()) {
				t.Fatalf("unprintable orphan field %q %q %q", o.GetContainerId(), o.GetName(), o.GetServerId())
			}
			byID[o.GetContainerId()] = o
		}
		if o := byID["ctl?[2J"]; o == nil || !strings.HasPrefix(o.GetName(), "evil?]0;x?name??é") || o.GetServerId() != "srv???x" {
			t.Fatalf("sanitized orphan %v", orphans)
		}
		if o := byID["orphan-container"]; o == nil || o.GetServerId() != unknown || o.GetName() != "halvo-"+unknown {
			t.Fatalf("orphan %v", orphans)
		}
		rt.mu.Lock()
		touched := rt.kills+rt.stops+rt.starts != 0 || rt.process == nil || !rt.process.container.Running
		rt.mu.Unlock()
		if touched {
			t.Fatal("an orphan container was stopped, killed or removed")
		}
		hello, err := m.HelloSnapshot(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		for _, obs := range hello.GetServers() {
			if obs.GetServerId() == unknown {
				t.Fatal("orphan reported as a server observation", obs)
			}
		}
		if r := m.ServerRuntime(true); len(r) != 0 {
			t.Fatalf("runtime report for an orphan %v", r)
		}
	})
}

// TASK-0236 (replaces TASK-0235's test): the failed spec pull of an orphan
// (here the spec source answers with another server's spec,
// validation_failed, as in the Linux runtime test harness) is journaled as
// an ObservationFailed record without a spec, before and after a restart;
// the orphan is still reported and never stopped or removed. Nothing that
// lists the daemon's servers mistakes it for one: Hello and the runtime
// report hold only the known server, whose record is its own.
// AC: SPEC-0014 AC-05
func TestOrphanObservationFailureIsRecordedAndReported(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, true)
		defer h.close()
		if got := h.result(t, h.send(t, "create")); got.Phase != "done" || got.ErrorCode != "" {
			t.Fatalf("create %+v", got)
		}
		// The fake runtime holds one container: the known server's is
		// removed (it was never started) and the orphan's takes its place.
		if err := h.rt.Remove(context.Background(), ""); err != nil {
			t.Fatal(err)
		}
		unknown := ids.New(ids.Server)
		h.rt.mu.Lock()
		h.rt.process = &fakeProcess{container: runtime.Container{ID: "orphan-container", ServerID: unknown, Generation: 1, StartedAt: time.Now()}, exit: make(chan struct{})}
		h.rt.mu.Unlock()
		for restart := range 2 {
			h.restartDaemon(t)
			synctest.Sleep(5 * time.Minute)
			orphan, err := h.s.Server(context.Background(), unknown)
			if err != nil || orphan == nil || !orphan.ObservationFailed || len(orphan.Spec) != 0 {
				t.Fatalf("restart %d: orphan record %+v %v", restart, orphan, err)
			}
			orphans, err := h.m.Orphans(context.Background())
			if err != nil || len(orphans) != 1 || orphans[0].GetServerId() != unknown || orphans[0].GetContainerId() != "orphan-container" {
				t.Fatalf("restart %d: orphans %v %v", restart, orphans, err)
			}
			known, err := h.s.Server(context.Background(), h.spec.GetServerId())
			if err != nil || known == nil || known.ObservationFailed || len(known.Spec) == 0 {
				t.Fatalf("restart %d: known record %+v %v", restart, known, err)
			}
			observations, _, err := h.m.Hello(context.Background())
			if err != nil || len(observations) != 1 || observations[0].GetServerId() != h.spec.GetServerId() {
				t.Fatalf("restart %d: hello %v %v", restart, observations, err)
			}
			for _, r := range h.m.ServerRuntime(true) {
				if r.GetServerId() == unknown {
					t.Fatalf("restart %d: runtime report for the orphan %v", restart, r)
				}
			}
		}
		h.rt.mu.Lock()
		defer h.rt.mu.Unlock()
		if h.rt.process == nil || h.rt.process.container.ID != "orphan-container" || h.rt.starts != 0 || h.rt.stops != 0 || h.rt.kills != 0 {
			t.Fatalf("orphan touched: process %v starts %d stops %d kills %d", h.rt.process, h.rt.starts, h.rt.stops, h.rt.kills)
		}
	})
}

func netDevFile(rx, tx uint64) string {
	return "Inter-|   Receive |  Transmit\n face |bytes packets errs drop fifo frame compressed multicast|bytes packets errs drop fifo colls carrier compressed\n" +
		"    lo: 999 1 0 0 0 0 0 0 999 1 0 0 0 0 0 0\n" +
		"  eth0: " + strconv.FormatUint(rx, 10) + " 1 0 0 0 0 0 0 " + strconv.FormatUint(tx, 10) + " 1 0 0 0 0 0 0\n"
}

// SPEC-0014 AC-05, D22, D57: the sampler adds the container's network
// counters to ServerResources and the node's CPU usage to NodeResources; the
// console stats message carries the counters and the disk figures.
// AC: SPEC-0014 AC-05
func TestNetworkNodeAndConsoleStats(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		u := newUpdateHarness(t)
		defer u.close()
		u.running(t)
		mo := u.m.NewMonitor()
		proc := fstest.MapFS{
			"4242/net/dev": {Data: []byte(netDevFile(1000, 2000))},
			"stat":         {Data: []byte("cpu  100 0 100 800 0 0 0 0\ncpu0 1 1 1 1\ncpu1 1 1 1 1\n")},
		}
		mo.Proc = proc
		used := uint64(4096)
		mo.Disk = func(context.Context, string) (*uint64, uint64, daemonv1.DiskState, daemonv1.DiskSource, time.Time) {
			return &used, 1 << 30, daemonv1.DiskState_DISK_STATE_WARNING, daemonv1.DiskSource_DISK_SOURCE_SCAN, time.Now()
		}
		pipeline, _ := u.m.Pipeline(u.spec.GetServerId())
		mo.Tick(context.Background())
		synctest.Sleep(SampleInterval)
		proc["4242/net/dev"] = &fstest.MapFile{Data: []byte(netDevFile(5000, 7000))}
		proc["stat"] = &fstest.MapFile{Data: []byte("cpu  400 0 400 1200 0 0 0 0\ncpu0 1 1 1 1\ncpu1 1 1 1 1\n")}
		u.cg.mu.Lock()
		u.cg.files["memory.current"] = "1048576\n"
		u.cg.files["memory.max"] = "134217728\n"
		u.cg.files["io.stat"] = "8:0 rbytes=300 wbytes=400 rios=1 wios=1 dbytes=0 dios=0\n"
		u.cg.mu.Unlock()
		// A console client gets a sample at once and then every second, none
		// from the 10 s sampler (SPEC-0017 D7).
		_, _, queue, unsubscribe := pipeline.Subscribe()
		defer unsubscribe()
		synctest.Sleep(1500 * time.Millisecond)
		mo.Tick(context.Background())
		var stats []ws.ServerStats
	drain:
		for {
			select {
			case m := <-queue:
				if s, ok := m.(ws.ServerStats); ok {
					stats = append(stats, s)
				}
			default:
				break drain
			}
		}
		if len(stats) != 2 {
			t.Fatalf("stats %v", stats)
		}
		s := stats[1]
		if s.BlockIo == nil || s.BlockIo.ReadBytes != 300 || s.BlockIo.WriteBytes != 400 {
			t.Fatalf("block_io %+v", s.BlockIo)
		}
		if s.NetworkRxBytes != 5000 || s.NetworkTxBytes != 7000 || s.MemoryCurrentBytes != 1<<20 || s.MemoryMaxBytes != 128<<20 || s.DiskUsedBytes != 4096 || s.DiskState != ws.ServerStatsDiskStateWarning || s.Validate() != nil {
			t.Fatalf("stats %+v", s)
		}
		r := mo.Report(context.Background(), nil, func(context.Context) (*daemonv1.NodeResources, []*daemonv1.MigrationStatus) {
			return &daemonv1.NodeResources{MemoryTotalBytes: 8 << 30}, nil
		})
		if len(r.GetServers()) != 1 || r.GetServers()[0].GetNetworkRxBytes() != 5000 || r.GetServers()[0].GetNetworkTxBytes() != 7000 || r.GetServers()[0].GetIoReadBytes() != 300 || r.GetServers()[0].GetIoWriteBytes() != 400 {
			t.Fatalf("server resources %v", r.GetServers())
		}
		// 600 of 1000 jiffies busy on 2 CPUs.
		if r.GetNode().GetCpuUsagePermille() != 1200 || r.GetNode().GetMemoryTotalBytes() != 8<<30 {
			t.Fatalf("node resources %v", r.GetNode())
		}
	})
}

// blockingStorage is the datadir start step with a quota block (D-LIFE-10).
type blockingStorage struct{ exceeded atomic.Bool }

func (s *blockingStorage) Prepare(context.Context, string, int64) error {
	if s.exceeded.Load() {
		return runtime.Failure("quota_exceeded")
	}
	return nil
}
func (s *blockingStorage) Blocked(string) datadir.Failure { return "" }

// SPEC-0014 AC-05 item 2, D-LIFE-04 (SPEC-0004 D41, claimed by SPEC-0014
// D33): a live resource update of a running server applies without a
// restart and is no crash under the default crash policy; the next start
// recreates the container.
// AC: SPEC-0014 AC-05
func TestLiveUpdateIsNoRestartRegression(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		u := newUpdateHarness(t)
		defer u.close()
		u.running(t)
		starts, creates := u.rt.count(&u.rt.starts), u.rt.count(&u.rt.creates)
		r := u.update(t, updateCommand(u.spec.GetServerId(), u.limits(func(l *daemonv1.ServerLimits) { l.CpuPercent = 200 }), nil))
		if r.GetOutcome() != daemonv1.CommandOutcome_COMMAND_OUTCOME_SUCCEEDED || u.cg.get("cpu.weight") != "200" {
			t.Fatal("live update", r, u.cg.files)
		}
		if u.state(t) != daemonv1.ServerState_SERVER_STATE_RUNNING || u.rt.count(&u.rt.starts) != starts || u.rt.count(&u.rt.creates) != creates || u.serverRecord(t).Crash != nil {
			t.Fatalf("the live update restarted the server: starts %d→%d creates %d→%d", starts, u.rt.count(&u.rt.starts), creates, u.rt.count(&u.rt.creates))
		}
		u.send(t, "stop")
		u.send(t, "start")
		if u.rt.count(&u.rt.creates) != creates+1 {
			t.Fatal("the next start did not recreate the container", u.rt.count(&u.rt.creates))
		}
	})
}

// SPEC-0014 AC-05 item 2, D-LIFE-10 (SPEC-0004 D5, D68): a server over its
// disk limit is stopped with its stop method, then killed at the stop
// timeout, with the exit reason disk_quota_exceeded; that stop is no crash
// (D38), so nothing restarts it, and a start is refused with
// quota_exceeded while the quota is exceeded.
// AC: SPEC-0014 AC-05
func TestDiskLimitStopIsNoCrashRegression(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, true)
		defer h.close()
		h.m.Close()
		storage := &blockingStorage{}
		h.o.Egg.Storage = storage
		h.restartDaemon(t)
		h.send(t, "create")
		h.send(t, "start")
		if err := h.m.Input(context.Background(), h.spec.GetServerId(), "ignore-stop"); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		storage.exceeded.Store(true)
		if err := h.m.InternalStop(context.Background(), h.spec.GetServerId(), "internal-stop:disk:"); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		if h.state(t) != daemonv1.ServerState_SERVER_STATE_STOPPING || h.rt.count(&h.rt.stops) == 0 || h.rt.count(&h.rt.kills) != 0 {
			t.Fatalf("stop method first: %v stops %d kills %d", h.state(t), h.rt.count(&h.rt.stops), h.rt.count(&h.rt.kills))
		}
		synctest.Sleep(time.Duration(h.spec.GetStopTimeoutSeconds())*time.Second + time.Second)
		if h.state(t) != daemonv1.ServerState_SERVER_STATE_OFFLINE || h.rt.count(&h.rt.kills) != 1 {
			t.Fatalf("kill at the stop timeout: %v kills %d", h.state(t), h.rt.count(&h.rt.kills))
		}
		events, err := h.s.Events(context.Background(), 0, 1000)
		if err != nil {
			t.Fatal(err)
		}
		reason := daemonv1.ExitReason_EXIT_REASON_UNSPECIFIED
		for _, e := range events {
			if e.GetState() == daemonv1.ServerState_SERVER_STATE_OFFLINE && e.ExitReason != nil {
				reason = e.GetExitReason()
			}
		}
		if reason != daemonv1.ExitReason_EXIT_REASON_DISK_QUOTA_EXCEEDED {
			t.Fatal("exit reason", reason)
		}
		starts := h.rt.count(&h.rt.starts)
		synctest.Sleep(2 * time.Minute)
		if h.serverRecord(t).Crash != nil || h.rt.count(&h.rt.starts) != starts {
			t.Fatal("the disk stop was treated as a crash")
		}
		c := h.send(t, "start")
		if got := h.result(t, c); got.ErrorCode != "quota_exceeded" || h.rt.count(&h.rt.starts) != starts {
			t.Fatalf("start while exceeded: %+v", got)
		}
	})
}

// Review M1: a RestoreBackup that reaches the actor while a crash start is
// pending (accepted in the drain before the start runs) is refused
// server_busy, so no restore runs alongside the restart. The hook queues
// the restore right after the crash is journaled, so the order is fixed.
func TestRestoreDuringCrashStartIsRefused(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := crashHarness(t, nil)
		defer h.close()
		h.m.Close()
		b, err := backup.New(t.Context(), backup.Options{Store: h.s, BackupsDir: t.TempDir(), Ledger: fs.NewLedger(), Groups: restoreGroups{t.TempDir()}, Factory: func(backup.Mounts, *os.File) (backup.Runner, func(), error) { return nil, func() {}, nil }})
		if err != nil {
			t.Fatal(err)
		}
		defer b.Close()
		h.o.Backups = b
		id := h.spec.GetServerId()
		wire := &daemonv1.Command{CommandId: ids.New(ids.Command), ExpiresAt: timestamppb.New(time.Now().Add(time.Minute)), Action: &daemonv1.Command_RestoreBackup{RestoreBackup: &daemonv1.RestoreBackup{ServerId: id, RestoreId: ids.New(ids.Restore), BackupId: ids.New(ids.Backup), SnapshotId: strings.Repeat("a", 64), Mode: daemonv1.RestoreMode_RESTORE_MODE_REPLACE, RestoreSize: 8, Repository: &daemonv1.RepositoryAccess{RepositoryId: ids.New(ids.BackupRepository), Kind: daemonv1.RepositoryKind_REPOSITORY_KIND_NODE_LOCAL, Password: "public-test-password"}, Lease: &daemonv1.RepositoryLease{LeaseId: ids.New(ids.RepositoryLease), DurationSeconds: 3600}}}}
		reply := make(chan response, 1)
		var target atomic.Pointer[actor]
		h.o.Hook = func(point string, _ *store.Command) error {
			if a := target.Load(); point == "crash:start-due" && a != nil {
				a.mailbox <- request{ctx: context.Background(), command: wire, reply: reply}
			}
			return nil
		}
		h.restartDaemon(t)
		h.send(t, "create")
		h.send(t, "start")
		h.m.mu.Lock()
		a := h.m.actors[id]
		h.m.mu.Unlock()
		// The restore preconditions of a provisioned data directory.
		if err = a.call(context.Background(), func() error { a.record.VolumeReady, a.record.DataDir = true, true; return nil }); err != nil {
			t.Fatal(err)
		}
		starts := h.rt.count(&h.rt.starts)
		target.Store(a)
		h.rt.exitNow(3)
		synctest.Wait()
		r := <-reply
		if runtime.Code(r.err) != "server_busy" {
			t.Fatalf("restore accepted while a crash start was pending: %v %v", r.message, r.err)
		}
		if c, _ := h.s.Command(context.Background(), wire.GetCommandId()); c != nil {
			t.Fatalf("restore journaled: %+v", c)
		}
		if h.rt.count(&h.rt.starts) != starts+1 || h.state(t) != daemonv1.ServerState_SERVER_STATE_RUNNING {
			t.Fatal("the crash start did not run", h.state(t))
		}
	})
}

// Review M1, resume path: a crash start decided while the daemon was down
// passes the refusals of an accepted start too; a failed restore's durable
// fence refuses it (restore_incomplete) instead of starting the server.
func TestResumedCrashStartHonoursTheRestoreFence(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := crashHarness(t, nil)
		defer h.close()
		h.send(t, "create")
		h.send(t, "start")
		starts := h.rt.count(&h.rt.starts)
		h.m.Close()
		h.rt.exitNow(3)
		id := h.spec.GetServerId()
		if err := h.s.SaveRestore(t.Context(), &store.RestoreJournal{ServerID: id, FenceID: ids.New(ids.Restore), Failed: true, Phase: int32(daemonv1.RestorePhase_RESTORE_PHASE_PUBLISHING)}, nil); err != nil {
			t.Fatal(err)
		}
		h.restartDaemon(t)
		if h.rt.count(&h.rt.starts) != starts {
			t.Fatal("the resumed crash start ran despite the restore fence")
		}
		var found bool
		for _, c := range h.openCommands(t) {
			if isCrashStart(c) {
				found = true
				if c.Phase != "done" || c.ErrorCode != "restore_incomplete" {
					t.Fatalf("crash start %+v", c)
				}
			}
		}
		if !found || h.serverRecord(t).Crash == nil {
			t.Fatal("no crash decided at resume")
		}
	})
}

// Review L2: a start refused before it runs (here server_suspended) keeps
// the crash lock; only a start that passes the refusals clears it.
func TestRefusedStartKeepsCrashLock(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := crashHarness(t, nil)
		defer h.close()
		h.send(t, "create")
		h.send(t, "start")
		h.rt.exitNow(3)
		synctest.Wait()
		h.rt.exitNow(3)
		synctest.Wait()
		if rec := h.serverRecord(t); rec.Crash == nil || !rec.Crash.Locked {
			t.Fatalf("not locked: %+v", rec.Crash)
		}
		h.spec.Suspended, h.spec.Generation = true, 2
		c := h.submit(t, lifecycleCommand(h.spec.GetServerId(), "start", 2))
		if got := h.result(t, c); got.ErrorCode != "server_suspended" {
			t.Fatalf("start %+v", got)
		}
		if rec := h.serverRecord(t); !rec.Crash.Locked {
			t.Fatal("a refused start cleared the crash lock")
		}
	})
}

// Review N1: a loss report that is not about the current attachment (an
// older token) is ignored; the healthy stream is never closed for it.
func TestStaleStreamLossIsIgnored(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, true)
		defer h.close()
		h.send(t, "create")
		h.send(t, "start")
		h.m.mu.Lock()
		a := h.m.actors[h.spec.GetServerId()]
		h.m.mu.Unlock()
		var loss streamLoss
		if err := a.call(context.Background(), func() error {
			loss = streamLoss{id: a.record.ContainerID, seq: a.attachSeq - 1}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		base := h.rt.attachCount()
		a.streamLost <- loss
		synctest.Sleep(10 * time.Second)
		if got := h.rt.attachCount(); got != base {
			t.Fatalf("a stale loss reattached: %d → %d", base, got)
		}
		if err := h.m.Input(context.Background(), h.spec.GetServerId(), "still attached"); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		if !strings.Contains(strings.Join(pipelineLines(mustPipeline(t, h)), "\n"), "echo: still attached") {
			t.Fatal("the current stream was closed")
		}
	})
}

func mustPipeline(t *testing.T, h *harness) *console.Pipeline {
	t.Helper()
	p, ok := h.m.Pipeline(h.spec.GetServerId())
	if !ok {
		t.Fatal("no pipeline")
	}
	return p
}
