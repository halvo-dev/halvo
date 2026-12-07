package servers_test

import (
	"context"
	"net/http"
	"testing"

	"github.com/jackc/pgx/v5"

	genactivity "github.com/halvo/halvo/gen/activity"
	"github.com/halvo/halvo/internal/panel/activity/activitytest"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/shared/ids"
)

// linkedCommand asserts that the event names, as command_id, a command of
// action for serverID in servers.commands, and returns it.
func (w *lw) linkedCommand(t *testing.T, e activitytest.Event, serverID, action string) string {
	t.Helper()
	id, _ := e.Properties["command_id"].(string)
	if !ids.Valid(ids.Command, id) {
		t.Fatalf("%s: command_id %v", e.Name, e.Properties["command_id"])
	}
	if a := w.text("SELECT action FROM servers.commands WHERE id = $1 AND server_id = $2", id, serverID); a == nil || *a != action {
		t.Fatalf("%s: command %s is %v, want %s of %s", e.Name, id, a, action, serverID)
	}
	return id
}

// G2-GAP-2 (T-P07): every action that queues a node command records the
// command's ID in its activity event, the same ID as the servers.commands
// row and the ID the API answers with, so the actor of the event is linked
// to the command the daemon reports on. A suspension of an offline server
// queues no stop and records none.
func TestActivityLinksActorToCommand(t *testing.T) {
	t.Parallel()
	w := newLW(t)
	rec := &recordingSender{}
	w.p.App.Servers.SetSender(rec)
	ctx := context.Background()
	user := activitytest.Actor(genactivity.UserActor, w.owner.ID)
	root := activitytest.Actor(genactivity.UserActor, w.root.ID)

	srv := w.ownedServer(nil)
	created := activitytest.AssertOne(t, w.p.Pool, genactivity.AdminServerCreate, activitytest.Server(srv), root)
	w.linkedCommand(t, created, srv, "create")

	res := w.power(w.ownerSession, srv, "restart")
	okStatus(t, "restart", res, http.StatusAccepted)
	restart := activitytest.AssertOne(t, w.p.Pool, genactivity.ServerPowerRestart, activitytest.Server(srv), user, activitytest.Prop("source", "api"))
	if id := w.linkedCommand(t, restart, srv, "restart"); id != commandID(t, res) {
		t.Fatalf("restart event names %s, the API answered %s", id, commandID(t, res))
	}
	// The daemon's result is reported under the same ID (CommandResult.command_id).
	if _, err := w.p.App.Servers.Deliver(ctx, commandID(t, res)); err != nil {
		t.Fatal(err)
	}
	if got := rec.last().cmd.GetCommandId(); got != commandID(t, res) {
		t.Fatalf("delivered command %s, want %s", got, commandID(t, res))
	}

	res = w.do(w.ownerSession, http.MethodPost, w.clientPath(srv, "/reinstall"), nil)
	okStatus(t, "reinstall", res, http.StatusAccepted)
	reinstall := activitytest.AssertOne(t, w.p.Pool, genactivity.ServerReinstall, activitytest.Server(srv), user)
	if id := w.linkedCommand(t, reinstall, srv, "reinstall"); id != commandID(t, res) {
		t.Fatalf("reinstall event names %s, the API answered %s", id, commandID(t, res))
	}

	resized := w.ownedServer(nil)
	res = w.update(resized, map[string]any{"limits": limits(1024, 100, 1024)})
	okStatus(t, "resources", res, http.StatusAccepted)
	resources := activitytest.AssertOne(t, w.p.Pool, genactivity.AdminServerResources, activitytest.Server(resized), root)
	if id := w.linkedCommand(t, resources, resized, "update_resources"); id != commandID(t, res) {
		t.Fatalf("resources event names %s, the API answered %s", id, commandID(t, res))
	}

	running := w.ownedServer(nil)
	w.exec("UPDATE servers.servers SET runtime_state = 'running' WHERE id = $1", running)
	effect := ids.New(ids.Command)
	if err := w.p.App.Servers.ScheduledConsole(ctx, paneltest.Subject(w.owner), running, "say hi", effect, func(pgx.Tx) error { return nil }); err != nil {
		t.Fatal(err)
	}
	console := activitytest.AssertOne(t, w.p.Pool, genactivity.ServerConsoleCommand, activitytest.Server(running), user, activitytest.Prop("source", "schedule"))
	if id := w.linkedCommand(t, console, running, "console"); id != effect {
		t.Fatalf("console event names %s, the schedule queued %s", id, effect)
	}
	okStatus(t, "suspend running", w.do(w.admin, http.MethodPost, w.adminPath(running, "/suspension"), map[string]any{"suspended": true}), http.StatusOK)
	suspended := activitytest.AssertOne(t, w.p.Pool, genactivity.AdminServerSuspend, activitytest.Server(running), root)
	if id := w.linkedCommand(t, suspended, running, "stop"); id != w.lastCommand(running, "stop") {
		t.Fatalf("suspend event names %s", id)
	}

	offline := w.ownedServer(nil)
	okStatus(t, "suspend offline", w.do(w.admin, http.MethodPost, w.adminPath(offline, "/suspension"), map[string]any{"suspended": true}), http.StatusOK)
	if e := activitytest.AssertOne(t, w.p.Pool, genactivity.AdminServerSuspend, activitytest.Server(offline), root); e.Properties["command_id"] != nil {
		t.Fatalf("suspension without a stop names %v", e.Properties["command_id"])
	}

	deleted := w.ownedServer(nil)
	cmd := w.mustDelete(deleted, false)
	del := activitytest.AssertOne(t, w.p.Pool, genactivity.AdminServerDelete, activitytest.Server(deleted), root)
	if id := w.linkedCommand(t, del, deleted, "delete"); id != cmd {
		t.Fatalf("delete event names %s, the API answered %s", id, cmd)
	}
}
