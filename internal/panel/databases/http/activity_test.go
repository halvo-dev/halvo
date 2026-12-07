package http_test

import (
	"net/http"
	"strings"
	"testing"

	genactivity "github.com/halvo/halvo/gen/activity"
	"github.com/halvo/halvo/internal/panel/activity/activitytest"
)

// SPEC-0008 D5, D6, D56 (TASK-0072): database creates, rotations and
// deletes record server:database.* with the schema, the database and its
// host; through the admin routes the admin outside the server is
// actor_is_admin (D4). Host create, update (changed names, never the
// password) and delete record admin:database_host.*. No event holds a
// password.
func TestDatabaseEventsRecorded(t *testing.T) {
	w := setup(t)
	srv := "/api/client/servers/" + w.server + "/databases"
	adm := "/api/application/servers/" + w.server + "/databases"
	owner, root := activitytest.Actor(genactivity.UserActor, w.owner.ID), activitytest.Actor(genactivity.UserActor, w.root.ID)

	mine := w.create(w.ownerC, w.server, "mine")
	var theirs database
	w.want(w.rootC, http.MethodPost, adm, map[string]any{"name": "theirs", "host_id": w.host}, http.StatusAccepted, "").JSON(t, &theirs)
	w.settle(mine.ID, *mine.Operation, "MinePassword0123456789abcdefABCDE")
	w.settle(theirs.ID, *theirs.Operation, "TheirPassword0123456789abcdefABCD")
	on := func(d database) []activitytest.Want {
		return []activitytest.Want{activitytest.Server(w.server), activitytest.HasSubject("database", d.ID), activitytest.HasSubject("database_host", w.host),
			activitytest.Props(map[string]any{"schema": d.Schema})}
	}
	activitytest.AssertOne(t, w.p.Pool, genactivity.ServerDatabaseCreate, append(on(mine), owner, activitytest.Admin(false))...)
	activitytest.AssertOne(t, w.p.Pool, genactivity.ServerDatabaseCreate, append(on(theirs), root, activitytest.Admin(true))...)

	w.want(w.ownerC, http.MethodPost, srv+"/"+mine.ID+"/password", nil, http.StatusAccepted, "")
	w.want(w.rootC, http.MethodPost, adm+"/"+theirs.ID+"/password", nil, http.StatusAccepted, "")
	activitytest.AssertOne(t, w.p.Pool, genactivity.ServerDatabaseRotatePassword, append(on(mine), owner)...)
	activitytest.AssertOne(t, w.p.Pool, genactivity.ServerDatabaseRotatePassword, append(on(theirs), root, activitytest.Admin(true))...)
	w.want(w.ownerC, http.MethodDelete, srv+"/"+mine.ID, nil, http.StatusAccepted, "")
	w.want(w.rootC, http.MethodDelete, adm+"/"+theirs.ID, nil, http.StatusAccepted, "")
	activitytest.AssertOne(t, w.p.Pool, genactivity.ServerDatabaseDelete, append(on(mine), owner)...)
	activitytest.AssertOne(t, w.p.Pool, genactivity.ServerDatabaseDelete, append(on(theirs), root, activitytest.Admin(true))...)

	// Hosts.
	host := activitytest.HasSubject("database_host", w.host)
	activitytest.AssertOne(t, w.p.Pool, genactivity.AdminDatabaseHostCreate, host, root, activitytest.Props(map[string]any{"name": "Games", "engine": "mariadb"}))
	hosts := "/api/application/database-hosts/" + w.host
	w.want(w.rootC, http.MethodPatch, hosts, map[string]any{"name": "Renamed", "max_databases": 9}, http.StatusOK, "")
	w.want(w.rootC, http.MethodPatch, hosts, map[string]any{"admin_password": "RotatedHostAdminPassword"}, http.StatusOK, "")
	w.passwords = append(w.passwords, "RotatedHostAdminPassword")
	activitytest.AssertOne(t, w.p.Pool, genactivity.AdminDatabaseHostUpdate, host, root, activitytest.Props(map[string]any{"changed": []string{"name", "max_databases"}}))
	activitytest.AssertOne(t, w.p.Pool, genactivity.AdminDatabaseHostUpdate, host, activitytest.Props(map[string]any{"changed": []string{"admin_password"}}))
	w.exec(`DELETE FROM databases.databases WHERE host_id=$1`, w.host)
	w.want(w.rootC, http.MethodDelete, hosts, nil, http.StatusNoContent, "")
	activitytest.AssertOne(t, w.p.Pool, genactivity.AdminDatabaseHostDelete, host, root, activitytest.Props(map[string]any{"name": "Renamed"}))

	for _, e := range activitytest.Events(t, w.p.Pool, "") {
		for _, pw := range append(w.passwords, "HostAdminPassword") {
			if strings.Contains(e.String(), pw) {
				t.Fatalf("a password in %s", e)
			}
		}
	}
}
