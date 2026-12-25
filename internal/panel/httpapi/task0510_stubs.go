package httpapi

import (
	"net/http"

	openapi "github.com/halvo/halvo/gen/openapi"
)

// TASK-0510 contract stubs: egg bulk update and icons
// answer 501 not_implemented until their owner tasks implement them
// (SPEC-0015 D40 precedent). Only the router's session and account checks run
// before these handlers; the permission is checked by the handler of the
// implementing task.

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
