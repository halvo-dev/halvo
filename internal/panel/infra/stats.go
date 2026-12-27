package infra

import (
	"sync"
	"time"
)

// Node stats (SPEC-0014 D22, D57; P-UI-02, P-INFRA-01): the node samples
// of the accepted ResourceReports of the last hour, kept in memory (single
// instance, ADR-0026: charts only, no domain state; a restart starts an
// empty window) and served by getNodeStats.

// StatsWindow is how long node samples are kept.
const StatsWindow = time.Hour

// maxStatsSamples bounds a node's ring: one accepted report per
// ReportInterval within StatsWindow.
const maxStatsSamples = int(StatsWindow / ReportInterval)

// StatsSample is one node sample of a ResourceReport.
type StatsSample struct {
	SampledAt            time.Time
	CPUUsagePermille     int64
	MemoryTotalBytes     int64
	MemoryAvailableBytes int64
	DataCapacityBytes    int64
	DataFreeBytes        int64
	// TASK-0580: nil from a node below NodeLink v1.13.
	LoadAvg1Permille, LoadAvg5Permille, LoadAvg15Permille *int
	SwapTotalBytes, SwapUsedBytes                         *int64
	// Disks are kept for the latest sample only.
	Disks []NodeDisk
}

// Stats is the in-memory node sample store; safe for concurrent use.
type Stats struct {
	mu    sync.Mutex
	nodes map[string][]StatsSample
}

// NewStats returns an empty store.
func NewStats() *Stats { return &Stats{nodes: map[string][]StatsSample{}} }

// Record appends a sample of nodeID (accepted reports are at least
// ReportInterval apart and strictly newer, RecordUsage) and drops the
// samples older than StatsWindow before now.
func (st *Stats) Record(nodeID string, s StatsSample, now time.Time) {
	st.mu.Lock()
	defer st.mu.Unlock()
	list := prune(st.nodes[nodeID], now)
	if n := len(list); n > 0 && !s.SampledAt.After(list[n-1].SampledAt) {
		st.nodes[nodeID] = list
		return
	}
	if n := len(list); n > 0 {
		list[n-1].Disks = nil
	}
	list = append(list, s)
	if len(list) > maxStatsSamples {
		list = list[len(list)-maxStatsSamples:]
	}
	st.nodes[nodeID] = list
}

// Samples returns nodeID's samples of the last StatsWindow before now,
// oldest first.
func (st *Stats) Samples(nodeID string, now time.Time) []StatsSample {
	st.mu.Lock()
	defer st.mu.Unlock()
	list := prune(st.nodes[nodeID], now)
	if len(list) == 0 {
		delete(st.nodes, nodeID)
		return []StatsSample{}
	}
	st.nodes[nodeID] = list
	return append([]StatsSample{}, list...)
}

// Forget drops a node's samples (enrollment; nodes are never deleted, and
// getNodeStats answers 404 for an unknown node first).
func (st *Stats) Forget(nodeID string) {
	st.mu.Lock()
	defer st.mu.Unlock()
	delete(st.nodes, nodeID)
}

func prune(list []StatsSample, now time.Time) []StatsSample {
	cut := now.Add(-StatsWindow)
	i := 0
	for i < len(list) && !list[i].SampledAt.After(cut) {
		i++
	}
	if i == 0 {
		return list
	}
	return append(list[:0:0], list[i:]...)
}
