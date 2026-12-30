package http_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/halvo/halvo/gen/compat"
	apierrors "github.com/halvo/halvo/gen/errors"
	openapi "github.com/halvo/halvo/gen/openapi"
	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/auth"
	authhttp "github.com/halvo/halvo/internal/panel/auth/http"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/paneltest"
)

// SPEC-0016 D5 to D7 (TASK-0614): the key routes with the formats of other
// panels, and that such a key opens nothing on the native API (T-A06).

const (
	accountKeysPath     = "/api/client/account/api-keys"
	applicationKeysPath = "/api/application/api-keys"
)

var compatKeyPattern = regexp.MustCompile(`^(ptlc|ptla|pacc|papp)_[A-Za-z0-9]{43}$`)

// compatKeyRoutes are the routes, the formats and the prefix of the key.
var compatKeyRoutes = []struct{ path, format, prefix string }{
	{accountKeysPath, "pterodactyl", "ptlc_"},
	{accountKeysPath, "pelican", "pacc_"},
	{applicationKeysPath, "pterodactyl", "ptla_"},
	{applicationKeysPath, "pelican", "papp_"},
}

// keyMaker creates keys in one session, whose cookie rotates.
type keyMaker struct {
	p      *paneltest.Panel
	cookie string
}

func (m *keyMaker) create(path string, body map[string]any) paneltest.Response {
	res := m.p.Do(paneltest.Request{Method: http.MethodPost, Path: path, Cookie: m.cookie, Body: body})
	m.cookie = sessionCookieOr(res, m.cookie)
	return res
}

func compatKeyBody(path, format string) map[string]any {
	body := map[string]any{"description": "in the format " + format, "format": format}
	if path == applicationKeysPath {
		body["scopes"] = []string{string(permissions.AdminNodesRead)}
	}
	return body
}

// Task: TASK-0614 AC-01 AC-02
func TestCompatKeyRoutes(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	root := p.CreateUser("compatroutes", true)
	m := &keyMaker{p, sudoLogin(t, p, root)}
	created := map[string]openapi.ApiKeyCreated{}
	for _, c := range compatKeyRoutes {
		res := m.create(c.path, compatKeyBody(c.path, c.format))
		var k openapi.ApiKeyCreated
		if res.Status != http.StatusCreated || res.Header.Get("Cache-Control") != "no-store" {
			t.Fatalf("%s %s: %d %s", c.path, c.format, res.Status, res.Body)
		}
		res.JSON(t, &k)
		if k.Key == nil || !compatKeyPattern.MatchString(*k.Key) || !strings.HasPrefix(*k.Key, c.prefix) || k.Format == nil || string(*k.Format) != c.format ||
			k.Identifier == nil || *k.Identifier != (*k.Key)[:16] || k.Prefix != (*k.Key)[5:13] {
			t.Fatalf("%s %s: created %s", c.path, c.format, res.Body)
		}
		created[c.prefix] = k
	}
	// format omitted and format halvo are the native key of today.
	for _, body := range []map[string]any{{"description": "native"}, {"description": "native", "format": "halvo"}} {
		res := m.create(accountKeysPath, body)
		var k openapi.ApiKeyCreated
		res.JSON(t, &k)
		if res.Status != http.StatusCreated || k.Key == nil || !keyPattern.MatchString(*k.Key) || k.Format == nil || *k.Format != openapi.ApiKeyFormatHalvo ||
			k.Identifier == nil || *k.Identifier != (*k.Key)[:16] || k.Prefix != (*k.Key)[8:16] {
			t.Fatalf("%v: %d %s", body, res.Status, res.Body)
		}
	}

	var export openapi.AccountExport
	res := p.Do(paneltest.Request{Method: http.MethodGet, Path: "/api/client/account/export", Cookie: m.cookie})
	if res.Status != http.StatusOK {
		t.Fatalf("export: %d %s", res.Status, res.Body)
	}
	res.JSON(t, &export)
	bodies := string(res.Body)
	keys := map[string]openapi.ApiKey{}
	for _, k := range export.ApiKeys {
		keys["export "+k.Id] = k
	}
	for _, path := range []string{accountKeysPath, applicationKeysPath} {
		res := p.Do(paneltest.Request{Method: http.MethodGet, Path: path, Cookie: m.cookie})
		if res.Status != http.StatusOK {
			t.Fatalf("list %s: %d %s", path, res.Status, res.Body)
		}
		var list openapi.ApiKeyList
		res.JSON(t, &list)
		bodies += string(res.Body)
		for _, k := range list.Data {
			keys["list "+k.Id] = k
			if k.Format == nil || k.Identifier == nil {
				t.Errorf("%s lists %s without format or identifier", path, k.Id)
			}
		}
	}
	for prefix, k := range created {
		for _, from := range []string{"list ", "export "} {
			if from == "export " && k.Kind == openapi.ApiKeyCreatedKindApplication {
				continue // the export holds only what belongs to the account
			}
			got, ok := keys[from+k.Id]
			if !ok || got.Format == nil || *got.Format != *k.Format || got.Identifier == nil || *got.Identifier != *k.Identifier || got.Prefix != k.Prefix {
				t.Errorf("%s%s: %+v, want format %s and identifier %s", from, prefix, got, *k.Format, *k.Identifier)
			}
		}
		if secretPart := (*k.Key)[16:]; strings.Contains(bodies, secretPart) || strings.Contains(p.Logs.String(), secretPart) {
			t.Errorf("a list, the export or a log line holds the secret of %s", prefix)
		}
	}
}

