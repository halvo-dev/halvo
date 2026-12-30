package core

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"strings"

	"github.com/halvo/halvo/gen/compat"
	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/internal/panel/platform/problem"
)

// readRequest reads the query and the body of a call that may be answered, and
// checks the permission that depends on the body.
func (c *Call) readRequest(ctx context.Context, r *http.Request, body io.Reader) error {
	var err error
	if c.Query, err = c.parseQuery(r); err != nil {
		return err
	}
	switch {
	case c.Route.Request != nil:
		if c.body, err = readBody(r.Header, body); err != nil {
			return err
		}
	case len(c.Route.RawRequest) > 0:
		c.RawBody, c.RawLength = body, r.ContentLength
	}
	return c.requireSignal(ctx)
}

// signalCondition is the condition of a permission that only one signal needs.
const signalCondition = "signal="

// requireSignal checks the permission of the signal that a power request has.
// A signal that is none is refused by Decode.
func (c *Call) requireSignal(ctx context.Context) error {
	for _, conditional := range c.Route.Conditional {
		signal, ok := strings.CutPrefix(conditional.When, signalCondition)
		if !ok {
			continue
		}
		body, _ := c.body.value.(map[string]any)
		if sent, _ := clean(body["signal"]).(string); sent == signal {
			return c.Require(ctx, conditional.Permission)
		}
	}
	return nil
}

// Decode returns the body of a call, which has the type that the contract
// names for the route. The error has every field that breaks a rule of the
// contract, and those that also finds; a handler passes in the rules that need
// a look at the panel, so that one answer has all of them, as upstream. also
// gets the fields that are valid.
func Decode[T any](call *Call, also ...func(T) []Invalid) (T, error) {
	var out T
	invalid, err := call.decode(&out)
	if err != nil {
		return out, err
	}
	for _, find := range also {
		invalid = append(invalid, find(out)...)
	}
	return out, call.refuse(invalid)
}

// decode fills target, a pointer to the type of the body, with the fields that
// keep the rules of the contract and returns the others.
func (c *Call) decode(target any) ([]Invalid, error) {
	if reflect.TypeOf(target) != reflect.PointerTo(reflect.TypeOf(c.Route.Request)) {
		return nil, fmt.Errorf("compat: the body of route %s is no %T", c.Route.ID, target)
	}
	body, ok := c.body.value.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("compat: the body of route %s was not read", c.Route.ID)
	}
	check := checker{dialect: c.Dialect}
	raw, err := json.Marshal(check.object(rulesOf(c.Dialect, c.Route.Fields, paths[c.Route.ID]), "", body))
	if err == nil {
		err = json.Unmarshal(raw, target)
	}
	if err != nil {
		// The cause could quote a value of the body.
		return nil, fmt.Errorf("compat: the body of route %s does not fit %T", c.Route.ID, target)
	}
	return check.invalid, nil
}

// refuse is the refusal of fields in the order of the contract, or nil.
func (c *Call) refuse(invalid []Invalid) error {
	if len(invalid) == 0 {
		return nil
	}
	order := map[string]int{}
	for i, f := range c.Route.Fields {
		order[f.Name] = i + 1
	}
	slices.SortStableFunc(invalid, func(a, b Invalid) int {
		if i, j := order[a.Field], order[b.Field]; i > 0 && j > 0 {
			return cmp.Compare(i, j)
		}
		return 0
	})
	return Refuse(invalid...)
}

// Query are the parameters behind the path that the contract knows.
type Query struct {
	// Page and PerPage are the page of a list, within its bounds.
	Page, PerPage int
	// Filters are the values of each filter: an entity matches one of them.
	Filters map[string][]string
	// Sort is the order that the request asks for, the first key first.
	Sort []SortKey
	// Include are the relationships that the answer shows.
	Include Includes

	values map[string]any
	pairs  []pair
}

// SortKey is one key of a sort order.
type SortKey struct {
	Name string
	Desc bool
}

// Text returns a parameter and whether it was sent.
func (q Query) Text(name string) (string, bool) {
	v, ok := q.values[name].(string)
	return v, ok
}

// Integer returns a parameter with a number and whether it was sent.
func (q Query) Integer(name string) (int64, bool) {
	v, ok := q.values[name].(int64)
	return v, ok
}

// Texts returns the elements of a parameter such as tags[].
func (q Query) Texts(name string) []string { return elements[string](q.values[name]) }

// Integers returns the elements of a parameter such as location_ids[].
func (q Query) Integers(name string) []int64 { return elements[int64](q.values[name]) }

func elements[T any](value any) []T {
	list, _ := value.([]any)
	var out []T
	for _, e := range list {
		if v, ok := e.(T); ok {
			out = append(out, v)
		}
	}
	return out
}

// The parameters of a list and of its relationships.
const (
	pageParam    = "page"
	perPageParam = "per_page"
	sortParam    = "sort"
	filterParam  = "filter"
	includeParam = "include"
)

