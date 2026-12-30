package client_test

import (
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/halvo/halvo/gen/compat"
	"github.com/halvo/halvo/internal/panel/compat/identity"
	"github.com/halvo/halvo/internal/panel/paneltest"
)

// The list and the details of a server answer as recorded, for the owner, a
// subuser and a root admin.
//
// Task: TASK-0530 AC-01
func TestServersAsRecorded(t *testing.T) {
	both(t, func(t *testing.T, d compat.Dialect) {
		w := newWorld(t, d, paneltest.Options{})
		for _, name := range []string{"list", "page-2", "filter-any", "filter-external-id", "filter-name", "type-admin-as-user"} {
			w.replay(t, "C01/"+name, w.owner, nil)
		}
		for _, name := range []string{"type-admin", "type-admin-all"} {
			w.replay(t, "C01/"+name, w.admin, nil)
		}
		for _, name := range []string{"owner", "by-uuid"} {
			w.replay(t, "C18/"+name, w.owner, nil)
		}
		for _, name := range []string{"subuser", "include-not-permitted"} {
			w.replay(t, "C18/"+name, w.member, nil)
		}
		w.replay(t, "C18/admin", w.admin, nil)
		w.replay(t, "C18/of-another-user", w.owner, nil)
		// Halvo has one answer for a server that does not exist and one that
		// the user may not see.
		w.replay(t, "C18/not-found", w.owner, func(want object) {
			want["errors"].([]any)[0].(map[string]any)["detail"] = noServer
		})

		// The egg is the one of this panel. The list was recorded before the
		// server had a subuser.
		egg := func(want object) { want.relation("egg")["uuid"] = uuidForm }
		w.exec(`DELETE FROM authz.subusers WHERE server_id = $1`, w.servers["Alpha"])
		w.replay(t, "C01/include", w.owner, func(want object) {
			for _, s := range want.list() {
				egg(s)
			}
		})
		w.subuser("Alpha", w.member, "server.console.read", "server.console.command", "server.power.start", "server.files.read")
		w.exec(`UPDATE infra.allocations SET notes = 'Voice chat' WHERE port = 25566 AND server_id = $1`, w.servers["Alpha"])
		w.replay(t, "C18/include", w.owner, func(want object) {
			s := want.attributes()
			egg(s)
			member := object(s["relationships"].(map[string]any)["subusers"].(map[string]any)).list()[0]
			member["uuid"], member["username"] = uuidForm, member["email"] // Halvo does not say who has an account
			if d == compat.Pterodactyl {
				member["identifier"] = regexpOf(`^user_[a-z2-7]{26}$`)
			}
		})
	})
}

// A server in each of its states, and that nothing else answers then.
//
// Task: TASK-0530 AC-01
func TestServerStatesAsRecorded(t *testing.T) {
	both(t, func(t *testing.T, d compat.Dialect) {
		w := newWorld(t, d, paneltest.Options{})
		beta := w.servers["Beta"]
		// What the recorded server had become by then.
		w.exec(`UPDATE servers.servers SET name = 'Beta renamed', description = 'Changed', memory_mib = 160, disk_mib = 1200, cpu_percent = 40, oom_killer = false,
			allocation_limit = 1, backup_limit = 1, database_limit = 1 WHERE id = $1`, beta)
		w.exec(`UPDATE servers.server_variables SET value = CASE env_name WHEN 'GREETING' THEN 'hi' ELSE '9' END WHERE server_id = $1`, beta)
		for _, c := range []struct {
			name, set, unset string
			adapt            func(want object)
		}{
			{name: "installing", set: `UPDATE servers.servers SET install_state = 'running' WHERE id = $1`, unset: `UPDATE servers.servers SET install_state = 'succeeded' WHERE id = $1`},
			// A server that its node has not created yet is one that installs.
			{name: "installing", set: `UPDATE servers.servers SET provisioning = 'pending' WHERE id = $1`, unset: `UPDATE servers.servers SET provisioning = 'ready' WHERE id = $1`},
			{name: "install-failed", set: `UPDATE servers.servers SET install_state = 'failed', install_error_code = 'install_failed' WHERE id = $1`, unset: `UPDATE servers.servers SET install_state = 'succeeded', install_error_code = NULL WHERE id = $1`},
			{name: "install-failed", set: `UPDATE servers.servers SET provisioning = 'failed', provisioning_error_code = 'node_offline' WHERE id = $1`, unset: `UPDATE servers.servers SET provisioning = 'ready', provisioning_error_code = NULL WHERE id = $1`},
			{name: "restoring", set: `UPDATE servers.servers SET restore_state = 'running' WHERE id = $1`, unset: `UPDATE servers.servers SET restore_state = NULL WHERE id = $1`},
			{name: "node-maintenance", set: `UPDATE infra.nodes SET maintenance_mode = true WHERE id = (SELECT node_id FROM servers.servers WHERE id = $1)`,
				unset: `UPDATE infra.nodes SET maintenance_mode = false WHERE id = (SELECT node_id FROM servers.servers WHERE id = $1)`},
			{name: "transferring", set: insertTransfer, unset: `DELETE FROM servers.transfers WHERE server_id = $1`},
			// Natively nobody but an admin reads the variables of a suspended
			// server.
			{name: "suspended", set: `UPDATE servers.servers SET suspended_at = now() WHERE id = $1`, unset: `UPDATE servers.servers SET suspended_at = NULL WHERE id = $1`,
				adapt: func(want object) {
					s := want.attributes()
					s["invocation"] = "sh ./serve.sh 25565 [hidden]"
					s["relationships"].(map[string]any)["variables"] = map[string]any{"object": "null_resource", "attributes": nil}
				}},
		} {
			w.exec(c.set, beta)
			w.replay(t, "C18/"+c.name, w.owner, c.adapt)
			w.exec(c.unset, beta)
		}
		// A restore that failed is over (TASK-0527).
		w.exec(`UPDATE servers.servers SET restore_state = 'failed' WHERE id = $1`, beta)
		if status := w.get(t, w.owner, w.path("Beta")).attributes()["status"]; status != nil {
			t.Errorf("status after a failed restore: %v", status)
		}
	})
}

