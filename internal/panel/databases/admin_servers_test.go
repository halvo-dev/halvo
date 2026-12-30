package databases_test

import (
	"reflect"
	"testing"

	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/databases"
	"github.com/halvo/halvo/internal/panel/paneltest"
)

// The databases of many servers are read with admin.servers.databases on the
// nodes of the servers; the servers on another node have none in the answer.
//
// Task: TASK-0528 (S-01, SPEC-0010 D4)
func TestAttackServerDatabaseIDs(t *testing.T) {
	w := databaseSetup(t)
	host := w.fakeHost(nil)
	first, second := w.reserve(host, "first"), w.reserve(host, "second")
	list := []string{w.server, "srv_other"}
	all := map[string][]string{w.server: {first.ID, second.ID}}
	other, _ := w.p.CreateNode("other-node")
	for _, tc := range []struct {
		name  string
		scope authz.NodeScope
		perm  permissions.Permission
		want  map[string][]string // nil: refused
	}{
		{"ids-reader", authz.NodeScope{All: true}, permissions.AdminServersRead, nil},
		{"ids-other", authz.NodeScope{NodeIDs: []string{other}}, permissions.AdminServersDatabases, map[string][]string{}},
		{"ids-admin", authz.NodeScope{NodeIDs: []string{w.node}}, permissions.AdminServersDatabases, all},
	} {
		u, perms := w.p.CreateUser(tc.name, false), []string{string(tc.perm)}
		role, err := w.p.App.Roles.Create(t.Context(), w.admin, authz.RoleInput{Name: &tc.name, Permissions: &perms, Nodes: &tc.scope})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.p.App.Roles.AssignRoles(t.Context(), w.admin, u.ID, []string{role.ID}); err != nil {
			t.Fatal(err)
		}
		got, err := w.s.ServerDatabaseIDs(t.Context(), paneltest.Subject(u), list)
		if tc.want == nil {
			code(t, err, apierrors.Forbidden)
		} else if err != nil || !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s: %v %v, want %v", tc.name, got, err, tc.want)
		}
	}
	_, err := w.s.ServerDatabaseIDs(t.Context(), w.owner, list)
	code(t, err, apierrors.Forbidden)
	w.exec(`UPDATE servers.servers SET deletion_state = 'pending' WHERE id = $1`, w.server)
	if got, err := w.s.ServerDatabaseIDs(t.Context(), w.admin, list); err != nil || len(got) != 0 {
		t.Errorf("a server that is being deleted: %v %v", got, err)
	}
	if _, err := w.s.ServerDatabaseIDs(t.Context(), w.admin, make([]string, databases.MaxServersPerRead)); err != nil {
		t.Errorf("as many servers as allowed: %v", err)
	}
	if _, err := w.s.ServerDatabaseIDs(t.Context(), w.admin, make([]string, databases.MaxServersPerRead+1)); err == nil {
		t.Error("the bound of one read is not checked")
	}
}
