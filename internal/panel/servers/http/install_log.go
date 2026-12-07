package http

import (
	"net/http"

	openapi "github.com/halvo/halvo/gen/openapi"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/platform/jsonbody"
	"github.com/halvo/halvo/internal/panel/platform/problem"
)

// CreateInstallLogToken implements POST
// /api/client/servers/{server_id}/install-log-token (admin.servers.install_log
// on the server's node; SPEC-0014 D19, D60, D66). Not recorded (D64).
func (h *Handlers) CreateInstallLogToken(w http.ResponseWriter, r *http.Request, serverID openapi.ServerID) {
	tok, err := h.svc.IssueInstallLogToken(r.Context(), authz.SubjectFrom(r.Context()), serverID)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	// The only place the install.read token leaves secret.Secret.
	jsonbody.Write(w, http.StatusOK, openapi.InstallLogToken{Token: tok.Token.Reveal(), ExpiresAt: tok.ExpiresAt.UTC(), LogUrl: tok.LogURL, SocketUrl: tok.SocketURL})
}
