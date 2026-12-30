package server

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/fs"
	"github.com/halvo/halvo/internal/daemon/idmap"
	"github.com/halvo/halvo/internal/daemon/install"
	"github.com/halvo/halvo/internal/daemon/network"
	"github.com/halvo/halvo/internal/daemon/resources"
	"github.com/halvo/halvo/internal/daemon/runtime"
	"github.com/halvo/halvo/internal/daemon/store"
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/halvo/halvo/internal/shared/jvm"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// fakeVolumes records creates; the mountpoint is a real directory.
type fakeVolumes struct {
	mu      sync.Mutex
	dir     string
	creates int
	delay   time.Duration
	failed  map[string]bool
}

func (v *fakeVolumes) Create(ctx context.Context, id string, _ int64, ready func() error) error {
	if v.delay > 0 {
		select {
		case <-time.After(v.delay):
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	v.mu.Lock()
	v.creates++
	v.mu.Unlock()
	if err := os.MkdirAll(v.Mountpoint(id), 0750); err != nil {
		return err
	}
	return ready()
}
func (v *fakeVolumes) Remount(_ context.Context, id string, _ int64) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.failed[id] {
		return runtime.Failure("volume_failed")
	}
	return nil
}
func (v *fakeVolumes) Mountpoint(id string) string { return filepath.Join(v.dir, id) }

// fakeImages delays every pull.
type fakeImages struct {
	mu    sync.Mutex
	delay time.Duration
	pulls int
	fail  error
}

func (f *fakeImages) Ensure(ctx context.Context, _, ref string) (string, string, error) {
	f.mu.Lock()
	f.pulls++
	delay, fail := f.delay, f.fail
	f.mu.Unlock()
	if delay > 0 {
		select {
		case <-time.After(delay):
		case <-ctx.Done():
			return "", "", errors.New("image_pull_timeout")
		}
	}
	if fail != nil {
		return "", "", fail
	}
	return ref, "", nil
}

// fakeNetwork has the gate of the real guard.
type fakeNetwork struct {
	down atomic.Bool
	gate network.StartGate
}

func (n *fakeNetwork) Require() error {
	if n.down.Load() {
		return runtime.Failure("network_unavailable")
	}
	return nil
}
func (n *fakeNetwork) Gateway() (netip.Addr, error) { return netip.MustParseAddr("172.29.0.1"), nil }
func (n *fakeNetwork) BeginStart(ctx context.Context) (func(), error) {
	end, err := n.gate.Enter(ctx)
	if err != nil {
		return nil, err
	}
	if err = n.Require(); err != nil {
		end()
		return nil, err
	}
	return end, nil
}

// fakeTask is an installer or fixup container.
type fakeTask struct {
	req    runtime.TaskRequest
	id     string
	status string
	code   int32
	output bytes.Buffer
	exit   chan struct{}
}

// fakeTasks runs tasks under test control: plan decides each task's fate
// when it starts.
type fakeTasks struct {
	mu      sync.Mutex
	tasks   map[string]*fakeTask
	n       int
	creates []string
	starts  []string
	sealed  []string // by SealTask
	kills   int
	removed []string
	// refuseRemove fails every removal of an installer, as a hanging Docker.
	refuseRemove bool
	// onStart sets the outcome of a started task: exit code, output, and
	// whether it exits at once; a task that does not exit runs until killed.
	onStart func(t *fakeTask) (code int32, output string, exits bool)
}

func newFakeTasks() *fakeTasks { return &fakeTasks{tasks: map[string]*fakeTask{}} }

func (f *fakeTasks) CreateTask(_ context.Context, r runtime.TaskRequest) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if t := f.tasks[r.Name]; t != nil {
		return t.id, nil
	}
	f.n++
	t := &fakeTask{req: r, id: "task-" + r.Name, status: runtime.TaskCreated, exit: make(chan struct{})}
	f.tasks[r.Name] = t
	f.creates = append(f.creates, r.Name)
	return t.id, nil
}
func (f *fakeTasks) byID(id string) *fakeTask {
	for _, t := range f.tasks {
		if t.id == id {
			return t
		}
	}
	return nil
}
func (f *fakeTasks) InspectTask(_ context.Context, name string) (*runtime.TaskState, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	t := f.tasks[name]
	if t == nil {
		return nil, nil
	}
	return &runtime.TaskState{ID: t.id, Name: name, Status: t.status, ExitCode: t.code, Labels: t.req.Labels, Writable: !t.req.ReadonlyRootfs, ScratchBytes: t.req.ScratchBytes}, nil
}
func (f *fakeTasks) StartTask(_ context.Context, id string) error {
	f.mu.Lock()
	t := f.byID(id)
	if t == nil {
		f.mu.Unlock()
		return errors.New("missing")
	}
	t.status = runtime.TaskRunning
	f.starts = append(f.starts, t.req.Name)
	plan := f.onStart
	f.mu.Unlock()
	if plan != nil {
		code, out, exits := plan(t)
		f.mu.Lock()
		t.output.WriteString(out)
		if exits {
			t.status, t.code = runtime.TaskExited, code
			close(t.exit)
		}
		f.mu.Unlock()
	}
	return nil
}
func (f *fakeTasks) SealTask(_ context.Context, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if t := f.byID(id); t != nil {
		f.sealed = append(f.sealed, t.req.Name)
	}
	return nil
}
func (f *fakeTasks) finish(name string, code int32) {
	f.mu.Lock()
	defer f.mu.Unlock()
	t := f.tasks[name]
	if t.status == runtime.TaskRunning {
		t.status, t.code = runtime.TaskExited, code
		close(t.exit)
	}
}
func (f *fakeTasks) KillTask(_ context.Context, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.kills++
	if t := f.byID(id); t != nil && t.status == runtime.TaskRunning {
		t.status, t.code = runtime.TaskExited, 137
		close(t.exit)
	}
	return nil
}
func (f *fakeTasks) RemoveTask(_ context.Context, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	for name, t := range f.tasks {
		if t.id == id || name == id {
			if f.refuseRemove && t.req.Labels["halvo.role"] == "installer" {
				return errors.New("docker does not answer")
			}
			delete(f.tasks, name)
			f.removed = append(f.removed, name)
		}
	}
	return nil
}
func (f *fakeTasks) TaskOutput(ctx context.Context, id string, follow bool) (io.ReadCloser, error) {
	f.mu.Lock()
	t := f.byID(id)
	f.mu.Unlock()
	if t == nil {
		return nil, errors.New("missing")
	}
	if follow {
		select {
		case <-t.exit:
		case <-ctx.Done():
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	return io.NopCloser(bytes.NewReader(append([]byte{}, t.output.Bytes()...))), nil
}
func (f *fakeTasks) WaitTask(ctx context.Context, id string) (int32, error) {
	f.mu.Lock()
	t := f.byID(id)
	f.mu.Unlock()
	if t == nil {
		return 0, errors.New("missing")
	}
	select {
	case <-t.exit:
		f.mu.Lock()
		defer f.mu.Unlock()
		return t.code, nil
	case <-ctx.Done():
		return 0, ctx.Err()
	}
}
func (f *fakeTasks) ListTasks(context.Context) ([]runtime.TaskState, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []runtime.TaskState
	for name, t := range f.tasks {
		out = append(out, runtime.TaskState{ID: t.id, Name: name, Labels: t.req.Labels})
	}
	return out, nil
}

func fsOwner() fs.Owner {
	uid, gid := os.Geteuid(), os.Getegid()
	if uid == 0 || gid == 0 {
		return fs.Owner{UID: 1000, GID: 1000}
	}
	return fs.Owner{UID: uid, GID: gid}
}

func eggSpec() *daemonv1.ServerSpec {
	s := testSpec()
	s.Environment["LEVEL"] = "a"
	s.Environment["TOKEN"] = "hunter2"
	s.RedactedVariables = []string{"TOKEN"}
	s.ConfigFiles = []*daemonv1.ConfigFile{{Path: "server.properties", Parser: daemonv1.ConfigParser_CONFIG_PARSER_PROPERTIES, Create: true, Edits: []*daemonv1.ConfigEdit{
		{Key: "level", Value: "b", Type: daemonv1.ConfigValueType_CONFIG_VALUE_TYPE_AUTO, WhenCurrentEquals: proto.String("a")},
		{Key: "level", Value: "c", Type: daemonv1.ConfigValueType_CONFIG_VALUE_TYPE_AUTO, WhenCurrentEquals: proto.String("b")},
		{Key: "server-port", Value: "{{server.container_port}}", Type: daemonv1.ConfigValueType_CONFIG_VALUE_TYPE_AUTO},
	}}}
	s.Install = &daemonv1.InstallSpec{Image: "halvo/test-installer:m2", Shell: daemonv1.InstallShell_INSTALL_SHELL_ASH, Script: "echo {{server.id}} $TOKEN\n", TimeoutSeconds: 60}
	return s
}

type eggHarness struct {
	*harness
	volumes *fakeVolumes
	images  *fakeImages
	net     *fakeNetwork
	tasks   *fakeTasks
	logs    string
}

func newEggHarness(t *testing.T, ready bool) *eggHarness {
	t.Helper()
	s, err := store.Open(context.Background(), t.TempDir(), 1)
	if err != nil {
		t.Fatal(err)
	}
	spec := eggSpec()
	rt := &fakeRuntime{ready: ready}
	e := &eggHarness{volumes: &fakeVolumes{dir: t.TempDir(), failed: map[string]bool{}}, images: &fakeImages{}, net: &fakeNetwork{}, tasks: newFakeTasks(), logs: filepath.Join(t.TempDir(), "logs")}
	o := Options{Store: s, Runtime: rt, Policy: testPolicy(spec.GetImage(), "halvo/test-installer:m2"), Admission: runtime.NewAdmission(func(context.Context) (uint64, error) { return 1 << 50, nil }, 1<<30, 30<<20), GetSpec: func(context.Context, string) (*daemonv1.ServerSpec, error) {
		return proto.Clone(spec).(*daemonv1.ServerSpec), nil
	}, Egg: EggOptions{Volumes: e.volumes, Images: e.images, Network: e.net, Tasks: e.tasks, StateDir: t.TempDir(), InstallLogDir: e.logs, ContainerIDs: idmap.IDs{UID: 988, GID: 988}, Installer: func() (uint64, string) { return 1 << 30, "" },
		Roots: func(ctx context.Context, id string, quota int64) (*fs.Root, error) {
			return fs.New(ctx, e.volumes.Mountpoint(id), fs.Config{QuotaBytes: quota, Options: fs.Options{Owner: fsOwner(), MinFreeBytes: 1}})
		}}}
	m, err := New(context.Background(), o)
	if err != nil {
		t.Fatal(err)
	}
	e.harness = &harness{m: m, s: s, rt: rt, spec: spec, o: o}
	return e
}

func installCommand(server string, reinstall bool) *daemonv1.Command {
	return &daemonv1.Command{CommandId: ids.New(ids.Command), ExpiresAt: timestamppb.New(time.Now().Add(time.Hour)), Action: &daemonv1.Command_InstallServer{InstallServer: &daemonv1.InstallServer{ServerId: server, Generation: 1, Reinstall: reinstall}}}
}

func (e *eggHarness) submit(t *testing.T, c *daemonv1.Command) {
	t.Helper()
	if _, err := e.m.Submit(context.Background(), c); err != nil {
		t.Fatal(err)
	}
}

func (e *eggHarness) restart(t *testing.T) {
	t.Helper()
	e.m.Close()
	m, err := New(context.Background(), e.o)
	if err != nil {
		t.Fatal(err)
	}
	e.m = m
}

func (e *eggHarness) installed(t *testing.T) {
	t.Helper()
	e.send(t, "create")
	synctest.Wait()
}

// AC: SPEC-0001 AC-28
func TestDiskReserveRefusesCreateAndStartBeforeDocker(t *testing.T) {
	for _, action := range []string{"create", "start"} {
		t.Run(action, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				h := newHarness(t, true)
				defer h.close()
				if action == "start" {
					c := h.send(t, "create")
					if got := h.result(t, c); got.ErrorCode != "" {
						t.Fatal(got)
					}
				}
				// The actor is idle after send's synctest.Wait. Simulate a
				// filesystem that fell below the reserve since provisioning.
				h.o.Admission.Free = func(context.Context) (uint64, error) { return (1 << 30) - 1, nil }
				h.o.Admission.Release(h.spec.GetServerId())
				creates, starts := h.rt.creates, h.rt.starts
				c := h.send(t, action)
				if got := h.result(t, c); got.Phase != "done" || got.ErrorCode != "disk_reserve_exceeded" {
					t.Fatalf("%s: %+v", action, got)
				}
				if h.rt.creates != creates || h.rt.starts != starts {
					t.Fatalf("%s reached Docker: creates %d→%d, starts %d→%d", action, creates, h.rt.creates, starts, h.rt.starts)
				}
			})
		})
	}
}

