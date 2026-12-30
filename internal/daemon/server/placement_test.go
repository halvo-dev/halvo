package server

import (
	"context"
	"errors"
	"io"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/resources"
	"github.com/halvo/halvo/internal/daemon/runtime"
)

// placementRuntime is a container list with cpusets and an Updater that
// records every update in order.
type placementRuntime struct {
	mu         sync.Mutex
	containers []runtime.Container
	tasks      []runtime.TaskState
	updates    []string
}

func (p *placementRuntime) List(context.Context) ([]runtime.Container, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.containers), nil
}
func (p *placementRuntime) Find(context.Context, string) (*runtime.Container, error) { return nil, nil }
func (p *placementRuntime) Create(context.Context, *daemonv1.ServerSpec, runtime.Launch) (*runtime.Container, error) {
	return nil, errors.New("unused")
}
func (p *placementRuntime) Remove(context.Context, string) error { return nil }
func (p *placementRuntime) Attach(context.Context, string) (runtime.Attachment, error) {
	return nil, errors.New("unused")
}
func (p *placementRuntime) Start(context.Context, string) error { return nil }
func (p *placementRuntime) Logs(context.Context, string, time.Time, time.Time) (io.ReadCloser, error) {
	return nil, errors.New("unused")
}
func (p *placementRuntime) Signal(context.Context, string, daemonv1.StopSignal) error { return nil }
func (p *placementRuntime) Kill(context.Context, string) error                        { return nil }
func (p *placementRuntime) Wait(context.Context, string) (int32, error)               { return 0, nil }
func (p *placementRuntime) Update(_ context.Context, id string, r runtime.Resources, set bool) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !set {
		return errors.New("cpuset not set")
	}
	p.updates = append(p.updates, id+"="+r.Cpuset)
	for i := range p.containers {
		if p.containers[i].ID == id {
			p.containers[i].Cpuset = r.Cpuset
		}
	}
	return nil
}
func (p *placementRuntime) Resources(context.Context, string) (runtime.Resources, error) {
	return runtime.Resources{}, nil
}
func (p *placementRuntime) CreateTask(context.Context, runtime.TaskRequest) (string, error) {
	return "", nil
}
func (p *placementRuntime) InspectTask(context.Context, string) (*runtime.TaskState, error) {
	return nil, nil
}
func (p *placementRuntime) StartTask(context.Context, string) error  { return nil }
func (p *placementRuntime) SealTask(context.Context, string) error   { return nil }
func (p *placementRuntime) KillTask(context.Context, string) error   { return nil }
func (p *placementRuntime) RemoveTask(context.Context, string) error { return nil }
func (p *placementRuntime) TaskOutput(context.Context, string, bool) (io.ReadCloser, error) {
	return nil, errors.New("unused")
}
func (p *placementRuntime) WaitTask(context.Context, string) (int32, error) { return 0, nil }
func (p *placementRuntime) ListTasks(context.Context) ([]runtime.TaskState, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.tasks), nil
}

// 4 cores with SMT: core i = logical {2i, 2i+1}.
func smtTopology() []resources.Core {
	var out []resources.Core
	for i := range 4 {
		out = append(out, resources.Core{Index: uint32(i), Logical: []uint32{uint32(2 * i), uint32(2*i + 1)}})
	}
	return out
}

func newPlacement(rt *placementRuntime) *Placement {
	return &Placement{Topology: smtTopology, Runtime: rt, Tasks: rt, Updater: rt}
}

