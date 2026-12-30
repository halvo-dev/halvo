package server

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/datadir"
	"github.com/halvo/halvo/internal/daemon/resources"
	"github.com/halvo/halvo/internal/daemon/runtime"
	"github.com/halvo/halvo/internal/daemon/store"
	"github.com/halvo/halvo/internal/shared/ids"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// fakeCgroups is one container's cgroupfs that enforces burst ≤ quota.
type fakeCgroups struct {
	mu    sync.Mutex
	files map[string]string
	log   []string
}

func newFakeCgroups() *fakeCgroups {
	return &fakeCgroups{files: map[string]string{"cpu.weight": "100", "cpu.max": "100000 100000", "cpu.max.burst": "0", "cpu.stat": "usage_usec 0\n", "memory.events": "oom_kill 0\n"}}
}
func (f *fakeCgroups) Path(pid int, id string) (string, error) {
	if pid <= 0 {
		return "", resources.ErrCgroupPath
	}
	return "/sys/fs/cgroup/" + strings.ReplaceAll(id, "/", "-"), nil
}
func (f *fakeCgroups) Read(_, file string) ([]byte, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	v, ok := f.files[file]
	if !ok {
		return nil, resources.ErrFileMissing
	}
	return []byte(v + "\n"), nil
}
func (f *fakeCgroups) Write(_, file, value string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if file == "cpu.max.burst" {
		quota := strings.Fields(f.files["cpu.max"])[0]
		b, _ := strconv.ParseInt(value, 10, 64)
		if q, err := strconv.ParseInt(quota, 10, 64); err == nil && b > q {
			return errors.New("EINVAL: burst above quota")
		}
	}
	f.files[file] = value
	f.log = append(f.log, file+"="+value)
	return nil
}
func (f *fakeCgroups) get(file string) string { f.mu.Lock(); defer f.mu.Unlock(); return f.files[file] }

// updRuntime adds the live Updater to the fake runtime; Docker's update of
// NanoCPUs writes cpu.max like the real one.
type updRuntime struct {
	*fakeRuntime
	cg       *fakeCgroups
	mu       sync.Mutex
	res      runtime.Resources
	failNext bool
	// failAlways fails every Update (an undo that cannot be applied).
	failAlways bool
	updates    []runtime.Resources
}

func (u *updRuntime) Update(_ context.Context, _ string, r runtime.Resources, _ bool) error {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.failNext || u.failAlways {
		u.failNext = false
		return errors.New("docker update failed")
	}
	u.updates = append(u.updates, r)
	if r.NanoCPUs != 0 {
		u.res.NanoCPUs = r.NanoCPUs
		_ = u.cg.Write("", "cpu.max", strconv.FormatInt(r.NanoCPUs/10000, 10)+" 100000")
	}
	if r.MemoryBytes != 0 {
		u.res.MemoryBytes, u.res.MemorySwap = r.MemoryBytes, r.MemorySwap
	}
	return nil
}
func (u *updRuntime) Resources(context.Context, string) (runtime.Resources, error) {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.res, nil
}

// fakeDisk is the datadir side of an update.
type fakeDisk struct {
	mu      sync.Mutex
	limit   int64
	used    int64
	policy  int64
	blocked bool
	retried int64
}

func (d *fakeDisk) SetLimit(_ context.Context, _ string, limit int64) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if limit != resources.UnlimitedDisk && d.used > limit {
		return runtime.Failure("disk_usage_above_limit")
	}
	if limit > 4<<30 {
		return runtime.Failure("disk_allocation_exceeded")
	}
	d.limit, d.policy = limit, limit
	return nil
}
func (d *fakeDisk) Applied(string) int64 { d.mu.Lock(); defer d.mu.Unlock(); return d.limit }
func (d *fakeDisk) Identity(string, int64) (int64, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.policy, false
}
func (d *fakeDisk) SetPolicy(_ string, q int64, _ bool) { d.mu.Lock(); d.policy = q; d.mu.Unlock() }
func (d *fakeDisk) Blocked(string) string {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.blocked {
		return "storage_migration_required"
	}
	return ""
}
func (d *fakeDisk) RetryMigration(_ string, limit int64) {
	d.mu.Lock()
	d.retried = limit
	d.mu.Unlock()
}

