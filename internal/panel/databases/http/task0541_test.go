package http_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"reflect"
	"testing"

	apierrors "github.com/halvo/halvo/gen/errors"
	openapi "github.com/halvo/halvo/gen/openapi"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/shared/ids"
)

// Task: TASK-0541 AC-01
func TestGetDatabaseReturnsListEntry(t *testing.T) {
	w := setup(t)
	d := w.create(w.ownerC, w.server, "detail")
	w.settle(d.ID, *d.Operation, "DetailDatabasePassword123456789")
	path := "/api/client/servers/" + w.server + "/databases"
	reader := w.member(w.server, "server.databases.read")

	var list struct{ Data []json.RawMessage }
	w.want(reader, http.MethodGet, path, nil, http.StatusOK, "").JSON(t, &list)
	got := w.want(reader, http.MethodGet, path+"/"+d.ID, nil, http.StatusOK, "")
	var wantBody, gotBody map[string]any
	if len(list.Data) != 1 {
		t.Fatalf("want one database, got %d", len(list.Data))
	}
	if err := json.Unmarshal(list.Data[0], &wantBody); err != nil {
		t.Fatal(err)
	}
	got.JSON(t, &gotBody)
	if !reflect.DeepEqual(gotBody, wantBody) || gotBody["current_operation_id"] != *d.Operation {
		t.Fatalf("detail %s does not match list item %s with operation %s", got.Body, list.Data[0], *d.Operation)
	}

	w.want(w.member(w.server, "server.console.read"), http.MethodGet, path+"/"+d.ID, nil, http.StatusForbidden, string(apierrors.Forbidden))
	w.want(w.ownerC, http.MethodGet, path+"/"+ids.New(ids.Database), nil, http.StatusNotFound, string(apierrors.NotFound))
	other := w.createServer(3)
	w.want(w.ownerC, http.MethodGet, "/api/client/servers/"+other+"/databases/"+d.ID, nil, http.StatusNotFound, string(apierrors.NotFound))
	w.noPasswordsLeaked()
}

// Task: TASK-0541 AC-02
func TestListDatabaseHostDatabasesFiltersBeforePagination(t *testing.T) {
	w := setup(t)
	linked := w.create(w.ownerC, w.server, "linked")
	w.settle(linked.ID, *linked.Operation, "LinkedDatabasePassword123456789")
	orphan := w.create(w.ownerC, w.server, "detached")
	w.exec(`UPDATE databases.databases SET server_id=NULL,former_server_id=$2,former_server_name='gone',state='orphaned',orphaned_at=now() WHERE id=$1`, orphan.ID, w.server)
	node := w.p.EnrollNode("other-db-node")
	otherServer, _ := w.p.CreateServer(w.rootC, node.NodeID, w.owner.ID)
	w.exec(`UPDATE servers.servers SET database_limit=1 WHERE id=$1`, otherServer)
	foreign := w.create(w.ownerC, otherServer, "foreign")

	path := "/api/application/database-hosts/" + w.host + "/databases"
	wantIDs := map[string]string{linked.ID: w.server, orphan.ID: "", foreign.ID: otherServer}
	next := path + "?limit=1"
	for page := range len(wantIDs) {
		var got openapi.HostedDatabaseList
		w.want(w.rootC, http.MethodGet, next, nil, http.StatusOK, "").JSON(t, &got)
		if len(got.Data) != 1 {
			t.Fatalf("page %d: %+v", page, got)
		}
		entry := got.Data[0]
		wantServer, ok := wantIDs[entry.Database.Id]
		if !ok || (entry.ServerId == nil) != (wantServer == "") || (entry.ServerId != nil && *entry.ServerId != wantServer) {
			t.Fatalf("page %d has unexpected database or owning server: %+v", page, entry)
		}
		delete(wantIDs, entry.Database.Id)
		if (got.NextCursor != nil) != (len(wantIDs) > 0) {
			t.Fatalf("page %d: unexpected next_cursor %v", page, got.NextCursor)
		}
		if got.NextCursor != nil {
			next = path + "?limit=1&cursor=" + url.QueryEscape(*got.NextCursor)
		}
	}

	ctx := context.Background()
	root := authz.Subject{UserID: w.root.ID, RootAdmin: true}
	delegate := w.p.CreateUser("host-reader", false)
	hostRead, serverRead := []string{"admin.database_hosts.read"}, []string{"admin.servers.read"}
	hostRoleName, serverRoleName := "Read database hosts", "Read servers on one node"
	hostRole, err := w.p.App.Roles.Create(ctx, root, authz.RoleInput{Name: &hostRoleName, Permissions: &hostRead})
	if err != nil {
		t.Fatal(err)
	}
	nodes := authz.OnNodes(w.node.NodeID)
	serverRole, err := w.p.App.Roles.Create(ctx, root, authz.RoleInput{Name: &serverRoleName, Permissions: &serverRead, Nodes: &nodes})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.p.App.Roles.AssignRoles(ctx, root, delegate.ID, []string{hostRole.ID, serverRole.ID}); err != nil {
		t.Fatal(err)
	}
	var scoped openapi.HostedDatabaseList
	w.want(w.p.Login(delegate), http.MethodGet, path+"?limit=1", nil, http.StatusOK, "").JSON(t, &scoped)
	if len(scoped.Data) != 1 || scoped.Data[0].Database.Id != linked.ID || scoped.NextCursor != nil {
		t.Fatalf("scoped page includes an out-of-scope row or cursor: %+v", scoped)
	}
	w.want(w.ownerC, http.MethodGet, path, nil, http.StatusForbidden, string(apierrors.Forbidden))
	w.want(w.rootC, http.MethodGet, path+"?cursor=invalid", nil, http.StatusUnprocessableEntity, string(apierrors.ValidationFailed))
	w.want(w.rootC, http.MethodGet, "/api/application/database-hosts/"+ids.New(ids.DatabaseHost)+"/databases", nil, http.StatusNotFound, string(apierrors.NotFound))
	w.noPasswordsLeaked()
}

