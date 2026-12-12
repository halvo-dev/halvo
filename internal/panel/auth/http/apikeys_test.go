package http_test

import (
	"context"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"testing"

	apierrors "github.com/halvo/halvo/gen/errors"
	openapi "github.com/halvo/halvo/gen/openapi"
	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/auth"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/paneltest"
)

// SPEC-0009 AC-10, AC-18 (both key kinds, D82), D18, D38 (TASK-0084).

var keyPattern = regexp.MustCompile(`^halvo_[ka]_[a-z2-7]{32}_[a-z2-7]{7}$`)

type createdKey struct {
	ID        string    `json:"id"`
	Kind      string    `json:"kind"`
	Prefix    string    `json:"prefix"`
	Key       string    `json:"key"`
	Scopes    *[]string `json:"scopes"`
	CreatedBy *string   `json:"created_by"`
}

// createKey creates a key through the API with a fresh sudo session of u.
func createKey(t *testing.T, p *paneltest.Panel, u paneltest.User, path string, body map[string]any) createdKey {
	t.Helper()
	res := p.Do(paneltest.Request{Method: http.MethodPost, Path: path, Cookie: sudoLogin(t, p, u), Body: body})
	if res.Status != http.StatusCreated || res.Header.Get("Cache-Control") != "no-store" {
		t.Fatalf("create key: %d %s", res.Status, res.Body)
	}
	var k createdKey
	res.JSON(t, &k)
	if !keyPattern.MatchString(k.Key) || k.Key[8:16] != k.Prefix {
		t.Fatalf("created %+v", k)
	}
	return k
}

func bearerHeader(key string) map[string]string {
	return map[string]string{"Authorization": "Bearer " + key}
}

// TASK-0490 AC-06 validates scopes on issuance. Stored application
// keys still authenticate and can be listed with their original scopes.
func TestLegacyApplicationKeyScopes(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	root := p.CreateUser("exportkeyroot", true)
	const path = "/api/application/api-keys"
	key := createKey(t, p, root, path, map[string]any{
		"description": "Legacy application key", "scopes": []string{string(permissions.AdminNodesRead)},
	})
	if _, err := p.Pool.Exec(t.Context(), `UPDATE auth.api_keys SET scopes = array_append(scopes, $2) WHERE id = $1`,
		key.ID, string(permissions.AdminApiKeysManage)); err != nil {
		t.Fatal(err)
	}
	res := p.Do(paneltest.Request{Method: http.MethodGet, Path: "/api/application/nodes", Headers: bearerHeader(key.Key)})
	if res.Status != http.StatusOK {
		t.Fatalf("use legacy key: %d %s", res.Status, res.Code())
	}
	res = p.Do(paneltest.Request{Method: http.MethodGet, Path: path, Cookie: p.Login(root)})
	if res.Status != http.StatusOK {
		t.Fatalf("list legacy key: %d %s", res.Status, res.Code())
	}
	var list openapi.ApiKeyList
	res.JSON(t, &list)
	want := []string{string(permissions.AdminNodesRead), string(permissions.AdminApiKeysManage)}
	if len(list.Data) != 1 || list.Data[0].Id != key.ID || list.Data[0].Scopes == nil || !slices.Equal(*list.Data[0].Scopes, want) {
		t.Fatal("listing did not preserve the legacy key and its scopes")
	}
	res = p.Do(paneltest.Request{Method: http.MethodPost, Path: path, Cookie: sudoLogin(t, p, root),
		Body: map[string]any{"description": "Role-only scope", "scopes": []string{string(permissions.AdminApiKeysRead)}}})
	if res.Status != http.StatusUnprocessableEntity || res.Code() != string(apierrors.ValidationFailed) {
		t.Fatalf("create with role-only scope: %d %s, want 422 validation_failed", res.Status, res.Code())
	}
}

// accessRefusals are the codes that mean "refused by authentication or
// the access matrix" rather than by the handler.
var accessRefusals = []string{"unauthorized", "token_invalid", "api_key_not_allowed", "api_key_ip_denied", "mfa_required", "sudo_required", "root_session_required", "bad_request"}

