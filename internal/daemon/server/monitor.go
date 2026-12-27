package server

import (
	"context"
	iofs "io/fs"
	"os"
	"sort"
	"strconv"
	"sync"
	"time"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/gen/ws"
	"github.com/halvo/halvo/internal/daemon/resources"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// Sampling of SPEC-0004 § 12 (D15): every 10 s, reported over 30 s windows.
const (
	SampleInterval = 10 * time.Second
	ReportWindow   = 30 * time.Second
	MaxReported    = 100
)

// sample is one cgroup reading of a container, with the cumulative
// counters of its network namespace (SPEC-0014 D57).
type sample struct {
	at       time.Time
	cpu      resources.CPUStat
	memory   uint64
	limit    uint64
	oomKills uint64
	net      resources.NetCounters
}

// nodeSample is one /proc/stat reading (SPEC-0014 D57).
type nodeSample struct {
	at  time.Time
	cpu resources.NodeCPU
}

// Monitor samples cgroups, records OOM kills, reconciles the running plans
// (§ 7.3) and builds resource reports. It never uses the Docker stats
// stream (03 §2).
type Monitor struct {
	m *Manager
	// Now is the clock (synctest in tests).
	Now func() time.Time
	// Proc is /proc: /proc/<pid>/net/dev of each container and /proc/stat
	// (SPEC-0014 D57); nil reads neither.
	Proc iofs.FS
	// Disk fills the disk figures of the console stats (D57); nil reports
	// them unknown.
	Disk DiskFields

	mu      sync.Mutex
	samples map[string][]sample // container ID → samples, oldest first
	server  map[string]string   // container ID → server ID
	burst   map[string]resources.BurstState
	node    []nodeSample
}

// NewMonitor returns the monitor of m.
func (m *Manager) NewMonitor() *Monitor {
	return &Monitor{m: m, Now: time.Now, Proc: os.DirFS("/proc"), samples: map[string][]sample{}, server: map[string]string{}, burst: map[string]resources.BurstState{}}
}

// Tick takes one sample of every running server container, records every
// oom_kill increase durably (D19), rewrites deviating weight and burst to
// the running plan (§ 7.3) and lets the placement follow the pool (§ 8).
func (mo *Monitor) Tick(ctx context.Context) {
	o := mo.m.options
	now := mo.Now()
	containers, err := o.Runtime.List(ctx)
	if err != nil {
		return
	}
	plans, _ := o.Store.RunningPlans(ctx)
	seen := map[string]bool{}
	for _, c := range containers {
		if !c.Running || c.Pid <= 0 || o.Resources.Cgroups == nil {
			continue
		}
		dir, err := o.Resources.Cgroups.Path(c.Pid, c.ID)
		if err != nil {
			continue // a container that vanished mid-sample is skipped
		}
		s, ok := readSample(o.Resources.Cgroups, dir, now)
		if !ok {
			continue
		}
		s.net = readNet(mo.Proc, c.Pid)
		seen[c.ID] = true
		mo.mu.Lock()
		prev := mo.samples[c.ID]
		if len(prev) > 0 && s.oomKills > prev[len(prev)-1].oomKills {
			_ = o.Store.RecordOOM(ctx, c.ServerID, c.ID, c.StartedAt, s.oomKills)
		}
		keep := prev[:0]
		for _, p := range prev {
			if now.Sub(p.at) <= ReportWindow+SampleInterval {
				keep = append(keep, p)
			}
		}
		mo.samples[c.ID] = append(keep, s)
		mo.server[c.ID] = c.ServerID
		mo.mu.Unlock()
		// The reconciler enforces only running plans bound to this exact
		// container identity (D73); a newer spec waits for the next start.
		if plan := plans[c.ServerID]; plan != nil && plan.ContainerID == c.ID && plan.StartedAt.Equal(c.StartedAt) {
			// Not during a resource update (Manager.updating), and with the
			// plan read again inside the fence: one that ended since this
			// tick listed the plans has stored the new values.
			mo.m.reconcileUnlessUpdating(c.ServerID, func() {
				current, err := o.Store.RunningPlan(ctx, c.ServerID)
				if err != nil || current == nil || current.ContainerID != c.ID || !current.StartedAt.Equal(c.StartedAt) {
					return
				}
				values := resources.CPUValues{Weight: current.Weight, BurstUs: current.BurstUs}
				if changed, err := resources.Reconcile(o.Resources.Cgroups, dir, values); err == nil && changed {
					o.Logger.Info("cgroup values rewritten to the running plan", "server_id", c.ServerID)
				}
			})
			if _, burst, err := resources.Observed(o.Resources.Cgroups, dir); err == nil {
				state := resources.BurstDisabled
				switch {
				case burst < 0:
					state = resources.BurstUnsupported
				case burst > 0:
					state = resources.BurstEnabled
				}
				mo.mu.Lock()
				mo.burst[c.ID] = state
				mo.mu.Unlock()
			}
		}
	}
	mo.mu.Lock()
	for id := range mo.samples {
		if !seen[id] {
			delete(mo.samples, id)
			delete(mo.server, id)
			delete(mo.burst, id)
		}
	}
	mo.sampleNode(now)
	mo.mu.Unlock()
	if err := o.Resources.Placement.Widen(ctx); err != nil {
		o.Logger.Warn("shared pool not reconciled", "error", err.Error())
	}
	mo.publishStats(ctx, now)
}

// readNet reads the cumulative counters of the container's network
// namespace from /proc/<pid>/net/dev (zero when unreadable).
func readNet(proc iofs.FS, pid int) resources.NetCounters {
	if proc == nil || pid <= 0 {
		return resources.NetCounters{}
	}
	b, err := resources.ReadBounded(proc, strconv.Itoa(pid)+"/net/dev")
	if err != nil {
		return resources.NetCounters{}
	}
	n, err := resources.ParseNetDev(b)
	if err != nil {
		return resources.NetCounters{}
	}
	return n
}

// sampleNode keeps the /proc/stat readings of the report window (D57).
// Callers hold mo.mu.
func (mo *Monitor) sampleNode(now time.Time) {
	if mo.Proc == nil {
		return
	}
	b, err := resources.ReadBounded(mo.Proc, "stat")
	if err != nil {
		return
	}
	cpu, err := resources.ParseProcStat(b)
	if err != nil {
		return
	}
	keep := mo.node[:0]
	for _, x := range mo.node {
		if now.Sub(x.at) <= ReportWindow+SampleInterval {
			keep = append(keep, x)
		}
	}
	mo.node = append(keep, nodeSample{at: now, cpu: cpu})
}

// nodeCPU is the node's CPU usage over the report window (1000 = one
// core); 0 before two readings.
func (mo *Monitor) nodeCPU(now time.Time) uint32 {
	mo.mu.Lock()
	defer mo.mu.Unlock()
	if len(mo.node) < 2 || !sampleFresh(mo.node[len(mo.node)-1].at, now) {
		return 0
	}
	first := mo.node[0]
	for _, x := range mo.node {
		if now.Sub(x.at) <= ReportWindow {
			first = x
			break
		}
	}
	return resources.NodeCPUPermille(first.cpu, mo.node[len(mo.node)-1].cpu)
}

// sampleFresh bounds reuse after a failed tick to two sampling intervals.
// Missing server entries then age naturally in the panel (SPEC-0004 D15).
func sampleFresh(at, now time.Time) bool {
	return !at.After(now) && now.Sub(at) <= 2*SampleInterval
}

// windowOf is the oldest sample within the report window and the newest.
func windowOf(s []sample, now time.Time) (first, last sample) {
	first = s[0]
	for _, x := range s {
		if now.Sub(x.at) <= ReportWindow {
			first = x
			break
		}
	}
	return first, s[len(s)-1]
}

// maxJSONInt is the largest integer the console schema allows (2^53 − 1).
const maxJSONInt = 1<<53 - 1

func jsonInt(v uint64) int64 { return int64(min(v, maxJSONInt)) }

var statsDiskStates = map[daemonv1.DiskState]ws.ServerStatsDiskState{
	daemonv1.DiskState_DISK_STATE_OK:       ws.ServerStatsDiskStateOk,
	daemonv1.DiskState_DISK_STATE_WARNING:  ws.ServerStatsDiskStateWarning,
	daemonv1.DiskState_DISK_STATE_EXCEEDED: ws.ServerStatsDiskStateExceeded,
}

// publishStats sends the console stats message of SPEC-0014 D57 to the
// console clients of every sampled server: the same window values as the
// ResourceReport, only while a client is attached.
func (mo *Monitor) publishStats(ctx context.Context, now time.Time) {
	type entry struct {
		server      string
		first, last sample
	}
	var entries []entry
	mo.mu.Lock()
	for id, s := range mo.samples {
		if len(s) > 0 && sampleFresh(s[len(s)-1].at, now) {
			first, last := windowOf(s, now)
			entries = append(entries, entry{mo.server[id], first, last})
		}
	}
	mo.mu.Unlock()
	for _, e := range entries {
		p, ok := mo.m.Pipeline(e.server)
		if !ok || !p.Attached() {
			continue
		}
		w := Window(e.first, e.last)
		stats := ws.ServerStats{SampledAt: e.last.at.UTC().Format(time.RFC3339Nano), CpuUsagePermille: int64(w.GetCpuUsagePermille()), MemoryCurrentBytes: jsonInt(w.GetMemoryCurrentBytes()), MemoryMaxBytes: jsonInt(w.GetMemoryMaxBytes()), NetworkRxBytes: jsonInt(w.GetNetworkRxBytes()), NetworkTxBytes: jsonInt(w.GetNetworkTxBytes()), DiskState: ws.ServerStatsDiskStateUnknown}
		if mo.Disk != nil {
			used, _, state, _, _ := mo.Disk(ctx, e.server)
			if st, ok := statsDiskStates[state]; ok {
				stats.DiskState = st
				if used != nil {
					stats.DiskUsedBytes = jsonInt(*used)
				}
			}
		}
		p.Stats(stats)
	}
}

func readSample(cg resources.Cgroups, dir string, now time.Time) (sample, bool) {
	b, err := cg.Read(dir, "cpu.stat")
	if err != nil {
		return sample{}, false
	}
	cpu, err := resources.ParseCPUStat(b)
	if err != nil {
		return sample{}, false
	}
	s := sample{at: now, cpu: cpu}
	if b, err = cg.Read(dir, "memory.current"); err == nil {
		s.memory, _, _ = resources.ParseUintValue(b)
	}
	if b, err = cg.Read(dir, "memory.max"); err == nil {
		s.limit, _, _ = resources.ParseUintValue(b)
	}
	if b, err = cg.Read(dir, "memory.events"); err == nil {
		if e, err := resources.ParseMemoryEvents(b); err == nil {
			s.oomKills = e.OOMKill
		}
	}
	return s, true
}

// Window computes the § 12 window values from the oldest and newest sample
// of the window: usage per wall time (1000 = one core), the throttled share
// of periods (0 when no period passed), throttled time and bursts. A
// counter that went backwards (a restarted container) counts from zero.
func Window(first, last sample) *daemonv1.ServerResources {
	r := &daemonv1.ServerResources{MemoryCurrentBytes: last.memory, MemoryMaxBytes: last.limit, OomKills: last.oomKills}
	wall := last.at.Sub(first.at)
	// The window is always at least 1 s (the panel refuses 0): the wall
	// time rounded up, 1 for a single or sub-second sample.
	r.WindowSeconds = uint32(max((wall+time.Second-1)/time.Second, 1)) //nolint:gosec // ≤ 41 s
	delta := func(a, b uint64) uint64 {
		if b < a {
			return b
		}
		return b - a
	}
	if wall > 0 {
		usage := delta(first.cpu.UsageUsec, last.cpu.UsageUsec)
		r.CpuUsagePermille = uint32(min(usage*1000/uint64(wall/time.Microsecond), 1<<31))
	}
	periods := delta(first.cpu.NrPeriods, last.cpu.NrPeriods)
	if periods > 0 {
		r.CpuThrottledPermille = uint32(min(delta(first.cpu.NrThrottled, last.cpu.NrThrottled)*1000/periods, 1000))
	}
	r.CpuThrottledUs = delta(first.cpu.ThrottledUsec, last.cpu.ThrottledUsec)
	r.CpuBursts = delta(first.cpu.NrBursts, last.cpu.NrBursts)
	// SPEC-0014 D57: cumulative since the container start.
	r.NetworkRxBytes, r.NetworkTxBytes = last.net.RxBytes, last.net.TxBytes
	return r
}

// DiskFields fill the disk part of ServerResources (internal/daemon/datadir).
type DiskFields func(ctx context.Context, id string) (used *uint64, quota uint64, state daemonv1.DiskState, source daemonv1.DiskSource, at time.Time)

// Report builds one ResourceReport: per running or starting server the
// window values, the disk figures, the burst state and quota_repair_pending;
// the node part and the running migrations come from node. At most 100
// servers and 64 KiB; the node's disks are left out of a report that would
// exceed 64 KiB with them, so they never displace a server.
func (mo *Monitor) Report(ctx context.Context, disk DiskFields, node func(context.Context) (*daemonv1.NodeResources, []*daemonv1.MigrationStatus)) *daemonv1.ResourceReport {
	now := mo.Now()
	r := &daemonv1.ResourceReport{SampledAt: timestamppb.New(now)}
	var disks []*daemonv1.NodeDisk
	if node != nil {
		r.Node, r.Migrations = node(ctx)
		if r.Node != nil {
			r.Node.CpuUsagePermille = mo.nodeCPU(now)
			disks, r.Node.Disks = r.Node.Disks, nil
		}
	}
	mo.mu.Lock()
	ids := make([]string, 0, len(mo.samples))
	for id := range mo.samples {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool { return mo.server[ids[i]] < mo.server[ids[j]] })
	type entry struct {
		server, container string
		first, last       sample
		burst             resources.BurstState
	}
	var entries []entry
	for _, id := range ids {
		s := mo.samples[id]
		if len(s) == 0 || !sampleFresh(s[len(s)-1].at, now) {
			continue
		}
		first, last := windowOf(s, now)
		entries = append(entries, entry{mo.server[id], id, first, last, mo.burst[id]})
	}
	mo.mu.Unlock()
	for _, e := range entries {
		if len(r.Servers) >= MaxReported {
			break
		}
		s := Window(e.first, e.last)
		s.ServerId = e.server
		switch e.burst {
		case resources.BurstEnabled:
			s.CpuBurst = daemonv1.CpuBurstState_CPU_BURST_STATE_ENABLED
		case resources.BurstUnsupported:
			s.CpuBurst = daemonv1.CpuBurstState_CPU_BURST_STATE_UNSUPPORTED
		default:
			s.CpuBurst = daemonv1.CpuBurstState_CPU_BURST_STATE_DISABLED
		}
		s.DiskState = daemonv1.DiskState_DISK_STATE_UNKNOWN
		if disk != nil {
			used, quota, state, source, at := disk(ctx, e.server)
			s.DiskUsedBytes, s.DiskQuotaBytes, s.DiskState, s.DiskSource = used, quota, state, source
			if !at.IsZero() {
				s.DiskMeasuredAt = timestamppb.New(at)
			}
		}
		if rp := mo.m.options.Resources.RepairPending; rp != nil {
			s.QuotaRepairPending = rp(e.server)
		}
		r.Servers = append(r.Servers, s)
		if proto.Size(r) > 64<<10 {
			r.Servers = r.Servers[:len(r.Servers)-1]
			break
		}
	}
	if len(disks) > 0 {
		if r.Node.Disks = disks; proto.Size(r) > 64<<10-epochBytes {
			r.Node.Disks = nil
		}
	}
	return r
}

// epochBytes is the most ResourceReport.epoch takes; the link sets it after
// Report and drops a report above 64 KiB.
const epochBytes = 11
