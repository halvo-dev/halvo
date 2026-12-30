package server

import (
	"cmp"
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/fs"
	"github.com/halvo/halvo/internal/daemon/runtime"
	"github.com/halvo/halvo/internal/daemon/store"
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/halvo/halvo/internal/shared/mounttarget"
	"google.golang.org/protobuf/proto"
)

const gateBusyLine = "[halvo] start failed: the files of this server were being written for more than 10 s. Start it again"

// dataMounter allows targets below the data directory and binds the ones whose
// mount point is ready, like the stager of a node with the operator's consent.
type dataMounter struct {
	fakeMounter
	refused bool              // the node does not allow them
	links   map[string]string // of the image, with the place each leads to
	held    []bool
	gate    *fs.RepairGate
	delay   time.Duration // of a lookup
}

func (d *dataMounter) Resolve(ctx context.Context, serverID string, specs []*daemonv1.Mount, open func(context.Context) (runtime.ImageView, error)) (map[string]string, error) {
	at, err := d.fakeMounter.Resolve(ctx, serverID, specs, open)
	if d.delay > 0 {
		<-time.After(d.delay)
	}
	for id, target := range at {
		for link, place := range d.links {
			if rest, ok := strings.CutPrefix(target, link+"/"); ok {
				at[id] = place + "/" + rest
			}
		}
	}
	return at, err
}

func (d *dataMounter) DataTargets(specs []*daemonv1.Mount, at map[string]string) (out []string) {
	for _, m := range specs {
		if place := at[m.GetMountId()]; !d.refused && mounttarget.InDataDir(place) {
			out = append(out, place)
		}
	}
	return out
}

func (d *dataMounter) Prepare(serverID string, specs []*daemonv1.Mount, at map[string]string, ready func(string) bool) (binds []runtime.Mount, skipped []*daemonv1.SkippedMount) {
	d.held = append(d.held, held(d.gate))
	for _, m := range specs {
		place := at[m.GetMountId()]
		switch {
		case !mounttarget.InDataDir(place) || !d.refused && ready(place):
			binds = append(binds, runtime.Mount{Source: "/state/mounts/" + serverID + "/" + m.GetMountId(), Target: place})
		case d.refused:
			skipped = append(skipped, &daemonv1.SkippedMount{MountId: m.GetMountId(), Reason: "mount_not_allowed"})
		default:
			skipped = append(skipped, &daemonv1.SkippedMount{MountId: m.GetMountId(), Reason: "mount_invalid"})
		}
	}
	return binds, skipped
}

// held reports whether a writer of the server's files would have to wait.
func held(g *fs.RepairGate) bool {
	leave, err := g.Enter(context.Background(), 0)
	if err == nil {
		leave()
	}
	return errors.Is(err, fs.ErrBusy)
}

// gateRuntime notes at every create and start whether the gate is held, and
// can fail them.
type gateRuntime struct {
	*fakeRuntime
	gate              *fs.RepairGate
	created, started  []bool
	mu                sync.Mutex // guards the fields below; set changes them during a start
	failNew, failBoot error
	late              time.Duration // failBoot, but the container starts after that time
	hung              bool          // Docker answers no observation
	onRemove          func()
	failImage         error
}

// set changes what the runtime does while a start is open.
func (r *gateRuntime) set(change func()) {
	r.mu.Lock()
	defer r.mu.Unlock()
	change()
}

func (r *gateRuntime) OpenImage(ctx context.Context, server, command, ref string) (runtime.ImageView, error) {
	if r.failImage != nil {
		return nil, r.failImage
	}
	return r.fakeRuntime.OpenImage(ctx, server, command, ref)
}

func (r *gateRuntime) Find(ctx context.Context, id string) (*runtime.Container, error) {
	r.mu.Lock()
	hung := r.hung
	r.mu.Unlock()
	if hung {
		return nil, errors.New("docker: no answer")
	}
	return r.fakeRuntime.Find(ctx, id)
}

