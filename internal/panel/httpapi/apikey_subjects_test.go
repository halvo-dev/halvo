package httpapi_test

import (
	"context"
	"net/http"
	"regexp"
	"strings"
	"testing"

	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/shared/ids"
)

var pathParam = regexp.MustCompile(`\{([a-z_]+)\}`)

// accountKey creates an account API key of u and returns its ID and the
// bearer header.
func accountKey(t *testing.T, p *paneltest.Panel, u paneltest.User) (string, map[string]string) {
	t.Helper()
	res := p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/client/account/api-keys", Cookie: p.SudoLogin(u),
		Body: map[string]any{"description": "subjects"}})
	if res.Status != http.StatusCreated {
		t.Fatalf("create key: %d %s", res.Status, res.Body)
	}
	var out struct {
		ID  string `json:"id"`
		Key string `json:"key"`
	}
	res.JSON(t, &out)
	return out.ID, map[string]string{"Authorization": "Bearer " + out.Key}
}

// SPEC-0009 AC-13 (D18, D41, S-01): an account key reaches every client
// handler: no client operation answers an account key of the server's
// owner with unauthorized, token_invalid or api_key_not_allowed (the
// handlers that needed a session — console and files tokens, SFTP details,
// backup downloads — take the key now). Data-path tokens are issued on the
// key through auth.LockForIssueKey: after the key's deletion it is refused,
// a key of another user sees a not-found server, and a change through a
// key records actor_kind api_key with the key's ID.
// AC: SPEC-0009 AC-13
func TestAccountKeySubjects(t *testing.T) {
	parallelPanelTest(t)
	p := paneltest.New(t, paneltest.Options{})
	ctx := context.Background()
	root := p.CreateUser("root", true)
	owner := p.CreateUser("owner", false)
	stranger := p.CreateUser("stranger", false)
	d := p.EnrollNode("keys")
	d.MustHello(t)
	srv, _ := p.CreateServer(p.Login(root), d.NodeID, owner.ID)
	if _, err := p.Pool.Exec(ctx, `UPDATE servers.servers SET provisioning = 'ready', runtime_state = 'offline' WHERE id = $1`, srv); err != nil {
		t.Fatal(err)
	}
	keyID, bearer := accountKey(t, p, owner)

	for _, r := range permissions.Rules() {
		class, ok := permissions.OperationClass(r.OperationID)
		if !ok || class != permissions.ClassClient || !r.Authenticated {
			continue
		}
		path := pathParam.ReplaceAllStringFunc(r.Path, func(m string) string {
			switch m {
			case "{server_id}":
				return srv
			case "{user_id}":
				return owner.ID
			}
			return ids.New(ids.Backup)
		})
		req := paneltest.Request{Method: r.Method, Path: path, Headers: bearer}
		if r.Method != http.MethodGet && r.Method != http.MethodDelete {
			req.Body = map[string]any{}
		}
		res := p.Do(req)
		if res.Status == http.StatusUnauthorized || res.Code() == string(apierrors.ApiKeyNotAllowed) || res.Code() == string(apierrors.TokenInvalid) {
			t.Errorf("%s %s with an account key: %d %s", r.Method, r.Path, res.Status, res.Body)
		}
	}

	files := func(h map[string]string) paneltest.Response {
		return p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/client/servers/" + srv + "/files-token", Headers: h, Body: map[string]string{"access": "read"}})
	}
	for name, res := range map[string]paneltest.Response{
		"files token":   files(bearer),
		"console token": p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/client/servers/" + srv + "/console-token", Headers: bearer}),
		"sftp details":  p.Do(paneltest.Request{Method: http.MethodGet, Path: "/api/client/servers/" + srv + "/sftp", Headers: bearer}),
	} {
		if res.Status != http.StatusOK {
			t.Fatalf("%s with an account key: %d %s", name, res.Status, res.Body)
		}
	}
	sftp := p.Do(paneltest.Request{Method: http.MethodGet, Path: "/api/client/servers/" + srv + "/sftp", Headers: bearer})
	var details struct {
		Username string `json:"username"`
	}
	sftp.JSON(t, &details)
	if details.Username != "owner."+srv {
		t.Fatalf("sftp username %q", details.Username)
	}

	_, other := accountKey(t, p, stranger)
	if res := files(other); res.Status != http.StatusNotFound {
		t.Fatalf("a stranger's key: %d %s", res.Status, res.Body)
	}

	rename := p.Do(paneltest.Request{Method: http.MethodPatch, Path: "/api/client/servers/" + srv + "/settings", Headers: bearer, Body: map[string]string{"name": "renamed by key"}})
	if rename.Status != http.StatusOK {
		t.Fatalf("rename with a key: %d %s", rename.Status, rename.Body)
	}
	var kind, actor string
	if err := p.Pool.QueryRow(ctx, `SELECT actor_kind, actor_id FROM activity.events WHERE event = 'server:settings.rename' ORDER BY id DESC LIMIT 1`).Scan(&kind, &actor); err != nil {
		t.Fatal(err)
	}
	if kind != "api_key" || actor != keyID {
		t.Fatalf("rename actor %s %s, want api_key %s", kind, actor, keyID)
	}

	del := p.Do(paneltest.Request{Method: http.MethodDelete, Path: "/api/client/account/api-keys/" + keyID, Cookie: p.SudoLogin(owner)})
	if del.Status != http.StatusNoContent {
		t.Fatalf("delete key: %d %s", del.Status, del.Body)
	}
	if res := files(bearer); res.Status != http.StatusUnauthorized || !strings.Contains(string(res.Body), "token_invalid") {
		t.Fatalf("files token after the key's deletion: %d %s", res.Status, res.Body)
	}
}
