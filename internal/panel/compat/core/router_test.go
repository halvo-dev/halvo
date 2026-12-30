package core_test

import (
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/halvo/halvo/gen/compat"
	"github.com/halvo/halvo/internal/panel/compat/core"
)

func newRouter(t testing.TB) *core.Router {
	t.Helper()
	r, err := core.NewRouter(compat.Routes())
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// Every route of the inventory is found in its dialects with its parameters,
// and in the other one only if that has the same method and path.
//
// Task: TASK-0527 AC-01
func TestRouterFindsEveryRoute(t *testing.T) {
	router := newRouter(t)
	routes := compat.Routes()
	has := func(d compat.Dialect, method, path string) bool {
		return slices.ContainsFunc(routes, func(r compat.Route) bool {
			return r.Dialects.Has(d) && r.Method == method && param.ReplaceAllString(r.Path, "{}") == param.ReplaceAllString(path, "{}")
		})
	}
	for _, route := range routes {
		want := map[string]string{}
		path := param.ReplaceAllStringFunc(route.Path, func(name string) string {
			name = strings.Trim(name, "{}")
			want[name] = "v-" + name
			return want[name]
		})
		for _, d := range []compat.Dialect{compat.Pterodactyl, compat.Pelican} {
			for _, suffix := range []string{"", "/", "//"} {
				match := router.Match(d, route.Method, path+suffix)
				switch {
				case route.Dialects.Has(d):
					if match.Route == nil || match.Route.ID != route.ID || !maps.Equal(match.Params, want) {
						t.Errorf("%s: %s %s is %+v", d, route.Method, path+suffix, match)
					}
				case !has(d, route.Method, route.Path) && match.Route != nil && match.Route.ID[0] == route.ID[0] &&
					param.ReplaceAllString(match.Route.Path, "{}") == param.ReplaceAllString(route.Path, "{}"):
					t.Errorf("%s has route %s", d, route.ID)
				}
			}
			if route.Method == http.MethodGet && route.Dialects.Has(d) && router.Match(d, http.MethodHead, path).Route == nil {
				t.Errorf("%s: no HEAD for %s", d, route.ID)
			}
		}
	}
}

// Task: TASK-0527 AC-01
func TestRouterMatch(t *testing.T) {
	router := newRouter(t)
	for _, tc := range []struct {
		dialect      compat.Dialect
		method, path string
		id           string
		params       map[string]string
		methods      string
	}{
		{dialect: compat.Pelican, method: "GET", path: "/api/application/nodes/deployable", id: "A10"},
		{dialect: compat.Pelican, method: "GET", path: "/api/application/nodes/7", id: "A11", params: map[string]string{"node": "7"}},
		{dialect: compat.Pterodactyl, method: "GET", path: "/api/application/users/external/a%2Fb%20c", id: "A03", params: map[string]string{"external_id": "a/b c"}},
		{dialect: compat.Pelican, method: "DELETE", path: "/api/application/eggs/uuid/x", id: "A52", params: map[string]string{"uuid": "x"}},
		// "external" is a server like any other where only that route fits.
		{dialect: compat.Pterodactyl, method: "DELETE", path: "/api/application/servers/external/force", id: "A37",
			params: map[string]string{"server": "external", "force": "force"}},
		{dialect: compat.Pterodactyl, method: "PUT", path: "/api/application/users/7", methods: "GET, HEAD, PATCH, DELETE"},
		{dialect: compat.Pterodactyl, method: "OPTIONS", path: "/api/client", methods: "GET, HEAD"},
		{dialect: compat.Pterodactyl, method: "get", path: "/api/client", methods: "GET, HEAD"},
		{dialect: compat.Pterodactyl, method: "GET", path: "/api/client/servers"},
		{dialect: compat.Pterodactyl, method: "GET", path: "/api/client/servers//resources"},
		{dialect: compat.Pterodactyl, method: "GET", path: "/api/client/servers/x/console-token"},
		{dialect: compat.Pterodactyl, method: "GET", path: "/api/client/servers/%zz"},
		{dialect: compat.Pterodactyl, method: "GET", path: "/api/client/servers/%ff"},
		{dialect: compat.Pterodactyl, method: "GET", path: "/api/client/servers/a%00b"},
		{dialect: compat.Pterodactyl, method: "GET", path: "/api/client/servers/" + strings.Repeat("a", 256)},
		{dialect: compat.Pterodactyl, method: "GET", path: "/api/client/servers/" + strings.Repeat("a", 255), id: "C18",
			params: map[string]string{"server": strings.Repeat("a", 255)}},
		{dialect: compat.Both, method: "GET", path: "/api/client"},
		{dialect: 0, method: "GET", path: "/api/client"},
	} {
		match := router.Match(tc.dialect, tc.method, tc.path)
		id := ""
		if match.Route != nil {
			id = match.Route.ID
		}
		if id != tc.id || !maps.Equal(match.Params, tc.params) || strings.Join(match.Methods, ", ") != tc.methods {
			t.Errorf("%s %s: %s %v %v", tc.method, tc.path, id, match.Params, match.Methods)
		}
	}
}

// Two routes with the same method and path, and one outside of the two
// prefixes, are refused.
//
// Task: TASK-0527 AC-01
func TestRouterRefusesBadRoutes(t *testing.T) {
	for name, routes := range map[string][]compat.Route{
		"same path": {
			{ID: "X1", Dialects: compat.Both, Method: "GET", Path: "/api/client/{a}"},
			{ID: "X2", Dialects: compat.Pelican, Method: "GET", Path: "/api/client/{b}"},
		},
		"another prefix": {{ID: "X1", Dialects: compat.Both, Method: "GET", Path: "/api/system"}},
		"another method": {{ID: "X1", Dialects: compat.Both, Method: "OPTIONS", Path: "/api/client"}},
	} {
		if _, err := core.NewRouter(routes); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
}