func (r *gateRuntime) Remove(ctx context.Context, id string) error {
	r.mu.Lock()
	hook := r.onRemove
	r.mu.Unlock()
	if hook != nil {
		hook()
	}
	return r.fakeRuntime.Remove(ctx, id)
}

func (r *gateRuntime) Create(ctx context.Context, s *daemonv1.ServerSpec, l runtime.Launch) (*runtime.Container, error) {
	r.created = append(r.created, held(r.gate))
	if r.failNew != nil {
		return nil, r.failNew
	}
	return r.fakeRuntime.Create(ctx, s, l)
}

func (r *gateRuntime) Start(ctx context.Context, id string) error {
	r.started = append(r.started, held(r.gate))
	r.mu.Lock()
	fail, late := r.failBoot, r.late
	r.mu.Unlock()
	if fail != nil {
		if late > 0 {
			time.AfterFunc(late, func() { _ = r.fakeRuntime.Start(context.Background(), id) })
		}
		return fail
	}
	return r.fakeRuntime.Start(ctx, id)
}

type pointsHarness struct {
	*eggHarness
	gate    *fs.RepairGate
	rec     *gateRuntime
	mounter *dataMounter
	quota   int64 // instead of the server's, when it is set
}

// newPointsHarness is an installed server with one mount per target, on a node
// that allows targets below the data directory. It has no configuration files,
// whose phase takes the gate as well.
func newPointsHarness(t *testing.T, targets ...string) *pointsHarness {
	t.Helper()
	e := newEggHarness(t, true)
	gate := fs.NewRepairGate()
	p := &pointsHarness{eggHarness: e, gate: gate, rec: &gateRuntime{fakeRuntime: e.rt, gate: gate}, mounter: &dataMounter{gate: gate}}
	e.o.Runtime, e.o.Mounts = p.rec, p.mounter
	e.o.Egg.Gate = func(string, int64) *fs.RepairGate { return gate }
	e.o.Egg.Roots = func(ctx context.Context, id string, quota int64) (*fs.Root, error) {
		return fs.New(ctx, e.volumes.Mountpoint(id), fs.Config{QuotaBytes: cmp.Or(p.quota, quota), Gate: gate, Options: fs.Options{Owner: fsOwner(), MinFreeBytes: 1}})
	}
	e.spec.ConfigFiles = nil
	for _, target := range targets {
		e.spec.Mounts = append(e.spec.Mounts, &daemonv1.Mount{MountId: ids.New(ids.Mount), SourcePath: "/srv/mounts/maps", TargetPath: target})
	}
	e.restart(t)
	e.installed(t)
	return p
}

// data is the path of a target on the disk of the test.
func (p *pointsHarness) data(target string) string {
	return filepath.Join(p.volumes.Mountpoint(p.spec.GetServerId()), strings.TrimPrefix(target, mounttarget.DataDir))
}

// begin submits a start and returns before it is over.
func (p *pointsHarness) begin(t *testing.T) *daemonv1.Command {
	t.Helper()
	c := command(p.spec.GetServerId(), "start")
	c.GetStartServer().Generation = p.spec.GetGeneration()
	c.ExpiresAt.Seconds += 3600
	p.submit(t, c)
	synctest.Wait()
	return c
}

func (p *pointsHarness) wantFree(t *testing.T) {
	t.Helper()
	if held(p.gate) {
		t.Fatal("the write gate is still held")
	}
}

// boundTargets are the mounts of the last container.
func (p *pointsHarness) boundTargets() []string {
	var out []string
	for _, m := range p.rt.launches[len(p.rt.launches)-1].Mounts {
		out = append(out, m.Target)
	}
	return out
}

func consoleHas(t *testing.T, h *harness, line string) bool {
	t.Helper()
	return slices.Contains(tail(t, h.m, h.spec.GetServerId()), line)
}

