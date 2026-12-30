package compat_test

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/gen/permissions"
	gensettings "github.com/halvo/halvo/gen/settings"
	"github.com/halvo/halvo/internal/panel/auth"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/compat/core"
	"github.com/halvo/halvo/internal/panel/compat/identity"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/halvo/halvo/internal/shared/secret"
)

// get calls a compatible route with a key and returns the status, and the text
// of the error if there is one.
func (p *panel) get(k key, path string) (status int, detail string) {
	p.t.Helper()
	res := p.Do(paneltest.Request{Method: http.MethodGet, Path: path, Headers: bearer(k)})
	f, ok := failureOf(res)
	if !ok && res.Status >= http.StatusBadRequest {
		p.t.Fatalf("GET %s: %d %s", path, res.Status, res.Body)
	}
	return res.Status, f.Detail
}

func (p *panel) exec(sql string, args ...any) {
	p.t.Helper()
	if _, err := p.Pool.Exec(p.t.Context(), sql, args...); err != nil {
		p.t.Fatal(err)
	}
}

// in signs in as another user for the keys that fn creates.
func (p *panel) in(u paneltest.User, fn func()) {
	p.t.Helper()
	cookie := p.cookie
	p.cookie = p.SudoLogin(u)
	fn()
	p.cookie = cookie
}

func uuidOf(t testing.TB, id string) string {
	t.Helper()
	uuid, err := identity.UUID(id)
	if err != nil {
		t.Fatal(err)
	}
	return uuid
}

const (
	denied        = "This action is unauthorized."
	noServer      = "The requested resource does not exist on this server."
	appKeyOnly    = "This account does not have permission to access the API."
	clientKeyOnly = "You are attempting to use an application API key on an endpoint that requires a client API key."
)

// The kinds of keys: a root admin's account key reaches every server and no
// application route, an application key the resources of its scopes and no
// client route, and a key without the resource gets 403.
//
// Task: TASK-0527 AC-02 (D6, D7), negative case 1
func TestAttackKeyKinds(t *testing.T) {
	p := newPanel(t, paneltest.Options{})
	d := p.EnrollNode("kinds")
	d.MustHello(t)
	owner := p.CreateUser("owner", false)
	server, _ := p.CreateServer(p.cookie, d.NodeID, owner.ID)
	p.exec("UPDATE servers.servers SET provisioning = 'ready', install_state = 'succeeded' WHERE id = $1", server)
	details := "/api/client/servers/" + uuidOf(t, server)
	for name, k := range p.keys() {
		client, application := "/api/client", "/api/application/nodes"
		if strings.HasSuffix(name, "lc") || name == "pacc" {
			for _, path := range []string{client, client + "/account", details, details + "/resources"} {
				if status, detail := p.get(k, path); status != http.StatusNotImplemented {
					t.Errorf("%s on %s: %d %s", name, path, status, detail)
				}
			}
			if status, detail := p.get(k, application); status != http.StatusForbidden || detail != appKeyOnly {
				t.Errorf("%s on the application API: %d %s", name, status, detail)
			}
			continue
		}
		if status, detail := p.get(k, application); status != http.StatusNotImplemented {
			t.Errorf("%s on %s: %d %s", name, application, status, detail)
		}
		if status, detail := p.get(k, "/api/application/users"); status != http.StatusForbidden || detail != denied {
			t.Errorf("%s without the resource: %d %s", name, status, detail)
		}
		for _, path := range []string{client, details} {
			if status, detail := p.get(k, path); status != http.StatusForbidden || detail != clientKeyOnly {
				t.Errorf("%s on %s: %d %s", name, path, status, detail)
			}
		}
	}
}

