package http_test

import (
	"context"
	"net/http"
	"slices"
	"testing"

	genactivity "github.com/halvo/halvo/gen/activity"
	"github.com/halvo/halvo/internal/panel/activity/activitytest"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/settings"
	"github.com/halvo/halvo/internal/shared/ids"
)

type adminUserBody struct {
	ID            string  `json:"id"`
	Username      string  `json:"username"`
	Email         string  `json:"email"`
	EmailVerified bool    `json:"email_verified"`
	RootAdmin     bool    `json:"root_admin"`
	Suspended     bool    `json:"suspended"`
	SuspendedAt   *string `json:"suspended_at"`
	SetupPending  bool    `json:"setup_pending"`
	HasPassword   bool    `json:"has_password"`
	MfaEnabled    bool    `json:"mfa_enabled"`
	Roles         []struct {
		ID   string `json:"id"`
		Name string `json:"name"`
	} `json:"roles"`
}

type directoryBody struct {
	Data []struct {
		ID        string `json:"id"`
		Username  string `json:"username"`
		Suspended *bool  `json:"suspended"`
		Roles     *[]struct {
			ID string `json:"id"`
		} `json:"roles"`
	} `json:"data"`
	NextCursor *string `json:"next_cursor"`
}

func (d directoryBody) names() []string {
	var out []string
	for _, e := range d.Data {
		out = append(out, e.Username)
	}
	return out
}