type updateHarness struct {
	*harness
	upd  *updRuntime
	cg   *fakeCgroups
	disk *fakeDisk
}

func newUpdateHarness(t *testing.T) *updateHarness {
	t.Helper()
	h := newHarness(t, true)
	h.m.Close()
	cg := newFakeCgroups()
	upd := &updRuntime{fakeRuntime: h.rt, cg: cg, res: runtime.Resources{NanoCPUs: 1000000000, MemoryBytes: 128 << 20, MemorySwap: 128 << 20}}
	disk := &fakeDisk{limit: 256 << 20, policy: 256 << 20}
	h.o.Runtime = upd
	h.o.Resources = ResourceOptions{Cgroups: cg, Burst: func() bool { return true }, Update: disk}
	m, err := New(context.Background(), h.o)
	if err != nil {
		t.Fatal(err)
	}
	h.m = m
	return &updateHarness{harness: h, upd: upd, cg: cg, disk: disk}
}

func (u *updateHarness) restart(t *testing.T) {
	t.Helper()
	u.m.Close()
	u.o.Hook = nil
	m, err := New(context.Background(), u.o)
	if err != nil {
		t.Fatal(err)
	}
	u.m = m
	synctest.Wait()
}

func updateCommand(server string, limits *daemonv1.ServerLimits, cpu *daemonv1.CpuPlacement) *daemonv1.Command {
	if cpu == nil {
		cpu = &daemonv1.CpuPlacement{Mode: daemonv1.CpuMode_CPU_MODE_SHARED}
	}
	return &daemonv1.Command{CommandId: ids.New(ids.Command), ExpiresAt: timestamppb.New(time.Now().Add(time.Minute)),
		Action: &daemonv1.Command_UpdateResources{UpdateResources: &daemonv1.UpdateResources{ServerId: server, BaseGeneration: 1, NewGeneration: 2, Limits: limits, Cpu: cpu}}}
}

func (u *updateHarness) limits(mutate func(*daemonv1.ServerLimits)) *daemonv1.ServerLimits {
	l := proto.Clone(u.spec.GetLimits()).(*daemonv1.ServerLimits)
	mutate(l)
	return l
}

func (u *updateHarness) update(t *testing.T, c *daemonv1.Command) *daemonv1.CommandResult {
	t.Helper()
	if _, err := u.m.Submit(context.Background(), c); err != nil {
		t.Fatal(err)
	}
	synctest.Wait()
	r := u.result(t, c)
	if r.Phase != "done" {
		t.Fatalf("update not done: %+v", r)
	}
	return r.Result()
}

func (u *updateHarness) running(t *testing.T) {
	t.Helper()
	u.send(t, "create")
	u.send(t, "start")
	if u.state(t) != daemonv1.ServerState_SERVER_STATE_RUNNING {
		t.Fatal("not running")
	}
	if u.cg.get("cpu.weight") != "100" || u.cg.get("cpu.max.burst") != "100000" {
		t.Fatal("start apply", u.cg.files)
	}
}

func TestResourceUpdatesKeepSupportedNodeKnobs(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		u := newUpdateHarness(t)
		defer u.close()
		u.running(t)
		serverID := u.spec.GetServerId()
		withDNS := updateCommand(serverID, u.limits(func(l *daemonv1.ServerLimits) {
			l.Pids, l.CpuPercent, l.SwapMib = 0, 200, -1
		}), nil)
		withDNS.GetUpdateResources().NodeSettings = &daemonv1.NodeSettings{
			ReservedSharedCores: 1, MemoryReserveMib: 512, PullDisabled: true, DnsServers: []string{"192.0.2.53"}, ChownOnStart: true,
		}
		if r := u.update(t, withDNS); r.GetOutcome() != daemonv1.CommandOutcome_COMMAND_OUTCOME_SUCCEEDED || u.cg.get("cpu.weight") != "200" {
			t.Fatalf("resource update with swap and DNS = %v", r)
		}
		if stored, err := u.o.Store.NodeSettings(t.Context()); err != nil || !stored.GetPullDisabled() || !stored.GetChownOnStart() || !slices.Equal(stored.GetDnsServers(), []string{"192.0.2.53"}) {
			t.Fatalf("stored = %v, err = %v", stored, err)
		}
	})
}