// What a key may do is what its owner may do now: a subuser's key has the
// permissions of the subuser, a removed subuser sees nothing, and a creator
// who loses a permission loses it on the key in the next request.
//
// Task: TASK-0527 AC-02 (D7, D8)
func TestAttackKeyFollowsItsOwner(t *testing.T) {
	p := newPanel(t, paneltest.Options{})
	d := p.EnrollNode("owner")
	d.MustHello(t)
	owner, helper := p.CreateUser("owner", false), p.CreateUser("helper", false)
	server, _ := p.CreateServer(p.cookie, d.NodeID, owner.ID)
	foreign, _ := p.CreateServer(p.cookie, d.NodeID, owner.ID)
	p.exec("UPDATE servers.servers SET provisioning = 'ready', install_state = 'succeeded'")
	p.exec("INSERT INTO authz.subusers (id, server_id, user_id, permissions, created_at, updated_at) VALUES ($1, $2, $3, $4, now(), now())",
		ids.New(ids.Subuser), server, helper.ID, []string{"server.files.read"})
	var k key
	p.in(helper, func() { k = p.key("pterodactyl") })
	path := "/api/client/servers/" + uuidOf(t, server)
	expect := func(path string, status int, text string) {
		t.Helper()
		if got, detail := p.get(k, path); got != status || text != "" && detail != text {
			t.Errorf("%s: %d %s, want %d %s", path, got, detail, status, text)
		}
	}
	expect(path, http.StatusNotImplemented, "")
	expect(path+"/files/list", http.StatusNotImplemented, "")
	expect(path+"/backups", http.StatusForbidden, denied)
	expect("/api/client/servers/"+uuidOf(t, foreign), http.StatusNotFound, noServer)
	expect("/api/client/servers/"+uuidOf(t, ids.New(ids.Server)), http.StatusNotFound, noServer)
	expect("/api/client/servers/"+server, http.StatusNotFound, noServer) // the native ID is no identifier here
	p.exec("UPDATE authz.subusers SET permissions = '{server.backups.read}'")
	expect(path+"/files/list", http.StatusForbidden, denied)
	expect(path+"/backups", http.StatusNotImplemented, "")
	p.exec("UPDATE servers.servers SET suspended_at = now() WHERE id = $1", server)
	expect(path, http.StatusNotImplemented, "")
	expect(path+"/backups", http.StatusConflict, "")
	p.exec("DELETE FROM authz.subusers")
	expect(path, http.StatusNotFound, noServer)

	// An application key of an admin with a role.
	admin := p.CreateUser("delegate", false)
	res := p.as(http.MethodPost, "/api/application/roles", map[string]any{"name": "Keys", "permissions": []string{"admin.api_keys.manage", "admin.users.read", "admin.eggs.read"}})
	var role struct{ ID string }
	res.JSON(t, &role)
	root := authz.Subject{UserID: p.root.ID, RootAdmin: true}
	if _, err := p.App.Roles.AssignRoles(t.Context(), root, admin.ID, []string{role.ID}); err != nil {
		t.Fatal(err)
	}
	p.in(admin, func() { k = p.key("pelican", permissions.AdminUsersRead) })
	expect("/api/application/users", http.StatusNotImplemented, "")
	expect("/api/application/eggs", http.StatusForbidden, denied) // the creator holds it, the key does not
	p.exec("UPDATE authz.roles SET permissions = '{admin.api_keys.manage,admin.api_keys.read}' WHERE id = $1", role.ID)
	expect("/api/application/users", http.StatusForbidden, denied)
	p.exec("DELETE FROM authz.user_roles WHERE user_id = $1", admin.ID)
	expect("/api/application/users", http.StatusUnauthorized, "Unauthenticated.")
}

