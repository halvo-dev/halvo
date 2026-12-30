package application

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/halvo/halvo/gen/compat"
	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/compat/core"
	"github.com/halvo/halvo/internal/panel/compat/identity"
	"github.com/halvo/halvo/internal/panel/infra"
	"github.com/halvo/halvo/internal/panel/platform/nodescope"
	"github.com/halvo/halvo/internal/panel/servers"
)

// A location is a tag of nodes (SPEC-0016 D16): every tag that a node has, and
// those that this API created and no node has yet, which only a key for every
// node sees. Its number belongs to the text of the tag; only a rename through
// this API takes the number along.
//
// A request reads the catalog, and then another one can change it. So a change
// looks again in its transaction, in which the native service holds the lock
// of the tag names.

// locationCatalog are the locations that there are for a key.
type locationCatalog struct {
	// everyNode says that the key sees every node.
	everyNode bool
	numbers   map[string]identity.ID
	created   map[string]identity.CatalogLocation
	nodes     map[string][]string // by tag
}

// tagOf returns the tag of the location with a number.
func (c locationCatalog) tagOf(number int64) (string, bool) {
	for tag, id := range c.numbers {
		if id.Number == number {
			return tag, true
		}
	}
	return "", false
}

func (h *Handler) locationCatalog(ctx context.Context, call *core.Call) (locationCatalog, error) {
	tags, err := h.Servers.AdminNodeTags(ctx, call.Subject)
	if err != nil {
		return locationCatalog{}, err
	}
	created, err := h.Identity.Locations(ctx)
	if err != nil {
		return locationCatalog{}, err
	}
	scope, err := nodescope.Scope(ctx, h.Authz, call.Subject, permissions.AdminNodesRead)
	if err != nil {
		return locationCatalog{}, err
	}
	out := locationCatalog{everyNode: scope.All, created: map[string]identity.CatalogLocation{}, nodes: map[string][]string{}}
	for _, l := range created {
		if out.created[l.Tag] = l; scope.All {
			out.nodes[l.Tag] = nil
		}
	}
	for node, list := range tags {
		for _, tag := range locationTags(list) {
			out.nodes[tag] = append(out.nodes[tag], node)
		}
	}
	out.numbers, err = h.Identity.Assign(ctx, identity.Location, keys(out.nodes)...)
	return out, err
}

// locationTags are the locations of a node with tags.
func locationTags(tags []string) []string {
	if len(tags) == 0 {
		return []string{identity.Untagged}
	}
	return tags
}

// ListLocations is A19.
func (h *Handler) ListLocations(ctx context.Context, call *core.Call) (core.Reply, error) {
	catalog, err := h.locationCatalog(ctx, call)
	if err != nil {
		return core.Reply{}, err
	}
	matching := slices.DeleteFunc(keys(catalog.nodes), func(tag string) bool {
		return !partial(call, "short", tagName(tag)) || !partial(call, "long", text(catalog.created[tag].Long))
	})
	number := func(tag string) int64 { return catalog.numbers[tag].Number }
	page, meta, err := core.Paginate(ctx, call, matching, number, map[string]func(a, b string) int{
		"id": func(a, b string) int { return cmp.Compare(number(a), number(b)) },
	})
	if err != nil {
		return core.Reply{}, err
	}
	items, err := h.applicationLocations(ctx, call, call.Query.Include, page)
	if err != nil {
		return core.Reply{}, err
	}
	return core.Reply{Body: compat.ApplicationLocationPage{Data: inOrder(items, page), Meta: meta}}, nil
}

// GetLocation is A20.
func (h *Handler) GetLocation(ctx context.Context, call *core.Call) (core.Reply, error) {
	tag, _, err := h.location(ctx, call)
	if err != nil {
		return core.Reply{}, err
	}
	item, err := h.locationItem(ctx, call, tag)
	return core.Reply{Body: item}, err
}