// Task: TASK-0614 AC-02 AC-03
func TestAttackCompatKeyCreation(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	root := p.CreateUser("compatcreate", true)
	m := &keyMaker{p, sudoLogin(t, p, root)}
	native := createKey(t, p, root, accountKeysPath, map[string]any{"description": "native"})
	plain := p.Login(root)
	for _, c := range compatKeyRoutes {
		body := compatKeyBody(c.path, c.format)
		if res := p.Do(paneltest.Request{Method: http.MethodPost, Path: c.path, Cookie: plain, Body: body}); res.Status != http.StatusForbidden || res.Code() != "sudo_required" {
			t.Errorf("%s without sudo mode: %d %s", c.prefix, res.Status, res.Body)
		}
		if res := p.Do(paneltest.Request{Method: http.MethodPost, Path: c.path, Headers: bearerHeader(native.Key), Body: body}); res.Status != http.StatusForbidden || res.Code() != "api_key_not_allowed" {
			t.Errorf("%s with a key: %d %s", c.prefix, res.Status, res.Body)
		}
	}
	for _, format := range []any{"", "wings", "Pelican", " pelican", "pelican\x00", nil, 1, true, []string{"pelican"}, map[string]any{}} {
		for _, path := range []string{accountKeysPath, applicationKeysPath} {
			body := compatKeyBody(path, "")
			body["format"] = format
			res := m.create(path, body)
			var problem struct {
				Errors []struct {
					Pointer string `json:"pointer"`
				} `json:"errors"`
			}
			res.JSON(t, &problem)
			if res.Status != http.StatusUnprocessableEntity || res.Code() != "validation_failed" || len(problem.Errors) != 1 || problem.Errors[0].Pointer != "/format" {
				t.Errorf("%s with the format %#v: %d %s", path, format, res.Status, res.Body)
			}
		}
	}
	if res := m.create(accountKeysPath, map[string]any{"description": "x", "format": "pelican", "identifier": "pacc_aaaaaaaaaaa"}); res.Status != http.StatusUnprocessableEntity {
		t.Errorf("a chosen identifier: %d %s", res.Status, res.Body)
	}
	// Not even root gives such a key a permission that no resource of the panel
	// gives, or the databases of servers without the servers.
	for _, c := range []struct {
		format string
		scopes []string
	}{
		{"pelican", []string{"admin.users.read", "admin.settings.manage"}},
		{"pterodactyl", []string{"admin.users.read", "admin.roles.read"}},
		{"pterodactyl", []string{"admin.users.read", "admin.servers.databases"}},
	} {
		res := m.create(applicationKeysPath, map[string]any{"description": "x", "format": c.format, "scopes": c.scopes})
		if res.Status != http.StatusUnprocessableEntity || res.Code() != "validation_failed" || !strings.Contains(string(res.Body), `"/scopes/1"`) {
			t.Errorf("%s with %v: %d %s", c.format, c.scopes, res.Status, res.Body)
		}
	}
	var n int
	if err := p.Pool.QueryRow(t.Context(), "SELECT count(*) FROM auth.api_keys").Scan(&n); err != nil || n != 1 {
		t.Fatalf("%d keys, want only the native one (%v)", n, err)
	}
}

