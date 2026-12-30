package application_test

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"testing"

	"github.com/halvo/halvo/gen/compat"
	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/compat/identity"
)

// seedRoles creates the two roles of the recordings. Halvo has no role that
// stands for the root admin; here it is one like any other.
func (w *world) seedRoles() []authz.Role {
	w.t.Helper()
	var out []authz.Role
	for _, r := range w.recorded("A72/list").list() {
		name := r.text("name")
		role, err := w.App.Roles.Create(w.t.Context(), w.admin, authz.RoleInput{Name: &name, Permissions: &[]string{string(permissions.AdminBackupsRead)}})
		w.must(err)
		if w.number(identity.Role, role.ID) != r.int("id") {
			w.t.Fatalf("number of %s", name)
		}
		out = append(out, role)
	}
	return out
}

func (w *world) permissionsOf(roleID string) []string {
	w.t.Helper()
	role, err := w.App.Roles.Get(w.t.Context(), w.admin, roleID)
	w.must(err)
	return role.Permissions
}

// The recorded panel drops the permissions of a request, and it needs a role
// for every permission; Halvo keeps them and names those that belong together.
//
// Task: TASK-0528 AC-01, AC-04 (A06, A07, A72 to A76)
func TestReplayRoles(t *testing.T) {
	w := newWorld(t, compat.Pelican)
	users := w.seedUsers()
	roles := w.seedRoles()
	for _, name := range []string{"A72/list", "A72/include", "A73/one", "A06/assign"} {
		w.replay(name)
	}
	if n := w.count(`SELECT count(*) FROM authz.user_roles WHERE user_id = $1 AND role_id = $2`, users[2].ID, roles[1].ID); n != 1 {
		t.Error("the role is not assigned")
	}
	w.replay("A02/with-role")
	refused(t, w.send("A76/delete-in-use", w.root, nil), http.StatusBadRequest, "DisplayException", "")
	w.replay("A07/remove")
	w.replay("A07/remove") // a role that the user does not have
	if n := w.count(`SELECT count(*) FROM authz.user_roles WHERE user_id = $1`, users[2].ID); n != 0 {
		t.Error("the role is still assigned")
	}

	whole := body(t, map[string]any{"permissions": []string{"viewList server", "view server", "viewList user", "view user"}})
	refused(t, w.send("A74/create", w.root, nil), http.StatusUnprocessableEntity, "ValidationException", "permissions.0")
	w.replayWith("A74/create", whole, nil)
	refused(t, w.send("A74/create", w.root, whole), http.StatusUnprocessableEntity, "ValidationException", "name")
	w.replay("A75/update")
	w.replayWith("A73/include", nil, func(want object) {
		names := []any{}
		for _, name := range []string{"viewList user", "view user", "viewList server", "view server", "viewList database", "view database"} {
			names = append(names, map[string]any{"object": "permissions", "attributes": map[string]any{"name": name, "created_at": recordedTime, "updated_at": recordedTime}})
		}
		want.attributes()["relationships"] = map[string]any{"permissions": map[string]any{"object": "list", "data": names}}
	})
	// The recorded panel cannot delete a role that its API made.
	answer(t, w.send("A76/api-created-role", w.root, nil), http.StatusNoContent)
	refused(t, w.call("A73", http.MethodGet, "/roles/3", nil), http.StatusNotFound, "NotFoundHttpException", "")
	answer(t, w.send("A76/delete-in-use", w.root, nil), http.StatusNoContent)
}

const recordedTime = "2026-12-27T17:35:28+00:00"

