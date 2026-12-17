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

func (s *wowStubs) notImplemented(w http.ResponseWriter, r *http.Request) {
	problem.Write(w, r, s.logger, problem.New(apierrors.NotImplemented, "This operation is not implemented."))
}

func (s *wowStubs) CreateConsoleLogToken(w http.ResponseWriter, r *http.Request, _ openapi.ServerID) {
	s.notImplemented(w, r)
}

func (s *wowStubs) SendServerCommand(w http.ResponseWriter, r *http.Request, _ openapi.ServerID, _ openapi.SendServerCommandParams) {
	s.notImplemented(w, r)
}

func (s *wowStubs) GetServerResources(w http.ResponseWriter, r *http.Request, _ openapi.ServerID) {
	s.notImplemented(w, r)
}

func (s *wowStubs) ListPermissions(w http.ResponseWriter, r *http.Request) {
	s.notImplemented(w, r)
}

func (s *wowStubs) GetSubuser(w http.ResponseWriter, r *http.Request, _ openapi.ServerID, _ openapi.SubuserID) {
	s.notImplemented(w, r)
}

func (s *wowStubs) ListAdminWebhookEvents(w http.ResponseWriter, r *http.Request) {
	s.notImplemented(w, r)
}

func (s *wowStubs) ListServerWebhookEvents(w http.ResponseWriter, r *http.Request, _ openapi.ServerID) {
	s.notImplemented(w, r)
}

func (s *wowStubs) GetDatabase(w http.ResponseWriter, r *http.Request, _ openapi.ServerID, _ openapi.DatabaseID) {
	s.notImplemented(w, r)
}

func (s *wowStubs) UpdateServerDescription(w http.ResponseWriter, r *http.Request, _ openapi.ServerID) {
	s.notImplemented(w, r)
}

func (s *wowStubs) GetAccountConsoleFont(w http.ResponseWriter, r *http.Request) {
	s.notImplemented(w, r)
}

func (s *wowStubs) UploadAccountConsoleFont(w http.ResponseWriter, r *http.Request) {
	s.notImplemented(w, r)
}

func (s *wowStubs) DeleteAccountConsoleFont(w http.ResponseWriter, r *http.Request) {
	s.notImplemented(w, r)
}

func (s *wowStubs) BulkUpdateNodeAllocationIP(w http.ResponseWriter, r *http.Request, _ openapi.NodeID) {
	s.notImplemented(w, r)
}

func (s *wowStubs) DeleteAdminUserApiKey(w http.ResponseWriter, r *http.Request, _ openapi.AdminUserID, _ openapi.ApiKeyID) {
	s.notImplemented(w, r)
}

func (s *wowStubs) DeleteAdminUserSshKey(w http.ResponseWriter, r *http.Request, _ openapi.AdminUserID, _ openapi.SshKeyID) {
	s.notImplemented(w, r)
}

func (s *wowStubs) DeleteAllServerBackups(w http.ResponseWriter, r *http.Request, _ openapi.ServerID) {
	s.notImplemented(w, r)
}

func (s *wowStubs) ExportSchedule(w http.ResponseWriter, r *http.Request, _ openapi.ServerID, _ openapi.ScheduleID) {
	s.notImplemented(w, r)
}

func (s *wowStubs) GetAdminServerByExternalID(w http.ResponseWriter, r *http.Request, _ string) {
	s.notImplemented(w, r)
}

func (s *wowStubs) GetAdminUserByExternalID(w http.ResponseWriter, r *http.Request, _ string) {
	s.notImplemented(w, r)
}

func (s *wowStubs) ImportSchedule(w http.ResponseWriter, r *http.Request, _ openapi.ServerID) {
	s.notImplemented(w, r)
}

func (s *wowStubs) ListAdminUserApiKeys(w http.ResponseWriter, r *http.Request, _ openapi.AdminUserID, _ openapi.ListAdminUserApiKeysParams) {
	s.notImplemented(w, r)
}

func (s *wowStubs) ListAdminUserSshKeys(w http.ResponseWriter, r *http.Request, _ openapi.AdminUserID) {
	s.notImplemented(w, r)
}

func (s *wowStubs) ListDatabaseHostDatabases(w http.ResponseWriter, r *http.Request, _ openapi.DatabaseHostID, _ openapi.ListDatabaseHostDatabasesParams) {
	s.notImplemented(w, r)
}

func (s *wowStubs) ListDeployableNodes(w http.ResponseWriter, r *http.Request, _ openapi.ListDeployableNodesParams) {
	s.notImplemented(w, r)
}

func (s *wowStubs) SendAdminUserPasswordReset(w http.ResponseWriter, r *http.Request, _ openapi.AdminUserID) {
	s.notImplemented(w, r)
}

func (s *wowStubs) SendNodePowerAction(w http.ResponseWriter, r *http.Request, _ openapi.NodeID) {
	s.notImplemented(w, r)
}

func (s *wowStubs) SetAdminUserServersSuspension(w http.ResponseWriter, r *http.Request, _ openapi.AdminUserID) {
	s.notImplemented(w, r)
}

func (s *wowStubs) UnlinkAdminUserIdentity(w http.ResponseWriter, r *http.Request, _ openapi.AdminUserID, _ openapi.IdentityProviderID) {
	s.notImplemented(w, r)
}

func (s *wowStubs) UpdateAdminUserPreferences(w http.ResponseWriter, r *http.Request, _ openapi.AdminUserID) {
	s.notImplemented(w, r)
}
