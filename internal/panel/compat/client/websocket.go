package client

import (
	"context"
	"net/http"

	"github.com/halvo/halvo/gen/compat"
	"github.com/halvo/halvo/internal/panel/compat/core"
)

// CreateWebsocketTicket is C19, GET /api/client/servers/{server}/websocket: a ticket for
// the bridge and its address (D28). The API has checked server.console.read.
func (h *Handler) CreateWebsocketTicket(ctx context.Context, call *core.Call) (core.Reply, error) {
	credentials, err := h.bridge.Issue(ctx, call.Key, call.Server.ID)
	if err != nil {
		return core.Reply{}, err
	}
	return core.Reply{Body: compat.Websocket{Data: credentials}}, nil
}

// ServeBridge answers /compat/ws/ (D28).
func (h *Handler) ServeBridge(w http.ResponseWriter, r *http.Request) { h.bridge.ServeHTTP(w, r) }
