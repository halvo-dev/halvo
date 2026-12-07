package http

import (
	"net/http"
	"unicode/utf8"

	apierrors "github.com/halvo/halvo/gen/errors"
	openapi "github.com/halvo/halvo/gen/openapi"
	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/platform/jsonbody"
	"github.com/halvo/halvo/internal/panel/platform/problem"
)

// Node decommission and deletion (SPEC-0006 D114, SPEC-0011 D50;
// TASK-0218). The route class (auth_trust) admits only a human root admin
// in sudo mode; the service checks admin.nodes.manage (S-01).

// ParseNodeDecommission reads a NodeDecommissionRequest strictly.
func ParseNodeDecommission(obj jsonbody.Object) (confirmName string, keepBackups bool, err error) {
	var f jsonbody.Fields
	f.Only("", obj, "confirm_name", "keep_backups")
	confirmName, _ = f.String("", obj, "confirm_name", true)
	if n := utf8.RuneCountInString(confirmName); n < 1 || n > 64 {
		f.Add("/confirm_name", apierrors.ValidationFailed)
	}
	keepBackups = true
	if v, present := obj["keep_backups"]; present {
		b, ok := v.(bool)
		if !ok {
			f.Add("/keep_backups", apierrors.ValidationFailed)
		}
		keepBackups = b
	}
	return confirmName, keepBackups, f.Err()
}

// DecommissionNode implements POST /api/application/nodes/{node_id}/decommission.
func (h *Handlers) DecommissionNode(w http.ResponseWriter, r *http.Request, nodeID openapi.NodeID) {
	if !h.adminFirst(w, r, permissions.AdminNodesManage) {
		return
	}
	obj, err := jsonbody.Read(r)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	name, keep, err := ParseNodeDecommission(obj)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	res, err := h.svc.DecommissionNode(r.Context(), authz.SubjectFrom(r.Context()), nodeID, name, keep)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	jsonbody.Write(w, http.StatusOK, openapi.NodeDecommissionResult{NodeId: res.NodeID, ServersPurged: res.Purged,
		ServersWaiting: res.Waiting, ServersKept: res.Kept, TransfersFinished: res.Transfers, NodeLocalRepositoriesLost: res.LocalLost})
}

// DeleteNode implements DELETE /api/application/nodes/{node_id}.
func (h *Handlers) DeleteNode(w http.ResponseWriter, r *http.Request, nodeID openapi.NodeID) {
	if !h.adminFirst(w, r, permissions.AdminNodesManage) {
		return
	}
	if err := h.svc.DeleteNode(r.Context(), authz.SubjectFrom(r.Context()), nodeID); err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