// The start creates the missing mount point, and no writer of the daemon can
// replace it before the container runs.
//
// Task: TASK-0558 AC-02
func TestAttackMountPointIsHeldUntilTheContainerRuns(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := newPointsHarness(t, "/home/container/maps/shared", "/data/other")
		defer p.close()
		p.m.options.Hook = func(at string, _ *store.Command) error {
			if at == "after:start" && held(p.gate) {
				t.Error("the gate is held after the container started")
			}
			return nil
		}
		c := p.begin(t)
		want(t, p.result(t, c), "done", "")
		p.wantState(t, running)
		if info, err := os.Lstat(p.data("/home/container/maps/shared")); err != nil || !info.IsDir() {
			t.Fatalf("mount point %v %v", info, err)
		}
		if got := p.boundTargets(); !slices.Equal(got, []string{"/home/container/maps/shared", "/data/other"}) {
			t.Fatalf("mounts %q", got)
		}
		// The first create is the one of CreateServer, which has no mounts.
		if !slices.Equal(p.mounter.held, []bool{true}) || !slices.Equal(p.rec.created, []bool{false, true}) || !slices.Equal(p.rec.started, []bool{true}) {
			t.Fatalf("gate held: prepare %v, create %v, start %v", p.mounter.held, p.rec.created, p.rec.started)
		}
		p.wantFree(t)
	})
}

// A server without such a mount never takes the gate, and neither does a node
// without the operator's consent, also when the panel sent the target.
//
// Task: TASK-0558 AC-02
func TestAttackMountPointNeedsConsent(t *testing.T) {
	for name, target := range map[string]string{"other target": "/data/maps", "no consent": "/home/container/maps"} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				p := newPointsHarness(t, target)
				defer p.close()
				p.mounter.refused = true
				leave, err := p.gate.Enter(t.Context(), 0) // a writer is busy
				if err != nil {
					t.Fatal(err)
				}
				defer leave()
				r := p.result(t, p.begin(t))
				want(t, r, "done", "")
				if _, err := os.Lstat(p.data("/home/container/maps")); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("mount point: %v", err)
				}
				if name == "no consent" {
					id := p.spec.GetMounts()[0].GetMountId()
					if got := skippedOf(t, r); len(got) != 1 || got[id] != "mount_not_allowed" || len(p.boundTargets()) != 0 {
						t.Fatalf("skipped %v, mounts %q", got, p.boundTargets())
					}
					if !consoleHas(t, p.harness, "[halvo] mount /home/container/maps skipped: mount_not_allowed") {
						t.Fatalf("console %q", tail(t, p.m, p.spec.GetServerId()))
					}
				}
			})
		})
	}
}

// The users of a server own its data directory. A symlink or a file at the
// mount point or on the way to it is not mounted over; the server starts
// without the mount and says so.
//
// Task: TASK-0558 AC-02
// Threat: T-C12
func TestAttackMountPointIsNoPlainDirectory(t *testing.T) {
	const target = "/home/container/a/b"
	for name, plant := range map[string]func(t *testing.T, data string){
		"symlink": func(t *testing.T, data string) { mkdir(t, data, "a"); symlink(t, "/etc", data, "a/b") },
		"symlink inside": func(t *testing.T, data string) {
			mkdir(t, data, "a")
			mkdir(t, data, "c")
			symlink(t, "../c", data, "a/b")
		},
		"symlink in the way": func(t *testing.T, data string) { mkdir(t, data, "c/b"); symlink(t, "c", data, "a") },
		"file":               func(t *testing.T, data string) { mkdir(t, data, "a"); file(t, data, "a/b") },
		"file in the way":    func(t *testing.T, data string) { file(t, data, "a") },
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				p := newPointsHarness(t, target, "/home/container/good")
				defer p.close()
				plant(t, p.data(mounttarget.DataDir))
				r := p.result(t, p.begin(t))
				want(t, r, "done", "")
				p.wantState(t, running)
				if got := skippedOf(t, r); len(got) != 1 || got[p.spec.GetMounts()[0].GetMountId()] != "mount_invalid" {
					t.Fatalf("skipped %v", got)
				}
				if got := p.boundTargets(); !slices.Equal(got, []string{"/home/container/good"}) {
					t.Fatalf("mounts %q", got)
				}
				if !consoleHas(t, p.harness, "[halvo] mount "+target+" skipped: mount_invalid") {
					t.Fatalf("console %q", tail(t, p.m, p.spec.GetServerId()))
				}
				p.wantFree(t)
			})
		})
	}
}

