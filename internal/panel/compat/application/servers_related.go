package application

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/halvo/halvo/gen/compat"
	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/compat/core"
	"github.com/halvo/halvo/internal/panel/compat/identity"
	"github.com/halvo/halvo/internal/panel/databases"
	"github.com/halvo/halvo/internal/panel/eggs/export"
	"github.com/halvo/halvo/internal/panel/eggs/format"
	"github.com/halvo/halvo/internal/panel/infra"
	"github.com/halvo/halvo/internal/panel/servers"
	"github.com/halvo/halvo/internal/shared/ids"
)

// serverRelations loads the relationships of the servers of one answer, each
// for all of them at once.
type serverRelations struct {
	call        *core.Call
	numbers     serverNumbers
	rules       map[string][]ruleTexts // of the variables of each egg
	allocations loader[compat.ApplicationAllocationList]
	users       loader[compat.ApplicationUserItem]
	subusers    loader[compat.ApplicationSubuserList]
	nests       loader[compat.ApplicationNestItem]
	eggs        loader[compat.ApplicationEggItem]
	locations   loader[compat.ApplicationLocationItem]
	nodes       loader[compat.ApplicationNodeItem]
	databases   loader[compat.ApplicationIncludedDatabaseList]
	transfers   loader[compat.ApplicationServerTransferItem]
}

func (h *Handler) serverRelations(call *core.Call, records map[string]servers.AdminRecord, numbers serverNumbers) serverRelations {
	list := keys(records)
	var users, eggs, nests, locations, nodes []string
	for _, r := range records {
		users, eggs, nodes = append(users, r.Server.OwnerID), append(eggs, r.Server.EggID), append(nodes, r.Server.NodeID)
		nest, _, _ := identity.Lowest(numbers.nests, nestTags(r.Definition.Tags))
		location, _, _ := identity.Lowest(numbers.locations, locationTags(r.NodeTags))
		nests, locations = append(nests, nest), append(locations, location)
	}
	return serverRelations{
		call: call, numbers: numbers, rules: map[string][]ruleTexts{},
		allocations: once(func(ctx context.Context, next core.Includes) (map[string]compat.ApplicationAllocationList, error) {
			return h.serverAllocations(ctx, call, next, list)
		}),
		users: once(func(ctx context.Context, next core.Includes) (map[string]compat.ApplicationUserItem, error) {
			return h.applicationUsers(ctx, call, next, users)
		}),
		subusers: once(func(ctx context.Context, next core.Includes) (map[string]compat.ApplicationSubuserList, error) {
			return h.serverSubusers(ctx, call, next, list, numbers)
		}),
		nests: once(func(ctx context.Context, next core.Includes) (map[string]compat.ApplicationNestItem, error) {
			return h.applicationNests(ctx, call, next, distinct(nests))
		}),
		eggs: once(func(ctx context.Context, next core.Includes) (map[string]compat.ApplicationEggItem, error) {
			return h.applicationEggs(ctx, call, next, eggs)
		}),
		locations: once(func(ctx context.Context, next core.Includes) (map[string]compat.ApplicationLocationItem, error) {
			return h.applicationLocations(ctx, call, next, distinct(locations))
		}),
		nodes: once(func(ctx context.Context, next core.Includes) (map[string]compat.ApplicationNodeItem, error) {
			return h.applicationNodes(ctx, call, next, nodes)
		}),
		databases: once(func(ctx context.Context, next core.Includes) (map[string]compat.ApplicationIncludedDatabaseList, error) {
			return h.serverDatabases(ctx, call, next, list)
		}),
		transfers: once(func(ctx context.Context, _ core.Includes) (map[string]compat.ApplicationServerTransferItem, error) {
			return h.serverTransfers(ctx, call, records)
		}),
	}
}