// AC-25 (actor part), AC-50: CreateServer runs volume, pull and container
// phases; a 14-minute pull still succeeds; the phase deadlines are written
// before each phase and never exceed the execution deadline.
// AC: SPEC-0002 AC-25
// AC: SPEC-0002 AC-50
func TestCreatePhasesAndLongPull(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		e := newEggHarness(t, true)
		defer e.close()
		e.images.delay = 14 * time.Minute
		c := command(e.spec.GetServerId(), "create")
		accepted := time.Now()
		e.submit(t, c)
		synctest.Wait()
		r := e.result(t, c)
		if r.Phase != "pulling" || r.ProvisionDeadline.IsZero() || !r.PullDeadline.Equal(accepted.Add(PullBudget)) {
			t.Fatalf("%+v", r)
		}
		synctest.Sleep(14*time.Minute + time.Second)
		r = e.result(t, c)
		if r.Phase != "done" || r.ErrorCode != "" || e.volumes.creates != 1 || r.ExecutionDeadline.Sub(accepted) != createExecution {
			t.Fatalf("%+v", r)
		}
		if r.PullDeadline.After(r.ExecutionDeadline) || r.ProvisionDeadline.After(r.ExecutionDeadline) {
			t.Fatal("phase deadline beyond the execution deadline")
		}
	})
}

