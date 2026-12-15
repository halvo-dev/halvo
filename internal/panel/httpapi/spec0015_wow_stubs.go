package httpapi

import (
	"log/slog"
	"net/http"

	apierrors "github.com/halvo/halvo/gen/errors"
	openapi "github.com/halvo/halvo/gen/openapi"
	"github.com/halvo/halvo/internal/panel/platform/problem"
)

// wowStubs hosts fail-closed contract routes until their owner tasks implement them.
type wowStubs struct {
	logger *slog.Logger
}

func (s *wowStubs) waveOneNotImplemented(w http.ResponseWriter, r *http.Request) {
	problem.Write(w, r, s.logger, problem.New(apierrors.NotImplemented, "This operation is not implemented."))
}

func (s *wowStubs) CreateConsoleLogToken(w http.ResponseWriter, r *http.Request, _ openapi.ServerID) {
	s.waveOneNotImplemented(w, r)
}

func (s *wowStubs) SendServerCommand(w http.ResponseWriter, r *http.Request, _ openapi.ServerID, _ openapi.SendServerCommandParams) {
	s.waveOneNotImplemented(w, r)
}

func (s *wowStubs) GetServerResources(w http.ResponseWriter, r *http.Request, _ openapi.ServerID) {
	s.waveOneNotImplemented(w, r)
}

func (s *wowStubs) ListPermissions(w http.ResponseWriter, r *http.Request) {
	s.waveOneNotImplemented(w, r)
}

func (s *wowStubs) GetSubuser(w http.ResponseWriter, r *http.Request, _ openapi.ServerID, _ openapi.SubuserID) {
	s.waveOneNotImplemented(w, r)
}

func (s *wowStubs) ListAdminWebhookEvents(w http.ResponseWriter, r *http.Request) {
	s.waveOneNotImplemented(w, r)
}

func (s *wowStubs) ListServerWebhookEvents(w http.ResponseWriter, r *http.Request, _ openapi.ServerID) {
	s.waveOneNotImplemented(w, r)
}

func (s *wowStubs) GetDatabase(w http.ResponseWriter, r *http.Request, _ openapi.ServerID, _ openapi.DatabaseID) {
	s.waveOneNotImplemented(w, r)
}

func (s *wowStubs) UpdateServerDescription(w http.ResponseWriter, r *http.Request, _ openapi.ServerID) {
	s.waveOneNotImplemented(w, r)
}

func (s *wowStubs) GetAccountConsoleFont(w http.ResponseWriter, r *http.Request) {
	s.waveOneNotImplemented(w, r)
}

func (s *wowStubs) UploadAccountConsoleFont(w http.ResponseWriter, r *http.Request) {
	s.waveOneNotImplemented(w, r)
}

func (s *wowStubs) DeleteAccountConsoleFont(w http.ResponseWriter, r *http.Request) {
	s.waveOneNotImplemented(w, r)
}