// of returns the relationships of one server that the request asks for.
func (l serverRelations) of(ctx context.Context, next core.Includes, r servers.AdminRecord) (compat.ApplicationServerRelationships, error) {
	s := r.Server
	nest, _, _ := identity.Lowest(l.numbers.nests, nestTags(r.Definition.Tags))
	location, _, _ := identity.Lowest(l.numbers.locations, locationTags(r.NodeTags))
	var out compat.ApplicationServerRelationships
	var errs [10]error
	out.Allocations, errs[0] = core.Relate(ctx, next, "allocations", one(l.allocations, s.ID))
	out.User, errs[1] = core.Relate(ctx, next, "user", one(l.users, s.OwnerID))
	out.Subusers, errs[2] = core.Relate(ctx, next, "subusers", one(l.subusers, s.ID))
	out.Nest, errs[3] = core.Relate(ctx, next, "nest", one(l.nests, nest))
	out.Egg, errs[4] = core.Relate(ctx, next, "egg", one(l.eggs, s.EggID))
	out.Location, errs[5] = core.Relate(ctx, next, "location", one(l.locations, location))
	out.Node, errs[6] = core.Relate(ctx, next, "node", one(l.nodes, s.NodeID))
	out.Databases, errs[7] = core.Relate(ctx, next, "databases", one(l.databases, s.ID))
	out.Transfer, errs[8] = core.Relate(ctx, next, "transfer", one(l.transfers, s.ID))
	out.Variables, errs[9] = core.Relate(ctx, next, "variables", func(ctx context.Context, next core.Includes) (compat.ApplicationServerVariableList, error) {
		return l.variables(ctx, next, r)
	})
	return out, firstError(errs[:]...)
}

// serverAllocations are the allocations of each server.
func (h *Handler) serverAllocations(ctx context.Context, call *core.Call, next core.Includes, list []string) (map[string]compat.ApplicationAllocationList, error) {
	var all []string
	groups := make(map[string][]string, len(list))
	for chunk := range slices.Chunk(list, servers.MaxAdminRecords) {
		held, err := h.Infra.ServersAllocations(ctx, nil, chunk)
		if err != nil {
			return nil, err
		}
		for _, id := range chunk {
			if err := core.CountItems[infra.Allocation](call, len(held[id])); err != nil {
				return nil, err
			}
			for _, a := range held[id] {
				groups[id], all = append(groups[id], a.ID), append(all, a.ID)
			}
		}
	}
	items, err := h.applicationAllocations(ctx, call, next, all) // those that the key may read
	if err != nil {
		return nil, err
	}
	out := make(map[string]compat.ApplicationAllocationList, len(list))
	for _, id := range list {
		data, err := pick(call, items, groups[id], func(a compat.ApplicationAllocationItem) int64 { return a.Attributes.ID })
		if err != nil {
			return nil, err
		}
		out[id] = compat.ApplicationAllocationList{Data: data}
	}
	return out, nil
}

// serverDatabases are the databases of each server. Their object has another
// name here than on their own routes.
func (h *Handler) serverDatabases(ctx context.Context, call *core.Call, next core.Includes, list []string) (map[string]compat.ApplicationIncludedDatabaseList, error) {
	var all []string
	groups := make(map[string][]string, len(list))
	for chunk := range slices.Chunk(list, databases.MaxServersPerRead) {
		found, err := h.Databases.ServerDatabaseIDs(ctx, call.Subject, chunk)
		if err != nil {
			return nil, err
		}
		for id, group := range found {
			if err := core.CountItems[compat.ApplicationIncludedDatabaseItem](call, len(group)); err != nil {
				return nil, err
			}
			groups[id], all = group, append(all, group...)
		}
	}
	items, err := h.applicationDatabases(ctx, call, next, all)
	if err != nil {
		return nil, err
	}
	out := make(map[string]compat.ApplicationIncludedDatabaseList, len(list))
	for _, id := range list {
		found, err := pick(call, items, groups[id], func(d compat.ApplicationDatabase) int64 { return d.ID })
		if err != nil {
			return nil, err
		}
		data := []compat.ApplicationIncludedDatabaseItem{}
		for _, d := range found {
			data = append(data, compat.ApplicationIncludedDatabaseItem{Attributes: d})
		}
		out[id] = compat.ApplicationIncludedDatabaseList{Data: data}
	}
	return out, nil
}

