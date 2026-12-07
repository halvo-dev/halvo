package server

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/resources"
	"github.com/halvo/halvo/internal/daemon/store"
)

// Audit follow-up of TASK-0032, F01 (audit overlay): a failed rollback
// reports the quota in force, not the old plan.
func TestRollbackReportsActualQuota(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		u := newUpdateHarness(t)
		defer u.close()
		u.running(t)
		u.upd.failNext = true
		u.m.options.Hook = func(p string, _ *store.Command) error {
			if p == "update:docker:intent" {
				u.disk.used = 300 << 20
			}
			return nil
		}
		r := u.update(t, updateCommand(u.spec.GetServerId(), u.limits(func(l *daemonv1.ServerLimits) { l.DiskBytes = 512 << 20; l.CpuPercent = 200 }), nil))
		actual := u.disk.Applied(u.spec.GetServerId())
		reported := int64(r.GetResourceUpdate().GetApplied().GetDiskBytes()) //nolint:gosec // test values are small
		if actual != reported {
			t.Fatalf("failed rollback reports %d MiB, actual quota %d MiB; outcome=%v", reported>>20, actual>>20, r.GetErrorCode())
		}
	})
}

// F02 (audit overlay): a dedicated server's RAM grow is applied to the
// running container and reported as applied.
func TestDedicatedMemoryGrowIsApplied(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		u := newUpdateHarness(t)
		defer u.close()
		u.running(t)
		a := u.m.actors[u.spec.GetServerId()]
		err := a.call(context.Background(), func() error {
			a.spec.Cpu = &daemonv1.CpuPlacement{Mode: daemonv1.CpuMode_CPU_MODE_DEDICATED, DedicatedCpus: []uint32{0, 1}}
			a.spec.Limits.CpuPercent = 200
			a.running.Dedicated = true
			a.running.CPUPercent = 200
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		r := u.update(t, updateCommand(u.spec.GetServerId(), u.limits(func(l *daemonv1.ServerLimits) { l.MemoryBytes = 256 << 20; l.CpuPercent = 200 }), a.spec.Cpu))
		if r.GetErrorCode() != "" {
			t.Fatal(r)
		}
		actual := u.upd.res.MemoryBytes
		reported := int64(r.GetResourceUpdate().GetApplied().GetMemoryBytes()) //nolint:gosec // test values are small
		if actual != reported {
			t.Fatalf("dedicated grow reports %d MiB, actual limit %d MiB; live=%v", reported>>20, actual>>20, r.GetResourceUpdate().GetAppliedLive())
		}
	})
}

// F01 for memory and CPU: a RAM grow the runtime clamps fails verification,
// the undo cannot be applied, and the failed outcome reports the memory and
// CPU ceiling read back from the container (journaled in the running plan),
// not the old plan's.
func TestFailedUndoReportsReadBackMemory(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		u := newUpdateHarness(t)
		defer u.close()
		u.running(t)
		u.m.options.Hook = func(p string, _ *store.Command) error {
			if p == "update:verify:intent" {
				u.upd.mu.Lock()
				u.upd.res.MemoryBytes = 200 << 20 // the runtime clamped the grow
				u.upd.failAlways = true           // and the undo fails
				u.upd.mu.Unlock()
			}
			return nil
		}
		r := u.update(t, updateCommand(u.spec.GetServerId(), u.limits(func(l *daemonv1.ServerLimits) { l.MemoryBytes = 256 << 20; l.CpuPercent = 200 }), nil))
		if r.GetErrorCode() == "" {
			t.Fatal("the clamped grow succeeded")
		}
		got := r.GetResourceUpdate().GetApplied()
		u.upd.mu.Lock()
		actual := u.upd.res
		u.upd.mu.Unlock()
		if int64(got.GetMemoryBytes()) != actual.MemoryBytes || int64(got.GetCpuPercent())*10000000 != actual.NanoCPUs { //nolint:gosec // test values are small
			t.Fatalf("reported memory %d MiB cpu %d%%, actual %d MiB nano %d", got.GetMemoryBytes()>>20, got.GetCpuPercent(), actual.MemoryBytes>>20, actual.NanoCPUs)
		}
		plan, err := u.s.RunningPlan(context.Background(), u.spec.GetServerId())
		if err != nil || plan == nil || plan.MemoryBytes != actual.MemoryBytes {
			t.Fatal("running plan not reconciled", plan, err)
		}
	})
}

