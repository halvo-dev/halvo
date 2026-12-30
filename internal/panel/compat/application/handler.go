// Package application answers the routes under /api/application of
// Pterodactyl and Pelican (SPEC-0016). It calls the native services with the
// grants of the key and gives their results the upstream shape; it decides
// nothing about permissions itself (D8).
package application

import "github.com/halvo/halvo/internal/panel/compat/core"

// Handler answers the application routes.
type Handler struct {
	Unimplemented
	*core.Services
}

// New returns the handler over the native services.
func New(services *core.Services) *Handler { return &Handler{Services: services} }