// AC-50: each phase fails with its own code at its own deadline, and the
// deadline survives a restart unchanged.
// AC: SPEC-0002 AC-50
func TestPhaseDeadlines(t *testing.T) {
	t.Run("provision_timeout", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			e := newEggHarness(t, true)
			defer e.close()
			e.volumes.delay = time.Hour
			c := command(e.spec.GetServerId(), "create")
			e.submit(t, c)
			synctest.Wait()
			before := e.result(t, c).ProvisionDeadline
			synctest.Sleep(time.Minute)
			e.restart(t)
			synctest.Wait()
			if got := e.result(t, c); !got.ProvisionDeadline.Equal(before) || got.Phase != "applying_volume" {
				t.Fatalf("deadline moved: %+v", got)
			}
			synctest.Sleep(VolumeBudget)
			if got := e.result(t, c); got.ErrorCode != "provision_timeout" {
				t.Fatalf("%+v", got)
			}
		})
	})
	t.Run("image_pull_timeout", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			e := newEggHarness(t, true)
			defer e.close()
			e.images.delay = time.Hour
			c := command(e.spec.GetServerId(), "create")
			e.submit(t, c)
			synctest.Wait()
			before := e.result(t, c).PullDeadline
			synctest.Sleep(10 * time.Minute)
			e.restart(t)
			synctest.Wait()
			if got := e.result(t, c); !got.PullDeadline.Equal(before) {
				t.Fatal("pull deadline moved")
			}
			synctest.Sleep(6 * time.Minute)
			if got := e.result(t, c); got.ErrorCode != "image_pull_timeout" {
				t.Fatalf("%+v", got)
			}
		})
	})
	t.Run("config_patch_timeout", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			e := newEggHarness(t, true)
			defer e.close()
			e.installed(t)
			c := command(e.spec.GetServerId(), "start")
			// Crash after the plan pass, before config_planned is journaled.
			e.m.options.Hook = func(p string, cmd *store.Command) error {
				if p == "before:config_planned" {
					return ErrCrash
				}
				return nil
			}
			e.submit(t, c)
			if err := <-e.m.Errors; !errors.Is(err, ErrCrash) {
				t.Fatal(err)
			}
			before := e.result(t, c)
			if before.Phase != "configuring" || before.ConfigDeadline.IsZero() {
				t.Fatalf("%+v", before)
			}
			synctest.Sleep(time.Until(before.ConfigDeadline) + time.Second)
			e.restart(t)
			synctest.Wait()
			if got := e.result(t, c); got.ErrorCode != "config_patch_timeout" || !got.ConfigDeadline.Equal(before.ConfigDeadline) || e.rt.starts != 0 {
				t.Fatalf("%+v", got)
			}
		})
	})
	t.Run("install_timeout", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			e := newEggHarness(t, true)
			defer e.close()
			e.installed(t)
			e.tasks.onStart = func(*fakeTask) (int32, string, bool) { return 0, "", false } // never exits
			c := installCommand(e.spec.GetServerId(), false)
			e.submit(t, c)
			synctest.Wait()
			deadline := e.result(t, c).InstallDeadline
			e.restart(t)
			synctest.Wait()
			if got := e.result(t, c); !got.InstallDeadline.Equal(deadline) || got.Phase != "installing" {
				t.Fatalf("%+v", got)
			}
			synctest.Sleep(time.Until(deadline) + time.Second)
			if got := e.result(t, c); got.ErrorCode != "install_timeout" || e.tasks.kills == 0 {
				t.Fatalf("%+v kills %d", got, e.tasks.kills)
			}
		})
	})
	t.Run("fixup_timeout", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			e := newEggHarness(t, true)
			defer e.close()
			e.installed(t)
			e.tasks.onStart = func(task *fakeTask) (int32, string, bool) {
				return 0, "", task.req.Labels["halvo.role"] == "installer" // fixups hang
			}
			c := installCommand(e.spec.GetServerId(), false)
			e.submit(t, c)
			synctest.Wait()
			for attempt := 1; attempt <= 3; attempt++ {
				r := e.result(t, c)
				if r.FixupAttempt != attempt || r.Phase != "fixing" {
					t.Fatalf("attempt %d: %+v", attempt, r)
				}
				synctest.Sleep(time.Until(r.FixupDeadline) + time.Second)
			}
			if got := e.result(t, c); got.ErrorCode != "fixup_timeout" {
				t.Fatalf("%+v", got)
			}
		})
	})
}