// A list of permissions replaces the names that an answer has; what the role
// holds besides stays, and a list of the same names is no change.
//
// Task: TASK-0528 AC-04
func TestUpdateRolePermissions(t *testing.T) {
	w := newWorld(t, compat.Pelican)
	name := "Mixed"
	role, err := w.App.Roles.Create(t.Context(), w.admin, authz.RoleInput{Name: &name, Permissions: &[]string{
		string(permissions.AdminBackupsRead), string(permissions.AdminUsersManage), string(permissions.AdminUsersPreferences), string(permissions.AdminServersDetails)}})
	w.must(err)
	w.number(identity.Role, role.ID)
	listed := func() (names []string) {
		t.Helper()
		for _, p := range answer(t, w.call("A73", http.MethodGet, "/roles/1?include=permissions", nil), http.StatusOK).attributes().list("relationships", "permissions") {
			names = append(names, p.text("name"))
		}
		return names
	}
	update := func(names []string, want ...permissions.Permission) {
		t.Helper()
		answer(t, w.call("A75", http.MethodPatch, "/roles/1", map[string]any{"name": name, "permissions": names}), http.StatusOK)
		got := w.permissionsOf(role.ID)
		slices.Sort(got)
		keys := make([]string, len(want))
		for i, p := range want {
			keys[i] = string(p)
		}
		if slices.Sort(keys); !slices.Equal(got, keys) {
			t.Errorf("%v: the role holds %v, want %v", names, got, keys)
		}
	}
	events := w.count(`SELECT count(*) FROM activity.events WHERE event = 'admin:role.update'`)
	update(listed(), permissions.AdminBackupsRead, permissions.AdminUsersManage, permissions.AdminUsersPreferences, permissions.AdminServersDetails)
	if n := w.count(`SELECT count(*) FROM activity.events WHERE event = 'admin:role.update'`); n != events {
		t.Error("an event for no change")
	}
	eggs := []string{"viewList egg", "view egg", "export egg"}
	update(eggs, permissions.AdminBackupsRead, permissions.AdminServersDetails, permissions.AdminEggsRead)
	update([]string{}, permissions.AdminBackupsRead, permissions.AdminServersDetails)
	update(append(eggs, "create egg", "update egg", "delete egg", "import egg"), permissions.AdminBackupsRead, permissions.AdminServersDetails, permissions.AdminEggsManage)
	for field, names := range map[string][]string{"permissions.0": {"nothing"}, "permissions.1": {"view health", "delete plugin"}, "permissions.2": {"viewList user", "view user", "create user"}} {
		refused(t, w.call("A75", http.MethodPatch, "/roles/1", map[string]any{"name": name, "permissions": names}), http.StatusUnprocessableEntity, "ValidationException", field)
	}
	refused(t, w.call("A74", http.MethodPost, "/roles", map[string]any{"name": "Empty"}), http.StatusUnprocessableEntity, "ValidationException", "permissions")
	refused(t, w.call("A74", http.MethodPost, "/roles", map[string]any{"name": "Empty", "permissions": []string{}}), http.StatusUnprocessableEntity, "ValidationException", "permissions")
}

// Another admin takes a permission from the role while a request replaces its
// names. The request does not give it back.
//
// Task: TASK-0528 AC-04 (S-01)
func TestAttackUpdateRoleGivesNothingBack(t *testing.T) {
	w := newWorld(t, compat.Pelican)
	name, less := "Support", []string{string(permissions.AdminUsersRead)}
	role, err := w.App.Roles.Create(t.Context(), w.admin, authz.RoleInput{Name: &name, Permissions: &[]string{string(permissions.AdminBackupsManage), less[0]}})
	w.must(err)
	w.number(identity.Role, role.ID)
	var others int
	w.App.Roles.Hooks.Set(func(ctx context.Context, point string) {
		if point != authz.HookRoleHolders || others > 0 { // the update of the other admin comes here as well
			return
		}
		others++
		_, err := w.App.Roles.Update(ctx, w.admin, role.ID, authz.RoleInput{Permissions: &less})
		w.must(err)
	})
	names := append(compat.RoleNames(permissions.AdminUsersRead), compat.RoleNames(permissions.AdminServersRead)...)
	answer(t, w.call("A75", http.MethodPatch, "/roles/1", map[string]any{"name": name, "permissions": names}), http.StatusOK)
	got := w.permissionsOf(role.ID)
	slices.Sort(got)
	if want := []string{string(permissions.AdminServersRead), less[0]}; others != 1 || !slices.Equal(got, want) {
		t.Errorf("the role holds %v after %d other updates, want %v", got, others, want)
	}
}

