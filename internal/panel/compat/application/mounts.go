package application

import (
	"context"
	"errors"

	"github.com/halvo/halvo/gen/compat"
	"github.com/halvo/halvo/internal/panel/compat/core"
	"github.com/halvo/halvo/internal/panel/compat/identity"
	"github.com/halvo/halvo/internal/panel/infra"
	"github.com/halvo/halvo/internal/panel/servers"
)

// A mount without a node, or without an egg, is allowed on every one in Halvo
// and on none upstream. So the first node or egg that a request adds restricts
// the mount to it, and the last one stays: see servers.ChangeMountLinks.

// ListMounts is A58.
func (h *Handler) ListMounts(ctx context.Context, call *core.Call) (core.Reply, error) {
	all, err := core.Walk(ctx, func(ctx context.Context, cursor string) ([]infra.Mount, string, error) {
		page, err := h.Servers.ListMounts(ctx, call.Subject, cursor, nativePage)
		if err != nil || len(page) < nativePage {
			return page, "", err
		}
		return page, page[len(page)-1].ID, nil
	})
	if err != nil {
		return core.Reply{}, err
	}
	mounts := make(map[string]infra.Mount, len(all))
	for _, m := range all {
		mounts[m.ID] = m
	}
	numbers, err := h.Identity.Assign(ctx, identity.Mount, keys(mounts)...)
	if err != nil {
		return core.Reply{}, err
	}
	page, meta, err := core.Paginate(ctx, call, keys(mounts), func(id string) int64 { return numbers[id].Number }, nil)
	if err != nil {
		return core.Reply{}, err
	}
	list := make([]infra.Mount, len(page))
	for i, id := range page {
		list[i] = mounts[id]
	}
	items, err := h.mountItems(ctx, call, list)
	if err != nil {
		return core.Reply{}, err
	}
	return core.Reply{Body: compat.ApplicationMountPage{Data: inOrder(items, page), Meta: meta}}, nil
}

// GetMount is A59.
func (h *Handler) GetMount(ctx context.Context, call *core.Call) (core.Reply, error) {
	m, err := h.mount(ctx, call)
	if err != nil {
		return core.Reply{}, err
	}
	return h.mountReply(ctx, call, m)
}

// ListMountEggs is A60.
func (h *Handler) ListMountEggs(ctx context.Context, call *core.Call) (core.Reply, error) {
	m, err := h.mount(ctx, call)
	if err != nil {
		return core.Reply{}, err
	}
	list, err := h.mountLists(call, []infra.Mount{m}).eggs(ctx, call.Query.Include, m)
	return core.Reply{Body: list}, err
}

// ListMountNodes is A61.
func (h *Handler) ListMountNodes(ctx context.Context, call *core.Call) (core.Reply, error) {
	m, err := h.mount(ctx, call)
	if err != nil {
		return core.Reply{}, err
	}
	list, err := h.mountLists(call, []infra.Mount{m}).nodes(ctx, call.Query.Include, m)
	return core.Reply{Body: list}, err
}

// ListMountServers is A62.
func (h *Handler) ListMountServers(ctx context.Context, call *core.Call) (core.Reply, error) {
	m, err := h.mount(ctx, call)
	if err != nil {
		return core.Reply{}, err
	}
	list, err := h.mountLists(call, []infra.Mount{m}).servers(ctx, call.Query.Include, m)
	return core.Reply{Body: list}, err
}

// CreateMount is A63.
func (h *Handler) CreateMount(ctx context.Context, call *core.Call) (core.Reply, error) {
	in, err := core.Decode[compat.MountRequest](call)
	if err != nil {
		return core.Reply{}, err
	}
	m, err := h.Servers.CreateMount(ctx, call.Subject, mountInput(in))
	if err != nil {
		return core.Reply{}, core.RefuseField(err, mountFields)
	}
	items, err := h.mountItems(ctx, call, []infra.Mount{m})
	if err != nil {
		return core.Reply{}, err
	}
	item := items[m.ID].Attributes
	meta, err := h.resource(ctx, call, item.ID)
	return core.Reply{Body: compat.ApplicationMountCreated{Attributes: item, Meta: meta}}, err
}

// UpdateMount is A67.
func (h *Handler) UpdateMount(ctx context.Context, call *core.Call) (core.Reply, error) {
	id, err := h.nativeID(ctx, call, identity.Mount, "mount")
	if err != nil {
		return core.Reply{}, err
	}
	in, err := core.Decode[compat.MountRequest](call)
	if err != nil {
		return core.Reply{}, err
	}
	m, err := h.Servers.UpdateMount(ctx, call.Subject, id, mountInput(in))
	if err != nil {
		return core.Reply{}, core.RefuseField(err, mountFields)
	}
	return h.mountReply(ctx, call, m)
}