// SPEC-0009 AC-18 extended by both key kinds (D82): every route of the
// generated operation table × an account key and an application key
// answers exactly § Access matrix: the unauthenticated human auth routes
// and every class but client (account keys) and application (application
// keys) 403 api_key_not_allowed; the public routes ignore the bearer; the
// admitted classes reach their handler (stubs answer 501 after the
// decision). An account key never reaches /api/application/*, an
// application key never the client API.
// AC: SPEC-0009 AC-18
func TestAttackAccessMatrixKeys(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	p.App.Auth.SetKeyRates(func(context.Context) (auth.KeyRates, error) {
		return auth.KeyRates{Client: 100000, Application: 100000}, nil
	})
	user := p.CreateUser("keymatrixuser", false)
	root := p.CreateUser("keymatrixroot", true)
	keys := map[auth.KeyKind]string{
		auth.KeyAccount:     createKey(t, p, user, "/api/client/account/api-keys", map[string]any{"description": "matrix"}).Key,
		auth.KeyApplication: createKey(t, p, root, "/api/application/api-keys", map[string]any{"description": "matrix", "scopes": adminScopes()}).Key,
	}
	seen := map[string]bool{}
	rows := 0
	for _, rule := range permissions.Rules() {
		key := rule.Method + " " + rule.Path
		if seen[key] {
			continue
		}
		seen[key] = true
		rows++
		class, _ := permissions.OperationClass(rule.OperationID)
		path := pathParam.ReplaceAllString(rule.Path, "x")
		if rule.OperationID == "getCaptchaChallenge" {
			path += "?purpose=login" // its required query parameter, so the router reaches the handler
		}
		for kind, raw := range keys {
			req := paneltest.Request{Method: rule.Method, Path: path, Headers: bearerHeader(raw)}
			if rule.Method != http.MethodGet {
				req.Body = map[string]any{}
			}
			res := p.Do(req)
			admitted := auth.AdmitKey(class, kind) == nil && rule.OperationID != "resetAdminUserMfa"
			switch {
			case class == permissions.ClassPublic:
				if res.Code() == "api_key_not_allowed" || res.Status == http.StatusUnauthorized {
					t.Errorf("public %s with a %s key: %d %s", key, kind, res.Status, res.Body)
				}
			case !admitted:
				if res.Status != http.StatusForbidden || res.Code() != "api_key_not_allowed" {
					t.Errorf("%s (%s) with a %s key: %d %s, want 403 api_key_not_allowed", key, class, kind, res.Status, res.Body)
				}
			case slices.Contains(accessRefusals, res.Code()) && res.Code() != "bad_request":
				t.Errorf("%s (%s) with a %s key refused for access: %d %s", key, class, kind, res.Status, res.Body)
			}
			if strings.Contains(string(res.Body), raw[16:40]) {
				t.Fatalf("%s echoed the key", key)
			}
			if codes, _ := apierrors.OperationErrors(rule.OperationID); res.Status >= 400 && res.Code() != "not_implemented" && !slices.Contains(codes, apierrors.Code(res.Code())) {
				t.Errorf("%s with a %s key answered %q, which is not in its x-halvo-errors %v", key, kind, res.Code(), codes)
			}
		}
	}
	if rows < 200 {
		t.Fatalf("only %d routes", rows)
	}
}

// adminScopes is every admin permission an application key can hold.
func adminScopes() []string {
	var out []string
	for _, p := range permissions.All() {
		if d, _ := permissions.Describe(p); d.Scope == permissions.AdminScope && slices.Contains(d.GrantableTo, permissions.APIKey) {
			out = append(out, string(p))
		}
	}
	return out
}

