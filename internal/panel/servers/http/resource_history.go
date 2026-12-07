package http

import (
	"net/http"

	openapi "github.com/halvo/halvo/gen/openapi"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/platform/jsonbody"
	"github.com/halvo/halvo/internal/panel/platform/problem"
)

// GetServerResourceHistory serves the client console's historical observations.
func (h *Handlers) GetServerResourceHistory(w http.ResponseWriter, r *http.Request, serverID openapi.ServerID, params openapi.GetServerResourceHistoryParams) {
	h.resourceHistory(w, r, serverID, string(params.Range), false)
}

// GetAdminServerResourceHistory serves the node-scoped application mirror.
func (h *Handlers) GetAdminServerResourceHistory(w http.ResponseWriter, r *http.Request, serverID openapi.ServerID, params openapi.GetAdminServerResourceHistoryParams) {
	h.resourceHistory(w, r, serverID, string(params.Range), true)
}

func (h *Handlers) resourceHistory(w http.ResponseWriter, r *http.Request, serverID, window string, application bool) {
	out, err := h.svc.History(r.Context(), authz.SubjectFrom(r.Context()), serverID, window, application)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	jsonbody.Write(w, http.StatusOK, out)
}
