package application_test

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/halvo/halvo/gen/compat"
	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/admin"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/compat/identity"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/servers"
)

// seedUsers creates the users of the recordings: the root admin of the world
// is the administrator, and the last one has a second factor.
func (w *world) seedUsers() []paneltest.User {
	w.t.Helper()
	list := w.recorded("A01/list").list()
	users := make([]paneltest.User, len(list))
	for i, u := range list {
		if users[i] = w.root; i > 0 {
			users[i] = w.CreateUser(u.text("username"), false)
		}
		var externalID *string
		if id := u.text("external_id"); id != "" {
			externalID = &id
		}
		w.exec(`UPDATE auth.users SET username = $2, email = $3, external_id = $4, first_name = $5, last_name = $6 WHERE id = $1`,
			users[i].ID, u.text("username"), u.text("email"), externalID, u.text("first_name"), u.text("last_name"))
		users[i].Username = u.text("username")
		if w.number(identity.User, users[i].ID) != u.int("id") {
			w.t.Fatalf("number of %s", u.text("username"))
		}
	}
	w.root.Username = users[0].Username
	w.exec(`INSERT INTO auth.email_mfa (user_id, created_at) VALUES ($1, now())`, users[3].ID)
	return users
}

// accounts is what the routes of users can change.
func (w *world) accounts() string {
	w.t.Helper()
	var out strings.Builder
	for _, query := range []string{
		`SELECT coalesce(string_agg(u::text, '|' ORDER BY u.id), '') FROM auth.users u`,
		`SELECT coalesce(string_agg(r::text, '|' ORDER BY r::text), '') FROM authz.user_roles r`,
		`SELECT coalesce(string_agg(r::text, '|' ORDER BY r::text), '') FROM authz.roles r`,
		`SELECT coalesce(string_agg(p::text, '|' ORDER BY p::text), '') FROM auth.account_preferences p`,
		`SELECT count(*)::text FROM auth.sessions`,
		`SELECT count(*)::text FROM activity.events`,
	} {
		var rows string
		w.must(w.Pool.QueryRow(w.t.Context(), query).Scan(&rows))
		out.WriteString(rows + "\n")
	}
	return out.String()
}

// events returns the names of the activity events about a user, in order.
func (w *world) events(subject string) []string {
	w.t.Helper()
	rows, err := w.Pool.Query(w.t.Context(), `SELECT e.event FROM activity.events e JOIN activity.event_subjects s ON s.event_id = e.id WHERE s.subject_id = $1 ORDER BY e.id`, subject)
	w.must(err)
	defer rows.Close()
	var out []string
	for rows.Next() {
		var name string
		w.must(rows.Scan(&name))
		out = append(out, name)
	}
	w.must(rows.Err())
	return out
}

// Task: TASK-0528 AC-01, AC-03 (A01 to A05, A08)
func TestReplayUsers(t *testing.T) {
	both(t, func(t *testing.T, d compat.Dialect) {
		w := newWorld(t, d)
		w.seedUsers()
		for _, name := range []string{
			"A01/list", "A01/accept-vendor-type", "A01/filter-email", "A01/filter-external-id", "A01/page-2", "A01/sort-id-descending", "A01/unknown-filter",
			"A01/unknown-include", "A01/unknown-sort", "A02/one", "A02/two-factor", "A02/not-found", "A03/external", "A03/not-found",
			"A04/email-taken", "A04/validation", "A04/read-only-key",
			"A04/create", "A05/update", "A08/delete",
		} {
			if name == "A04/read-only-key" {
				refused(t, w.sendAs(w.root, name, permissions.AdminUsersRead), http.StatusForbidden, "AccessDeniedHttpException", "")
				continue
			}
			w.replay(name)
		}
		refused(t, w.send("A08/delete", w.root, nil), http.StatusNotFound, "NotFoundHttpException", "")
		// The number of a deleted user is never the one of another.
		if id := answer(t, w.send("A04/create", w.root, nil), http.StatusCreated).attributes().int("id"); id != 6 {
			t.Errorf("number %d", id)
		}
	})
}

// A user with servers stays.
//
// Task: TASK-0528 AC-03
func TestDeleteUserWithServers(t *testing.T) {
	both(t, func(t *testing.T, d compat.Dialect) {
		w := newWorld(t, d)
		users := w.seedUsers()
		w.seed()
		w.exec(`UPDATE servers.servers SET owner_id = $1 WHERE id = $2`, users[1].ID, w.servers[0])
		w.replay("A08/has-servers")
		if n := w.count(`SELECT count(*) FROM auth.users WHERE id = $1`, users[1].ID); n != 1 {
			t.Error("the user is gone")
		}
	})
}

