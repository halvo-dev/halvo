package server

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/gen/ws"
	"github.com/halvo/halvo/internal/daemon/activity"
	"github.com/halvo/halvo/internal/daemon/runtime"
	"github.com/halvo/halvo/internal/daemon/store"
	"google.golang.org/protobuf/proto"
)

func crashPolicyOf(lock, excerpt uint32) *daemonv1.CrashPolicy {
	return &daemonv1.CrashPolicy{Enabled: true, CleanExitIsCrash: true, LockSeconds: proto.Uint32(lock), ExcerptLines: proto.Uint32(excerpt)}
}

// crash ends the server's process and returns the restart decision.
func (h *harness) crash(t *testing.T, code int32) string {
	t.Helper()
	h.rt.exitNow(code)
	synctest.Wait()
	return h.serverRecord(t).Crash.Decision
}

// The lock window is the policy's; without one it is 60 s, and a value beyond
// the contract's hour counts as an hour.
//
// Task: TASK-0557 AC-01
func TestTASK0557CrashLockWindow(t *testing.T) {
	for name, c := range map[string]struct {
		policy *daemonv1.CrashPolicy
		window time.Duration
	}{
		"1 s":          {crashPolicyOf(1, 2), time.Second},
		"60 s":         {crashPolicyOf(60, 2), time.Minute},
		"3600 s":       {crashPolicyOf(3600, 2), time.Hour},
		"over an hour": {crashPolicyOf(1<<32-1, 2), time.Hour},
		"no value":     {&daemonv1.CrashPolicy{Enabled: true, CleanExitIsCrash: true}, time.Minute},
		"no policy":    {nil, time.Minute},
	} {
		for _, inside := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s, inside %v", name, inside), func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					h := crashHarness(t, c.policy)
					defer h.close()
					h.send(t, "create")
					h.send(t, "start")
					if got := h.crash(t, 1); got != activity.DecisionRestarted {
						t.Fatalf("first crash: %s", got)
					}
					if c.window < CrashLockWindow {
						synctest.Sleep(crashBackoffMin) // the pause before the restart
					}
					wait, want := c.window, activity.DecisionRestarted
					if inside {
						wait, want = c.window-time.Millisecond, activity.DecisionCrashLocked
					}
					synctest.Sleep(wait)
					if got := h.crash(t, 1); got != want || h.serverRecord(t).Crash.Locked != inside {
						t.Fatalf("second crash after %v: %s, want %s", wait, got, want)
					}
				})
			})
		}
	}
}

// lock_seconds 0 restarts after every crash and never locks. The restarts wait
// 1 s, twice as long after each crash up to 60 s, and 1 s again once the server
// ran 10 minutes without one.
//
// Task: TASK-0557 AC-01
func TestTASK0557AlwaysRestartBacksOff(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := crashHarness(t, crashPolicyOf(0, 2))
		defer h.close()
		h.send(t, "create")
		h.send(t, "start")
		crash := func(want time.Duration) {
			t.Helper()
			starts := h.rt.count(&h.rt.starts)
			if got := h.crash(t, 1); got != activity.DecisionRestarted || h.serverRecord(t).Crash.Locked {
				t.Fatalf("decision %s", got)
			}
			synctest.Sleep(want - time.Millisecond)
			if h.state(t) != daemonv1.ServerState_SERVER_STATE_OFFLINE || h.rt.count(&h.rt.starts) != starts {
				t.Fatalf("restarted before %v", want)
			}
			synctest.Sleep(time.Millisecond)
			if h.state(t) != daemonv1.ServerState_SERVER_STATE_RUNNING || h.rt.count(&h.rt.starts) != starts+1 {
				t.Fatalf("not restarted after %v: %v", want, h.state(t))
			}
		}
		for _, seconds := range []int{1, 2, 4, 8, 16, 32, 60, 60, 60} {
			crash(time.Duration(seconds) * time.Second)
		}
		synctest.Sleep(8 * time.Minute) // 9 min since the last crash
		crash(time.Minute)
		synctest.Sleep(9 * time.Minute) // 10 min since the last crash
		crash(time.Second)
		crash(2 * time.Second)
	})
}

