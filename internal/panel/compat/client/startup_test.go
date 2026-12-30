package client_test

import (
	"net/http"
	"strings"
	"testing"

	genactivity "github.com/halvo/halvo/gen/activity"
	"github.com/halvo/halvo/gen/compat"
	"github.com/halvo/halvo/internal/panel/activity/activitytest"
	"github.com/halvo/halvo/internal/panel/paneltest"
)

// The startup of a server, a change of one variable and of the image answer as
// recorded, and each is an event of the key.
//
// Task: TASK-0531 AC-01
func TestStartupAsRecorded(t *testing.T) {
	both(t, func(t *testing.T, d compat.Dialect) {
		w := newWorld(t, d, paneltest.Options{})
		by := []activitytest.Want{activitytest.Server(w.servers["Alpha"]), activitytest.Actor(genactivity.APIKeyActor, w.keyIDs["owner"])}
		w.replay(t, "C68/startup", w.owner, nil)
		w.replay(t, "C69/not-editable", w.owner, nil)
		w.replay(t, "C69/variable", w.owner, nil)
		activitytest.AssertOne(t, w.Pool, genactivity.ServerStartupEdit, by...)
		w.replay(t, "C73/image", w.owner, nil)
		activitytest.AssertOne(t, w.Pool, genactivity.ServerStartupImage, by...)
		if got := w.get(t, w.owner, w.path("Alpha")).attributes()["docker_image"]; got != "ghcr.io/pterodactyl/yolks:debian" {
			t.Errorf("image %v", got)
		}
		for name, image := range map[string]string{"of nobody": "ghcr.io/example/other:latest", "a label": "Debian", "with a shell": "a; b"} {
			if res := w.send(t, w.owner, http.MethodPut, w.path("Alpha")+"/settings/docker-image", map[string]string{"docker_image": image}); res.Status != http.StatusUnprocessableEntity ||
				!strings.Contains(string(res.Body), `"source_field":"docker_image"`) {
				t.Errorf("an image %s: %d %s", name, res.Status, res.Body)
			}
		}
		for name, value := range map[string]any{"too long for its rule": strings.Repeat("a", 21), "a control character": "a\nb", "empty, but required": nil} {
			if res := w.send(t, w.owner, http.MethodPut, w.path("Alpha")+"/startup/variable", map[string]any{"key": "GREETING", "value": value}); res.Status != http.StatusUnprocessableEntity ||
				!strings.Contains(string(res.Body), `"source_field":"value"`) {
				t.Errorf("a value that is %s: %d %s", name, res.Status, res.Body)
			}
		}
	})
}

// A variable that the users of a server do not see stays unknown: neither its
// name nor its value is in an answer, and a change says the same as for a
// variable that is not there. A subuser who may only change variables learns
// nothing else about the startup.
//
// Task: TASK-0531 AC-01 (S-01)
func TestAttackHiddenVariables(t *testing.T) {
	both(t, func(t *testing.T, d compat.Dialect) {
		w := newWorld(t, d, paneltest.Options{})
		w.exec(`UPDATE eggs.eggs SET definition = replace(definition::text, '"user_access": "read"', '"user_access": "hidden"')::jsonb`)
		w.exec(`INSERT INTO servers.server_variables (server_id, egg_id, env_name, value) SELECT id, egg_id, 'BUILD_NUMBER', '7391' FROM servers.servers WHERE id = $1
			ON CONFLICT (server_id, env_name) DO UPDATE SET value = excluded.value`, w.servers["Alpha"])
		path := w.path("Alpha") + "/startup"
		body := string(w.send(t, w.owner, http.MethodGet, path, nil).Body)
		if strings.Contains(body, "BUILD_NUMBER") || strings.Contains(body, "7391") || !strings.Contains(body, "GREETING") {
			t.Errorf("startup: %s", body)
		}
		set := func(u paneltest.User, key string) paneltest.Response {
			return w.send(t, u, http.MethodPut, path+"/variable", map[string]string{"key": key, "value": "8"})
		}
		hidden, absent := set(w.owner, "BUILD_NUMBER"), set(w.owner, "NOT_THERE")
		if hidden.Status != http.StatusBadRequest || string(hidden.Body) != string(absent.Body) {
			t.Errorf("hidden: %d %s\nabsent: %d %s", hidden.Status, hidden.Body, absent.Status, absent.Body)
		}

		w.grant("Alpha", w.member, "server.startup.update")
		var changed object
		res := set(w.member, "GREETING")
		res.JSON(t, &changed)
		if got := changed.attributes(); res.Status != http.StatusOK || got["server_value"] != "8" || got["default_value"] != "" || got["rules"] != "" ||
			changed["meta"].(map[string]any)["startup_command"] != "" || changed["meta"].(map[string]any)["raw_startup_command"] != "" {
			t.Errorf("without server.startup.read: %d %s", res.Status, res.Body)
		}
	})
}