// The answer to a new user and to a change says what the native service
// stored, a password ends the sessions of the user, and neither it nor its hash
// is in an answer, a log or an activity entry.
//
// Task: TASK-0528 AC-02, AC-03
func TestUserPassword(t *testing.T) {
	both(t, func(t *testing.T, d compat.Dialect) {
		w := newWorld(t, d)
		member := w.seedUsers()[2]
		const chosen = "A password that nobody has seen"
		for range 2 {
			w.Login(member)
		}
		sessions := func() int { return w.count(`SELECT count(*) FROM auth.sessions WHERE user_id = $1`, member.ID) }
		if sessions() != 2 {
			t.Fatalf("%d sessions", sessions())
		}
		change := map[string]any{"username": "member", "email": "member@example.com", "first_name": "member", "last_name": "Example"}
		res := w.call("A05", http.MethodPatch, "/users/3", change)
		answer(t, res, http.StatusOK)
		if sessions() != 2 {
			t.Fatal("a change without a password ended the sessions")
		}
		if events := w.events(member.ID); slices.Contains(events, "admin:user.update") {
			t.Errorf("events of a request that changes nothing: %v", events)
		}
		change["password"] = chosen
		all := res.Body.String()
		res = w.call("A05", http.MethodPatch, "/users/3", change)
		answer(t, res, http.StatusOK)
		all += res.Body.String()
		if sessions() != 0 {
			t.Errorf("%d sessions after the new password", sessions())
		}
		if events := w.events(member.ID); !slices.Contains(events, "admin:user.password-set") {
			t.Errorf("events %v", events)
		}
		created := w.call("A04", http.MethodPost, "/users", map[string]any{
			"username": "fresh", "email": "fresh@example.com", "first_name": "F", "last_name": "R", "password": chosen})
		answer(t, created, http.StatusCreated)
		all += created.Body.String()
		w.Login(paneltest.User{Username: "member", Password: chosen})
		w.Login(paneltest.User{Username: "fresh", Password: chosen})

		var stored string
		w.must(w.Pool.QueryRow(t.Context(), `SELECT string_agg(e::text, '|') FROM activity.events e`).Scan(&stored))
		for _, hidden := range []string{chosen, url.QueryEscape(chosen), "argon2"} {
			if strings.Contains(all+stored+w.Logs.String(), hidden) {
				t.Errorf("%q is in an answer, an event or the log", hidden)
			}
		}
	})
}

// A request changes the fields that it has. The two names that upstream has no
// default for are required; the others stay.
//
// Task: TASK-0528 AC-03
func TestUpdateUserFields(t *testing.T) {
	w := newWorld(t, compat.Pelican)
	users := w.seedUsers()
	w.exec(`UPDATE auth.users SET is_managed_externally = true WHERE id = $1`, users[1].ID)
	stored := func() admin.User {
		t.Helper()
		u, err := w.App.AdminUsers.Get(t.Context(), w.admin, users[1].ID)
		w.must(err)
		return u
	}
	send := func(fields map[string]any) object {
		t.Helper()
		in := map[string]any{"username": "owner", "email": "owner@example.com"}
		for k, v := range fields {
			in[k] = v
		}
		return answer(t, w.call("A05", http.MethodPatch, "/users/2", in), http.StatusOK).attributes()
	}
	send(nil)
	if u := stored(); text(u.ExternalID) != "crm-1001" || !u.IsManagedExternally || u.FirstName != "" || !u.HasPassword {
		t.Errorf("fields that were not sent changed: %+v", u)
	}
	if got := send(map[string]any{"external_id": "crm-2", "is_managed_externally": false}); got.text("external_id") != "crm-2" || got["is_managed_externally"] != false {
		t.Errorf("answer %v", got)
	}
	if got := send(map[string]any{"external_id": nil}); got["external_id"] != nil || stored().ExternalID != nil {
		t.Errorf("answer %v", got)
	}
	// A name of another user is refused at its field, the own one is not.
	for field, value := range map[string]string{"email": "member@example.com", "username": "member"} {
		in := map[string]any{"username": "owner", "email": "owner@example.com"}
		in[field] = value
		refused(t, w.call("A05", http.MethodPatch, "/users/2", in), http.StatusUnprocessableEntity, "ValidationException", field)
	}
	w.exec(`UPDATE auth.users SET external_id = 'crm-3' WHERE id = $1`, users[2].ID)
	refused(t, w.call("A05", http.MethodPatch, "/users/2", map[string]any{"username": "owner", "email": "owner@example.com", "external_id": "crm-3"}),
		http.StatusUnprocessableEntity, "ValidationException", "external_id")
	// What only the native service refuses has the field, too.
	refused(t, w.call("A05", http.MethodPatch, "/users/2", map[string]any{"username": "not a name", "email": "owner@example.com"}),
		http.StatusUnprocessableEntity, "ValidationException", "username")
	refused(t, w.call("A05", http.MethodPatch, "/users/2", map[string]any{"username": "owner", "email": "owner@example.com", "password": "short"}),
		http.StatusUnprocessableEntity, "ValidationException", "password")
}

