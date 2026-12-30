package databases_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	genactivity "github.com/halvo/halvo/gen/activity"
	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/activity/activitytest"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/databases"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/platform/keys"
	"github.com/halvo/halvo/internal/panel/settings"
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/halvo/halvo/internal/shared/secret"
)

// An admin reads a database password only with admin.servers.databases on the
// node of the server, and only the committed one of a ready database.
//
// Task: TASK-0529 (S-01, SPEC-0010 D4)
func TestAttackAdminDatabasePassword(t *testing.T) {
	w := databaseSetup(t)
	d := w.reserve(w.fakeHost(nil), "admin_password")
	if got, err := w.s.AdminDatabasePasswords(t.Context(), w.admin, []string{d.ID}); err != nil || len(got) != 0 {
		t.Fatalf("a database without a committed password: %d %v", len(got), err)
	}
	password := secret.New("CommittedPassword")
	w.ready(d, password)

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
		before := activitytest.LastID(t, w.p.Pool)
		got, err := w.s.AdminDatabasePasswords(t.Context(), sub, []string{d.ID, "db_other"})
		if tc.want == apierrors.Forbidden {
			code(t, err, tc.want)
		} else if _, found := got[d.ID]; err != nil || found != (tc.want == "") || len(got) > 1 || found && got[d.ID].Reveal() != password.Reveal() {
			t.Fatalf("%s: %d passwords %v", tc.name, len(got), err)
		}
		if n := activitytest.Count(t, w.p.Pool, genactivity.ServerDatabaseViewPassword, activitytest.After(before)); n != len(got) {
			t.Errorf("%s: %d events for %d passwords", tc.name, n, len(got))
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
	_, err := w.s.DatabasePassword(t.Context(), w.owner, second, d.ID)
	code(t, err, apierrors.NotFound)
	// The owner has no admin permission.
	_, err = w.s.AdminDatabasePasswords(t.Context(), w.owner, []string{d.ID})
	code(t, err, apierrors.Forbidden)
}

// ready ends the creation of a database with this password.
func (w *databaseWorld) ready(d databases.Database, password secret.Secret) {
	w.t.Helper()
	w.exec(`UPDATE databases.operations SET state='succeeded',phase='verified',finished_at=$2 WHERE id=$1`, *d.CurrentOperationID, w.p.Clock.Now())
	w.exec(`UPDATE databases.databases SET state='ready',password=$2,user_owned=true,schema_owned=true WHERE id=$1`, d.ID, w.seal(d.ID, password))
}

func (w *databaseWorld) seal(id string, password secret.Secret) []byte {
	w.t.Helper()
	sealed, err := keys.Seal(w.s.Master, "database/"+id, password)
	if err != nil {
		w.t.Fatal(err)
	}
	return sealed
}

// failingRecorder is an activity log that stores nothing.
type failingRecorder struct{}

func (failingRecorder) Record(context.Context, pgx.Tx, genactivity.Event, ...genactivity.RecordOption) error {
	return errors.New("the activity log is full")
}

// One read of many passwords is one event for each server, with the number of
// its databases and the first 20 names. Without the event there is no password.
//
// Task: TASK-0740 AC-01, AC-02, AC-03
func TestAdminPasswordsLeaveOneEvent(t *testing.T) {
	w := databaseSetup(t)
	first := w.reserve(w.fakeHost(nil), "d00")
	w.ready(first, secret.New("ViewedPassword00"))
	second, _ := w.p.CreateServer(w.p.Login(w.adminUser), w.node, w.owner.UserID)

	// 25 databases of one server and one of another; two of them have no
	// password that counts.
	all, names, want := []string{first.ID}, []string{first.Schema}, map[string]string{first.ID: "ViewedPassword00"}
	add := func(server, name, state string) string {
		t.Helper()
		id, password := ids.New(ids.Database), "ViewedPassword"+name
		w.exec(`INSERT INTO databases.databases SELECT (jsonb_populate_record(d, jsonb_build_object('id',$2::text,'server_id',$3::text,'schema',$4::text,'username',$4::text,'state',$5::text,'current_operation_id',NULL))).*
			FROM databases.databases d WHERE id=$1`, first.ID, id, server, "s_"+name, state)
		w.exec(`UPDATE databases.databases SET password=$2 WHERE id=$1`, id, w.seal(id, secret.New(password)))
		if all = append(all, id); state == "ready" {
			want[id] = password
		}
		return id
	}
	for i := 24; i > 0; i-- {
		name := fmt.Sprintf("d%02d", i)
		add(w.server, name, "ready")
		names = append(names, "s_"+name)
	}
	other := add(second, "other", "ready")
	add(w.server, "busy", "rotating")
	slices.Sort(names)

	got, err := w.s.AdminDatabasePasswords(t.Context(), w.admin, append(all, all...))
	if err != nil {
		t.Fatal(err)
	}
	for id, password := range got {
		if password.Reveal() != want[id] {
			t.Errorf("the password of another database for %s", id)
		}
	}
	if len(got) != len(want) {
		t.Errorf("%d passwords, want %d", len(got), len(want))
	}
	admin := []activitytest.Want{activitytest.Actor(genactivity.UserActor, w.admin.UserID), activitytest.Admin(true)}
	many := activitytest.AssertOne(t, w.p.Pool, genactivity.ServerDatabaseViewPassword, append(admin, activitytest.Server(w.server),
		activitytest.Props(map[string]any{"schemas": names[:20], "count": 25}))...)
	if len(many.Subjects) != 21 { // the server and the databases with a name
		t.Errorf("%d subjects: %s", len(many.Subjects), many)
	}
	activitytest.AssertOne(t, w.p.Pool, genactivity.ServerDatabaseViewPassword, append(admin, activitytest.Server(second), activitytest.HasSubject("database", other),
		activitytest.Props(map[string]any{"schemas": []string{"s_other"}, "count": 1}))...)
	if n := activitytest.Count(t, w.p.Pool, genactivity.ServerDatabaseViewPassword); n != 2 {
		t.Errorf("%d events, want one for each server", n)
	}
	for _, e := range activitytest.Events(t, w.p.Pool, "") {
		if strings.Contains(e.String(), "ViewedPassword") {
			t.Errorf("a password in %s", e)
		}
	}

	// The log of the admins finds the events by their name. The owner sees what
	// an admin does only with the setting for it, like every other action.
	shown := func(user paneltest.User, path string) string {
		t.Helper()
		res := w.p.Do(paneltest.Request{Method: http.MethodGet, Path: path + "?event=server:database.view-password", Cookie: w.p.Login(user)})
		if res.Status != http.StatusOK {
			t.Fatalf("%s: %d %s", path, res.Status, res.Body)
		}
		return string(res.Body)
	}
	if log := shown(w.adminUser, "/api/application/activity"); strings.Count(log, `"event":"server:database.view-password"`) != 2 || !strings.Contains(log, `"schemas":["s_other"]`) {
		t.Errorf("the log of the admins: %s", log)
	}
	path := "/api/client/servers/" + second + "/activity"
	if log := shown(w.ownerUser, path); strings.Contains(log, "view-password") {
		t.Errorf("the log of the server without the setting: %s", log)
	}
	if _, err := w.p.App.Settings.Update(t.Context(), genactivity.Event{Actor: genactivity.Actor{Kind: genactivity.SystemActor}}, map[string]settings.Change{"activity.show_admin_on_servers": {Value: true}}); err != nil {
		t.Fatal(err)
	}
	if log := shown(w.ownerUser, path); !strings.Contains(log, `"schemas":["s_other"]`) {
		t.Errorf("the log of the server: %s", log)
	}

	for name, recorder := range map[string]genactivity.Recorder{"failing": failingRecorder{}, "none": nil} {
		s := *w.s
		s.Recorder = recorder
		if got, err := s.AdminDatabasePasswords(t.Context(), w.admin, all); err == nil || got != nil || strings.Contains(err.Error(), "ViewedPassword") {
			t.Errorf("recorder %s: %d passwords, error %v", name, len(got), err)
		}
	}
	if n := activitytest.Count(t, w.p.Pool, genactivity.ServerDatabaseViewPassword); n != 2 {
		t.Errorf("%d events after a read that failed", n)
	}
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
