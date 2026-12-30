package client

import (
	"context"
	"slices"
	"strings"

	"github.com/halvo/halvo/gen/compat"
	"github.com/halvo/halvo/internal/panel/compat/core"
	"github.com/halvo/halvo/internal/panel/compat/identity"
	"github.com/halvo/halvo/internal/panel/servers"
)

// GetServer is C18, GET /api/client/servers/{server}: the only route of a
// server that answers in each of its states.
func (h *Handler) GetServer(ctx context.Context, call *core.Call) (core.Reply, error) {
	items, err := h.serverItems(ctx, call, []servers.Server{*call.Server})
	if err != nil {
		return core.Reply{}, err
	}
	names, err := h.userPermissions(ctx, call)
	if err != nil {
		return core.Reply{}, err
	}
	return core.Reply{Body: compat.ClientServerDetails{
		Attributes: items[0].Attributes,
		Meta:       compat.ServerMeta{IsServerOwner: isOwner(call, *call.Server), UserPermissions: names},
	}}, nil
}

// The values of type in the list of servers.
const (
	typeOwner    = "owner"     // the servers of the user
	typeAdmin    = "admin"     // the servers that a root admin has no part in
	typeAdminAll = "admin-all" // every server, for a root admin
)

// nativePage is how many servers one read of the list brings.
const nativePage = 500

// ListServers is C01, GET /api/client: the servers of the user and those
// shared with them. type and the filters only ever take servers away from
// what the key may see; the servers of others are for root admins, and for
// everybody else a list of them is empty.
func (h *Handler) ListServers(ctx context.Context, call *core.Call) (core.Reply, error) {
	list, err := h.selected(ctx, call)
	if err != nil {
		return core.Reply{}, err
	}
	numbers, err := h.Identity.Assign(ctx, identity.Server, serverIDs(list)...)
	if err != nil {
		return core.Reply{}, err
	}
	list = slices.DeleteFunc(list, func(s servers.Server) bool { return !matches(call, s, numbers[s.ID].Short) })
	page, meta, err := core.Paginate(ctx, call, list, func(s servers.Server) int64 { return numbers[s.ID].Number }, nil)
	if err != nil {
		return core.Reply{}, err
	}
	// The rows of the list have only what the filters need.
	full, err := h.Servers.GetMany(ctx, call.Subject, serverIDs(page))
	if err != nil {
		return core.Reply{}, err
	}
	items, err := h.serverItems(ctx, call, full)
	if err != nil {
		return core.Reply{}, err
	}
	return core.Reply{Body: compat.ClientServerPage{Data: items, Meta: meta}}, nil
}

// selected are the servers of the type that the request asks for.
func (h *Handler) selected(ctx context.Context, call *core.Call) ([]servers.Server, error) {
	kind, _ := call.Query.Text("type")
	others := kind == typeAdmin || kind == typeAdminAll
	if others && !call.Key.User.RootAdmin {
		return nil, nil
	}
	mine, err := core.Walk(ctx, func(ctx context.Context, after string) ([]servers.Server, string, error) {
		return h.Servers.ListStates(ctx, call.Subject, after, nativePage)
	})
	if err != nil {
		return nil, err
	}
	if !others {
		if kind == typeOwner {
			mine = slices.DeleteFunc(mine, func(s servers.Server) bool { return !isOwner(call, s) })
		}
		return mine, nil
	}
	every, err := core.Walk(ctx, func(ctx context.Context, after string) ([]servers.Server, string, error) {
		return h.Servers.ListEveryState(ctx, call.Subject, after, nativePage)
	})
	if err != nil || kind == typeAdminAll {
		return every, err
	}
	part := make(map[string]bool, len(mine))
	for _, s := range mine {
		part[s.ID] = true
	}
	return slices.DeleteFunc(every, func(s servers.Server) bool { return part[s.ID] }), nil
}

func serverIDs(list []servers.Server) []string {
	out := make([]string, len(list))
	for i, s := range list {
		out[i] = s.ID
	}
	return out
}

func isOwner(call *core.Call, s servers.Server) bool { return s.OwnerID == call.Key.User.ID }

// matches reports whether a server passes every filter of the request: one of
// the texts of a filter is in the field, in upper or lower case. filter[*]
// looks for them in the name and the identifiers.
func matches(call *core.Call, s servers.Server, short string) bool {
	uuid, _ := identity.UUID(s.ID)
	fields := map[string][]string{
		"uuid": {uuid, short}, "name": {s.Name}, "description": {s.Description}, "*": {s.Name, uuid, short},
	}
	for name, texts := range call.Query.Filters {
		found := slices.ContainsFunc(fields[name], func(value string) bool { return containsAny(value, texts) }) ||
			(name == "external_id" || name == "*") && hasExternalID(call, s, texts)
		if !found {
			return false
		}
	}
	return true
}

// hasExternalID reports whether a server is found by its external ID. Natively
// only admins see it, so only they search in it. The owner finds a server by
// the whole ID, as the billing systems need, and cannot guess it a letter at a
// time; a subuser does not even learn whether a server has it.
func hasExternalID(call *core.Call, s servers.Server, texts []string) bool {
	switch {
	case s.ExternalID == nil:
		return false
	case call.Key.User.RootAdmin:
		return containsAny(*s.ExternalID, texts)
	}
	return isOwner(call, s) && slices.Contains(texts, *s.ExternalID)
}

func containsAny(value string, texts []string) bool {
	value = strings.ToLower(value)
	return slices.ContainsFunc(texts, func(text string) bool { return strings.Contains(value, strings.ToLower(text)) })
}
