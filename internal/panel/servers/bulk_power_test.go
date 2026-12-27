package servers_test

import (
	"context"
	"net/http"
	"strings"
	"testing"

	genactivity "github.com/halvo/halvo/gen/activity"
	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/activity/activitytest"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/paneltest"
)

func (w *aw) nodePower(cookie, nodeID string, body map[string]any) paneltest.Response {
	return w.p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/application/nodes/" + nodeID + "/power", Cookie: cookie, Body: body})
}

func (w *aw) wantQueued(what, cookie, action string, want int) {
	w.t.Helper()
	res := w.nodePower(cookie, w.d.NodeID, map[string]any{"action": action})
	wantStatus(w.t, what, res, http.StatusAccepted, "")
	var out struct {
		Queued int `json:"queued"`
	}
	res.JSON(w.t, &out)
	if out.Queued != want {
		w.t.Fatalf("%s: %d queued, want %d", what, out.Queued, want)
	}
}

// commands counts the queued commands of an action.
func (w *aw) commands(action string) int {
	return w.count("SELECT count(*) FROM servers.commands WHERE action = $1 AND status = 'pending'", action)
}

// powerWorld has two ready servers of one owner on the node.
func powerWorld(t *testing.T) (w *aw, owner paneltest.User, srv [2]string) {
	t.Helper()
	w = newAW(t, nil)
	w.mustAllocs("10.0.0.1", "25565-25569")
	owner = w.p.CreateUser("owner", false)
	for i := range srv {
		srv[i] = w.mustCreateWith(explicit(w.alloc("10.0.0.1", 25565+i)), map[string]any{"owner_id": owner.ID})
	}
	return w, owner, srv
}

// TASK-0537 AC-03: one command, one port hold and one event per server, in
// maintenance mode too; servers being deleted are no targets.
func TestNodePower(t *testing.T) {
	t.Parallel()
	w, _, srv := powerWorld(t)
	gone := w.mustCreateWith(explicit(w.alloc("10.0.0.1", 25567)), nil)
	w.exec("UPDATE servers.servers SET deletion_state = 'pending' WHERE id = $1", gone)
	w.exec("UPDATE infra.nodes SET maintenance_mode = true WHERE id = $1", w.d.NodeID)

	before := activitytest.LastID(t, w.p.Pool)
	w.wantQueued("start", w.admin, "start", 2)
	if n := w.commands("start"); n != 2 {
		t.Fatalf("%d start commands, want 2", n)
	}
	for i, id := range srv {
		w.wantHold("start", w.alloc("10.0.0.1", 25565+i), id, "pending")
	}
	if n := activitytest.Count(t, w.p.Pool, genactivity.ServerPowerStart, activitytest.After(before)); n != 2 {
		t.Fatalf("%d server:power.start events, want 2", n)
	}
	activitytest.AssertOne(t, w.p.Pool, genactivity.AdminNodePower, activitytest.After(before), activitytest.HasSubject("node", w.d.NodeID))

	empty := w.p.EnrollNode("empty")
	empty.MustHello(t)
	before = activitytest.LastID(t, w.p.Pool)
	res := w.nodePower(w.admin, empty.NodeID, map[string]any{"action": "stop"})
	if res.Status != http.StatusAccepted || strings.TrimSpace(string(res.Body)) != `{"queued":0}` {
		t.Fatalf("empty node: %d %s", res.Status, res.Body)
	}
	if n := activitytest.Count(t, w.p.Pool, genactivity.AdminNodePower, activitytest.After(before)); n != 0 {
		t.Fatalf("a node without servers recorded %d events", n)
	}
}

// TASK-0537 AC-03: one refused server refuses the action for all of them,
// and the answer names it.
func TestNodePowerIsAllOrNothing(t *testing.T) {
	t.Parallel()
	w, _, srv := powerWorld(t)
	for _, tc := range []struct{ set, reset, action, code string }{
		{"install_state = 'running'", "install_state = 'succeeded'", "start", "server_installing"},
		{"runtime_state = 'stopping'", "runtime_state = 'offline'", "start", "server_busy"},
		{"provisioning = 'pending'", "provisioning = 'ready'", "stop", "server_not_ready"},
		{"suspended_at = now()", "suspended_at = NULL", "start", "server_suspended"},
	} {
		w.exec("UPDATE servers.servers SET "+tc.set+" WHERE id = $1", srv[1])
		res := w.nodePower(w.admin, w.d.NodeID, map[string]any{"action": tc.action})
		if res.Code() != tc.code || !strings.Contains(string(res.Body), srv[1]) || strings.Contains(string(res.Body), srv[0]) {
			t.Errorf("%s: %d %s, want %s naming %s", tc.set, res.Status, res.Body, tc.code, srv[1])
		}
		if n := w.commands(tc.action); n != 0 {
			t.Errorf("%s: %d commands queued", tc.set, n)
		}
		w.exec("UPDATE servers.servers SET "+tc.reset+" WHERE id = $1", srv[1])
	}
	w.wantHold("a refused start", w.alloc("10.0.0.1", 25565), "", "")

	// D76: a root admin's stop reaches a suspended server.
	w.exec("UPDATE servers.servers SET suspended_at = now() WHERE id = $1", srv[1])
	w.wantQueued("root stops a suspended server", w.admin, "stop", 2)
}

