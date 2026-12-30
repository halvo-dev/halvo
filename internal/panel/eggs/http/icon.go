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

// GetEggIcon implements GET /api/application/eggs/{egg_id}/icon.
func (h *Handlers) GetEggIcon(w http.ResponseWriter, r *http.Request, eggID openapi.EggID) {
	i, err := h.svc.Icon(r.Context(), authz.SubjectFrom(r.Context()), eggID)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	icon.Serve(w, r, i)
}

// UploadEggIcon implements PUT /api/application/eggs/{egg_id}/icon.
func (h *Handlers) UploadEggIcon(w http.ResponseWriter, r *http.Request, eggID openapi.EggID) {
	if !h.allow(w, r, permissions.AdminEggsManage) {
		return
	}
	subj := authz.SubjectFrom(r.Context())
	body, done, err := h.svc.Icons.ReadBody(r, subj.UserID)
	defer done()
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	i, err := h.svc.SetIcon(r.Context(), subj, eggID, body)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	jsonbody.Write(w, http.StatusOK, icon.Info(i))
}

// DeleteEggIcon implements DELETE /api/application/eggs/{egg_id}/icon.
func (h *Handlers) DeleteEggIcon(w http.ResponseWriter, r *http.Request, eggID openapi.EggID) {
	if err := h.svc.DeleteIcon(r.Context(), authz.SubjectFrom(r.Context()), eggID); err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusNoContent)
}

// FetchEggIcon implements POST /api/application/eggs/{egg_id}/icon/fetch.
func (h *Handlers) FetchEggIcon(w http.ResponseWriter, r *http.Request, eggID openapi.EggID) {
	if !h.allow(w, r, permissions.AdminEggsManage) {
		return
	}
	u, err := icon.ReadURL(r)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	i, err := h.svc.FetchIcon(r.Context(), authz.SubjectFrom(r.Context()), eggID, u)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	jsonbody.Write(w, http.StatusOK, icon.Info(i))
}
