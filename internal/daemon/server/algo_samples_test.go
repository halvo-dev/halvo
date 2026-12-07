package server

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/resources"
	"github.com/halvo/halvo/internal/daemon/runtime"
)

type failedInventory struct{ runtime.Runtime }

func (failedInventory) List(context.Context) ([]runtime.Container, error) {
	return nil, errors.New("inventory unavailable")
}

// TASK-0219 ALGO-06: continued reporting must let panel samples age after
// inventory failures, and must not reuse a stale node CPU delta.
func TestAlgoInventoryFailureExpiresSamples(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, true)
		defer h.close()
		mo := h.m.NewMonitor()
		now := time.Now()
		mo.Now = func() time.Time { return now }
		mo.samples["container"] = []sample{{at: now, memory: 123}}
		mo.server["container"] = h.spec.GetServerId()
		mo.node = []nodeSample{
			{at: now.Add(-SampleInterval), cpu: resources.NodeCPU{Total: 100, Busy: 50, CPUs: 1}},
			{at: now, cpu: resources.NodeCPU{Total: 200, Busy: 150, CPUs: 1}},
		}
		h.m.options.Runtime = failedInventory{h.m.options.Runtime}
		if got := mo.Report(t.Context(), nil, nil); len(got.GetServers()) != 1 {
			t.Fatal("fresh sample missing")
		}
		for _, age := range []time.Duration{5 * time.Minute, 10 * time.Minute, time.Hour} {
			now = time.Now().Add(age)
			mo.Tick(t.Context())
			got := mo.Report(t.Context(), nil, func(context.Context) (*daemonv1.NodeResources, []*daemonv1.MigrationStatus) {
				return &daemonv1.NodeResources{MemoryTotalBytes: 4096}, nil
			})
			if len(got.GetServers()) != 0 || got.GetNode().GetCpuUsagePermille() != 0 {
				t.Fatalf("age %s: stale values relabeled as current: %v", age, got)
			}
			if got.GetNode().GetMemoryTotalBytes() != 4096 {
				t.Fatal("fresh node fields lost")
			}
		}
	})
}

func TestAlgoSampleFreshnessBoundaryAndRecovery(t *testing.T) {
	now := time.Now()
	mo := (&Manager{}).NewMonitor()
	mo.Now = func() time.Time { return now }
	mo.server["container"] = "server"
	for _, tc := range []struct {
		age  time.Duration
		want int
	}{
		{2 * SampleInterval, 1},
		{2*SampleInterval + time.Nanosecond, 0},
		{-time.Nanosecond, 0},
		{0, 1}, // a recovered sampler is reported immediately
	} {
		mo.samples["container"] = []sample{{at: now.Add(-tc.age), memory: 123}}
		if got := len(mo.Report(t.Context(), nil, nil).GetServers()); got != tc.want {
			t.Errorf("sample age %s: entries=%d, want %d", tc.age, got, tc.want)
		}
	}
}
