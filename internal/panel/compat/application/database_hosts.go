package application

import (
	"context"
	"math"
	"strconv"

	"github.com/halvo/halvo/gen/compat"
	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/internal/panel/compat/core"
	"github.com/halvo/halvo/internal/panel/compat/identity"
	"github.com/halvo/halvo/internal/panel/databases"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/shared/secret"
)

// ListDatabaseHosts is A53.
func (h *Handler) ListDatabaseHosts(ctx context.Context, call *core.Call) (core.Reply, error) {
	all, err := core.Walk(ctx, func(ctx context.Context, cursor string) ([]databases.Host, string, error) {
		page, err := h.Databases.ListHosts(ctx, call.Subject, cursor, nativePage)
		if err != nil || len(page) < nativePage {
			return page, "", err
		}
		return page, page[len(page)-1].ID, nil
	})
	if err != nil {
		return core.Reply{}, err
	}
	hosts := make(map[string]databases.Host, len(all))
	for _, host := range all {
		hosts[host.ID] = host
	}
	numbers, err := h.Identity.Assign(ctx, identity.DatabaseHost, keys(hosts)...)
	if err != nil {
		return core.Reply{}, err
	}
	page, meta, err := core.Paginate(ctx, call, keys(hosts), func(id string) int64 { return numbers[id].Number }, nil)
	if err != nil {
		return core.Reply{}, err
	}
	list := make([]databases.Host, len(page))
	for i, id := range page {
		list[i] = hosts[id]
	}
	items, err := h.hostItems(ctx, call, call.Query.Include, list)
	if err != nil {
		return core.Reply{}, err
	}
	return core.Reply{Body: compat.ApplicationDatabaseHostPage{Data: inOrder(items, page), Meta: meta}}, nil
}

// GetDatabaseHost is A54.
func (h *Handler) GetDatabaseHost(ctx context.Context, call *core.Call) (core.Reply, error) {
	id, err := h.nativeID(ctx, call, identity.DatabaseHost, "host")
	if err != nil {
		return core.Reply{}, err
	}
	host, err := h.Databases.GetHost(ctx, call.Subject, id)
	if err != nil {
		return core.Reply{}, err
	}
	item, err := h.hostItem(ctx, call, host)
	return core.Reply{Body: item}, err
}

// CreateDatabaseHost is A55. What the request has no field for gets the
// native defaults: a checked certificate and no private address.
func (h *Handler) CreateDatabaseHost(ctx context.Context, call *core.Call) (core.Reply, error) {
	in, nodes, err := h.hostRequest(ctx, call)
	if err != nil {
		return core.Reply{}, err
	}
	host, err := h.Databases.SaveHost(ctx, call.Subject, "", changedHost(databases.HostInput{}, in, nodes))
	if err != nil {
		return core.Reply{}, core.RefuseField(err, hostFields)
	}
	item, err := h.hostItem(ctx, call, host)
	if err != nil {
		return core.Reply{}, err
	}
	meta, err := h.resource(ctx, call, item.Attributes.ID)
	return core.Reply{Body: compat.ApplicationDatabaseHostCreated{Attributes: item.Attributes, Meta: meta}}, err
}

// UpdateDatabaseHost is A56.
func (h *Handler) UpdateDatabaseHost(ctx context.Context, call *core.Call) (core.Reply, error) {
	id, err := h.nativeID(ctx, call, identity.DatabaseHost, "host")
	if err != nil {
		return core.Reply{}, err
	}
	in, nodes, err := h.hostRequest(ctx, call)
	if err != nil {
		return core.Reply{}, err
	}
	host, err := h.Databases.PatchHost(ctx, call.Subject, id, func(current databases.HostInput) (databases.HostInput, error) {
		return changedHost(current, in, nodes), nil
	})
	if err != nil {
		return core.Reply{}, core.RefuseField(err, hostFields)
	}
	item, err := h.hostItem(ctx, call, host)
	return core.Reply{Body: item}, err
}