// AC-24, AC-53: start patches config files through fs before the container
// is created (a→b, b→c ends as b); created files carry the owner; a failing
// patch reports config_patch_failed and starts no container.
// AC: SPEC-0002 AC-24
// AC: SPEC-0002 AC-53
// AC: SPEC-0002 AC-33
func TestStartPatchesConfigFiles(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		e := newEggHarness(t, true)
		defer e.close()
		e.installed(t)
		dir := e.volumes.Mountpoint(e.spec.GetServerId())
		if err := os.WriteFile(filepath.Join(dir, "server.properties"), []byte("level=a\n"), 0600); err != nil {
			t.Fatal(err)
		}
		c := e.send(t, "start")
		synctest.Wait()
		if got := e.result(t, c); got.Phase != "done" || got.ErrorCode != "" {
			t.Fatalf("%+v", got)
		}
		b, _ := os.ReadFile(filepath.Join(dir, "server.properties")) //nolint:gosec // test input
		if string(b) != "level=b\nserver-port=25565\n" {
			t.Fatalf("patched %q", b)
		}
		if _, err := os.Stat(configStaging(e, c.GetCommandId())); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("staging not removed at done")
		}
		e.send(t, "stop")
		synctest.Wait()
		// A symlink makes the next start fail before any container starts.
		if err := os.Remove(filepath.Join(dir, "server.properties")); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink("/etc/passwd", filepath.Join(dir, "server.properties")); err != nil {
			t.Fatal(err)
		}
		starts := e.rt.starts
		c = e.send(t, "start")
		synctest.Wait()
		if got := e.result(t, c); got.ErrorCode != "config_patch_failed" || e.rt.starts != starts {
			t.Fatalf("%+v starts %d→%d", got, starts, e.rt.starts)
		}
	})
}

func configStaging(e *eggHarness, id string) string {
	return filepath.Join(e.o.Egg.StateDir, "config-staging", id)
}

// AC-53 (3) through the actor: a crash after the write and before the entry
// is published resumes, finds b and never turns it into c.
// AC: SPEC-0002 AC-53
func TestStartCrashAfterPublishWrite(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		e := newEggHarness(t, true)
		defer e.close()
		e.installed(t)
		dir := e.volumes.Mountpoint(e.spec.GetServerId())
		if err := os.WriteFile(filepath.Join(dir, "server.properties"), []byte("level=a\n"), 0600); err != nil {
			t.Fatal(err)
		}
		e.m.options.Hook = func(p string, c *store.Command) error {
			if p == "after:publish" {
				return ErrCrash
			}
			return nil
		}
		c := command(e.spec.GetServerId(), "start")
		e.submit(t, c)
		if err := <-e.m.Errors; !errors.Is(err, ErrCrash) {
			t.Fatal(err)
		}
		if got := e.result(t, c); got.Phase != "config_planned" || got.ConfigPlan[0].State != "planned" {
			t.Fatalf("%+v", got)
		}
		b, _ := os.ReadFile(filepath.Join(dir, "server.properties")) //nolint:gosec // test input
		if string(b) != "level=b\nserver-port=25565\n" {
			t.Fatalf("written %q", b)
		}
		e.o.Hook = nil
		e.restart(t)
		synctest.Wait()
		b, _ = os.ReadFile(filepath.Join(dir, "server.properties")) //nolint:gosec // test input
		if got := e.result(t, c); got.Phase != "done" || got.ErrorCode != "" || string(b) != "level=b\nserver-port=25565\n" {
			t.Fatalf("%+v %q", got, b)
		}
	})
}

