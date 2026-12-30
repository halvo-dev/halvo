package client

import (
	"context"

	"github.com/halvo/halvo/gen/compat"
	"github.com/halvo/halvo/internal/panel/compat/core"
)

// SendPower is C23, POST /api/client/servers/{server}/power. The names of the
// signals are those of the native actions.
func (h *Handler) SendPower(ctx context.Context, call *core.Call) (core.Reply, error) {
	in, err := core.Decode[compat.PowerRequest](call)
	if err != nil {
		return core.Reply{}, err
	}
	signal, _ := in.Signal.Get()
	_, err = h.Servers.Power(ctx, call.Subject, call.Server.ID, signal)
	return core.Reply{}, err
}

// SendCommand is C22, POST /api/client/servers/{server}/command. It answers
// when the node has written the line.
func (h *Handler) SendCommand(ctx context.Context, call *core.Call) (core.Reply, error) {
	in, err := core.Decode[compat.CommandRequest](call)
	if err != nil {
		return core.Reply{}, err
	}
	line, _ := in.Command.Get()
	err = h.Servers.SendConsole(ctx, call.Subject, call.Server.ID, line, nil)
	return core.Reply{}, core.RefuseField(err, map[string]string{"/line": "command"})
}