// The backoff passes a daemon restart. A stop or a kill ends it, and a start of
// the panel does not wait for it.
//
// Task: TASK-0557 AC-01
func TestTASK0557BackoffIsInterruptible(t *testing.T) {
	for action, c := range map[string]struct {
		now, later int // starts right after the action, and in the end
	}{"daemon restart": {0, 1}, "stop": {0, 0}, "kill": {0, 0}, "start": {1, 1}, "restart": {1, 1}} {
		t.Run(action, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				h := crashHarness(t, crashPolicyOf(0, 2))
				defer h.close()
				h.send(t, "create")
				h.send(t, "start")
				for range 5 {
					h.crash(t, 1)
					synctest.Sleep(16 * time.Second)
				}
				h.crash(t, 1) // the restart is due in 32 s
				starts := h.rt.count(&h.rt.starts)
				synctest.Sleep(10 * time.Second)
				if action == "daemon restart" {
					h.restartDaemon(t)
				} else if got := h.do(t, action, 1); got.Phase != "done" || got.ErrorCode != "" {
					t.Fatalf("%+v", got)
				}
				if got := h.rt.count(&h.rt.starts) - starts; got != c.now {
					t.Fatalf("%d starts at once, want %d", got, c.now)
				}
				synctest.Sleep(22*time.Second - time.Millisecond)
				if got := h.rt.count(&h.rt.starts) - starts; got != c.now {
					t.Fatalf("%d starts before the end of the backoff, want %d", got, c.now)
				}
				synctest.Sleep(time.Hour)
				if got := h.rt.count(&h.rt.starts) - starts; got != c.later {
					t.Fatalf("%d starts in the end, want %d", got, c.later)
				}
				for _, open := range h.openCommands(t) {
					if open.Phase != "done" {
						t.Errorf("left open: %+v", open)
					}
				}
			})
		})
	}
}

// A failed start of the panel during the backoff does not bring the waiting
// restart forward.
//
// Task: TASK-0557 AC-01
func TestTASK0557FailedStartKeepsTheBackoff(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		e := newEggHarness(t, true)
		defer e.close()
		e.spec.CrashPolicy = crashPolicyOf(0, 2)
		e.installed(t)
		e.send(t, "start")
		e.crash(t, 1)
		synctest.Sleep(time.Second)
		e.crash(t, 1) // the restart is due in 2 s
		starts := e.rt.count(&e.rt.starts)
		e.images.fail = runtime.Failure("image_pull_failed")
		if got := e.result(t, e.send(t, "start")); got.ErrorCode == "" {
			t.Fatalf("setup: the start did not fail: %+v", got)
		}
		e.images.fail = nil
		synctest.Sleep(2*time.Second - time.Millisecond)
		if got := e.rt.count(&e.rt.starts); got != starts {
			t.Fatal("restarted before the end of the backoff")
		}
		synctest.Sleep(time.Millisecond)
		if got := e.rt.count(&e.rt.starts); got != starts+1 {
			t.Fatalf("%d starts after the backoff, want 1", got-starts)
		}
	})
}

