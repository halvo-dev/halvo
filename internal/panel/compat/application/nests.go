package application

import (
	"context"
	"slices"

	"github.com/halvo/halvo/gen/compat"
	"github.com/halvo/halvo/internal/panel/compat/core"
	"github.com/halvo/halvo/internal/panel/compat/identity"
	"github.com/halvo/halvo/internal/panel/eggs"
	"github.com/halvo/halvo/internal/panel/servers"
)

// A nest is a tag of eggs (SPEC-0016 D16). There is one while an egg has the
// tag; its number belongs to the text of the tag for ever.

// ListNests is A43.
func (h *Handler) ListNests(ctx context.Context, call *core.Call) (core.Reply, error) {
	catalog, err := h.nestCatalog(ctx, call)
	if err != nil {
		return core.Reply{}, err
	}
	page, meta, err := core.Paginate(ctx, call, keys(catalog.eggs), func(tag string) int64 { return catalog.numbers[tag].Number }, nil)
	if err != nil {
		return core.Reply{}, err
	}
	items, err := h.applicationNests(ctx, call, call.Query.Include, page)
	if err != nil {
		return core.Reply{}, err
	}
	return core.Reply{Body: compat.ApplicationNestPage{Data: inOrder(items, page), Meta: meta}}, nil
}

// GetNest is A44.
func (h *Handler) GetNest(ctx context.Context, call *core.Call) (core.Reply, error) {
	tag, _, err := h.nest(ctx, call)
	if err != nil {
		return core.Reply{}, err
	}
	items, err := h.applicationNests(ctx, call, call.Query.Include, []string{tag})
	if err != nil {
		return core.Reply{}, err
	}
	return core.Reply{Body: items[tag]}, nil
}

// ListNestEggs is A45: every egg with the tag, without pages, as upstream.
func (h *Handler) ListNestEggs(ctx context.Context, call *core.Call) (core.Reply, error) {
	_, members, err := h.nest(ctx, call)
	if err != nil {
		return core.Reply{}, err
	}
	return h.eggList(ctx, call, eggIDs(members))
}

// GetNestEgg is A46. An egg without the tag is not in the nest.
func (h *Handler) GetNestEgg(ctx context.Context, call *core.Call) (core.Reply, error) {
	id, err := h.nativeID(ctx, call, identity.Egg, "egg")
	if err != nil {
		return core.Reply{}, err
	}
	_, members, err := h.nest(ctx, call)
	if err != nil {
		return core.Reply{}, err
	}
	if !slices.Contains(eggIDs(members), id) {
		return core.Reply{}, errNotFound
	}
	return h.egg(ctx, call, id)
}

// nestTags are the nests of an egg with tags.
func nestTags(tags []string) []string {
	if len(tags) == 0 {
		return []string{identity.Untagged}
	}
	return tags
}

// nestCatalog are the nests that there are.
type nestCatalog struct {
	numbers map[string]identity.ID
	eggs    map[string][]eggs.Summary
}

func (h *Handler) nestCatalog(ctx context.Context, call *core.Call) (nestCatalog, error) {
	all, err := h.allEggs(ctx, call)
	if err != nil {
		return nestCatalog{}, err
	}
	out := nestCatalog{eggs: map[string][]eggs.Summary{}}
	for _, e := range all {
		for _, tag := range nestTags(e.Tags) {
			out.eggs[tag] = append(out.eggs[tag], e)
		}
	}
	out.numbers, err = h.Identity.Assign(ctx, identity.Nest, keys(out.eggs)...)
	return out, err
}

// nest returns the nest in the path and its eggs.
func (h *Handler) nest(ctx context.Context, call *core.Call) (string, []eggs.Summary, error) {
	number, ok := identity.Number(call.Params["nest"])
	if !ok {
		return "", nil, errNotFound
	}
	catalog, err := h.nestCatalog(ctx, call)
	if err != nil {
		return "", nil, err
	}
	for tag, id := range catalog.numbers {
		if id.Number == number {
			return tag, catalog.eggs[tag], nil
		}
	}
	return "", nil, errNotFound
}

// applicationNests returns nests by their tag (see
// handler_related_servers.go).
func (h *Handler) applicationNests(ctx context.Context, call *core.Call, next core.Includes, tags []string) (map[string]compat.ApplicationNestItem, error) {
	numbers, err := h.Identity.Assign(ctx, identity.Nest, tags...)
	if err != nil {
		return nil, err
	}
	members := once(func(ctx context.Context, _ core.Includes) (map[string][]eggs.Summary, error) {
		catalog, err := h.nestCatalog(ctx, call)
		return catalog.eggs, err
	})
	eggItems := once(func(ctx context.Context, next core.Includes) (map[string]compat.ApplicationEggItem, error) {
		byTag, err := members(ctx, next)
		if err != nil {
			return nil, err
		}
		var all []string
		for tag := range numbers {
			all = append(all, eggIDs(byTag[tag])...)
		}
		return h.applicationEggs(ctx, call, next, all)
	})
	serversOf := once(func(ctx context.Context, next core.Includes) (map[string]compat.ApplicationServerList, error) {
		byTag, err := members(ctx, next)
		if err != nil {
			return nil, err
		}
		return h.serversOfNests(ctx, call, next, numbers, byTag)
	})
	out := make(map[string]compat.ApplicationNestItem, len(numbers))
	for tag, id := range numbers {
		nest := compat.ApplicationNest{ID: id.Number, UUID: identity.NestUUID(tag), Name: tagName(tag), CreatedAt: id.CreatedAt, UpdatedAt: id.CreatedAt}
		var rel compat.ApplicationNestRelationships
		rel.Eggs, err = core.Relate(ctx, next, "eggs", func(ctx context.Context, next core.Includes) (compat.ApplicationEggList, error) {
			items, err := eggItems(ctx, next)
			if err != nil {
				return compat.ApplicationEggList{}, err
			}
			byTag, err := members(ctx, next)
			if err != nil {
				return compat.ApplicationEggList{}, err
			}
			list, err := pick(call, items, eggIDs(byTag[tag]), eggNumber)
			return compat.ApplicationEggList{Data: list}, err
		})
		if err != nil {
			return nil, err
		}
		if rel.Servers, err = core.Relate(ctx, next, "servers", one(serversOf, tag)); err != nil {
			return nil, err
		}
		if rel != (compat.ApplicationNestRelationships{}) {
			nest.Relationships = &rel
		}
		out[tag] = compat.ApplicationNestItem{Attributes: nest}
	}
	return out, nil
}

// serversOfNests are the servers of each nest that the key may read.
func (h *Handler) serversOfNests(ctx context.Context, call *core.Call, next core.Includes, tags map[string]identity.ID, members map[string][]eggs.Summary) (map[string]compat.ApplicationServerList, error) {
	groups, ofEgg := map[string][]string{}, map[string][]string{}
	for tag := range tags {
		groups[tag] = nil
		for _, e := range members[tag] {
			if _, read := ofEgg[e.ID]; !read && e.ServerCount > 0 {
				list, err := h.serverIDs(ctx, call, servers.AdminListFilter{EggID: &e.ID})
				if err != nil {
					return nil, err
				}
				ofEgg[e.ID] = list
			}
			groups[tag] = append(groups[tag], ofEgg[e.ID]...)
		}
	}
	return h.serverLists(ctx, call, next, groups)
}

// tagName is the name of a nest or a location.
func tagName(tag string) string {
	if tag == identity.Untagged {
		return identity.UntaggedName
	}
	return tag
}
