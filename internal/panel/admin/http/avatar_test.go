package http_test

import (
	"context"
	"net/http"
	"strings"
	"testing"

	genactivity "github.com/halvo/halvo/gen/activity"
	"github.com/halvo/halvo/internal/panel/activity/activitytest"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/settings"
	"github.com/halvo/halvo/internal/shared/ids"
)

// An admin takes a user's uploaded picture away, also while uploads are off,
// under the rules of the other changes of a user: the permission, a target the
// admin dominates, never the own account. The picture of nobody else goes, and
// a second removal is no error and records nothing.
//
// Task: TASK-0548 AC-02
func TestAttackAdminRemovesAvatar(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	ctx := context.Background()
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := p.Pool.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	root := p.CreateUser("root", true)
	rootCookie, rootSudo := p.Login(root), p.SudoLogin(root)
	users := map[string]paneltest.User{"root": root, "chief": p.CreateUser("chief", true)}
	for name, perms := range map[string][]string{"admin": {"admin.users.manage", "admin.users.read"}, "reader": {"admin.users.read"}, "stronger": {"admin.nodes.manage"}, "alice": nil, "bob": nil} {
		users[name] = p.CreateUser(name, false)
		if perms != nil {
			if _, err := p.App.Roles.AssignRoles(ctx, paneltest.Subject(root), users[name].ID, []string{createRole(t, p, rootCookie, name, perms, nil)}); err != nil {
				t.Fatal(err)
			}
		}
	}
	res := p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/application/api-keys", Cookie: rootSudo,
		Body: map[string]any{"description": "billing", "scopes": []string{"admin.users.manage"}}})
	var key struct {
		Key string `json:"key"`
	}
	if res.JSON(t, &key); res.Status != http.StatusCreated {
		t.Fatalf("create key: %d %s", res.Status, res.Body)
	}
	give := func() {
		exec(`INSERT INTO profile.avatars (user_id, png, sha256, width, height, version, updated_at)
			SELECT id, '\x0102030405060708', decode(repeat('00', 32), 'hex'), 1, 1, 'abcdef01', now() FROM auth.users ON CONFLICT DO NOTHING`)
	}
	holders := func() (names string) {
		t.Helper()
		if err := p.Pool.QueryRow(ctx, `SELECT coalesce(string_agg(u.username, ' ' ORDER BY u.username), '')
			FROM profile.avatars a JOIN auth.users u ON u.id = a.user_id`).Scan(&names); err != nil {
			t.Fatal(err)
		}
		return names
	}
	cookies := map[string]string{"": "", "root": rootCookie, "admin": p.Login(users["admin"]), "reader": p.Login(users["reader"]), "alice": p.Login(users["alice"])}
	remove := func(as, userID string) paneltest.Response {
		req := paneltest.Request{Method: http.MethodDelete, Path: "/api/application/users/" + userID + "/avatar", Cookie: cookies[as]}
		if as == "key" {
			req.Headers = map[string]string{"Authorization": "Bearer " + key.Key}
		}
		return p.Do(req)
	}

	give()
	const everybody = "admin alice bob chief reader root stronger"
	for _, c := range []struct {
		what, as, userID string
		status           int
		code             string
	}{
		{"without a session", "", users["alice"].ID, http.StatusUnauthorized, "unauthorized"},
		{"without an admin permission", "alice", users["bob"].ID, http.StatusForbidden, "forbidden"},
		{"with the read permission", "reader", users["alice"].ID, http.StatusForbidden, "forbidden"},
		{"of a root admin", "admin", root.ID, http.StatusForbidden, "target_not_dominated"},
		{"of an admin with more permissions", "admin", users["stronger"].ID, http.StatusForbidden, "target_not_dominated"},
		{"of another root admin by a key", "key", users["chief"].ID, http.StatusForbidden, "target_not_dominated"},
		{"of the account of the key", "key", root.ID, http.StatusForbidden, "forbidden"},
		{"of the own account", "admin", users["admin"].ID, http.StatusForbidden, "forbidden"},
		{"of an unknown user", "admin", ids.New(ids.User), http.StatusNotFound, "not_found"},
	} {
		if res := remove(c.as, c.userID); res.Status != c.status || res.Code() != c.code {
			t.Errorf("%s: %d %s, want %d %s", c.what, res.Status, res.Body, c.status, c.code)
		}
	}
	if got := holders(); got != everybody {
		t.Fatalf("after the refusals the pictures of %s are left, want %s", got, everybody)
	}
	activitytest.AssertNotRecorded(t, p.Pool, genactivity.AdminUserAvatarDelete)

	view := func() string {
		t.Helper()
		res := p.Do(paneltest.Request{Method: http.MethodGet, Path: "/api/application/users/" + users["alice"].ID, Cookie: cookies["reader"]})
		if res.Status != http.StatusOK {
			t.Fatalf("read: %d %s", res.Status, res.Body)
		}
		return string(res.Body)
	}
	for _, by := range []string{"admin", "key"} {
		give()
		if got := view(); !strings.Contains(got, `"has_uploaded_avatar":true`) || strings.Contains(got, "avatar_url") {
			t.Errorf("while uploads are off the user reads %s", got)
		}
		before := activitytest.LastID(t, p.Pool)
		for range 2 {
			if res := remove(by, users["alice"].ID); res.Status != http.StatusNoContent || len(res.Body) != 0 {
				t.Fatalf("by %s: %d %s", by, res.Status, res.Body)
			}
		}
		if got := holders(); got != "admin bob chief reader root stronger" {
			t.Errorf("by %s: the pictures of %s are left", by, got)
		}
		want := []activitytest.Want{activitytest.After(before), activitytest.HasSubject("user", users["alice"].ID), activitytest.Props(map[string]any{})}
		if by == "admin" {
			want = append(want, activitytest.Actor(genactivity.UserActor, users["admin"].ID))
		}
		activitytest.AssertOne(t, p.Pool, genactivity.AdminUserAvatarDelete, want...)
		activitytest.AssertNotRecorded(t, p.Pool, genactivity.AccountAvatarDelete)
		if got := view(); !strings.Contains(got, `"has_uploaded_avatar":false`) {
			t.Errorf("after the removal the user reads %s", got)
		}
	}
	if got := p.Do(paneltest.Request{Method: http.MethodGet, Path: "/api/client/account", Cookie: cookies["alice"]}); got.Status != http.StatusOK {
		t.Errorf("the removal ended the session: %d", got.Status)
	}
}