// DeleteDatabaseHost is A57.
func (h *Handler) DeleteDatabaseHost(ctx context.Context, call *core.Call) (core.Reply, error) {
	id, err := h.nativeID(ctx, call, identity.DatabaseHost, "host")
	if err != nil {
		return core.Reply{}, err
	}
	if err := h.Databases.DeleteHost(ctx, call.Subject, id); err != nil {
		return core.Reply{}, err
	}
	h.retire(ctx, identity.DatabaseHost, id)
	return core.Reply{}, nil
}

// hostFields names the field of a request for each field of a native refusal.
var hostFields = map[string]string{"/admin_user": "username", "/admin_password": "password", "/display_address": "host"}

// hostRequest returns the request and the native IDs of its nodes, or nil
// without a list of nodes.
func (h *Handler) hostRequest(ctx context.Context, call *core.Call) (compat.DatabaseHostRequest, []string, error) {
	in, err := core.Decode[compat.DatabaseHostRequest](call)
	if err != nil {
		return in, nil, err
	}
	numbers, ok := in.NodeIds.Get()
	if !ok {
		return in, nil, nil
	}
	nodes, err := h.nativeIDs(ctx, identity.Node, "node_ids", numbers)
	return in, nodes, err
}

// changedHost is a host after a request. Without nodes it keeps its own, and
// without a password the one that it has.
func changedHost(host databases.HostInput, in compat.DatabaseHostRequest, nodes []string) databases.HostInput {
	if host.DisplayAddress == host.Host {
		host.DisplayAddress = in.Host.Value
	}
	host.Name, host.Host, host.AdminUser = in.Name.Value, in.Host.Value, in.Username.Value
	if port := in.Port.Value; port > 0 && port <= math.MaxUint16 {
		host.Port = uint16(port)
	}
	if password, ok := in.Password.Get(); ok {
		host.Password = secret.New(password.Reveal())
	}
	if nodes != nil {
		host.NodeIDs = nodes
	}
	return host
}

// nativeIDs returns the native IDs behind the numbers in a list of a request,
// each one once. A number without an entity is refused.
func (h *Handler) nativeIDs(ctx context.Context, kind identity.Kind, field string, numbers []int64) ([]string, error) {
	found, err := h.Identity.NativeIDs(ctx, kind, numbers...)
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, len(numbers))
	var invalid []core.Invalid
	for i, number := range numbers {
		if id, ok := found[number]; ok {
			out = append(out, id)
		} else {
			invalid = append(invalid, unknownNumber(field+"."+strconv.Itoa(i)))
		}
	}
	if len(invalid) > 0 {
		return nil, core.Refuse(invalid...)
	}
	return orEmpty(distinct(out)), nil
}

func (h *Handler) hostItem(ctx context.Context, call *core.Call, host databases.Host) (compat.ApplicationDatabaseHostItem, error) {
	items, err := h.hostItems(ctx, call, call.Query.Include, []databases.Host{host})
	return items[host.ID], err
}

// applicationDatabaseHosts returns database hosts by their native ID (see
// handler_related_servers.go).
func (h *Handler) applicationDatabaseHosts(ctx context.Context, call *core.Call, next core.Includes, nativeIDs []string) (map[string]compat.ApplicationDatabaseHostItem, error) {
	var list []databases.Host
	for _, id := range distinct(nativeIDs) {
		host, err := h.Databases.GetHost(ctx, call.Subject, id)
		if problem.CodeOf(err) == apierrors.NotFound {
			continue
		}
		if err != nil {
			return nil, err
		}
		list = append(list, host)
	}
	return h.hostItems(ctx, call, next, list)
}

