package http_test

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	genactivity "github.com/halvo/halvo/gen/activity"
	"github.com/halvo/halvo/internal/panel/activity/activitytest"
	"github.com/halvo/halvo/internal/panel/auth"
	"github.com/halvo/halvo/internal/panel/auth/authfake"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/shared/ids"
)

// The permissions of the eight operations of TASK-0545.
var accessPerms = []string{
	"admin.users.preferences", "admin.users.api_keys_read", "admin.users.api_keys_delete", "admin.users.ssh_keys_read",
	"admin.users.ssh_keys_delete", "admin.users.identity_unlink", "admin.users.password_reset", "admin.users.servers_suspension",
}

const sshFingerprint = "SHA256:AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"

// accessFixture gives a user one of each credential, directly in the database.
type accessFixture struct {
	p                          *paneltest.Panel
	user                       paneltest.User
	key, appKey, sshKey, idpID string
}

func newAccessFixture(t *testing.T, p *paneltest.Panel, name string, root bool) accessFixture {
	t.Helper()
	f := accessFixture{p: p, user: p.CreateUser(name, root), key: ids.New(ids.Key), appKey: ids.New(ids.Key), sshKey: ids.New(ids.SSHKey), idpID: ids.New(ids.IdentityProvider)}
	key := `INSERT INTO auth.api_keys (id, kind, user_id, prefix, key_sha256, description, scopes, allowed_ips, expires_at, last_used_at, last_used_ip, created_at)
		VALUES ($1, $3, $2, translate(substr(md5($1), 1, 8), '0189', 'wxyz'), sha256(convert_to($1, 'UTF8')), 'billing', $4, '{198.51.100.0/24}',
		'2027-01-02T03:04:05Z', '2026-12-01T02:03:04Z', '198.51.100.9', '2026-11-01T00:00:00Z')`
	for _, s := range []struct {
		sql  string
		args []any
	}{
		{key, []any{f.key, f.user.ID, "account", nil}},
		{key, []any{f.appKey, f.user.ID, "application", []string{"admin.users.read"}}},
		{`INSERT INTO auth.ssh_keys (id, user_id, name, key_type, public_key, fingerprint, created_at)
			VALUES ($1, $2, 'Laptop', 'ssh-ed25519', '\x0102', $3, '2026-11-01T00:00:00Z')`, []any{f.sshKey, f.user.ID, sshFingerprint}},
		{`INSERT INTO auth.identity_providers (id, kind, name, client_id, enabled, created_at, updated_at)
			VALUES ($1, 'github', $2, 'client', true, now(), now())`, []any{f.idpID, "GitHub " + name}},
		{`INSERT INTO auth.identities (id, user_id, idp_id, issuer, subject, created_at)
			VALUES ($1, $2, $3, 'github.com', $2, now())`, []any{ids.New(ids.Identity), f.user.ID, f.idpID}},
	} {
		if _, err := p.Pool.Exec(context.Background(), s.sql, s.args...); err != nil {
			t.Fatal(err)
		}
	}
	return f
}

// state is everything the operations can change of the user.
func (f accessFixture) state(t *testing.T) string {
	t.Helper()
	var s string
	if err := f.p.Pool.QueryRow(context.Background(), `SELECT concat_ws(' ', u.auth_version, p.timezone, p.language,
		(SELECT string_agg(id, ',' ORDER BY id) FROM auth.api_keys WHERE user_id = u.id),
		(SELECT string_agg(id, ',' ORDER BY id) FROM auth.ssh_keys WHERE user_id = u.id),
		(SELECT string_agg(id, ',' ORDER BY id) FROM auth.identities WHERE user_id = u.id),
		(SELECT count(*) FROM auth.one_time_tokens WHERE user_id = u.id),
		(SELECT count(*) FROM servers.servers WHERE owner_id = u.id AND suspended_at IS NOT NULL))
		FROM auth.users u LEFT JOIN auth.account_preferences p ON p.user_id = u.id WHERE u.id = $1`, f.user.ID).Scan(&s); err != nil {
		t.Fatal(err)
	}
	return s
}

// accessRequest is one of the eight operations on the user of f.
type accessRequest struct {
	name, perm, method string
	path               func(f accessFixture) string
	body               any
	status             int
	sudo, keys         bool
	event              genactivity.Name
}

