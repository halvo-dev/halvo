package http

import (
	"net/http"

	openapi "github.com/halvo/halvo/gen/openapi"
	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/platform/icon"
	"github.com/halvo/halvo/internal/panel/platform/jsonbody"
	"github.com/halvo/halvo/internal/panel/platform/problem"
)

// GetServerIcon implements GET /api/client/servers/{server_id}/icon.
func (h *Handlers) GetServerIcon(w http.ResponseWriter, r *http.Request, serverID openapi.ServerID) {
	i, err := h.svc.Icon(r.Context(), authz.SubjectFrom(r.Context()), serverID)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	icon.Serve(w, r, i)
}

// UploadServerIcon implements PUT /api/client/servers/{server_id}/icon.
func (h *Handlers) UploadServerIcon(w http.ResponseWriter, r *http.Request, serverID openapi.ServerID) {
	subj := authz.SubjectFrom(r.Context())
	if err := h.svc.CheckIconChange(r.Context(), subj, serverID); err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	body, done, err := h.svc.Icons.ReadBody(r, subj.UserID)
	defer done()
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	i, err := h.svc.SetIcon(r.Context(), subj, serverID, body)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	jsonbody.Write(w, http.StatusOK, icon.Info(i))
}

// DeleteServerIcon implements DELETE /api/client/servers/{server_id}/icon.
func (h *Handlers) DeleteServerIcon(w http.ResponseWriter, r *http.Request, serverID openapi.ServerID) {
	if err := h.svc.DeleteIcon(r.Context(), authz.SubjectFrom(r.Context()), serverID); err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusNoContent)
}

// FetchServerIcon implements POST /api/client/servers/{server_id}/icon/fetch.
func (h *Handlers) FetchServerIcon(w http.ResponseWriter, r *http.Request, serverID openapi.ServerID) {
	if !h.clientFirst(w, r, serverID, permissions.ServerSettingsChangeIcon) {
		return
	}
	u, err := icon.ReadURL(r)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	i, err := h.svc.FetchIcon(r.Context(), authz.SubjectFrom(r.Context()), serverID, u)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	jsonbody.Write(w, http.StatusOK, icon.Info(i))
}