// AC-31: every cell of the operation table of § Behavior 7.
// AC: SPEC-0002 AC-31
func TestOperationCells(t *testing.T) {
	t.Run("none/install offline → installing → succeeded", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			e := newEggHarness(t, true)
			defer e.close()
			e.installed(t)
			e.tasks.onStart = func(*fakeTask) (int32, string, bool) { return 0, "token hunter2\n", true }
			c := installCommand(e.spec.GetServerId(), false)
			e.submit(t, c)
			synctest.Wait()
			r := e.result(t, c)
			if r.Phase != "done" || r.ErrorCode != "" || r.Install == nil || len(e.tasks.creates) != 2 {
				t.Fatalf("%+v creates %v", r, e.tasks.creates)
			}
			for _, l := range r.Install.LogTail {
				if strings.Contains(l, "hunter2") {
					t.Fatal("hidden value in the tail")
				}
			}
			if len(e.tasks.tasks) != 0 {
				t.Fatal("installer containers left after done")
			}
		})
	})
	t.Run("none/install not offline without reinstall → server_busy", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			e := newEggHarness(t, true)
			defer e.close()
			e.installed(t)
			e.send(t, "start")
			synctest.Wait()
			c := installCommand(e.spec.GetServerId(), false)
			e.submit(t, c)
			synctest.Wait()
			if got := e.result(t, c); got.ErrorCode != "server_busy" {
				t.Fatalf("%+v", got)
			}
		})
	})
	t.Run("none/reinstall running → stop with the kill deadline, then installing", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			e := newEggHarness(t, true)
			defer e.close()
			e.installed(t)
			e.send(t, "start")
			synctest.Wait()
			if err := e.m.Input(context.Background(), e.spec.GetServerId(), "ignore-stop"); err != nil {
				t.Fatal(err)
			}
			e.tasks.onStart = func(*fakeTask) (int32, string, bool) { return 0, "", true }
			c := installCommand(e.spec.GetServerId(), true)
			start := time.Now()
			e.submit(t, c)
			synctest.Wait()
			if got := e.result(t, c); got.Phase != "stopping" || e.state(t) != daemonv1.ServerState_SERVER_STATE_STOPPING {
				t.Fatalf("%+v %s", got, e.state(t))
			}
			stop, _ := e.s.Command(context.Background(), "internal-stop:"+c.GetCommandId())
			if stop == nil || !stop.KillDeadline.Equal(start.Add(30*time.Second)) {
				t.Fatalf("stop %+v", stop)
			}
			synctest.Sleep(31 * time.Second)
			if got := e.result(t, c); got.Phase != "done" || got.ErrorCode != "" || e.rt.kills != 1 {
				t.Fatalf("%+v kills %d", got, e.rt.kills)
			}
		})
	})
	t.Run("none/reinstall with a pending start → start_canceled", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			e := newEggHarness(t, false)
			defer e.close()
			e.installed(t)
			start := e.send(t, "start")
			synctest.Wait()
			e.tasks.onStart = func(*fakeTask) (int32, string, bool) { return 0, "", true }
			c := installCommand(e.spec.GetServerId(), true)
			e.submit(t, c)
			synctest.Wait()
			if got := e.result(t, start); got.ErrorCode != "start_canceled" {
				t.Fatalf("%+v", got)
			}
		})
	})
	t.Run("installing/start → server_installing; installing/install → server_installing; installing/stop → no-op", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			e := newEggHarness(t, true)
			defer e.close()
			e.installed(t)
			e.tasks.onStart = func(*fakeTask) (int32, string, bool) { return 0, "", false }
			c := installCommand(e.spec.GetServerId(), false)
			e.submit(t, c)
			synctest.Wait()
			start := e.send(t, "start")
			other := installCommand(e.spec.GetServerId(), true)
			e.submit(t, other)
			stop := e.send(t, "stop")
			synctest.Wait()
			if got := e.result(t, start); got.ErrorCode != "server_installing" {
				t.Fatalf("start %+v", got)
			}
			if got := e.result(t, other); got.ErrorCode != "server_installing" {
				t.Fatalf("install %+v", got)
			}
			if got := e.result(t, stop); got.Phase != "done" || got.ErrorCode != "" {
				t.Fatalf("stop %+v", got)
			}
			if got := e.result(t, c); got.Phase != "installing" {
				t.Fatalf("install did not continue: %+v", got)
			}
			// A duplicate command ID joins.
			if _, err := e.m.Submit(context.Background(), c); err != nil {
				t.Fatal(err)
			}
			e.tasks.finish(InstallerName(e.spec.GetServerId(), c.GetCommandId()), 0)
			synctest.Wait()
			e.tasks.finish(FixupName(e.spec.GetServerId(), c.GetCommandId(), 1), 0)
			synctest.Wait()
			if got := e.result(t, c); got.Phase != "done" || got.ErrorCode != "" {
				t.Fatalf("%+v", got)
			}
		})
	})
}

// AC-30: the installer and fixup rows of § Resume tables and every crash
// boundary — after the phase write and before ContainerCreate, after
// ContainerCreate and before ContainerStart, after ContainerStart and
// before the journal write, while running, after the exit and before the
// journal write — for the installer and fixup attempts 1 and 2.
// AC: SPEC-0002 AC-30
func TestInstallCrashBoundaries(t *testing.T) {
	type boundary struct {
		hook    string
		attempt int // fixup attempt the crash happens in (0: installer)
	}
	var boundaries []boundary
	for _, h := range []string{"before:create_installer", "after:create_installer", "after:start_installer", "before:applying_fixup"} {
		boundaries = append(boundaries, boundary{h, 0})
	}
	for _, attempt := range []int{1, 2} {
		for _, h := range []string{"before:create_fixup", "after:create_fixup", "after:start_fixup", "before:done"} {
			boundaries = append(boundaries, boundary{h, attempt})
		}
	}
	for _, b := range boundaries {
		t.Run(strings.ReplaceAll(b.hook, ":", "_")+"/"+strconv.Itoa(b.attempt), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				e := newEggHarness(t, true)
				defer e.close()
				e.installed(t)
				fixups := 0
				e.tasks.onStart = func(task *fakeTask) (int32, string, bool) {
					if task.req.Labels["halvo.role"] == "fixup" {
						fixups++
						if b.attempt == 2 && task.req.Labels["halvo.attempt"] == "1" {
							return 1, "", true // attempt 1 fails so attempt 2 runs
						}
					}
					return 0, "out\n", true
				}
				e.m.options.Hook = func(p string, c *store.Command) error {
					if c.Action == "install" && p == b.hook && (b.attempt == 0 || c.FixupAttempt == b.attempt) {
						return ErrCrash
					}
					return nil
				}
				c := installCommand(e.spec.GetServerId(), false)
				e.submit(t, c)
				if err := <-e.m.Errors; !errors.Is(err, ErrCrash) {
					t.Fatal(err)
				}
				e.o.Hook = nil
				e.restart(t)
				synctest.Wait()
				got := e.result(t, c)
				if got.Phase != "done" || got.ErrorCode != "" {
					t.Fatalf("resume: %+v", got)
				}
				installers := 0
				for _, n := range e.tasks.creates {
					if strings.Contains(n, "-install-") {
						installers++
					}
				}
				if installers != 1 {
					t.Fatalf("installer created %d times", installers)
				}
			})
		})
	}
}