// F04: a live disk grow is journaled with the server record, so a restart
// without an intervening GetServer restores the limit in force (the stale
// spec still names the old one), also for unlimited → finite.
func TestAppliedDiskSurvivesRestart(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		u := newUpdateHarness(t)
		defer u.close()
		u.running(t)
		r := u.update(t, updateCommand(u.spec.GetServerId(), u.limits(func(l *daemonv1.ServerLimits) { l.DiskBytes = 512 << 20 }), nil))
		if r.GetErrorCode() != "" {
			t.Fatal(r)
		}
		servers, err := u.s.Servers(context.Background())
		if err != nil || len(servers) != 1 {
			t.Fatal(servers, err)
		}
		spec, _ := servers[0].ServerSpec()
		if servers[0].AppliedDisk != 512<<20 || servers[0].RestoredDiskLimit(resources.DiskLimit(spec)) != 512<<20 {
			t.Fatal("applied disk not journaled", servers[0].AppliedDisk, spec.GetLimits().GetDiskBytes())
		}
		u.restart(t)
		info, err := u.m.FileServer(context.Background(), u.spec.GetServerId())
		if err != nil || info.DiskBytes != 512<<20 {
			t.Fatal("restart restored the stale limit", info.DiskBytes, err)
		}
		u.disk.mu.Lock()
		u.disk.limit, u.disk.policy = -1, -1
		u.disk.mu.Unlock()
		r = u.update(t, updateCommand(u.spec.GetServerId(), u.limits(func(l *daemonv1.ServerLimits) { l.DiskBytes = 300 << 20 }), nil))
		_ = r
		servers, _ = u.s.Servers(context.Background())
		if servers[0].AppliedDisk != u.disk.Applied("") {
			t.Fatal("unlimited → finite not journaled", servers[0].AppliedDisk, u.disk.Applied(""))
		}
	})
}

// Final review X2: finite → unlimited CPU sets cpu.max to max directly; when
// a later step fails and the undo cannot be applied, the outcome and the
// running plan report the unlimited ceiling the cgroup really has, not the
// stale finite NanoCPUs of Docker's host config.
func TestFailedUndoReportsCgroupCeiling(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		u := newUpdateHarness(t)
		defer u.close()
		u.running(t)
		u.m.options.Hook = func(p string, _ *store.Command) error {
			if p == "update:verify:intent" {
				u.upd.mu.Lock()
				u.upd.failAlways = true // the undo of the ceiling fails
				u.upd.mu.Unlock()
				_ = u.cg.Write("", "cpu.weight", "1") // the verification fails
			}
			return nil
		}
		r := u.update(t, updateCommand(u.spec.GetServerId(), u.limits(func(l *daemonv1.ServerLimits) { l.UnlimitedCpu = true }), nil))
		if r.GetErrorCode() == "" {
			t.Fatal("the update succeeded")
		}
		if u.cg.get("cpu.max") != "max 100000" {
			t.Fatal("fixture: the ceiling was restored", u.cg.get("cpu.max"))
		}
		got := r.GetResourceUpdate().GetApplied()
		if !got.GetUnlimitedCpu() {
			t.Fatalf("a finite CPU limit is reported that no longer applies: %v", got)
		}
		plan, err := u.s.RunningPlan(context.Background(), u.spec.GetServerId())
		if err != nil || plan == nil || !plan.UnlimitedCPU || plan.NanoCPUs != 0 {
			t.Fatal("running plan", plan, err)
		}
	})
}

// Final review X3: a crash exactly between the kernel quota effect and its
// journal commit, then a restart after the update's deadline: the expired
// rollback sees the larger limit in force (not the stale journal) and
// restores the old one; the outcome reports what is in force.
func TestQuotaCrashBetweenEffectAndCommit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		u := newUpdateHarness(t)
		defer u.close()
		u.running(t)
		u.m.options.Hook = func(p string, _ *store.Command) error {
			if p == "update:quota:effect" {
				return ErrCrash
			}
			return nil
		}
		c := updateCommand(u.spec.GetServerId(), u.limits(func(l *daemonv1.ServerLimits) { l.DiskBytes = 512 << 20 }), nil)
		if _, err := u.m.Submit(context.Background(), c); err != nil {
			t.Fatal(err)
		}
		if err := <-u.m.Errors; !errors.Is(err, ErrCrash) {
			t.Fatal(err)
		}
		u.m.Close()
		servers, _ := u.s.Servers(context.Background())
		if u.disk.Applied("") != 512<<20 || servers[0].AppliedDisk == 512<<20 {
			t.Fatal("fixture: not the crash window", u.disk.Applied(""), servers[0].AppliedDisk)
		}
		before := u.result(t, c)
		synctest.Sleep(time.Until(before.ExecutionDeadline) + time.Second)
		u.restart(t)
		r := u.result(t, c).Result()
		if r.GetErrorCode() == "" {
			t.Fatal("an expired update succeeded")
		}
		if u.disk.Applied("") != 256<<20 {
			t.Fatal("the expired rollback skipped the quota restore", u.disk.Applied(""))
		}
		if int64(r.GetResourceUpdate().GetApplied().GetDiskBytes()) != u.disk.Applied("") { //nolint:gosec // test values are small
			t.Fatal("reported disk", r.GetResourceUpdate().GetApplied().GetDiskBytes())
		}
	})
}
