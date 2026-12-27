package server

import (
	"context"
	"time"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/gen/ws"
	"github.com/halvo/halvo/internal/daemon/console"
)

// liveFindTimeout bounds the one Docker call of the live stats.
const liveFindTimeout = 2 * time.Second

// liveTarget is the container the live stats of a server come from, with its
// latest live sample.
type liveTarget struct {
	id   string
	pid  int
	last sample
}

// liveSource takes the live stats of a server for its console clients
// (SPEC-0017 D7) with the clock, /proc and disk figures of the monitor. The
// sampler of the pipeline is its only caller. One sample reads a few small
// files; Docker is asked only for a container the source does not know yet.
func (m *Manager) liveSource(serverID string) console.LiveSource {
	var target liveTarget
	return func(ctx context.Context) (ws.ServerStats, bool) {
		mo := m.monitor.Load()
		if mo == nil || m.options.Resources.Cgroups == nil {
			return ws.ServerStats{}, false
		}
		s, ok := mo.readLive(target)
		if !ok {
			target = mo.findLive(ctx, serverID)
			if s, ok = mo.readLive(target); !ok {
				return ws.ServerStats{}, false
			}
		}
		first := mo.liveStart(target, s)
		target.last = s
		return mo.stats(ctx, serverID, first, s), true
	}
}

// findLive asks Docker for the container of a server. A stopped one has no PID,
// and readLive refuses it like the zero target.
func (mo *Monitor) findLive(ctx context.Context, serverID string) liveTarget {
	ctx, cancel := context.WithTimeout(ctx, liveFindTimeout)
	defer cancel()
	c, err := mo.m.options.Runtime.Find(ctx, serverID)
	if err != nil || c == nil {
		return liveTarget{}
	}
	return liveTarget{id: c.ID, pid: c.Pid}
}

// readLive samples the target. It fails once the container has stopped: the
// path lookup checks that the process still belongs to the container, so a
// reused PID never counts.
func (mo *Monitor) readLive(t liveTarget) (sample, bool) {
	if t.pid <= 0 {
		return sample{}, false
	}
	cg := mo.m.options.Resources.Cgroups
	dir, err := cg.Path(t.pid, t.id)
	if err != nil {
		return sample{}, false
	}
	s, ok := readSample(cg, dir, mo.Now())
	s.net = readNet(mo.Proc, t.pid)
	return s, ok
}

// liveStart is the sample the CPU usage of s counts from: the previous live
// one. The first live sample counts from the newest sample of the monitor that
// is at least one interval old, and from itself without one.
func (mo *Monitor) liveStart(t liveTarget, s sample) sample {
	if !t.last.at.IsZero() && s.at.Sub(t.last.at) < SampleInterval {
		return t.last
	}
	mo.mu.Lock()
	defer mo.mu.Unlock()
	first := s
	for _, x := range mo.samples[t.id] {
		if sampleFresh(x.at, s.at) && s.at.Sub(x.at) >= console.LiveInterval {
			first = x
		}
	}
	return first
}

// maxJSONInt is the largest integer the console schema allows (2^53 − 1).
const maxJSONInt = 1<<53 - 1

func jsonInt(v uint64) int64 { return int64(min(v, maxJSONInt)) }

var statsDiskStates = map[daemonv1.DiskState]ws.ServerStatsDiskState{
	daemonv1.DiskState_DISK_STATE_OK:       ws.ServerStatsDiskStateOk,
	daemonv1.DiskState_DISK_STATE_WARNING:  ws.ServerStatsDiskStateWarning,
	daemonv1.DiskState_DISK_STATE_EXCEEDED: ws.ServerStatsDiskStateExceeded,
}

// stats is the console stats message (SPEC-0014 D57) of the window from first
// to last.
func (mo *Monitor) stats(ctx context.Context, serverID string, first, last sample) ws.ServerStats {
	w := Window(first, last)
	m := ws.ServerStats{SampledAt: last.at.UTC().Format(time.RFC3339Nano), CpuUsagePermille: int64(w.GetCpuUsagePermille()), MemoryCurrentBytes: jsonInt(w.GetMemoryCurrentBytes()), MemoryMaxBytes: jsonInt(w.GetMemoryMaxBytes()), NetworkRxBytes: jsonInt(w.GetNetworkRxBytes()), NetworkTxBytes: jsonInt(w.GetNetworkTxBytes()), DiskState: ws.ServerStatsDiskStateUnknown}
	if last.io != nil {
		m.BlockIo = &ws.ServerStatsBlockIo{ReadBytes: jsonInt(last.io.ReadBytes), WriteBytes: jsonInt(last.io.WriteBytes)}
	}
	if mo.Disk != nil {
		used, _, state, _, _ := mo.Disk(ctx, serverID)
		if st, ok := statsDiskStates[state]; ok {
			m.DiskState = st
			if used != nil {
				m.DiskUsedBytes = jsonInt(*used)
			}
		}
	}
	return m
}
