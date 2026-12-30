package core

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/halvo/halvo/gen/compat"
	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/panel/servers"
)

// The limits of include (D20, D22).
const (
	maxIncludes     = 10
	maxIncludeDepth = 2
)

// includeName is what a name can be; it is not a text of the answer.
var includeName = regexp.MustCompile(`^[A-Za-z0-9_\- ]{1,64}(\.[A-Za-z0-9_\- ]{1,64})*$`)

// Includes are the relationships that an answer shows of one resource. A
// handler gets each of them with Relate, which checks its permission.
type Includes struct {
	call     *Call
	resource string
	// server is the one whose permissions count on a client route.
	server *servers.Server
	asked  map[string][]string // by name what is asked of the next level
	first  bool                // the relationships of what the answer is about
}

// parseIncludes reads include=a,b.c or include[]=a&include[]=b.c. A name that
// the resource does not have is ignored, wherever it is; it changes nothing
// about the others.
func (c *Call) parseIncludes(value any) (Includes, error) {
	var names []string
	list, isList := listOf(value)
	if !isList {
		list = []any{value}
	}
	for _, element := range list {
		text, ok := element.(string)
		if !ok {
			if element != nil {
				return Includes{}, problem.New(apierrors.BadRequest, "")
			}
			continue
		}
		for name := range strings.SplitSeq(text, ",") {
			if name = strings.TrimSpace(name); name != "" {
				names = append(names, name)
			}
		}
	}
	if len(names) > maxIncludes {
		return Includes{}, problem.New(apierrors.BadRequest, "")
	}
	for _, name := range names {
		if !includeName.MatchString(name) || strings.Count(name, ".") >= maxIncludeDepth {
			return Includes{}, problem.New(apierrors.BadRequest, "")
		}
	}
	return Includes{call: c, resource: c.Route.Resource, server: c.Server, asked: group(names), first: true}, nil
}

// group splits names into the first level and what follows.
func group(names []string) map[string][]string {
	out := map[string][]string{}
	for _, name := range names {
		first, rest, nested := strings.Cut(name, ".")
		if out[first] = append(out[first], []string{}...); nested {
			out[first] = append(out[first], rest)
		}
	}
	return out
}

// On returns the same relationships for a server of a list: its permissions
// count.
func (i Includes) On(server *servers.Server) Includes {
	i.server = server
	return i
}

// None returns the relationships of the same resource without those that the
// request asks for: for a handler that needs the resource itself.
func (i Includes) None() Includes {
	i.asked, i.first = nil, false
	return i
}

// recorded are the relationships whose load function stores an event in the
// activity log. A read without a place starts again, which would store it
// twice, or for an answer that nobody gets. So a read takes its place before
// it loads one of them, however small its answer is.
var recorded = []string{"password"}

// Relate returns the relationship name of a resource for its answer: nil when
// it is not asked for and not there by default, the null_resource when the key
// may not read it, and else what load returns. load gets the relationships of
// the next level. A refusal of the native service for the key, and
// ErrWithheld, are the null_resource too. So is a relationship for which the
// contract has a condition: that one needs RelateIf.
//
// In the answer to a write, a relationship that is too large is left out, and
// with it every other one that the request asked for (see Count).
func Relate[T any](ctx context.Context, i Includes, name string, load func(context.Context, Includes) (T, error)) (*compat.Relation[T], error) {
	return relate(ctx, i, name, nil, load)
}

// RelateIf is Relate for a relationship with a condition in the contract. met
// says whether it holds for the resource of this answer; if not, the
// relationship is the null_resource.
func RelateIf[T any](ctx context.Context, i Includes, name string, met bool, load func(context.Context, Includes) (T, error)) (*compat.Relation[T], error) {
	return relate(ctx, i, name, &met, load)
}

// relate has no met when the caller knows of no condition.
func relate[T any](ctx context.Context, i Includes, name string, met *bool, load func(context.Context, Includes) (T, error)) (*compat.Relation[T], error) {
	if i.call == nil {
		return nil, fmt.Errorf("compat: %s has no relationships", name)
	}
	known := compat.Includes(i.resource)
	at := slices.IndexFunc(known, func(c compat.Include) bool { return c.Name == name })
	if at < 0 {
		return nil, fmt.Errorf("compat: %s has no relationship %s", i.resource, name)
	}
	include := known[at]
	if met != nil && include.Condition == "" {
		return nil, fmt.Errorf("compat: %s of %s has no condition", name, i.resource)
	}
	next, asked := i.asked[name]
	if !include.Dialects.Has(i.call.Dialect) || !asked && !include.Default {
		return nil, nil
	}
	if include.Condition != "" && (met == nil || !*met) {
		return compat.Withheld[T](), nil
	}
	if include.Permission != "" {
		if err := i.require(ctx, include.Permission); err != nil {
			return withheld[T](err)
		}
	}
	if slices.Contains(recorded, name) && !i.call.writes() && !i.call.takePlace(ctx) {
		return nil, errNoPlace
	}
	if i.first && !include.Default && i.call.writes() {
		if i.call.bare {
			return nil, nil
		}
		i.call.optional = true
		defer func() { i.call.optional = false }()
	}
	value, err := load(ctx, Includes{call: i.call, resource: include.Resource, server: i.server, asked: group(next)})
	if i.call.optional && errors.Is(err, errListTooLarge) && i.first {
		i.call.bare = true
		return nil, nil
	}
	if err != nil {
		return withheld[T](err)
	}
	return compat.Included(value), nil
}

// require checks a permission of the key where the resource is.
func (i Includes) require(ctx context.Context, p permissions.Permission) error {
	call := *i.call
	call.Server = i.server
	return call.Require(ctx, p)
}

// withheld is the null_resource for a refusal, or the error.
func withheld[T any](err error) (*compat.Relation[T], error) {
	if errors.Is(err, ErrWithheld) || problem.CodeOf(err) == apierrors.Forbidden {
		return compat.Withheld[T](), nil
	}
	return nil, err
}

// ErrWithheld is what the load function of Relate returns for a relationship
// that there is not, or not for this key.
var ErrWithheld = errors.New("compat: withheld")