// The rules of a native key hold for a compatible one: the address list, the
// expiry, the second factor, the password and the suspension of its owner, and
// compat.enabled.
//
// Task: TASK-0527 AC-02 (D11, D37)
func TestAttackKeyRules(t *testing.T) {
	p := newPanel(t, paneltest.Options{})
	user := p.CreateUser("rules", false)
	var open, listed, expires key
	p.in(user, func() {
		open = p.key("pelican")
		for _, c := range []struct {
			key   *key
			field string
			value any
		}{{&listed, "allowed_ips", []string{"192.0.2.0/24"}}, {&expires, "expires_at", p.Clock.Now().Add(time.Hour).UTC().Format(time.RFC3339)}} {
			res := p.as(http.MethodPost, accountKeys, map[string]any{"description": "x", "format": "pterodactyl", c.field: c.value})
			var created struct{ ID, Key string }
			if res.JSON(t, &created); res.Status != http.StatusCreated {
				t.Fatalf("%s: %d %s", c.field, res.Status, res.Body)
			}
			*c.key = key{ID: created.ID, Secret: created.Key}
		}
	})
	expect := func(what string, k key, status int, text string) {
		t.Helper()
		if got, detail := p.get(k, "/api/client"); got != status || text != "" && detail != text {
			t.Errorf("%s: %d %s, want %d %s", what, got, detail, status, text)
		}
	}
	expect("a key", open, http.StatusNotImplemented, "")
	expect("another address", listed, http.StatusForbidden, "This IP address (127.0.0.1) does not have permission to access the API using these credentials.")
	expect("a key with an expiry", expires, http.StatusNotImplemented, "")
	p.Clock.Advance(time.Hour)
	expect("an expired key", expires, http.StatusUnauthorized, "Unauthenticated.")
	p.cookie = p.SudoLogin(p.root)
	p.set(map[string]any{"auth.mfa_required": "all"})
	expect("without the second factor", open, http.StatusBadRequest, "Two-factor authentication is required on this account in order to access this endpoint.")
	p.exec("DELETE FROM platform.settings WHERE key = 'auth.mfa_required'")
	expect("without the policy", open, http.StatusNotImplemented, "")
	p.exec("UPDATE auth.users SET suspended_at = now(), suspended_by = 'system' WHERE id = $1", user.ID)
	expect("a suspended owner", open, http.StatusForbidden, denied)
	p.exec("UPDATE auth.users SET suspended_at = NULL, suspended_by = NULL WHERE id = $1", user.ID)
	p.exec("INSERT INTO platform.settings (key, value, updated_at) VALUES ('compat.enabled', 'false', now())")
	expect("switched off", open, http.StatusUnauthorized, "Unauthenticated.")
	p.exec("DELETE FROM platform.settings WHERE key = 'compat.enabled'")
	expect("switched on", open, http.StatusNotImplemented, "")
	p.exec("UPDATE auth.users SET password_hash = password_hash || 'x' WHERE id = $1", user.ID)
	expect("after a new password", open, http.StatusUnauthorized, "Unauthenticated.")
}

// The limit of a key is api.rate_limit.client or .application, counted for
// each key, and the failed keys of an address have a limit of their own that
// no working key meets (S-09).
//
// Task: TASK-0527 AC-02 (D9)
func TestAttackRequestLimits(t *testing.T) {
	p := newPanel(t, paneltest.Options{})
	limited, other := p.key("pterodactyl"), p.key("pterodactyl")
	application := p.key("pelican", permissions.AdminNodesRead)
	p.App.Auth.SetKeyRates(func(ctx context.Context) (auth.KeyRates, error) {
		settings := core.PanelSettings{Service: p.App.Settings}
		client, err := settings.RateLimit(ctx, true)
		if err != nil {
			return auth.KeyRates{}, err
		}
		app, err := settings.RateLimit(ctx, false)
		return auth.KeyRates{Client: client, Application: app}, err
	})
	p.set(map[string]any{"api.rate_limit.client": 3, "api.rate_limit.application": 2})
	do := func(k key, path string) paneltest.Response {
		return p.Do(paneltest.Request{Method: http.MethodGet, Path: path, Headers: bearer(k)})
	}
	for i := range 3 {
		if res := do(limited, "/api/client"); res.Status != http.StatusNotImplemented || res.Header.Get("X-RateLimit-Limit") != "3" {
			t.Fatalf("request %d: %d %v", i, res.Status, res.Header)
		}
	}
	res := do(limited, "/api/client/account")
	if f, _ := failureOf(res); res.Status != http.StatusTooManyRequests || f.Code != "ThrottleRequestsException" || res.Header.Get("Retry-After") == "" ||
		res.Header.Get("X-RateLimit-Limit") != "3" || res.Header.Get("X-RateLimit-Remaining") != "0" {
		t.Errorf("beyond the limit: %d %v %s", res.Status, res.Header, res.Body)
	}
	if res := do(other, "/api/client"); res.Status != http.StatusNotImplemented {
		t.Errorf("another key of the same user: %d %s", res.Status, res.Body)
	}
	for _, want := range []int{501, 501, 429} {
		if res := do(application, "/api/application/nodes"); res.Status != want || res.Header.Get("X-RateLimit-Limit") != "2" {
			t.Errorf("application key: %d %v, want %d", res.Status, res.Header, want)
		}
	}
	p.Clock.Advance(time.Minute)
	wrong := key{Secret: limited.Secret[:47] + "0"}
	if limited.Secret[47] == '0' {
		wrong.Secret = limited.Secret[:47] + "1"
	}
	for i := range core.FailuresPerIP {
		if res := do(wrong, "/api/client"); res.Status != http.StatusUnauthorized {
			t.Fatalf("failed key %d: %d %s", i, res.Status, res.Body)
		}
	}
	if res := do(wrong, "/api/client"); res.Status != http.StatusTooManyRequests || res.Header.Get("Retry-After") == "" {
		t.Errorf("a failed key beyond the limit: %d %v", res.Status, res.Header)
	}
	if res := do(limited, "/api/client"); res.Status != http.StatusNotImplemented {
		t.Errorf("a working key at the same address: %d %s", res.Status, res.Body)
	}
}

