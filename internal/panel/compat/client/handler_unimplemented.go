package client

import (
	"context"

	"github.com/halvo/halvo/internal/panel/compat/core"
)

// Unimplemented answers every mapped route with 501. Handler embeds it, so a
// route is answered from the moment that Handler has a method of the same
// name.
type Unimplemented struct{}

// ListServers is C01, GET /api/client.
func (Unimplemented) ListServers(context.Context, *core.Call) (core.Reply, error) {
	return core.Reply{}, core.NotImplemented()
}

// ListPermissions is C02, GET /api/client/permissions.
func (Unimplemented) ListPermissions(context.Context, *core.Call) (core.Reply, error) {
	return core.Reply{}, core.NotImplemented()
}

// GetAccount is C03, GET /api/client/account.
func (Unimplemented) GetAccount(context.Context, *core.Call) (core.Reply, error) {
	return core.Reply{}, core.NotImplemented()
}

// ListAccountActivity is C10, GET /api/client/account/activity.
func (Unimplemented) ListAccountActivity(context.Context, *core.Call) (core.Reply, error) {
	return core.Reply{}, core.NotImplemented()
}

// GetServer is C18, GET /api/client/servers/{server}.
func (Unimplemented) GetServer(context.Context, *core.Call) (core.Reply, error) {
	return core.Reply{}, core.NotImplemented()
}

// CreateWebsocketTicket is C19, GET /api/client/servers/{server}/websocket.
func (Unimplemented) CreateWebsocketTicket(context.Context, *core.Call) (core.Reply, error) {
	return core.Reply{}, core.NotImplemented()
}

// GetResources is C20, GET /api/client/servers/{server}/resources.
func (Unimplemented) GetResources(context.Context, *core.Call) (core.Reply, error) {
	return core.Reply{}, core.NotImplemented()
}

// ListServerActivity is C21, GET /api/client/servers/{server}/activity.
func (Unimplemented) ListServerActivity(context.Context, *core.Call) (core.Reply, error) {
	return core.Reply{}, core.NotImplemented()
}

// SendCommand is C22, POST /api/client/servers/{server}/command.
func (Unimplemented) SendCommand(context.Context, *core.Call) (core.Reply, error) {
	return core.Reply{}, core.NotImplemented()
}

// SendPower is C23, POST /api/client/servers/{server}/power.
func (Unimplemented) SendPower(context.Context, *core.Call) (core.Reply, error) {
	return core.Reply{}, core.NotImplemented()
}
