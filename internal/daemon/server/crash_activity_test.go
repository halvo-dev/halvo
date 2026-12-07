package server

import (
	"context"
	"testing"
	"testing/synctest"

	gen "github.com/halvo/halvo/gen/activity"
	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/activity"
)

// activityHarness is a harness whose manager records node activity into
// its own store (SPEC-0008 D9).
func activityHarness(t *testing.T) *harness {
	t.Helper()
	h := newHarness(t, true)
	h.m.Close()
	// These tests keep the server offline after a crash; the restart
	// decisions of SPEC-0014 D1 are tested in spec0014_test.go.
	h.spec.CrashPolicy = &daemonv1.CrashPolicy{Enabled: false, CleanExitIsCrash: true}
	h.o.Activity = &activity.Recorder{Sink: h.s}
	m, err := New(context.Background(), h.o)
	if err != nil {
		t.Fatal(err)
	}
	h.m = m
	return h
}

func crashEvents(t *testing.T, h *harness) []map[string]any {
	t.Helper()
	batch, _, err := h.s.ActivityBatch(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	var out []map[string]any
	for _, ev := range batch.GetEvents() {
		if ev.GetEvent() != string(gen.ServerCrashed) || ev.GetServerId() != h.spec.GetServerId() || ev.GetUserId() != "" {
			t.Fatalf("unexpected node event %v", ev)
		}
		v, err := activity.Values(ev)
		if err != nil {
			t.Fatal(err)
		}
		if len(v) != 4 || v["restart_decision"] != activity.DecisionPolicyDisabled {
			t.Fatalf("server:crashed carries exactly exit_code, exit_reason, buffered_line_count and restart_decision: %v", v)
		}
		out = append(out, v)
	}
	return out
}

// SPEC-0008 AC-13, D5, D39, D54, D-LIFE-09: an exit the daemon did not
// cause records server:crashed with the exit code, the exit reason and the
// number of buffered console lines; a stop or kill the panel asked for
// records nothing.
// AC: SPEC-0008 AC-13
func TestUnexpectedExitRecordsCrash(t *testing.T) {
	for _, tc := range []struct {
		code   int32
		reason string
	}{
		{3, activity.ExitExited},
		{137, activity.ExitKilled},
		{125, activity.ExitRuntimeError},
	} {
		t.Run(tc.reason, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				h := activityHarness(t)
				defer h.close()
				h.send(t, "create")
				h.send(t, "start")
				if h.state(t) != daemonv1.ServerState_SERVER_STATE_RUNNING {
					t.Fatal("not running")
				}
				pipeline, ok := h.m.Pipeline(h.spec.GetServerId())
				if !ok {
					t.Fatal("no pipeline")
				}
				h.rt.emit("password=hunter2-not-a-variable")
				synctest.Wait()
				lines := pipeline.BufferedLines()
				h.rt.exitNow(tc.code)
				synctest.Wait()
				if h.state(t) != daemonv1.ServerState_SERVER_STATE_OFFLINE {
					t.Fatal("not offline")
				}
				got := crashEvents(t, h)
				if len(got) != 1 || got[0]["exit_code"] != int64(tc.code) || got[0]["exit_reason"] != tc.reason || got[0]["buffered_line_count"] != int64(lines) || lines == 0 {
					t.Fatalf("crash events %v (buffered %d)", got, lines)
				}
			})
		})
	}
	synctest.Test(t, func(t *testing.T) {
		h := activityHarness(t)
		defer h.close()
		h.send(t, "create")
		h.send(t, "start")
		h.send(t, "stop")
		if h.state(t) != daemonv1.ServerState_SERVER_STATE_OFFLINE {
			t.Fatal("not offline")
		}
		if got := crashEvents(t, h); len(got) != 0 {
			t.Fatalf("a requested stop is no crash: %v", got)
		}
	})
}

// A crash while the daemon was down is recorded when the restarted daemon
// observes the exit (D19); a server that was offline records nothing.
func TestExitWhileDaemonDownRecordsCrash(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := activityHarness(t)
		defer h.close()
		h.send(t, "create")
		h.send(t, "start")
		h.m.Close()
		h.rt.exitNow(3)
		synctest.Wait()
		m, err := New(context.Background(), h.o)
		if err != nil {
			t.Fatal(err)
		}
		h.m = m
		synctest.Wait()
		got := crashEvents(t, h)
		if len(got) != 1 || got[0]["exit_code"] != int64(3) || got[0]["exit_reason"] != activity.ExitExited {
			t.Fatalf("crash events %v", got)
		}
		// A second restart observes the same exit again: no new event.
		h.m.Close()
		if h.m, err = New(context.Background(), h.o); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		if got = crashEvents(t, h); len(got) != 1 {
			t.Fatalf("duplicate crash events %v", got)
		}
	})
}

// Review F10: an OOM kill is oom_killed; a kill, restart or delete the
// panel asked for and a daemon-initiated stop (disk quota) are no crash.
func TestCrashClassification(t *testing.T) {
	t.Run("oom", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			h := activityHarness(t)
			defer h.close()
			h.send(t, "create")
			h.send(t, "start")
			h.rt.mu.Lock()
			h.rt.process.container.OOMKilled = true
			h.rt.exitLocked(137)
			h.rt.mu.Unlock()
			synctest.Wait()
			if got := crashEvents(t, h); len(got) != 1 || got[0]["exit_reason"] != activity.ExitOOMKilled || got[0]["exit_code"] != int64(137) {
				t.Fatalf("oom: %v", got)
			}
		})
	})
	for _, action := range []string{"kill", "restart", "delete", "internal-stop"} {
		t.Run(action, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				h := activityHarness(t)
				defer h.close()
				h.send(t, "create")
				h.send(t, "start")
				if action == "internal-stop" {
					if err := h.m.InternalStop(context.Background(), h.spec.GetServerId(), "internal-stop:disk:"); err != nil {
						t.Fatal(err)
					}
					synctest.Wait()
				} else {
					h.submit(t, lifecycleCommand(h.spec.GetServerId(), action, 1))
				}
				if got := crashEvents(t, h); len(got) != 0 {
					t.Fatalf("%s recorded as a crash: %v", action, got)
				}
			})
		})
	}
}