func TestLiveRAMGrowthPreservesEffectiveSwap(t *testing.T) {
	for _, tc := range []struct {
		name      string
		old, want int64
	}{
		{"no accounting", 0, 0},
		{"unlimited", -1, -1},
		{"disabled", 128 << 20, 256 << 20},
		{"bounded", 192 << 20, 320 << 20},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				u := newUpdateHarness(t)
				defer u.close()
				u.running(t)
				u.upd.res.MemorySwap = tc.old
				c := updateCommand(u.spec.GetServerId(), u.limits(func(l *daemonv1.ServerLimits) {
					l.MemoryBytes, l.SwapMib = 256<<20, 12
				}), nil)
				if got := u.update(t, c); got.GetOutcome() != daemonv1.CommandOutcome_COMMAND_OUTCOME_SUCCEEDED || u.upd.res.MemorySwap != tc.want {
					t.Fatalf("update = %v, swap limit = %d, want %d", got, u.upd.res.MemorySwap, tc.want)
				}
			})
		})
	}
}

func TestLiveRAMGrowthRollsBackSwap(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		u := newUpdateHarness(t)
		defer u.close()
		u.running(t)
		u.upd.res.MemorySwap = -1
		u.m.options.Hook = func(phase string, c *store.Command) error {
			if phase == "update:docker:effect" {
				c.ExecutionDeadline = time.Now()
			}
			return nil
		}
		cmd := updateCommand(u.spec.GetServerId(), u.limits(func(l *daemonv1.ServerLimits) {
			l.MemoryBytes = 256 << 20
		}), nil)
		if got := u.update(t, cmd); got.GetErrorCode() != "resource_update_timeout" ||
			u.upd.res.MemoryBytes != 128<<20 || u.upd.res.MemorySwap != -1 {
			t.Fatalf("rollback = %v, resources = %+v", got, u.upd.res)
		}
		if updates := u.upd.updates; len(updates) != 2 || updates[0].MemoryBytes != 256<<20 || updates[1].MemorySwap != -1 {
			t.Fatalf("Docker updates = %+v", updates)
		}
	})
}