// SPEC-0009 D16–D18, AC-10: the key routes and the bearer edge cases.
// AC: SPEC-0009 AC-10
func TestAttackBearerRequests(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	u := p.CreateUser("beareruser", false)
	cookie := p.Login(u)
	k := createKey(t, p, u, "/api/client/account/api-keys", map[string]any{"description": "bearer", "allowed_ips": []string{"127.0.0.0/8", "::1"}})
	if k.Kind != "account" || k.Scopes != nil || k.CreatedBy != nil {
		t.Fatalf("account key %+v", k)
	}

	// The list never holds the key or its hash; the key appears once.
	list := p.Do(paneltest.Request{Method: http.MethodGet, Path: "/api/client/account/api-keys", Cookie: cookie})
	if list.Status != http.StatusOK || strings.Contains(string(list.Body), k.Key[16:40]) || strings.Contains(string(list.Body), "sha256") || !strings.Contains(string(list.Body), k.Prefix) {
		t.Fatalf("list: %d %s", list.Status, list.Body)
	}
	// The key authenticates (GET /api/client/servers is a client route).
	if res := p.Do(paneltest.Request{Method: http.MethodGet, Path: "/api/client/servers", Headers: bearerHeader(k.Key)}); res.Status != http.StatusOK {
		t.Fatalf("key request: %d %s", res.Status, res.Body)
	}
	// Cookie and bearer together: 400; the cookie alone still works.
	if res := p.Do(paneltest.Request{Method: http.MethodGet, Path: "/api/client/servers", Cookie: cookie, Headers: bearerHeader(k.Key)}); res.Status != http.StatusBadRequest || res.Code() != "bad_request" {
		t.Fatalf("cookie+bearer: %d %s", res.Status, res.Body)
	}
	// A Basic header (a reverse proxy's) is not a key: the cookie decides.
	if res := p.Do(paneltest.Request{Method: http.MethodGet, Path: "/api/client/servers", Cookie: cookie, Headers: map[string]string{"Authorization": "Basic dXNlcjpwYXNz"}}); res.Status != http.StatusOK {
		t.Fatalf("basic+cookie: %d %s", res.Status, res.Body)
	}
	// A lowercase scheme is still a bearer; garbage is token_invalid and
	// never echoed.
	for _, bad := range []string{"bearer " + k.Key[:47], "Bearer not-a-key", "Bearer " + strings.Repeat("x", 300), "Bearer " + strings.Replace(k.Key, "_k_", "_a_", 1), "Bearer"} {
		res := p.Do(paneltest.Request{Method: http.MethodGet, Path: "/api/client/servers", Headers: map[string]string{"Authorization": bad}})
		if res.Status != http.StatusUnauthorized || res.Code() != "token_invalid" || strings.Contains(string(res.Body), strings.TrimPrefix(strings.TrimPrefix(bad, "bearer "), "Bearer ")) && len(bad) > 7 {
			t.Errorf("%.20q: %d %s", bad, res.Status, res.Body)
		}
	}
	if res := p.Do(paneltest.Request{Method: http.MethodGet, Path: "/api/client/servers", Headers: map[string]string{"Authorization": "bearer " + k.Key}}); res.Status != http.StatusOK {
		t.Fatalf("lowercase scheme: %d %s", res.Status, res.Body)
	}
	// Two Authorization headers with a bearer: 400.
	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, p.URL+"/api/client/servers", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Add("Authorization", "Bearer "+k.Key)
	req.Header.Add("Authorization", "Basic dXNlcjpwYXNz")
	res, err := p.HTTP.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = res.Body.Close()
	if res.StatusCode != http.StatusBadRequest {
		t.Fatalf("two Authorization headers: %d", res.StatusCode)
	}
	// Human auth routes refuse the key without reading it; public routes
	// ignore it.
	if res := p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/client/auth/login", Headers: bearerHeader(k.Key),
		Body: map[string]string{"identifier": u.Username, "password": u.Password}}); res.Status != http.StatusForbidden || res.Code() != "api_key_not_allowed" || len(res.Header.Values("Set-Cookie")) != 0 {
		t.Fatalf("login with a key: %d %s", res.Status, res.Body)
	}
	if res := p.Do(paneltest.Request{Method: http.MethodGet, Path: "/api/client/health", Headers: bearerHeader("garbage")}); res.Status != http.StatusOK {
		t.Fatalf("health with a bearer: %d %s", res.Status, res.Body)
	}
	if res := p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/client/account/api-keys", Headers: bearerHeader(k.Key), Body: map[string]any{"description": "x"}}); res.Code() != "api_key_not_allowed" {
		t.Fatalf("a key creating a key: %d %s", res.Status, res.Body)
	}
	// A class no key reaches refuses every bearer before reading it, also
	// garbage and together with a cookie (its contract declares
	// api_key_not_allowed only).
	for _, h := range []map[string]string{bearerHeader("garbage"), bearerHeader(k.Key)} {
		res := p.Do(paneltest.Request{Method: http.MethodGet, Path: "/api/client/account/api-keys", Cookie: cookie, Headers: h})
		if res.Status != http.StatusForbidden || res.Code() != "api_key_not_allowed" {
			t.Fatalf("account read with %v: %d %s", h, res.Status, res.Body)
		}
	}
	if strings.Contains(p.Logs.String(), k.Key[16:40]) {
		t.Fatal("a log line holds the key")
	}

	// Request bodies: [] scopes and null are refused, unknown members too.
	sc := sudoLogin(t, p, u)
	for name, body := range map[string]any{
		"scopes []": map[string]any{"description": "x", "scopes": []string{}}, "scopes null": map[string]any{"description": "x", "scopes": nil},
		"scopes number": map[string]any{"description": "x", "scopes": []any{1}}, "unknown": map[string]any{"description": "x", "key": "halvo_k_"},
		"no description": map[string]any{}, "expiry": map[string]any{"description": "x", "expires_at": "tomorrow"},
		"ips string": map[string]any{"description": "x", "allowed_ips": "127.0.0.1"},
	} {
		res := p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/client/account/api-keys", Cookie: sc, Body: body})
		if res.Status != http.StatusUnprocessableEntity && res.Status != http.StatusBadRequest {
			t.Errorf("%s: %d %s", name, res.Status, res.Body)
		}
		if c := sessionCookieOr(res, ""); c != "" {
			sc = c
		}
	}
	// Without sudo the creation is refused.
	if res := p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/client/account/api-keys", Cookie: p.Login(u), Body: map[string]any{"description": "x"}}); res.Code() != "sudo_required" {
		t.Fatalf("without sudo: %d %s", res.Status, res.Body)
	}

	// Deletion: 204 with the acting session's rotated cookie; the key ends.
	del := p.Do(paneltest.Request{Method: http.MethodDelete, Path: "/api/client/account/api-keys/" + k.ID, Cookie: sudoLogin(t, p, u)})
	if del.Status != http.StatusNoContent || sessionCookieOr(del, "") == "" {
		t.Fatalf("delete: %d %s", del.Status, del.Body)
	}
	if res := p.Do(paneltest.Request{Method: http.MethodGet, Path: "/api/client/servers", Headers: bearerHeader(k.Key)}); res.Status != http.StatusUnauthorized || res.Code() != "token_invalid" {
		t.Fatalf("deleted key: %d %s", res.Status, res.Body)
	}
	if res := p.Do(paneltest.Request{Method: http.MethodDelete, Path: "/api/client/account/api-keys/" + k.ID, Cookie: sessionCookieOr(del, "")}); res.Status != http.StatusForbidden && res.Status != http.StatusNotFound {
		t.Fatalf("second delete: %d %s", res.Status, res.Body)
	}
}

