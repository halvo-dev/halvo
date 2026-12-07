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
	if _, err := h.svc.GetNode(r.Context(), nil, nodeID); err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	samples := h.svc.Stats().Samples(nodeID, h.svc.Now())
	out := openapi.NodeStats{NodeId: nodeID, Samples: make([]openapi.NodeStatsSample, 0, len(samples))}
	for _, s := range samples {
		out.Samples = append(out.Samples, openapi.NodeStatsSample{SampledAt: s.SampledAt.UTC(), CpuUsagePermille: int(s.CPUUsagePermille),
			MemoryTotalBytes: s.MemoryTotalBytes, MemoryAvailableBytes: s.MemoryAvailableBytes,
			DataCapacityBytes: s.DataCapacityBytes, DataFreeBytes: s.DataFreeBytes})
	}
	jsonbody.Write(w, http.StatusOK, out)
}