// AC-49, § 17: per effects-table row on a running server, with the live
// values in the cgroup and the applied_live/on_restart lists.
// AC: SPEC-0004 AC-49
func TestUpdateRunningRows(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		u := newUpdateHarness(t)
		defer u.close()
		u.running(t)
		// CPU ceiling up: Docker first, then the burst (D63 raise), live.
		r := u.update(t, updateCommand(u.spec.GetServerId(), u.limits(func(l *daemonv1.ServerLimits) { l.CpuPercent = 200 }), nil))
		if r.GetOutcome() != daemonv1.CommandOutcome_COMMAND_OUTCOME_SUCCEEDED || !slices.Contains(r.GetResourceUpdate().GetAppliedLive(), daemonv1.ResourceField_RESOURCE_FIELD_CPU) {
			t.Fatal(r)
		}
		if u.cg.get("cpu.weight") != "200" || u.cg.get("cpu.max.burst") != "200000" || u.cg.get("cpu.max") != "200000 100000" {
			t.Fatal("live cpu", u.cg.files)
		}
		plan, _ := u.s.RunningPlan(context.Background(), u.spec.GetServerId())
		if plan.Weight != 200 || plan.CPUGeneration != 2 || r.GetResourceUpdate().GetApplied().GetCpuGeneration() != 2 {
			t.Fatal("running plan", plan)
		}
		// CPU ceiling down: burst cleared first, then Docker, then the new
		// burst — the fake kernel refuses any other order.
		r = u.update(t, updateCommand(u.spec.GetServerId(), u.limits(func(l *daemonv1.ServerLimits) { l.CpuPercent = 50 }), nil))
		if r.GetOutcome() != daemonv1.CommandOutcome_COMMAND_OUTCOME_SUCCEEDED || u.cg.get("cpu.max.burst") != "50000" || u.cg.get("cpu.weight") != "50" {
			t.Fatal("lower", r, u.cg.files)
		}
		// Memory increase live, decrease on restart; disk live.
		r = u.update(t, updateCommand(u.spec.GetServerId(), u.limits(func(l *daemonv1.ServerLimits) { l.CpuPercent = 50; l.MemoryBytes = 256 << 20; l.DiskBytes = 512 << 20 }), nil))
		live := r.GetResourceUpdate().GetAppliedLive()
		if !slices.Contains(live, daemonv1.ResourceField_RESOURCE_FIELD_MEMORY) || !slices.Contains(live, daemonv1.ResourceField_RESOURCE_FIELD_DISK) || u.upd.res.MemoryBytes != 256<<20 || u.disk.limit != 512<<20 {
			t.Fatal("memory up / disk", r, u.upd.res)
		}
		r = u.update(t, updateCommand(u.spec.GetServerId(), u.limits(func(l *daemonv1.ServerLimits) { l.CpuPercent = 50; l.MemoryBytes = 128 << 20; l.DiskBytes = 512 << 20 }), nil))
		if !slices.Contains(r.GetResourceUpdate().GetOnRestart(), daemonv1.ResourceField_RESOURCE_FIELD_MEMORY) || u.upd.res.MemoryBytes != 256<<20 {
			t.Fatal("memory decrease applied live", r)
		}
		// Unlimited CPU: no ceiling, no burst, weight kept (D40).
		r = u.update(t, updateCommand(u.spec.GetServerId(), u.limits(func(l *daemonv1.ServerLimits) { l.CpuPercent = 100; l.UnlimitedCpu = true; l.DiskBytes = 512 << 20 }), nil))
		if r.GetOutcome() != daemonv1.CommandOutcome_COMMAND_OUTCOME_SUCCEEDED || !strings.HasPrefix(u.cg.get("cpu.max"), "max") || u.cg.get("cpu.max.burst") != "0" || u.cg.get("cpu.weight") != "100" {
			t.Fatal("unlimited cpu", r, u.cg.files)
		}
		// cpuset and mode changes wait for the next start.
		r = u.update(t, updateCommand(u.spec.GetServerId(), u.limits(func(l *daemonv1.ServerLimits) { l.CpuPercent = 200; l.DiskBytes = 512 << 20 }), &daemonv1.CpuPlacement{Mode: daemonv1.CpuMode_CPU_MODE_DEDICATED, DedicatedCpus: []uint32{2, 3}}))
		if !slices.Contains(r.GetResourceUpdate().GetOnRestart(), daemonv1.ResourceField_RESOURCE_FIELD_CPUSET) || slices.Contains(r.GetResourceUpdate().GetAppliedLive(), daemonv1.ResourceField_RESOURCE_FIELD_CPU) {
			t.Fatal("mode change applied live", r)
		}
	})
}

// AC-49: a shrink below usage fails disk_usage_above_limit and changes
// nothing; a growth over the allocation fails disk_allocation_exceeded; a
// Docker failure after a quota grow rolls the quota back.
// AC: SPEC-0004 AC-49
func TestUpdateFailuresRollBack(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		u := newUpdateHarness(t)
		defer u.close()
		u.running(t)
		u.disk.limit, u.disk.policy, u.disk.used = 1<<30, 1<<30, 600<<20
		r := u.update(t, updateCommand(u.spec.GetServerId(), u.limits(func(l *daemonv1.ServerLimits) { l.DiskBytes = 512 << 20 }), nil))
		if r.GetErrorCode() != "disk_usage_above_limit" || u.disk.limit != 1<<30 || u.cg.get("cpu.weight") != "100" {
			t.Fatal(r, u.disk.limit)
		}
		r = u.update(t, updateCommand(u.spec.GetServerId(), u.limits(func(l *daemonv1.ServerLimits) { l.DiskBytes = 8 << 30 }), nil))
		if r.GetErrorCode() != "disk_allocation_exceeded" || u.disk.limit != 1<<30 {
			t.Fatal(r)
		}
		u.upd.failNext = true
		r = u.update(t, updateCommand(u.spec.GetServerId(), u.limits(func(l *daemonv1.ServerLimits) { l.DiskBytes = 2 << 30; l.CpuPercent = 300 }), nil))
		if r.GetErrorCode() != "runtime_failed" || u.disk.limit != 1<<30 || u.disk.policy != 1<<30 || u.cg.get("cpu.weight") != "100" || u.cg.get("cpu.max.burst") != "100000" {
			t.Fatal("rollback", r, u.disk.limit, u.cg.files)
		}
		if r.GetResourceUpdate().GetApplied() == nil {
			t.Fatal("no applied resources on failure")
		}
		// An update for a server this node does not know fails not_found (S-04).
		msg, err := u.m.Submit(context.Background(), updateCommand(ids.New(ids.Server), u.spec.GetLimits(), nil))
		if err == nil && msg.GetCommandResult().GetErrorCode() != "not_found" {
			t.Fatal("unknown server", msg)
		}
		if err != nil && runtime.Code(err) != "not_found" {
			t.Fatal(err)
		}
	})
}