// KeyCheck refuses the key of an open connection for each reason for which a
// new request would be refused, so Watch ends the connection.
//
// Task: TASK-0527 AC-02 (S-03)
func TestAttackKeyOfAConnectionEnds(t *testing.T) {
	p := newPanel(t, paneltest.Options{})
	check := core.KeyCheck(p.Pool, p.App.Auth, p.App.Settings, gensettings.CompatWebsocketEnabled)
	root := p.cookie
	set := func(name string, on bool) {
		user := p.cookie
		p.cookie = root
		p.set(map[string]any{name: on})
		root, p.cookie = p.cookie, user
	}
	for name, end := range map[string]func(k auth.APIKey){
		"deleted key": func(k auth.APIKey) {
			if res := p.as(http.MethodDelete, accountKeys+"/"+k.ID, nil); res.Status != http.StatusNoContent {
				t.Fatalf("delete: %d %s", res.Status, res.Body)
			}
		},
		"suspended owner": func(k auth.APIKey) {
			p.exec("UPDATE auth.users SET suspended_at = now(), suspended_by = 'system' WHERE id = $1", k.User.ID)
		},
		"new password": func(k auth.APIKey) {
			p.exec("UPDATE auth.users SET password_hash = password_hash || 'x' WHERE id = $1", k.User.ID)
		},
		"ended sessions": func(k auth.APIKey) {
			p.exec("UPDATE auth.users SET auth_version = auth_version + 1 WHERE id = $1", k.User.ID)
		},
		"compat.enabled":           func(auth.APIKey) { set("compat.enabled", false) },
		"compat.websocket.enabled": func(auth.APIKey) { set("compat.websocket.enabled", false) },
	} {
		user := p.CreateUser("ends"+strings.ReplaceAll(name, " ", ""), false)
		var k key
		p.in(user, func() {
			k = p.key("pterodactyl")
			authenticated, err := p.App.Auth.AuthenticateCompatKey(t.Context(), auth.KeyRequest{Presented: secret.New(k.Secret), Class: permissions.ClassClient})
			if err != nil {
				t.Fatal(err)
			}
			if err := check(t.Context(), authenticated); err != nil {
				t.Fatalf("a valid key: %v", err)
			}
			end(authenticated)
			err = check(t.Context(), authenticated)
			if strings.HasPrefix(name, "compat.") {
				// A connection that is no console does not need the other switch.
				if other := core.KeyCheck(p.Pool, p.App.Auth, p.App.Settings)(t.Context(), authenticated); problem.CodeOf(err) != apierrors.TokenInvalid || (other == nil) != (name == "compat.websocket.enabled") {
					t.Errorf("%s is off: %v, and without the console %v", name, err, other)
				}
				set(name, true)
				if err := check(t.Context(), authenticated); err != nil {
					t.Errorf("%s is on again: %v", name, err)
				}
			} else if !errors.Is(err, auth.ErrKeyInvalid) && !errors.Is(err, auth.ErrAccountSuspended) {
				t.Errorf("%s: %v", name, err)
			}
		})
	}
}
