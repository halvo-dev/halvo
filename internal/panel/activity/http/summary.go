package http

import (
	"net/http"
	"time"

	openapi "github.com/halvo/halvo/gen/openapi"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/platform/jsonbody"
)

// GetActivitySummary returns bounded activity counts for the caller's servers.
func (h *Handlers) GetActivitySummary(w http.ResponseWriter, r *http.Request, params openapi.GetActivitySummaryParams) {
	now := time.Now()
	if h.now != nil {
		now = h.now()
	}
	out, err := h.reader.Summary(r.Context(), authz.SubjectFrom(r.Context()), params.Since, now)
	if !h.fail(w, r, err) {
		w.Header().Set("Cache-Control", "no-store")
		jsonbody.Write(w, http.StatusOK, out)
	}
}
