package http

import (
	"net/http"

	openapi "github.com/halvo/halvo/gen/openapi"
	"github.com/halvo/halvo/internal/panel/auth"
	"github.com/halvo/halvo/internal/panel/platform/jsonbody"
	"github.com/halvo/halvo/internal/panel/platform/problem"
)

// MarkDashboardSeen implements the session-only, bodyless own-user marker.
func (h *Handlers) MarkDashboardSeen(w http.ResponseWriter, r *http.Request) {
	if h.refuseKey(w, r) {
		return
	}
	sess, ok := SessionFrom(r.Context())
	if !ok {
		problem.Write(w, r, h.logger, auth.ErrUnauthorized)
		return
	}
	v, err := h.svc.MarkDashboardSeen(r.Context(), sess)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	jsonbody.Write(w, http.StatusOK, openapi.DashboardVisit{LastVisitAt: v.LastVisitAt, DashboardSeenAt: v.DashboardSeenAt})
}
