package http

import (
	"net/http"

	openapi "github.com/halvo/halvo/gen/openapi"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/platform/jsonbody"
	"github.com/halvo/halvo/internal/panel/platform/problem"
)

// CreateConsoleLogToken implements POST
// /api/client/servers/{server_id}/console-log-token (server.console.read;
// TASK-0560). Not recorded.
func (h *Handlers) CreateConsoleLogToken(w http.ResponseWriter, r *http.Request, serverID openapi.ServerID) {
	tok, err := h.svc.IssueConsoleLogToken(r.Context(), authz.SubjectFrom(r.Context()), serverID)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	// The only place the console.read token leaves secret.Secret.
	jsonbody.Write(w, http.StatusOK, openapi.ConsoleLogToken{Token: tok.Token.Reveal(), ExpiresAt: tok.ExpiresAt.UTC(), LogUrl: tok.LogURL})
}
