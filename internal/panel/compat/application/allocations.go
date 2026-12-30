package application

import (
	"context"
	"slices"
	"strconv"

	"github.com/halvo/halvo/gen/compat"
	"github.com/halvo/halvo/internal/panel/compat/core"
	"github.com/halvo/halvo/internal/panel/compat/identity"
	"github.com/halvo/halvo/internal/panel/infra"
	"github.com/halvo/halvo/internal/panel/servers"
)

// allocationPage is the largest native page of allocations.
const allocationPage = 500

// ListAllocations is A16.
func (h *Handler) ListAllocations(ctx context.Context, call *core.Call) (core.Reply, error) {
	node, err := h.nativeID(ctx, call, identity.Node, "node")
	if err != nil {
		return core.Reply{}, err
	}
	all, err := h.allocationsOf(ctx, call, node)
	if err != nil {
		return core.Reply{}, err
	}
	matches, err := h.allocationFilter(ctx, call)
	if err != nil {
		return core.Reply{}, err
	}
	byID, matching := map[string]infra.Allocation{}, []string{}
	for _, a := range all {
		if matches(a) {
			byID[a.ID], matching = a, append(matching, a.ID)
		}
	}
	numbers, err := h.Identity.Assign(ctx, identity.Allocation, matching...)
	if err != nil {
		return core.Reply{}, err
	}
	page, meta, err := core.Paginate(ctx, call, matching, func(id string) int64 { return numbers[id].Number }, nil)
	if err != nil {
		return core.Reply{}, err
	}
	rows := make([]infra.Allocation, len(page))
	for i, id := range page {
		rows[i] = byID[id]
	}
	items, err := h.allocationItems(ctx, call, call.Query.Include, rows)
	if err != nil {
		return core.Reply{}, err
	}
	return core.Reply{Body: compat.ApplicationAllocationPage{Data: inOrder(items, page), Meta: meta}}, nil
}

// allocationFilter returns the filters of a request as one function.
func (h *Handler) allocationFilter(ctx context.Context, call *core.Call) (func(infra.Allocation) bool, error) {
	filters := call.Query.Filters
	holders := map[string]bool{}
	for _, sent := range filters["server_id"] {
		if sent == "0" { // of no server
			holders[""] = true
		}
		number, ok := identity.Number(sent)
		if !ok {
			continue
		}
		id, ok, err := h.Identity.NativeID(ctx, identity.Server, number)
		if err != nil {
			return nil, err
		}
		if ok {
			holders[id] = true
		}
	}
	exact := func(filter, value string) bool {
		wanted, ok := filters[filter]
		return !ok || slices.Contains(wanted, value)
	}
	return func(a infra.Allocation) bool {
		_, byServer := filters["server_id"]
		return exact("ip", a.IP) && exact("port", strconv.Itoa(int(a.Port))) && partial(call, "ip_alias", text(a.Alias)) &&
			(!byServer || holders[text(a.ServerID)])
	}, nil
}

// CreateAllocations is A17. An address and port that exists already is
// skipped, as natively.
func (h *Handler) CreateAllocations(ctx context.Context, call *core.Call) (core.Reply, error) {
	node, err := h.nativeID(ctx, call, identity.Node, "node")
	if err != nil {
		return core.Reply{}, err
	}
	if err := h.Servers.MayManageNode(ctx, call.Subject, node); err != nil {
		return core.Reply{}, err
	}
	in, err := core.Decode(call, func(in compat.AllocationsRequest) []core.Invalid {
		if alias, ok := in.Alias.Get(); ok && !infra.ValidText(alias, infra.MaxAliasRunes) {
			return []core.Invalid{invalidText("alias")}
		}
		return nil
	})
	if err != nil {
		return core.Reply{}, err
	}
	input := servers.NodeAllocationInput{IP: in.IP.Value, Ports: in.Ports.Value}
	if alias, ok := in.Alias.Get(); ok {
		input.Alias = &alias
	}
	if _, err := h.Servers.CreateNodeAllocations(ctx, call.Subject, node, input, nil); err != nil {
		return core.Reply{}, core.RefuseField(err, nil)
	}
	return core.Reply{}, nil
}

// DeleteAllocation is A18.
func (h *Handler) DeleteAllocation(ctx context.Context, call *core.Call) (core.Reply, error) {
	node, err := h.nativeID(ctx, call, identity.Node, "node")
	if err != nil {
		return core.Reply{}, err
	}
	id, err := h.nativeID(ctx, call, identity.Allocation, "allocation")
	if err != nil {
		return core.Reply{}, err
	}
	if _, err := h.Servers.DeleteNodeAllocations(ctx, call.Subject, node, []string{id}, nil, true); err != nil {
		return core.Reply{}, err
	}
	h.retire(ctx, identity.Allocation, id)
	return core.Reply{}, nil
}