// DeleteMount is A68. Unlike natively, a mount that a server has stays.
func (h *Handler) DeleteMount(ctx context.Context, call *core.Call) (core.Reply, error) {
	id, err := h.nativeID(ctx, call, identity.Mount, "mount")
	if err != nil {
		return core.Reply{}, err
	}
	err = h.Servers.DeleteUnusedMount(ctx, call.Subject, id)
	if errors.Is(err, servers.ErrMountInUse) {
		err = core.Fail(err, compat.ConditionMountInUse, compat.ErrorValues{})
	}
	if err != nil {
		return core.Reply{}, err
	}
	h.retire(ctx, identity.Mount, id)
	return core.Reply{}, nil
}

// AddMountEggs is A64.
func (h *Handler) AddMountEggs(ctx context.Context, call *core.Call) (core.Reply, error) {
	in, err := core.Decode[compat.MountEggsRequest](call)
	if err != nil {
		return core.Reply{}, err
	}
	eggs, err := h.nativeIDs(ctx, identity.Egg, "eggs", in.Eggs.Value)
	if err != nil {
		return core.Reply{}, err
	}
	m, err := h.linkMount(ctx, call, infra.MountLinks{AddEggs: eggs})
	if err != nil {
		return core.Reply{}, err
	}
	return h.mountReply(ctx, call, m)
}

// AddMountNodes is A65.
func (h *Handler) AddMountNodes(ctx context.Context, call *core.Call) (core.Reply, error) {
	in, err := core.Decode[compat.MountNodesRequest](call)
	if err != nil {
		return core.Reply{}, err
	}
	nodes, err := h.nativeIDs(ctx, identity.Node, "nodes", in.Nodes.Value)
	if err != nil {
		return core.Reply{}, err
	}
	m, err := h.linkMount(ctx, call, infra.MountLinks{AddNodes: nodes})
	if err != nil {
		return core.Reply{}, err
	}
	return h.mountReply(ctx, call, m)
}

// AddMountServers is A66. A server whose node or egg the mount is not allowed
// for is refused, while upstream accepts it.
func (h *Handler) AddMountServers(ctx context.Context, call *core.Call) (core.Reply, error) {
	id, err := h.nativeID(ctx, call, identity.Mount, "mount")
	if err != nil {
		return core.Reply{}, err
	}
	in, err := core.Decode[compat.MountServersRequest](call)
	if err != nil {
		return core.Reply{}, err
	}
	list, err := h.nativeIDs(ctx, identity.Server, "servers", in.Servers.Value)
	if err != nil {
		return core.Reply{}, err
	}
	if err := h.Servers.AddMountServers(ctx, call.Subject, id, list); err != nil {
		return core.Reply{}, core.RefuseField(err, map[string]string{"/server_ids": "servers"})
	}
	return h.GetMount(ctx, call)
}

// RemoveMountEgg is A69.
func (h *Handler) RemoveMountEgg(ctx context.Context, call *core.Call) (core.Reply, error) {
	egg, err := h.nativeID(ctx, call, identity.Egg, "egg_id")
	if err != nil {
		return core.Reply{}, err
	}
	_, err = h.linkMount(ctx, call, infra.MountLinks{RemoveEggs: []string{egg}})
	return core.Reply{}, err
}

// RemoveMountNode is A70.
func (h *Handler) RemoveMountNode(ctx context.Context, call *core.Call) (core.Reply, error) {
	node, err := h.nativeID(ctx, call, identity.Node, "node_id")
	if err != nil {
		return core.Reply{}, err
	}
	_, err = h.linkMount(ctx, call, infra.MountLinks{RemoveNodes: []string{node}})
	return core.Reply{}, err
}

// RemoveMountServer is A71.
func (h *Handler) RemoveMountServer(ctx context.Context, call *core.Call) (core.Reply, error) {
	id, err := h.nativeID(ctx, call, identity.Mount, "mount")
	if err != nil {
		return core.Reply{}, err
	}
	server, err := h.nativeID(ctx, call, identity.Server, "server_id")
	if err != nil {
		return core.Reply{}, err
	}
	return core.Reply{}, h.Servers.RemoveMountServer(ctx, call.Subject, id, server)
}

func (h *Handler) linkMount(ctx context.Context, call *core.Call, links infra.MountLinks) (infra.Mount, error) {
	id, err := h.nativeID(ctx, call, identity.Mount, "mount")
	if err != nil {
		return infra.Mount{}, err
	}
	m, err := h.Servers.ChangeMountLinks(ctx, call.Subject, id, links)
	return m, core.RefuseField(err, map[string]string{"/node_ids": "nodes", "/egg_ids": "eggs"})
}

// mountFields names the field of a request for each field of a native refusal.
var mountFields = map[string]string{"/source_path": "source", "/target_path": "target"}

func mountInput(in compat.MountRequest) infra.MountInput {
	out := infra.MountInput{Name: &in.Name.Value, SourcePath: &in.Source.Value, TargetPath: &in.Target.Value}
	if in.Description.Set {
		out.Description = &in.Description.Value
	}
	if on, ok := in.ReadOnly.Get(); ok {
		out.ReadOnly = &on
	}
	if on, ok := in.UserMountable.Get(); ok {
		out.UserMountable = &on
	}
	return out
}

