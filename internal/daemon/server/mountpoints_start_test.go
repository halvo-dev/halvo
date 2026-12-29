package server

import (
	"context"
	"errors"
	"os"
	goruntime "runtime"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/runtime"
	"github.com/halvo/halvo/internal/shared/ids"
)

// The image leads a target into the data directory: the start treats the place
// like any other mount point there. It creates the directory, holds the gate
// and refuses a symlink of the server's users.
//
// Task: TASK-0558 AC-02
// Threat: T-C12
func TestAttackMountPointBehindASymlinkOfTheImage(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := newPointsHarness(t, "/data/a/apk", "/data/maps")
		defer p.close()
		p.mounter.links = map[string]string{"/data": "/home/container"}
		symlink(t, "/etc", p.data("/home/container"), "a")
		r := p.result(t, p.begin(t))
		want(t, r, "done", "")
		if got := skippedOf(t, r); len(got) != 1 || got[p.spec.GetMounts()[0].GetMountId()] != "mount_invalid" {
			t.Fatalf("skipped %v", got)
		}
		if got := p.boundTargets(); !slices.Equal(got, []string{"/home/container/maps"}) {
			t.Fatalf("mounts %q", got)
		}
		if info, err := os.Lstat(p.data("/home/container/maps")); err != nil || !info.IsDir() || !slices.Equal(p.mounter.held, []bool{true}) {
			t.Fatalf("mount point %v %v, gate held %v", info, err, p.mounter.held)
		}
		if !consoleHas(t, p.harness, "[halvo] mount /data/a/apk skipped: mount_invalid") {
			t.Fatalf("console %q", tail(t, p.m, p.spec.GetServerId()))
		}
		// The container comes from the image in which the targets were found.
		if got := p.rt.launches[len(p.rt.launches)-1].ImageID; got != "sha256:empty" {
			t.Fatalf("image %q", got)
		}
	})
}

// An image that Docker does not answer for says nothing about the mounts. The
// start fails; it does not go on without them.
//
// Task: TASK-0558 AC-02
func TestStartNeedsALookAtTheImage(t *testing.T) {
	for code, fail := range map[string]error{"runtime_failed": errors.New("docker: no answer"), "image_unavailable": runtime.Failure("image_unavailable")} {
		t.Run(code, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				p := newPointsHarness(t, "/data/maps")
				defer p.close()
				p.rec.failImage = fail
				creates := len(p.rec.created)
				want(t, p.result(t, p.begin(t)), "done", code)
				p.wantState(t, offline)
				if len(p.rec.created) != creates || !consoleHas(t, p.harness, "[halvo] start failed: the image of this server could not be checked for its mounts. Start it again") {
					t.Fatalf("creates %d → %d, console %q", creates, len(p.rec.created), tail(t, p.m, p.spec.GetServerId()))
				}
				p.rec.failImage = nil
				want(t, p.result(t, p.begin(t)), "done", "")
			})
		})
	}
}

// While a start waits for the placement lock of the node, which another server
// holds during its own start, the files of this server stay writable.
//
// Task: TASK-0558 AC-02
func TestWritersGoOnWhileTheStartWaitsForTheNode(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := newPointsHarness(t, "/home/container/maps")
		defer p.close()
		p.o.Resources.Placement = &Placement{}
		p.restart(t)
		atLock := make(chan struct{})
		p.rec.onRemove = func() { close(atLock) } // the last step before the lock
		unlock := p.o.Resources.Placement.Lock()
		c := command(p.spec.GetServerId(), "start")
		c.GetStartServer().Generation = p.spec.GetGeneration()
		p.submit(t, c)
		<-atLock
		for range 10_000 {
			leave, err := p.gate.Enter(t.Context(), 0)
			if err != nil {
				t.Error("a writer was refused:", err)
				break
			}
			leave()
			goruntime.Gosched()
		}
		unlock()
		synctest.Wait()
		want(t, p.result(t, c), "done", "")
		if !slices.Equal(p.rec.started, []bool{true}) {
			t.Fatalf("gate held at the start: %v", p.rec.started)
		}
		p.wantFree(t)
	})
}