func sessionCookieOr(res paneltest.Response, def string) string {
	for _, c := range (&http.Response{Header: res.Header}).Cookies() {
		if c.Name == "__Host-halvo_session" {
			return c.Value
		}
	}
	return def
}

// rootMinus is the M1 grant model without one admin permission for
// everyone (the creator's admin permissions at creation, D17).
type rootMinus struct{ removed permissions.Permission }

func (g rootMinus) Grants(ctx context.Context, s authz.Subject, r authz.Resource) ([]permissions.Permission, error) {
	held, err := authz.M1Grants{}.Grants(ctx, s, r)
	return slices.DeleteFunc(held, func(p permissions.Permission) bool { return p == g.removed }), err
}

// SPEC-0009 D17, AC-10: application keys are created by holders of
// admin.api_keys.manage only, with scopes ⊆ the creator's admin
// permissions; the list needs admin.api_keys.read and shows the creator;
// a demoted creator demotes the key at its next request.
// AC: SPEC-0009 AC-10
func TestApplicationKeyRoutes(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{Grants: rootMinus{removed: permissions.AdminUsersManage}})
	root := p.CreateUser("approutesroot", true)
	plain := p.CreateUser("approutesplain", false)
	const path = "/api/application/api-keys"
	res := p.Do(paneltest.Request{Method: http.MethodPost, Path: path, Cookie: sudoLogin(t, p, root),
		Body: map[string]any{"description": "x", "scopes": []string{string(permissions.AdminUsersManage)}}})
	if res.Status != http.StatusForbidden || res.Code() != string(apierrors.Forbidden) {
		t.Fatalf("a scope the creator lacks: %d %s", res.Status, res.Body)
	}
	for name, scopes := range map[string]any{"none": nil, "server scope": []string{string(permissions.ServerFilesRead)}} {
		body := map[string]any{"description": "x"}
		if scopes != nil {
			body["scopes"] = scopes
		}
		if res := p.Do(paneltest.Request{Method: http.MethodPost, Path: path, Cookie: sudoLogin(t, p, root), Body: body}); res.Code() != "validation_failed" {
			t.Errorf("%s: %d %s", name, res.Status, res.Body)
		}
	}
	k := createKey(t, p, root, path, map[string]any{"description": "nodes", "scopes": []string{string(permissions.AdminNodesRead), string(permissions.AdminNodesManage)}})
	if k.Kind != "application" || k.CreatedBy == nil || *k.CreatedBy != root.ID || k.Scopes == nil || len(*k.Scopes) != 2 {
		t.Fatalf("application key %+v", k)
	}
	if res := p.Do(paneltest.Request{Method: http.MethodPost, Path: path, Cookie: sudoLogin(t, p, plain), Body: map[string]any{"description": "x", "scopes": []string{string(permissions.AdminNodesRead)}}}); res.Code() != string(apierrors.Forbidden) {
		t.Fatalf("a user without admin.api_keys.manage: %d %s", res.Status, res.Body)
	}
	if res := p.Do(paneltest.Request{Method: http.MethodGet, Path: path, Cookie: p.Login(plain)}); res.Code() != string(apierrors.Forbidden) {
		t.Fatalf("list without admin.api_keys.read: %d %s", res.Status, res.Body)
	}
	list := p.Do(paneltest.Request{Method: http.MethodGet, Path: path, Cookie: p.Login(root)})
	if list.Status != http.StatusOK || !strings.Contains(string(list.Body), `"created_by":"`+root.ID+`"`) || strings.Contains(string(list.Body), k.Key[16:40]) {
		t.Fatalf("list: %d %s", list.Status, list.Body)
	}
	// The key acts with its scopes on the application API (listNodes) and
	// is refused on the client API.
	if res := p.Do(paneltest.Request{Method: http.MethodGet, Path: "/api/application/nodes", Headers: bearerHeader(k.Key)}); res.Status != http.StatusOK {
		t.Fatalf("listNodes: %d %s", res.Status, res.Body)
	}
	if res := p.Do(paneltest.Request{Method: http.MethodGet, Path: "/api/client/servers", Headers: bearerHeader(k.Key)}); res.Code() != "api_key_not_allowed" {
		t.Fatalf("client API: %d %s", res.Status, res.Body)
	}
	if res := p.Do(paneltest.Request{Method: http.MethodGet, Path: "/api/application/users/" + root.ID, Headers: bearerHeader(k.Key)}); res.Status == http.StatusOK {
		t.Fatalf("a route outside the scopes: %d %s", res.Status, res.Body)
	}
	// Demoting the creator ends the key at its next request (the creator
	// lost admin.api_keys.manage, D20).
	if _, err := p.Pool.Exec(context.Background(), "UPDATE auth.users SET root_admin = false WHERE id = $1", root.ID); err != nil {
		t.Fatal(err)
	}
	if res := p.Do(paneltest.Request{Method: http.MethodGet, Path: "/api/application/nodes", Headers: bearerHeader(k.Key)}); res.Status != http.StatusUnauthorized || res.Code() != "token_invalid" {
		t.Fatalf("demoted creator: %d %s", res.Status, res.Body)
	}
}

