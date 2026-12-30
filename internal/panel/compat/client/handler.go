// Package client answers the routes under /api/client of Pterodactyl and
// Pelican (SPEC-0016). It calls the native services with the grants of the
// key and gives their results the upstream shape; it decides nothing about
// permissions itself (D8).
package client

import (
	"net/http"

	"github.com/halvo/halvo/internal/panel/compat/bridge"
	"github.com/halvo/halvo/internal/panel/compat/core"
)

// Handler answers the client routes, the WebSocket bridge and the links into
// the web interface.
type Handler struct {
	Unimplemented
	*core.Services
	bridge   *bridge.Bridge
	updating func() bool
}

// New returns the handler over the native services and the WebSocket bridge.
// updating reports whether the panel updates itself.
func New(services *core.Services, console *bridge.Bridge, updating func() bool) *Handler {
	return &Handler{Services: services, bridge: console, updating: updating}
}

// ServeLink answers a link of another panel into its web interface (D36) and
// reports whether it did; the web interface answers the others.
func (Unimplemented) ServeLink(http.ResponseWriter, *http.Request) bool { return false }
