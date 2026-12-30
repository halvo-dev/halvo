// Package client answers the routes under /api/client of Pterodactyl and
// Pelican (SPEC-0016). It calls the native services with the grants of the
// key and gives their results the upstream shape; it decides nothing about
// permissions itself (D8).
package client

import (
	"net/http"

	"github.com/halvo/halvo/internal/panel/compat/core"
)

// Handler answers the client routes, the WebSocket bridge and the links into
// the web interface.
type Handler struct {
	Unimplemented
	*core.Services
}

// New returns the handler over the native services.
func New(services *core.Services) *Handler { return &Handler{Services: services} }

// ServeBridge answers /compat/ws/ (D28).
func (Unimplemented) ServeBridge(w http.ResponseWriter, r *http.Request) { http.NotFound(w, r) }

// ServeLink answers a link of another panel into its web interface (D36) and
// reports whether it did; the web interface answers the others.
func (Unimplemented) ServeLink(http.ResponseWriter, *http.Request) bool { return false }