// SPEC-0009 D16, D18, S-01: an account key's requests are decided by
// authz.Check with scopes ∩ the user's grants — the owner's key without
// scopes sees the server, a key without server.details.read does not, a
// stranger's key holds nothing, a root admin's account key acts with the
// root's server grants but never on the application API.
func TestAccountKeyScopesOnServerRoutes(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	root := p.CreateUser("scoperoot", true)
	owner := p.CreateUser("scopeowner", false)
	stranger := p.CreateUser("scopestranger", false)
	d := p.EnrollNode("scopes")
	d.MustHello(t)
	serverID, _ := p.CreateServer(p.Login(root), d.NodeID, owner.ID)
	const path = "/api/client/account/api-keys"
	get := func(key string) paneltest.Response {
		return p.Do(paneltest.Request{Method: http.MethodGet, Path: "/api/client/servers/" + serverID, Headers: bearerHeader(key)})
	}
	all := createKey(t, p, owner, path, map[string]any{"description": "all"})
	details := createKey(t, p, owner, path, map[string]any{"description": "details", "scopes": []string{string(permissions.ServerDetailsRead)}})
	files := createKey(t, p, owner, path, map[string]any{"description": "files", "scopes": []string{string(permissions.ServerFilesRead)}})
	foreign := createKey(t, p, stranger, path, map[string]any{"description": "foreign"})
	rootKey := createKey(t, p, root, path, map[string]any{"description": "root"})
	for name, c := range map[string]struct {
		key    string
		status int
	}{
		"owner, all": {all.Key, http.StatusOK}, "owner, details": {details.Key, http.StatusOK}, "owner, files only": {files.Key, http.StatusNotFound},
		"stranger": {foreign.Key, http.StatusNotFound}, "root": {rootKey.Key, http.StatusOK},
	} {
		if res := get(c.key); res.Status != c.status {
			t.Errorf("%s: %d %s, want %d", name, res.Status, res.Body, c.status)
		}
	}
	// The list filters by the same decision.
	for name, c := range map[string]struct {
		key     string
		visible bool
	}{"all": {all.Key, true}, "files only": {files.Key, false}, "stranger": {foreign.Key, false}} {
		res := p.Do(paneltest.Request{Method: http.MethodGet, Path: "/api/client/servers", Headers: bearerHeader(c.key)})
		if res.Status != http.StatusOK || strings.Contains(string(res.Body), serverID) != c.visible {
			t.Errorf("list %s: %d %s", name, res.Status, res.Body)
		}
	}
	if res := p.Do(paneltest.Request{Method: http.MethodGet, Path: "/api/application/nodes", Headers: bearerHeader(rootKey.Key)}); res.Code() != "api_key_not_allowed" {
		t.Fatalf("a root admin's account key on the application API: %d %s", res.Status, res.Body)
	}
}