func mkdir(t *testing.T, data, name string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(data, name), 0o750); err != nil {
		t.Fatal(err)
	}
}

func symlink(t *testing.T, to, data, name string) {
	t.Helper()
	if err := os.Symlink(to, filepath.Join(data, name)); err != nil {
		t.Fatal(err)
	}
}

func file(t *testing.T, data, name string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(data, name), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
}

// A full disk quota does not take a mount away whose mount point exists.
//
// Task: TASK-0558 AC-02
func TestMountPointWithAFullQuota(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := newPointsHarness(t, "/home/container/old", "/home/container/new")
		defer p.close()
		mkdir(t, p.data(mounttarget.DataDir), "old")
		file(t, p.data(mounttarget.DataDir), "world")
		p.quota = 1
		r := p.result(t, p.begin(t))
		want(t, r, "done", "")
		if got := p.boundTargets(); !slices.Equal(got, []string{"/home/container/old"}) {
			t.Fatalf("mounts %q, skipped %v", got, skippedOf(t, r))
		}
		p.wantFree(t)
	})
}

// A start that waits 10 s for the gate fails with a clear error. It does not
// start the server without the mount, and it does not keep the gate.
//
// Task: TASK-0558 AC-02
func TestMountPointGateStaysBusy(t *testing.T) {
	for _, existing := range []bool{true, false} {
		t.Run(map[bool]string{true: "existing mount point", false: "missing mount point"}[existing], func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				p := newPointsHarness(t, "/home/container/maps")
				defer p.close()
				if existing {
					mkdir(t, p.data(mounttarget.DataDir), "maps")
				}
				// A missing mount point is made by a writer, which only an
				// exclusive holder stops; an existing one waits for the writers.
				hold := func() (func(), error) { return p.gate.Enter(t.Context(), 0) }
				if !existing {
					hold = func() (func(), error) { return p.gate.Acquire(t.Context()) }
				}
				leave, err := hold()
				if err != nil {
					t.Fatal(err)
				}
				creates := len(p.rec.created)
				c := p.begin(t)
				if r := p.result(t, c); r.Phase != phaseMountPoints {
					t.Fatalf("phase %s", r.Phase)
				}
				synctest.Sleep(mountGateWait - time.Second)
				if r := p.result(t, c); r.Phase != phaseMountPoints {
					t.Fatalf("phase %s before the limit", r.Phase)
				}
				synctest.Sleep(2 * time.Second)
				want(t, p.result(t, c), "done", "file_operation_timeout")
				p.wantState(t, offline)
				if len(p.rec.created) != creates || !consoleHas(t, p.harness, gateBusyLine) {
					t.Fatalf("creates %d → %d, console %q", creates, len(p.rec.created), tail(t, p.m, p.spec.GetServerId()))
				}
				leave()
				p.wantFree(t)
				// The next start works.
				want(t, p.result(t, p.begin(t)), "done", "")
				p.wantFree(t)
			})
		})
	}
}

// loseObservation is a failed look at the server. The actor reads its journal
// before it replaces the record. A lock that both sides take there hides a race,
// so the record, and the spec as an update would, are replaced at once first.
// The actor calls began before that.
func loseObservation(t *testing.T, a *actor, began func()) {
	t.Helper()
	if err := a.call(t.Context(), func() error {
		began()
		record := *a.record
		a.record, a.spec = &record, proto.CloneOf(a.spec)
		if !a.isolate(errors.New("observation transport failed")) {
			return errors.New("isolation failed")
		}
		return nil
	}); err != nil {
		t.Error(err)
	}
}

