// Package client answers the routes under /api/client of Pterodactyl and
// Pelican (SPEC-0016). It calls the native services with the grants of the
// key and gives their results the upstream shape; it decides nothing about
// permissions itself (D8).
package client

import (
	"context"
	"net/http"

	"github.com/halvo/halvo/gen/daemonapi"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/compat/bridge"
	"github.com/halvo/halvo/internal/panel/compat/core"
	"github.com/halvo/halvo/internal/panel/compat/datapath"
)

// Handler answers the client routes, the WebSocket bridge and the links into
// the web interface.
type Handler struct {
	Unimplemented
	*core.Services
	bridge   *bridge.Bridge
	files    nodeFiles
	updating func() bool
}

// nodeFiles is the File API of the nodes: *datapath.Client.
type nodeFiles interface {
	Do(ctx context.Context, subject authz.Subject, serverID string, call datapath.Call) (*datapath.Answer, error)
	Archive(ctx context.Context, subject authz.Subject, serverID string, call datapath.Call) (daemonapi.FileOperation, error)
}

// New returns the handler over the native services and the WebSocket bridge.
// updating reports whether the panel updates itself.
func New(services *core.Services, console *bridge.Bridge, updating func() bool) *Handler {
	return &Handler{Services: services, bridge: console, files: services.Files, updating: updating}
}

// ServeLink answers a link of another panel into its web interface (D36) and
// reports whether it did; the web interface answers the others.
func (Unimplemented) ServeLink(http.ResponseWriter, *http.Request) bool { return false }

// maxTexts bounds the patterns on one page of backups (S-07). An answer has them
// up to six times as large, and is in memory more than once while it is made.
const maxTexts = 2 << 20