// AC-30: the remaining installer rows: exit ≠ 0, dead, missing while
// installing; and a running fixup across a restart.
// AC: SPEC-0002 AC-30
func TestInstallResumeRows(t *testing.T) {
	t.Run("exit 3 → install_failed with the exit code", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			e := newEggHarness(t, true)
			defer e.close()
			e.installed(t)
			e.tasks.onStart = func(*fakeTask) (int32, string, bool) { return 3, "boom\n", true }
			c := installCommand(e.spec.GetServerId(), false)
			e.submit(t, c)
			synctest.Wait()
			got := e.result(t, c)
			if got.ErrorCode != "install_failed" || got.Install == nil || got.Install.ExitCode == nil || *got.Install.ExitCode != 3 || got.Result().GetInstall().GetExitCode() != 3 {
				t.Fatalf("%+v", got)
			}
			if tail := strings.Join(got.Install.LogTail, "\n"); !strings.Contains(tail, "boom") {
				t.Fatalf("tail %q", tail)
			}
		})
	})
	t.Run("installer missing while installing → install_failed", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			e := newEggHarness(t, true)
			defer e.close()
			e.installed(t)
			e.tasks.onStart = func(*fakeTask) (int32, string, bool) { return 0, "", false }
			c := installCommand(e.spec.GetServerId(), false)
			e.submit(t, c)
			synctest.Wait()
			e.m.Close()
			e.tasks.mu.Lock()
			e.tasks.tasks = map[string]*fakeTask{}
			e.tasks.mu.Unlock()
			e.restart(t)
			synctest.Wait()
			if got := e.result(t, c); got.ErrorCode != "install_failed" || got.Install.ExitCode != nil {
				t.Fatalf("%+v", got)
			}
		})
	})
	t.Run("installer dead → install_failed", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			e := newEggHarness(t, true)
			defer e.close()
			e.installed(t)
			e.tasks.onStart = func(*fakeTask) (int32, string, bool) { return 0, "", false }
			c := installCommand(e.spec.GetServerId(), false)
			e.submit(t, c)
			synctest.Wait()
			e.m.Close()
			e.tasks.mu.Lock()
			for _, task := range e.tasks.tasks {
				task.status = runtime.TaskDead
			}
			e.tasks.mu.Unlock()
			e.restart(t)
			synctest.Wait()
			if got := e.result(t, c); got.ErrorCode != "install_failed" {
				t.Fatalf("%+v", got)
			}
		})
	})
	t.Run("running fixup across a restart keeps its deadline", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			e := newEggHarness(t, true)
			defer e.close()
			e.installed(t)
			e.tasks.onStart = func(task *fakeTask) (int32, string, bool) { return 0, "", task.req.Labels["halvo.role"] == "installer" }
			c := installCommand(e.spec.GetServerId(), false)
			e.submit(t, c)
			synctest.Wait()
			before := e.result(t, c)
			if before.Phase != "fixing" || before.FixupAttempt != 1 {
				t.Fatalf("%+v", before)
			}
			e.restart(t)
			synctest.Wait()
			after := e.result(t, c)
			if !after.FixupDeadline.Equal(before.FixupDeadline) || after.Phase != "fixing" {
				t.Fatalf("%+v", after)
			}
			e.tasks.finish(FixupName(e.spec.GetServerId(), c.GetCommandId(), 1), 0)
			synctest.Wait()
			if got := e.result(t, c); got.Phase != "done" || got.ErrorCode != "" {
				t.Fatalf("%+v", got)
			}
		})
	})
	t.Run("fixup fails three times → install_failed", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			e := newEggHarness(t, true)
			defer e.close()
			e.installed(t)
			e.tasks.onStart = func(task *fakeTask) (int32, string, bool) {
				if task.req.Labels["halvo.role"] == "fixup" {
					return 1, "", true
				}
				return 0, "", true
			}
			c := installCommand(e.spec.GetServerId(), false)
			e.submit(t, c)
			synctest.Wait()
			if got := e.result(t, c); got.ErrorCode != "install_failed" || got.FixupAttempt != 3 {
				t.Fatalf("%+v", got)
			}
		})
	})
	t.Run("no install script → succeeded without a container", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			e := newEggHarness(t, true)
			defer e.close()
			e.spec.Install = nil
			e.installed(t)
			c := installCommand(e.spec.GetServerId(), false)
			e.submit(t, c)
			synctest.Wait()
			if got := e.result(t, c); got.Phase != "done" || got.ErrorCode != "" || len(e.tasks.creates) != 0 {
				t.Fatalf("%+v", got)
			}
		})
	})
}

// AC-28 (unit part): the installer and fixup requests of § Container.
// AC: SPEC-0002 AC-28
func TestInstallerAndFixupRequests(t *testing.T) {
	s := eggSpec()
	r := InstallerRequest(s, "cmd_x", "halvo/test-installer:m2", "/srv/vol", "/state/install.sh", 1<<30, "")
	if r.Name != "halvo-"+s.GetServerId()+"-install-cmd_x" || r.User != "0:0" || strings.Join(r.CapAdd, ",") != "CHOWN,DAC_OVERRIDE,FOWNER" || !r.Network || !r.ReadonlyRootfs || r.Pids != 4096 || r.Tmpfs["/tmp"] != "size=256m,nosuid,nodev" || r.MemoryBytes != 1<<30 || r.CPUPercent != 100 {
		t.Fatalf("%+v", r)
	}
	if len(r.Mounts) != 2 || r.Mounts[0] != (runtime.Mount{Source: "/srv/vol", Target: "/mnt/server"}) || r.Mounts[1] != (runtime.Mount{Source: "/state/install.sh", Target: "/mnt/install/install.sh", ReadOnly: true}) {
		t.Fatalf("mounts %+v", r.Mounts)
	}
	if strings.Join(r.Cmd, " ") != "/bin/ash /mnt/install/install.sh" || r.Labels["halvo.role"] != "installer" || r.Labels["halvo.command_id"] != "cmd_x" {
		t.Fatalf("%+v", r)
	}
	if !strings.Contains(strings.Join(r.Env, "\n"), "TOKEN=hunter2") || !strings.Contains(strings.Join(r.Env, "\n"), "SERVER_PORT=25565") || !slices.Contains(r.Env, "TZ=UTC") {
		t.Fatalf("env %q", r.Env)
	}
	// SPEC-0014 D8: the node's zone replaces the hard-coded TZ=UTC, as given.
	if zoned := InstallerRequest(s, "cmd_x", "halvo/test-installer:m2", "/srv/vol", "/state/install.sh", 1<<30, "America/Argentina/Buenos_Aires"); !slices.Contains(zoned.Env, "TZ=America/Argentina/Buenos_Aires") || slices.Contains(zoned.Env, "TZ=UTC") {
		t.Fatalf("zoned env %q", zoned.Env)
	}
	f := FixupRequest(s, "cmd_x", 2, "halvo/test-installer:m2", "/srv/vol", 988, 988)
	if f.Name != "halvo-"+s.GetServerId()+"-fixup-cmd_x-2" || f.Network || strings.Join(f.CapAdd, ",") != "CHOWN,DAC_READ_SEARCH" || strings.Join(f.Cmd, " ") != "chown -R -- 988:988 /mnt/server" || len(f.Mounts) != 1 || !f.ReadonlyRootfs || f.Labels["halvo.attempt"] != "2" {
		t.Fatalf("%+v", f)
	}
}