// A writer that began meanwhile does not hold up the other servers: the start
// waits for it without the placement lock, and no longer than for any other.
//
// Task: TASK-0558 AC-02
func TestTheNodeDoesNotWaitForAWriter(t *testing.T) {
	for name, ends := range map[string]bool{"the writer ends": true, "the writer stays": false} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				p := newPointsHarness(t, "/home/container/maps")
				defer p.close()
				p.o.Resources.Placement = &Placement{}
				p.restart(t)
				var leave func()
				p.rec.onRemove = func() {
					var err error
					if leave, err = p.gate.Enter(t.Context(), 0); err != nil {
						t.Error(err)
					}
					p.rec.set(func() { p.rec.onRemove = nil })
				}
				creates := len(p.rec.created)
				c := p.begin(t)
				synctest.Sleep(2 * mountGateLocked)
				for range 5 {
					if !p.o.Resources.Placement.mu.TryLock() {
						t.Fatal("the node waits for the writer of one server")
					}
					p.o.Resources.Placement.mu.Unlock()
					synctest.Sleep(time.Second)
				}
				if len(p.rec.created) != creates {
					t.Fatal("the start went on beside a writer")
				}
				if ends {
					leave()
					synctest.Wait()
					want(t, p.result(t, c), "done", "")
					p.wantFree(t)
					return
				}
				synctest.Sleep(mountGateWait)
				want(t, p.result(t, c), "done", "file_operation_timeout")
				if !consoleHas(t, p.harness, gateBusyLine) {
					t.Fatalf("console %q", tail(t, p.m, p.spec.GetServerId()))
				}
				leave()
				p.wantFree(t)
				want(t, p.result(t, p.begin(t)), "done", "")
			})
		})
	}
}

// Docker's start call ends without an answer, and Docker goes on with it. The
// gate stays closed until an observation shows the container running or gone,
// and the mounts are looked at then.
//
// Task: TASK-0558 AC-02
// Threat: T-C12
func TestAttackGateAfterAStartWithoutAnAnswer(t *testing.T) {
	setup := func(t *testing.T, late time.Duration) (*pointsHarness, *daemonv1.Command) {
		p := newPointsHarness(t, "/home/container/maps")
		p.rec.failBoot, p.rec.late = context.DeadlineExceeded, late
		p.mounter.invisible = "/home/container/maps"
		c := p.begin(t)
		if !held(p.gate) || len(p.rec.started) != 1 {
			t.Fatalf("gate open after the call, starts %v", p.rec.started)
		}
		p.rec.set(func() { p.rec.failBoot = nil })
		return p, c
	}
	t.Run("the container runs", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			p, c := setup(t, 500*time.Millisecond)
			defer p.close()
			synctest.Sleep(700 * time.Millisecond)
			if !held(p.gate) {
				t.Fatal("gate open before anybody looked")
			}
			synctest.Sleep(time.Second)
			r := p.result(t, c)
			want(t, r, "done", "")
			p.wantState(t, running)
			p.wantFree(t)
			// The mounts of the late container were checked and one is not there.
			if id := p.spec.GetMounts()[0].GetMountId(); !slices.Equal(p.mounter.verified, []int{4242}) || skippedOf(t, r)[id] != "mount_invalid" {
				t.Fatalf("verified %v, skipped %v", p.mounter.verified, skippedOf(t, r))
			}
			if !consoleHas(t, p.harness, "[halvo] mount /home/container/maps skipped: mount_invalid") || len(p.rec.started) != 1 {
				t.Fatalf("console %q, starts %v", tail(t, p.m, p.spec.GetServerId()), p.rec.started)
			}
		})
	})
	t.Run("the container is gone", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			p, c := setup(t, 0)
			defer p.close()
			removed := false
			p.rec.set(func() {
				p.rec.onRemove = func() {
					if !removed && !held(p.gate) {
						t.Error("gate open while the container could still start")
					}
					removed = true
				}
			})
			synctest.Sleep(2 * time.Second)
			want(t, p.result(t, c), "done", "")
			if !removed || !slices.Equal(p.rec.started, []bool{true, true}) {
				t.Fatalf("removed %v, gate held at the starts %v", removed, p.rec.started)
			}
			p.wantFree(t)
		})
	})
	t.Run("Docker does not answer at all", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			p, c := setup(t, 0)
			defer p.close()
			p.rec.set(func() { p.rec.hung = true })
			synctest.Sleep(mountGateKept - time.Second)
			if !held(p.gate) {
				t.Fatal("gate open before the limit")
			}
			synctest.Sleep(2 * time.Second)
			p.wantFree(t)
			p.rec.set(func() { p.rec.hung = false })
			synctest.Sleep(time.Minute)
			want(t, p.result(t, c), "done", "start_timeout")
			p.wantFree(t)
			want(t, p.result(t, p.begin(t)), "done", "")
		})
	})
	t.Run("the daemon ends", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			p, _ := setup(t, 0)
			defer p.close()
			p.m.Close()
			p.wantFree(t)
		})
	})
}

