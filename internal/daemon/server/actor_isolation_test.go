package server

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/runtime"
	"github.com/halvo/halvo/internal/daemon/store"
	"github.com/halvo/halvo/internal/shared/ids"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// TASK-0212 AC-01: distinct starts accepted before applying_start must join
// the same bounded startup, including after a daemon restart.
func TestOverlappingStartsShareDeadline(t *testing.T) {
	for _, phase := range []string{"pulling", "configuring"} {
		for _, ending := range []string{"ready", "timeout", "restart"} {
			t.Run(phase+"/"+ending, func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					e := newEggHarness(t, false)
					defer e.close()
					e.installed(t)
					release := make(chan struct{})
					if phase == "pulling" {
						e.images.delay = time.Second
					} else {
						e.m.options.Egg.Storage = &asyncStorage{hang: release, honorCtx: true}
					}
					starts := []*daemonv1.Command{e.send(t, "start")}
					if got := e.result(t, starts[0]); got.Phase != phase || !got.StartDeadline.IsZero() {
						t.Fatalf("leader did not pause before applying_start: %+v", got)
					}
					// Two followers also catch a kickStarts that advances only one.
					starts = append(starts, e.send(t, "start"), e.send(t, "start"))
					if phase == "pulling" {
						synctest.Sleep(time.Second)
					} else {
						close(release)
					}
					synctest.Wait()
					deadline := e.result(t, starts[0]).StartDeadline
					for _, c := range starts {
						got := e.result(t, c)
						if got.Phase != "waiting_ready" || deadline.IsZero() || !got.StartDeadline.Equal(deadline) {
							t.Errorf("start did not join the startup deadline: %+v; want %v", got, deadline)
						}
					}
					if ending == "restart" {
						e.restart(t)
						synctest.Wait()
					}
					if ending != "timeout" {
						e.rt.emit("Halvo test server ready")
					}
					synctest.Sleep(2 * time.Minute)
					wantCode, wantState := "", daemonv1.ServerState_SERVER_STATE_RUNNING
					if ending == "timeout" {
						wantCode, wantState = "start_timeout", daemonv1.ServerState_SERVER_STATE_OFFLINE
					}
					for _, c := range starts {
						got := e.result(t, c)
						if got.Phase != "done" || got.ErrorCode != wantCode || !got.StartDeadline.Equal(deadline) {
							t.Errorf("start did not settle with the original deadline: %+v", got)
						}
					}
					if got := e.state(t); got != wantState {
						t.Errorf("state %v, want %v", got, wantState)
					}
				})
			})
		}
	}
}

// Recovery can encounter a running leader in applying_start plus followers
// still in accepted, or waiting_ready rows written by the old daemon.
func TestStartJoinRecoversMissingDeadline(t *testing.T) {
	for _, phase := range []string{"accepted", "waiting_ready"} {
		t.Run(phase, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				h := newHarness(t, false)
				defer h.close()
				h.send(t, "create")
				leader := h.send(t, "start")
				deadline := h.result(t, leader).StartDeadline
				h.m.Close()
				original := h.result(t, leader)
				original.Phase = "applying_start"
				follower := &store.Command{ID: ids.New(ids.Command), ServerID: h.spec.GetServerId(), Action: "start", Generation: 1, Phase: phase, ReceivedAt: time.Now(), ExecutionDeadline: deadline.Add(time.Minute)}
				// A tighter execution bound remains authoritative when joining.
				if phase == "waiting_ready" {
					follower.ExecutionDeadline = deadline.Add(-time.Second)
				}
				if err := h.s.Commit(t.Context(), nil, []*store.Command{original, follower}, nil); err != nil {
					t.Fatal(err)
				}
				var err error
				h.m, err = New(t.Context(), h.o)
				if err != nil {
					t.Fatal(err)
				}
				synctest.Wait()
				joined, err := h.s.Command(t.Context(), follower.ID)
				if err != nil {
					t.Fatal(err)
				}
				want := minTime(deadline, follower.ExecutionDeadline)
				if joined.Phase != "waiting_ready" || !joined.StartDeadline.Equal(want) {
					t.Fatalf("recovered join: phase=%s deadline=%v want=%v", joined.Phase, joined.StartDeadline, want)
				}
				h.rt.emit("Halvo test server ready")
				synctest.Wait()
				joined, err = h.s.Command(t.Context(), follower.ID)
				if err != nil || joined.Phase != "done" || joined.ErrorCode != "" || h.state(t) != daemonv1.ServerState_SERVER_STATE_RUNNING {
					t.Fatalf("recovered start failed: %+v err=%v", joined, err)
				}
			})
		})
	}
}

type observationFailureRuntime struct {
	runtime.Runtime
	fail atomic.Bool
}

func (r *observationFailureRuntime) Find(ctx context.Context, id string) (*runtime.Container, error) {
	if r.fail.Load() {
		return nil, errors.New("runtime observation unavailable")
	}
	return r.Runtime.Find(ctx, id)
}