// Another request can take a name after this one looked at it. The answer names
// the field as it does otherwise, and nothing is left behind.
//
// Task: TASK-0528 AC-03
func TestUserNamesTakenMeanwhile(t *testing.T) {
	both(t, func(t *testing.T, d compat.Dialect) {
		w := newWorld(t, d)
		users := w.seedUsers()
		for _, r := range [][3]string{{"A04", http.MethodPost, "/users"}, {"A05", http.MethodPatch, "/users/2"}} {
			for column, field := range map[string]string{"email": "email", "username": "username", "external_id": "external_id"} {
				in := map[string]any{"username": "wanted", "email": "wanted@example.com", "external_id": "crm-wanted", "first_name": "A", "last_name": "B"}
				if r[0] == "A04" {
					in["password"] = "Correct-Horse-77"
				}
				looked, before := 0, ""
				w.App.AdminUsers.Pool = w.TracedPool(func(sql string) {
					switch {
					case strings.Contains(sql, "-- name: IdentifierTaken "), strings.Contains(sql, "-- name: UserExternalIDTaken "):
						looked++
					case looked == 3: // the names, before the change
						looked++
						w.exec(`UPDATE auth.users SET `+column+` = $2 WHERE id = $1`, users[2].ID, in[field])
						before = w.accounts()
					}
				})
				refused(t, w.call(r[0], r[1], r[2], in), http.StatusUnprocessableEntity, "ValidationException", field)
				if looked < 4 {
					t.Fatalf("%s: nobody took the %s", r[0], field)
				}
				if w.accounts() != before {
					t.Errorf("%s: something changed", r[0])
				}
				w.exec(`UPDATE auth.users SET username = 'member', email = 'member@example.com', external_id = NULL WHERE id = $1`, users[2].ID)
			}
		}
	})
}

func text(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}

// No key changes the root flag, the account of a root admin or the own one,
// and a key of a user with fewer rights does not reach a user with more.
//
// Task: TASK-0528 AC-03, negative case 1
func TestAttackUserWrites(t *testing.T) {
	both(t, func(t *testing.T, d compat.Dialect) {
		w := newWorld(t, d)
		users := w.seedUsers()
		w.role("strong", authz.AllNodes(), permissions.AdminUsersManage, permissions.AdminSettingsManage)
		weak := w.role("weak", authz.AllNodes(), permissions.AdminUsersManage)
		strong := int64(5) // the next number
		if got := w.number(identity.User, w.userID("strong")); got != strong {
			t.Fatalf("number %d", got)
		}
		weakNumber := w.number(identity.User, weak.ID)
		before := w.accounts()
		in := func(name string, more map[string]any) map[string]any {
			out := map[string]any{"username": name, "email": name + "@example.com", "first_name": "A", "last_name": "B"}
			for k, v := range more {
				out[k] = v
			}
			return out
		}
		forbidden := func(what string, user paneltest.User, route, method, path string, fields any, scopes ...permissions.Permission) {
			t.Helper()
			refused(t, w.callAs(user, route, method, path, fields, scopes...), http.StatusForbidden, "AccessDeniedHttpException", "")
			if w.accounts() != before {
				t.Fatalf("%s: something changed", what)
			}
		}
		if d == compat.Pterodactyl { // Pelican has no such field
			forbidden("a new root admin", w.root, "A04", http.MethodPost, "/users", in("next", map[string]any{"root_admin": true}))
			forbidden("make a root admin", w.root, "A05", http.MethodPatch, "/users/3", in("member", map[string]any{"root_admin": true}))
			forbidden("take the root flag", w.root, "A05", http.MethodPatch, "/users/1", in("admin", map[string]any{"root_admin": false}))
		}
		forbidden("the own account", weak, "A05", http.MethodPatch, fmt.Sprintf("/users/%d", weakNumber), in("weak", map[string]any{"password": "Another long password"}))
		forbidden("a root admin", weak, "A05", http.MethodPatch, "/users/1", in("admin", map[string]any{"password": "Another long password"}))
		forbidden("delete a root admin", weak, "A08", http.MethodDelete, "/users/1", nil)
		forbidden("a stronger user", weak, "A05", http.MethodPatch, "/users/5", in("strong", map[string]any{"password": "Another long password"}))
		forbidden("delete a stronger user", weak, "A08", http.MethodDelete, "/users/5", nil)
		forbidden("a root admin as an owner of a key", w.root, "A08", http.MethodDelete, "/users/1", nil)
		for route, r := range map[string][2]string{"A04": {http.MethodPost, "/users"}, "A05": {http.MethodPatch, "/users/3"}, "A08": {http.MethodDelete, "/users/3"}} {
			forbidden("a key that only reads", w.root, route, r[0], r[1], in("member", nil), permissions.AdminUsersRead)
			forbidden("a user without rights", users[1], route, r[0], r[1], in("member", nil))
		}
		for route, path := range map[string]string{"A01": "/users", "A02": "/users/3", "A03": "/users/external/crm-1001"} {
			forbidden("a key without users", w.root, route, http.MethodGet, path, nil, permissions.AdminServersRead)
			forbidden("a user without rights", users[1], route, http.MethodGet, path, nil)
		}
		if d == compat.Pterodactyl { // what is so already is no change
			answer(t, w.call("A05", http.MethodPatch, "/users/3", in("member", map[string]any{"root_admin": false, "language": "en"})), http.StatusOK)
		}
	})
}