// serverSubusers are the subusers of each server in the order of their
// numbers.
func (h *Handler) serverSubusers(ctx context.Context, call *core.Call, next core.Includes, list []string, serverIDs serverNumbers) (map[string]compat.ApplicationSubuserList, error) {
	members := make(map[string][]servers.AdminMember, len(list))
	var memberIDs, users []string
	for chunk := range slices.Chunk(list, servers.MaxAdminRecords) {
		found, err := h.Servers.AdminMembers(ctx, call.Subject, chunk)
		if err != nil {
			return nil, err
		}
		for id, group := range found {
			members[id] = group
			for _, m := range group {
				if err := errors.Join(core.CountItems[compat.ApplicationSubuserItem](call, 1), core.CountItems[string](call, 2*len(m.Permissions))); err != nil {
					return nil, err
				}
				memberIDs, users = append(memberIDs, m.ID), append(users, m.UserID)
			}
		}
	}
	numbers, err := h.Identity.Assign(ctx, identity.Subuser, memberIDs...)
	if err != nil {
		return nil, err
	}
	userNumbers, err := h.Identity.Assign(ctx, identity.User, distinct(users)...)
	if err != nil {
		return nil, err
	}
	userItems := once(func(ctx context.Context, next core.Includes) (map[string]compat.ApplicationUserItem, error) {
		return h.applicationUsers(ctx, call, next, users)
	})
	serverItems := once(func(ctx context.Context, next core.Includes) (map[string]compat.ApplicationServerItem, error) {
		return h.applicationServers(ctx, call, next, list)
	})
	out := make(map[string]compat.ApplicationSubuserList, len(list))
	for _, id := range list {
		data := []compat.ApplicationSubuserItem{}
		for _, m := range members[id] {
			item := compat.ApplicationSubuser{
				ID: numbers[m.ID].Number, UserID: userNumbers[m.UserID].Number, ServerID: serverIDs.servers[id].Number,
				Permissions: subuserPermissions(call.Dialect, m.Permissions), CreatedAt: m.CreatedAt, UpdatedAt: m.UpdatedAt,
			}
			var relations compat.ApplicationSubuserRelationships
			if relations.User, err = core.Relate(ctx, next, "user", one(userItems, m.UserID)); err != nil {
				return nil, err
			}
			if relations.Server, err = core.Relate(ctx, next, "server", one(serverItems, id)); err != nil {
				return nil, err
			}
			if relations != (compat.ApplicationSubuserRelationships{}) {
				item.Relationships = &relations
			}
			data = append(data, compat.ApplicationSubuserItem{Attributes: item})
		}
		slices.SortFunc(data, func(a, b compat.ApplicationSubuserItem) int { return cmp.Compare(a.Attributes.ID, b.Attributes.ID) })
		out[id] = compat.ApplicationSubuserList{Data: data}
	}
	return out, nil
}

// subuserPermissions are the upstream names of what a subuser holds (D33).
func subuserPermissions(d compat.Dialect, held []permissions.Permission) []string {
	out := []string{}
	for _, group := range compat.SubuserGroups() {
		for _, p := range group.Permissions {
			if p.Dialects.Has(d) && (p.Native == "" || slices.Contains(held, p.Native)) {
				out = append(out, group.Name+"."+p.Name)
			}
		}
	}
	if d == compat.Pelican {
		slices.Sort(out)
	}
	return out
}

// serverTransfers are the transfers of the servers that move at the moment.
func (h *Handler) serverTransfers(ctx context.Context, call *core.Call, records map[string]servers.AdminRecord) (map[string]compat.ApplicationServerTransferItem, error) {
	filter := servers.TransferFilter{State: "active", Limit: servers.MaxTransferPage}
	var moving, nodes, allocations []string
	for id, r := range records {
		if r.Server.Transferring {
			moving = append(moving, id)
			if r.Server.PrimaryAllocationID != nil {
				allocations = append(allocations, *r.Server.PrimaryAllocationID)
			}
		}
	}
	if len(moving) == 0 {
		return nil, nil
	}
	if len(moving) == 1 {
		filter.ServerID = moving[0]
	}
	list, err := core.Walk(ctx, func(ctx context.Context, cursor string) ([]servers.Transfer, string, error) {
		filter.AfterID = cursor
		page, more, err := h.Servers.ListTransfers(ctx, call.Subject, filter)
		var out []servers.Transfer
		for _, t := range page {
			cursor = t.ID
			if slices.Contains(moving, t.ServerID) {
				out, nodes = append(out, t), append(nodes, t.SourceNodeID, t.TargetNodeID)
				if t.TargetPrimaryID != nil {
					allocations = append(allocations, *t.TargetPrimaryID)
				}
			}
		}
		if !more {
			cursor = ""
		}
		return out, cursor, err
	})
	if err != nil {
		return nil, err
	}
	nodeNumbers, err := h.Identity.Assign(ctx, identity.Node, distinct(nodes)...)
	if err != nil {
		return nil, err
	}
	allocationNumbers, err := h.Identity.Assign(ctx, identity.Allocation, distinct(allocations)...)
	if err != nil {
		return nil, err
	}
	allocation := func(id *string) *int64 {
		if id == nil {
			return nil
		}
		return new(allocationNumbers[*id].Number)
	}
	out := make(map[string]compat.ApplicationServerTransferItem, len(list))
	for _, t := range list {
		item := compat.ApplicationServerTransfer{
			OldNode: nodeNumbers[t.SourceNodeID].Number, NewNode: nodeNumbers[t.TargetNodeID].Number,
			// The server has its old address until it has moved.
			OldAllocation: allocation(records[t.ServerID].Server.PrimaryAllocationID), NewAllocation: allocation(t.TargetPrimaryID), CreatedAt: t.CreatedAt, UpdatedAt: t.CreatedAt,
		}
		if t.StartedAt != nil {
			item.UpdatedAt = *t.StartedAt
		}
		out[t.ServerID] = compat.ApplicationServerTransferItem{Attributes: item}
	}
	return out, nil
}