// AC-49, D72: a crash after each step's intent resumes forward within the
// deadline to the same end state; past the deadline it rolls back with
// resource_update_timeout; the snapshot never changes.
// AC: SPEC-0004 AC-49
func TestUpdateCrashResume(t *testing.T) {
	for _, step := range updateSteps {
		t.Run(step, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				u := newUpdateHarness(t)
				defer u.close()
				u.running(t)
				u.m.options.Hook = func(p string, _ *store.Command) error {
					if p == "update:"+step+":intent" {
						return ErrCrash
					}
					return nil
				}
				c := updateCommand(u.spec.GetServerId(), u.limits(func(l *daemonv1.ServerLimits) { l.CpuPercent = 200; l.DiskBytes = 512 << 20 }), nil)
				if _, err := u.m.Submit(context.Background(), c); err != nil {
					t.Fatal(err)
				}
				if err := <-u.m.Errors; !errors.Is(err, ErrCrash) {
					t.Fatal(err)
				}
				before := u.result(t, c)
				if before.ResourceUpdate == nil || before.ResourceUpdate.Snapshot == nil || before.ResourceUpdate.Snapshot.Weight != 100 {
					t.Fatal("snapshot not journaled before the first mutation", before.ResourceUpdate)
				}
				u.restart(t)
				after := u.result(t, c)
				if after.Phase != "done" || after.Outcome != daemonv1.CommandOutcome_COMMAND_OUTCOME_SUCCEEDED || u.cg.get("cpu.weight") != "200" || u.disk.limit != 512<<20 || *after.ResourceUpdate.Snapshot != *before.ResourceUpdate.Snapshot {
					t.Fatalf("resume: %+v %v", after, u.cg.files)
				}
			})
		})
	}
	t.Run("deadline", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			u := newUpdateHarness(t)
			defer u.close()
			u.running(t)
			u.m.options.Hook = func(p string, _ *store.Command) error {
				if p == "update:docker:intent" {
					return ErrCrash
				}
				return nil
			}
			c := updateCommand(u.spec.GetServerId(), u.limits(func(l *daemonv1.ServerLimits) { l.CpuPercent = 200; l.DiskBytes = 512 << 20 }), nil)
			if _, err := u.m.Submit(context.Background(), c); err != nil {
				t.Fatal(err)
			}
			if err := <-u.m.Errors; !errors.Is(err, ErrCrash) {
				t.Fatal(err)
			}
			synctest.Sleep(UpdateExecution + time.Second)
			u.restart(t)
			after := u.result(t, c)
			if after.ErrorCode != "resource_update_timeout" || after.ResourceUpdate.Direction != "rollback" || u.disk.limit != 256<<20 || u.cg.get("cpu.weight") != "100" || u.cg.get("cpu.max.burst") != "100000" {
				t.Fatalf("rollback after the deadline: %+v %v", after, u.cg.files)
			}
		})
	})
	t.Run("rollback crash never returns to forward", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			u := newUpdateHarness(t)
			defer u.close()
			u.running(t)
			u.upd.failNext = true
			u.m.options.Hook = func(p string, _ *store.Command) error {
				if p == "update:undo:quota" {
					return ErrCrash
				}
				return nil
			}
			c := updateCommand(u.spec.GetServerId(), u.limits(func(l *daemonv1.ServerLimits) { l.CpuPercent = 200; l.DiskBytes = 512 << 20 }), nil)
			if _, err := u.m.Submit(context.Background(), c); err != nil {
				t.Fatal(err)
			}
			if err := <-u.m.Errors; !errors.Is(err, ErrCrash) {
				t.Fatal(err)
			}
			mid := u.result(t, c)
			if mid.ResourceUpdate.Direction != "rollback" || mid.ResourceUpdate.Cursor != "docker" {
				t.Fatalf("direction/cursor not journaled before the first undo: %+v", mid.ResourceUpdate)
			}
			u.restart(t)
			after := u.result(t, c)
			if after.ErrorCode != "runtime_failed" || u.disk.limit != 256<<20 || after.ResourceUpdate.Steps["quota"].UndoDone != true {
				t.Fatalf("%+v", after)
			}
		})
	})
}