// userID is the ID of a user by name.
func (w *world) userID(name string) (id string) {
	w.t.Helper()
	w.must(w.Pool.QueryRow(w.t.Context(), `SELECT id FROM auth.users WHERE username = $1`, name).Scan(&id))
	return id
}

// The write of users in the contract is what a key needs to set the language
// and, in Pelican, the time zone. A key with a part of it, or of a creator who
// may not change them, is refused before anything is written, and so is the root
// flag for every key. The stored value is no change.
//
// Task: TASK-0528 AC-03 (S-01)
func TestUserLanguage(t *testing.T) {
	both(t, func(t *testing.T, d compat.Dialect) {
		w := newWorld(t, d)
		member := w.seedUsers()[2]
		var write []permissions.Permission
		for _, r := range compat.Resources() {
			if r.Pelican == "user" {
				write = slices.Concat(r.Read, r.Write)
			}
		}
		without := slices.DeleteFunc(slices.Clone(write), func(p permissions.Permission) bool { return p == permissions.AdminUsersPreferences })
		creator := w.role("creator", authz.AllNodes(), permissions.AdminUsersManage)
		send := func(user paneltest.User, method string, fields map[string]any, scopes []permissions.Permission) (int, string) {
			t.Helper()
			route, path := "A05", "/users/3"
			in := map[string]any{"username": "member", "email": "member@example.com", "external_id": "changed"}
			if method == http.MethodPost {
				route, path = "A04", "/users"
				in = map[string]any{"username": "fresh", "email": "fresh@example.com", "password": "A password for a user"}
			}
			if d == compat.Pterodactyl {
				in["first_name"], in["last_name"] = "F", "L"
			}
			maps.Copy(in, fields)
			res := w.callAs(user, route, method, path, in, scopes...)
			return res.Code, res.Body.String()
		}
		other, stored, unknown := map[string]any{"language": "de"}, map[string]any{"language": "en"}, []map[string]any{{"language": "xx"}}
		zone := func(userID string) (name string) {
			t.Helper()
			w.must(w.Pool.QueryRow(t.Context(), `SELECT coalesce(max(timezone), '') FROM auth.account_preferences WHERE user_id = $1`, userID).Scan(&name))
			return name
		}
		wantZone := ""
		if d == compat.Pelican {
			other["timezone"], stored["timezone"], wantZone = "Europe/Berlin", "UTC", "Europe/Berlin"
			unknown = append(unknown, map[string]any{"timezone": "Moon/Base"})
		}

		before := w.accounts()
		for _, method := range []string{http.MethodPost, http.MethodPatch} {
			for field, value := range other {
				if status, body := send(w.root, method, map[string]any{field: value}, without); status != http.StatusForbidden {
					t.Errorf("%s %s, a key without the permission: %d %s", method, field, status, body)
				}
				if status, body := send(creator, method, map[string]any{field: value}, write); status != http.StatusForbidden {
					t.Errorf("%s %s, a creator without the permission: %d %s", method, field, status, body)
				}
			}
			for _, fields := range unknown {
				if status, body := send(w.root, method, fields, write); status != http.StatusUnprocessableEntity {
					t.Errorf("%s %v: %d %s", method, fields, status, body)
				}
			}
			if d == compat.Pterodactyl { // Pelican has no such field
				if status, body := send(w.root, method, map[string]any{"root_admin": true, "language": "de"}, write); status != http.StatusForbidden {
					t.Errorf("%s root_admin: %d %s", method, status, body)
				}
			}
		}
		if w.accounts() != before {
			t.Fatal("a refused request changed something")
		}
		if status, body := send(w.root, http.MethodPatch, stored, without); status != http.StatusOK || !strings.Contains(body, `"language":"en"`) {
			t.Errorf("the stored values: %d %s", status, body)
		}
		if events := w.events(member.ID); slices.Contains(events, "admin:user.preferences-update") {
			t.Errorf("events of the stored values: %v", events)
		}
		if status, body := send(w.root, http.MethodPatch, other, write); status != http.StatusOK || !strings.Contains(body, `"language":"de"`) || zone(member.ID) != wantZone {
			t.Errorf("a change: %d %s, time zone %q", status, body, zone(member.ID))
		}
		if events := w.events(member.ID); !slices.Contains(events, "admin:user.preferences-update") {
			t.Errorf("events of a change: %v", events)
		}
		if status, body := send(w.root, http.MethodPatch, other, without); status != http.StatusOK || !strings.Contains(body, `"language":"de"`) {
			t.Errorf("the new values again: %d %s", status, body)
		}
		if status, body := send(w.root, http.MethodPost, other, write); status != http.StatusCreated || !strings.Contains(body, `"language":"de"`) {
			t.Errorf("a new user: %d %s", status, body)
		}
		var fresh string
		w.must(w.Pool.QueryRow(t.Context(), `SELECT id FROM auth.users WHERE username = 'fresh'`).Scan(&fresh))
		if zone(fresh) != wantZone {
			t.Errorf("a new user has the time zone %q, want %q", zone(fresh), wantZone)
		}
	})
}