type isolationHolds map[string]uint64

func (h isolationHolds) Hold(_ context.Context, key string, bytes uint64) error {
	h[key] = bytes
	return nil
}

func (h isolationHolds) Unhold(key string) { delete(h, key) }

func TestObservationRecoveryDoesNotReplayPrephaseWorkers(t *testing.T) {
	for _, action := range []string{"create", "start"} {
		t.Run(action, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				e := newEggHarness(t, true)
				defer e.close()
				if action == "start" {
					e.installed(t)
				}
				e.images.delay = 3 * time.Second
				before := e.images.pulls
				c := e.send(t, action)
				e.m.mu.Lock()
				a := e.m.actors[e.spec.GetServerId()]
				e.m.mu.Unlock()
				if err := a.call(t.Context(), func() error {
					if !a.isolate(errors.New("observation transport failed")) {
						return errors.New("isolation failed")
					}
					return nil
				}); err != nil {
					t.Fatal(err)
				}
				synctest.Sleep(time.Second)
				if got := e.result(t, c); got.Phase != "pulling" || got.ErrorCode != "" {
					t.Fatalf("live prephase was settled/replayed: phase=%s code=%s", got.Phase, got.ErrorCode)
				}
				synctest.Sleep(3 * time.Second)
				if got := e.result(t, c); got.Phase != "done" || got.ErrorCode != "" {
					t.Fatalf("owned prephase failed to complete: phase=%s code=%s", got.Phase, got.ErrorCode)
				}
				e.images.mu.Lock()
				pulls := e.images.pulls - before
				e.images.mu.Unlock()
				if pulls != 1 {
					t.Errorf("recovery started %d image workers, want one", pulls)
				}
			})
		})
	}
}

func TestRestoreCompletionPreservesObservationIsolation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, false)
		defer h.close()
		h.send(t, "create")
		h.m.mu.Lock()
		a := h.m.actors[h.spec.GetServerId()]
		h.m.mu.Unlock()
		if err := a.call(t.Context(), func() error {
			c := &store.Command{ID: ids.New(ids.Command), ServerID: h.spec.GetServerId(), Action: "restore", Phase: "running", Backup: &store.BackupAttempt{}}
			if err := a.commit([]*store.Command{c}, nil); err != nil {
				return err
			}
			a.pending = append(a.pending, c)
			a.work[c.ID] = func() {}
			if !a.isolate(errors.New("runtime unavailable")) {
				return errors.New("isolation failed")
			}
			result := &daemonv1.CommandResult{CommandId: c.ID, Outcome: daemonv1.CommandOutcome_COMMAND_OUTCOME_SUCCEEDED, CompletedAt: timestamppb.Now()}
			if err := a.workCompleted(workResult{id: c.ID, phase: c.Phase, value: result}); err != nil {
				return err
			}
			if !a.record.ObservationFailed || a.retryAt.IsZero() {
				t.Error("restore completion cleared an unrelated observation failure")
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	})
}

// The same ownership rule protects backup/restore workers: observation
// recovery must neither replay them nor overwrite their durable fence proof.
func TestObservationIsolationRetainsBackupWorkers(t *testing.T) {
	for _, action := range []string{"backup", "restore"} {
		t.Run(action, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				h := newHarness(t, false)
				defer h.close()
				h.send(t, "create")
				h.m.mu.Lock()
				a := h.m.actors[h.spec.GetServerId()]
				h.m.mu.Unlock()
				c := &store.Command{ID: ids.New(ids.Command), ServerID: h.spec.GetServerId(), Action: action, Generation: 1, Phase: "running", ReceivedAt: time.Now(), ExecutionDeadline: time.Now().Add(time.Minute), Backup: &store.BackupAttempt{ID: "attempt"}}
				release := make(chan struct{})
				if err := a.call(t.Context(), func() error {
					if err := a.commit([]*store.Command{c}, nil); err != nil {
						return err
					}
					a.pending = append(a.pending, c)
					a.async(c, c.ExecutionDeadline, func(ctx context.Context) (any, error) {
						select {
						case <-release:
							return &daemonv1.CommandResult{CommandId: c.ID, Outcome: daemonv1.CommandOutcome_COMMAND_OUTCOME_SUCCEEDED, CompletedAt: timestamppb.Now()}, nil
						case <-ctx.Done():
							return nil, ctx.Err()
						}
					})
					return nil
				}); err != nil {
					t.Fatal(err)
				}
				// Emulate the worker's own fenced receipt, newer than the actor copy.
				durable, err := h.s.Command(t.Context(), c.ID)
				if err != nil {
					t.Fatal(err)
				}
				durable.Backup.Fenced = true
				if err := h.s.Commit(t.Context(), nil, []*store.Command{durable}, nil); err != nil {
					t.Fatal(err)
				}
				if err := a.call(t.Context(), func() error {
					if !a.isolate(errors.New("lost runtime observation")) {
						return errors.New("isolation stopped the actor")
					}
					return nil
				}); err != nil {
					t.Fatal(err)
				}
				synctest.Sleep(time.Second)
				if err := a.call(t.Context(), func() error {
					if a.record.ObservationFailed || a.command(c.ID, "running") == nil || a.work[c.ID] == nil {
						t.Error("recovery lost or replayed a live backup/restore worker")
					}
					return nil
				}); err != nil {
					t.Fatal(err)
				}
				close(release)
				synctest.Wait()
				if err := a.call(t.Context(), func() error { return nil }); err != nil {
					t.Fatal(err)
				}
				durable, err = h.s.Command(t.Context(), c.ID)
				if err != nil || durable.Phase != "done" || durable.ErrorCode != "" || !durable.Backup.Fenced || len(durable.Backup.Result) == 0 {
					t.Fatalf("lost normal settlement/fence evidence: %+v err=%v", durable, err)
				}
			})
		})
	}
}

