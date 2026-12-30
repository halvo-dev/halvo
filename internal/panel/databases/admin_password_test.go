package databases_test

import (
	"slices"
	"strconv"
	"testing"

	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/databases"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/platform/keys"
	"github.com/halvo/halvo/internal/shared/secret"
)

// An admin reads a database password only with admin.servers.databases on the
// node of the server, and only the committed one of a ready database.
//
// Task: TASK-0529 (S-01, SPEC-0010 D4)
func TestAttackAdminDatabasePassword(t *testing.T) {
	w := databaseSetup(t)
	d := w.reserve(w.fakeHost(nil), "admin_password")
	_, err := w.s.AdminDatabasePassword(t.Context(), w.admin, w.server, d.ID)
	code(t, err, apierrors.DatabaseBusy)

	password := secret.New("CommittedPassword")
	sealed, err := keys.Seal(w.s.Master, "database/"+d.ID, password)
	if err != nil {
		t.Fatal(err)
	}
	w.exec(`UPDATE databases.operations SET state='succeeded',phase='verified',finished_at=$2 WHERE id=$1`, *d.CurrentOperationID, w.p.Clock.Now())
	w.exec(`UPDATE databases.databases SET state='ready',password=$2,user_owned=true,schema_owned=true WHERE id=$1`, d.ID, sealed)

	other, _ := w.p.CreateNode("other-node")
	hosts := map[string]bool{d.HostID: true, w.fakeHost(nil, w.node).ID: true, w.fakeHost(nil, other, w.node).ID: true, w.fakeHost(nil, other).ID: false, "dbh_missing": false}
	for _, tc := range []struct {
		name  string
		scope authz.NodeScope
		perm  permissions.Permission
		want  apierrors.Code
	}{
		{"db-reader", authz.NodeScope{All: true}, permissions.AdminServersRead, apierrors.Forbidden},
		{"db-other", authz.NodeScope{NodeIDs: []string{other}}, permissions.AdminServersDatabases, apierrors.NotFound},
		{"db-admin", authz.NodeScope{NodeIDs: []string{w.node}}, permissions.AdminServersDatabases, ""},
	} {
		u, perms := w.p.CreateUser(tc.name, false), []string{string(tc.perm)}
		role, err := w.p.App.Roles.Create(t.Context(), w.admin, authz.RoleInput{Name: &tc.name, Permissions: &perms, Nodes: &tc.scope})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.p.App.Roles.AssignRoles(t.Context(), w.admin, u.ID, []string{role.ID}); err != nil {
			t.Fatal(err)
		}
		sub := paneltest.Subject(u)
		got, err := w.s.AdminDatabasePassword(t.Context(), sub, w.server, d.ID)
		if tc.want != "" {
			code(t, err, tc.want)
		} else if err != nil || got.Reveal() != password.Reveal() {
			t.Fatalf("%s: %v", tc.name, err)
		}
		many, err := w.s.AdminDatabases(t.Context(), sub, []string{d.ID, "db_other"})
		if tc.want == apierrors.Forbidden {
			code(t, err, tc.want)
		} else if _, found := many[d.ID]; err != nil || found != (tc.want == "") || len(many) > 1 {
			t.Fatalf("%s: databases %v %v", tc.name, many, err)
		}
		if err := w.s.MayManageServer(t.Context(), sub, w.server); tc.want != "" {
			code(t, err, tc.want)
		} else if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		for host, want := range hosts {
			if takes, err := w.s.HostTakesServer(t.Context(), sub, w.server, host); tc.want != "" {
				code(t, err, tc.want)
			} else if err != nil || takes != want {
				t.Fatalf("%s: host %s: %t %v, want %t", tc.name, host, takes, err, want)
			}
		}
		// The permission of an admin does not open the view of a user.
		_, err = w.s.DatabasePassword(t.Context(), sub, w.server, d.ID)
		code(t, err, apierrors.NotFound)
	}
	// A database is reached only through its own server.
	second, _ := w.p.CreateServer(w.p.Login(w.adminUser), w.node, w.owner.UserID)
	w.exec(`UPDATE servers.servers SET provisioning='ready',install_state='skipped' WHERE id=$1`, second)
	if got, err := w.s.DatabasePassword(t.Context(), w.owner, w.server, d.ID); err != nil || got.Reveal() != password.Reveal() {
		t.Fatalf("the owner of the database: %v", err)
	}
	_, err = w.s.AdminDatabasePassword(t.Context(), w.admin, second, d.ID)
	code(t, err, apierrors.NotFound)
	_, err = w.s.DatabasePassword(t.Context(), w.owner, second, d.ID)
	code(t, err, apierrors.NotFound)
	// The owner has no admin permission.
	_, err = w.s.AdminDatabasePassword(t.Context(), w.owner, w.server, d.ID)
	code(t, err, apierrors.Forbidden)
	_, err = w.s.AdminDatabasePassword(t.Context(), w.admin, w.server, "db_other")
	code(t, err, apierrors.NotFound)
}

// The list for an admin has no database of a server in a deletion, and it is
// bounded.
//
// Task: TASK-0529 (S-07)
func TestAdminDatabases(t *testing.T) {
	w := databaseSetup(t)
	d := w.reserve(w.fakeHost(nil), "listed")
	read := func(list ...string) int {
		t.Helper()
		got, err := w.s.AdminDatabases(t.Context(), w.admin, list)
		if err != nil {
			t.Fatal(err)
		}
		return len(got)
	}
	if n := read(slices.Repeat([]string{d.ID}, databases.MaxDatabasesPerRead+1)...); n != 1 {
		t.Errorf("one database many times: %d", n)
	}
	for _, state := range []string{"pending", "forced"} {
		w.exec(`UPDATE servers.servers SET deletion_state=$2 WHERE id=$1`, w.server, state)
		if n := read(d.ID); n != 0 {
			t.Errorf("deletion state %s: %d databases", state, n)
		}
	}
	many := make([]string, databases.MaxDatabasesPerRead+1)
	for i := range many {
		many[i] = strconv.Itoa(i)
	}
	_, err := w.s.AdminDatabases(t.Context(), w.admin, many)
	code(t, err, apierrors.ValidationFailed)
}