// AC-29: the install log is redacted and the header names no values; the
// script is written literally (never templated).
// AC: SPEC-0002 AC-29
func TestInstallLogAndScript(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		e := newEggHarness(t, true)
		defer e.close()
		e.installed(t)
		var script string
		e.tasks.onStart = func(task *fakeTask) (int32, string, bool) {
			if task.req.Labels["halvo.role"] == "installer" {
				b, _ := os.ReadFile(task.req.Mounts[1].Source)
				script = string(b)
			}
			return 0, "secret is hunter2 ok\n", true
		}
		c := installCommand(e.spec.GetServerId(), false)
		e.submit(t, c)
		synctest.Wait()
		if script != "echo {{server.id}} $TOKEN\n" {
			t.Fatalf("script %q", script)
		}
		path, _ := install.LogPath(e.logs, e.spec.GetServerId(), c.GetCommandId())
		b, err := os.ReadFile(path) //nolint:gosec // test file
		if err != nil || strings.Contains(string(b), "hunter2") || !strings.Contains(string(b), "secret is [redacted] ok") || !strings.Contains(string(b), "hidden variables: TOKEN") {
			t.Fatalf("log %q %v", b, err)
		}
		if _, err = os.Stat(filepath.Join(e.o.Egg.StateDir, "install-scripts", c.GetCommandId())); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("script left after done")
		}
	})
}

// D42: quarantine stops a running server and fails a running install with
// network_unavailable; a volume that failed its startup check fails the
// server closed.
func TestQuarantineAndFailedVolume(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		e := newEggHarness(t, true)
		defer e.close()
		e.installed(t)
		e.tasks.onStart = func(*fakeTask) (int32, string, bool) { return 0, "", false }
		c := installCommand(e.spec.GetServerId(), false)
		e.submit(t, c)
		synctest.Wait()
		e.net.down.Store(true)
		e.m.Quarantine(context.Background())
		synctest.Wait()
		if got := e.result(t, c); got.ErrorCode != "network_unavailable" {
			t.Fatalf("%+v", got)
		}
		start := e.send(t, "start")
		synctest.Wait()
		if got := e.result(t, start); got.ErrorCode != "network_unavailable" {
			t.Fatalf("start %+v", got)
		}
		e.net.down.Store(false)
		e.volumes.failed[e.spec.GetServerId()] = true
		e.restart(t)
		start = e.send(t, "start")
		synctest.Wait()
		if got := e.result(t, start); got.ErrorCode != "volume_failed" {
			t.Fatalf("%+v", got)
		}
	})
}

// AC-29: after a restart the installer's Docker log is read from log_offset
// (bytes already in the install log are skipped); fewer bytes than the
// offset mean Docker rotated output away (gap).
// AC: SPEC-0002 AC-29
func TestCopyFromLogOffset(t *testing.T) {
	var out bytes.Buffer
	var progress []int64
	total, gap, err := copyFrom(context.Background(), strings.NewReader("already written|new output"), &out, int64(len("already written|")), func(n int64) error { progress = append(progress, n); return nil })
	if err != nil || gap || out.String() != "new output" || total != int64(len("already written|new output")) {
		t.Fatalf("%q %d %v %v", out.String(), total, gap, err)
	}
	out.Reset()
	total, gap, err = copyFrom(context.Background(), strings.NewReader("short"), &out, 100, func(int64) error { return nil })
	if err != nil || !gap || out.Len() != 0 || total != 100 {
		t.Fatalf("gap: %q %d %v %v", out.String(), total, gap, err)
	}
	big := strings.Repeat("x", 3*logOffsetInterval)
	_, _, err = copyFrom(context.Background(), strings.NewReader(big), io.Discard, 0, func(n int64) error { progress = append(progress, n); return nil })
	if err != nil || len(progress) < 2 {
		t.Fatalf("offset journaled %v times: %v", progress, err)
	}
}

// reviewUnknownTasks reports every task as unknown without an ID (Docker
// inspect failing) and refuses empty kill/remove targets.
type reviewUnknownTasks struct {
	*fakeTasks
	targets []string
	refuse  bool
}

func (f *reviewUnknownTasks) InspectTask(_ context.Context, name string) (*runtime.TaskState, error) {
	return &runtime.TaskState{Name: name, Status: runtime.TaskUnknown}, nil
}
func (f *reviewUnknownTasks) KillTask(_ context.Context, id string) error {
	f.targets = append(f.targets, id)
	if id == "" || f.refuse {
		return errors.New("refused")
	}
	return nil
}
func (f *reviewUnknownTasks) RemoveTask(_ context.Context, id string) error {
	f.targets = append(f.targets, id)
	if id == "" || f.refuse {
		return errors.New("refused")
	}
	return nil
}