// Task: TASK-0541 AC-03
func TestDatabaseCreationSettings(t *testing.T) {
	w := setup(t)
	sudo := w.p.SudoLogin(w.root)
	settings := func(values map[string]any) {
		t.Helper()
		w.want(sudo, http.MethodPatch, "/api/application/settings", map[string]any{"values": values}, http.StatusOK, "")
	}
	client := "/api/client/servers/" + w.server + "/databases"
	admin := "/api/application/servers/" + w.server + "/databases"
	create := func(path, cookie string, body map[string]any, wantHost string) {
		t.Helper()
		var d openapi.Database
		w.want(cookie, http.MethodPost, path, body, http.StatusAccepted, "").JSON(t, &d)
		if d.HostId != wantHost {
			t.Fatalf("placed %s on %s, want %s", d.Schema, d.HostId, wantHost)
		}
	}
	var local openapi.DatabaseHost
	w.want(w.rootC, http.MethodPost, "/api/application/database-hosts", map[string]any{"name": "Local", "host": "127.0.0.1",
		"port": 3307, "admin_user": "root", "admin_password": "HostAdminPassword", "allow_private_network": true,
		"max_databases": 3, "node_ids": []string{w.node.NodeID}}, http.StatusCreated, "").JSON(t, &local)

	settings(map[string]any{"databases.client_creation_enabled": false})
	w.want(w.ownerC, http.MethodPost, client, map[string]any{"name": "blocked"}, http.StatusForbidden, string(apierrors.Forbidden))
	create(admin, w.rootC, map[string]any{"name": "admin", "host_id": local.Id}, local.Id)

	settings(map[string]any{"databases.client_creation_enabled": nil})
	other := w.createServer(3)
	create("/api/client/servers/"+other+"/databases", w.ownerC, map[string]any{"name": "least_loaded"}, w.host)
	create("/api/application/servers/"+other+"/databases", w.rootC, map[string]any{"name": "fill_local", "host_id": local.Id}, local.Id)

	settings(map[string]any{"databases.prefer_local_hosts": true})
	create(client, w.ownerC, map[string]any{"name": "prefer_local"}, local.Id)
	create(client, w.ownerC, map[string]any{"name": "fallback"}, w.host)
	w.want(w.ownerC, http.MethodPost, client, map[string]any{"name": "over_limit"}, http.StatusConflict, string(apierrors.DatabaseLimitReached))
}
