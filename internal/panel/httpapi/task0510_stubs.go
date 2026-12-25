package httpapi

import (
	"net/http"

	openapi "github.com/halvo/halvo/gen/openapi"
)

// TASK-0510 contract stubs: egg export, duplicate, bulk update and icons
// answer 501 not_implemented until their owner tasks implement them
// (SPEC-0015 D40 precedent). The router's permission and access checks run
// before these handlers.

func (s *wowStubs) ExportEgg(w http.ResponseWriter, r *http.Request, _ openapi.EggID, _ openapi.ExportEggParams) {
	s.notImplemented(w, r)
}

func (s *wowStubs) GetEggExportReport(w http.ResponseWriter, r *http.Request, _ openapi.EggID, _ openapi.GetEggExportReportParams) {
	s.notImplemented(w, r)
}

func (s *wowStubs) DuplicateEgg(w http.ResponseWriter, r *http.Request, _ openapi.EggID) {
	s.notImplemented(w, r)
}

func (s *wowStubs) ApplyEggUpdates(w http.ResponseWriter, r *http.Request) {
	s.notImplemented(w, r)
}

func (s *wowStubs) GetEggIcon(w http.ResponseWriter, r *http.Request, _ openapi.EggID) {
	s.notImplemented(w, r)
}

func (s *wowStubs) UploadEggIcon(w http.ResponseWriter, r *http.Request, _ openapi.EggID) {
	s.notImplemented(w, r)
}

func (s *wowStubs) DeleteEggIcon(w http.ResponseWriter, r *http.Request, _ openapi.EggID) {
	s.notImplemented(w, r)
}

func (s *wowStubs) FetchEggIcon(w http.ResponseWriter, r *http.Request, _ openapi.EggID) {
	s.notImplemented(w, r)
}

func (s *wowStubs) GetServerIcon(w http.ResponseWriter, r *http.Request, _ openapi.ServerID) {
	s.notImplemented(w, r)
}

func (s *wowStubs) UploadServerIcon(w http.ResponseWriter, r *http.Request, _ openapi.ServerID) {
	s.notImplemented(w, r)
}

func (s *wowStubs) DeleteServerIcon(w http.ResponseWriter, r *http.Request, _ openapi.ServerID) {
	s.notImplemented(w, r)
}

func (s *wowStubs) FetchServerIcon(w http.ResponseWriter, r *http.Request, _ openapi.ServerID) {
	s.notImplemented(w, r)
}
