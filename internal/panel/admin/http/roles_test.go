package http_test

import (
	"context"
	"net/http"
	"slices"
	"testing"

	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/shared/ids"
)

type roleBody struct {
	ID          string   `json:"id"`
	Name        string   `json:"name"`
	Description string   `json:"description"`
	Permissions []string `json:"permissions"`
	Nodes       struct {
		All     bool     `json:"all"`
		NodeIDs []string `json:"node_ids"`
	} `json:"nodes"`
	UserCount int64  `json:"user_count"`
	CreatedAt string `json:"created_at"`
}

// SPEC-0010 AC-02 over HTTP (TASK-0091 AC-1, AC-3, D48): the role handlers
// replace the stubs; a delegated admin (a non-root role holder) manages
// roles within its grants, the grant rule answers 403
// role_permission_not_held, bodies are read strictly (422 with pointers),
// unknown roles are 404, names 409, assigned roles 409 role_in_use, and the
// responses carry the stored keys in catalog order, the node scope and the
// user count.
// AC: SPEC-0010 AC-02
func TestRoleHandlers(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	ctx := context.Background()
	root := p.CreateUser("root", true)
	nodeA, _ := p.CreateNode("node-a")
	rootCookie := p.Login(root)
	rootSubj := authz.Subject{UserID: root.ID, RootAdmin: true}

	do := func(cookie, method, path string, body any) paneltest.Response {
		t.Helper()
		return p.Do(paneltest.Request{Method: method, Path: path, Cookie: cookie, Body: body})
	}
	res := do(rootCookie, http.MethodPost, "/api/application/roles", map[string]any{
		"name": "Server operators", "description": "Node A", "permissions": []string{"admin.servers.suspend", "admin.servers.read"},
		"nodes": map[string]any{"all": false, "node_ids": []string{nodeA}},
	})
	var op roleBody
	res.JSON(t, &op)
	if res.Status != http.StatusCreated || !ids.Valid(ids.Role, op.ID) || op.Name != "Server operators" || op.Description != "Node A" ||
		!slices.Equal(op.Permissions, []string{"admin.servers.read", "admin.servers.suspend"}) || op.Nodes.All || !slices.Equal(op.Nodes.NodeIDs, []string{nodeA}) || op.UserCount != 0 {
		t.Fatalf("create: %d %s", res.Status, res.Body)
	}
	res = do(rootCookie, http.MethodPost, "/api/application/roles", map[string]any{"name": "Role managers", "permissions": []string{"admin.roles.manage"}})
	var mgr roleBody
	res.JSON(t, &mgr)
	if res.Status != http.StatusCreated || !mgr.Nodes.All || mgr.Nodes.NodeIDs == nil || len(mgr.Nodes.NodeIDs) != 0 {
		t.Fatalf("create unrestricted: %d %s", res.Status, res.Body)
	}

	// A delegated admin.
	admin := p.CreateUser("delegate", false)
	if _, err := p.App.Roles.AssignRoles(ctx, rootSubj, admin.ID, []string{op.ID, mgr.ID}); err != nil {
		t.Fatal(err)
	}
	cookie := p.Login(admin)
	res = do(cookie, http.MethodGet, "/api/application/roles/"+op.ID, nil)
	var got roleBody
	res.JSON(t, &got)
	if res.Status != http.StatusOK || got.UserCount != 1 || got.ID != op.ID {
		t.Fatalf("get: %d %s", res.Status, res.Body)
	}
	res = do(cookie, http.MethodGet, "/api/application/roles?limit=1", nil)
	var page struct {
		Data       []roleBody `json:"data"`
		NextCursor *string    `json:"next_cursor"`
	}
	res.JSON(t, &page)
	if res.Status != http.StatusOK || len(page.Data) != 1 || page.Data[0].Name != "Role managers" || page.NextCursor == nil {
		t.Fatalf("list: %d %s", res.Status, res.Body)
	}
	res = do(cookie, http.MethodGet, "/api/application/roles?limit=1&cursor="+*page.NextCursor, nil)
	res.JSON(t, &page)
	if res.Status != http.StatusOK || len(page.Data) != 1 || page.Data[0].Name != "Server operators" || page.NextCursor != nil {
		t.Fatalf("list page 2: %d %s", res.Status, res.Body)
	}
	for _, c := range []struct {
		name   string
		method string
		path   string
		body   any
		status int
		code   string
	}{
		{"a key the actor lacks", http.MethodPost, "/api/application/roles", map[string]any{"name": "x", "permissions": []string{"admin.users.read"}}, 403, "role_permission_not_held"},
		{"unrestricted from a node grant", http.MethodPost, "/api/application/roles", map[string]any{"name": "x", "permissions": []string{"admin.servers.read"}}, 403, "role_permission_not_held"},
		{"unknown member", http.MethodPost, "/api/application/roles", map[string]any{"name": "x", "permissions": []string{"admin.roles.read"}, "root": true}, 422, "validation_failed"},
		{"wrong types", http.MethodPost, "/api/application/roles", map[string]any{"name": 1, "permissions": "admin.roles.read"}, 422, "validation_failed"},
		{"nodes shape", http.MethodPost, "/api/application/roles", map[string]any{"name": "x", "permissions": []string{"admin.servers.read"}, "nodes": map[string]any{"all": "no"}}, 422, "validation_failed"},
		{"node-independent on a node", http.MethodPost, "/api/application/roles", map[string]any{"name": "x", "permissions": []string{"admin.roles.read"}, "nodes": map[string]any{"all": false, "node_ids": []string{nodeA}}}, 422, "validation_failed"},
		{"empty update", http.MethodPatch, "/api/application/roles/" + op.ID, map[string]any{}, 422, "validation_failed"},
		{"unknown role", http.MethodGet, "/api/application/roles/" + ids.New(ids.Role), nil, 404, "not_found"},
		{"duplicate name", http.MethodPatch, "/api/application/roles/" + op.ID, map[string]any{"name": "Role managers"}, 409, "conflict"},
		{"assigned role", http.MethodDelete, "/api/application/roles/" + op.ID, nil, 409, "role_in_use"},
	} {
		res := do(cookie, c.method, c.path, c.body)
		if res.Status != c.status || res.Code() != c.code {
			t.Errorf("%s: %d %s, want %d %s", c.name, res.Status, res.Body, c.status, c.code)
		}
	}
	// Within its grants the delegate creates, changes and deletes.
	res = do(cookie, http.MethodPost, "/api/application/roles", map[string]any{"name": "Suspenders", "permissions": []string{"admin.servers.suspend"},
		"nodes": map[string]any{"all": false, "node_ids": []string{nodeA}}})
	var own roleBody
	res.JSON(t, &own)
	if res.Status != http.StatusCreated {
		t.Fatalf("delegate create: %d %s", res.Status, res.Body)
	}
	res = do(cookie, http.MethodPatch, "/api/application/roles/"+own.ID, map[string]any{"description": "Ändert die Sperre"})
	res.JSON(t, &got)
	if res.Status != http.StatusOK || got.Description != "Ändert die Sperre" || got.Name != "Suspenders" {
		t.Fatalf("delegate update: %d %s", res.Status, res.Body)
	}
	if res := do(cookie, http.MethodDelete, "/api/application/roles/"+own.ID, nil); res.Status != http.StatusNoContent {
		t.Fatalf("delegate delete: %d %s", res.Status, res.Body)
	}
	// A user without a role holds nothing here.
	plain := p.Login(p.CreateUser("plain", false))
	if res := do(plain, http.MethodGet, "/api/application/roles", nil); res.Status != http.StatusForbidden || res.Code() != "forbidden" {
		t.Fatalf("plain list: %d %s", res.Status, res.Body)
	}
	if !p.App.Authz.Has(ctx, authz.Subject{UserID: admin.ID}, permissions.AdminServersRead, authz.AdminNode(nodeA)) {
		t.Fatal("the delegate's node grant")
	}
}