// Without a password the account is set up by mail, which needs a mail server.
//
// Task: TASK-0528 AC-03
func TestCreateUserWithoutPassword(t *testing.T) {
	w := newWorld(t, compat.Pelican)
	w.seedUsers()
	before := w.accounts()
	refused(t, w.call("A04", http.MethodPost, "/users", map[string]any{"username": "fresh", "email": "fresh@example.com"}), http.StatusConflict, "ConflictHttpException", "")
	if w.accounts() != before {
		t.Error("a refused user left something behind")
	}
}

// A page of users needs the same number of statements for one user and for
// several.
//
// Task: TASK-0528 AC-01
func TestUserListIsBatched(t *testing.T) {
	w := newWorld(t, compat.Pelican)
	users := w.seedUsers()
	w.seed()
	w.exec(`UPDATE servers.servers SET owner_id = $1 WHERE id = $2`, users[1].ID, w.servers[0])
	w.exec(`UPDATE servers.servers SET owner_id = $1 WHERE id = $2`, users[2].ID, w.servers[1])
	statements := w.counted()
	get := func(perPage int) (users int, cost int64) {
		t.Helper()
		before := statements.Load()
		list := answer(t, w.call("A01", http.MethodGet, fmt.Sprintf("/users?include=roles,servers&sort=id&per_page=%d", perPage), nil), http.StatusOK)
		return len(list.list()), statements.Load() - before
	}
	one, first := get(1)
	all, rest := get(100)
	if one != 1 || all != len(users) || first == 0 || first != rest {
		t.Errorf("%d statements for %d users, %d for %d", first, one, rest, all)
	}
}

// counted makes the services of the world count their statements.
func (w *world) counted() *atomic.Int64 {
	w.t.Helper()
	var n atomic.Int64
	pool := w.TracedPool(func(string) { n.Add(1) })
	numbers, err := identity.New(pool, w.Clock, func(context.Context) (bool, error) { return true, nil })
	w.must(err)
	roles, err := authz.NewRoles(authz.RolesDeps{Pool: pool, Clock: w.Clock, Logger: w.Logger, Accounts: w.App.Auth, Authz: w.App.Authz})
	w.must(err)
	deps := w.App.Servers.Deps
	deps.Pool = pool
	list, err := servers.NewService(deps)
	w.must(err)
	users := *w.App.AdminUsers
	users.Pool, users.Roles = pool, roles
	w.services.Identity, w.services.Roles, w.services.Servers, w.services.AdminUsers = numbers, roles, list, &users
	return &n
}