func accessRequests() []accessRequest {
	under := func(suffix func(f accessFixture) string) func(f accessFixture) string {
		return func(f accessFixture) string { return "/api/application/users/" + f.user.ID + suffix(f) }
	}
	fixed := func(s string) func(f accessFixture) string {
		return under(func(accessFixture) string { return s })
	}
	return []accessRequest{
		{"updateAdminUserPreferences", "admin.users.preferences", http.MethodPatch, fixed("/preferences"), map[string]any{"language": "de"},
			http.StatusOK, false, true, genactivity.AdminUserPreferencesUpdate},
		{"listAdminUserApiKeys", "admin.users.api_keys_read", http.MethodGet, fixed("/api-keys"), nil, http.StatusOK, false, false, genactivity.AdminUserApiKeysRead},
		{"listAdminUserSshKeys", "admin.users.ssh_keys_read", http.MethodGet, fixed("/ssh-keys"), nil, http.StatusOK, false, false, genactivity.AdminUserSshKeysRead},
		{"deleteAdminUserApiKey", "admin.users.api_keys_delete", http.MethodDelete, under(func(f accessFixture) string { return "/api-keys/" + f.key }), nil,
			http.StatusNoContent, true, false, genactivity.AdminUserApiKeyDelete},
		{"deleteAdminUserSshKey", "admin.users.ssh_keys_delete", http.MethodDelete, under(func(f accessFixture) string { return "/ssh-keys/" + f.sshKey }), nil,
			http.StatusNoContent, true, false, genactivity.AdminUserSshKeyDelete},
		{"unlinkAdminUserIdentity", "admin.users.identity_unlink", http.MethodDelete, under(func(f accessFixture) string { return "/identities/" + f.idpID }), nil,
			http.StatusNoContent, true, false, genactivity.AdminUserIdentityUnlink},
		{"sendAdminUserPasswordReset", "admin.users.password_reset", http.MethodPost, fixed("/password-reset"), nil,
			http.StatusAccepted, true, false, genactivity.AdminUserPasswordResetSend},
		{"setAdminUserServersSuspension", "admin.users.servers_suspension", http.MethodPut, fixed("/servers/suspension"), map[string]any{"suspended": true},
			http.StatusNoContent, true, false, genactivity.AdminUserServersSuspension},
	}
}

