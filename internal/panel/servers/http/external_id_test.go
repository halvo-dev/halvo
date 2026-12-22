package http_test

import (
	"bytes"
	"net/http"
	"testing"

	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/paneltest"
)

// Task: TASK-0544 AC-02
func TestAdminServerExternalIDLookup(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	root := p.CreateUser("server-admin", true)
	owner := p.CreateUser("server-owner", false)
	reader := p.CreateUser("scoped-reader", false)
	node := p.EnrollNode("lookup-node")
	node.MustHello(t)
	other := p.EnrollNode("other-node")
	other.MustHello(t)
	cookie := p.Login(root)
	serverID, _ := p.CreateServer(cookie, node.NodeID, owner.ID)
	otherID, _ := p.CreateServer(cookie, other.NodeID, owner.ID)

	for id, external := range map[string]string{serverID: ".Billing:42", otherID: "hidden"} {
		res := p.Do(paneltest.Request{Method: http.MethodPatch, Path: "/api/application/servers/" + id + "/details",
			Cookie: cookie, Body: map[string]string{"external_id": external}})
		if res.Status != http.StatusOK {
			t.Fatalf("set server external ID: %d %s", res.Status, res.Body)
		}
	}
	rootSubj := authz.Subject{UserID: root.ID, RootAdmin: true}
	name, perms, nodes := "Server lookup", []string{"admin.servers.read"}, authz.OnNodes(node.NodeID)
	role, err := p.App.Roles.Create(t.Context(), rootSubj, authz.RoleInput{Name: &name, Permissions: &perms, Nodes: &nodes})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.App.Roles.AssignRoles(t.Context(), rootSubj, reader.ID, []string{role.ID}); err != nil {
		t.Fatal(err)
	}
	readCookie := p.Login(reader)
	get := func(cookie, path string) paneltest.Response {
		t.Helper()
		return p.Do(paneltest.Request{Method: http.MethodGet, Path: "/api/application/servers/" + path, Cookie: cookie})
	}
	lookup := func(cookie, external string) paneltest.Response {
		t.Helper()
		return get(cookie, "by-external-id/"+external+"/lookup")
	}
	byID, byExternal := get(readCookie, serverID), lookup(readCookie, ".Billing:42")
	if byID.Status != http.StatusOK || byExternal.Status != http.StatusOK || !bytes.Equal(byID.Body, byExternal.Body) {
		t.Fatalf("authorized ID and external ID projections differ: %d %s / %d %s", byID.Status, byID.Body, byExternal.Status, byExternal.Body)
	}
	for _, id := range []string{"hidden", ".billing:42", "missing"} {
		if res := lookup(readCookie, id); res.Status != http.StatusNotFound || res.Code() != "not_found" {
			t.Fatalf("unavailable external ID %s: %d %s", id, res.Status, res.Body)
		}
	}
	if res := lookup(p.Login(owner), ".Billing:42"); res.Status != http.StatusForbidden || res.Code() != "forbidden" {
		t.Fatalf("owner without admin permission: %d %s", res.Status, res.Body)
	}
}