// variables are the variables of a server: in the order of the egg for
// Pterodactyl clients, by name for the others. The servers of an egg share its
// texts.
func (l serverRelations) variables(ctx context.Context, next core.Includes, r servers.AdminRecord) (compat.ApplicationServerVariableList, error) {
	d, numbers := l.call.Dialect, l.numbers
	if err := core.CountItems[compat.ApplicationServerVariableItem](l.call, 2*len(r.Definition.Variables)); err != nil { // with parent
		return compat.ApplicationServerVariableList{}, err
	}
	rules, ok := l.rules[r.Server.EggID]
	if !ok {
		for _, v := range r.Definition.Variables {
			rules = append(rules, variableRules(d, v.Rules))
		}
		l.rules[r.Server.EggID] = rules
	}
	out := compat.ApplicationServerVariableList{Data: make([]compat.ApplicationServerVariableItem, 0, len(r.Definition.Variables))}
	created := eggTime(r)
	for i, v := range r.Definition.Variables {
		egg := compat.ApplicationEggVariable{
			ID: numbers.variables[variableID(r.Server.EggID, v.EnvName)].Number, EggID: numbers.eggs[r.Server.EggID].Number,
			Name: v.Name, Description: v.Description, EnvVariable: v.EnvName, DefaultValue: v.Default,
			UserViewable: v.UserAccess != "hidden", UserEditable: v.UserAccess == "write", Sort: int64(i + 1), CreatedAt: created, UpdatedAt: created,
		}
		egg.RulesPterodactyl, egg.RulesPelican = rules[i].pterodactyl, rules[i].pelican
		item := compat.ApplicationServerVariable{
			ID: egg.ID, EggID: egg.EggID, Name: egg.Name, Description: egg.Description, EnvVariable: egg.EnvVariable, DefaultValue: egg.DefaultValue,
			UserViewable: egg.UserViewable, UserEditable: egg.UserEditable, RulesPterodactyl: egg.RulesPterodactyl, RulesPelican: egg.RulesPelican,
			Sort: egg.Sort, CreatedAt: egg.CreatedAt, UpdatedAt: egg.UpdatedAt,
		}
		if value, ok := r.Values[v.EnvName]; ok {
			item.ServerValue = value.Reveal()
		}
		parent, err := core.Relate(ctx, next, "parent", func(context.Context, core.Includes) (compat.ApplicationEggVariableItem, error) {
			return compat.ApplicationEggVariableItem{Attributes: egg}, nil
		})
		if err != nil {
			return out, err
		}
		if parent != nil {
			item.Relationships = &compat.ApplicationServerVariableRelationships{Parent: parent}
		}
		out.Data = append(out.Data, compat.ApplicationServerVariableItem{Attributes: item})
	}
	if d == compat.Pelican {
		slices.SortStableFunc(out.Data, func(a, b compat.ApplicationServerVariableItem) int {
			return cmp.Compare(a.Attributes.Name, b.Attributes.Name)
		})
	}
	return out, nil
}

// ruleTexts are the rules of a variable: one text for Pterodactyl, a list for
// Pelican.
type ruleTexts struct {
	pterodactyl string
	pelican     []string
}

func variableRules(d compat.Dialect, r format.Rules) ruleTexts {
	if d == compat.Pelican {
		return ruleTexts{pelican: export.RuleList(r, export.FormatPLCNv3)}
	}
	return ruleTexts{pterodactyl: strings.Join(export.RuleList(r, export.FormatPTDLv2), "|")}
}

// eggTime is when the egg of a server was created, which its ID says; the egg
// that Halvo brings has another ID and is as old as the server.
func eggTime(r servers.AdminRecord) time.Time {
	if at, err := createdAt(ids.Egg, r.Server.EggID); err == nil {
		return at
	}
	return r.Server.CreatedAt
}
