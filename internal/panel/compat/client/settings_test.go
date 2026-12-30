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

// The name, the description and the reinstallation answer as recorded.
//
// Task: TASK-0531 AC-01
func TestSettingsAsRecorded(t *testing.T) {
	both(t, func(t *testing.T, d compat.Dialect) {
		w := newWorld(t, d, paneltest.Options{})
		shown := func(name, description string) {
			t.Helper()
			if s := w.get(t, w.owner, w.path("Alpha")).attributes(); s["name"] != name || s["description"] != description {
				t.Errorf("%v, %v", s["name"], s["description"])
			}
		}
		w.replay(t, "C70/rename", w.owner, nil)
		shown("Alpha renamed", "A new description")
		if d == compat.Pelican {
			w.replay(t, "C71/description", w.owner, nil)
			shown("Alpha renamed", "Another description")
			if res := w.send(t, w.owner, http.MethodPost, w.path("Alpha")+"/settings/description", map[string]any{}); res.Status != http.StatusNoContent {
				t.Errorf("no description: %d %s", res.Status, res.Body)
			}
			shown("Alpha renamed", "Another description")
		}
		rename := func(body map[string]any) paneltest.Response {
			return w.send(t, w.owner, http.MethodPost, w.path("Alpha")+"/settings/rename", body)
		}
		if res := rename(map[string]any{"name": "Alpha", "description": nil}); res.Status != http.StatusNoContent {
			t.Errorf("no text: %d %s", res.Status, res.Body)
		}
		shown("Alpha", "")
		for field, value := range map[string]any{"name": "a\x01b", "description": "a\x01b"} {
			body := map[string]any{"name": "Alpha", field: value}
			if res := rename(body); res.Status != http.StatusUnprocessableEntity || !strings.Contains(string(res.Body), `"source_field":"`+field+`"`) {
				t.Errorf("%s: %d %s", field, res.Status, res.Body)
			}
		}

		w.replayEmpty(t, "C72/reinstall", w.owner)
		activitytest.AssertOne(t, w.Pool, genactivity.ServerReinstall, activitytest.Server(w.servers["Alpha"]), activitytest.Actor(genactivity.APIKeyActor, w.keyIDs["owner"]))
	})
}

// The description of a server is a route of Pelican only (C71).
//
// Task: TASK-0531 AC-04
func TestDescriptionRouteIsPelicanOnly(t *testing.T) {
	t.Parallel()
	w := newWorld(t, compat.Pterodactyl, paneltest.Options{})
	res := w.send(t, w.owner, http.MethodPost, w.path("Alpha")+"/settings/description", map[string]string{"description": "changed"})
	if res.Status != http.StatusNotFound || w.count(`SELECT count(*) FROM servers.servers WHERE description = 'changed'`) != 0 {
		t.Errorf("%d %s", res.Status, res.Body)
	}
}

// A subuser who may rename a server does not change its description along the
// way: that needs a permission of its own, and then nothing changes.
//
// Task: TASK-0531 AC-03 (S-01)
func TestAttackDescriptionWithTheName(t *testing.T) {
	both(t, func(t *testing.T, d compat.Dialect) {
		w := newWorld(t, d, paneltest.Options{})
		path := w.path("Alpha") + "/settings/rename"
		w.grant("Alpha", w.member, "server.settings.rename")
		for _, description := range []any{"taken over", "", nil} {
			res := w.send(t, w.member, http.MethodPost, path, map[string]any{"name": "Taken", "description": description})
			refused(t, "a description", res, http.StatusForbidden, "AccessDeniedHttpException", forbidden)
		}
		if w.count(`SELECT count(*) FROM servers.servers WHERE name = 'Taken'`) != 0 {
			t.Error("a refused request changed the name")
		}
		if res := w.send(t, w.member, http.MethodPost, path, map[string]any{"name": "Renamed"}); res.Status != http.StatusNoContent {
			t.Errorf("the name alone: %d %s", res.Status, res.Body)
		}
		w.grant("Alpha", w.member, "server.settings.rename", "server.settings.description")
		if res := w.send(t, w.member, http.MethodPost, path, map[string]any{"name": "Renamed", "description": "both"}); res.Status != http.StatusNoContent {
			t.Errorf("both: %d %s", res.Status, res.Body)
		}
	})
}