const insertTransfer = `INSERT INTO servers.transfers (id, server_id, source_node_id, target_node_id, state, take_node_local_repository, start_on_completion, created_at)
	SELECT 'trf_01m834d12we2e8b2v8d8353hcz', s.id, s.node_id, n.id, 'streaming', false, false, now() FROM servers.servers s, infra.nodes n WHERE s.id = $1 AND n.id <> s.node_id`

// type and the filters take servers away from what a key may see and never
// add one, whatever they name. That holds for a subuser, for a user without a
// server, and for a root admin with the types of a user.
//
// Task: TASK-0530 AC-01, negative case 1 (T-A07)
func TestAttackServerListShowsNoServerOfOthers(t *testing.T) {
	both(t, func(t *testing.T, d compat.Dialect) {
		w := newWorld(t, d, paneltest.Options{})
		nobody := w.CreateUser("nobody", false)
		w.key(nobody)
		w.exec(`UPDATE servers.servers SET external_id = 'srv-1003' WHERE id = $1`, w.servers["Gamma"])
		gamma := w.number(identity.Server, w.servers["Gamma"]).Short
		uuid, err := identity.UUID(w.servers["Gamma"])
		w.must(err)
		visible := map[string][]string{"owner": {"Alpha", "Beta", "Delta"}, "member": {"Alpha"}, "nobody": {}, "stranger": {"Gamma", "Epsilon"}}
		queries := []string{"", "type=owner", "type=admin", "type=admin-all", "type=other", "type=ADMIN-ALL", "type=", "type[]=admin-all",
			"filter[name]=a", "filter[name]=Gamma", "filter[name]=", "filter[uuid]=" + uuid, "filter[uuid]=" + gamma, "filter[description]=Recorded",
			"filter[external_id]=srv-1003", "filter[*]=gam", "filter[*]=" + uuid, "filter[*]=srv-", "filter[name]=Alpha,Gamma", "type=admin-all&filter[name]=Gamma",
			"per_page=100&page=1", "include=subusers,egg&type=admin-all"}
		for name, u := range map[string]paneltest.User{"owner": w.owner, "member": w.member, "nobody": nobody} {
			for _, query := range queries {
				res := w.send(t, u, http.MethodGet, "/api/client?"+query, nil)
				if res.Status == http.StatusBadRequest || res.Status == http.StatusUnprocessableEntity {
					continue // refused as a whole
				}
				var got object
				if res.JSON(t, &got); res.Status != http.StatusOK {
					t.Errorf("%s with %q: %d %s", name, query, res.Status, res.Body)
					continue
				}
				for _, s := range got.names() {
					if !slices.Contains(visible[name], s) {
						t.Errorf("%s with %q sees %s", name, query, s)
					}
				}
			}
		}

		list := func(u paneltest.User, query string) string {
			return strings.Join(w.get(t, u, "/api/client?"+query).names(), " ")
		}
		w.subuser("Gamma", w.owner, "server.console.read")
		for _, c := range []struct {
			u           paneltest.User
			query, want string
		}{
			{w.owner, "", "Alpha Beta Gamma Delta"}, {w.owner, "type=owner", "Alpha Beta Delta"}, {w.owner, "type=admin", ""}, {w.owner, "type=admin-all", ""},
			{w.member, "type=owner", ""}, {w.member, "type=admin-all", ""},
			// A root admin sees every server only when the request asks for it.
			{w.admin, "", ""}, {w.admin, "type=owner", ""}, {w.admin, "type=admin", "Alpha Beta Gamma Delta Epsilon"},
			// Natively only an admin reads the external ID. The owner finds a
			// server by the whole one and cannot guess it bit by bit.
			{w.owner, "filter[external_id]=srv-1001", "Alpha"}, {w.owner, "filter[*]=srv-1001", "Alpha"}, {w.owner, "filter[external_id]=x,srv-1001", "Alpha"},
			{w.owner, "filter[external_id]=srv-100", ""}, {w.owner, "filter[*]=srv-100", ""}, {w.owner, "filter[external_id]=SRV-1001", ""},
			{w.member, "filter[external_id]=srv-1001", ""}, {w.member, "filter[*]=srv-1001", ""},
			{w.admin, "type=admin-all&filter[external_id]=srv-100", "Alpha Gamma"}, {w.admin, "type=admin-all&filter[*]=SRV-100", "Alpha Gamma"},
			{w.owner, "filter[name]=ALPHA,delta", "Alpha Delta"}, {w.owner, "filter[uuid]=" + gamma, "Gamma"}, {w.owner, "filter[description]=server beta", "Beta"},
			{w.owner, "filter[name]=a&filter[description]=gamma", "Gamma"},
		} {
			if got := list(c.u, c.query); got != c.want {
				t.Errorf("%s with %q: %q, want %q", c.u.Username, c.query, got, c.want)
			}
		}
		w.exec(`UPDATE servers.servers SET owner_id = $2 WHERE id = $1`, w.servers["Epsilon"], w.admin.ID)
		if got := list(w.admin, "type=admin"); got != "Alpha Beta Gamma Delta" {
			t.Errorf("servers of others: %q", got)
		}
		refused(t, "unknown filter", w.send(t, w.owner, http.MethodGet, "/api/client?filter[owner_id]=1", nil), http.StatusBadRequest, "InvalidFilterQuery", "")
	})
}