// The observation of the server is lost while its start works in the
// background. The actor replaces its record then; the phases go on without
// reading it, which the race detector checks. They end before the actor's next
// look at the server, whose timer would hide the race. The two phases with
// configuration files read at once, so there the actor loses the observation
// right after it began the phase.
//
// Task: TASK-0558 AC-02
func TestStartWhileTheObservationIsLost(t *testing.T) {
	for _, phase := range []string{"pulling", "configuring", "config_planned", phaseMountPoints} {
		t.Run(phase, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				p := newPointsHarness(t, "/home/container/maps")
				defer p.close()
				p.m.mu.Lock()
				a := p.m.actors[p.spec.GetServerId()]
				p.m.mu.Unlock()
				switch phase {
				case "pulling":
					p.images.delay = 1500 * time.Millisecond
				case phaseMountPoints:
					p.mounter.delay = 1500 * time.Millisecond
				default:
					p.spec.ConfigFiles = eggSpec().GetConfigFiles()
					p.spec.Generation++
					lost := make(chan struct{})
					defer func() { <-lost }()
					var once sync.Once
					p.o.Hook = func(point string, _ *store.Command) error {
						if point == "before:"+phase {
							once.Do(func() {
								go func() { defer close(lost); loseObservation(t, a, func() {}) }()
								<-time.After(time.Millisecond) // until it waits for the actor
							})
						}
						return nil
					}
					p.restart(t)
					p.m.mu.Lock()
					a = p.m.actors[p.spec.GetServerId()]
					p.m.mu.Unlock()
				}
				c := p.begin(t)
				if p.o.Hook == nil {
					synctest.Sleep(time.Second)
					if r := p.result(t, c); r.Phase != phase {
						t.Fatalf("phase %s", r.Phase)
					}
					loseObservation(t, a, func() {})
				}
				synctest.Sleep(3 * time.Second)
				if r := p.result(t, c); r.Phase != "done" || r.ErrorCode != "" {
					t.Fatalf("%s %s", r.Phase, r.ErrorCode)
				}
				if got := p.boundTargets(); !slices.Equal(got, []string{"/home/container/maps"}) {
					t.Errorf("mounts %q", got)
				}
			})
		})
	}
}

// A writer that finishes within the 10 s only delays the start.
//
// Task: TASK-0558 AC-02
func TestMountPointWaitsForAWriter(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := newPointsHarness(t, "/home/container/maps")
		defer p.close()
		leave, err := p.gate.Enter(t.Context(), 0)
		if err != nil {
			t.Fatal(err)
		}
		c := p.begin(t)
		synctest.Sleep(mountGateWait / 2)
		if r := p.result(t, c); r.Phase != phaseMountPoints {
			t.Fatalf("phase %s", r.Phase)
		}
		leave()
		synctest.Wait()
		want(t, p.result(t, c), "done", "")
		p.wantFree(t)
	})
}

// A stop or a kill cancels a start that waits for the gate. The wait may still
// win the gate afterwards; it is given back at once.
//
// Task: TASK-0558 AC-02
func TestMountPointStartCanceled(t *testing.T) {
	for _, action := range []string{"stop", "kill"} {
		t.Run(action, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				p := newPointsHarness(t, "/home/container/maps")
				defer p.close()
				leave, err := p.gate.Enter(t.Context(), 0)
				if err != nil {
					t.Fatal(err)
				}
				creates := len(p.rec.created)
				c := p.begin(t)
				stop := command(p.spec.GetServerId(), "stop")
				if action == "kill" {
					stop.Action = &daemonv1.Command_KillServer{KillServer: &daemonv1.KillServer{ServerId: p.spec.GetServerId()}}
				}
				p.submit(t, stop)
				synctest.Wait()
				want(t, p.result(t, c), "done", "start_canceled")
				want(t, p.result(t, stop), "done", "")
				leave()
				synctest.Wait()
				p.wantFree(t)
				p.wantState(t, offline)
				if len(p.rec.created) != creates || len(p.rec.started) != 0 {
					t.Fatalf("the canceled start went on: creates %d → %d, starts %d", creates, len(p.rec.created), len(p.rec.started))
				}
				want(t, p.result(t, p.begin(t)), "done", "")
				p.wantFree(t)
			})
		})
	}
}

