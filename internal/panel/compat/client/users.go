package client

import (
	"context"
	"errors"
	"slices"
	"strconv"

	"github.com/halvo/halvo/gen/compat"
	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/compat/core"
	"github.com/halvo/halvo/internal/panel/compat/identity"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/panel/servers"
	"github.com/halvo/halvo/internal/shared/ids"
)

// ListSubusers is C55, GET /api/client/servers/{server}/users.
func (h *Handler) ListSubusers(ctx context.Context, call *core.Call) (core.Reply, error) {
	out, err := h.subuserList(ctx, call, call.Server.ID)
	if errors.Is(err, core.ErrWithheld) {
		err = problem.New(apierrors.ServerSuspended, "")
	}
	return core.Reply{Body: out}, err
}

// CreateSubuser is C56, POST /api/client/servers/{server}/users. As natively,
// every attempt counts against the budgets of the server and of the user, and
// every answer takes the same time, whether the address had an account or not.
func (h *Handler) CreateSubuser(ctx context.Context, call *core.Call) (core.Reply, error) {
	start := h.Clock.Now()
	server, err := h.Servers.AdmitSubuserCreate(ctx, call.Subject, call.Server.ID)
	if err != nil {
		return core.Reply{}, err
	}
	reply, err := h.createSubuser(ctx, call, server)
	if waitErr := h.Servers.WaitFloor(ctx, start, servers.SubuserFloor); waitErr != nil && err == nil {
		err = waitErr
	}
	return reply, err
}

func (h *Handler) createSubuser(ctx context.Context, call *core.Call, server servers.Server) (core.Reply, error) {
	var grants []string
	in, err := core.Decode(call, func(in compat.SubuserRequest) (refused []core.Invalid) {
		grants, refused = grantsOf(call.Dialect, in.Permissions.Value)
		return refused
	})
	if err != nil {
		return core.Reply{}, err
	}
	var created authz.Subuser
	_, err = h.Servers.CreateSubuser(ctx, call.Subject, server, servers.SubuserCreateInput{Email: in.Email.Value, Permissions: grants}, nil,
		func(s authz.Subuser) ([]byte, error) {
			created = s
			return nil, nil
		})
	switch {
	case errors.Is(err, authz.ErrSubuserExists):
		err = core.Fail(err, compat.ConditionSubuserExists, compat.ErrorValues{})
	case errors.Is(err, authz.ErrOwnerSubuser):
		err = core.Fail(err, compat.ConditionSubuserIsOwner, compat.ErrorValues{})
	default:
		err = grantsRefused(err)
	}
	return subuserReply(call, created, err)
}

// GetSubuser is C57, GET /api/client/servers/{server}/users/{user}.
func (h *Handler) GetSubuser(ctx context.Context, call *core.Call) (core.Reply, error) {
	id, err := membershipOf(call)
	if err != nil {
		return core.Reply{}, err
	}
	s, err := h.Servers.GetSubuser(ctx, call.Subject, call.Server.ID, id)
	return subuserReply(call, s, err)
}

// UpdateSubuser is C58, POST /api/client/servers/{server}/users/{user}. The
// request replaces the grants that have a name for the caller; the others are
// not in the answers either, so the client cannot know of them, and they stay
// (SPEC-0016 D33).
func (h *Handler) UpdateSubuser(ctx context.Context, call *core.Call) (core.Reply, error) {
	var grants []string
	_, err := core.Decode(call, func(in compat.SubuserUpdateRequest) (refused []core.Invalid) {
		grants, refused = grantsOf(call.Dialect, in.Permissions.Value)
		return refused
	})
	if err != nil {
		return core.Reply{}, err
	}
	id, err := membershipOf(call)
	if err != nil {
		return core.Reply{}, err
	}
	named := nativeNames(call.Dialect)
	changed, err := h.Servers.ChangeSubuser(ctx, call.Subject, call.Server.ID, id, func(present []permissions.Permission) []string {
		next := slices.Clone(grants)
		for _, p := range present {
			if !named[p] {
				next = append(next, string(p))
			}
		}
		return next
	})
	return subuserReply(call, changed, grantsRefused(err))
}

// DeleteSubuser is C59, DELETE /api/client/servers/{server}/users/{user}.
func (h *Handler) DeleteSubuser(ctx context.Context, call *core.Call) (core.Reply, error) {
	id, err := membershipOf(call)
	if err != nil {
		return core.Reply{}, err
	}
	return core.Reply{}, h.Servers.DeleteSubuser(ctx, call.Subject, call.Server.ID, id)
}

// membershipOf is the native ID behind the UUID in the path. The native
// service decides whether it is a membership of the server.
func membershipOf(call *core.Call) (string, error) {
	id, ok := identity.Native(ids.Subuser, call.Params["user"])
	if !ok {
		return "", problem.New(apierrors.NotFound, "")
	}
	return id, nil
}

func subuserReply(call *core.Call, s authz.Subuser, err error) (core.Reply, error) {
	if err != nil {
		return core.Reply{}, err
	}
	item, err := subuserItem(call.Dialect, s)
	return core.Reply{Body: item}, err
}

// grantsOf translates the names of a request. A name that the dialect does not
// have is refused: a grant that silently does nothing would look like one.
func grantsOf(d compat.Dialect, names []string) ([]string, []core.Invalid) {
	known := map[string]permissions.Permission{}
	for _, group := range compat.SubuserGroups() {
		for _, p := range group.Permissions {
			if p.Dialects.Has(d) {
				known[group.Name+"."+p.Name] = p.Native
			}
		}
	}
	var out []string
	var refused []core.Invalid
	for i, name := range names {
		native, ok := known[name]
		if !ok {
			refused = append(refused, core.Invalid{Field: "permissions." + strconv.Itoa(i), Rule: "in", Detail: "The selected permissions." + strconv.Itoa(i) + " is invalid."})
			continue
		}
		if native == "" || slices.Contains(out, string(native)) {
			continue // comes with every membership, or is there already
		}
		out = append(out, string(native))
	}
	return out, refused
}

// grantsRefused gives a validation error of the native service the fields of
// the request. Any other error, such as that of a grant which the caller does
// not have, stays what it is.
func grantsRefused(err error) error {
	if problem.CodeOf(err) != apierrors.ValidationFailed {
		return err
	}
	return core.RefuseField(err, map[string]string{"/email": "email", "/permissions": "permissions"})
}

// nativeNames are the native permissions that have a name for the clients of
// a dialect.
func nativeNames(d compat.Dialect) map[permissions.Permission]bool {
	out := map[permissions.Permission]bool{}
	for _, group := range compat.SubuserGroups() {
		for _, p := range group.Permissions {
			if p.Dialects.Has(d) {
				out[p.Native] = true
			}
		}
	}
	return out
}
