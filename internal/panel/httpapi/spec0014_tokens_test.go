package httpapi_test

import (
	"context"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/platform/hook"
	"github.com/halvo/halvo/internal/shared/tokens"
)

// tokenWorld is a server on node a, a second node b and helpers for node-
// scoped admin roles (SPEC-0014 D36, D60, D66; TASK-0136).
type tokenWorld struct {
	t        *testing.T
	p        *paneltest.Panel
	root     paneltest.User
	owner    paneltest.User
	a, b     *paneltest.Daemon
	serverID string
	verifier *tokens.DataPathVerifier
}

func newTokenWorld(t *testing.T) *tokenWorld {
	t.Helper()
	p := paneltest.New(t, paneltest.Options{})
	w := &tokenWorld{t: t, p: p, root: p.CreateUser("root", true), owner: p.CreateUser("owner", false)}
	w.a, w.b = p.EnrollNode("a"), p.EnrollNode("b")
	w.a.MustHello(t)
	w.b.MustHello(t)
	w.serverID, _ = p.CreateServer(p.Login(w.root), w.a.NodeID, w.owner.ID)
	if _, err := p.Pool.Exec(context.Background(), `UPDATE servers.servers SET provisioning = 'ready', runtime_state = 'offline' WHERE id = $1`, w.serverID); err != nil {
		t.Fatal(err)
	}
	var err error
	if w.verifier, err = tokens.NewDataPathVerifier(w.a.NodeID, tokens.KeySet{p.Signing.KID: p.Signing.Public}, p.Clock.Now); err != nil {
		t.Fatal(err)
	}
	return w
}

// admin creates a user with a role of perms on the nodes.
func (w *tokenWorld) admin(name string, perms []string, nodes ...string) paneltest.User {
	w.t.Helper()
	u := w.p.CreateUser(name, false)
	rootSubj := authz.Subject{UserID: w.root.ID, RootAdmin: true}
	scope := authz.OnNodes(nodes...)
	role, err := w.p.App.Roles.Create(context.Background(), rootSubj, authz.RoleInput{Name: &name, Permissions: &perms, Nodes: &scope})
	if err != nil {
		w.t.Fatal(err)
	}
	if _, err := w.p.App.Roles.AssignRoles(context.Background(), rootSubj, u.ID, []string{role.ID}); err != nil {
		w.t.Fatal(err)
	}
	return u
}

func (w *tokenWorld) installToken(cookie string, headers map[string]string) paneltest.Response {
	return w.p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/client/servers/" + w.serverID + "/install-log-token", Cookie: cookie, Headers: headers})
}

func (w *tokenWorld) filesToken(cookie string, headers map[string]string, access string) paneltest.Response {
	return w.p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/client/servers/" + w.serverID + "/files-token", Cookie: cookie, Headers: headers,
		Body: map[string]string{"access": access}})
}

func (w *tokenWorld) verify(res paneltest.Response, scope tokens.Scope) tokens.DataPathClaims {
	w.t.Helper()
	if res.Status != http.StatusOK {
		w.t.Fatalf("token: %d %s", res.Status, res.Body)
	}
	var body struct {
		Token string `json:"token"`
	}
	res.JSON(w.t, &body)
	c, err := w.verifier.Verify(body.Token, scope, w.serverID)
	if err != nil {
		w.t.Fatalf("verify %s: %v", scope, err)
	}
	return c
}