// The excerpt is bounded in lines, bytes per line and bytes in total.
//
// Task: TASK-0557 AC-01
func TestTASK0557CrashExcerptBounds(t *testing.T) {
	long, euro := strings.Repeat("a", 2<<10), strings.Repeat("€", 1<<10)
	nine := make([]string, 9)
	for i := range nine {
		nine[i] = strings.Repeat(string(rune('0'+i)), 1<<10)
	}
	for name, c := range map[string]struct{ in, want []string }{
		"none":           {nil, []string{}},
		"empty lines":    {[]string{"", ""}, []string{"", ""}},
		"2 KiB line":     {[]string{"x", long}, []string{"x", long[:1<<10]}},
		"cut in a rune":  {[]string{euro}, []string{euro[:1023]}},
		"9 KiB in total": {nine, nine[1:]},
		// The crash record is on disk, where a sign-in code never is (SPEC-0013 D35).
		"sign-in code":    {[]string{"open " + hytaleURL + "ABCD-EFGH now"}, []string{"open " + hytaleURL + "[redacted] now"}},
		"colored code":    {[]string{"Enter code: \x1b[1mSECR-ETD4\x1b[0m"}, []string{"Enter code: [redacted]"}},
		"code at the cut": {[]string{long[:1<<10-len(hytaleURL)-4] + hytaleURL + "ABCD-EFGH"}, []string{long[:1<<10-len(hytaleURL)-4] + hytaleURL + "[red"}},
	} {
		if got := crashExcerpt(c.in); !slices.Equal(got, c.want) {
			t.Errorf("%s: %d lines, want %d: %.40q", name, len(got), len(c.want), got)
		}
	}
	for lines, want := range map[uint32]int{0: 0, 1: 1, 50: 50, 51: 50, 1<<32 - 1: 50} {
		if got := crashPolicy(&daemonv1.ServerSpec{CrashPolicy: crashPolicyOf(60, lines)}).excerpt; got != want {
			t.Errorf("excerpt_lines %d keeps %d lines, want %d", lines, got, want)
		}
	}
	if got := crashPolicy(&daemonv1.ServerSpec{}).excerpt; got != 2 {
		t.Errorf("without a policy %d lines are kept, want 2", got)
	}
}

// reports subscribes like a console client that connects now and returns the
// crash reports it gets.
func reports(t *testing.T, h *harness) []ws.ServerCrashReport {
	t.Helper()
	_, _, live, release := mustPipeline(t, h).Subscribe()
	defer release()
	return drainReports(live)
}

func drainReports(live <-chan ws.ServerMessage) (out []ws.ServerCrashReport) {
	for {
		select {
		case m := <-live:
			if r, ok := m.(ws.ServerCrashReport); ok {
				out = append(out, r)
			}
		default:
			return out
		}
	}
}

