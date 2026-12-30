package core

import (
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/halvo/halvo/gen/compat"
)

// Bounds of a request path. The longest route has nine segments.
const (
	maxPathBytes    = 2048
	maxPathSegments = 16
	maxParamBytes   = 255
)

// methods are the HTTP methods in the order in which the upstream panels
// list them in Allow.
var methods = []string{
	http.MethodGet, http.MethodHead, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete,
}

// Router finds the route of a request in the inventory of one dialect.
type Router struct{ roots map[compat.Dialect]*segment }

// segment is a node of the path tree.
type segment struct {
	static map[string]*segment
	param  *segment
	routes []pathRoute
}

type pathRoute struct {
	route  *compat.Route
	params []string
}

// NewRouter builds the trees of both dialects.
func NewRouter(routes []compat.Route) (*Router, error) {
	r := &Router{roots: map[compat.Dialect]*segment{compat.Pterodactyl: {}, compat.Pelican: {}}}
	for i := range routes {
		route := &routes[i]
		if !slices.Contains(methods, route.Method) || !Covers(route.Path) {
			return nil, fmt.Errorf("compat: route %s: %s %s", route.ID, route.Method, route.Path)
		}
		for dialect, node := range r.roots {
			if !route.Dialects.Has(dialect) {
				continue
			}
			entry := pathRoute{route: route}
			for part := range strings.SplitSeq(strings.TrimPrefix(route.Path, "/"), "/") {
				if name, ok := strings.CutPrefix(part, "{"); ok {
					entry.params = append(entry.params, strings.TrimSuffix(name, "}"))
					if node.param == nil {
						node.param = &segment{}
					}
					node = node.param
					continue
				}
				if node.static == nil {
					node.static = map[string]*segment{}
				}
				if node.static[part] == nil {
					node.static[part] = &segment{}
				}
				node = node.static[part]
			}
			for _, other := range node.routes {
				if other.route.Method == route.Method {
					return nil, fmt.Errorf("compat: routes %s and %s are the same", other.route.ID, route.ID)
				}
			}
			node.routes = append(node.routes, entry)
		}
	}
	return r, nil
}

// Match is what the router says about a request. Without a Route the path is
// unknown, or known with other Methods only.
type Match struct {
	Route   *compat.Route
	Params  map[string]string
	Methods []string
}

// Match finds the route of a method and an escaped path. A fixed segment wins
// over a parameter, HEAD is answered by the GET route, and slashes at the end
// do not count, as upstream.
func (r *Router) Match(d compat.Dialect, method, escapedPath string) Match {
	parts, ok := splitPath(escapedPath)
	root := r.roots[d]
	if !ok || root == nil {
		return Match{}
	}
	if method == http.MethodHead {
		method = http.MethodGet
	}
	allowed := map[string]bool{}
	var found Match
	root.walk(parts, nil, func(p pathRoute, values []string) bool {
		allowed[p.route.Method] = true
		if p.route.Method != method {
			return true
		}
		found = Match{Route: p.route, Params: map[string]string{}}
		for i, name := range p.params {
			found.Params[name] = values[i]
		}
		return false
	})
	if found.Route != nil {
		return found
	}
	return Match{Methods: listMethods(allowed)}
}

// Methods are the methods of an escaped path in both dialects, for a
// preflight, which does not say its dialect (D4).
func (r *Router) Methods(escapedPath string) []string {
	parts, ok := splitPath(escapedPath)
	if !ok {
		return nil
	}
	allowed := map[string]bool{}
	for _, root := range r.roots {
		root.walk(parts, nil, func(p pathRoute, _ []string) bool {
			allowed[p.route.Method] = true
			return true
		})
	}
	return listMethods(allowed)
}

func listMethods(allowed map[string]bool) []string {
	if allowed[http.MethodGet] {
		allowed[http.MethodHead] = true
	}
	var out []string
	for _, m := range methods {
		if allowed[m] {
			out = append(out, m)
		}
	}
	return out
}

// walk calls visit for every route of the path until visit returns false.
func (s *segment) walk(parts, values []string, visit func(pathRoute, []string) bool) bool {
	if len(parts) == 0 {
		for _, route := range s.routes {
			if !visit(route, values) {
				return false
			}
		}
		return true
	}
	if next := s.static[parts[0]]; next != nil && !next.walk(parts[1:], values, visit) {
		return false
	}
	if s.param != nil && parts[0] != "" {
		return s.param.walk(parts[1:], append(slices.Clip(values), parts[0]), visit)
	}
	return true
}

// splitPath splits and decodes a path within its bounds.
func splitPath(escaped string) ([]string, bool) {
	if len(escaped) > maxPathBytes {
		return nil, false
	}
	parts := strings.Split(strings.Trim(escaped, "/"), "/")
	if len(parts) > maxPathSegments {
		return nil, false
	}
	for i, part := range parts {
		value, err := url.PathUnescape(part)
		if err != nil || len(value) > maxParamBytes || !utf8.ValidString(value) || strings.ContainsFunc(value, unicode.IsControl) {
			return nil, false
		}
		parts[i] = value
	}
	return parts, true
}