// A daemon that restarts at any point of such a start leaves the gate and goes
// on with the start.
//
// Task: TASK-0558 AC-02
func TestMountPointSurvivesADaemonRestart(t *testing.T) {
	for _, point := range []string{"before:" + phaseMountPoints, "after:" + phaseMountPoints, "before:applying_start", "before:start", "after:start"} {
		t.Run(point, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				p := newPointsHarness(t, "/home/container/maps")
				defer p.close()
				hit := false
				p.m.options.Hook = func(at string, c *store.Command) error {
					if at == point && c.Action == "start" {
						hit = true
						return ErrCrash
					}
					return nil
				}
				c := p.begin(t)
				if err := <-p.m.Errors; !hit || !errors.Is(err, ErrCrash) {
					t.Fatalf("hook %v, error %v", hit, err)
				}
				p.wantFree(t)
				p.restart(t)
				synctest.Wait()
				want(t, p.result(t, c), "done", "")
				p.wantState(t, running)
				if got := p.boundTargets(); !slices.Equal(got, []string{"/home/container/maps"}) || !p.rec.started[0] {
					t.Fatalf("mounts %q, gate at the start %v", got, p.rec.started)
				}
				if !slices.Equal(p.mounter.verified, []int{4242}) {
					t.Fatalf("mounts looked at after the start: %v", p.mounter.verified)
				}
				p.wantFree(t)
			})
		})
	}
}

// The daemon stops while a start waits for the gate: the wait ends, and the
// next daemon goes on with the start.
//
// Task: TASK-0558 AC-02
func TestMountPointWaitEndsWithTheDaemon(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := newPointsHarness(t, "/home/container/maps")
		defer p.close()
		leave, err := p.gate.Enter(t.Context(), 0)
		if err != nil {
			t.Fatal(err)
		}
		c := p.begin(t)
		p.m.Close()
		leave()
		p.wantFree(t)
		p.restart(t)
		synctest.Wait()
		want(t, p.result(t, c), "done", "")
		p.wantFree(t)
	})
}

// A gate that the wait won too late, for a start that was canceled meanwhile or
// for a daemon that stops, is given back.
//
// Task: TASK-0558 AC-02
func TestLateMountPointsAreDiscarded(t *testing.T) {
	for name, stopped := range map[string]bool{"canceled start": false, "stopped daemon": true} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				p := newPointsHarness(t)
				defer p.close()
				leave, err := p.gate.Acquire(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				if stopped {
					p.m.cancel()
					synctest.Wait() // the actor is gone
				}
				p.m.mu.Lock()
				p.m.actors[p.spec.GetServerId()].workDone <- workResult{id: "canceled", phase: phaseMountPoints, value: &mountPoints{leave: leave}}
				p.m.mu.Unlock()
				synctest.Wait()
				if stopped {
					p.m.Close()
				}
				p.wantFree(t)
			})
		})
	}
}

// A start that Docker refuses gives the gate back.
//
// Task: TASK-0558 AC-02
func TestMountPointGateAfterAFailedStart(t *testing.T) {
	for name, fail := range map[string]func(*pointsHarness){
		"create": func(p *pointsHarness) { p.rec.failNew = runtime.Failure("allocation_in_use") },
		"start":  func(p *pointsHarness) { p.rec.failBoot = runtime.Failure("allocation_in_use") },
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				p := newPointsHarness(t, "/home/container/maps")
				defer p.close()
				fail(p)
				want(t, p.result(t, p.begin(t)), "done", "allocation_in_use")
				p.wantFree(t)
			})
		})
	}
}
