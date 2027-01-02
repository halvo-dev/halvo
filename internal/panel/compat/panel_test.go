package compat_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/halvo/halvo/gen/compat"
	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/auth"
	"github.com/halvo/halvo/internal/panel/compat/core"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/shared/ids"
)

// The compatible API through a whole panel, with keys of its own API
// (SPEC-0016, T-A06).

const (
	accountKeys     = "/api/client/account/api-keys"
	applicationKeys = "/api/application/api-keys"
)

// panel is a panel with one signed-in root admin.
type panel struct {
	*paneltest.Panel
	t      *testing.T
	root   paneltest.User
	cookie string
}

func newPanel(t *testing.T, o paneltest.Options) *panel {
	t.Helper()
	t.Parallel()
	p := &panel{Panel: paneltest.New(t, o), t: t}
	p.App.Auth.SetKeyRates(func(context.Context) (auth.KeyRates, error) { return auth.KeyRates{Client: 1e6, Application: 1e6}, nil })
	p.root = p.CreateUser("root", true)
	p.cookie = p.SudoLogin(p.root)
	return p
}

// as sends a request in the session of the root admin, whose cookie rotates.
func (p *panel) as(method, path string, body any) paneltest.Response {
	p.t.Helper()
	res := p.Do(paneltest.Request{Method: method, Path: path, Cookie: p.cookie, Body: body})
	for _, c := range (&http.Response{Header: res.Header}).Cookies() {
		if c.Name == "__Host-halvo_session" && c.Value != "" {
			p.cookie = c.Value
		}
	}
	return res
}

type key struct {
	ID, Secret string
	Dialect    compat.Dialect
}

// key creates a key through the native API: an account key without scopes, an
// application key with them.
func (p *panel) key(format string, scopes ...permissions.Permission) key {
	p.t.Helper()
	path, body := accountKeys, map[string]any{"description": "compat", "format": format}
	if len(scopes) > 0 {
		path, body["scopes"] = applicationKeys, scopes
	}
	res := p.as(http.MethodPost, path, body)
	var created struct{ ID, Key string }
	res.JSON(p.t, &created)
	if res.Status != http.StatusCreated {
		p.t.Fatalf("create key: %d %s", res.Status, res.Body)
	}
	k := key{ID: created.ID, Secret: created.Key, Dialect: compat.Pterodactyl}
	if format == "pelican" {
		k.Dialect = compat.Pelican
	}
	return k
}

// keys creates one key of each kind and dialect.
func (p *panel) keys() map[string]key {
	p.t.Helper()
	return map[string]key{
		"ptlc": p.key("pterodactyl"), "ptla": p.key("pterodactyl", permissions.AdminNodesRead),
		"pacc": p.key("pelican"), "papp": p.key("pelican", permissions.AdminNodesRead),
	}
}

func (p *panel) set(values map[string]any) {
	p.t.Helper()
	if res := p.as(http.MethodPatch, "/api/application/settings", map[string]any{"values": values}); res.Status != http.StatusOK {
		p.t.Fatalf("settings: %d %s", res.Status, res.Body)
	}
}

func bearer(k key) map[string]string { return map[string]string{"Authorization": "Bearer " + k.Secret} }

// failure is the one error of a compatible answer; ok is false for an answer
// in another shape.
type failure struct {
	Code, Status, Detail string
	Meta                 struct {
		Halvo string `json:"halvo_code"`
	}
}

func failureOf(res paneltest.Response) (failure, bool) {
	var body struct{ Errors []failure }
	if res.Header.Get("Content-Type") != "application/json" || json.Unmarshal(res.Body, &body) != nil || len(body.Errors) == 0 ||
		body.Errors[0].Meta.Halvo == "" || body.Errors[0].Code == "" {
		return failure{}, false
	}
	return body.Errors[0], true
}

// answered reports whether the compatible API has answered: with its form of a
// failure, or with an object that names its kind.
func answered(res paneltest.Response) bool {
	var body struct{ Object string }
	_, failed := failureOf(res)
	return failed || res.Status == http.StatusOK && json.Unmarshal(res.Body, &body) == nil && body.Object != ""
}

