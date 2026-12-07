// Package http holds the panel platform's HTTP handlers of SPEC-0012: the
// update operations (TASK-0114), the setup wizard, the egg index and the mail
// delivery status (TASK-0116).
//
// TASK-0111 contracted them as stubs (SPEC-0012 D27); every stub is replaced:
// TASK-0114's update operations are in updates.go, TASK-0116's in
// setup_handlers.go and eggindex_handlers.go. A handler without its service
// still answers 501 not_implemented (spec0012Unavailable).
package http

import (
	"log/slog"
	"net/http"

	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/internal/panel/platform/problem"
)

// Handlers implements the SPEC-0012 operations of openapi.ServerInterface.
type Handlers struct {
	logger *slog.Logger
	// TASK-0116: the setup wizard, the egg index and the mail delivery
	// status (setup_handlers.go, eggindex_handlers.go, mailstatus.go).
	task0116
	// updates serves the TASK-0114 operations (updates.go); nil answers
	// them 501 like a stub.
	updates *Updates
}

// New returns the platform handlers; a nil logger uses slog.Default.
func New(logger *slog.Logger) *Handlers {
	if logger == nil {
		logger = slog.Default()
	}
	return &Handlers{logger: logger}
}

func (h *Handlers) spec0012Unavailable(w http.ResponseWriter, r *http.Request) {
	problem.Write(w, r, h.logger, problem.New(apierrors.NotImplemented, "This feature is not implemented yet."))
}