// Every operation over HTTP with a role that holds exactly its permission: the
// refusals first (no permission, no sudo mode, an API key, a root admin, the
// credential of somebody else), then the action with its status and event. The
// answers of the lists have no secret, prefix, scope or IP address in them.
//
// Task: TASK-0545 AC-01
func TestAttackAdminUserAccessRoutes(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	_, mails := authfake.Install(p)
	mails.SetConfigured(true)
	root := p.CreateUser("root", true)
	rootCookie, rootSudo := p.Login(root), p.SudoLogin(root)
	node := p.EnrollNode("node-a")
	node.MustHello(t)
	alice, bob := newAccessFixture(t, p, "alice", false), newAccessFixture(t, p, "bob", false)
	rootTarget := newAccessFixture(t, p, "roottarget", true)
	p.CreateServer(rootCookie, node.NodeID, alice.user.ID)
	bearer := map[string]string{}
	for _, scope := range []string{"admin.users.manage", "admin.users.preferences"} {
		res := p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/application/api-keys", Cookie: rootSudo,
			Body: map[string]any{"description": scope, "scopes": []string{scope}}})
		var key struct {
			Key string `json:"key"`
		}
		res.JSON(t, &key)
		if res.Status != http.StatusCreated {
			t.Fatalf("create key: %d %s", res.Status, res.Body)
		}
		bearer[scope] = "Bearer " + key.Key
	}

	for i, r := range accessRequests() {
		t.Run(r.name, func(t *testing.T) {
			// An admin with the permission of this operation and the server
			// keys that dominate alice, and one with the seven others.
			servers := []string{"admin.servers.read", "admin.servers.details", "admin.servers.suspend"}
			admin, weak := p.CreateUser(fmt.Sprintf("admin%d", i), false), p.CreateUser(fmt.Sprintf("weak%d", i), false)
			for u, perms := range map[string][]string{
				admin.ID: append(slices.Clone(servers), r.perm),
				weak.ID:  append(slices.DeleteFunc(slices.Clone(accessPerms), func(s string) bool { return s == r.perm }), append(servers, "admin.users.manage")...),
			} {
				role := createRole(t, p, rootCookie, "role "+u, perms, nil)
				if _, err := p.App.Roles.AssignRoles(context.Background(), paneltest.Subject(root), u, []string{role}); err != nil {
					t.Fatal(err)
				}
			}
			session := func(u paneltest.User) string {
				if r.sudo {
					return p.SudoLogin(u)
				}
				return p.Login(u)
			}
			adminCookie := session(admin)
			send := func(f accessFixture, cookie, auth string) paneltest.Response {
				req := paneltest.Request{Method: r.method, Path: r.path(f), Cookie: cookie, Body: r.body}
				if auth != "" {
					req.Headers = map[string]string{"Authorization": auth}
				}
				return p.Do(req)
			}
			before, sent := activitytest.LastID(t, p.Pool), len(mails.Mails(t, ""))
			states := []string{alice.state(t), bob.state(t), rootTarget.state(t)}
			refused := func(what string, res paneltest.Response, status int, code string) {
				t.Helper()
				if res.Status != status || res.Code() != code {
					t.Errorf("%s: %d %s, want %d %s", what, res.Status, res.Body, status, code)
				}
			}
			refused("without a session", send(alice, "", ""), http.StatusUnauthorized, "unauthorized")
			refused("without the permission", send(alice, session(weak), ""), http.StatusForbidden, "forbidden")
			if r.sudo {
				refused("without sudo", send(alice, p.Login(admin), ""), http.StatusForbidden, "sudo_required")
			}
			if r.keys {
				refused("by a key with another scope", send(alice, "", bearer["admin.users.manage"]), http.StatusForbidden, "forbidden")
			} else {
				refused("by a key", send(alice, "", bearer["admin.users.manage"]), http.StatusForbidden, "api_key_not_allowed")
			}
			refused("on a root admin", send(rootTarget, adminCookie, ""), http.StatusForbidden, "target_not_dominated")
			self := alice
			self.user = admin
			refused("on the own account", send(self, adminCookie, ""), http.StatusForbidden, "forbidden")
			unknown := alice
			unknown.user.ID = ids.New(ids.User)
			refused("on an unknown user", send(unknown, adminCookie, ""), http.StatusNotFound, "not_found")
			if r.method == http.MethodDelete {
				foreign := bob
				foreign.user = alice.user
				refused("with the credential of another user", send(foreign, adminCookie, ""), http.StatusNotFound, "not_found")
			}
			if got := []string{alice.state(t), bob.state(t), rootTarget.state(t)}; !slices.Equal(got, states) {
				t.Errorf("a refusal changed a user:\n%q\n%q", states, got)
			}
			activitytest.AssertNotRecorded(t, p.Pool, r.event, activitytest.After(before))
			if n := len(mails.Mails(t, "")) - sent; n != 0 {
				t.Errorf("a refusal sent %d mails", n)
			}

			res := send(alice, adminCookie, "")
			if res.Status != r.status || (r.status != http.StatusOK && len(res.Body) != 0) {
				t.Fatalf("%d %s, want %d", res.Status, res.Body, r.status)
			}
			if r.status == http.StatusOK && res.Header.Get("Cache-Control") != "no-store" {
				t.Errorf("Cache-Control %q", res.Header.Get("Cache-Control"))
			}
			activitytest.AssertOne(t, p.Pool, r.event, activitytest.After(before), activitytest.HasSubject("user", alice.user.ID),
				activitytest.Actor(genactivity.UserActor, admin.ID))
			if bob.state(t) != states[1] {
				t.Error("the action changed another user")
			}
			for _, secret := range []string{"198.51.100", "AAAAAAAAAA", "prefix", "scopes", "allowed_ips", "last_used_ip", "public_key", "sha256"} {
				if r.name != "listAdminUserSshKeys" && strings.Contains(string(res.Body), secret) {
					t.Errorf("the answer contains %q: %s", secret, res.Body)
				}
			}
			if r.name == "sendAdminUserPasswordReset" {
				if m := mails.Last(t, auth.TemplatePasswordReset, alice.user.ID); m.Address != alice.user.Email {
					t.Errorf("mail to %s", m.Address)
				}
			}
		})
	}
	// The one operation of an application key.
	res := p.Do(paneltest.Request{Method: http.MethodPatch, Path: "/api/application/users/" + bob.user.ID + "/preferences",
		Headers: map[string]string{"Authorization": bearer["admin.users.preferences"]}, Body: map[string]any{"timezone": "Europe/Berlin"}})
	var got adminUserBody
	res.JSON(t, &got)
	if res.Status != http.StatusOK || got.ID != bob.user.ID || got.Username != "bob" {
		t.Fatalf("preferences by a key: %d %s", res.Status, res.Body)
	}
}

