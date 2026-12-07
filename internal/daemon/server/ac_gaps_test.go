package server

import (
	"context"
	"reflect"
	"testing"
	"testing/synctest"
	"time"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/resources"
	"github.com/halvo/halvo/internal/daemon/runtime"
	"google.golang.org/protobuf/proto"
)

// planRuntime keeps the placement and resource facts of each created fake
// container, so an unintended live update is observable independently of the
// journal that the reconciler reads.
type planRuntime struct{ *updRuntime }

func (p *planRuntime) Create(ctx context.Context, s *daemonv1.ServerSpec, l runtime.Launch) (*runtime.Container, error) {
	c, err := p.fakeRuntime.Create(ctx, s, l)
	if err != nil {
		return nil, err
	}
	p.fakeRuntime.mu.Lock()
	p.process.container.Cpuset, p.process.container.Dedicated = l.Cpuset, l.Dedicated
	*c = p.process.container
	p.fakeRuntime.mu.Unlock()
	p.mu.Lock()
	p.res.Cpuset = l.Cpuset
	p.res.NanoCPUs = int64(s.GetLimits().GetCpuPercent()) * 10000000
	if l.Dedicated {
		p.res.NanoCPUs = 0
	}
	p.mu.Unlock()
	ceiling := "max 100000"
	if !l.Dedicated {
		ceiling = "200000 100000"
	}
	if err := p.cg.Write("", "cpu.max", ceiling); err != nil {
		return nil, err
	}
	return c, nil
}

func (p *planRuntime) Update(ctx context.Context, id string, r runtime.Resources, set bool) error {
	if err := p.updRuntime.Update(ctx, id, r, set); err != nil {
		return err
	}
	if set {
		p.fakeRuntime.mu.Lock()
		p.process.container.Cpuset = r.Cpuset
		p.fakeRuntime.mu.Unlock()
		p.mu.Lock()
		p.res.Cpuset = r.Cpuset
		p.mu.Unlock()
	}
	return nil
}

// AC: SPEC-0004 AC-61
func TestRunningPlanSurvivesNewSpecAndFiveReconcileCycles(t *testing.T) {
	for _, mode := range []string{"different dedicated cores", "dedicated to shared"} {
		t.Run(mode, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx := context.Background()
				u := newUpdateHarness(t)
				defer u.close()
				u.m.Close()
				rt := &planRuntime{u.upd}
				u.spec.Cpu = &daemonv1.CpuPlacement{Mode: daemonv1.CpuMode_CPU_MODE_DEDICATED, DedicatedCpus: []uint32{0, 1}}
				u.spec.Limits.CpuPercent = 200
				u.o.Runtime = rt
				u.o.Resources.Placement = &Placement{Runtime: rt, Updater: rt, Topology: smtTopology}
				u.restart(t)
				u.send(t, "create")
				u.send(t, "start")
				before, err := u.s.RunningPlan(ctx, u.spec.GetServerId())
				if err != nil || before == nil || before.Cpuset != "0-1" || !before.Dedicated {
					t.Fatal("initial plan", before, err)
				}
				actual, err := rt.Resources(ctx, before.ContainerID)
				if err != nil {
					t.Fatal(err)
				}
				// This is the panel's desired generation, returned by GetServer.
				u.spec.Generation = 2
				wantSet := "2-3"
				u.spec.Cpu.DedicatedCpus = []uint32{2, 3}
				if mode == "dedicated to shared" {
					u.spec.Cpu = &daemonv1.CpuPlacement{Mode: daemonv1.CpuMode_CPU_MODE_SHARED}
					wantSet = "" // no dedicated holders: Docker's empty cpuset means all CPUs
				}
				result := u.update(t, updateCommand(u.spec.GetServerId(), u.spec.GetLimits(), u.spec.GetCpu()))
				if result.GetErrorCode() != "" {
					t.Fatal("desired CPU change refused", result)
				}
				pulled, err := u.o.GetSpec(ctx, u.spec.GetServerId())
				if err != nil || !proto.Equal(pulled, u.spec) {
					t.Fatal("new GetServer generation", pulled, err)
				}
				a := u.m.actors[u.spec.GetServerId()]
				if err := a.call(ctx, func() error { return a.loadSpec(2) }); err != nil {
					t.Fatal(err)
				}
				mo := u.m.NewMonitor()
				for range 5 {
					if err := u.cg.Write("", "cpu.weight", "1"); err != nil {
						t.Fatal(err)
					}
					synctest.Sleep(SampleInterval)
					mo.Tick(ctx)
					plan, err := u.s.RunningPlan(ctx, u.spec.GetServerId())
					got, resourceErr := rt.Resources(ctx, before.ContainerID)
					if err != nil || resourceErr != nil || !reflect.DeepEqual(plan, before) || got != actual || u.cg.get("cpu.weight") != "200" || u.cg.get("cpu.max.burst") != "0" {
						t.Fatalf("new spec changed running values: plan=%+v resources=%+v errors=%v/%v", plan, got, err, resourceErr)
					}
				}
				u.restart(t)
				matched, err := u.s.RunningPlan(ctx, u.spec.GetServerId())
				if err != nil || !reflect.DeepEqual(matched, before) {
					t.Fatal("same identity lost its running plan", matched, err)
				}
				u.send(t, "stop")
				c := command(u.spec.GetServerId(), "start")
				c.GetStartServer().Generation = 2
				if _, err := u.m.Submit(ctx, c); err != nil {
					t.Fatal(err)
				}
				synctest.Wait()
				after, err := u.s.RunningPlan(ctx, u.spec.GetServerId())
				if err != nil || after == nil || after.ContainerID == before.ContainerID || after.Generation != 2 || after.Cpuset != wantSet || after.Dedicated != resources.Dedicated(u.spec) {
					t.Fatal("next start ignored the new plan", after, err)
				}
				// Both components of the identity must match after daemon restart.
				for _, replacement := range []string{"container ID", "start time"} {
					func() {
						u.m.Close()
						if err := u.s.SetRunningPlan(ctx, u.spec.GetServerId(), after); err != nil {
							t.Fatal(err)
						}
						u.rt.mu.Lock()
						u.rt.process.container.ID, u.rt.process.container.StartedAt = after.ContainerID, after.StartedAt
						if replacement == "container ID" {
							u.rt.process.container.ID += "-replaced"
						} else {
							u.rt.process.container.StartedAt = u.rt.process.container.StartedAt.Add(time.Second)
						}
						u.rt.mu.Unlock()
						u.restart(t)
						got, err := u.s.RunningPlan(ctx, u.spec.GetServerId())
						if err != nil || reflect.DeepEqual(got, after) || (got != nil && (got.ContainerID == after.ContainerID && got.StartedAt.Equal(after.StartedAt))) {
							t.Fatal("replacement retained the old running plan", got, err)
						}
					}()
				}
			})
		})
	}
}