// AC-09 (D60, D66, M2 of the TASK-0128 review): createInstallLogToken signs
// an install.read token without perms for admin.servers.install_log on the
// server's node: a root admin and a role on the node get it, an owner who
// sees the server 403, a role on another node only 404 (P-PERM-04), a role
// without the permission 403; API keys get none (an account key holds no
// admin grant, an application key no client route). A v1.10 node supports
// the install log, an older node answers 503 and an offline node 409.
// AC: SPEC-0014 AC-09
func TestInstallLogToken(t *testing.T) {
	parallelPanelTest(t)
	w := newTokenWorld(t)
	res := w.installToken(w.p.Login(w.root), nil)
	c := w.verify(res, tokens.ScopeInstallRead)
	if len(c.Perms) != 0 || c.DenylistBypass {
		t.Fatalf("install.read claims: %+v", c)
	}
	var body struct {
		LogURL    string `json:"log_url"`
		SocketURL string `json:"socket_url"`
	}
	res.JSON(t, &body)
	if !strings.HasSuffix(body.LogURL, "/api/servers/"+w.serverID+"/install/log") || !strings.HasSuffix(body.SocketURL, "/api/servers/"+w.serverID+"/install/stream") ||
		(!strings.HasPrefix(body.SocketURL, "ws://") && !strings.HasPrefix(body.SocketURL, "wss://")) {
		t.Fatalf("urls: %+v", body)
	}
	// An admin without a subuser grant sees the server through
	// admin.servers.read (implied by admin.servers.install_log).
	onNode := w.admin("install-a", []string{"admin.servers.read", "admin.servers.install_log"}, w.a.NodeID)
	w.verify(w.installToken(w.p.Login(onNode), nil), tokens.ScopeInstallRead)
	// API keys: an account key carries no admin grant (SPEC-0010 D30), so
	// the node admin's key does not see the server and the root admin's
	// key sees it without admin.servers.install_log; an application key
	// never reaches a client route.
	_, adminKey := accountKey(t, w.p, onNode)
	if res := w.installToken("", adminKey); res.Status != http.StatusNotFound {
		t.Errorf("account key of a node admin: %d %s", res.Status, res.Body)
	}
	_, rootKey := accountKey(t, w.p, w.root)
	if res := w.installToken("", rootKey); res.Status != http.StatusForbidden {
		t.Errorf("account key of a root admin: %d %s", res.Status, res.Body)
	}
	_, appKey := applicationKey(t, w.p, w.root, permissions.AdminServersInstallLog, permissions.AdminServersRead)
	if res := w.installToken("", appKey); res.Status < 400 || res.Status == http.StatusNotFound {
		t.Errorf("application key: %d %s", res.Status, res.Body)
	}
	for _, c := range []struct {
		name   string
		cookie string
		status int
	}{
		{"owner", w.p.Login(w.owner), http.StatusForbidden},
		{"role on another node", w.p.Login(w.admin("install-b", []string{"admin.servers.install_log"}, w.b.NodeID)), http.StatusNotFound},
		{"reader without the permission", w.p.Login(w.admin("reader-a", []string{"admin.servers.read"}, w.a.NodeID)), http.StatusForbidden},
		{"stranger", w.p.Login(w.p.CreateUser("stranger", false)), http.StatusNotFound},
	} {
		if res := w.installToken(c.cookie, nil); res.Status != c.status {
			t.Errorf("%s: %d %s, want %d", c.name, res.Status, res.Body, c.status)
		}
	}
	// TASK-0508: the previous minor still serves the install log.
	ctx := context.Background()
	if _, err := w.p.Pool.Exec(ctx, `UPDATE infra.nodes SET contract_version = 'v1.10' WHERE id = $1`, w.a.NodeID); err != nil {
		t.Fatal(err)
	}
	w.verify(w.installToken(w.p.Login(w.root), nil), tokens.ScopeInstallRead)
	if _, err := w.p.Pool.Exec(ctx, `UPDATE infra.nodes SET contract_version = 'v1.9' WHERE id = $1`, w.a.NodeID); err != nil {
		t.Fatal(err)
	}
	if res := w.installToken(w.p.Login(w.root), nil); res.Status != http.StatusServiceUnavailable || res.Code() != "feature_unavailable" {
		t.Fatalf("v1.9 node: %d %s", res.Status, res.Body)
	}
	if _, err := w.p.Pool.Exec(ctx, `UPDATE infra.nodes SET contract_version = 'v1.10', last_seen_at = last_seen_at - interval '1 hour' WHERE id = $1`, w.a.NodeID); err != nil {
		t.Fatal(err)
	}
	if res := w.installToken(w.p.Login(w.root), nil); res.Status != http.StatusConflict || res.Code() != "node_offline" {
		t.Fatalf("offline node: %d %s", res.Status, res.Body)
	}
}