// TASK-0537 negative case 2 (S-01): the action needs admin.nodes.power on the
// node and the power grant on every server; a missing one queues nothing and
// names no server.
func TestNodePowerPermissions(t *testing.T) {
	t.Parallel()
	w, owner, srv := powerWorld(t)
	ownerS := w.p.Login(owner)
	other := w.p.EnrollNode("other")
	other.MustHello(t)
	admin, adminS := w.roleUser("node-power", authz.OnNodes(w.d.NodeID), permissions.AdminNodesPower)
	_, foreignS := w.roleUser("other-power", authz.OnNodes(other.NodeID), permissions.AdminNodesPower)
	_, managerS := w.roleUser("manager", authz.AllNodes(), permissions.AdminNodesManage)
	stop := map[string]any{"action": "stop"}
	refused := func(what, cookie string, status int, code string) {
		t.Helper()
		res := w.nodePower(cookie, w.d.NodeID, stop)
		wantStatus(t, what, res, status, code)
		for _, id := range srv {
			if strings.Contains(string(res.Body), id) {
				t.Errorf("%s: the answer names a server: %s", what, res.Body)
			}
		}
		if n := w.commands("stop"); n != 0 {
			t.Fatalf("%s: %d commands queued", what, n)
		}
	}
	member := func(id string, perms ...permissions.Permission) {
		t.Helper()
		res := w.p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/client/servers/" + id + "/subusers", Cookie: ownerS,
			Body: map[string]any{"email": admin.Email, "permissions": perms}})
		wantStatus(t, "subuser", res, http.StatusCreated, "")
	}
	refused("owner of every server", ownerS, http.StatusForbidden, "forbidden")
	refused("admin.nodes.manage only", managerS, http.StatusForbidden, "forbidden")
	refused("admin of another node", foreignS, http.StatusNotFound, "not_found")
	refused("no server grant", adminS, http.StatusForbidden, "forbidden")
	member(srv[0], permissions.ServerPowerStop)
	refused("one server hidden", adminS, http.StatusForbidden, "forbidden")
	member(srv[1], permissions.ServerPowerStart)
	refused("the wrong grant on one server", adminS, http.StatusForbidden, "forbidden")
	start := w.nodePower(adminS, w.d.NodeID, map[string]any{"action": "start"})
	wantStatus(t, "start with the grant on one server only", start, http.StatusForbidden, "forbidden")
	w.exec("DELETE FROM authz.subusers WHERE server_id = $1", srv[1])
	member(srv[1], permissions.ServerPowerStop)
	w.wantQueued("the grant on every server", adminS, "stop", 2)
}

// TASK-0537: an offline or unknown node and a bad action queue nothing.
func TestNodePowerRefusals(t *testing.T) {
	t.Parallel()
	w, _, _ := powerWorld(t)
	for what, body := range map[string]map[string]any{
		"unknown action": {"action": "explode"}, "no action": {}, "unknown member": {"action": "stop", "servers": []string{}},
	} {
		wantStatus(t, what, w.nodePower(w.admin, w.d.NodeID, body), http.StatusUnprocessableEntity, "validation_failed")
	}
	wantStatus(t, "unknown node", w.nodePower(w.admin, "node_00000000000000000000000000", map[string]any{"action": "stop"}), http.StatusNotFound, "not_found")
	offline := w.p.EnrollNode("offline")
	wantStatus(t, "offline node", w.nodePower(w.admin, offline.NodeID, map[string]any{"action": "stop"}), http.StatusConflict, "node_offline")
}

