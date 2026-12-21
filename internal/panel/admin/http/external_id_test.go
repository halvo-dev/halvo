package http_test

import (
	"bytes"
	"net/http"
	"strings"
	"testing"

	genactivity "github.com/halvo/halvo/gen/activity"
	openapi "github.com/halvo/halvo/gen/openapi"
	"github.com/halvo/halvo/internal/panel/activity/activitytest"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/paneltest"
)

// Task: TASK-0544 AC-01 AC-02 AC-03
func TestAdminUserIdentity(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	root := p.CreateUser("identity-root", true)
	rootCookie := p.SudoLogin(root)
	const users = "/api/application/users"
	const external = users + "/by-external-id/"
	do := func(cookie, method, path string, body any, status int) paneltest.Response {
		t.Helper()
		res := p.Do(paneltest.Request{Method: method, Path: path, Cookie: cookie, Body: body})
		if res.Status != status {
			t.Fatalf("%s %s: %d %s, want %d", method, path, res.Status, res.Body, status)
		}
		return res
	}
	password := "test account password for identity"
	created := do(rootCookie, http.MethodPost, users, map[string]any{
		"username": "billing-user", "email": "billing-user@example.test", "password": password,
		"external_id": ".Bill:42", "is_managed_externally": true, "first_name": strings.Repeat("綾", 64), "last_name": "Dvořák",
	}, http.StatusCreated)
	var user openapi.AdminUser
	created.JSON(t, &user)
	path := users + "/" + user.Id
	byID := do(rootCookie, http.MethodGet, path, nil, http.StatusOK)
	byExternal := do(rootCookie, http.MethodGet, external+".Bill:42/lookup", nil, http.StatusOK)
	if !bytes.Equal(byID.Body, byExternal.Body) || user.ExternalId == nil || *user.ExternalId != ".Bill:42" ||
		user.IsManagedExternally == nil || !*user.IsManagedExternally || user.FirstName == nil ||
		*user.FirstName != strings.Repeat("綾", 64) || user.LastName == nil || *user.LastName != "Dvořák" {
		t.Fatalf("admin identity differs across projections: %s / %s / %s", created.Body, byID.Body, byExternal.Body)
	}
	do(rootCookie, http.MethodGet, external+".bill:42/lookup", nil, http.StatusNotFound)
	do(rootCookie, http.MethodGet, external+"unknown/lookup", nil, http.StatusNotFound)

	reader := p.CreateUser("identity-reader", false)
	rootSubj := authz.Subject{UserID: root.ID, RootAdmin: true}
	name, permissions := "User lookup", []string{"admin.users.read"}
	role, err := p.App.Roles.Create(t.Context(), rootSubj, authz.RoleInput{Name: &name, Permissions: &permissions})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.App.Roles.AssignRoles(t.Context(), rootSubj, reader.ID, []string{role.ID}); err != nil {
		t.Fatal(err)
	}
	ordinary := p.CreateUser("identity-ordinary", false)
	for _, row := range []struct {
		name, cookie string
		read, write  int
	}{
		{"anonymous", "", http.StatusUnauthorized, http.StatusUnauthorized},
		{"user", p.Login(ordinary), http.StatusForbidden, http.StatusForbidden},
		{"read grant", p.Login(reader), http.StatusOK, http.StatusForbidden},
	} {
		t.Run(row.name, func(t *testing.T) {
			lookup := p.Do(paneltest.Request{Method: http.MethodGet, Path: external + ".Bill:42/lookup", Cookie: row.cookie})
			if lookup.Status != row.read {
				t.Fatalf("lookup: %d %s, want %d", lookup.Status, lookup.Body, row.read)
			}
			update := p.Do(paneltest.Request{Method: http.MethodPatch, Path: path, Cookie: row.cookie,
				Body: map[string]string{"external_id": "replacement"}})
			if update.Status != row.write {
				t.Fatalf("update: %d %s, want %d", update.Status, update.Body, row.write)
			}
		})
	}
	do(rootCookie, http.MethodGet, external+"replacement/lookup", nil, http.StatusNotFound)

	for _, invalid := range []map[string]any{
		{"first_name": strings.Repeat("綾", 65)}, {"last_name": "line\nbreak"}, {"last_name": "control\u0085"},
		{"last_name": nil}, {"is_managed_externally": nil}, {"external_id": "..."}, {"external_id": "spaces here"},
	} {
		do(rootCookie, http.MethodPatch, path, invalid, http.StatusUnprocessableEntity)
	}
	if got := do(rootCookie, http.MethodPatch, path, `{"first_name":"\ud800"}`, http.StatusBadRequest); got.Code() != "bad_request" {
		t.Fatalf("invalid Unicode: %s", got.Body)
	}

	other := p.CreateUser("other-user", false)
	for _, res := range []paneltest.Response{
		do(rootCookie, http.MethodPost, users, map[string]any{
			"username": "duplicate-user", "email": "duplicate@example.test", "password": password, "external_id": ".Bill:42",
		}, http.StatusConflict),
		do(rootCookie, http.MethodPatch, users+"/"+other.ID, map[string]any{"external_id": ".Bill:42"}, http.StatusConflict),
	} {
		if res.Code() != "conflict" || !bytes.Contains(res.Body, []byte(`"/external_id"`)) {
			t.Fatalf("external ID conflict: %s", res.Body)
		}
	}
	before := activitytest.LastID(t, p.Pool)
	do(rootCookie, http.MethodPatch, path, map[string]any{"external_id": nil, "first_name": "Ayşe", "last_name": ""}, http.StatusOK)
	activitytest.AssertOne(t, p.Pool, genactivity.AdminUserUpdate, activitytest.After(before),
		activitytest.HasSubject("user", user.Id), activitytest.Props(map[string]any{"changed": []string{"external_id", "first_name", "last_name"}}))
	do(rootCookie, http.MethodGet, external+".Bill:42/lookup", nil, http.StatusNotFound)
	do(rootCookie, http.MethodPatch, users+"/"+other.ID, map[string]any{"external_id": ".Bill:42"}, http.StatusOK)
	userCookie := p.SudoLogin(paneltest.User{ID: user.Id, Username: user.Username, Password: password})
	do(userCookie, http.MethodPatch, "/api/client/account", map[string]any{"username": "renamed-billing-user"}, http.StatusConflict)
	do(userCookie, http.MethodPost, "/api/client/account/email", map[string]any{"email": "new@example.test"}, http.StatusConflict)
	do(userCookie, http.MethodPatch, "/api/client/account", map[string]any{"timezone": "Europe/Berlin"}, http.StatusOK)
	exported := do(userCookie, http.MethodGet, "/api/client/account/export", nil, http.StatusOK)
	var export openapi.AccountExport
	exported.JSON(t, &export)
	if export.Account.FirstName == nil || *export.Account.FirstName != "Ayşe" ||
		export.Account.LastName == nil || *export.Account.LastName != "" ||
		export.Account.IsManagedExternally == nil || !*export.Account.IsManagedExternally {
		t.Fatalf("export account omitted identity: %+v", export.Account)
	}
}