// Review S3: an unknown state after 30 s is killed and removed by the
// deterministic name, never by an empty ID; a failed kill or removal is not
// treated as dead.
func TestUnknownTaskStateUsesNameAndFailsClosed(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := &reviewUnknownTasks{fakeTasks: newFakeTasks()}
		a := &actor{manager: &Manager{ctx: context.Background(), options: Options{Egg: EggOptions{Tasks: f}}}}
		st, err := a.inspectTask("halvo-known-installer")
		if err != nil || st.Status != runtime.TaskDead {
			t.Fatalf("%+v %v", st, err)
		}
		for _, target := range f.targets {
			if target != "halvo-known-installer" {
				t.Fatalf("targets %q", f.targets)
			}
		}
		f.targets, f.refuse = nil, true
		if st, err = a.inspectTask("halvo-known-installer"); err == nil {
			t.Fatalf("unconfirmed kill treated as %+v", st)
		}
	})
}

// Review B1: a volume that fails its check at daemon start stops the server
// that kept running on it while the daemon was down.
func TestFailedVolumeStopsRunningServer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		e := newEggHarness(t, true)
		defer e.close()
		e.installed(t)
		e.send(t, "start")
		synctest.Wait()
		e.m.Close()
		e.volumes.failed[e.spec.GetServerId()] = true
		m, err := New(context.Background(), e.o)
		if err != nil {
			t.Fatal(err)
		}
		e.m = m
		synctest.Wait()
		synctest.Sleep(31 * time.Second)
		e.rt.mu.Lock()
		running, kills, stops := e.rt.process.container.Running, e.rt.kills, e.rt.stops
		e.rt.mu.Unlock()
		if running || stops+kills == 0 {
			t.Fatalf("volume_failed at startup but server still running: kills=%d stops=%d", kills, stops)
		}
		if e.state(t) != daemonv1.ServerState_SERVER_STATE_OFFLINE {
			t.Fatalf("state %s", e.state(t))
		}
		start := e.send(t, "start")
		synctest.Wait()
		if got := e.result(t, start); got.ErrorCode != "volume_failed" {
			t.Fatalf("%+v", got)
		}
	})
}

// D64, D65: a start in shell mode hands the runtime exactly the rendered line,
// with a reference where the egg names a variable. The outcome the panel sees
// is the same line. An egg in argv mode still gets its values rendered.
//
// Task: TASK-0555 AC-02
// AC: SPEC-0002 AC-55
func TestStartInShellMode(t *testing.T) {
	const hostile = "$(touch pwned); `id` {{server.id}} {{config.token}}"
	for _, c := range []struct {
		mode       daemonv1.StartupMode
		argv, want []string
	}{
		{daemonv1.StartupMode_STARTUP_MODE_SHELL, []string{`./start --port {{server.container_port}} --level "{{var.LEVEL}}" && echo $(date) ${LEVEL}`}, []string{`./start --port 25565 --level "{{LEVEL}}" && echo $(date) ${LEVEL}`}},
		{daemonv1.StartupMode_STARTUP_MODE_ARGV, []string{"/halvo-test-server", "--level", "{{var.LEVEL}}"}, []string{"/halvo-test-server", "--level", hostile}},
		{daemonv1.StartupMode_STARTUP_MODE_UNSPECIFIED, []string{"/halvo-test-server", "{{server.id}}"}, []string{"/halvo-test-server", ""}},
	} {
		t.Run(c.mode.String(), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				e := newEggHarness(t, true)
				defer e.close()
				e.spec.StartupMode, e.spec.StartupArgv = c.mode, c.argv
				e.spec.Environment["LEVEL"] = hostile
				e.installed(t)
				start := e.send(t, "start")
				synctest.Wait()
				got := e.result(t, start)
				if got.Phase != "done" || got.ErrorCode != "" {
					t.Fatalf("%+v", got)
				}
				want := slices.Clone(c.want)
				if last := len(want) - 1; want[last] == "" {
					want[last] = e.spec.GetServerId()
				}
				if l := e.rt.launches[len(e.rt.launches)-1]; !slices.Equal(l.Argv, want) {
					t.Errorf("launched %q, want %q", l.Argv, want)
				}
				if outcome := got.Result().GetStart().GetEffectiveArgv(); !slices.Equal(outcome, want) {
					t.Errorf("effective argv %q, want %q", outcome, want)
				}
			})
		})
	}
}

// D65, D72: a value of the panel that is shell syntax, or a planner in shell
// mode, stops the start instead of reaching the line.
//
// Task: TASK-0555 AC-02
// AC: SPEC-0002 AC-55
func TestAttackPanelValueInShellLine(t *testing.T) {
	spec := testSpec()
	spec.StartupMode = daemonv1.StartupMode_STARTUP_MODE_SHELL
	spec.StartupArgv = []string{"./start --gateway {{node.gateway_ipv4}}"}
	if got, err := renderStartup(spec, "172.29.0.1", resources.Plan{HeapMiB: 32}); err != nil || !slices.Equal(got, []string{"./start --gateway 172.29.0.1"}) {
		t.Fatalf("%q, %v", got, err)
	}
	for _, gateway := range []string{"$(id)", "1.2.3.4;id", "`id`", "a b", "a\nb", "{{server.id}}", strings.Repeat("a", 256)} {
		if got, err := renderStartup(spec, gateway, resources.Plan{HeapMiB: 32}); runtime.Code(err) != "template_invalid" || got != nil {
			t.Errorf("%q: %q, %v", gateway, got, err)
		}
	}
	if got, err := renderStartup(spec, "172.29.0.1", resources.Plan{HeapMiB: 32, JVM: &jvm.Plan{}}); runtime.Code(err) != "validation_failed" || got != nil {
		t.Errorf("planner: %q, %v", got, err)
	}
}