// The addresses, the start command, the variables and the subusers of a server
// are shown as far as the permissions of the key's user go, and only there.
//
// Task: TASK-0530 negative case 1 (S-01)
func TestServerDetailsFollowThePermissions(t *testing.T) {
	both(t, func(t *testing.T, d compat.Dialect) {
		w := newWorld(t, d, paneltest.Options{})
		w.exec(`UPDATE infra.allocations SET notes = 'secret note' WHERE server_id = $1`, w.servers["Alpha"])
		type shown struct {
			allocations int
			notes       bool
			variables   bool
			subusers    bool
		}
		for _, c := range []struct {
			grant string
			want  shown
		}{
			{"server.files.read", shown{allocations: 1}},
			{"server.allocations.read", shown{allocations: 2, notes: true}},
			{"server.startup.read", shown{allocations: 1, variables: true}},
			{"server.subusers.read", shown{allocations: 1, subusers: true}},
		} {
			w.exec(`DELETE FROM authz.subusers WHERE server_id = $1`, w.servers["Alpha"])
			w.subuser("Alpha", w.member, c.grant)
			for _, path := range []string{w.path("Alpha") + "?include=egg,subusers", "/api/client?include=egg,subusers"} {
				body := w.get(t, w.member, path)
				var s object
				if s = body; body["data"] != nil {
					s = body.list()[0]
				} else {
					s = body.attributes()
				}
				relations := s["relationships"].(map[string]any)
				held := func(name string) bool { return relations[name].(map[string]any)["object"] != "null_resource" }
				allocations := object(relations["allocations"].(map[string]any)).list()
				got := shown{allocations: len(allocations), notes: allocations[0]["notes"] != nil, variables: held("variables"), subusers: held("subusers")}
				if got != c.want {
					t.Errorf("%s with %s: %+v, want %+v", path, c.grant, got, c.want)
				}
				if hidden := strings.Contains(s.text("invocation"), "[hidden]"); hidden == c.want.variables {
					t.Errorf("%s with %s: %s", path, c.grant, s.text("invocation"))
				}
			}
		}

		// The names of the permissions are only those that are held.
		meta := func(u paneltest.User) []string {
			names := []string{}
			for _, n := range w.get(t, u, w.path("Alpha"))["meta"].(map[string]any)["user_permissions"].([]any) {
				names = append(names, n.(string))
			}
			return names
		}
		want := []string{"user.read"}
		if d == compat.Pelican {
			want = []string{"mount.read", "user.read"}
		}
		if got := meta(w.member); !slices.Equal(got, want) {
			t.Errorf("permissions %v, want %v", got, want)
		}
		// A key that has less than the owner is not told that it has all.
		if got := meta(w.owner); !slices.Equal(got, []string{"*"}) {
			t.Errorf("permissions of the owner %v", got)
		}
		w.exec(`UPDATE auth.api_keys SET scopes = '{server.details.read,server.subusers.read}' WHERE id = $1`, w.keyIDs["owner"])
		if got := meta(w.owner); !slices.Equal(got, want) {
			t.Errorf("permissions of a small key %v, want %v", got, want)
		}
	})
}