// A key in another format is refused by the native authentication like a key
// that never existed: same status, code and text, and nothing of it is echoed
// or logged. The dispatcher of the compatible API answers such a key before
// (TASK-0527), so the test calls the handlers themselves; the way through the
// whole panel is TestAttackCompatKeyOpensNoNativeOperation of that task.
//
// Task: TASK-0614 negative cases 1 and 3 (T-A06)
func TestAttackCompatKeyOnNativeAPI(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	root := p.CreateUser("compatnative", true)
	m := &keyMaker{p, sudoLogin(t, p, root)}
	mux := http.NewServeMux()
	native := authhttp.New(p.App.Auth, p.Logger).WithAuthorizer(p.App.Authz).RequireSession(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		t.Errorf("%s was reached", r.URL.Path)
	}))
	for _, pattern := range []string{"/api/client/servers", "/api/client/servers/{server_id}", "/api/application/nodes", "/api/application/users", accountKeysPath} {
		mux.Handle("GET "+pattern, native)
	}
	do := func(path, key string) paneltest.Response {
		r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, path, nil)
		r.Header.Set("Authorization", "Bearer "+key)
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		return paneltest.Response{Status: w.Code, Header: w.Header(), Body: w.Body.Bytes()}
	}
	answer := func(res paneltest.Response) string {
		var body map[string]any
		res.JSON(t, &body)
		delete(body, "request_id")
		delete(body, "instance")
		out, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		return string(out)
	}
	paths := []string{"/api/client/servers", "/api/client/servers/srv_00000000000000000000000000", "/api/application/nodes", "/api/application/users"}
	unknown := map[string]string{}
	for _, path := range paths {
		unknown[path] = answer(do(path, "halvo_k_"+strings.Repeat("a", 40)))
	}
	for _, c := range compatKeyRoutes {
		var k openapi.ApiKeyCreated
		m.create(c.path, compatKeyBody(c.path, c.format)).JSON(t, &k)
		for _, path := range paths {
			res := do(path, *k.Key)
			if res.Status != http.StatusUnauthorized || res.Code() != string(apierrors.TokenInvalid) || answer(res) != unknown[path] {
				t.Errorf("%s on %s: %d %s, want the answer to an unknown key %s", c.prefix, path, res.Status, res.Body, unknown[path])
			}
			if strings.Contains(string(res.Body), *k.Identifier) {
				t.Errorf("%s echoed the key", path)
			}
		}
		// A class that no key reaches refuses it before reading it.
		if res := do(accountKeysPath, *k.Key); res.Status != http.StatusForbidden || res.Code() != "api_key_not_allowed" {
			t.Errorf("%s on the key list: %d %s", c.prefix, res.Status, res.Body)
		}
		if strings.Contains(p.Logs.String(), (*k.Key)[16:]) {
			t.Fatalf("a log line holds the secret of %s", c.prefix)
		}
		var used bool
		if err := p.Pool.QueryRow(t.Context(), "SELECT last_used_at IS NOT NULL FROM auth.api_keys WHERE id = $1", k.Id).Scan(&used); err != nil || used {
			t.Errorf("%s counts as used on the native API (%v)", c.prefix, err)
		}
	}
}

// switchedGrants is the M1 grant model without the permissions that a test
// takes away while the panel runs.
type switchedGrants struct {
	removed atomic.Pointer[permissions.Permission]
}

func (g *switchedGrants) Grants(ctx context.Context, s authz.Subject, r authz.Resource) ([]permissions.Permission, error) {
	if p := g.removed.Load(); p != nil {
		return rootMinus{removed: *p}.Grants(ctx, s, r)
	}
	return authz.M1Grants{}.Grants(ctx, s, r)
}

// Per row of the resource matrix: the key stores exactly the native scopes of
// its level, write with read, and a creator who lacks one of them gets 403 and
// no key.
//
// Task: TASK-0614 AC-04
func TestAttackCompatKeyMatrixRows(t *testing.T) {
	g := &switchedGrants{}
	p := paneltest.New(t, paneltest.Options{Grants: g})
	root := p.CreateUser("compatmatrix", true)
	m := &keyMaker{p, sudoLogin(t, p, root)}
	stored := func() [][]string {
		rows, err := p.Pool.Query(t.Context(), "DELETE FROM auth.api_keys RETURNING scopes")
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var out [][]string
		for rows.Next() {
			var scopes []string
			if err := rows.Scan(&scopes); err != nil {
				t.Fatal(err)
			}
			out = append(out, scopes)
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		return out
	}
	tested := 0
	for _, r := range compat.Resources() {
		for format, name := range map[auth.KeyFormat]string{auth.FormatPterodactyl: strings.Join(r.Pterodactyl, "+"), auth.FormatPelican: r.Pelican} {
			if name == "" {
				continue
			}
			levels := map[string][]permissions.Permission{"read and write": slices.Concat(r.Needs, r.Read, r.Write)}
			if len(r.Read) > 0 {
				levels["read"] = r.Read
			}
			for level, scopes := range levels {
				tested++
				want := make([]string, len(scopes))
				for i, s := range scopes {
					want[i] = string(s)
				}
				body := map[string]any{"description": name, "format": string(format), "scopes": want}
				if res := m.create(applicationKeysPath, body); res.Status != http.StatusCreated {
					t.Fatalf("%s %s %s: %d %s", format, name, level, res.Status, res.Body)
				}
				if got := stored(); len(got) != 1 || !slices.Equal(got[0], want) {
					t.Errorf("%s %s %s stored %v, want %v", format, name, level, got, want)
				}
				for _, s := range scopes {
					g.removed.Store(&s)
					res := m.create(applicationKeysPath, body)
					g.removed.Store(nil)
					if res.Status != http.StatusForbidden || res.Code() != string(apierrors.Forbidden) {
						t.Errorf("%s %s %s without %s: %d %s", format, name, level, s, res.Status, res.Body)
					}
					if got := stored(); len(got) != 0 {
						t.Errorf("%s %s %s without %s stored %v", format, name, level, s, got)
					}
				}
			}
		}
	}
	if tested != 30 { // 16 resources in two levels, but server databases only in one
		t.Fatalf("%d levels tested", tested)
	}
}