// TASK-0537: an application key needs admin.nodes.power itself and its
// creator the power grant on every server; it never acts as a root admin.
func TestNodePowerApplicationKey(t *testing.T) {
	t.Parallel()
	w, owner, srv := powerWorld(t)
	creator := w.p.CreateUser("creator", true)
	key := func(scopes ...permissions.Permission) (id string, power func(action string) paneltest.Response) {
		t.Helper()
		res := w.p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/application/api-keys", Cookie: w.p.SudoLogin(creator),
			Body: map[string]any{"description": "power", "scopes": scopes}})
		wantStatus(t, "create key", res, http.StatusCreated, "")
		var out struct {
			ID  string `json:"id"`
			Key string `json:"key"`
		}
		res.JSON(t, &out)
		return out.ID, func(action string) paneltest.Response {
			return w.p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/application/nodes/" + w.d.NodeID + "/power",
				Headers: map[string]string{"Authorization": "Bearer " + out.Key}, Body: map[string]any{"action": action}})
		}
	}
	_, reads := key(permissions.AdminNodesRead)
	wantStatus(t, "a key without admin.nodes.power", reads("stop"), http.StatusForbidden, "forbidden")
	id, power := key(permissions.AdminNodesPower)
	before := activitytest.LastID(t, w.p.Pool)
	wantStatus(t, "the key of a root admin", power("stop"), http.StatusAccepted, "")
	if n := w.commands("stop"); n != 2 {
		t.Fatalf("%d stop commands, want 2", n)
	}
	activitytest.AssertOne(t, w.p.Pool, genactivity.AdminNodePower, activitytest.After(before), activitytest.Actor(genactivity.APIKeyActor, id))

	w.exec("UPDATE servers.servers SET suspended_at = now() WHERE id = $1", srv[0])
	_, reader := key(permissions.AdminNodesPower, permissions.AdminServersRead)
	for what, c := range map[string]struct {
		power func(string) paneltest.Response
		named bool
	}{"a key without admin.servers.read": {power, false}, "a key with admin.servers.read": {reader, true}} {
		res := c.power("stop")
		wantStatus(t, what, res, http.StatusConflict, "server_suspended")
		if named := strings.Contains(string(res.Body), srv[0]); named != c.named {
			t.Errorf("%s: the answer names the server: %v, want %v: %s", what, named, c.named, res.Body)
		}
	}
	w.exec("UPDATE servers.servers SET suspended_at = NULL WHERE id = $1", srv[0])

	// The creator loses the root flag and keeps the node permission.
	name := "node power"
	role, err := w.p.App.Roles.Create(t.Context(), paneltest.Subject(w.p.CreateUser("root2", true)), authz.RoleInput{Name: &name,
		Permissions: &[]string{string(permissions.AdminNodesPower), string(permissions.AdminApiKeysManage)}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.p.App.Roles.AssignRoles(t.Context(), paneltest.Subject(w.p.CreateUser("root3", true)), creator.ID, []string{role.ID}); err != nil {
		t.Fatal(err)
	}
	w.exec("UPDATE auth.users SET root_admin = false WHERE id = $1", creator.ID)
	wantStatus(t, "a creator without server grants", power("kill"), http.StatusForbidden, "forbidden")
	ownerS := w.p.Login(owner)
	for i, server := range srv {
		res := w.p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/client/servers/" + server + "/subusers", Cookie: ownerS,
			Body: map[string]any{"email": creator.Email, "permissions": []permissions.Permission{permissions.ServerPowerStop}}})
		wantStatus(t, "subuser", res, http.StatusCreated, "")
		if i == 0 {
			wantStatus(t, "a grant on one server only", power("kill"), http.StatusForbidden, "forbidden")
		}
	}
	if n := w.commands("kill"); n != 0 {
		t.Fatalf("a refused action queued %d commands", n)
	}
	wantStatus(t, "a grant on every server", power("kill"), http.StatusAccepted, "")
	wantStatus(t, "another action than granted", power("start"), http.StatusForbidden, "forbidden")
}

// TASK-0537: the node permission is decided after the wait for the servers'
// rows; one removed meanwhile queues nothing, for a session and for a key.
func TestNodePowerPermissionLostWhileWaiting(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"session", "key"} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			w, owner, srv := powerWorld(t)
			admin, cookie := w.roleUser("node-power", authz.AllNodes(), permissions.AdminNodesPower, permissions.AdminApiKeysManage)
			for _, id := range srv {
				res := w.p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/client/servers/" + id + "/subusers", Cookie: w.p.Login(owner),
					Body: map[string]any{"email": admin.Email, "permissions": []permissions.Permission{permissions.ServerPowerStop}}})
				wantStatus(t, "subuser", res, http.StatusCreated, "")
			}
			req := paneltest.Request{Method: http.MethodPost, Path: "/api/application/nodes/" + w.d.NodeID + "/power", Cookie: cookie,
				Body: map[string]any{"action": "stop"}}
			if kind == "key" {
				res := w.p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/application/api-keys", Cookie: w.p.SudoLogin(admin),
					Body: map[string]any{"description": "power", "scopes": []permissions.Permission{permissions.AdminNodesPower}}})
				wantStatus(t, "create key", res, http.StatusCreated, "")
				var out struct {
					Key string `json:"key"`
				}
				res.JSON(t, &out)
				req.Cookie, req.Headers = "", map[string]string{"Authorization": "Bearer " + out.Key}
			}
			tx, err := w.p.Pool.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback(context.WithoutCancel(t.Context())) }()
			if _, err := tx.Exec(t.Context(), "SELECT 1 FROM servers.servers WHERE id = $1 FOR UPDATE", srv[1]); err != nil {
				t.Fatal(err)
			}
			answer := make(chan paneltest.Response, 1)
			go func() { answer <- w.p.Do(req) }()
			w.p.WaitReadyOrBlocked(t, nil) // the action waits for the held server row
			if _, err := w.p.App.Roles.AssignRoles(t.Context(), paneltest.Subject(w.p.CreateUser("root2", true)), admin.ID, []string{}); err != nil {
				t.Fatal(err)
			}
			if err := tx.Commit(t.Context()); err != nil {
				t.Fatal(err)
			}
			wantStatus(t, "permission removed while waiting", <-answer, http.StatusForbidden, "forbidden")
			if n := w.commands("stop"); n != 0 {
				t.Fatalf("%d commands queued", n)
			}
		})
	}
}