// AC-17: dedicated validation (partial core, missing CPU, conflict, empty
// list, empty pool) fails cpu_cores_unavailable before any Docker effect;
// running shared containers and tasks are narrowed before the dedicated
// container; the pool widens again after it stopped.
// AC: SPEC-0004 AC-17
func TestPlacementDedicated(t *testing.T) {
	ctx := context.Background()
	rt := &placementRuntime{
		containers: []runtime.Container{{ID: "shared1", ServerID: "srv_shared", Running: true}, {ID: "ded1", ServerID: "srv_ded", Running: true, Dedicated: true, Cpuset: "6-7"}},
		tasks: []runtime.TaskState{{ID: "installer1", Status: runtime.TaskRunning}, {ID: "old", Status: runtime.TaskExited},
			// It never runs and may be gone at any moment (TASK-0558).
			{ID: "look", Labels: map[string]string{"halvo.role": runtime.RoleLook}}},
	}
	p := newPlacement(rt)
	for name, cpus := range map[string][]uint32{"partial core": {0}, "missing cpu": {8, 9}, "conflict": {6, 7}, "empty (stale)": nil, "empty pool": {0, 1, 2, 3, 4, 5}} {
		unlock := p.Lock()
		_, err := p.DedicatedLocked(ctx, "srv_new", cpus)
		unlock()
		if runtime.Code(err) != "cpu_cores_unavailable" {
			t.Errorf("%s: %v", name, err)
		}
	}
	if len(rt.updates) != 0 {
		t.Fatal("a refused placement updated containers", rt.updates)
	}
	unlock := p.Lock()
	set, err := p.DedicatedLocked(ctx, "srv_new", []uint32{2, 3})
	unlock()
	if err != nil || set != "2-3" {
		t.Fatal(set, err)
	}
	if !slices.Equal(rt.updates, []string{"shared1=0-1,4-5", "installer1=0-1,4-5"}) {
		t.Fatal("narrowing", rt.updates)
	}
	// A new shared container gets the narrowed pool.
	unlock = p.Lock()
	shared, n, err := p.SharedLocked(ctx, "srv_other")
	unlock()
	if err != nil || shared != "0-5" || n != 6 {
		// srv_new is not running yet in this fake: only srv_ded holds 6-7.
		t.Fatal(shared, n, err)
	}
	// The dedicated server stops: Widen restores the full pool.
	rt.containers = rt.containers[:1]
	rt.updates = nil
	if err = p.Widen(ctx); err != nil || len(rt.updates) == 0 || !strings.HasPrefix(rt.updates[0], "shared1=0-7") {
		t.Fatal("widen", rt.updates, err)
	}
	// Without dedicated containers a shared container on all CPUs is right.
	rt.updates = nil
	rt.containers[0].Cpuset = ""
	rt.tasks = nil
	if err = p.Widen(ctx); err != nil || len(rt.updates) != 0 {
		t.Fatal("needless update", rt.updates)
	}
	// Unknown topology: dedicated refused, shared on all CPUs.
	p.Topology = func() []resources.Core { return nil }
	unlock = p.Lock()
	_, err = p.DedicatedLocked(ctx, "srv_new", []uint32{0, 1})
	shared, _, err2 := p.SharedLocked(ctx, "x")
	unlock()
	if runtime.Code(err) != "cpu_cores_unavailable" || err2 != nil || shared != "" {
		t.Fatal(err, err2, shared)
	}
}

// AC-59: the lock serializes a dedicated placement paused after computing
// its pool with a concurrent shared placement; the shared one then sees the
// narrowed pool.
// AC: SPEC-0004 AC-59
func TestPlacementLockSerializes(t *testing.T) {
	ctx := context.Background()
	rt := &placementRuntime{}
	p := newPlacement(rt)
	paused, resume := make(chan struct{}), make(chan struct{})
	p.Hook = func(step string) error {
		if step == "pool" {
			close(paused)
			<-resume
		}
		return nil
	}
	done := make(chan string, 1)
	go func() {
		unlock := p.Lock()
		defer unlock()
		set, _ := p.DedicatedLocked(ctx, "srv_ded", []uint32{0, 1})
		rt.mu.Lock()
		rt.containers = append(rt.containers, runtime.Container{ID: "ded", ServerID: "srv_ded", Running: true, Dedicated: true, Cpuset: set})
		rt.mu.Unlock()
	}()
	<-paused
	go func() {
		unlock := p.Lock()
		defer unlock()
		set, _, _ := p.SharedLocked(ctx, "srv_shared")
		done <- set
	}()
	select {
	case <-done:
		t.Fatal("shared placement ran while the dedicated one held the lock")
	case <-time.After(50 * time.Millisecond):
	}
	close(resume)
	if set := <-done; set != "2-7" {
		t.Fatal("shared container not created with the narrowed pool:", set)
	}
}