// Every name of the table can be given: a request with a name and what belongs
// to it makes a role whose answer has these names again.
//
// Task: TASK-0528 AC-04
func TestRolePermissionNames(t *testing.T) {
	w := newWorld(t, compat.Pelican)
	for i, p := range compat.RolePermissions() {
		request := map[string]any{"name": fmt.Sprintf("Role %d", i), "permissions": append([]string{p.Name}, p.With...)}
		if len(p.Native) == 0 {
			refused(t, w.call("A74", http.MethodPost, "/roles", request), http.StatusUnprocessableEntity, "ValidationException", "permissions.0")
			continue
		}
		var names []string
		created := answer(t, w.call("A74", http.MethodPost, "/roles?include=permissions", request), http.StatusCreated)
		for _, item := range created.attributes().list("relationships", "permissions") {
			names = append(names, item.text("name"))
		}
		for _, name := range append([]string{p.Name}, p.With...) {
			if !slices.Contains(names, name) {
				t.Errorf("%s: the answer has %v", name, names)
			}
		}
		answer(t, w.call("A76", http.MethodDelete, fmt.Sprintf("/roles/%d", created.attributes().int("id")), nil), http.StatusNoContent)
	}
}

// The write of users is two permissions, and only both have the names of a
// write. A role with admin.users.manage alone lists the two names of the read, so
// a request without the names of users does not take the permission away. A
// client that gives the write first can take it.
//
// Task: TASK-0528 AC-04 (S-01)
func TestUpdateRoleWithAPartOfTheUserWrite(t *testing.T) {
	w := newWorld(t, compat.Pelican)
	manage, read, preferences := permissions.AdminUsersManage, permissions.AdminUsersRead, permissions.AdminUsersPreferences
	view, eggs := []string{"viewList user", "view user"}, []string{"viewList egg", "view egg", "export egg"}
	name := "User managers"
	role, err := w.App.Roles.Create(t.Context(), w.admin, authz.RoleInput{Name: &name, Permissions: &[]string{string(manage)}})
	w.must(err)
	w.number(identity.Role, role.ID)
	check := func(what string, res object, names []string, want ...permissions.Permission) {
		t.Helper()
		var listed []string
		for _, p := range res.attributes().list("relationships", "permissions") {
			listed = append(listed, p.text("name"))
		}
		if !slices.Equal(listed, names) {
			t.Errorf("%s: the answer lists %q, want %q", what, listed, names)
		}
		held := make([]permissions.Permission, 0, len(want))
		for _, p := range w.permissionsOf(role.ID) {
			held = append(held, permissions.Permission(p))
		}
		if got, want := permissions.Expand(held...), permissions.Expand(want...); !slices.Equal(got, want) {
			t.Errorf("%s: the role holds %v, want %v", what, got, want)
		}
	}
	update := func(names []string) object {
		t.Helper()
		return answer(t, w.call("A75", http.MethodPatch, "/roles/1?include=permissions", map[string]any{"name": name, "permissions": names}), http.StatusOK)
	}
	check("before", answer(t, w.call("A73", http.MethodGet, "/roles/1?include=permissions", nil), http.StatusOK), view, manage)
	check("its own names", update(view), view, manage)
	check("no name", update([]string{}), view, manage)
	check("names of eggs", update(eggs), slices.Concat(view, eggs), manage, permissions.AdminEggsRead)
	whole := compat.RoleNames(manage, preferences)
	check("the write of users", update(whole), whole, manage, preferences)
	check("the read of users", update(view), view, read)
}

