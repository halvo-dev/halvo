package client_test

import (
	"net/http"
	"slices"
	"strings"
	"testing"

	genactivity "github.com/halvo/halvo/gen/activity"
	"github.com/halvo/halvo/gen/compat"
	"github.com/halvo/halvo/internal/panel/activity/activitytest"
	"github.com/halvo/halvo/internal/panel/compat/identity"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/servers"
)

// membership is the path of the membership of a user for the clients.
func (w *world) membership(server string, u paneltest.User) string {
	w.t.Helper()
	var id string
	w.must(w.Pool.QueryRow(w.t.Context(), `SELECT id FROM authz.subusers WHERE server_id = $1 AND user_id = $2`, w.servers[server], u.ID).Scan(&id))
	uuid, err := identity.UUID(id)
	w.must(err)
	return w.path(server) + "/users/" + uuid
}

// alsoOwn adds pairs to the recorded values that every panel has its own of.
func (w *world) alsoOwn(pairs ...string) {
	w.t.Helper()
	w.own = nil // the replacements read the recordings as they are
	w.own = strings.NewReplacer(append(w.replacements(), pairs...)...)
}

// granted are the native permissions of a subuser.
func (w *world) granted(server string, u paneltest.User) []string {
	w.t.Helper()
	var list []string
	w.must(w.Pool.QueryRow(w.t.Context(), `SELECT permissions FROM authz.subusers WHERE server_id = $1 AND user_id = $2`, w.servers[server], u.ID).Scan(&list))
	slices.Sort(list)
	return list
}

func (w *world) revocations(server string) int {
	w.t.Helper()
	return w.count(`SELECT count(*) FROM authz.revocation_log WHERE server_id = $1`, w.servers[server])
}

// The subusers of a server answer as recorded, with the names of the dialect
// for the native permissions.
//
// Task: TASK-0531 AC-01
// Task: TASK-0531 AC-03
func TestSubusersAsRecorded(t *testing.T) {
	both(t, func(t *testing.T, d compat.Dialect) {
		w := newWorld(t, d, paneltest.Options{})
		w.exec(`DELETE FROM authz.subusers WHERE server_id = $1`, w.servers["Alpha"])
		by := []activitytest.Want{activitytest.Server(w.servers["Alpha"]), activitytest.Actor(genactivity.APIKeyActor, w.keyIDs["owner"])}
		// Halvo names the membership instead of the account, which it does not
		// tell the users of a server about.
		adapt := func(want object) {
			list := []any{map[string]any(want)}
			if data, ok := want["data"].([]any); ok {
				list = data
			}
			for _, item := range list {
				a := object(item.(map[string]any)).attributes()
				a["uuid"], a["username"] = uuidForm, a["email"]
				if d == compat.Pterodactyl {
					a["identifier"] = regexpOf(`^user_[a-z2-7]{26}$`)
				}
			}
		}
		w.replay(t, "C55/empty", w.owner, nil)
		w.Waits.Take()
		w.replay(t, "C56/create", w.owner, adapt)
		if waits := w.Waits.Take(); len(waits) != 1 || waits[0] != servers.SubuserFloor {
			t.Errorf("the answer to a creation waits %v", waits)
		}
		activitytest.AssertOne(t, w.Pool, genactivity.ServerSubuserCreate, by...)
		if got := w.granted("Alpha", w.member); !slices.Equal(got, []string{"server.console.command", "server.console.read", "server.databases.read", "server.files.read", "server.files.read_content", "server.power.start"}) {
			t.Errorf("grants: %v", got)
		}
		w.replay(t, "C56/exists", w.owner, nil)
		w.replay(t, "C56/is-owner", w.owner, nil)
		if waits := w.Waits.Take(); len(waits) != 2 {
			t.Errorf("a refusal waits as well: %v", waits)
		}
		w.replay(t, "C55/list", w.owner, adapt)

		// The path has the recorded UUID of the account.
		recorded, member := w.recorded("C57/one").attributes().text("uuid"), w.membership("Alpha", w.member)
		w.alsoOwn(recorded, member[strings.LastIndex(member, "/")+1:])
		w.replay(t, "C57/one", w.owner, adapt)
		before := w.revocations("Alpha")
		w.replay(t, "C58/update", w.owner, adapt)
		activitytest.AssertOne(t, w.Pool, genactivity.ServerSubuserUpdate, by...)
		if w.revocations("Alpha") != before+1 {
			t.Error("a smaller set ends no session (S-03)")
		}
		w.replay(t, "C59/delete", w.owner, nil)
		activitytest.AssertOne(t, w.Pool, genactivity.ServerSubuserDelete, by...)
		if w.revocations("Alpha") != before+2 {
			t.Error("a removal ends no session (S-03)")
		}
		if res := w.send(t, w.member, http.MethodGet, w.path("Alpha"), nil); res.Status != http.StatusNotFound {
			t.Errorf("after the removal: %d %s", res.Status, res.Body)
		}
	})
}