// Every answer that shows a user as an admin sees them has the picture: the
// list, the user by ID and by external ID, and the answers of the changes. The
// answer to a new user has none yet but says so.
//
// Task: TASK-0548 AC-02
func TestAdminUserAnswersHaveTheAvatar(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	ctx := context.Background()
	root, alice := p.CreateUser("root", true), p.CreateUser("alice", false)
	cookie, sudo := p.Login(root), p.SudoLogin(root)
	if _, err := p.App.Settings.Update(ctx, genactivity.Event{Actor: genactivity.Actor{Kind: genactivity.SystemActor}},
		map[string]settings.Change{"app.avatars.upload": {Value: true}}); err != nil {
		t.Fatal(err)
	}
	var address string
	if err := p.Pool.QueryRow(ctx, `WITH u AS (UPDATE auth.users SET external_id = 'billing-1' WHERE id = $1 RETURNING id, avatar_id),
		a AS (INSERT INTO profile.avatars (user_id, png, sha256, width, height, version, updated_at)
			SELECT id, '\x0102030405060708', decode(repeat('00', 32), 'hex'), 1, 1, 'abcdef01', now() FROM u)
		SELECT '/api/client/avatars/' || avatar_id || '?v=abcdef01' FROM u`, alice.ID).Scan(&address); err != nil {
		t.Fatal(err)
	}
	base := "/api/application/users/" + alice.ID
	for name, r := range map[string]paneltest.Request{
		"list":            {Method: http.MethodGet, Path: "/api/application/users"},
		"get":             {Method: http.MethodGet, Path: base},
		"get by external": {Method: http.MethodGet, Path: "/api/application/users/by-external-id/billing-1/lookup"},
		"update":          {Method: http.MethodPatch, Path: base, Body: map[string]any{"first_name": "Alice"}},
		"preferences":     {Method: http.MethodPatch, Path: base + "/preferences", Body: map[string]any{"language": "de"}},
		"root":            {Method: http.MethodPut, Path: base + "/root", Body: map[string]any{"root_admin": false}, Cookie: sudo},
	} {
		if r.Cookie == "" {
			r.Cookie = cookie
		}
		res := p.Do(r)
		if res.Status != http.StatusOK || strings.Count(string(res.Body), `"avatar_url":"`+address+`"`) != 1 {
			t.Errorf("%s: %d %s, want %s once", name, res.Status, res.Body, address)
		}
		if name != "list" && !strings.Contains(string(res.Body), `"has_uploaded_avatar":true`) {
			t.Errorf("%s: %s", name, res.Body)
		}
	}
	res := p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/application/users", Cookie: cookie, Body: map[string]any{ //nolint:gosec // a test password
		"username": "carol", "email": "carol@example.test", "password": "a created account password"}})
	if res.Status != http.StatusCreated || !strings.Contains(string(res.Body), `"has_uploaded_avatar":false`) || strings.Contains(string(res.Body), "avatar_url") {
		t.Errorf("create: %d %s", res.Status, res.Body)
	}
}
