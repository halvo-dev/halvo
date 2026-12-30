package client_test

import (
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/halvo/halvo/gen/compat"
	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/paneltest"
)

// partsOfServers are the routes of a dialect for the parts of a server that
// TASK-0531 has: files, schedules, network, subusers, databases, backups,
// startup and settings.
func partsOfServers(d compat.Dialect) []*compat.Route {
	var out []*compat.Route
	for _, r := range compat.Routes() {
		if n, err := strconv.Atoi(strings.TrimPrefix(r.ID, "C")); err == nil && n >= 24 && n <= 73 && r.Dialects.Has(d) {
			out = append(out, &r)
		}
	}
	return out
}

// routePath is the path of a route for a server, with a part that no server
// has.
func routePath(r *compat.Route, server string) string {
	return strings.NewReplacer("{server}", strings.TrimPrefix(server, "/api/client/servers/"), "{database}", "1", "{schedule}", "1", "{task}", "1", "{allocation}", "1",
		"{user}", "00000000-0000-7000-8000-000000000000", "{backup}", "00000000-0000-7000-8000-000000000000").Replace(r.Path)
}

// written counts what a request could leave behind.
func (w *world) written() int {
	w.t.Helper()
	return w.count(`SELECT (SELECT count(*) FROM servers.commands) + (SELECT count(*) FROM schedules.schedules) + (SELECT count(*) FROM databases.databases) + (SELECT count(*) FROM backups.backups)
		+ (SELECT count(*) FROM linktokens.link_tokens) + (SELECT count(*) FROM infra.allocations WHERE server_id IS NOT NULL) + (SELECT count(*) FROM river_job)`)
}

// On every route a server that the user may not see has the answer of one
// that does not exist, and a request without a body does not tell them apart
// either.
//
// Task: TASK-0531 AC-01 (S-01, T-A07)
func TestAttackPartsOfServersOfOthers(t *testing.T) {
	both(t, func(t *testing.T, d compat.Dialect) {
		w := newWorld(t, d, paneltest.Options{})
		before := w.written()
		routes := partsOfServers(d)
		if len(routes) < 40 {
			t.Fatalf("%d routes", len(routes))
		}
		for _, r := range routes {
			for name, server := range map[string]string{"of a stranger": w.path("Gamma"), "that does not exist": "00000000"} {
				refused(t, r.ID+" "+name, w.send(t, w.owner, r.Method, routePath(r, server), nil), http.StatusNotFound, "NotFoundHttpException", noServer)
			}
		}
		if n := w.written(); n != before {
			t.Errorf("%d entries, want %d", n, before)
		}
	})
}

// A subuser who has every permission but one that a route needs is refused
// there, before the panel reads the request or asks the node.
//
// Task: TASK-0531 AC-01
// Task: TASK-0531 AC-02 (S-01)
func TestAttackPartsWithoutThePermission(t *testing.T) {
	both(t, func(t *testing.T, d compat.Dialect) {
		w := newWorld(t, d, paneltest.Options{})
		var every []permissions.Permission
		for _, p := range permissions.All() {
			if strings.HasPrefix(string(p), "server.") {
				every = append(every, p)
			}
		}
		before := w.written()
		for _, r := range partsOfServers(d) {
			if len(r.Permissions) == 0 && r.ID != "C33" { // TestAttackWriteWithOnePermission
				t.Errorf("%s needs no permission", r.ID)
			}
			for _, needed := range r.Permissions {
				var rest []string
				for _, p := range every {
					if !slices.Contains(permissions.Expand(p), needed) {
						rest = append(rest, string(p))
					}
				}
				if len(rest) < 20 {
					t.Fatalf("%s: %d permissions are left", r.ID, len(rest))
				}
				w.only(w.member, rest...)
				refused(t, r.ID+" without "+string(needed), w.send(t, w.member, r.Method, routePath(r, w.path("Alpha")), nil), http.StatusForbidden, "AccessDeniedHttpException", forbidden)
			}
		}
		if n := w.written(); n != before {
			t.Errorf("%d entries, want %d", n, before)
		}
	})
}
