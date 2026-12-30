package core

import (
	"cmp"
	"context"
	"errors"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/halvo/halvo/gen/compat"
	apierrors "github.com/halvo/halvo/gen/errors"
)

// The limits of a list, which is read as a whole to sort it by number (D21).
const (
	maxItems = 100_000
	maxWalk  = 10 * time.Second
)

var errListTooLarge = fail(apierrors.BadRequest, compat.ConditionListTooLarge, compat.ErrorValues{})

// Walk reads a native list to its end: next returns the items behind a cursor
// that match the filters of the request, first those behind "", and the cursor
// of the rest or "". A list that is too large is refused.
func Walk[T any](ctx context.Context, next func(ctx context.Context, cursor string) (items []T, following string, err error)) ([]T, error) {
	limited, cancel := context.WithTimeoutCause(ctx, maxWalk, errListTooLarge)
	defer cancel()
	var out []T
	for cursor := ""; ; {
		items, following, err := next(limited, cursor)
		if limited.Err() != nil && ctx.Err() == nil {
			return nil, context.Cause(limited)
		}
		if err != nil {
			return nil, err
		}
		if out = append(out, items...); len(out) > maxItems {
			return nil, errListTooLarge
		}
		if following == "" {
			return out, nil
		}
		if following == cursor {
			return nil, errors.New("compat: a list does not end")
		}
		cursor = following
	}
}

// Paginate sorts the items of a list and returns the page that the request
// asks for with its description. keys compares two items by a key of sort;
// without one, and between equal items, the number decides (D21).
func Paginate[T any](ctx context.Context, call *Call, items []T, number func(T) int64, keys map[string]func(a, b T) int) ([]T, compat.PaginationMeta, error) {
	q := call.Query
	if q.PerPage < 1 {
		return nil, compat.PaginationMeta{}, errors.New("compat: route " + call.Route.ID + " has no pages")
	}
	order := make([]func(a, b T) int, 0, len(q.Sort)+1)
	for _, key := range q.Sort {
		compare, ok := keys[key.Name]
		if !ok {
			return nil, compat.PaginationMeta{}, errors.New("compat: route " + call.Route.ID + " has no order " + key.Name)
		}
		if key.Desc {
			ascending := compare
			compare = func(a, b T) int { return ascending(b, a) }
		}
		order = append(order, compare)
	}
	order = append(order, func(a, b T) int { return cmp.Compare(number(a), number(b)) })
	sorted := slices.Clone(items)
	slices.SortStableFunc(sorted, func(a, b T) int {
		for _, compare := range order {
			if c := compare(a, b); c != 0 {
				return c
			}
		}
		return 0
	})
	first := min((q.Page-1)*q.PerPage, len(sorted))
	page := sorted[first:min(first+q.PerPage, len(sorted))]
	meta, err := call.pagination(ctx, len(sorted), len(page))
	return page, meta, err
}

func (c *Call) pagination(ctx context.Context, total, count int) (compat.PaginationMeta, error) {
	q := c.Query
	pages := max((total+q.PerPage-1)/q.PerPage, 1)
	p := compat.Pagination{Total: int64(total), Count: int64(count), PerPage: int64(q.PerPage), CurrentPage: int64(q.Page), TotalPages: int64(pages)}
	base, err := c.publicURL(ctx)
	if err != nil {
		return compat.PaginationMeta{}, err
	}
	if q.Page > 1 {
		p.Links.Previous = new(c.pageLink(base, q.Page-1))
	}
	if q.Page < pages {
		p.Links.Next = new(c.pageLink(base, q.Page+1))
	}
	return compat.PaginationMeta{Pagination: p}, nil
}

// pageLink is the address of another page under the configured address of the
// panel, never under the Host of the request (D18). On the client API it keeps
// the other parameters of the request, on the application API it does not, as
// upstream.
func (c *Call) pageLink(base *url.URL, page int) string {
	link := strings.TrimSuffix(base.String(), "/") + c.path + "?"
	if isClientRoute(c.Route) {
		index := map[string]int{}
		for _, p := range c.Query.pairs {
			if p.name == pageParam {
				continue
			}
			key := p.name
			for _, k := range p.keys {
				if k == "" {
					k = strconv.Itoa(index[key])
					index[key]++
				}
				key += "[" + k + "]"
			}
			link += url.QueryEscape(key) + "=" + url.QueryEscape(p.value) + "&"
		}
	}
	return link + pageParam + "=" + strconv.Itoa(page)
}