// AC-09 (D36, D66): the files token carries dlb only for a human session
// that holds admin.servers.files on the server's node: a root session and
// the owner with a role holding it on the node get it on both accesses; the
// owner without such a role or with it on another node only, an account
// key of a holder does not. A v1.10 node still understands the claim.
// AC: SPEC-0014 AC-09
func TestFilesTokenDenylistBypass(t *testing.T) {
	parallelPanelTest(t)
	w := newTokenWorld(t)
	ctx := context.Background()
	bypass := func(name, cookie string, headers map[string]string, want bool) {
		t.Helper()
		for _, access := range []string{"read", "write"} {
			scope := tokens.ScopeFilesRead
			if access == "write" {
				scope = tokens.ScopeFilesWrite
			}
			if c := w.verify(w.filesToken(cookie, headers, access), scope); c.DenylistBypass != want {
				t.Errorf("%s %s: dlb %v, want %v", name, access, c.DenylistBypass, want)
			}
		}
	}
	rootSubj := authz.Subject{UserID: w.root.ID, RootAdmin: true}
	role := func(name, node string) string {
		t.Helper()
		perms, scope := []string{"admin.servers.files"}, authz.OnNodes(node)
		r, err := w.p.App.Roles.Create(ctx, rootSubj, authz.RoleInput{Name: &name, Permissions: &perms, Nodes: &scope})
		if err != nil {
			t.Fatal(err)
		}
		return r.ID
	}
	onA, onB := role("files on a", w.a.NodeID), role("files on b", w.b.NodeID)
	assign := func(ids ...string) {
		t.Helper()
		if _, err := w.p.App.Roles.AssignRoles(ctx, rootSubj, w.owner.ID, ids); err != nil {
			t.Fatal(err)
		}
	}
	bypass("root session", w.p.Login(w.root), nil, true)
	bypass("owner without a role", w.p.Login(w.owner), nil, false)
	assign(onA)
	bypass("owner with admin.servers.files on the node", w.p.Login(w.owner), nil, true)
	_, ownerKey := accountKey(t, w.p, w.owner)
	bypass("account key of a holder", "", ownerKey, false)
	_, rootKey := accountKey(t, w.p, w.root)
	bypass("account key of a root admin", "", rootKey, false)
	assign(onB)
	bypass("owner with admin.servers.files on another node only", w.p.Login(w.owner), nil, false)
	if _, err := w.p.Pool.Exec(ctx, `UPDATE infra.nodes SET contract_version = 'v1.10' WHERE id = $1`, w.a.NodeID); err != nil {
		t.Fatal(err)
	}
	bypass("root session on a v1.10 node", w.p.Login(w.root), nil, true)
}

// Re-check N2 (SPEC-0014 D70, D73): createInstallLogToken decides the
// maintenance mode again in the signing transaction: a toggle that commits
// after the first checks refuses the token with 409 node_maintenance.
func TestInstallLogTokenMaintenanceRecheck(t *testing.T) {
	parallelPanelTest(t)
	w := newTokenWorld(t)
	var once atomic.Bool
	w.p.App.Servers.Hooks.Set(func(_ context.Context, point string) {
		if point != hook.TokenChecked || !once.CompareAndSwap(false, true) {
			return
		}
		if _, err := w.p.Pool.Exec(context.Background(), `UPDATE infra.nodes SET maintenance_mode = true WHERE id = $1`, w.a.NodeID); err != nil {
			t.Error(err)
		}
	})
	if res := w.installToken(w.p.Login(w.root), nil); res.Status != http.StatusConflict || res.Code() != "node_maintenance" {
		t.Fatalf("toggle after the first checks: %d %s", res.Status, res.Body)
	}
	if !once.Load() {
		t.Fatal("the hook did not run")
	}
}