var pathParam = regexp.MustCompile(`\{([a-z_]+)\}`)

// Every native operation, called with a compatible key in the header, is
// answered in the dialect of that key and does nothing; a key as the session
// cookie is no session. That holds while the API is switched off too, for
// the requests that hand out the tokens of the console and of the files, and
// for a session cookie next to the key.
//
// Task: TASK-0527 AC-01, negative case 1 (T-A06)
// AC: SPEC-0016 AC-17
func TestAttackCompatKeyOpensNoNativeOperation(t *testing.T) {
	p := newPanel(t, paneltest.Options{})
	d := p.EnrollNode("native")
	d.MustHello(t)
	server, _ := p.CreateServer(p.cookie, d.NodeID, p.root.ID)
	if _, err := p.Pool.Exec(t.Context(), "UPDATE servers.servers SET provisioning = 'ready', runtime_state = 'running' WHERE id = $1", server); err != nil {
		t.Fatal(err)
	}
	keys := p.keys()
	path := func(rule permissions.Rule) string {
		return pathParam.ReplaceAllStringFunc(rule.Path, func(name string) string {
			switch name {
			case "{server_id}":
				return server
			case "{node_id}":
				return d.NodeID
			case "{user_id}":
				return p.root.ID
			}
			return ids.New(ids.Backup)
		})
	}
	tokens := []string{"console-token", "console-log-token", "files-token", "install-log-token"}
	// The same requests work in a session, so it is the key that is refused.
	for _, token := range tokens {
		if res := p.as(http.MethodPost, "/api/client/servers/"+server+"/"+token, map[string]any{}); res.Status == http.StatusUnauthorized || res.Status == http.StatusNotFound {
			t.Fatalf("%s in a session: %d %s", token, res.Status, res.Body)
		}
	}
	dump := func() string {
		var out string
		if err := p.Pool.QueryRow(t.Context(), `SELECT concat_ws('/', (SELECT string_agg(s::text, '|' ORDER BY s.id) FROM servers.servers s),
			(SELECT string_agg(n.id || n.name, '|' ORDER BY n.id) FROM infra.nodes n), (SELECT count(*) FROM auth.users),
			(SELECT count(*) FROM auth.api_keys), (SELECT count(*) FROM servers.commands), (SELECT count(*) FROM activity.events))`).Scan(&out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	for _, enabled := range []bool{true, false} {
		p.set(map[string]any{"compat.enabled": enabled})
		before := dump()
		for name, k := range keys {
			for _, rule := range permissions.Rules() {
				request := paneltest.Request{Method: rule.Method, Path: path(rule)}
				if rule.Method != http.MethodGet {
					request.Body = map[string]any{}
				}
				for _, cookie := range []string{"", p.cookie} {
					request.Headers, request.Cookie = bearer(k), cookie
					res := p.Do(request)
					f, _ := failureOf(res)
					compatible := answered(res)
					switch {
					case !core.Covers(rule.Path):
						if compatible || rule.Authenticated && res.Status != http.StatusUnauthorized && res.Status != http.StatusForbidden && res.Status != http.StatusBadRequest {
							t.Errorf("%s with %s: %d %s", rule.OperationID, name, res.Status, res.Body)
						}
					case !compatible:
						t.Errorf("%s with %s was not answered by the compatible API: %d %s", rule.OperationID, name, res.Status, res.Body)
					case !enabled && (res.Status != http.StatusUnauthorized || f.Code != "AuthenticationException"):
						t.Errorf("%s with %s while switched off: %d %s", rule.OperationID, name, res.Status, res.Body)
					}
				}
				if !rule.Authenticated {
					continue
				}
				request.Headers, request.Cookie = nil, k.Secret
				if res := p.Do(request); res.Status != http.StatusUnauthorized || res.Code() != "unauthorized" {
					t.Errorf("%s with %s as the cookie: %d %s", rule.OperationID, name, res.Status, res.Body)
				}
			}
			for _, token := range tokens {
				res := p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/client/servers/" + server + "/" + token, Headers: bearer(k), Body: map[string]any{}})
				if f, ok := failureOf(res); !ok || strings.Contains(string(res.Body), "ey") && strings.Contains(string(res.Body), `"token"`) ||
					enabled && f.Code != "NotFoundHttpException" {
					t.Errorf("%s with %s: %d %s", token, name, res.Status, res.Body)
				}
			}
			if strings.Contains(p.Logs.String(), k.Secret[16:]) {
				t.Fatalf("a log line holds the secret of %s", name)
			}
		}
		if after := dump(); after != before {
			t.Fatalf("a native operation ran:\n%s\n%s", before, after)
		}
	}
}

// Every native operation without a compatible key is answered by the native
// API, also where a route of the inventory has the same method and path.
//
// Task: TASK-0527 AC-01
// AC: SPEC-0016 AC-17
func TestNativeOperationsAnswerNatively(t *testing.T) {
	p := newPanel(t, paneltest.Options{})
	shared := 0
	for _, rule := range permissions.Rules() {
		if !core.Covers(rule.Path) {
			continue
		}
		for _, r := range compat.Routes() {
			if r.Method == rule.Method && pathParam.ReplaceAllString(r.Path, "{}") == pathParam.ReplaceAllString(rule.Path, "{}") {
				shared++
				break
			}
		}
		request := paneltest.Request{Method: rule.Method, Path: pathParam.ReplaceAllString(rule.Path, "x")}
		if rule.Method != http.MethodGet {
			request.Body = map[string]any{}
		}
		for name, headers := range map[string]map[string]string{
			"no key":                  nil,
			"account key":             {"Authorization": "Bearer halvo_k_" + strings.Repeat("a", 40)},
			"application key":         {"Authorization": "Bearer halvo_a_" + strings.Repeat("a", 40)},
			"compat key in the query": nil,
		} {
			if request.Headers = headers; name == "compat key in the query" {
				request.Path += "?token=ptlc_" + strings.Repeat("a", 43)
			}
			res := p.Do(request)
			if answered(res) {
				t.Errorf("%s with %s was answered by the compatible API: %d %s", rule.OperationID, name, res.Status, res.Body)
			}
			if rule.Authenticated && (res.Header.Get("Content-Type") != "application/problem+json" || res.Status != http.StatusUnauthorized && res.Status != http.StatusForbidden) {
				t.Errorf("%s with %s: %d %s", rule.OperationID, name, res.Status, res.Body)
			}
		}
	}
	if shared < 20 {
		t.Fatalf("only %d native operations share method and path with a compatible route", shared)
	}
}

// The links of integrations into the web interface lead a visitor without a
// session to the login (D36), as long as the API is switched on. Halvo's own
// pages stay as they are, and the bridge is closed.
//
// Task: TASK-0527 AC-01, TASK-0530 AC-04
func TestPathsOutsideOfTheAPI(t *testing.T) {
	p := newPanel(t, paneltest.Options{})
	p.HTTP.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	home := p.Do(paneltest.Request{Method: http.MethodGet, Path: "/"})
	page := func(when, path string) {
		t.Helper()
		if res := p.Do(paneltest.Request{Method: http.MethodGet, Path: path}); res.Status != home.Status || string(res.Body) != string(home.Body) {
			t.Errorf("%s %s: %d, want the page of the web interface", when, path, res.Status)
		}
	}
	links := []string{"/server/1a2b3c4d", "/server/1a2b3c4d/files", "/admin/servers/view/1", "/admin/servers/1/edit", "/admin/users/view/1"}
	for _, path := range links {
		res := p.Do(paneltest.Request{Method: http.MethodGet, Path: path})
		if to := res.Header.Get("Location"); res.Status != http.StatusFound || to != "/login?next="+url.QueryEscape(path) {
			t.Errorf("%s: %d to %q, want the login", path, res.Status, to)
		}
	}
	page("the own path", "/admin/servers/"+ids.New(ids.Server))
	p.exec("INSERT INTO platform.settings (key, value, updated_at) VALUES ('compat.enabled', 'false', now())")
	for _, path := range links {
		page("switched off", path)
	}
	p.exec("DELETE FROM platform.settings WHERE key = 'compat.enabled'")
	if res := p.Do(paneltest.Request{Method: http.MethodGet, Path: "/compat/ws/x"}); res.Status != http.StatusNotFound {
		t.Errorf("bridge: %d %s", res.Status, res.Body)
	}
}

// The whole panel answers the routes of users, servers, roles and webhooks
// with a key of its own: the lists, 404 for what is not there, and a new user
// whose session ends with the password that a key sets.
//
// Task: TASK-0528 AC-02 to AC-04 (S-03)
func TestApplicationKeyOfThePanel(t *testing.T) {
	p := newPanel(t, paneltest.Options{})
	for _, k := range []key{
		p.key("pterodactyl", permissions.AdminUsersManage, permissions.AdminServersRead),
		p.key("pelican", permissions.AdminUsersManage, permissions.AdminServersRead, permissions.AdminRolesRead, permissions.AdminWebhooksRead),
	} {
		name := k.Dialect.String()
		lists := map[string]string{"/users": "/4711", "/servers": "/4711"}
		if k.Dialect == compat.Pelican {
			lists["/roles"], lists["/webhooks"] = "/4711", "/4711"
		}
		for list, one := range lists {
			if status, detail := p.get(k, "/api/application"+list); status != http.StatusOK {
				t.Errorf("%s %s: %d %s", name, list, status, detail)
			}
			if status, detail := p.get(k, "/api/application"+list+one); status != http.StatusNotFound {
				t.Errorf("%s %s%s: %d %s", name, list, one, status, detail)
			}
		}
		if status, _ := p.get(k, "/api/application/plugins"); k.Dialect == compat.Pelican && status != http.StatusNotImplemented {
			t.Errorf("plugins: %d", status)
		}

		send := func(method, path string, fields map[string]any, want int) (number int) {
			t.Helper()
			r := paneltest.Request{Method: method, Path: "/api/application" + path, Headers: bearer(k)}
			if fields != nil {
				r.Body = fields
			}
			res := p.Do(r)
			if res.Status != want {
				t.Fatalf("%s %s %s: %d %s", name, method, path, res.Status, res.Body)
			}
			var body struct{ Attributes struct{ ID int } }
			if len(res.Body) > 0 {
				res.JSON(t, &body)
			}
			return body.Attributes.ID
		}
		user := map[string]any{"username": name, "email": name + "@example.com", "first_name": "F", "last_name": "L", "password": "The first password of " + name}
		path := "/users/" + strconv.Itoa(send(http.MethodPost, "/users", user, http.StatusCreated))
		cookie := p.Login(paneltest.User{Username: name, Password: "The first password of " + name})
		account := func() int {
			return p.Do(paneltest.Request{Method: http.MethodGet, Path: "/api/client/account", Cookie: cookie}).Status
		}
		if status := account(); status != http.StatusOK {
			t.Fatalf("%s: the new user's session: %d", name, status)
		}
		user["password"] = "Another password of " + name
		send(http.MethodPatch, path, user, http.StatusOK)
		if status := account(); status != http.StatusUnauthorized {
			t.Errorf("%s: the session after a new password: %d", name, status)
		}
		send(http.MethodDelete, path, nil, http.StatusNoContent)
		send(http.MethodGet, path, nil, http.StatusNotFound)
		var events int
		if err := p.Pool.QueryRow(t.Context(), `SELECT count(*) FROM activity.events WHERE actor_id = $1`, k.ID).Scan(&events); err != nil || events < 3 {
			t.Errorf("%s: %d events of the key, %v", name, events, err)
		}
	}
}