// § 17: a stopped server applies only the disk live; a migrating server
// only stores the values and schedules the retry (D66).
func TestUpdateStoppedAndMigrating(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		u := newUpdateHarness(t)
		defer u.close()
		u.send(t, "create")
		r := u.update(t, updateCommand(u.spec.GetServerId(), u.limits(func(l *daemonv1.ServerLimits) { l.CpuPercent = 200; l.DiskBytes = 512 << 20 }), nil))
		if !slices.Equal(r.GetResourceUpdate().GetAppliedLive(), []daemonv1.ResourceField{daemonv1.ResourceField_RESOURCE_FIELD_DISK}) || !slices.Contains(r.GetResourceUpdate().GetOnRestart(), daemonv1.ResourceField_RESOURCE_FIELD_CPU) || u.disk.limit != 512<<20 || len(u.upd.updates) != 0 {
			t.Fatal("stopped", r)
		}
		u.disk.blocked = true
		r = u.update(t, updateCommand(u.spec.GetServerId(), u.limits(func(l *daemonv1.ServerLimits) { l.DiskBytes = 1 << 30 }), nil))
		if r.GetOutcome() != daemonv1.CommandOutcome_COMMAND_OUTCOME_SUCCEEDED || u.disk.retried != 1<<30 || u.disk.limit != 512<<20 {
			t.Fatal("migrating", r, u.disk.retried)
		}
		// A manipulated panel: unlimited CPU with dedicated cores (D40).
		bad := updateCommand(u.spec.GetServerId(), u.limits(func(l *daemonv1.ServerLimits) { l.UnlimitedCpu = true; l.CpuPercent = 200 }), &daemonv1.CpuPlacement{Mode: daemonv1.CpuMode_CPU_MODE_DEDICATED, DedicatedCpus: []uint32{0, 1}})
		if r = u.update(t, bad); r.GetErrorCode() != "validation_failed" {
			t.Fatal(r)
		}
	})
}

// M5 gate (resources-update, runtime_failed): a monitor tick between the
// cgroup and verify steps rewrote the new weight and burst to the running
// plan, which changes only when the update ends, so verify failed. The
// tick now leaves a server with an applying update alone, and one after
// the update reconciles to the new plan, not to the plans it listed first.
func TestUpdateSurvivesMonitorTick(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		u := newUpdateHarness(t)
		defer u.close()
		u.running(t)
		mo := u.m.NewMonitor()
		ticks := 0
		u.m.options.Hook = func(p string, _ *store.Command) error {
			if p == "update:cgroup:done" {
				mo.Tick(context.Background())
				ticks++
			}
			return nil
		}
		r := u.update(t, updateCommand(u.spec.GetServerId(), u.limits(func(l *daemonv1.ServerLimits) { l.CpuPercent = 200 }), nil))
		if ticks != 1 {
			t.Fatal("the hook did not tick", ticks)
		}
		if r.GetOutcome() != daemonv1.CommandOutcome_COMMAND_OUTCOME_SUCCEEDED || u.cg.get("cpu.weight") != "200" || u.cg.get("cpu.max.burst") != "200000" {
			t.Fatal("update undone by the monitor", r, u.cg.files)
		}
		u.m.options.Hook = nil
		mo.Tick(context.Background())
		if u.cg.get("cpu.weight") != "200" || u.cg.get("cpu.max.burst") != "200000" {
			t.Fatal("a tick after the update reverted it", u.cg.files)
		}
	})
}

// startDisk is the storage step of a start, which sets the disk limit as
// datadir.Manager.Prepare does.
type startDisk struct{ *fakeDisk }

