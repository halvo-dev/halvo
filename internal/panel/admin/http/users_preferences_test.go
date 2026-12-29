package http_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"testing"

	"github.com/halvo/halvo/internal/panel/admin"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/paneltest"
)

// Every operation that answers with an AdminUser has the language and the time
// zone the user stored. What was never chosen is absent, not the default.
//
// Task: TASK-0693 AC-01
func TestAdminUserAnswersHaveTheStoredPreferences(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	root := p.SudoLogin(p.CreateUser("prefs-root", true))
	do := func(cookie, method, path string, body any, status int) map[string]json.RawMessage {
		t.Helper()
		res := p.Do(paneltest.Request{Method: method, Path: path, Cookie: cookie, Body: body})
		if res.Status != status {
			t.Fatalf("%s %s: %d %s, want %d", method, path, res.Status, res.Body, status)
		}
		var out map[string]json.RawMessage
		res.JSON(t, &out)
		return out
	}
	const users = "/api/application/users"
	want := func(name string, answer map[string]json.RawMessage, language, timezone string) {
		t.Helper()
		if l, z := string(answer["language"]), string(answer["timezone"]); l != language || z != timezone {
			t.Errorf("%s: language %q, time zone %q, want %q, %q", name, l, z, language, timezone)
		}
	}

	password := "test account password for preferences"
	created := do(root, http.MethodPost, users, map[string]any{
		"username": "prefs-user", "email": "prefs-user@example.test", "password": password, "external_id": "prefs-1",
	}, http.StatusCreated)
	want("createAdminUser", created, "", "")
	var id string
	if err := json.Unmarshal(created["id"], &id); err != nil {
		t.Fatal(err)
	}
	path := users + "/" + id
	want("getAdminUser without a choice", do(root, http.MethodGet, path, nil, http.StatusOK), "", "")

	// The user's own choice, one field after the other.
	own := p.Login(paneltest.User{ID: id, Username: "prefs-user", Password: password})
	do(own, http.MethodPatch, "/api/client/account", map[string]any{"language": "fr"}, http.StatusOK)
	want("getAdminUser with a language", do(root, http.MethodGet, path, nil, http.StatusOK), `"fr"`, "")
	do(own, http.MethodPatch, "/api/client/account", map[string]any{"timezone": "Europe/Paris"}, http.StatusOK)

	for _, op := range []struct {
		name, method, path string
		body               any
	}{
		{"getAdminUser", http.MethodGet, path, nil},
		{"getAdminUserByExternalID", http.MethodGet, users + "/by-external-id/prefs-1/lookup", nil},
		{"updateAdminUser", http.MethodPatch, path, map[string]any{"first_name": "Ada"}},
		{"setAdminUserRoot", http.MethodPut, path + "/root", map[string]any{"root_admin": false}},
	} {
		want(op.name, do(root, op.method, op.path, op.body, http.StatusOK), `"fr"`, `"Europe/Paris"`)
	}
	want("updateAdminUserPreferences", do(root, http.MethodPatch, path+"/preferences", map[string]any{"language": "pt-BR"}, http.StatusOK),
		`"pt-BR"`, `"Europe/Paris"`)
}

// A page of the directory costs the same number of queries for one user as for
// many.
//
// Task: TASK-0693 AC-02
func TestUserDirectoryQueriesDoNotGrowWithUsers(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	root := p.CreateUser("directory-root", true)
	queries := 0
	list := *p.App.AdminUsers
	list.Pool = p.TracedPool(func(string) { queries++ })
	count := func(users int) int {
		t.Helper()
		queries = 0
		page, _, err := list.List(context.Background(), authz.Subject{UserID: root.ID, RootAdmin: true}, admin.ListFilter{})
		if err != nil {
			t.Fatal(err)
		}
		if len(page) != users {
			t.Fatalf("%d users on the page, want %d", len(page), users)
		}
		return queries
	}
	one := count(1)
	for i := range 5 {
		p.CreateUser(fmt.Sprintf("directory-%d", i), false)
	}
	if many := count(6); one == 0 || many != one {
		t.Errorf("%d queries for 6 users, %d for one", many, one)
	}
}