// parseQuery reads the query. A page that is none is the first one, and the
// size of a page is brought within its bounds; an unknown filter or sort is
// refused, and an unknown parameter ignored (D21).
func (c *Call) parseQuery(r *http.Request) (Query, error) {
	if len(r.URL.RawQuery) > maxQuery {
		return Query{}, problem.New(apierrors.BadRequest, "")
	}
	pairs, err := parsePairs(r.URL.RawQuery)
	if err != nil {
		return Query{}, err
	}
	tree, err := parseForm(r.URL.RawQuery)
	if err != nil {
		return Query{}, err
	}
	sent := tree
	tree, _ = clean(tree).(map[string]any)
	for _, name := range paths[c.Route.ID] {
		if value, ok := sent[name].(string); ok && value != "" {
			tree[name] = value
		}
	}
	q := Query{pairs: pairs, Page: 1}
	var fields []compat.Field
	var filters, sorts []string
	for _, p := range c.Route.Parameters {
		if p.InPath || !p.Dialects.Has(c.Dialect) {
			continue
		}
		filter, isFilter := strings.CutPrefix(p.Name, filterParam+"[")
		switch {
		case isFilter:
			filters = append(filters, strings.TrimSuffix(filter, "]"))
		case p.Name == pageParam:
			const last = 1 << 31
			if n, ok := integerOf(tree[pageParam]); ok && n >= 1 {
				q.Page = int(min(n, last))
			}
		case p.Name == perPageParam:
			n, ok := integerOf(tree[perPageParam])
			if !ok {
				n, _ = integerOf(p.Default)
			}
			q.PerPage = int(min(max(n, *p.Min), *p.Max))
		case p.Name == sortParam:
			sorts = p.Enum
		case p.Name == includeParam:
			if q.Include, err = c.parseIncludes(tree[includeParam]); err != nil {
				return Query{}, err
			}
		default:
			p.Name = strings.Replace(p.Name, "[]", "", 1)
			fields = append(fields, p.Field)
		}
	}
	if q.Filters, err = parseFilters(filters, tree[filterParam]); err != nil {
		return Query{}, err
	}
	if q.Sort, err = parseSort(sorts, tree[sortParam]); err != nil {
		return Query{}, err
	}
	maps.DeleteFunc(tree, func(_ string, value any) bool { return value == nil }) // ?type= is no type
	check := checker{dialect: c.Dialect}
	q.values = check.object(rulesOf(c.Dialect, fields, paths[c.Route.ID]), "", tree)
	if len(check.invalid) > 0 {
		return Query{}, Refuse(check.invalid...)
	}
	return q, nil
}

// parseFilters reads filter[name]=a,b. A route without filters ignores them.
func parseFilters(allowed []string, value any) (map[string][]string, error) {
	sent, _ := value.(map[string]any)
	if len(allowed) == 0 || len(sent) == 0 {
		return nil, nil
	}
	out := map[string][]string{}
	var unknown []string
	for _, name := range sortedKeys(sent) {
		if !slices.Contains(allowed, name) {
			unknown = append(unknown, name)
			continue
		}
		text, ok := sent[name].(string)
		if sent[name] != nil && !ok {
			return nil, problem.New(apierrors.BadRequest, "")
		}
		for part := range strings.SplitSeq(text, ",") {
			if part != "" {
				out[name] = append(out[name], part)
			}
		}
	}
	if len(unknown) > 0 {
		return nil, notAllowed(compat.ConditionUnknownFilter, unknown, allowed)
	}
	return out, nil
}

// parseSort reads sort=-a,b. A route without an order ignores it.
func parseSort(allowed []string, value any) ([]SortKey, error) {
	text, _ := value.(string)
	if len(allowed) == 0 || text == "" {
		return nil, nil
	}
	var out []SortKey
	var unknown []string
	for part := range strings.SplitSeq(text, ",") {
		name, desc := strings.CutPrefix(part, "-")
		switch {
		case name == "":
		case !slices.Contains(allowed, part):
			unknown = append(unknown, name)
		case !slices.ContainsFunc(out, func(k SortKey) bool { return k.Name == name }):
			out = append(out, SortKey{Name: name, Desc: desc})
		}
	}
	if len(unknown) > 0 {
		names := slices.DeleteFunc(slices.Clone(allowed), func(name string) bool { return strings.HasPrefix(name, "-") })
		return nil, notAllowed(compat.ConditionUnknownSort, unknown, names)
	}
	return out, nil
}

func notAllowed(condition compat.Condition, names, allowed []string) error {
	return fail(apierrors.BadRequest, condition, compat.ErrorValues{Names: strings.Join(names, ", "), Allowed: strings.Join(allowed, ", ")})
}

func sortedKeys(m map[string]any) []string { return slices.Sorted(maps.Keys(m)) }
