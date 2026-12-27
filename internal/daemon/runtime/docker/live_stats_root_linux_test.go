//go:build linux && halvo_root

package docker

import (
	"testing"
	"time"

	"github.com/halvo/halvo/gen/ws"
	"github.com/halvo/halvo/internal/daemon/console"
	"github.com/halvo/halvo/internal/daemon/resources"
)

// SPEC-0017 AC-05 as root with Docker: a console of a real server gets live
// stats every second, and the block I/O counters grow by what the server
// writes, in the live stats as in the ResourceReport.
// Task: TASK-0561 AC-01
func TestRootLiveStats(t *testing.T) {
	n := newEggNode(t)
	n.withResources()
	spec := plainSpec(256)
	id := spec.GetServerId()
	if got := n.wait(n.submit(spec, cmd("create", id, 1, false)), 3*time.Minute); got.ErrorCode != "" {
		t.Fatalf("create %+v", got)
	}
	if got := n.wait(n.submit(spec, cmd("start", id, 1, false)), 2*time.Minute); got.ErrorCode != "" {
		t.Fatalf("start %+v", got)
	}
	mo := n.m.NewMonitor()
	p, ok := n.m.Pipeline(id)
	if !ok {
		t.Fatal("no pipeline")
	}
	_, _, queue, unsubscribe := p.Subscribe()
	defer unsubscribe()
	timeout := time.NewTimer(time.Minute)
	defer timeout.Stop()
	next := func() ws.ServerStats {
		t.Helper()
		for {
			select {
			case m := <-queue:
				if s, ok := m.(ws.ServerStats); ok {
					if s.BlockIo == nil || s.MemoryCurrentBytes == 0 {
						t.Fatalf("incomplete stats %+v (block_io %+v)", s, s.BlockIo)
					}
					return s
				}
			case <-timeout.C:
				t.Fatal("no stats")
			}
		}
	}
	sampled := func(s ws.ServerStats) time.Time {
		t.Helper()
		at, err := time.Parse(time.RFC3339Nano, s.SampledAt)
		if err != nil {
			t.Fatal(err)
		}
		return at
	}
	before := next()
	if s := next(); sampled(s).Sub(sampled(before)) < console.LiveInterval {
		t.Fatalf("samples at %s and %s", before.SampledAt, s.SampledAt)
	}
	const written = 32 << 20
	if got := n.console(id, "write live.bin 32", "write "); got != "write ok" {
		t.Fatal(got)
	}
	// The server has synced the file: a sample taken from now on counts it.
	synced := time.Now()
	after := next()
	for sampled(after).Before(synced) {
		after = next()
	}
	if grown := after.BlockIo.WriteBytes - before.BlockIo.WriteBytes; grown < written {
		t.Fatalf("write_bytes grew by %d after %d written bytes", grown, written)
	}
	mo.Tick(t.Context())
	report := mo.Report(t.Context(), nil, nil).GetServers()
	if len(report) != 1 || report[0].GetIoWriteBytes() < written || report[0].IoReadBytes == nil {
		t.Fatalf("report %v, live %+v", report, after.BlockIo)
	}
	if kernel, err := resources.ParseIOStat([]byte(readCgroup(t, n.cgroup(id), "io.stat"))); err != nil || kernel.WriteBytes < written {
		t.Fatalf("io.stat %+v %v", kernel, err)
	}
}
