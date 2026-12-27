package httpapi

import (
	"net/http"

	openapi "github.com/halvo/halvo/gen/openapi"
)

// TASK-0512 contract stubs answer 501 not_implemented until their owner tasks
// implement them (SPEC-0015 D40 precedent). Only the router's session, access
// class (sudo and root session) and account checks run before them; the
// handlers of the owner tasks check the operation's permission, and for the
// node operations the node.

// Uploads and telemetry (SPEC-0010 D57 to D60): TASK-0543. A stub reads and
// sends nothing.

func (s *wowStubs) GetPanelLogUploadPreview(w http.ResponseWriter, r *http.Request, _ openapi.LogDate, _ openapi.GetPanelLogUploadPreviewParams) {
	s.notImplemented(w, r)
}

func (s *wowStubs) UploadPanelLog(w http.ResponseWriter, r *http.Request, _ openapi.LogDate, _ openapi.UploadPanelLogParams) {
	s.notImplemented(w, r)
}

func (s *wowStubs) GetNodeDiagnosticsUploadPreview(w http.ResponseWriter, r *http.Request, _ openapi.NodeID) {
	s.notImplemented(w, r)
}

func (s *wowStubs) UploadNodeDiagnostics(w http.ResponseWriter, r *http.Request, _ openapi.NodeID) {
	s.notImplemented(w, r)
}

func (s *wowStubs) GetTelemetryPreview(w http.ResponseWriter, r *http.Request) {
	s.notImplemented(w, r)
}

func (s *wowStubs) EnableTelemetry(w http.ResponseWriter, r *http.Request) {
	s.notImplemented(w, r)
}

func (s *wowStubs) DisableTelemetry(w http.ResponseWriter, r *http.Request) {
	s.notImplemented(w, r)
}
