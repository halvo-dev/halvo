package application_test

import (
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"

	genactivity "github.com/halvo/halvo/gen/activity"
	"github.com/halvo/halvo/gen/compat"
	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/compat/core/coretest"
	"github.com/halvo/halvo/internal/panel/paneltest"
)

// mine are the routes of users, servers, roles and webhooks that a dialect has
// and Halvo carries out.
func mine(d compat.Dialect) (routes []compat.Route) {
	for _, route := range compat.Routes() {
		number, _ := strconv.Atoi(strings.TrimPrefix(route.ID, "A"))
		if strings.HasPrefix(route.ID, "A") && (number <= 8 || number >= 24 && number <= 37 || number >= 72) && route.Dialects.Has(d) && route.Mapping != compat.NotApplicable {
			routes = append(routes, route)
		}
	}
	return routes
}

// Every route of users, servers, roles and webhooks refuses a key without its
// permission, and a key of a user who does not hold it, before it looks at the
// request: also an object that does not exist answers 403. Nothing changes.
//
// Task: TASK-0528 AC-02, negative case 1
func TestAttackKeysNeedThePermission(t *testing.T) {
	both(t, func(t *testing.T, d compat.Dialect) {
		w := newWorld(t, d)
		w.seedUsers()
		w.seed()
		if d == compat.Pelican {
			w.seedRoles()
			answer(t, w.send("A91/create", w.root, body(t, map[string]any{"events": []string{string(genactivity.AdminServerCreate)}})), http.StatusCreated)
		}
		state := func() string {
			t.Helper()
			var webhooks string
			w.must(w.Pool.QueryRow(t.Context(), `SELECT coalesce(string_agg(w::text, '|'), '') FROM webhooks.webhooks w`).Scan(&webhooks))
			return w.state() + w.accounts() + webhooks
		}
		routes := mine(d)
		creators := map[permissions.Permission]string{}
		for _, route := range routes {
			for _, missing := range route.Permissions {
				creators[missing] = "without-" + strings.NewReplacer("admin.", "", ".", "-", "_", "-").Replace(string(missing))
			}
		}
		without := map[permissions.Permission]paneltest.User{}
		for missing, name := range creators {
			without[missing] = w.role(name, authz.AllNodes(), slices.DeleteFunc(coretest.Without(permissions.AdminScope, missing), func(p permissions.Permission) bool {
				described, _ := permissions.Describe(p)
				return !slices.Contains(described.GrantableTo, "admin_role")
			})...)
		}
		before, refusals := state(), 0
		for _, route := range routes {
			for _, missing := range route.Permissions {
				for _, number := range []string{"1", "4711"} {
					path := strings.TrimPrefix(route.Path, "/api/application")
					for _, parameter := range route.Parameters {
						path = strings.ReplaceAll(path, "{"+parameter.Name+"}", number)
					}
					if strings.Contains(path, "{") {
						t.Fatalf("%s: %s", route.ID, path)
					}
					var in any
					if route.Method == http.MethodPost || route.Method == http.MethodPatch {
						in = map[string]any{}
					}
					if res := w.callAs(w.root, route.ID, route.Method, path, in, coretest.Without(permissions.AdminScope, missing)...); res.Code != http.StatusForbidden {
						t.Errorf("%s %s, a key without %s: %d %s", route.ID, path, missing, res.Code, res.Body)
					}
					if res := w.callAs(without[missing], route.ID, route.Method, path, in); res.Code != http.StatusForbidden {
						t.Errorf("%s %s, a creator without %s: %d %s", route.ID, path, missing, res.Code, res.Body)
					}
					refusals++
				}
			}
		}
		if want := map[compat.Dialect]int{compat.Pterodactyl: 34, compat.Pelican: 70}[d]; refusals < want {
			t.Errorf("%d refusals, want at least %d", refusals, want)
		}
		if state() != before {
			t.Error("a refused request changed something")
		}
	})
}