// CreateLocation is A21: a tag that no node needs to have yet.
func (h *Handler) CreateLocation(ctx context.Context, call *core.Call) (core.Reply, error) {
	in, err := core.Decode(call, locationRules)
	if err != nil {
		return core.Reply{}, err
	}
	catalog, err := h.locationCatalog(ctx, call)
	if err != nil {
		return core.Reply{}, err
	}
	tag := strings.ToLower(in.Short.Value)
	if _, taken := catalog.nodes[tag]; taken {
		return core.Reply{}, core.Refuse(shortTaken)
	}
	err = h.Servers.ChangeUnusedNodeTag(ctx, call.Subject, tag, func(ctx context.Context, tx pgx.Tx) error {
		if created, err := h.Identity.LocationCreated(ctx, tx, tag); err != nil {
			return err
		} else if created {
			return core.Refuse(shortTaken)
		}
		return h.Identity.SaveLocation(ctx, tx, tag, longOf(in, nil))
	})
	if errors.Is(err, servers.ErrTagTaken) {
		err = core.Refuse(shortTaken)
	}
	if err != nil {
		return core.Reply{}, err
	}
	item, err := h.locationItem(ctx, call, tag)
	if err != nil {
		return core.Reply{}, err
	}
	meta, err := h.resource(ctx, call, item.Attributes.ID)
	return core.Reply{Body: compat.ApplicationLocationCreated{Attributes: item.Attributes, Meta: meta}}, err
}

// UpdateLocation is A22. Another short name renames the tag on every node.
func (h *Handler) UpdateLocation(ctx context.Context, call *core.Call) (core.Reply, error) {
	tag, catalog, err := h.location(ctx, call)
	if err != nil {
		return core.Reply{}, err
	}
	rules := locationRules
	if tag == identity.Untagged {
		rules = func(compat.LocationRequest) []core.Invalid {
			return []core.Invalid{{Field: "short", Rule: "unchangeable", Detail: "The location of the nodes without a tag cannot be changed."}}
		}
	}
	in, err := core.Decode(call, rules)
	if err != nil {
		return core.Reply{}, err
	}
	newTag := strings.ToLower(in.Short.Value)
	if _, taken := catalog.nodes[newTag]; taken && newTag != tag {
		return core.Reply{}, core.Refuse(shortTaken)
	}
	err = h.Servers.RenameNodeTag(ctx, call.Subject, tag, newTag, func(ctx context.Context, tx pgx.Tx, merged bool) error {
		// The nodes have the new tag already.
		nodes, err := h.Infra.NodesOfTag(ctx, tx, newTag)
		if err != nil {
			return err
		}
		if err := h.sameLocation(ctx, tx, tag, catalog, len(nodes) > 0); err != nil {
			return err
		}
		long := longOf(in, catalog.created[tag].Long)
		if newTag == tag {
			return h.Identity.SaveLocation(ctx, tx, tag, long)
		}
		created, err := h.Identity.LocationCreated(ctx, tx, newTag)
		switch {
		case err != nil:
			return err
		case created && !merged && catalog.everyNode:
			return core.Refuse(shortTaken)
		case created || merged:
			// The key does not see the location of the new tag: it is there
			// with its own number and its long name, which stay.
			return h.Identity.DeleteLocation(ctx, tx, tag)
		}
		return h.Identity.RenameLocation(ctx, tx, tag, newTag, long)
	})
	if errors.Is(err, servers.ErrTagTaken) {
		err = core.Refuse(shortTaken)
	}
	if err != nil {
		return core.Reply{}, err
	}
	item, err := h.locationItem(ctx, call, newTag)
	return core.Reply{Body: item}, err
}

// DeleteLocation is A23.
func (h *Handler) DeleteLocation(ctx context.Context, call *core.Call) (core.Reply, error) {
	tag, catalog, err := h.location(ctx, call)
	if err != nil {
		return core.Reply{}, err
	}
	err = servers.ErrTagTaken // of the nodes without a tag
	if tag != identity.Untagged {
		err = h.Servers.ChangeUnusedNodeTag(ctx, call.Subject, tag, func(ctx context.Context, tx pgx.Tx) error {
			if err := h.sameLocation(ctx, tx, tag, catalog, false); err != nil {
				return err
			}
			return h.Identity.DeleteLocation(ctx, tx, tag)
		})
	}
	if errors.Is(err, servers.ErrTagTaken) {
		err = core.Fail(err, compat.ConditionLocationInUse, compat.ErrorValues{})
	}
	return core.Reply{}, err
}

// sameLocation is the 404 of a location that another request has renamed or
// deleted since the catalog was read. The number alone does not tell: reading
// the catalog gives one that was deleted meanwhile its number again. Without a
// node that has the tag, the location must be a created one.
func (h *Handler) sameLocation(ctx context.Context, tx pgx.Tx, tag string, catalog locationCatalog, tagged bool) error {
	has, err := h.Identity.LocationHasNumber(ctx, tx, tag, catalog.numbers[tag].Number)
	if err == nil && has && !tagged {
		has, err = h.Identity.LocationCreated(ctx, tx, tag)
	}
	if err == nil && !has {
		err = errNotFound
	}
	return err
}

