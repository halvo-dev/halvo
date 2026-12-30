// Package http holds the SPEC-0010 admin HTTP handlers (users, health, logs,
// dashboard, branding and, in spec0010_roles_stubs.go, roles).
//
// TASK-0090 contracts them as stubs: every stub answers 501 not_implemented
// without reading the body or touching a service (SPEC-0010 D23, D48, as
// SPEC-0006 D58); the owning task replaces its stubs here and removes them
// from spec0010StubbedOperations in internal/panel/httpapi/matrix_test.go.
package http

import (
	"log/slog"
	"net/http"

	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/internal/panel/admin"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/panel/platform/upload"
)

// Handlers implements the SPEC-0010 admin operations of openapi.ServerInterface.
type Handlers struct {
	logger *slog.Logger
	// TASK-0091: the role writer (WithRoles).
	rolesSvc *authz.Roles
	// TASK-0092: the admin user management, the branding images, the
	// authorizer of the branding routes and the reader of their uploads
	// (WithUsers, WithBranding).
	users    *admin.Users
	branding *admin.Branding
	authz    *authz.Authorizer
	uploads  *upload.Reader
}

// New returns the admin handlers; a nil logger uses slog.Default.
func New(logger *slog.Logger) *Handlers {
	if logger == nil {
		logger = slog.Default()
	}
	return &Handlers{logger: logger}
}

func (h *Handlers) spec0010Unavailable(w http.ResponseWriter, r *http.Request) {
	problem.Write(w, r, h.logger, problem.New(apierrors.NotImplemented, "This feature is not implemented yet."))
}
