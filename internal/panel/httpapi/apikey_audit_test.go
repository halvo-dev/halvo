package httpapi_test

import (
	"context"
	"net/http"
	"testing"

	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/paneltest"
)

// applicationKey creates an application API key of root with scopes and
// returns its ID and the bearer header.
func applicationKey(t *testing.T, p *paneltest.Panel, root paneltest.User, scopes ...permissions.Permission) (string, map[string]string) {
	t.Helper()
	list := make([]string, 0, len(scopes))
	for _, s := range scopes {
		list = append(list, string(s))
	}
	res := p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/application/api-keys", Cookie: p.SudoLogin(root),
		Body: map[string]any{"description": "audit", "scopes": list}})
	if res.Status != http.StatusCreated {
		t.Fatalf("create application key: %d %s", res.Status, res.Body)
	}
	var out struct {
		ID  string `json:"id"`
		Key string `json:"key"`
	}
	res.JSON(t, &out)
	return out.ID, map[string]string{"Authorization": "Bearer " + out.Key}
}

type auditRow struct {
	kind, id string
	admin    bool
}

func lastEvent(t *testing.T, p *paneltest.Panel, name string) auditRow {
	t.Helper()
	var r auditRow
	if err := p.Pool.QueryRow(context.Background(), `SELECT actor_kind, actor_id, actor_is_admin FROM activity.events WHERE event = $1 ORDER BY id DESC LIMIT 1`, name).Scan(&r.kind, &r.id, &r.admin); err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	return r
}

// SPEC-0009 D18, AC-13 (review rv0086 F2): every event a key-admitted
// route records names the API key as its actor (actor_kind api_key, the
// key's ID), for application keys (settings, global webhooks, roles) and
// account keys (server webhooks, subusers), while actor_is_admin keeps the
// key user's administrative and membership semantics on server events, the
// only place it is read (D4: a root admin's key on a server it neither
// owns nor is a member of is admin, the owner's key is not), and the
// settings row's updated_by stays the key's user.
// AC: SPEC-0009 AC-13
func TestAPIKeyAuditActors(t *testing.T) {
	parallelPanelTest(t)
	p := paneltest.New(t, paneltest.Options{})
	ctx := context.Background()
	root := p.CreateUser("audit-root", true)
	owner := p.CreateUser("audit-owner", false)
	member := p.CreateUser("audit-member", false)
	other := p.CreateUser("audit-other", false)
	d := p.EnrollNode("audit")
	d.MustHello(t)
	srv, _ := p.CreateServer(p.Login(root), d.NodeID, owner.ID)

	appID, app := applicationKey(t, p, root, permissions.AdminSettingsManage, permissions.AdminWebhooksManage, permissions.AdminRolesManage)
	ownerID, ownerKey := accountKey(t, p, owner)
	rootAccID, rootAcc := accountKey(t, p, root)

	// admin is nil for admin-scope events (the flag is not read there).
	check := func(name, event string, res paneltest.Response, wantStatus int, keyID string, admin *bool) {
		t.Helper()
		if res.Status != wantStatus {
			t.Fatalf("%s: %d %s", name, res.Status, res.Body)
		}
		if got := lastEvent(t, p, event); got.kind != "api_key" || got.id != keyID || (admin != nil && got.admin != *admin) {
			t.Errorf("%s: actor %+v, want api_key %s admin=%v", name, got, keyID, admin)
		}
	}
	yes, no := true, false

	// Application key: settings, global webhooks, roles.
	res := p.Do(paneltest.Request{Method: http.MethodPatch, Path: "/api/application/settings", Headers: app,
		Body: map[string]any{"values": map[string]any{"activity.retention_days": 120}}})
	check("settings", "admin:settings.update", res, http.StatusOK, appID, nil)
	var by string
	if err := p.Pool.QueryRow(ctx, `SELECT updated_by FROM platform.settings WHERE key = 'activity.retention_days'`).Scan(&by); err != nil || by != root.ID {
		t.Fatalf("updated_by %q %v, want the key's user %s", by, err, root.ID)
	}
	hook := map[string]any{"name": "audit", "type": "regular", "endpoint": "https://hooks.example.com/audit", "events": []string{"server:backup.complete"}}
	res = p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/application/webhooks", Headers: app, Body: hook})
	check("admin webhook", "admin:webhook.create", res, http.StatusCreated, appID, nil)
	res = p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/application/roles", Headers: app,
		Body: map[string]any{"name": "audit role", "permissions": []string{string(permissions.AdminSettingsRead)}}})
	check("role", "admin:role.create", res, http.StatusCreated, appID, nil)

	// Account keys: server webhooks and subusers, the owner's key (not
	// admin) and a root admin's key on a foreign server (admin).
	srvHooks := "/api/client/servers/" + srv + "/webhooks"
	res = p.Do(paneltest.Request{Method: http.MethodPost, Path: srvHooks, Headers: ownerKey, Body: hook})
	check("server webhook, owner key", "server:webhook.create", res, http.StatusCreated, ownerID, &no)
	hook["name"] = "audit root"
	res = p.Do(paneltest.Request{Method: http.MethodPost, Path: srvHooks, Headers: rootAcc, Body: hook})
	check("server webhook, root key", "server:webhook.create", res, http.StatusCreated, rootAccID, &yes)
	subs := "/api/client/servers/" + srv + "/subusers"
	res = p.Do(paneltest.Request{Method: http.MethodPost, Path: subs, Headers: ownerKey,
		Body: map[string]any{"email": member.Email, "permissions": []string{"server.console.read"}}})
	check("subuser, owner key", "server:subuser.create", res, http.StatusCreated, ownerID, &no)
	res = p.Do(paneltest.Request{Method: http.MethodPost, Path: subs, Headers: rootAcc,
		Body: map[string]any{"email": other.Email, "permissions": []string{"server.console.read"}}})
	check("subuser, root key", "server:subuser.create", res, http.StatusCreated, rootAccID, &yes)
}