// § 12: window values, Δnr_periods = 0 and a counter reset.
func TestWindow(t *testing.T) {
	t0 := time.Unix(1000, 0)
	first := sample{at: t0, cpu: resources.CPUStat{UsageUsec: 1000000, NrPeriods: 100, NrThrottled: 10, ThrottledUsec: 500, NrBursts: 1}}
	last := sample{at: t0.Add(30 * time.Second), cpu: resources.CPUStat{UsageUsec: 31000000, NrPeriods: 400, NrThrottled: 70, ThrottledUsec: 2500, NrBursts: 4}, memory: 1 << 30, limit: 2 << 30, oomKills: 1}
	r := Window(first, last)
	if r.GetCpuUsagePermille() != 1000 || r.GetCpuThrottledPermille() != 200 || r.GetCpuThrottledUs() != 2000 || r.GetCpuBursts() != 3 || r.GetWindowSeconds() != 30 || r.GetMemoryCurrentBytes() != 1<<30 || r.GetOomKills() != 1 {
		t.Fatal(r)
	}
	last.cpu.NrPeriods = first.cpu.NrPeriods
	if Window(first, last).GetCpuThrottledPermille() != 0 {
		t.Fatal("no periods passed")
	}
	reset := sample{at: t0.Add(30 * time.Second), cpu: resources.CPUStat{UsageUsec: 600000}}
	if Window(first, reset).GetCpuUsagePermille() != 20 {
		t.Fatal("counter reset", Window(first, reset))
	}
}

// D13, D40, D67: cgroup values per CPU mode.
func TestCPUValues(t *testing.T) {
	s := &daemonv1.ServerSpec{Limits: &daemonv1.ServerLimits{CpuPercent: 400}}
	if v := cpuValues(s, false, true); v.Weight != 400 || v.BurstUs != 400000 {
		t.Fatal(v)
	}
	if v := cpuValues(s, false, false); v.BurstUs != 0 {
		t.Fatal("burst with --cpu-burst=false", v)
	}
	if v := cpuValues(s, true, true); v.BurstUs != 0 || nanoCPUs(s, true) != 0 {
		t.Fatal("dedicated", v)
	}
	s.Limits.UnlimitedCpu = true
	if v := cpuValues(s, false, true); v.Weight != 400 || v.BurstUs != 0 || nanoCPUs(s, false) != 0 {
		t.Fatal("unlimited", v)
	}
	s.Limits = &daemonv1.ServerLimits{CpuPercent: 6400}
	if v := cpuValues(s, false, true); v.Weight != 6400 || nanoCPUs(s, false) != 64000000000 {
		t.Fatal(v)
	}
}

// The window is never 0 seconds: one sample, a sub-second window and a
// fractional window round up (the panel refuses window_seconds = 0).
func TestWindowAtLeastOneSecond(t *testing.T) {
	t0 := time.Unix(1000, 0)
	s := sample{at: t0}
	for name, c := range map[string]struct {
		last sample
		want uint32
	}{
		"single sample": {s, 1},
		"sub-second":    {sample{at: t0.Add(400 * time.Millisecond)}, 1},
		"fractional":    {sample{at: t0.Add(10500 * time.Millisecond)}, 11},
		"exact":         {sample{at: t0.Add(30 * time.Second)}, 30},
	} {
		if got := Window(s, c.last).GetWindowSeconds(); got != c.want {
			t.Errorf("%s: window_seconds %d, want %d", name, got, c.want)
		}
	}
}
