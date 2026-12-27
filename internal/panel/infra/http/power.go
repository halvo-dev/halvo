package http

import (
	"net/http"

	openapi "github.com/halvo/halvo/gen/openapi"
	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/platform/jsonbody"
	"github.com/halvo/halvo/internal/panel/platform/problem"
)

// SendNodePowerAction implements POST /api/application/nodes/{node_id}/power
// (TASK-0537); the servers module checks the action and every target.
func (h *Handlers) SendNodePowerAction(w http.ResponseWriter, r *http.Request, nodeID openapi.NodeID) {
	if !h.adminNode(w, r, permissions.AdminNodesPower, nodeID) {
		return
	}
	obj, err := jsonbody.Read(r)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	var f jsonbody.Fields
	f.Only("", obj, "action")
	action, _ := f.String("", obj, "action", true)
	if err := f.Err(); err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	n, err := h.resources.NodePower(r.Context(), authz.SubjectFrom(r.Context()), nodeID, action)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	jsonbody.Write(w, http.StatusAccepted, openapi.NodePowerAccepted{Queued: n})
}