// rv0084 finding 3 (D18): an attempted Bearer scheme is recognized in any
// case before its grammar is checked, so a malformed value — a tab or a
// comma after the scheme, no separator, an empty token, a token with
// spaces inside — is 401 token_invalid on a key route, with or without a
// session cookie, and 403 api_key_not_allowed on a human-only route; it
// never runs with the cookie's session. A Basic header still leaves the
// cookie path unchanged.
func TestAttackMalformedBearer(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	u := p.CreateUser("malformedbearer", false)
	cookie := p.Login(u)
	k := createKey(t, p, u, "/api/client/account/api-keys", map[string]any{"description": "malformed"})
	malformed := []string{
		"Bearer\tinvalid", "Bearer,invalid", "Bearer\t" + k.Key, "Bearer," + k.Key, "BEARER\t" + k.Key, "bearer," + k.Key,
		"Bearer" + k.Key, "Bearer", "Bearer   ", "Bearer " + k.Key + " extra", "Bearer " + k.Key + "\tx", "Bearer " + k.Key + ",x",
		" Bearer\t" + k.Key, "Bearer \t" + k.Key,
	}
	for _, header := range malformed {
		for _, c := range []string{"", cookie} {
			res := p.Do(paneltest.Request{Method: http.MethodGet, Path: "/api/client/servers", Cookie: c, Headers: map[string]string{"Authorization": header}})
			if res.Status != http.StatusUnauthorized || res.Code() != "token_invalid" {
				t.Errorf("%q (cookie %v) on a key route: %d %s", header, c != "", res.Status, res.Body)
			}
			// A class no key reaches and a human-only auth route refuse it
			// like every bearer.
			for _, req := range []paneltest.Request{
				{Method: http.MethodGet, Path: "/api/client/account/api-keys", Cookie: c},
				{Method: http.MethodGet, Path: "/api/client/auth/state", Cookie: c},
				{Method: http.MethodPost, Path: "/api/client/auth/login", Cookie: c, Body: map[string]string{"identifier": u.Username, "password": u.Password}},
			} {
				req.Headers = map[string]string{"Authorization": header}
				if res := p.Do(req); res.Status != http.StatusForbidden || res.Code() != "api_key_not_allowed" || len(res.Header.Values("Set-Cookie")) != 0 {
					t.Errorf("%q (cookie %v) on %s: %d %s", header, c != "", req.Path, res.Status, res.Body)
				}
			}
		}
	}
	// The well-formed key still works, with one or more spaces.
	for _, header := range []string{"Bearer " + k.Key, "bearer   " + k.Key, "  Bearer " + k.Key} {
		if res := p.Do(paneltest.Request{Method: http.MethodGet, Path: "/api/client/servers", Headers: map[string]string{"Authorization": header}}); res.Status != http.StatusOK {
			t.Errorf("%q: %d %s", header, res.Status, res.Body)
		}
	}
	// A Basic header (reverse proxy) is not a bearer; the cookie decides.
	for _, header := range []string{"Basic dXNlcjpwYXNz", "Basic\tdXNlcjpwYXNz", "Digest x"} {
		if res := p.Do(paneltest.Request{Method: http.MethodGet, Path: "/api/client/servers", Cookie: cookie, Headers: map[string]string{"Authorization": header}}); res.Status != http.StatusOK {
			t.Errorf("%q with a cookie: %d %s", header, res.Status, res.Body)
		}
	}
}

// rv0084 finding 2 (D17; SPEC-0010 D3, D30): an application key with only
// admin.settings.manage reaches listIdentityProviders, which needs the
// implied admin.settings.read; a key with an unrelated scope does not.
func TestApplicationKeyManageImpliesRead(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	root := p.CreateUser("implyroot", true)
	const path = "/api/application/api-keys"
	manage := createKey(t, p, root, path, map[string]any{"description": "manage", "scopes": []string{string(permissions.AdminSettingsManage)}})
	other := createKey(t, p, root, path, map[string]any{"description": "other", "scopes": []string{string(permissions.AdminNodesManage)}})
	if res := p.Do(paneltest.Request{Method: http.MethodGet, Path: "/api/application/identity-providers", Headers: bearerHeader(manage.Key)}); res.Status != http.StatusOK {
		t.Fatalf("manage-only key on a read route: %d %s", res.Status, res.Body)
	}
	if res := p.Do(paneltest.Request{Method: http.MethodGet, Path: "/api/application/identity-providers", Headers: bearerHeader(other.Key)}); res.Status != http.StatusForbidden || res.Code() != "forbidden" {
		t.Fatalf("an unrelated scope: %d %s", res.Status, res.Body)
	}
}