// Nobody gives a role or a permission that they do not hold, or changes their
// own roles, and the routes of the roles of a user need both permissions.
//
// Task: TASK-0528 AC-04, negative case 1
func TestAttackRoles(t *testing.T) {
	w := newWorld(t, compat.Pelican)
	w.seedUsers()
	w.seedRoles()
	manager := w.role("manager", authz.AllNodes(), permissions.AdminUsersManage, permissions.AdminRolesManage)
	own := w.number(identity.User, manager.ID)
	refused(t, w.call("A06", http.MethodPatch, "/users/3/roles/assign", map[string]any{"roles": []int{2, 99}}), http.StatusUnprocessableEntity, "ValidationException", "roles.1")
	refused(t, w.call("A06", http.MethodPatch, "/users/99/roles/assign", map[string]any{"roles": []int{2}}), http.StatusNotFound, "NotFoundHttpException", "")
	// Its number stays when the panel deletes a role.
	name := "Gone"
	gone, err := w.App.Roles.Create(t.Context(), w.admin, authz.RoleInput{Name: &name, Permissions: &[]string{string(permissions.AdminBackupsRead)}})
	w.must(err)
	number := w.number(identity.Role, gone.ID)
	w.must(w.App.Roles.Delete(t.Context(), w.admin, gone.ID))
	refused(t, w.call("A06", http.MethodPatch, "/users/3/roles/assign", map[string]any{"roles": []int64{2, number}}), http.StatusUnprocessableEntity, "ValidationException", "roles")
	before := w.accounts()
	forbidden := func(what, route, method, path string, fields any, scopes ...permissions.Permission) {
		t.Helper()
		refused(t, w.callAs(manager, route, method, path, fields, scopes...), http.StatusForbidden, "AccessDeniedHttpException", "")
		if w.accounts() != before {
			t.Fatalf("%s: something changed", what)
		}
	}
	forbidden("a role beyond the own ones", "A06", http.MethodPatch, "/users/3/roles/assign", map[string]any{"roles": []int{2}})
	forbidden("the own roles", "A06", http.MethodPatch, fmt.Sprintf("/users/%d/roles/assign", own), map[string]any{"roles": []int{2}})
	forbidden("the own roles", "A07", http.MethodPatch, fmt.Sprintf("/users/%d/roles/remove", own), map[string]any{"roles": []int{2}})
	forbidden("a new role beyond the own ones", "A74", http.MethodPost, "/roles", map[string]any{"name": "More", "permissions": []string{"viewList server", "view server"}})
	forbidden("a role that holds more", "A75", http.MethodPatch, "/roles/2", map[string]any{"name": "Mine"})
	forbidden("a role that holds more", "A76", http.MethodDelete, "/roles/2", nil)
	for _, scope := range []permissions.Permission{permissions.AdminUsersManage, permissions.AdminRolesManage} {
		forbidden("only "+string(scope), "A06", http.MethodPatch, "/users/3/roles/assign", map[string]any{"roles": []int{}}, scope)
		forbidden("only "+string(scope), "A07", http.MethodPatch, "/users/3/roles/remove", map[string]any{"roles": []int{2}}, scope)
	}
	for route, r := range map[string][2]string{"A74": {http.MethodPost, "/roles"}, "A75": {http.MethodPatch, "/roles/1"}, "A76": {http.MethodDelete, "/roles/1"}} {
		forbidden("a key that only reads", route, r[0], r[1], map[string]any{"name": "x"}, permissions.AdminRolesRead)
	}
	forbidden("a key without roles", "A72", http.MethodGet, "/roles", nil, permissions.AdminUsersManage)
	forbidden("a key without roles", "A73", http.MethodGet, "/roles/1", nil, permissions.AdminUsersManage)
	// Without the permission for roles the relationship is withheld.
	res := answer(t, w.callAs(w.root, "A02", http.MethodGet, "/users/3?include=roles", nil, permissions.AdminUsersRead), http.StatusOK)
	if got := res.attributes()["relationships"].(map[string]any)["roles"].(map[string]any)["object"]; got != "null_resource" { //nolint:forcetypeassert // the shape of an answer
		t.Errorf("roles: %v", got)
	}
}