// The lists have exactly the fields of the contract, and the API keys come page
// by page.
//
// Task: TASK-0545 AC-01
func TestAdminUserKeyLists(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	root := p.CreateUser("root", true)
	cookie := p.Login(root)
	alice, empty := newAccessFixture(t, p, "alice", false), p.CreateUser("empty", false)
	get := func(path string) (out struct {
		Data       []map[string]any `json:"data"`
		NextCursor *string          `json:"next_cursor"`
	}) {
		t.Helper()
		res := p.Do(paneltest.Request{Method: http.MethodGet, Path: "/api/application/users/" + path, Cookie: cookie})
		res.JSON(t, &out)
		if res.Status != http.StatusOK || out.Data == nil {
			t.Fatalf("%s: %d %s", path, res.Status, res.Body)
		}
		return out
	}
	want := map[string]string{alice.key: "account", alice.appKey: "application"}
	seen := map[string]string{}
	page := get(alice.user.ID + "/api-keys?limit=1")
	for range 3 {
		for _, k := range page.Data {
			seen[k["id"].(string)] = k["kind"].(string)
			if got := slices.Sorted(maps.Keys(k)); !slices.Equal(got, []string{"created_at", "description", "expires_at", "id", "kind", "last_used_at"}) {
				t.Fatalf("fields %v", got)
			}
			if k["description"] != "billing" || k["expires_at"] != "2027-01-02T03:04:05Z" || k["last_used_at"] != "2026-12-01T02:03:04Z" || k["created_at"] != "2026-11-01T00:00:00Z" {
				t.Fatalf("key %v", k)
			}
		}
		if page.NextCursor == nil {
			break
		}
		page = get(alice.user.ID + "/api-keys?limit=1&cursor=" + *page.NextCursor)
	}
	if !maps.Equal(seen, want) || page.NextCursor != nil {
		t.Fatalf("keys %v, want %v (cursor %v)", seen, want, page.NextCursor)
	}
	ssh := get(alice.user.ID + "/ssh-keys")
	if len(ssh.Data) != 1 || !maps.Equal(ssh.Data[0], map[string]any{"id": alice.sshKey, "name": "Laptop", "type": "ssh-ed25519",
		"fingerprint": sshFingerprint, "created_at": "2026-11-01T00:00:00Z"}) {
		t.Fatalf("SSH keys %v", ssh.Data)
	}
	for _, list := range []string{"/api-keys", "/ssh-keys"} {
		if got := get(empty.ID + list); len(got.Data) != 0 || got.NextCursor != nil {
			t.Fatalf("%s of a user without keys: %+v", list, got)
		}
	}
	for _, bad := range []string{"?limit=0", "?limit=101", "?limit=x", "?cursor=x", "?cursor=" + alice.sshKey} {
		if res := p.Do(paneltest.Request{Method: http.MethodGet, Path: "/api/application/users/" + alice.user.ID + "/api-keys" + bad, Cookie: cookie}); res.Status < 400 || res.Status >= 500 {
			t.Errorf("%s: %d %s", bad, res.Status, res.Body)
		}
	}
}

