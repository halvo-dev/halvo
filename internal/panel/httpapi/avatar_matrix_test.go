package httpapi_test

import (
	"context"
	"net/http"
	"testing"

	"github.com/halvo/halvo/gen/activity"
	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/platform/icon/icontest"
	"github.com/halvo/halvo/internal/panel/settings"
)

// avatarRequests are the avatar operations (TASK-0548). Each row starts with an
// uploaded picture of the caller and of a target user, so that the read finds
// one and every delete removes one.
func (w *world) avatarRequests() map[string]func(string, paneltest.User) paneltest.Request {
	target := w.p.CreateUser("avatartarget", false)
	if _, err := w.p.App.Settings.Update(context.Background(), activity.Event{Actor: activity.Actor{Kind: activity.SystemActor}},
		map[string]settings.Change{"app.avatars.upload": {Value: true}}); err != nil {
		w.p.T.Fatal(err)
	}
	requests := map[string]func(string, paneltest.User) paneltest.Request{}
	add := func(id, method string, path func(u paneltest.User) string, body any) {
		requests[id] = func(cookie string, u paneltest.User) paneltest.Request {
			w.resetRates()
			w.exec(`INSERT INTO profile.avatars (user_id, png, sha256, width, height, version, updated_at)
				SELECT id, '\x0102030405060708', decode(repeat('00', 32), 'hex'), 1, 1, '00000000', now()
				FROM auth.users WHERE id = ANY($1) ON CONFLICT DO NOTHING`, []string{u.ID, target.ID})
			return paneltest.Request{Method: method, Path: path(u), Cookie: cookie, Body: body}
		}
	}
	own := func(paneltest.User) string { return "/api/client/account/avatar" }
	add("uploadAccountAvatar", http.MethodPut, own, icontest.WebP(32, 32))
	add("deleteAccountAvatar", http.MethodDelete, own, nil)
	add("deleteAdminUserAvatar", http.MethodDelete, func(paneltest.User) string { return "/api/application/users/" + target.ID + "/avatar" }, nil)
	add("getAvatar", http.MethodGet, func(u paneltest.User) string {
		var id string
		if err := w.p.Pool.QueryRow(context.Background(), "SELECT avatar_id FROM auth.users WHERE id = $1", u.ID).Scan(&id); err != nil {
			w.p.T.Fatal(err)
		}
		return "/api/client/avatars/" + id + "?v=00000000"
	}, nil)
	return requests
}

// The own picture and the pictures of others need a session, and no sudo; an
// admin removes one like the other actions on a user.
//
// Task: TASK-0514 AC-02
func TestAvatarRouteClasses(t *testing.T) {
	for id, want := range map[string]permissions.RouteClass{
		"getAvatar": permissions.ClassAvatar, "uploadAccountAvatar": permissions.ClassAvatar, "deleteAccountAvatar": permissions.ClassAvatar,
		"deleteAdminUserAvatar": permissions.ClassApplication,
	} {
		if class, _ := permissions.OperationClass(id); class != want {
			t.Errorf("%s: access class %s, want %s", id, class, want)
		}
	}
}