var shortTaken = core.Invalid{Field: "short", Rule: "unique", Detail: "The short has already been taken."}

// locationRules refuses a short name that no tag can have, and a long one that
// no text can be. A tag has small letters only, so capital ones are changed.
func locationRules(in compat.LocationRequest) []core.Invalid {
	var out []core.Invalid
	if short, ok := in.Short.Get(); ok && !infra.ValidTag(strings.ToLower(short)) {
		out = append(out, invalidText("short"))
	}
	if long, ok := in.Long.Get(); ok && !infra.ValidText(long, maxLongName) {
		out = append(out, invalidText("long"))
	}
	return out
}

// maxLongName is the one of the contract.
const maxLongName = 191

// longOf is the long name in a request, or current without one.
func longOf(in compat.LocationRequest, current *string) *string {
	if !in.Long.Set {
		return current
	}
	if long, ok := in.Long.Get(); ok {
		return &long
	}
	return nil
}

// location returns the tag of the location in the path.
func (h *Handler) location(ctx context.Context, call *core.Call) (string, locationCatalog, error) {
	number, ok := identity.Number(call.Params["location"])
	if !ok {
		return "", locationCatalog{}, errNotFound
	}
	catalog, err := h.locationCatalog(ctx, call)
	if err != nil {
		return "", locationCatalog{}, err
	}
	tag, ok := catalog.tagOf(number)
	if !ok {
		return "", locationCatalog{}, errNotFound
	}
	return tag, catalog, nil
}

func (h *Handler) locationItem(ctx context.Context, call *core.Call, tag string) (compat.ApplicationLocationItem, error) {
	items, err := h.applicationLocations(ctx, call, call.Query.Include, []string{tag})
	return items[tag], err
}

// applicationLocations returns locations by their tag (see
// handler_related_servers.go).
func (h *Handler) applicationLocations(ctx context.Context, call *core.Call, next core.Includes, tags []string) (map[string]compat.ApplicationLocationItem, error) {
	catalog, err := h.locationCatalog(ctx, call)
	if err != nil {
		return nil, err
	}
	var nodes []string
	for _, tag := range tags {
		nodes = append(nodes, catalog.nodes[tag]...)
	}
	nodeItems := once(func(ctx context.Context, next core.Includes) (map[string]compat.ApplicationNodeItem, error) {
		return h.applicationNodes(ctx, call, next, nodes)
	})
	serversOf := once(func(ctx context.Context, next core.Includes) (map[string]compat.ApplicationServerList, error) {
		groups, ofNode := map[string][]string{}, map[string][]string{}
		for _, id := range distinct(nodes) {
			if ofNode[id], err = h.serverIDs(ctx, call, servers.AdminListFilter{NodeID: &id}); err != nil {
				return nil, err
			}
		}
		for _, tag := range tags {
			groups[tag] = nil
			for _, id := range catalog.nodes[tag] {
				groups[tag] = append(groups[tag], ofNode[id]...)
			}
		}
		return h.serverLists(ctx, call, next, groups)
	})
	out := make(map[string]compat.ApplicationLocationItem, len(tags))
	for _, tag := range distinct(tags) {
		id, ok := catalog.numbers[tag]
		if !ok {
			continue
		}
		location := compat.ApplicationLocation{ID: id.Number, Short: tagName(tag), Long: catalog.created[tag].Long, CreatedAt: id.CreatedAt, UpdatedAt: id.CreatedAt}
		var rel compat.ApplicationLocationRelationships
		rel.Nodes, err = core.Relate(ctx, next, "nodes", func(ctx context.Context, next core.Includes) (compat.ApplicationNodeList, error) {
			items, err := nodeItems(ctx, next)
			if err != nil {
				return compat.ApplicationNodeList{}, err
			}
			list, err := pick(call, items, catalog.nodes[tag], nodeNumber)
			return compat.ApplicationNodeList{Data: list}, err
		})
		if err != nil {
			return nil, err
		}
		if rel.Servers, err = core.Relate(ctx, next, "servers", one(serversOf, tag)); err != nil {
			return nil, err
		}
		if rel != (compat.ApplicationLocationRelationships{}) {
			location.Relationships = &rel
		}
		out[tag] = compat.ApplicationLocationItem{Attributes: location}
	}
	return out, nil
}
