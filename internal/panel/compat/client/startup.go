package client

import (
	"context"
	"errors"
	"slices"

	"github.com/halvo/halvo/gen/compat"
	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/compat/core"
	"github.com/halvo/halvo/internal/panel/eggs/export"
	"github.com/halvo/halvo/internal/panel/eggs/format"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/panel/servers"
	"github.com/halvo/halvo/internal/shared/secret"
)

// GetStartup is C68, GET /api/client/servers/{server}/startup. The variables
// that the users of a server do not see are absent, and their values in the
// start command are hidden.
func (h *Handler) GetStartup(ctx context.Context, call *core.Call) (core.Reply, error) {
	images, err := h.Servers.ClientImages(ctx, call.Subject, call.Server.ID)
	if err != nil {
		return core.Reply{}, err
	}
	startup, raw, err := h.startupOf(ctx, call)
	if err != nil {
		return core.Reply{}, err
	}
	// In the order of the egg in both dialects: Pelican sorts by name only where
	// the variables are part of a server.
	variables, err := variableList(compat.Pterodactyl, startup)
	if err != nil {
		return core.Reply{}, err
	}
	out := compat.ClientStartup{Data: variables.Data, Meta: compat.StartupListMeta{
		StartupCommand: startup.Invocation, RawStartupCommand: raw, DockerImages: make(map[string]string, len(images)),
	}}
	for _, image := range images {
		out.Meta.DockerImages[image.Label] = image.Ref
	}
	return core.Reply{Body: out}, nil
}

// startupOf is what the key sees of the startup of the server, and the start
// command with its placeholders. It needs server.startup.read.
func (h *Handler) startupOf(ctx context.Context, call *core.Call) (startup servers.ClientStartup, raw string, err error) {
	view, err := h.Servers.GetStartup(ctx, call.Subject, call.Server.ID)
	if err != nil {
		return startup, "", err
	}
	startup, err = h.clientStartup(ctx, call)
	return startup, export.StartupText(view.StartupArgv), err
}

func (h *Handler) clientStartup(ctx context.Context, call *core.Call) (servers.ClientStartup, error) {
	// The state after a change, not that at the start of the request.
	list, err := h.Servers.GetMany(ctx, call.Subject, []string{call.Server.ID})
	if err != nil {
		return servers.ClientStartup{}, err
	}
	startups, err := h.Servers.ClientStartups(ctx, call.Subject, list)
	if err != nil {
		return servers.ClientStartup{}, err
	}
	startup, ok := startups[call.Server.ID]
	if !ok {
		return servers.ClientStartup{}, problem.New(apierrors.NotFound, "")
	}
	return startup, nil
}

// UpdateStartupVariable is C69, PUT /api/client/servers/{server}/startup/variable.
func (h *Handler) UpdateStartupVariable(ctx context.Context, call *core.Call) (core.Reply, error) {
	in, err := core.Decode(call, func(in compat.StartupVariableRequest) []core.Invalid {
		if value, ok := in.Value.Get(); ok && !format.ValidValueText(value) {
			return invalid("value")
		}
		return nil
	})
	if err != nil {
		return core.Reply{}, err
	}
	name, _ := in.Key.Get()
	value, _ := in.Value.Get() // null is the empty value
	if err := h.Servers.AdmitClientStartup(ctx, call.Subject, call.Server.ID, false); err != nil {
		return core.Reply{}, err
	}
	pointer := "/variables/" + name
	_, err = h.Servers.UpdateClientStartup(ctx, call.Subject, call.Server.ID, servers.ClientStartupInput{Variables: map[string]secret.Secret{name: secret.New(value)}})
	if problem.CodeOf(err) == apierrors.Forbidden && names(err, pointer) {
		return core.Reply{}, core.Fail(err, compat.ConditionVariableNotEditable, compat.ErrorValues{})
	}
	if err != nil {
		return core.Reply{}, core.RefuseField(err, map[string]string{pointer: "value"})
	}
	return h.changedVariable(ctx, call, name, value)
}

// changedVariable is the answer with a variable that the key has just set. A
// subuser may set variables without server.startup.read. Natively nobody sees
// their names and texts then, so the answer has only what the request said.
func (h *Handler) changedVariable(ctx context.Context, call *core.Call, name, value string) (core.Reply, error) {
	out := compat.ClientStartupVariable{Attributes: compat.ClientEggVariable{Name: name, EnvVariable: name, ServerValue: value, IsEditable: true}}
	switch err := call.Require(ctx, permissions.ServerStartupRead); {
	case problem.CodeOf(err) == apierrors.Forbidden:
		return core.Reply{Body: out}, nil
	case err != nil:
		return core.Reply{}, err
	}
	startup, raw, err := h.startupOf(ctx, call)
	if err != nil {
		return core.Reply{}, err
	}
	variables, err := variableList(call.Dialect, startup)
	if err != nil {
		return core.Reply{}, err
	}
	for _, v := range variables.Data {
		if v.Attributes.EnvVariable == name {
			out.Attributes = v.Attributes
		}
	}
	out.Meta = compat.StartupVariableMeta{StartupCommand: startup.Invocation, RawStartupCommand: raw}
	return core.Reply{Body: out}, nil
}

// names reports whether a refusal of a native service has a field.
func names(err error, pointer string) bool {
	var p *problem.Error
	return errors.As(err, &p) && slices.ContainsFunc(p.Fields, func(f problem.FieldError) bool { return f.Pointer == pointer })
}
