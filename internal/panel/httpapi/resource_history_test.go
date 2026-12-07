package httpapi_test

import (
	"context"
	"net/http"
	"testing"

	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/paneltest"
)

// Task: TASK-0343 AC-03
// Task: TASK-0343 AC-04
func TestResourceHistoryAPIKeysAndNodeScope(t *testing.T) {
	t.Parallel()
	p := paneltest.New(t, paneltest.Options{})
	root := p.CreateUser("history-root", true)
	owner := p.CreateUser("history-owner", false)
	d := p.EnrollNode("history-keys")
	d.MustHello(t)
	id, _ := p.CreateServer(p.Login(root), d.NodeID, owner.ID)
	_, ownerKey := accountKey(t, p, owner)
	_, readKey := applicationKey(t, p, root, permissions.AdminServersRead)
	_, otherKey := applicationKey(t, p, root, permissions.AdminNodesRead)
	client := "/api/client/servers/" + id + "/resources/history?range=1h"
	application := "/api/application/servers/" + id + "/resources/history?range=1h"
	for _, check := range []struct {
		path    string
		headers map[string]string
		status  int
	}{{client, ownerKey, 200}, {application, readKey, 200}, {application, otherKey, 403}, {client, readKey, 403}, {application, ownerKey, 403}} {
		res := p.Do(paneltest.Request{Method: http.MethodGet, Path: check.path, Headers: check.headers})
		if res.Status != check.status {
			t.Errorf("%s: %d %s, want %d", check.path, res.Status, res.Body, check.status)
		}
	}
	delegate := p.CreateUser("history-delegate", false)
	name := "history on another node"
	keys := []string{"admin.servers.read"}
	scope := authz.OnNodes(p.EnrollNode("other-history-node").NodeID)
	subject := authz.Subject{UserID: root.ID, RootAdmin: true}
	role, err := p.App.Roles.Create(context.Background(), subject, authz.RoleInput{Name: &name, Permissions: &keys, Nodes: &scope})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.App.Roles.AssignRoles(context.Background(), subject, delegate.ID, []string{role.ID}); err != nil {
		t.Fatal(err)
	}
	res := p.Do(paneltest.Request{Method: http.MethodGet, Path: application, Cookie: p.Login(delegate)})
	if res.Status != http.StatusNotFound {
		t.Fatalf("another node's history: %d %s", res.Status, res.Body)
	}
}
