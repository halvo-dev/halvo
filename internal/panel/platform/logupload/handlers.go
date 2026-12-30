package logupload

import (
	"errors"
	"log/slog"
	"net/http"
	"regexp"

	apierrors "github.com/halvo/halvo/gen/errors"
	openapi "github.com/halvo/halvo/gen/openapi"
	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/admin/logs"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/platform/jsonbody"
	"github.com/halvo/halvo/internal/panel/platform/nodescope"
	"github.com/halvo/halvo/internal/panel/platform/problem"
)

// Handlers are the operations of D57 and D58. The router's access class refuses
// API keys for the uploads and asks for sudo.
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

// GetPanelLogUploadPreview implements GET .../logs/{date}/upload-preview.
func (h *Handlers) GetPanelLogUploadPreview(w http.ResponseWriter, r *http.Request, date openapi.LogDate, params openapi.GetPanelLogUploadPreviewParams) {
	day, level, ok := h.log(w, r, date, params.Level)
	if !ok {
		return
	}
	text, err := h.svc.Log(r.Context(), day, level)
	h.preview(w, r, text, err)
}

// UploadPanelLog implements POST .../logs/{date}/upload.
func (h *Handlers) UploadPanelLog(w http.ResponseWriter, r *http.Request, date openapi.LogDate, params openapi.UploadPanelLogParams) {
	day, level, ok := h.log(w, r, date, params.Level)
	if !ok {
		return
	}
	u, err := uploadRequest(r)
	if h.fail(w, r, err) {
		return
	}
	share, err := h.svc.UploadLog(r.Context(), authz.SubjectFrom(r.Context()), day, level, u)
	h.uploaded(w, r, share, err)
}

// GetNodeDiagnosticsUploadPreview implements GET
// .../nodes/{node_id}/diagnostics/upload-preview.
func (h *Handlers) GetNodeDiagnosticsUploadPreview(w http.ResponseWriter, r *http.Request, nodeID openapi.NodeID) {
	if h.fail(w, r, nodescope.CheckNode(r.Context(), h.authz, authz.SubjectFrom(r.Context()), permissions.AdminNodesManage, nodeID)) {
		return
	}
	text, err := h.svc.Diagnostics(r.Context(), nodeID)
	h.preview(w, r, text, err)
}

// UploadNodeDiagnostics implements POST
// .../nodes/{node_id}/diagnostics/upload.
func (h *Handlers) UploadNodeDiagnostics(w http.ResponseWriter, r *http.Request, nodeID openapi.NodeID) {
	sub := authz.SubjectFrom(r.Context())
	if h.fail(w, r, nodescope.CheckNode(r.Context(), h.authz, sub, permissions.AdminNodesManage, nodeID)) {
		return
	}
	u, err := uploadRequest(r)
	if h.fail(w, r, err) {
		return
	}
	share, err := h.svc.UploadDiagnostics(r.Context(), sub, nodeID, u)
	h.uploaded(w, r, share, err)
}

// log decides admin.logs.read and reads the selection of the two log
// operations.
func (h *Handlers) log(w http.ResponseWriter, r *http.Request, date openapi.LogDate, wanted *openapi.PanelLogLevel) (logs.Date, logs.Level, bool) {
	if h.fail(w, r, nodescope.Independent(r.Context(), h.authz, authz.SubjectFrom(r.Context()), permissions.AdminLogsRead)) {
		return logs.Date{}, 0, false
	}
	day, err := logs.ParseDate(date.Format(logs.DateLayout))
	if h.fail(w, r, err) {
		return logs.Date{}, 0, false
	}
	level := logs.LevelDebug
	if wanted != nil {
		var ok bool
		if level, ok = logs.ParseLevel(string(*wanted)); !ok {
			h.fail(w, r, problem.Validation(problem.Field("/level", apierrors.ValidationFailed)))
			return logs.Date{}, 0, false
		}
	}
	return day, level, true
}

func uploadRequest(r *http.Request) (Upload, error) {
	obj, err := jsonbody.Read(r)
	if err != nil {
		return Upload{}, err
	}
	var f jsonbody.Fields
	f.Only("", obj, "content_sha256", "expires")
	u := Upload{Expires: string(openapi.UploadExpiresTwoWeeks)}
	if s, ok := f.String("", obj, "content_sha256", true); ok {
		if u.SHA256 = s; !hash.MatchString(s) {
			f.Add("/content_sha256", apierrors.ValidationFailed)
		}
	}
	if s, ok := f.String("", obj, "expires", false); ok {
		if u.Expires = s; !openapi.UploadRequestExpires(s).Valid() {
			f.Add("/expires", apierrors.ValidationFailed)
		}
	}
	return u, f.Err()
}

func (h *Handlers) preview(w http.ResponseWriter, r *http.Request, t Text, err error) {
	if h.fail(w, r, err) {
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	jsonbody.Write(w, http.StatusOK, openapi.UploadPreview{Content: t.Content, Lines: t.Lines, Bytes: len(t.Content), Sha256: t.SHA256})
}

func (h *Handlers) uploaded(w http.ResponseWriter, r *http.Request, share string, err error) {
	if h.fail(w, r, err) {
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	jsonbody.Write(w, http.StatusOK, openapi.UploadResult{Url: share})
}

func (h *Handlers) fail(w http.ResponseWriter, r *http.Request, err error) bool {
	switch {
	case err == nil:
		return false
	case errors.Is(err, nodescope.ErrOtherNode):
		err = problem.New(apierrors.NotFound, "")
	case errors.Is(err, nodescope.ErrDenied):
		err = problem.New(apierrors.Forbidden, "You lack the permission for this action.")
	case errors.Is(err, logs.ErrInvalidDate):
		err = problem.Validation(problem.Field("/date", apierrors.ValidationFailed))
	case errors.Is(err, logs.ErrNotFound):
		err = problem.New(apierrors.LogsNotFound, "There are no panel logs for this day.")
	}
	problem.Write(w, r, h.logger, err)
	return true
}
