package http

import (
	"net/http"

	apierrors "github.com/halvo/halvo/gen/errors"
	openapi "github.com/halvo/halvo/gen/openapi"
	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/platform/jsonbody"
	"github.com/halvo/halvo/internal/panel/platform/problem"
)

// SendServerCommand submits one console line and returns after confirmation.
func (h *Handlers) SendServerCommand(w http.ResponseWriter, r *http.Request, serverID openapi.ServerID, params openapi.SendServerCommandParams) {
	if !h.clientFirst(w, r, serverID, permissions.ServerConsoleCommand) {
		return
	}
	if params.IdempotencyKey != nil && !validIdempotencyKey(*params.IdempotencyKey) {
		problem.Write(w, r, h.logger, problem.Validation(problem.Field("/Idempotency-Key", apierrors.ValidationFailed)))
		return
	}
	obj, err := jsonbody.Read(r)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	var fields jsonbody.Fields
	fields.Only("", obj, "line")
	line, _ := fields.String("", obj, "line", true)
	if err := fields.Err(); err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	if err := h.svc.SendConsole(r.Context(), authz.SubjectFrom(r.Context()), serverID, line, params.IdempotencyKey); err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusNoContent)
}