// Bodies are read strictly, and a credential ID that is none is not found.
//
// Task: TASK-0545 AC-01
func TestAttackAdminUserAccessInput(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	root := p.CreateUser("root", true)
	sudo := p.SudoLogin(root)
	alice := newAccessFixture(t, p, "alice", false)
	before := alice.state(t)
	base := "/api/application/users/" + alice.user.ID
	for _, c := range []struct {
		method, path string
		body         any
		status       int
	}{
		{http.MethodPatch, "/preferences", `{}`, http.StatusUnprocessableEntity},
		{http.MethodPatch, "/preferences", `{"language":"fr"}`, http.StatusUnprocessableEntity},
		{http.MethodPatch, "/preferences", `{"language":null}`, http.StatusUnprocessableEntity},
		{http.MethodPatch, "/preferences", `{"timezone":"Mars/Olympus"}`, http.StatusUnprocessableEntity},
		{http.MethodPatch, "/preferences", `{"timezone":7}`, http.StatusUnprocessableEntity},
		{http.MethodPatch, "/preferences", `{"language":"de","theme":"dark"}`, http.StatusUnprocessableEntity},
		{http.MethodPatch, "/preferences", `{"language":"de"`, http.StatusBadRequest},
		{http.MethodPatch, "/preferences", nil, http.StatusBadRequest},
		{http.MethodPut, "/servers/suspension", `{}`, http.StatusUnprocessableEntity},
		{http.MethodPut, "/servers/suspension", `{"suspended":null}`, http.StatusUnprocessableEntity},
		{http.MethodPut, "/servers/suspension", `{"suspended":"true"}`, http.StatusUnprocessableEntity},
		{http.MethodPut, "/servers/suspension", `{"suspended":true,"reason":"unpaid"}`, http.StatusUnprocessableEntity},
		{http.MethodPut, "/servers/suspension", nil, http.StatusBadRequest},
		{http.MethodDelete, "/api-keys/" + alice.sshKey, nil, http.StatusNotFound},
		{http.MethodDelete, "/api-keys/x", nil, http.StatusNotFound},
		{http.MethodDelete, "/ssh-keys/" + alice.key, nil, http.StatusNotFound},
		{http.MethodDelete, "/identities/" + ids.New(ids.IdentityProvider), nil, http.StatusNotFound},
		{http.MethodDelete, "/identities/github", nil, http.StatusNotFound},
	} {
		res := p.Do(paneltest.Request{Method: c.method, Path: base + c.path, Cookie: sudo, Body: c.body})
		if res.Status != c.status {
			t.Errorf("%s %s %v: %d %s, want %d", c.method, c.path, c.body, res.Status, res.Body, c.status)
		}
	}
	if after := alice.state(t); after != before {
		t.Fatalf("a refused request changed the user:\n%s\n%s", before, after)
	}
}

// The limit of the reset mail answers 429 with the time to wait.
//
// Task: TASK-0545 AC-01
func TestAttackAdminPasswordResetRateLimit(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	_, mails := authfake.Install(p)
	mails.SetConfigured(true)
	root := p.CreateUser("root", true)
	sudo := p.SudoLogin(root)
	alice := p.CreateUser("alice", false)
	send := func() paneltest.Response {
		return p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/application/users/" + alice.ID + "/password-reset", Cookie: sudo})
	}
	for range auth.ResetPerEmail {
		if res := send(); res.Status != http.StatusAccepted || len(res.Body) != 0 {
			t.Fatalf("%d %s", res.Status, res.Body)
		}
	}
	res := send()
	if res.Status != http.StatusTooManyRequests || res.Code() != "rate_limited" || res.Header.Get("Retry-After") == "" {
		t.Fatalf("over the limit: %d %s %v", res.Status, res.Body, res.Header)
	}
	var body map[string]json.RawMessage
	res.JSON(t, &body)
	if strings.Contains(string(res.Body), alice.Email) {
		t.Fatalf("the refusal names the address: %s", res.Body)
	}
	p.Clock.Advance(time.Hour)
	sudo = p.SudoLogin(root)
	if res := send(); res.Status != http.StatusAccepted {
		t.Fatalf("after the window: %d %s", res.Status, res.Body)
	}
	mails.SetConfigured(false)
	if res := send(); res.Status != http.StatusConflict || res.Code() != "mail_not_configured" {
		t.Fatalf("without mail: %d %s", res.Status, res.Body)
	}
}
