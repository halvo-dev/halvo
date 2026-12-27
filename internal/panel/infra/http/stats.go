package http

import (
	"net/http"

	openapi "github.com/halvo/halvo/gen/openapi"
	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/platform/jsonbody"
	"github.com/halvo/halvo/internal/panel/platform/problem"
)

// GetNodeStats implements GET /api/application/nodes/{node_id}/stats
// (admin.nodes.read, node-scoped; SPEC-0014 D22, D57): the node samples of
// the accepted ResourceReports of the last hour, oldest first. A read, not
// recorded (D64).
func (h *Handlers) GetNodeStats(w http.ResponseWriter, r *http.Request, nodeID openapi.NodeID) {
	if !h.adminNode(w, r, permissions.AdminNodesRead, nodeID) {
		return
	}
	node, err := h.svc.GetNode(r.Context(), nil, nodeID)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	samples := h.svc.Stats().Samples(nodeID, h.svc.Now())
	out := openapi.NodeStats{NodeId: nodeID, Samples: make([]openapi.NodeStatsSample, 0, len(samples))}
	for _, s := range samples {
		sample := openapi.NodeStatsSample{SampledAt: s.SampledAt.UTC(), CpuUsagePermille: int(s.CPUUsagePermille),
			MemoryTotalBytes: s.MemoryTotalBytes, MemoryAvailableBytes: s.MemoryAvailableBytes,
			DataCapacityBytes: s.DataCapacityBytes, DataFreeBytes: s.DataFreeBytes}
		if node.SupportsHostFacts() { // TASK-0580; a node rolled back below v1.13 has older samples with them
			sample.LoadAvg1Permille, sample.LoadAvg5Permille, sample.LoadAvg15Permille = s.LoadAvg1Permille, s.LoadAvg5Permille, s.LoadAvg15Permille
			sample.SwapTotalBytes, sample.SwapUsedBytes = s.SwapTotalBytes, s.SwapUsedBytes
		}
		out.Samples = append(out.Samples, sample)
	}
	if n := len(samples); n > 0 && len(samples[n-1].Disks) > 0 && node.SupportsHostFacts() {
		disks := make([]openapi.NodeDisk, 0, len(samples[n-1].Disks))
		for _, d := range samples[n-1].Disks {
			disk := openapi.NodeDisk{MountPoint: d.MountPoint, TotalBytes: d.TotalBytes, UsedBytes: d.UsedBytes}
			for _, p := range d.Purposes {
				disk.Purposes = append(disk.Purposes, openapi.NodeDiskPurposes(p))
			}
			disks = append(disks, disk)
		}
		out.Disks = &disks
	}
	jsonbody.Write(w, http.StatusOK, out)
}