func (d startDisk) Prepare(ctx context.Context, id string, limit int64) error {
	return d.SetLimit(ctx, id, limit)
}
func (startDisk) Blocked(string) datadir.Failure { return "" }

// An update changes the running container, not the spec that the daemon keeps.
// If the panel does not take the new values over (SPEC-0004 D87), the server
// runs on with them, and the next start uses the values of the panel again.
//
// Task: TASK-0748 AC-01, AC-02
func TestStartAfterAnUpdateThatThePanelDidNotTake(t *testing.T) {
	const mib = 1 << 20
	shared := &daemonv1.CpuPlacement{Mode: daemonv1.CpuMode_CPU_MODE_SHARED}
	dedicated := func(cpus ...uint32) *daemonv1.CpuPlacement {
		return &daemonv1.CpuPlacement{Mode: daemonv1.CpuMode_CPU_MODE_DEDICATED, DedicatedCpus: cpus}
	}
	for cpu, c := range map[string]struct {
		present, update *daemonv1.CpuPlacement
		cpuset          string // of the container before the update and after the start
	}{
		"shared":              {shared, shared, ""},
		"dedicated":           {dedicated(0, 1), dedicated(0, 1, 2, 3), "0-1"},
		"shared to dedicated": {shared, dedicated(0, 1, 2, 3), ""},
		"dedicated to shared": {dedicated(0, 1), shared, "0-1"},
	} {
		for how, again := range map[string]func(t *testing.T, u *updateHarness){
			"stop and start": func(t *testing.T, u *updateHarness) { u.do(t, "stop", 1); u.do(t, "start", 1) },
			"restart":        func(t *testing.T, u *updateHarness) { u.do(t, "restart", 1) },
			"daemon restarts while the server runs": func(t *testing.T, u *updateHarness) {
				u.restart(t)
				u.do(t, "stop", 1)
				u.do(t, "start", 1)
			},
			"daemon restarts while the server is stopped": func(t *testing.T, u *updateHarness) {
				u.do(t, "stop", 1)
				u.restart(t)
				u.do(t, "start", 1)
			},
		} {
			t.Run(cpu+"/"+how, func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					u := newUpdateHarness(t)
					defer u.close()
					rt := &planRuntime{u.upd}
					u.o.Runtime, u.o.Egg.Storage = rt, startDisk{u.disk}
					u.o.Resources.Placement = &Placement{Runtime: rt, Updater: rt, Topology: smtTopology}
					u.restart(t)
					u.spec.Cpu, u.spec.Limits.CpuPercent = c.present, 200
					u.send(t, "create")
					u.send(t, "start")

					type values struct {
						memory, disk int64
						cpu          uint32
						cpuset       string
						container    int
					}
					has := func(what string, want values) {
						t.Helper()
						p, err := u.s.RunningPlan(t.Context(), u.spec.GetServerId())
						if err != nil || p == nil {
							t.Fatalf("%s: plan %v, error %v", what, p, err)
						}
						if got := (values{p.MemoryBytes / mib, u.disk.Applied("") / mib, p.CPUPercent, p.Cpuset, u.rt.creates}); got != want {
							t.Errorf("%s: the server runs with %+v, want %+v", what, got, want)
						}
						if got := u.state(t); got != daemonv1.ServerState_SERVER_STATE_RUNNING {
							t.Errorf("%s: %s", what, got)
						}
					}
					container := u.rt.creates
					present := values{128, 256, 200, c.cpuset, container}
					has("before", present)
					r := u.update(t, updateCommand(u.spec.GetServerId(), u.limits(func(l *daemonv1.ServerLimits) {
						l.MemoryBytes, l.CpuPercent, l.DiskBytes = 256*mib, 400, 512*mib
					}), c.update))
					if r.GetOutcome() != daemonv1.CommandOutcome_COMMAND_OUTCOME_SUCCEEDED {
						t.Fatal("update", r)
					}
					// Only a server that is and stays shared gets the CPU limit at once.
					late := values{256, 512, 200, c.cpuset, container}
					if cpu == "shared" {
						late.cpu = 400
					}
					has("after the update", late)
					again(t, u)
					present.container++
					has("after the start", present)
				})
			})
		}
	}
}