// An update replaces the grants that have a name in the dialect of the client.
// The ones without a name survive, because the client cannot see them, and a
// name that the dialect does not have is refused with its place.
//
// Task: TASK-0531 AC-03
func TestSubuserGrantsSurvive(t *testing.T) {
	both(t, func(t *testing.T, d compat.Dialect) {
		w := newWorld(t, d, paneltest.Options{})
		w.grant("Alpha", w.member, "server.files.read", "server.webhooks.read", "server.settings.description", "server.mounts.update")
		path := w.membership("Alpha", w.member)
		update := func(names ...string) paneltest.Response {
			return w.send(t, w.owner, http.MethodPost, path, map[string]any{"permissions": append([]string{}, names...)})
		}
		var answer object
		res := update("control.stop", "control.stop")
		res.JSON(t, &answer)
		want := []string{"server.power.stop", "server.webhooks.read"}
		if d == compat.Pterodactyl { // it has no name for these two
			want = []string{"server.mounts.update", "server.power.stop", "server.settings.description", "server.webhooks.read"}
		}
		if got := w.granted("Alpha", w.member); res.Status != http.StatusOK || !slices.Equal(got, want) {
			t.Errorf("%d %s: %v, want %v", res.Status, res.Body, got, want)
		}
		if names := answer.attributes()["permissions"].([]any); !slices.Contains(names, any("control.stop")) || strings.Contains(string(res.Body), "webhook") {
			t.Errorf("names: %v", names)
		}
		if res := update("websocket.connect"); res.Status != http.StatusOK || !slices.Contains(w.granted("Alpha", w.member), "server.webhooks.read") || slices.Contains(w.granted("Alpha", w.member), "server.power.stop") {
			t.Errorf("nothing that has a name: %d %s, %v", res.Status, res.Body, w.granted("Alpha", w.member))
		}
		if res := update(); res.Status != http.StatusUnprocessableEntity { // as for a list that is not there
			t.Errorf("an empty list: %d %s", res.Status, res.Body)
		}

		foreign := "settings.description" // of Pelican
		if d == compat.Pelican {
			foreign = "database.view_password" // of Pterodactyl
		}
		before := w.granted("Alpha", w.member)
		for _, name := range []string{foreign, "server.webhooks.read", "server.files.read", "admin.users.read", "*", "", "file.*", "control"} {
			for route, res := range map[string]paneltest.Response{
				"update": update("file.read", name),
				"create": w.send(t, w.owner, http.MethodPost, w.path("Beta")+"/users", map[string]any{"email": "new@example.com", "permissions": []string{"file.read", name}}),
			} {
				if res.Status != http.StatusUnprocessableEntity || !strings.Contains(string(res.Body), `"source_field":"permissions.1"`) {
					t.Errorf("%s with %q: %d %s", route, name, res.Status, res.Body)
				}
			}
			w.exec(`DELETE FROM platform.rate_buckets`)
		}
		if got := w.granted("Alpha", w.member); !slices.Equal(got, before) || w.count(`SELECT count(*) FROM authz.subusers`) != 1 {
			t.Errorf("a refusal changed the grants: %v", got)
		}
	})
}

// Nobody gives or takes a permission that they do not have themselves, and a
// membership is one of the server in the path.
//
// Task: TASK-0531 AC-03 (S-01, T-A07)
func TestAttackSubuserEscalation(t *testing.T) {
	both(t, func(t *testing.T, d compat.Dialect) {
		w := newWorld(t, d, paneltest.Options{})
		w.grant("Alpha", w.member, "server.subusers.read", "server.subusers.create", "server.subusers.update", "server.subusers.delete", "server.files.read")
		w.subuser("Alpha", w.stranger, "server.files.read", "server.power.stop", "server.webhooks.manage")
		before := w.granted("Alpha", w.stranger)
		path := w.membership("Alpha", w.stranger)
		for name, c := range map[string]struct {
			path string
			body map[string]any
		}{
			"give more to another": {path, map[string]any{"permissions": []string{"file.read", "control.stop", "file.delete"}}},
			"take what is not had": {path, map[string]any{"permissions": []string{"file.read"}}},
			"give more to oneself": {w.membership("Alpha", w.member), map[string]any{"permissions": []string{"file.read", "file.delete"}}},
			"invite with more":     {w.path("Alpha") + "/users", map[string]any{"email": "accomplice@example.com", "permissions": []string{"file.delete"}}},
		} {
			refused(t, name, w.send(t, w.member, http.MethodPost, c.path, c.body), http.StatusForbidden, "AccessDeniedHttpException", forbidden)
		}
		if got := w.granted("Alpha", w.stranger); !slices.Equal(got, before) || w.count(`SELECT count(*) FROM authz.subusers`) != 2 || w.count(`SELECT count(*) FROM auth.users WHERE email LIKE 'accomplice%'`) != 0 {
			t.Errorf("changed: %v", got)
		}
		// What they do have they may give, and the grant without a name stays.
		if res := w.send(t, w.member, http.MethodPost, path, map[string]any{"permissions": []string{"control.stop"}}); res.Status != http.StatusOK || !slices.Equal(w.granted("Alpha", w.stranger), []string{"server.power.stop", "server.webhooks.manage"}) {
			t.Errorf("within the own permissions: %d %s, %v", res.Status, res.Body, w.granted("Alpha", w.stranger))
		}

		// The owner of Beta names a membership of Alpha, their other server.
		beta := w.path("Beta") + strings.TrimPrefix(path, w.path("Alpha"))
		uuid, err := identity.UUID(w.stranger.ID)
		w.must(err)
		for name, path := range map[string]string{"of another server": beta, "an account": w.path("Alpha") + "/users/" + uuid, "no UUID": w.path("Alpha") + "/users/member"} {
			for method, body := range map[string]any{http.MethodGet: nil, http.MethodPost: map[string]any{"permissions": []string{"file.read"}}, http.MethodDelete: nil} {
				if res := w.send(t, w.owner, method, path, body); res.Status != http.StatusNotFound {
					t.Errorf("%s of a membership %s: %d %s", method, name, res.Status, res.Body)
				}
			}
		}
		if n := w.count(`SELECT count(*) FROM authz.subusers`); n != 2 {
			t.Errorf("%d memberships", n)
		}
	})
}
