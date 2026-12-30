package http_test

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	genactivity "github.com/halvo/halvo/gen/activity"
	"github.com/halvo/halvo/internal/panel/activity/activitytest"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/settings"
	"github.com/halvo/halvo/internal/shared/ids"
)

// failingRecorder is an activity log that stores nothing.
type failingRecorder struct{}

func (failingRecorder) Record(context.Context, pgx.Tx, genactivity.Event, ...genactivity.RecordOption) error {
	return errors.New("the activity log is full")
}

// Every read of a password leaves one event, whoever reads, and a refused one
// leaves none. Without the event there is no password.
//
// Task: TASK-0743 AC-01, AC-02, AC-03, AC-04 (S-13)
func TestAttackPasswordReadWithoutAnEvent(t *testing.T) {
	const password = "ReadPassword0123456789abcdefABCDE"
	w := setup(t)
	srv := "/api/client/servers/" + w.server
	d, busy := w.create(w.ownerC, w.server, "main"), w.create(w.ownerC, w.server, "busy")
	w.settle(d.ID, *d.Operation, password)
	path := srv + "/databases/" + d.ID + "/password"

	viewer := w.member(w.server, "server.databases.read", "server.databases.view_password")
	viewerID := w.text(`SELECT user_id FROM authz.subusers WHERE server_id=$1`, w.server)
	viewerName := w.text(`SELECT username FROM auth.users WHERE id=$1`, viewerID)
	updater := w.member(w.server, "server.databases.read", "server.databases.update")
	var key struct {
		ID  string `json:"id"`
		Key string `json:"key"`
	}
	res := w.p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/client/account/api-keys", Cookie: w.p.SudoLogin(w.owner), Body: map[string]any{"description": "backup"}})
	if res.Status != http.StatusCreated {
		t.Fatalf("API key: %d %s", res.Status, res.Body)
	}
	res.JSON(t, &key)

	for _, reader := range []struct {
		name, cookie, key string
		kind              genactivity.ActorKind
		id                string
		admin             bool
	}{
		{name: "owner", cookie: w.ownerC, kind: genactivity.UserActor, id: w.owner.ID},
		{name: "subuser", cookie: viewer, kind: genactivity.UserActor, id: viewerID},
		{name: "admin", cookie: w.rootC, kind: genactivity.UserActor, id: w.root.ID, admin: true},
		{name: "API key", key: key.Key, kind: genactivity.APIKeyActor, id: key.ID},
	} {
		before := activitytest.LastID(t, w.p.Pool)
		req := paneltest.Request{Method: http.MethodGet, Path: path, Cookie: reader.cookie}
		if reader.key != "" {
			req.Headers = map[string]string{"Authorization": "Bearer " + reader.key}
		}
		if res := w.p.Do(req); res.Status != http.StatusOK || !strings.Contains(string(res.Body), password) {
			t.Fatalf("%s: %d", reader.name, res.Status)
		}
		activitytest.AssertOne(t, w.p.Pool, genactivity.ServerDatabaseViewPassword, activitytest.After(before), activitytest.Actor(reader.kind, reader.id), activitytest.Admin(reader.admin),
			activitytest.Server(w.server), activitytest.HasSubject("database", d.ID), activitytest.Props(map[string]any{"schemas": []string{d.Schema}, "count": 1}))
		if n := activitytest.Count(t, w.p.Pool, "", activitytest.After(before)); n != 1 {
			t.Errorf("%s: %d events, want one", reader.name, n)
		}
	}

	// The owner sees the subuser, and an admin only with the setting for it.
	// The activity of a server has the names of the users, not their IDs.
	seen := func() (n int, admin, subuser bool) {
		t.Helper()
		body := string(w.want(w.ownerC, http.MethodGet, srv+"/activity?event=server:database.view-password", nil, http.StatusOK, "").Body)
		return strings.Count(body, `"event":"server:database.view-password"`), strings.Contains(body, `"name":"`+w.root.Username+`"`), strings.Contains(body, `"name":"`+viewerName+`"`)
	}
	if n, admin, subuser := seen(); n != 3 || admin || !subuser {
		t.Errorf("without the setting the owner sees %d events, admin %t, subuser %t", n, admin, subuser)
	}
	if _, err := w.p.App.Settings.Update(t.Context(), genactivity.Event{Actor: genactivity.Actor{Kind: genactivity.SystemActor}}, map[string]settings.Change{"activity.show_admin_on_servers": {Value: true}}); err != nil {
		t.Fatal(err)
	}
	if n, admin, subuser := seen(); n != 4 || !admin || !subuser {
		t.Errorf("with the setting the owner sees %d events, admin %t, subuser %t", n, admin, subuser)
	}

	second := w.createServer(1)
	before := activitytest.LastID(t, w.p.Pool)
	refused := func(name, cookie, path string, status int) {
		t.Helper()
		if res := w.do(cookie, http.MethodGet, path, nil); res.Status != status || strings.Contains(string(res.Body), password) {
			t.Errorf("%s: %d %s, want %d", name, res.Status, res.Body, status)
		}
	}
	refused("nobody", "", path, http.StatusUnauthorized)
	refused("without the permission", updater, path, http.StatusForbidden)
	refused("another server", w.ownerC, "/api/client/servers/"+second+"/databases/"+d.ID+"/password", http.StatusNotFound)
	refused("unknown", w.ownerC, srv+"/databases/"+ids.New(ids.Database)+"/password", http.StatusNotFound)
	refused("not ready", w.ownerC, srv+"/databases/"+busy.ID+"/password", http.StatusConflict)
	recorder := w.p.App.Databases.Recorder
	w.p.App.Databases.Recorder = failingRecorder{}
	refused("failing activity log", w.ownerC, path, http.StatusInternalServerError)
	w.p.App.Databases.Recorder = nil
	refused("no activity log", w.ownerC, path, http.StatusInternalServerError)
	w.p.App.Databases.Recorder = recorder
	w.exec(`UPDATE servers.servers SET suspended_at=now() WHERE id=$1`, w.server)
	refused("suspended", w.ownerC, path, http.StatusConflict)
	if n := activitytest.Count(t, w.p.Pool, genactivity.ServerDatabaseViewPassword, activitytest.After(before)); n != 0 {
		t.Errorf("%d events of refused reads", n)
	}

	for _, e := range activitytest.Events(t, w.p.Pool, "") {
		if strings.Contains(e.String(), password) {
			t.Errorf("a password in %s", e)
		}
	}
	if strings.Contains(w.p.Logs.String(), password) {
		t.Error("a password in the log of the panel")
	}
	w.noPasswordsLeaked()
}