// allocationsOf are the allocations of a node that the key may read.
func (h *Handler) allocationsOf(ctx context.Context, call *core.Call, node string) ([]infra.Allocation, error) {
	filter := infra.AllocationFilter{Limit: allocationPage}
	return core.Walk(ctx, func(ctx context.Context, _ string) ([]infra.Allocation, string, error) {
		page, err := h.Servers.ListNodeAllocations(ctx, call.Subject, node, filter)
		out := make([]infra.Allocation, len(page))
		for i, a := range page {
			out[i] = a.Allocation
		}
		if err != nil || len(page) < allocationPage {
			return out, "", err
		}
		last := out[len(out)-1]
		filter.AfterIP, filter.AfterPort = &last.IP, last.Port
		return out, last.ID, nil
	})
}

// allocationsOfNodes are the allocations of each node.
func (h *Handler) allocationsOfNodes(ctx context.Context, call *core.Call, next core.Includes, nodes []string) (map[string]compat.ApplicationAllocationList, error) {
	var all []infra.Allocation
	groups := make(map[string][]string, len(nodes))
	for _, node := range nodes {
		list, err := h.allocationsOf(ctx, call, node)
		if err != nil {
			return nil, err
		}
		if err := core.CountItems[infra.Allocation](call, len(list)); err != nil {
			return nil, err
		}
		all = append(all, list...)
		for _, a := range list {
			groups[node] = append(groups[node], a.ID)
		}
	}
	items, err := h.allocationItems(ctx, call, next, all)
	if err != nil {
		return nil, err
	}
	out := make(map[string]compat.ApplicationAllocationList, len(nodes))
	for _, node := range nodes {
		list, err := pick(call, items, groups[node], func(a compat.ApplicationAllocationItem) int64 { return a.Attributes.ID })
		if err != nil {
			return nil, err
		}
		out[node] = compat.ApplicationAllocationList{Data: list}
	}
	return out, nil
}

// applicationAllocations returns allocations by their native ID (see
// handler_related_servers.go).
func (h *Handler) applicationAllocations(ctx context.Context, call *core.Call, next core.Includes, nativeIDs []string) (map[string]compat.ApplicationAllocationItem, error) {
	found, err := h.Servers.AdminAllocations(ctx, call.Subject, distinct(nativeIDs))
	if err != nil {
		return nil, err
	}
	rows := make([]infra.Allocation, 0, len(found))
	for _, a := range found {
		rows = append(rows, a)
	}
	return h.allocationItems(ctx, call, next, rows)
}

func (h *Handler) allocationItems(ctx context.Context, call *core.Call, next core.Includes, rows []infra.Allocation) (map[string]compat.ApplicationAllocationItem, error) {
	var allocationIDs, nodes, holders []string
	for _, a := range rows {
		allocationIDs, nodes = append(allocationIDs, a.ID), append(nodes, a.NodeID)
		if a.ServerID != nil {
			holders = append(holders, *a.ServerID)
		}
	}
	numbers, err := h.Identity.Assign(ctx, identity.Allocation, allocationIDs...)
	if err != nil {
		return nil, err
	}
	nodeItems := once(func(ctx context.Context, next core.Includes) (map[string]compat.ApplicationNodeItem, error) {
		return h.applicationNodes(ctx, call, next, nodes)
	})
	serverItems := once(func(ctx context.Context, next core.Includes) (map[string]compat.ApplicationServerItem, error) {
		return h.applicationServers(ctx, call, next, holders)
	})
	out := make(map[string]compat.ApplicationAllocationItem, len(rows))
	for _, a := range rows {
		item := compat.ApplicationAllocation{
			ID: numbers[a.ID].Number, IP: a.IP, Port: int64(a.Port), Alias: a.Alias, Notes: a.Notes,
			// A node may still hold the address for a server that gave it
			// back: nobody can take it until then.
			Assigned: a.ServerID != nil || a.Hold != nil,
		}
		var rel compat.ApplicationAllocationRelationships
		if rel.Node, err = core.Relate(ctx, next, "node", one(nodeItems, a.NodeID)); err != nil {
			return nil, err
		}
		if rel.Server, err = core.Relate(ctx, next, "server", one(serverItems, text(a.ServerID))); err != nil {
			return nil, err
		}
		if rel != (compat.ApplicationAllocationRelationships{}) {
			item.Relationships = &rel
		}
		out[a.ID] = compat.ApplicationAllocationItem{Attributes: item}
	}
	return out, nil
}