// A server that a user may not see, one that is being deleted and one that
// never existed have the same answer on every route of a server.
//
// Task: TASK-0530 negative case 1 (T-A07)
func TestAttackServersOfOthersDoNotExist(t *testing.T) {
	both(t, func(t *testing.T, d compat.Dialect) {
		w := newWorld(t, d, paneltest.Options{})
		w.exec(`UPDATE servers.servers SET deletion_state = 'pending' WHERE id = $1`, w.servers["Beta"])
		uuid, err := identity.UUID(w.servers["Gamma"])
		w.must(err)
		for name, reference := range map[string]string{
			"of another user": strings.TrimPrefix(w.path("Gamma"), "/api/client/servers/"), "by UUID": uuid, "being deleted": strings.TrimPrefix(w.path("Beta"), "/api/client/servers/"),
			"unknown": "00000000", "a native ID": w.servers["Alpha"],
		} {
			for route, body := range serverRoutes {
				method, path, _ := strings.Cut(route, " ")
				refused(t, route+" "+name, w.send(t, w.owner, method, "/api/client/servers/"+reference+path, body), http.StatusNotFound, "NotFoundHttpException", noServer)
			}
		}
	})
}

// serverRoutes are the routes of this task below /servers/{server} with a
// request that each of them accepts.
var serverRoutes = map[string]any{
	"GET ": nil, "GET /resources": nil, "GET /activity": nil,
	"POST /command": map[string]string{"command": "hello"}, "POST /power": map[string]string{"signal": "kill"},
}

// Each route needs the permission that its upstream name stands for: a
// subuser with every other one is refused, and nothing happens.
//
// Task: TASK-0530 negative case 1 (S-01)
func TestAttackSubuserWithoutThePermission(t *testing.T) {
	needs := map[string]string{
		"GET /resources": "server.console.read", "GET /activity": "server.activity.read", "POST /command": "server.console.command",
		"POST /power start": "server.power.start", "POST /power stop": "server.power.stop", "POST /power kill": "server.power.stop", "POST /power restart": "server.power.restart",
	}
	every := []string{}
	for p := range maps.Values(needs) {
		if !slices.Contains(every, p) {
			every = append(every, p)
		}
	}
	both(t, func(t *testing.T, d compat.Dialect) {
		w := newWorld(t, d, paneltest.Options{})
		w.exec(`UPDATE servers.servers SET runtime_state = 'running' WHERE id = $1`, w.servers["Alpha"])
		for route, permission := range needs {
			w.exec(`DELETE FROM authz.subusers WHERE server_id = $1`, w.servers["Alpha"])
			w.subuser("Alpha", w.member, slices.DeleteFunc(slices.Clone(every), func(p string) bool { return p == permission })...)
			method, path, _ := strings.Cut(route, " ")
			path, signal, _ := strings.Cut(path, " ")
			body := serverRoutes[method+" "+path]
			if signal != "" {
				body = map[string]string{"signal": signal}
			}
			commands := w.count(`SELECT count(*) FROM servers.commands`)
			refused(t, route, w.send(t, w.member, method, w.path("Alpha")+path, body), http.StatusForbidden, "AccessDeniedHttpException", forbidden)
			if n := w.count(`SELECT count(*) FROM servers.commands`); n != commands {
				t.Errorf("%s: a command for the node", route)
			}
		}
	})
}
