package http

import (
	"net/http"

	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/platform/jsonbody"
	"github.com/halvo/halvo/internal/panel/platform/problem"
)

// GetAdminServerByExternalID resolves an exact billing ID.
func (h *Handlers) GetAdminServerByExternalID(w http.ResponseWriter, r *http.Request, externalID string) {
	view, err := h.svc.AdminServerByExternalID(r.Context(), authz.SubjectFrom(r.Context()), externalID)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	jsonbody.Write(w, http.StatusOK, AdminJSON(view))
}