// A console client gets the report of a crash live, and on connect while the
// crash is the server's latest exit, also after a daemon restart. The next
// crash replaces it; another exit removes it. The lines stay out of the
// activity, of what the daemon reports to the panel, and of its log.
//
// Task: TASK-0557 AC-01
func TestTASK0557CrashReportReachesOnlyTheConsole(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := crashHarness(t, crashPolicyOf(60, 3))
		defer h.close()
		logs := &syncBuffer{}
		h.o.Logger = slog.New(slog.NewJSONHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
		h.restartDaemon(t)
		h.send(t, "create")
		h.send(t, "start")
		if got := reports(t, h); len(got) != 0 {
			t.Fatalf("a report without a crash: %v", got)
		}
		_, _, live, release := mustPipeline(t, h).Subscribe()
		defer release()
		for i := range 5 {
			h.rt.emit(fmt.Sprint("canary-", i))
		}
		at := time.Now().UTC().Format(time.RFC3339Nano)
		h.crash(t, 3)
		want := ws.ServerCrashReport{CrashedAt: at, ExitCode: 3, Reason: ws.ServerCrashReportReasonExited, RestartDecision: ws.ServerCrashReportRestartDecisionRestarted, Lines: []string{"canary-2", "canary-3", "canary-4"}}
		same := func(when string, got []ws.ServerCrashReport) {
			t.Helper()
			if len(got) != 1 || fmt.Sprint(got[0]) != fmt.Sprint(want) {
				t.Fatalf("%s: %v, want once %v", when, got, want)
			}
		}
		same("live", drainReports(live))
		same("on connect", reports(t, h))
		h.restartDaemon(t)
		same("after a daemon restart", reports(t, h))

		_, commands, _, err := h.s.Snapshot(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		batch, _, err := h.s.ActivityBatch(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		events, err := h.s.Events(context.Background(), 0, 1000)
		if err != nil {
			t.Fatal(err)
		}
		statuses, _ := boundedStatuses(commands)
		reported, err := json.Marshal([]any{batch, events, statuses, h.m.ServerRuntime(true)})
		if err != nil {
			t.Fatal(err)
		}
		if len(batch.GetEvents()) == 0 || strings.Contains(string(reported), "canary") || strings.Contains(logs.String(), "canary") {
			t.Fatalf("the excerpt left the node or reached the log: %s\n%s", reported, logs.String())
		}

		// A second crash within the window: another report, crash-locked.
		at = time.Now().UTC().Format(time.RFC3339Nano)
		h.rt.emit("last words")
		h.crash(t, 4)
		got := reports(t, h)
		if len(got) != 1 || got[0].CrashedAt != at || got[0].RestartDecision != ws.ServerCrashReportRestartDecisionCrashLocked || got[0].Lines[len(got[0].Lines)-1] != "last words" {
			t.Fatalf("second crash: %v", got)
		}
		// A requested stop is the latest exit now; the crash itself stays.
		h.send(t, "start")
		same2 := reports(t, h)
		if len(same2) != 1 {
			t.Fatalf("the report went with the next start: %v", same2)
		}
		h.send(t, "stop")
		if record := h.serverRecord(t); len(reports(t, h)) != 0 || len(record.Crash.Excerpt) != 0 || record.Crash.ExitCode != 4 {
			t.Fatalf("after a stop: %v, %+v", reports(t, h), record.Crash)
		}
	})
}

// A disabled policy still reports the crash, and an OOM kill as one.
//
// Task: TASK-0557 AC-01
func TestTASK0557CrashReportOfAnOOMKill(t *testing.T) {
	a := &actor{record: &store.Server{Crash: &store.Crash{At: time.Unix(0, 0), ExitCode: 137, OOM: true, Decision: activity.DecisionPolicyDisabled, Latest: true}}}
	got := a.crashReport()
	if got == nil || got.Validate() != nil || got.Reason != ws.ServerCrashReportReasonOutOfMemory || got.RestartDecision != ws.ServerCrashReportRestartDecisionPolicyDisabled || got.ExitCode != 137 {
		t.Fatalf("%+v", got)
	}
	// The record of an older daemon does not say whether the crash was the
	// latest exit.
	a.record.Crash.Latest = false
	if got = a.crashReport(); got != nil {
		t.Fatalf("%+v", got)
	}
}

// A reinstall and a deletion remove the excerpt.
//
// Task: TASK-0557 AC-01
func TestTASK0557ReinstallRemovesTheExcerpt(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		e := newEggHarness(t, true)
		defer e.close()
		e.spec.CrashPolicy = crashPolicyOf(60, 2)
		e.spec.CrashPolicy.Enabled = false
		e.installed(t)
		e.send(t, "start")
		e.rt.emit("canary")
		e.crash(t, 1)
		if len(reports(t, e.harness)) != 1 || len(e.serverRecord(t).Crash.Excerpt) != 2 {
			t.Fatalf("setup: %+v", e.serverRecord(t).Crash)
		}
		e.submit(t, installCommand(e.spec.GetServerId(), true))
		synctest.Wait()
		if len(reports(t, e.harness)) != 0 || len(e.serverRecord(t).Crash.Excerpt) != 0 {
			t.Fatalf("after a reinstall: %+v", e.serverRecord(t).Crash)
		}
	})
}

// Task: TASK-0557 AC-01
func TestTASK0557DeletionRemovesTheExcerpt(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d := newDeleteHarness(t, true)
		defer d.close()
		d.spec.CrashPolicy = crashPolicyOf(60, 2)
		d.spec.CrashPolicy.Enabled = false
		d.send(t, "create")
		d.send(t, "start")
		d.rt.emit("canary")
		if d.crash(t, 1); len(d.serverRecord(t).Crash.Excerpt) != 2 {
			t.Fatalf("setup: %+v", d.serverRecord(t).Crash)
		}
		d.deleteNow(t, d.spec.GetServerId())
		synctest.Sleep(time.Minute)
		if servers, err := d.s.Servers(context.Background()); err != nil || len(servers) != 0 {
			t.Fatalf("%v, %v", servers, err)
		}
	})
}