// TASK-0212 AC-01: a kill's failed observation must not surrender an
// install's volume ownership while its installer remains alive (ALGO-02).
func TestObservationIsolationRetainsInstaller(t *testing.T) {
	for _, finishDuringIsolation := range []bool{false, true} {
		t.Run(map[bool]string{false: "running-after-recovery", true: "completion-during-isolation"}[finishDuringIsolation], func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				e := newEggHarness(t, true)
				defer e.close()
				e.installed(t)
				rt := &observationFailureRuntime{Runtime: e.rt}
				e.m.options.Runtime = rt
				holds := isolationHolds{}
				e.m.options.Egg.StateDisk, e.m.options.Egg.LogDisk = holds, holds
				c := installCommand(e.spec.GetServerId(), false)
				e.submit(t, c)
				synctest.Wait()
				name := InstallerName(e.spec.GetServerId(), c.GetCommandId())
				if got := e.result(t, c); got.Phase != "installing" {
					t.Fatalf("installer did not start: %+v", got)
				}
				rt.fail.Store(true)
				kill := lifecycleCommand(e.spec.GetServerId(), "kill", 0)
				e.submit(t, kill)
				synctest.Wait()
				e.m.mu.Lock()
				a := e.m.actors[e.spec.GetServerId()]
				e.m.mu.Unlock()
				if err := a.call(t.Context(), func() error {
					if !a.installing() || a.work[c.GetCommandId()] == nil {
						t.Error("isolation surrendered a live install")
					}
					if !a.record.ObservationFailed || len(holds) != 2 {
						t.Errorf("isolation lost quarantine or disk holds: failed=%v holds=%v", a.record.ObservationFailed, holds)
					}
					return nil
				}); err != nil {
					t.Fatal(err)
				}
				if got := e.result(t, c); got.Phase != "installing" {
					t.Errorf("isolation completed a live install: phase=%s code=%s", got.Phase, got.ErrorCode)
				}
				if finishDuringIsolation {
					e.tasks.finish(name, 0)
					synctest.Wait()
				} else {
					synctest.Sleep(time.Second)
				}
				rt.fail.Store(false)
				synctest.Sleep(3 * time.Second)
				if err := a.call(t.Context(), func() error {
					if a.record.ObservationFailed {
						t.Error("observation did not recover")
					}
					return nil
				}); err != nil {
					t.Fatal(err)
				}
				if got := e.result(t, kill); got.Phase != "done" || got.ErrorCode != "" {
					t.Errorf("kill did not resume: %+v", got)
				}
				start := e.send(t, "start")
				other := installCommand(e.spec.GetServerId(), true)
				e.submit(t, other)
				synctest.Wait()
				for _, blocked := range []*daemonv1.Command{start, other} {
					if got := e.result(t, blocked); got.ErrorCode != "server_installing" {
						t.Errorf("new work entered an owned volume: %+v", got)
					}
				}
				if !finishDuringIsolation {
					e.tasks.finish(name, 0)
					synctest.Wait()
				}
				fixup := FixupName(e.spec.GetServerId(), c.GetCommandId(), 1)
				if task, err := e.tasks.InspectTask(t.Context(), fixup); err != nil || task == nil || task.Status != runtime.TaskRunning {
					t.Fatalf("install lost its finalizer: task=%+v err=%v", task, err)
				}
				e.tasks.finish(fixup, 0)
				synctest.Wait()
				if got := e.result(t, c); got.Phase != "done" || got.ErrorCode != "" || got.Install == nil {
					t.Errorf("install did not settle normally: %+v", got)
				}
				if err := a.call(t.Context(), func() error {
					if len(holds) != 0 || len(a.work) != 0 {
						t.Errorf("install leaked holds/work: %v/%v", holds, a.work)
					}
					return nil
				}); err != nil {
					t.Fatal(err)
				}
				e.tasks.mu.Lock()
				remaining := len(e.tasks.tasks)
				e.tasks.mu.Unlock()
				if remaining != 0 {
					t.Errorf("install leaked %d tasks", remaining)
				}
			})
		})
	}
}