// A restore or a transfer that has locked the files is named as such, and the
// start does not claim to have waited.
//
// Task: TASK-0558 AC-02
func TestMountPointBehindAFence(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := newPointsHarness(t, "/home/container/maps")
		defer p.close()
		root, err := p.o.Egg.Roots(t.Context(), p.spec.GetServerId(), 1<<30)
		if err != nil {
			t.Fatal(err)
		}
		defer func() {
			if err := root.Close(context.Background()); err != nil {
				t.Error(err)
			}
		}()
		fence, err := p.gate.AcquireFence(t.Context(), "op", root)
		if err != nil {
			t.Fatal(err)
		}
		defer fence.Release()
		begun := time.Now()
		want(t, p.result(t, p.begin(t)), "done", "server_busy")
		if time.Since(begun) >= time.Second || consoleHas(t, p.harness, gateBusyLine) || !consoleHas(t, p.harness, "[halvo] start failed: a restore or a transfer has locked the files of this server. Start it again when that is done") {
			t.Fatalf("after %v: console %q", time.Since(begun), tail(t, p.m, p.spec.GetServerId()))
		}
	})
}

// What a killed daemon left of a look at an image goes with the next start of
// the daemon, and at the latest with the server.
//
// Task: TASK-0558 AC-02
func TestLeftoverImageLookIsRemoved(t *testing.T) {
	leftover := func(e *eggHarness, command string) string {
		name := "halvo-" + e.spec.GetServerId() + "-look-" + command
		e.tasks.mu.Lock()
		defer e.tasks.mu.Unlock()
		e.tasks.tasks[name] = &fakeTask{id: name, req: runtime.TaskRequest{Name: name, Labels: map[string]string{"halvo.role": runtime.RoleLook, "halvo.command_id": command}}, exit: make(chan struct{})}
		return name
	}
	left := func(e *eggHarness, name string) bool {
		e.tasks.mu.Lock()
		defer e.tasks.mu.Unlock()
		return e.tasks.tasks[name] != nil
	}
	synctest.Test(t, func(t *testing.T) {
		e := newEggHarness(t, true)
		defer e.close()
		e.installed(t)
		name := leftover(e, ids.New(ids.Command))
		e.restart(t)
		synctest.Wait()
		if left(e, name) {
			t.Error("still there after the start of the daemon")
		}
		name = leftover(e, ids.New(ids.Command))
		e.submit(t, lifecycleCommand(e.spec.GetServerId(), "delete", 0))
		synctest.Wait()
		if left(e, name) {
			t.Error("still there after the deletion of the server")
		}
	})
}

// Every command that pulls an image looks at it in the same phase, before a
// container is created of it: the creation holds the placement lock of the
// node. A look that fails is left to the creation.
//
// Task: TASK-0558 AC-02
func TestImageIsLookedAtAheadOfTheCreation(t *testing.T) {
	for name, fail := range map[string]error{"found": nil, "failed": errors.New("docker: no answer")} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				e := newEggHarness(t, true)
				defer e.close()
				e.rt.lookAheadErr = fail
				e.tasks.onStart = func(*fakeTask) (int32, string, bool) { return 0, "", true }
				var want [][3]string
				run := func(c *daemonv1.Command, image string) {
					t.Helper()
					e.images.delay = time.Minute
					e.submit(t, c)
					synctest.Wait()
					if e.rt.mu.Lock(); len(e.rt.lookedAhead) != len(want) {
						t.Errorf("looked before the pull: %q", e.rt.lookedAhead)
					}
					e.rt.mu.Unlock()
					synctest.Sleep(5 * time.Minute)
					if got := e.result(t, c); got.Phase != "done" || got.ErrorCode != "" {
						t.Fatalf("%+v", got)
					}
					want = append(want, [3]string{e.spec.GetServerId(), c.GetCommandId(), image})
				}
				run(command(e.spec.GetServerId(), "create"), e.spec.GetImage())
				run(installCommand(e.spec.GetServerId(), false), e.spec.GetInstall().GetImage())
				run(command(e.spec.GetServerId(), "start"), e.spec.GetImage())
				if !slices.Equal(e.rt.lookedAhead, want) {
					t.Errorf("looked at %q, want %q", e.rt.lookedAhead, want)
				}
			})
		})
	}
}
