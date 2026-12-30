package client_test

import (
	"net/http"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/halvo/halvo/gen/compat"
	"github.com/halvo/halvo/internal/panel/paneltest"
)

// The permissions and the account answer as recorded. Pterodactyl clients get
// Halvo's own descriptions of the permissions: the names are what the
// recording proves.
//
// Task: TASK-0530 AC-01
func TestAccountAsRecorded(t *testing.T) {
	both(t, func(t *testing.T, d compat.Dialect) {
		w := newWorld(t, d, paneltest.Options{})
		w.replay(t, "C03/account", w.owner, nil)
		w.replay(t, "C03/account-admin", w.admin, nil)

		if d == compat.Pelican { // a set of names, in the order of Halvo's contract
			names := func(o object) object {
				slices.SortFunc(o.attributes()["permissions"].([]any), func(a, b any) int { return strings.Compare(a.(string), b.(string)) })
				return o
			}
			compare(t, "C02/list", "", map[string]any(names(w.get(t, w.member, "/api/client/permissions"))), map[string]any(names(w.recorded("C02/list"))))
			return
		}
		groups := func(o object) map[string]any { return o.attributes()["permissions"].(map[string]any) }
		got, want := groups(w.get(t, w.member, "/api/client/permissions")), groups(w.recorded("C02/list"))
		for _, set := range []map[string]any{got, want} {
			for name, group := range set {
				g := group.(map[string]any)
				if text, _ := g["description"].(string); text == "" {
					t.Errorf("the group %s has no description", name)
				}
				delete(g, "description")
				for key, text := range g["keys"].(map[string]any) {
					if text == "" {
						t.Errorf("%s.%s has no description", name, key)
					}
					g["keys"].(map[string]any)[key] = true
				}
			}
		}
		compare(t, "C02/list", "", got, want)
	})
}

// The routes of the account that Halvo does not have for a key are refused
// for every compatible key, also for one of a root admin, and before the
// request is read.
//
// Task: TASK-0530 AC-03 (SPEC-0016 D38)
func TestAccountRoutesWithoutAKey(t *testing.T) {
	want := map[compat.Dialect]string{
		compat.Pterodactyl: "C04 C05 C06 C08 C09 C11 C12 C13 C14 C15 C16",
		compat.Pelican:     "C07 C08 C09 C11 C12 C13 C14 C15 C17",
	}
	both(t, func(t *testing.T, d compat.Dialect) {
		w := newWorld(t, d, paneltest.Options{})
		var routes []string
		accounts := func() (all string) {
			w.must(w.Pool.QueryRow(t.Context(), `SELECT (SELECT string_agg(concat_ws(' ', id, username, email, password_hash), '|' ORDER BY id) FROM auth.users) ||
				(SELECT string_agg(id, '|' ORDER BY id) FROM auth.api_keys) || (SELECT count(*) FROM auth.ssh_keys)`).Scan(&all))
			return all
		}
		before := accounts()
		for _, route := range compat.Routes() {
			if route.Mapping != compat.NotApplicable || !strings.HasPrefix(route.Path, "/api/client/") || !route.Dialects.Has(d) {
				continue
			}
			routes = append(routes, route.ID)
			path := pathParam.ReplaceAllString(route.Path, "x")
			for _, u := range []paneltest.User{w.owner, w.admin} {
				refused(t, route.ID+" of "+u.Username, w.send(t, u, route.Method, path, "{"), http.StatusForbidden, "AccessDeniedHttpException", "")
			}
		}
		if after := accounts(); after != before {
			t.Error("a refused route changed something")
		}
		if got := strings.Join(routes, " "); got != want[d] {
			t.Errorf("routes %s, want %s", got, want[d])
		}
	})
}

var pathParam = regexp.MustCompile(`\{[a-z_]+\}`)