func (h *Handler) hostItems(ctx context.Context, call *core.Call, next core.Includes, list []databases.Host) (map[string]compat.ApplicationDatabaseHostItem, error) {
	var hosts, nodes []string
	for _, host := range list {
		hosts, nodes = append(hosts, host.ID), append(nodes, host.NodeIDs...)
	}
	numbers, err := h.Identity.Assign(ctx, identity.DatabaseHost, hosts...)
	if err != nil {
		return nil, err
	}
	nodeNumbers := map[string]identity.ID{}
	if call.Dialect == compat.Pterodactyl {
		if nodeNumbers, err = h.Identity.Assign(ctx, identity.Node, distinct(nodes)...); err != nil {
			return nil, err
		}
	}
	nodeItems := once(func(ctx context.Context, next core.Includes) (map[string]compat.ApplicationNodeItem, error) {
		return h.applicationNodes(ctx, call, next, nodes)
	})
	databasesOf := once(func(ctx context.Context, next core.Includes) (map[string]compat.ApplicationDatabaseList, error) {
		return h.databasesOfHosts(ctx, call, next, hosts)
	})
	out := make(map[string]compat.ApplicationDatabaseHostItem, len(list))
	for _, host := range list {
		item := compat.ApplicationDatabaseHost{
			ID: numbers[host.ID].Number, Name: host.Name, Host: host.Host, Port: int64(host.Port), Username: host.AdminUser,
			CreatedAt: host.CreatedAt, UpdatedAt: host.CreatedAt,
		}
		// Upstream links a host to one node or to none.
		if number, ok := nodeNumbers[onlyEntry(host.NodeIDs)]; ok {
			item.Node = &number.Number
		}
		var rel compat.ApplicationDatabaseHostRelationships
		if rel.Databases, err = core.Relate(ctx, next, "databases", one(databasesOf, host.ID)); err != nil {
			return nil, err
		}
		rel.Nodes, err = core.Relate(ctx, next, "nodes", func(ctx context.Context, next core.Includes) (compat.ApplicationNodeList, error) {
			items, err := nodeItems(ctx, next)
			if err != nil {
				return compat.ApplicationNodeList{}, err
			}
			list, err := pick(call, items, host.NodeIDs, nodeNumber)
			return compat.ApplicationNodeList{Data: list}, err
		})
		if err != nil {
			return nil, err
		}
		if rel != (compat.ApplicationDatabaseHostRelationships{}) {
			item.Relationships = &rel
		}
		out[host.ID] = compat.ApplicationDatabaseHostItem{Attributes: item}
	}
	return out, nil
}

// onlyEntry is the only entry of a list, or nothing.
func onlyEntry(list []string) string {
	if len(list) != 1 {
		return ""
	}
	return list[0]
}

// databasesOfHosts are the databases of each host that the key may read.
func (h *Handler) databasesOfHosts(ctx context.Context, call *core.Call, next core.Includes, hosts []string) (map[string]compat.ApplicationDatabaseList, error) {
	groups := make(map[string][]string, len(hosts))
	var all []string
	for _, host := range hosts {
		list, err := core.Walk(ctx, func(ctx context.Context, cursor string) ([]string, string, error) {
			page, more, err := h.Databases.ListHostDatabases(ctx, call.Subject, host, cursor, nativePage)
			if err == nil {
				err = core.CountItems[databases.Database](call, len(page))
			}
			out := make([]string, len(page))
			for i, d := range page {
				out[i] = d.ID
			}
			if err != nil || !more {
				return out, "", err
			}
			return out, out[len(out)-1], nil
		})
		if err != nil {
			return nil, err
		}
		groups[host], all = list, append(all, list...)
	}
	items, err := h.applicationDatabases(ctx, call, next, all)
	if err != nil {
		return nil, err
	}
	out := make(map[string]compat.ApplicationDatabaseList, len(hosts))
	for host, list := range groups {
		data, err := databaseList(call, items, list)
		if err != nil {
			return nil, err
		}
		out[host] = compat.ApplicationDatabaseList{Data: data}
	}
	return out, nil
}
