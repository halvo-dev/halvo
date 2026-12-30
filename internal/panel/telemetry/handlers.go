package telemetry

import (
	"errors"
	"log/slog"
	"net/http"
	"regexp"

	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/platform/jsonbody"
	"github.com/halvo/halvo/internal/panel/platform/nodescope"
	"github.com/halvo/halvo/internal/panel/platform/problem"
)

// Handlers are the operations of D59. The router's access class admits only a
// root admin's session with a sudo ticket to the switch.
type Handlers struct {
	svc    *Service
	authz  *authz.Authorizer
	logger *slog.Logger
}

// NewHandlers returns the handlers.
func NewHandlers(svc *Service, a *authz.Authorizer, logger *slog.Logger) *Handlers {
	return &Handlers{svc: svc, authz: a, logger: logger}
}

var hash = regexp.MustCompile(`^[0-9a-f]{64}$`)

// GetTelemetryPreview implements GET /api/application/telemetry/preview.
func (h *Handlers) GetTelemetryPreview(w http.ResponseWriter, r *http.Request) {
	if h.refused(w, r, permissions.AdminSettingsRead) {
		return
	}
	p, err := h.svc.Preview(r.Context())
	if h.fail(w, r, err) {
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	jsonbody.Write(w, http.StatusOK, p.TelemetryPreview)
}

// EnableTelemetry implements POST /api/application/telemetry/enable.
func (h *Handlers) EnableTelemetry(w http.ResponseWriter, r *http.Request) {
	if h.refused(w, r, permissions.AdminSettingsManage) {
		return
	}
	obj, err := jsonbody.Read(r)
	if h.fail(w, r, err) {
		return
	}
	var f jsonbody.Fields
	f.Only("", obj, "preview_sha256")
	seen, ok := f.String("", obj, "preview_sha256", true)
	if ok && !hash.MatchString(seen) {
		f.Add("/preview_sha256", apierrors.ValidationFailed)
	}
	if h.fail(w, r, f.Err()) || h.fail(w, r, h.svc.Enable(r.Context(), authz.SubjectFrom(r.Context()), seen)) {
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// DisableTelemetry implements POST /api/application/telemetry/disable.
func (h *Handlers) DisableTelemetry(w http.ResponseWriter, r *http.Request) {
	if h.refused(w, r, permissions.AdminSettingsManage) || h.fail(w, r, h.svc.Disable(r.Context(), authz.SubjectFrom(r.Context()))) {
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *Handlers) refused(w http.ResponseWriter, r *http.Request, p permissions.Permission) bool {
	err := nodescope.Independent(r.Context(), h.authz, authz.SubjectFrom(r.Context()), p)
	if errors.Is(err, nodescope.ErrDenied) {
		err = problem.New(apierrors.Forbidden, "You lack the permission for this action.")
	}
	return h.fail(w, r, err)
}

func (h *Handlers) fail(w http.ResponseWriter, r *http.Request, err error) bool {
	if err != nil {
		problem.Write(w, r, h.logger, err)
	}
	return err != nil
}