// mount returns the mount in the path.
func (h *Handler) mount(ctx context.Context, call *core.Call) (infra.Mount, error) {
	id, err := h.nativeID(ctx, call, identity.Mount, "mount")
	if err != nil {
		return infra.Mount{}, err
	}
	return h.Servers.GetMount(ctx, call.Subject, id)
}

func (h *Handler) mountReply(ctx context.Context, call *core.Call, m infra.Mount) (core.Reply, error) {
	items, err := h.mountItems(ctx, call, []infra.Mount{m})
	return core.Reply{Body: items[m.ID]}, err
}

func (h *Handler) mountItems(ctx context.Context, call *core.Call, list []infra.Mount) (map[string]compat.ApplicationMountItem, error) {
	mounts := make([]string, len(list))
	for i, m := range list {
		mounts[i] = m.ID
	}
	numbers, err := h.Identity.Assign(ctx, identity.Mount, mounts...)
	if err != nil {
		return nil, err
	}
	lists := h.mountLists(call, list)
	out := make(map[string]compat.ApplicationMountItem, len(list))
	for _, m := range list {
		uuid, err := identity.UUID(m.ID)
		if err != nil {
			return nil, err
		}
		item := compat.ApplicationMount{
			ID: numbers[m.ID].Number, UUID: uuid, Name: m.Name, Description: m.Description,
			Source: m.SourcePath, Target: m.TargetPath, ReadOnly: m.ReadOnly, UserMountable: m.UserMountable,
		}
		var rel compat.ApplicationMountRelationships
		rel.Eggs, err = core.Relate(ctx, call.Query.Include, "eggs", func(ctx context.Context, next core.Includes) (compat.ApplicationEggList, error) {
			return lists.eggs(ctx, next, m)
		})
		if err != nil {
			return nil, err
		}
		rel.Nodes, err = core.Relate(ctx, call.Query.Include, "nodes", func(ctx context.Context, next core.Includes) (compat.ApplicationNodeList, error) {
			return lists.nodes(ctx, next, m)
		})
		if err != nil {
			return nil, err
		}
		rel.Servers, err = core.Relate(ctx, call.Query.Include, "servers", func(ctx context.Context, next core.Includes) (compat.ApplicationServerList, error) {
			return lists.servers(ctx, next, m)
		})
		if err != nil {
			return nil, err
		}
		if rel != (compat.ApplicationMountRelationships{}) {
			item.Relationships = &rel
		}
		out[m.ID] = compat.ApplicationMountItem{Attributes: item}
	}
	return out, nil
}

// mountLists loads the relationships of several mounts: an egg, a node or a
// server that many mounts have is read once.
type mountLists struct {
	call      *core.Call
	eggItems  loader[compat.ApplicationEggItem]
	nodeItems loader[compat.ApplicationNodeItem]
	serversOf loader[compat.ApplicationServerList]
}

func (h *Handler) mountLists(call *core.Call, list []infra.Mount) mountLists {
	var eggIDs, nodeIDs []string
	for _, m := range list {
		eggIDs, nodeIDs = append(eggIDs, m.EggIDs...), append(nodeIDs, m.NodeIDs...)
	}
	return mountLists{
		call: call,
		eggItems: once(func(ctx context.Context, next core.Includes) (map[string]compat.ApplicationEggItem, error) {
			return h.applicationEggs(ctx, call, next, eggIDs)
		}),
		nodeItems: once(func(ctx context.Context, next core.Includes) (map[string]compat.ApplicationNodeItem, error) {
			return h.applicationNodes(ctx, call, next, nodeIDs)
		}),
		serversOf: once(func(ctx context.Context, next core.Includes) (map[string]compat.ApplicationServerList, error) {
			groups := make(map[string][]string, len(list))
			for _, m := range list {
				var err error
				if groups[m.ID], err = h.Servers.MountServers(ctx, call.Subject, m.ID); err != nil {
					return nil, err
				}
			}
			return h.serverLists(ctx, call, next, groups)
		}),
	}
}

func (l mountLists) eggs(ctx context.Context, next core.Includes, m infra.Mount) (compat.ApplicationEggList, error) {
	items, err := l.eggItems(ctx, next)
	if err != nil {
		return compat.ApplicationEggList{}, err
	}
	list, err := pick(l.call, items, m.EggIDs, eggNumber)
	return compat.ApplicationEggList{Data: list}, err
}

func (l mountLists) nodes(ctx context.Context, next core.Includes, m infra.Mount) (compat.ApplicationNodeList, error) {
	items, err := l.nodeItems(ctx, next)
	if err != nil {
		return compat.ApplicationNodeList{}, err
	}
	list, err := pick(l.call, items, m.NodeIDs, nodeNumber)
	return compat.ApplicationNodeList{Data: list}, err
}

func (l mountLists) servers(ctx context.Context, next core.Includes, m infra.Mount) (compat.ApplicationServerList, error) {
	lists, err := l.serversOf(ctx, next)
	return lists[m.ID], err
}
