package client

import (
	"context"

	"github.com/halvo/halvo/gen/compat"
	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/compat/core"
	"github.com/halvo/halvo/internal/panel/servers"
)

// RenameServer is C70, POST /api/client/servers/{server}/settings/rename.
func (h *Handler) RenameServer(ctx context.Context, call *core.Call) (core.Reply, error) {
	in, err := core.Decode(call, func(in compat.ServerRenameRequest) (out []core.Invalid) {
		if name, ok := in.Name.Get(); ok && !servers.ValidName(name) {
			out = append(out, invalid("name")...)
		}
		return append(out, invalidDescription(in.Description)...)
	})
	if err != nil {
		return core.Reply{}, err
	}
	if in.Description.Set {
		if err := call.Require(ctx, permissions.ServerSettingsDescription); err != nil {
			return core.Reply{}, err
		}
	}
	_, err = h.Servers.UpdateSettings(ctx, call.Subject, call.Server.ID, &in.Name.Value, given(in.Description))
	return core.Reply{}, err
}

// UpdateDescription is C71, POST /api/client/servers/{server}/settings/description.
func (h *Handler) UpdateDescription(ctx context.Context, call *core.Call) (core.Reply, error) {
	in, err := core.Decode(call, func(in compat.ServerDescriptionRequest) []core.Invalid { return invalidDescription(in.Description) })
	if err != nil || !in.Description.Set {
		return core.Reply{}, err
	}
	_, err = h.Servers.UpdateDescription(ctx, call.Subject, call.Server.ID, in.Description.Value)
	return core.Reply{}, err
}

// given is a text that a request has: null is the empty one, and nil is none.
func given(text compat.Optional[string]) *string {
	if !text.Set {
		return nil
	}
	return &text.Value
}

func invalidDescription(text compat.Optional[string]) []core.Invalid {
	if !servers.ValidDescription(text.Value) {
		return invalid("description")
	}
	return nil
}

// ReinstallServer is C72, POST /api/client/servers/{server}/settings/reinstall.
func (h *Handler) ReinstallServer(ctx context.Context, call *core.Call) (core.Reply, error) {
	_, err := h.Servers.ClientReinstall(ctx, call.Subject, call.Server.ID)
	return core.Reply{Body: compat.EmptyArray{}}, err
}

// UpdateDockerImage is C73, PUT /api/client/servers/{server}/settings/docker-image:
// one of the images of the egg, unless an administrator has set another.
func (h *Handler) UpdateDockerImage(ctx context.Context, call *core.Call) (core.Reply, error) {
	in, err := core.Decode[compat.DockerImageRequest](call)
	if err != nil {
		return core.Reply{}, err
	}
	image, _ := in.DockerImage.Get()
	err = h.Servers.UpdateClientImage(ctx, call.Subject, call.Server.ID, image)
	return core.Reply{}, core.RefuseField(err, map[string]string{"/image_label": "docker_image"})
}
