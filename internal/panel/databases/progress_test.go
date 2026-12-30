package databases_test

import (
	"encoding/json"
	"strings"
	"testing"

	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/databases"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/platform/keys"
	"github.com/halvo/halvo/internal/shared/secret"
)

// The subject that started an operation sees how it goes on, with the
// permission of the start and without any password. Nobody else does, and not
// this subject either once the permission is gone.
//
// Task: TASK-0531 AC-03 (S-01, S-13)
func TestProgressOfAStartedOperation(t *testing.T) {
	w := databaseSetup(t)
	w.fakeHost(nil)
	holds := func(p ...permissions.Permission) {
		w.s.TxGrants = func(db.DBTX) authz.GrantSource { return databaseGrants(p) }
	}
	holds(permissions.ServerDatabasesCreate)
	started, err := w.s.StartCreate(t.Context(), w.owner, w.server, databases.CreateInput{Name: "progress"})
	if err != nil {
		t.Fatal(err)
	}
	progress := func(want string) databases.Progress {
		t.Helper()
		p, err := w.s.ProgressOf(t.Context(), w.owner, started)
		if err != nil || p.State != want {
			t.Fatalf("%+v, %v, want %s", p, err, want)
		}
		return p
	}
	d := progress("pending").Database
	if d.ServerID == nil || *d.ServerID != w.server || !strings.HasSuffix(d.Schema, "_progress") {
		t.Fatalf("%+v", d)
	}
	if _, err := w.s.GetOperation(t.Context(), w.owner, w.server, d.ID, *d.CurrentOperationID, false); err == nil {
		t.Fatal("the native read needs server.databases.read")
	}
	stranger := paneltest.Subject(w.p.CreateUser("database-stranger", false))
	_, err = w.s.ProgressOf(t.Context(), stranger, started)
	code(t, err, apierrors.Forbidden)
	_, err = w.s.ProgressOf(t.Context(), w.owner, databases.Started{})
	code(t, err, apierrors.Forbidden)
	holds(permissions.ServerDatabasesUpdate)
	_, err = w.s.ProgressOf(t.Context(), w.owner, started)
	code(t, err, apierrors.Forbidden)
	holds(permissions.ServerDatabasesCreate)

	const password = "the-password-that-stays-inside-1"
	sealed, err := keys.Seal(w.s.Master, "database/"+d.ID, secret.New(password))
	if err != nil {
		t.Fatal(err)
	}
	w.exec(`UPDATE databases.operations SET state='succeeded',phase='verified',finished_at=$2 WHERE id=$1`, *d.CurrentOperationID, w.p.Clock.Now())
	w.exec(`UPDATE databases.databases SET state='ready',password=$2,user_owned=true,schema_owned=true WHERE id=$1`, d.ID, sealed)
	if raw, err := json.Marshal(progress("succeeded")); err != nil || strings.Contains(strings.ToLower(string(raw)), "password") {
		t.Fatalf("%s, %v", raw, err)
	}

	holds(permissions.ServerDatabasesUpdate)
	if started, err = w.s.StartRotation(t.Context(), w.owner, w.server, d.ID); err != nil {
		t.Fatal(err)
	}
	d = progress("pending").Database
	w.exec(`UPDATE databases.operations SET state='failed',error_type='urn:halvo:problem:database_host_unavailable',finished_at=$2 WHERE id=$1`, *d.CurrentOperationID, w.p.Clock.Now())
	if p := progress("failed"); p.ErrorType == nil || *p.ErrorType != "urn:halvo:problem:database_host_unavailable" {
		t.Fatalf("%+v", p)
	}
}

// Who may rotate learns whether the database is one of the server. Another
// permission, another server and another user learn no more than natively.
//
// Task: TASK-0531 AC-01 (S-01)
func TestAttackCheckRotation(t *testing.T) {
	w := databaseSetup(t)
	d := w.reserve(w.fakeHost(nil), "rotation")
	holds := func(p ...permissions.Permission) {
		w.s.TxGrants = func(db.DBTX) authz.GrantSource { return databaseGrants(p) }
	}
	holds(permissions.ServerDatabasesUpdate)
	if err := w.s.CheckRotation(t.Context(), w.owner, w.server, d.ID); err != nil {
		t.Fatal(err)
	}
	if n := w.count(`SELECT count(*) FROM databases.operations WHERE kind='rotate'`); n != 0 {
		t.Fatalf("%d rotations after the check", n)
	}
	code(t, w.s.CheckRotation(t.Context(), w.owner, w.server, "db_unknown"), apierrors.NotFound)
	other, _ := w.p.CreateServer(w.p.Login(w.adminUser), w.node, w.owner.UserID)
	code(t, w.s.CheckRotation(t.Context(), w.owner, other, d.ID), apierrors.NotFound)
	code(t, w.s.CheckRotation(t.Context(), w.owner, "srv_unknown", d.ID), apierrors.NotFound)
	holds(permissions.ServerDatabasesRead, permissions.ServerDatabasesCreate, permissions.ServerDatabasesDelete)
	code(t, w.s.CheckRotation(t.Context(), w.owner, w.server, d.ID), apierrors.Forbidden)
}
