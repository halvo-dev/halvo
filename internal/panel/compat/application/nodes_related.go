package application

import (
	"cmp"
	"context"
	"log/slog"
	"maps"
	"math"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/halvo/halvo/gen/compat"
	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/internal/panel/compat/core"
	"github.com/halvo/halvo/internal/panel/compat/identity"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/panel/servers"
	"github.com/halvo/halvo/internal/shared/ids"
)

// What the routes of this package have in common.

// nativePage is the size of the pages in which a native list is read.
const nativePage = 100

// errNotFound is the 404 of a number without an entity.
var errNotFound = problem.New(apierrors.NotFound, "")

// nativeID returns the native ID behind the number in a parameter of the path.
// The number says nothing about permissions: the native service decides them.
func (h *Handler) nativeID(ctx context.Context, call *core.Call, kind identity.Kind, param string) (string, error) {
	number, ok := identity.Number(call.Params[param])
	if !ok {
		return "", errNotFound
	}
	id, ok, err := h.Identity.NativeID(ctx, kind, number)
	if err == nil && !ok {
		err = errNotFound
	}
	return id, err
}

// retire ends the number of an entity that was just deleted. The job of the
// numbers does it later if this fails, so the answer stays a success.
func (h *Handler) retire(ctx context.Context, kind identity.Kind, id string) {
	if err := h.Identity.Retire(context.WithoutCancel(ctx), kind, id); err != nil {
		h.Logger.LogAttrs(ctx, slog.LevelWarn, "compat: number not retired", slog.String("kind", string(kind)), slog.String("error", err.Error()))
	}
}

// loader loads a relationship of several items of an answer by native ID.
type loader[T any] func(ctx context.Context, next core.Includes) (map[string]T, error)

// once returns load, whose result for the first item serves the others, too: a
// list asks the native services once, not for every item.
func once[T any](load loader[T]) loader[T] {
	var out map[string]T
	var err error
	done := false
	return func(ctx context.Context, next core.Includes) (map[string]T, error) {
		if !done {
			out, err = load(ctx, next)
			done = true
		}
		return out, err
	}
}

// one is the load function of core.Relate for the relationship to id, or for
// the list under id. Without it the relationship is withheld.
func one[T any](load loader[T], id string) func(context.Context, core.Includes) (T, error) {
	return func(ctx context.Context, next core.Includes) (T, error) {
		items, err := load(ctx, next)
		item, ok := items[id]
		if err == nil && !ok {
			err = core.ErrWithheld
		}
		return item, err
	}
}

// pick returns the items with the native IDs in the order of their numbers.
// They count towards the size of the answer: an item can be in many lists.
func pick[T any](call *core.Call, items map[string]T, nativeIDs []string, number func(T) int64) ([]T, error) {
	wanted := distinct(nativeIDs)
	if err := core.CountItems[T](call, len(wanted)); err != nil {
		return nil, err
	}
	out := make([]T, 0, len(wanted))
	for _, id := range wanted {
		if item, ok := items[id]; ok {
			out = append(out, item)
		}
	}
	slices.SortFunc(out, func(a, b T) int { return cmp.Compare(number(a), number(b)) })
	return out, nil
}

func distinct(list []string) []string { return slices.Compact(slices.Sorted(slices.Values(list))) }

func keys[T any](m map[string]T) []string { return slices.Sorted(maps.Keys(m)) }

// orEmpty is l, never null.
func orEmpty[T any](l []T) []T {
	if l == nil {
		return []T{}
	}
	return l
}

// serverIDs are the servers that match the filter and that the key may read.
func (h *Handler) serverIDs(ctx context.Context, call *core.Call, f servers.AdminListFilter) ([]string, error) {
	return core.Walk(ctx, func(ctx context.Context, cursor string) ([]string, string, error) {
		f.After, f.Limit = cursor, nativePage
		page, next, err := h.Servers.ListAdmin(ctx, call.Subject, f)
		out := make([]string, len(page))
		for i, s := range page {
			out[i] = s.ID
		}
		return out, next, err
	})
}

// serverLists returns the relationship servers of several items: groups are
// their servers.
func (h *Handler) serverLists(ctx context.Context, call *core.Call, next core.Includes, groups map[string][]string) (map[string]compat.ApplicationServerList, error) {
	var all []string
	for _, group := range groups {
		all = append(all, group...)
	}
	items, err := h.applicationServers(ctx, call, next, all)
	if err != nil {
		return nil, err
	}
	out := make(map[string]compat.ApplicationServerList, len(groups))
	for id, group := range groups {
		list, err := pick(call, items, group, serverNumber)
		if err != nil {
			return nil, err
		}
		out[id] = compat.ApplicationServerList{Data: list}
	}
	return out, nil
}

func serverNumber(s compat.ApplicationServerItem) int64 { return s.Attributes.ID }

// inOrder returns the items with the native IDs in the order of nativeIDs,
// which core.Paginate sorted.
func inOrder[T any](items map[string]T, nativeIDs []string) []T {
	out := make([]T, 0, len(nativeIDs))
	for _, id := range nativeIDs {
		if item, ok := items[id]; ok {
			out = append(out, item)
		}
	}
	return out
}

// firstError returns the first error that is one.
func firstError(list ...error) error {
	for _, err := range list {
		if err != nil {
			return err
		}
	}
	return nil
}

// partial reports whether a value matches a filter of a request, if there is
// one: it contains one of the texts, without regard to case.
func partial(call *core.Call, filter, value string) bool {
	wanted, ok := call.Query.Filters[filter]
	return !ok || slices.ContainsFunc(wanted, func(text string) bool { return strings.Contains(strings.ToLower(value), strings.ToLower(text)) })
}

// createdAt is when an entity was created, for one that has no time of its own.
func createdAt(prefix ids.Prefix, nativeID string) (time.Time, error) {
	u, err := ids.Parse(prefix, nativeID)
	return u.Time(), err
}

// narrow is n within int32: a native service refuses what is out of its
// bounds, and those are smaller.
func narrow(n int64) int32 {
	return int32(min(max(n, math.MinInt32), math.MaxInt32))
}

func narrowed(v compat.Optional[int64]) *int32 {
	n, ok := v.Get()
	if !ok {
		return nil
	}
	return new(narrow(n))
}

// resource is the address of a new entity (D18), which is below the path of
// the request.
func (h *Handler) resource(ctx context.Context, call *core.Call, number int64) (compat.ResourceMeta, error) {
	base, err := h.PublicURL(ctx)
	if err != nil {
		return compat.ResourceMeta{}, err
	}
	path := call.Route.Path
	for name, value := range call.Params {
		path = strings.ReplaceAll(path, "{"+name+"}", url.PathEscape(value))
	}
	return compat.ResourceMeta{Resource: strings.TrimSuffix(base.String(), "/") + path + "/" + strconv.FormatInt(number, 10)}, nil
}

func text(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}

// withheld is a relationship that upstream names and never fills.
func withheld(ctx context.Context, next core.Includes, name string) (bool, error) {
	relation, err := core.Relate(ctx, next, name, func(context.Context, core.Includes) (struct{}, error) { return struct{}{}, core.ErrWithheld })
	return relation != nil, err
}

// unknownNumber refuses the number of an entity that there is not.
func unknownNumber(field string) core.Invalid {
	return core.Invalid{Field: field, Rule: "exists", Detail: "The selected " + strings.ReplaceAll(field, "_", " ") + " is invalid."}
}