// SPEC-0010 AC-03 (D8, D9, D25, D33, D50, D52): the admin user operations
// over HTTP. Every change runs through auth.Admin (suspension, email,
// password, MFA reset, root flag, deletion) or authz.Roles (roles), so the
// auth owner's rules answer: dominance, self-edit, sudo and root session;
// the directory moved from the servers module and gained the D8 filters
// and fields; creation and username changes answer 501 until TASK-0181.
// AC: SPEC-0010 AC-03
func TestAdminUserOperations(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	ctx := context.Background()
	root := p.CreateUser("root", true)
	rootSubj := authz.Subject{UserID: root.ID, RootAdmin: true}
	rootCookie := p.Login(root)
	rootSudo := p.SudoLogin(root)
	nodeA, _ := p.CreateNode("node-a")
	do := func(cookie, method, path string, body any) paneltest.Response {
		t.Helper()
		return p.Do(paneltest.Request{Method: method, Path: path, Cookie: cookie, Body: body})
	}
	users := p.CreateUser("usermanager", false)
	nodes := p.CreateUser("nodeadmin", false)
	alice := p.CreateUser("alice", false)
	bob := p.CreateUser("bob", false)
	mgr, err := p.App.Roles.Create(ctx, rootSubj, authz.RoleInput{Name: ptr("Users"), Permissions: &[]string{"admin.users.manage"}})
	if err != nil {
		t.Fatal(err)
	}
	nodeRole, err := p.App.Roles.Create(ctx, rootSubj, authz.RoleInput{Name: ptr("Nodes"), Permissions: &[]string{"admin.nodes.manage"},
		Nodes: &authz.NodeScope{NodeIDs: []string{nodeA}}})
	if err != nil {
		t.Fatal(err)
	}
	for u, r := range map[string]string{users.ID: mgr.ID, nodes.ID: nodeRole.ID} {
		if _, err := p.App.Roles.AssignRoles(ctx, rootSubj, u, []string{r}); err != nil {
			t.Fatal(err)
		}
	}
	mgrCookie := p.Login(users)

	// getAdminUser: the AdminUser view without credentials.
	res := do(rootCookie, http.MethodGet, "/api/application/users/"+nodes.ID, nil)
	var got adminUserBody
	res.JSON(t, &got)
	if res.Status != http.StatusOK || got.Username != "nodeadmin" || !got.HasPassword || got.Suspended || got.SuspendedAt != nil ||
		len(got.Roles) != 1 || got.Roles[0].ID != nodeRole.ID || got.Roles[0].Name != "Nodes" || got.RootAdmin {
		t.Fatalf("get: %d %s", res.Status, res.Body)
	}
	if res := do(rootCookie, http.MethodGet, "/api/application/users/"+ids.New(ids.User), nil); res.Status != http.StatusNotFound {
		t.Fatalf("get unknown: %d %s", res.Status, res.Body)
	}
	if res := do(p.Login(alice), http.MethodGet, "/api/application/users/"+bob.ID, nil); res.Status != http.StatusForbidden || res.Code() != "forbidden" {
		t.Fatalf("get without admin.users.read: %d %s", res.Status, res.Body)
	}

	// PATCH: suspension through auth.Admin (admin:user.suspend), the
	// AdminUser view after it; a suspended user cannot log in.
	before := activitytest.LastID(t, p.Pool)
	res = do(mgrCookie, http.MethodPatch, "/api/application/users/"+alice.ID, map[string]any{"suspended": true})
	res.JSON(t, &got)
	if res.Status != http.StatusOK || !got.Suspended || got.SuspendedAt == nil {
		t.Fatalf("suspend: %d %s", res.Status, res.Body)
	}
	activitytest.AssertOne(t, p.Pool, genactivity.AdminUserSuspend, activitytest.After(before), activitytest.HasSubject("user", alice.ID),
		activitytest.Actor(genactivity.UserActor, users.ID))
	if res := p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/client/auth/login",
		Body: map[string]string{"identifier": alice.Username, "password": alice.Password}}); res.Status == http.StatusOK {
		t.Fatalf("a suspended user logged in: %s", res.Body)
	}

	// The directory: D8 filters and fields.
	var dir directoryBody
	res = do(rootCookie, http.MethodGet, "/api/application/users?suspended=true", nil)
	res.JSON(t, &dir)
	if res.Status != http.StatusOK || !slices.Equal(dir.names(), []string{"alice"}) || dir.Data[0].Suspended == nil || !*dir.Data[0].Suspended {
		t.Fatalf("suspended filter: %d %s", res.Status, res.Body)
	}
	res = do(rootCookie, http.MethodGet, "/api/application/users?root_admin=true", nil)
	res.JSON(t, &dir)
	if res.Status != http.StatusOK || !slices.Equal(dir.names(), []string{"root"}) {
		t.Fatalf("root filter: %d %s", res.Status, res.Body)
	}
	res = do(rootCookie, http.MethodGet, "/api/application/users?role_id="+nodeRole.ID, nil)
	res.JSON(t, &dir)
	if res.Status != http.StatusOK || !slices.Equal(dir.names(), []string{"nodeadmin"}) || dir.Data[0].Roles == nil || len(*dir.Data[0].Roles) != 1 {
		t.Fatalf("role filter: %d %s", res.Status, res.Body)
	}
	res = do(mgrCookie, http.MethodGet, "/api/application/users?query=al&suspended=false", nil)
	res.JSON(t, &dir)
	if res.Status != http.StatusOK || len(dir.Data) != 0 {
		t.Fatalf("query + filter: %d %s", res.Status, res.Body)
	}
	for _, q := range []string{"?query=a", "?role_id=nope", "?limit=0", "?limit=101", "?suspended=maybe"} {
		if res := do(rootCookie, http.MethodGet, "/api/application/users"+q, nil); res.Status != http.StatusUnprocessableEntity {
			t.Errorf("directory %s: %d %s", q, res.Status, res.Body)
		}
	}
	res = do(rootCookie, http.MethodGet, "/api/application/users?limit=2", nil)
	res.JSON(t, &dir)
	if res.Status != http.StatusOK || len(dir.Data) != 2 || dir.NextCursor == nil {
		t.Fatalf("page 1: %d %s", res.Status, res.Body)
	}

	// Roles through authz.Roles with the D25 dominance over the target:
	// the users manager may give bob a role it holds, never one it lacks
	// (grant rule), never touch the node admin (dominance), never itself.
	other, err := p.App.Roles.Create(ctx, rootSubj, authz.RoleInput{Name: ptr("Readers"), Permissions: &[]string{"admin.users.read"}})
	if err != nil {
		t.Fatal(err)
	}
	before = activitytest.LastID(t, p.Pool)
	res = do(mgrCookie, http.MethodPatch, "/api/application/users/"+bob.ID, map[string]any{"role_ids": []string{other.ID}})
	res.JSON(t, &got)
	if res.Status != http.StatusOK || len(got.Roles) != 1 || got.Roles[0].ID != other.ID {
		t.Fatalf("assign: %d %s", res.Status, res.Body)
	}
	activitytest.AssertOne(t, p.Pool, genactivity.AdminUserRoleAssign, activitytest.After(before), activitytest.HasSubject("role", other.ID))
	for _, c := range []struct {
		name, target string
		body         map[string]any
		status       int
		code         string
	}{
		{"role the actor lacks", bob.ID, map[string]any{"role_ids": []string{nodeRole.ID}}, 403, "role_permission_not_held"},
		{"undominated target (roles)", nodes.ID, map[string]any{"role_ids": []string{}}, 403, "target_not_dominated"},
		{"undominated target (password)", nodes.ID, map[string]any{"password": "a fresh password for you"}, 403, "target_not_dominated"},
		{"undominated target (suspend)", nodes.ID, map[string]any{"suspended": true}, 403, "target_not_dominated"},
		{"own roles", users.ID, map[string]any{"role_ids": []string{}}, 403, "forbidden"},
		{"own suspension", users.ID, map[string]any{"suspended": true}, 403, "forbidden"},
		{"email_verified by a role holder", bob.ID, map[string]any{"email_verified": true}, 403, "root_session_required"},
		{"email_verified false", bob.ID, map[string]any{"email_verified": false}, 422, "validation_failed"},
		{"empty body", bob.ID, map[string]any{}, 422, "validation_failed"},
		{"unknown member", bob.ID, map[string]any{"root_admin": true}, 422, "validation_failed"},
		{"wrong type", bob.ID, map[string]any{"suspended": "yes"}, 422, "validation_failed"},
		{"username taken", bob.ID, map[string]any{"username": "alice"}, 409, "conflict"},
		{"username invalid", bob.ID, map[string]any{"username": "No Caps"}, 422, "validation_failed"},
		{"unknown user", ids.New(ids.User), map[string]any{"suspended": true}, 404, "not_found"},
		{"too many roles", bob.ID, map[string]any{"role_ids": manyRoles(21)}, 409, "role_limit_reached"},
	} {
		cookie := mgrCookie
		if _, ok := c.body["password"]; ok {
			cookie = p.SudoLogin(users)
		}
		res := do(cookie, http.MethodPatch, "/api/application/users/"+c.target, c.body)
		if res.Status != c.status || res.Code() != c.code {
			t.Errorf("%s: %d %s, want %d %s", c.name, res.Status, res.Body, c.status, c.code)
		}
	}
	// Review L1: a body that a later service would refuse changes nothing
	// (roles with email_verified by a role holder; roles with a taken
	// username; a valid role change with a refused password format).
	before = activitytest.LastID(t, p.Pool)
	for _, c := range []struct {
		body   map[string]any
		status int
		code   string
	}{
		{map[string]any{"role_ids": []string{}, "email_verified": true}, 403, "root_session_required"},
		{map[string]any{"role_ids": []string{}, "username": "alice"}, 409, "conflict"},
		{map[string]any{"role_ids": []string{}, "password": "short"}, 422, "validation_failed"},
		{map[string]any{"role_ids": []string{}, "email": "not-an-address"}, 422, "validation_failed"},
	} {
		res := do(mgrCookie, http.MethodPatch, "/api/application/users/"+bob.ID, c.body)
		if res.Status != c.status || res.Code() != c.code {
			t.Errorf("all-or-nothing %v: %d %s, want %d %s", c.body, res.Status, res.Body, c.status, c.code)
		}
	}
	res = do(rootCookie, http.MethodGet, "/api/application/users/"+bob.ID, nil)
	res.JSON(t, &got)
	if len(got.Roles) != 1 || got.Roles[0].ID != other.ID {
		t.Fatalf("a refused PATCH changed the roles: %s", res.Body)
	}
	if n := activitytest.Count(t, p.Pool, genactivity.AdminUserRoleRemove, activitytest.After(before)); n != 0 {
		t.Fatalf("a refused PATCH recorded %d role removals", n)
	}
	if res := do(p.SudoLogin(users), http.MethodPatch, "/api/application/users/"+bob.ID, map[string]any{"role_ids": []string{}, "email_verified": true}); res.Code() != "root_session_required" {
		t.Fatalf("email_verified by a role holder in sudo: %d %s", res.Status, res.Body)
	}
	if res := do(rootCookie, http.MethodPatch, "/api/application/users/"+bob.ID, map[string]any{"role_ids": []string{}, "email_verified": true}); res.Code() != "sudo_required" {
		t.Fatalf("email_verified by root without sudo: %d %s", res.Status, res.Body)
	}

	// Root (sudo) verifies an address and sets a password: two auth.Admin
	// services, each recorded.
	before = activitytest.LastID(t, p.Pool)
	res = do(rootSudo, http.MethodPatch, "/api/application/users/"+bob.ID, map[string]any{"email": "robert@example.test", "email_verified": true, "password": "another long password here"})
	res.JSON(t, &got)
	if res.Status != http.StatusOK || got.Email != "robert@example.test" || !got.EmailVerified {
		t.Fatalf("root email/password: %d %s", res.Status, res.Body)
	}
	activitytest.AssertOne(t, p.Pool, genactivity.AdminUserUpdate, activitytest.After(before), activitytest.HasSubject("user", bob.ID))
	activitytest.AssertOne(t, p.Pool, genactivity.AdminUserPasswordSet, activitytest.After(before), activitytest.HasSubject("user", bob.ID))

	// MFA reset needs a sudo session; the root flag a human root in sudo.
	if res := do(rootCookie, http.MethodPost, "/api/application/users/"+bob.ID+"/mfa/reset", nil); res.Status != http.StatusForbidden || res.Code() != "sudo_required" {
		t.Fatalf("mfa reset without sudo: %d %s", res.Status, res.Body)
	}
	if res := do(rootSudo, http.MethodPost, "/api/application/users/"+bob.ID+"/mfa/reset", nil); res.Status != http.StatusNoContent {
		t.Fatalf("mfa reset: %d %s", res.Status, res.Body)
	}
	if res := do(p.SudoLogin(users), http.MethodPut, "/api/application/users/"+bob.ID+"/root", map[string]any{"root_admin": true}); res.Status != http.StatusForbidden || res.Code() != "root_session_required" {
		t.Fatalf("root grant by a role holder: %d %s", res.Status, res.Body)
	}
	res = do(rootSudo, http.MethodPut, "/api/application/users/"+bob.ID+"/root", map[string]any{"root_admin": true})
	res.JSON(t, &got)
	if res.Status != http.StatusOK || !got.RootAdmin {
		t.Fatalf("root grant: %d %s", res.Status, res.Body)
	}
	if res := do(rootSudo, http.MethodPut, "/api/application/users/"+bob.ID+"/root", map[string]any{"root_admin": "no"}); res.Status != http.StatusUnprocessableEntity {
		t.Fatalf("root body: %d %s", res.Status, res.Body)
	}
	if res := do(rootSudo, http.MethodPut, "/api/application/users/"+root.ID+"/root", map[string]any{"root_admin": false}); res.Status != http.StatusForbidden {
		t.Fatalf("own root flag: %d %s", res.Status, res.Body)
	}

	// Deletion through auth.Admin.Delete; creation waits for TASK-0181.
	if res := do(mgrCookie, http.MethodDelete, "/api/application/users/"+nodes.ID, nil); res.Status != http.StatusForbidden || res.Code() != "target_not_dominated" {
		t.Fatalf("delete undominated: %d %s", res.Status, res.Body)
	}
	before = activitytest.LastID(t, p.Pool)
	if res := do(mgrCookie, http.MethodDelete, "/api/application/users/"+alice.ID, nil); res.Status != http.StatusNoContent {
		t.Fatalf("delete: %d %s", res.Status, res.Body)
	}
	activitytest.AssertOne(t, p.Pool, genactivity.AdminUserDelete, activitytest.After(before), activitytest.Prop("username", "alice"))
	if res := do(rootCookie, http.MethodGet, "/api/application/users/"+alice.ID, nil); res.Status != http.StatusNotFound {
		t.Fatalf("deleted user: %d %s", res.Status, res.Body)
	}

	// createAdminUser: the account through auth.Admin.Create (TASK-0181)
	// and its roles through authz.Roles in the same transaction.
	before = activitytest.LastID(t, p.Pool)
	res = do(mgrCookie, http.MethodPost, "/api/application/users", map[string]any{"username": "carol", "email": "Carol@Example.test",
		"password": "carol has a long password", "role_ids": []string{other.ID}})
	res.JSON(t, &got)
	if res.Status != http.StatusCreated || got.Username != "carol" || got.Email != "carol@example.test" || !got.HasPassword || got.SetupPending ||
		got.RootAdmin || len(got.Roles) != 1 || got.Roles[0].ID != other.ID {
		t.Fatalf("create: %d %s", res.Status, res.Body)
	}
	carol := got.ID
	activitytest.AssertOne(t, p.Pool, genactivity.AdminUserCreate, activitytest.After(before), activitytest.HasSubject("user", carol),
		activitytest.Actor(genactivity.UserActor, users.ID), activitytest.Prop("source", "api"))
	activitytest.AssertOne(t, p.Pool, genactivity.AdminUserRoleAssign, activitytest.After(before), activitytest.HasSubject("user", carol))
	if res := p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/client/auth/login",
		Body: map[string]string{"identifier": "carol", "password": "carol has a long password"}}); res.Status != http.StatusOK {
		t.Fatalf("created user login: %d %s", res.Status, res.Body)
	}
	for _, c := range []struct {
		name   string
		body   map[string]any
		status int
		code   string
	}{
		{"taken username", map[string]any{"username": "carol", "email": "c2@example.test", "password": "carol has a long password"}, 409, "conflict"},
		{"role the actor lacks rolls the account back", map[string]any{"username": "dave", "email": "dave@example.test",
			"password": "dave has a long password", "role_ids": []string{nodeRole.ID}}, 403, "role_permission_not_held"},
		{"passwordless without SMTP", map[string]any{"username": "erin", "email": "erin@example.test"}, 409, "mail_not_configured"},
		{"no root flag", map[string]any{"username": "frank", "email": "frank@example.test", "root_admin": true}, 422, "validation_failed"},
		{"missing email", map[string]any{"username": "gina"}, 422, "validation_failed"},
	} {
		res := do(mgrCookie, http.MethodPost, "/api/application/users", c.body)
		if res.Status != c.status || res.Code() != c.code {
			t.Errorf("create %s: %d %s, want %d %s", c.name, res.Status, res.Body, c.status, c.code)
		}
	}
	// Without a password the account is setup_pending and gets the
	// account-setup mail once SMTP is configured.
	if _, err := p.App.Settings.Update(ctx, genactivity.Event{Actor: genactivity.Actor{Kind: genactivity.SystemActor}}, map[string]settings.Change{
		"mail.host": {Value: "smtp.example.test"}, "mail.from_address": {Value: "panel@example.test"},
	}); err != nil {
		t.Fatal(err)
	}
	before = activitytest.LastID(t, p.Pool)
	res = do(mgrCookie, http.MethodPost, "/api/application/users", map[string]any{"username": "erin", "email": "erin@example.test"})
	res.JSON(t, &got)
	if res.Status != http.StatusCreated || !got.SetupPending || got.HasPassword {
		t.Fatalf("passwordless create: %d %s", res.Status, res.Body)
	}
	activitytest.AssertOne(t, p.Pool, genactivity.AdminUserCreate, activitytest.After(before), activitytest.HasSubject("user", got.ID),
		activitytest.Prop("setup_pending", true), activitytest.Prop("source", "api"))
	var mails int
	if err := p.Pool.QueryRow(ctx, `SELECT count(*) FROM mail.outbox WHERE recipient_user_id = $1 AND template = 'account_setup'`, got.ID).Scan(&mails); err != nil || mails != 1 {
		t.Fatalf("%d setup mails queued (%v), want 1", mails, err)
	}
	res = do(rootCookie, http.MethodGet, "/api/application/users?query=da", nil)
	res.JSON(t, &dir)
	if len(dir.Data) != 0 {
		t.Fatalf("a refused create left its account behind: %s", res.Body)
	}
	if res := do(p.Login(p.CreateUser("plainuser", false)), http.MethodPost, "/api/application/users", map[string]any{"username": "hank", "email": "hank@example.test", //nolint:gosec // a test password
		"password": "hank has a long password"}); res.Status != http.StatusForbidden {
		t.Fatalf("create without admin.users.manage: %d %s", res.Status, res.Body)
	}

	// Username through auth.Admin.SetUsername.
	before = activitytest.LastID(t, p.Pool)
	res = do(mgrCookie, http.MethodPatch, "/api/application/users/"+carol, map[string]any{"username": "caroline"})
	res.JSON(t, &got)
	if res.Status != http.StatusOK || got.Username != "caroline" {
		t.Fatalf("rename: %d %s", res.Status, res.Body)
	}
	activitytest.AssertOne(t, p.Pool, genactivity.AdminUserUpdate, activitytest.After(before), activitytest.Prop("changed", []any{"username"}))
}

func ptr[T any](v T) *T { return &v }

func manyRoles(n int) []string {
	out := make([]string, n)
	for i := range out {
		out[i] = ids.New(ids.Role)
	}
	return out
}
