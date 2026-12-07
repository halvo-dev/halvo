package http_test

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/auth/authfake"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/paneltest"
)

// SPEC-0010 D53 (TASK-0179 AC-02, AC-03): GET /api/client/account/admin-grants
// answers the caller's own effective admin grants exactly as authz decides
// them.

type adminGrantsBody struct {
	Root   bool `json:"root"`
	Grants []struct {
		Permission string `json:"permission"`
		Scope      struct {
			All     bool     `json:"all"`
			NodeIDs []string `json:"node_ids"`
		} `json:"scope"`
	} `json:"grants"`
	AuthVersion int64 `json:"auth_version"`
}

// holds is the response's decision for p on the resource of nodeID (empty:
// node-independent), the rule the SPA's canPerform applies.
func (b adminGrantsBody) holds(p permissions.Permission, nodeID string) bool {
	if b.Root {
		return true
	}
	for _, g := range b.Grants {
		if g.Permission == string(p) {
			return g.Scope.All || (nodeID != "" && slices.Contains(g.Scope.NodeIDs, nodeID))
		}
	}
	return false
}

func adminKeys() []permissions.Permission {
	var out []permissions.Permission
	for _, p := range permissions.All() {
		if d, _ := permissions.Describe(p); d.Scope == permissions.AdminScope {
			out = append(out, p)
		}
	}
	return out
}

func getAdminGrants(t *testing.T, p *paneltest.Panel, cookie string) (paneltest.Response, adminGrantsBody) {
	t.Helper()
	res := p.Do(paneltest.Request{Method: http.MethodGet, Path: "/api/client/account/admin-grants", Cookie: cookie})
	var b adminGrantsBody
	if res.Status == http.StatusOK {
		res.JSON(t, &b)
	}
	return res, b
}

// AC-02: for every admin permission on every node (and node-independent),
// the response holds exactly what authz.Check decides for the same subject,
// over a role matrix: no roles, one role, overlapping roles with different
// node scopes, implied keys, unknown and foreign stored keys, root; a
// suspended role holder and an expired session get no grants.
// AC: SPEC-0010 AC-02
func TestAccountAdminGrantsMatchAuthz(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	authfake.Install(p)
	ctx := context.Background()
	root := p.CreateUser("grants-root", true)
	rootSubj := authz.Subject{UserID: root.ID, RootAdmin: true}
	nodeA, _ := p.CreateNode("grants-a")
	nodeB, _ := p.CreateNode("grants-b")
	nodeC, _ := p.CreateNode("grants-c")
	nodes := []string{"", nodeA, nodeB, nodeC}

	role := func(name string, keys []string, scope authz.NodeScope) string {
		t.Helper()
		r, err := p.App.Roles.Create(ctx, rootSubj, authz.RoleInput{Name: &name, Permissions: &keys, Nodes: &scope})
		if err != nil {
			t.Fatalf("role %s: %v", name, err)
		}
		return r.ID
	}
	serversA := role("servers on A", []string{"admin.servers.read"}, authz.OnNodes(nodeA))
	suspendB := role("suspend and nodes on B", []string{"admin.servers.suspend", "admin.nodes.manage"}, authz.OnNodes(nodeB))
	serversBC := role("servers on B and C", []string{"admin.servers.delete"}, authz.OnNodes(nodeB, nodeC))
	settings := role("settings", []string{"admin.settings.manage"}, authz.AllNodes())
	eggsAll := role("eggs", []string{"admin.eggs.manage", "admin.users.read"}, authz.AllNodes())
	foreign := role("foreign keys", []string{"admin.audit.read"}, authz.AllNodes())
	restricted := role("restricted users", []string{"admin.nodes.read"}, authz.OnNodes(nodeC))
	// Stored keys the role writer refuses, as a foreign row would carry
	// them (written after the assignment, which re-checks the grant rule):
	// an unknown key and a server-scope key are ignored, never granted
	// (D1); a node-independent key on a restricted role grants nothing (D4).
	corrupt := func(t *testing.T) {
		t.Helper()
		if _, err := p.Pool.Exec(ctx, `UPDATE authz.roles SET permissions = permissions || ARRAY['admin.bogus.manage', 'server.console.read'] WHERE id = $1`, foreign); err != nil {
			t.Fatal(err)
		}
		if _, err := p.Pool.Exec(ctx, `UPDATE authz.roles SET permissions = permissions || ARRAY['admin.users.read'] WHERE id = $1`, restricted); err != nil {
			t.Fatal(err)
		}
	}

	cases := []struct {
		name  string
		root  bool
		roles []string
		check func(t *testing.T, b adminGrantsBody)
	}{
		{"no roles", false, nil, func(t *testing.T, b adminGrantsBody) {
			if b.Root || len(b.Grants) != 0 {
				t.Errorf("grants %+v", b)
			}
		}},
		{"one role", false, []string{serversA}, func(t *testing.T, b adminGrantsBody) {
			if len(b.Grants) != 1 || b.Grants[0].Permission != "admin.servers.read" || b.Grants[0].Scope.All || !slices.Equal(b.Grants[0].Scope.NodeIDs, []string{nodeA}) {
				t.Errorf("grants %+v", b)
			}
		}},
		{"overlapping node scopes", false, []string{serversA, suspendB, serversBC}, func(t *testing.T, b adminGrantsBody) {
			// admin.servers.read: A (stored), B (implied by suspend), B and C
			// (implied by delete), merged per permission (D27); the node
			// grant on B never extends the server read.
			if !b.holds("admin.servers.read", nodeA) || !b.holds("admin.servers.read", nodeC) || b.holds("admin.servers.read", "") ||
				!b.holds("admin.nodes.read", nodeB) || b.holds("admin.nodes.manage", nodeA) || b.holds("admin.servers.suspend", nodeC) {
				t.Errorf("grants %+v", b)
			}
		}},
		{"implied keys", false, []string{settings, eggsAll}, func(t *testing.T, b adminGrantsBody) {
			if !b.holds("admin.settings.read", "") || !b.holds("admin.eggs.read", "") || !b.holds("admin.users.read", "") || b.holds("admin.users.manage", "") {
				t.Errorf("grants %+v", b)
			}
		}},
		{"unknown and foreign keys", false, []string{foreign, restricted}, func(t *testing.T, b adminGrantsBody) {
			for _, g := range b.Grants {
				if !strings.HasPrefix(g.Permission, "admin.") || g.Permission == "admin.bogus.manage" || g.Permission == "admin.users.read" {
					t.Errorf("granted %s", g.Permission)
				}
			}
			if !b.holds("admin.audit.read", "") || !b.holds("admin.nodes.read", nodeC) || len(b.Grants) != 2 {
				t.Errorf("grants %+v", b)
			}
		}},
		{"root", true, nil, func(t *testing.T, b adminGrantsBody) {
			if !b.Root || b.Grants == nil || len(b.Grants) != 0 {
				t.Errorf("grants %+v", b)
			}
		}},
	}
	for i, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			u := p.CreateUser(fmt.Sprintf("grants-%d", i), tc.root)
			if tc.roles != nil {
				if _, err := p.App.Roles.AssignRoles(ctx, rootSubj, u.ID, tc.roles); err != nil {
					t.Fatal(err)
				}
			}
			if slices.Contains(tc.roles, foreign) {
				corrupt(t)
			}
			res, b := getAdminGrants(t, p, p.Login(u))
			if res.Status != http.StatusOK || res.Header.Get("Cache-Control") != "no-store" || b.AuthVersion < 1 {
				t.Fatalf("%d %s", res.Status, res.Body)
			}
			tc.check(t, b)
			subj := authz.Subject{UserID: u.ID, RootAdmin: tc.root}
			for _, perm := range adminKeys() {
				for _, n := range nodes {
					want := p.App.Authz.Check(ctx, subj, perm, authz.AdminNode(n)) == nil
					if got := b.holds(perm, n); got != want {
						t.Errorf("%s on %q: response %v, authz %v", perm, n, got, want)
					}
				}
			}
		})
	}

	t.Run("suspended role holder", func(t *testing.T) {
		u := p.CreateUser("grants-suspended", false)
		if _, err := p.App.Roles.AssignRoles(ctx, rootSubj, u.ID, []string{settings}); err != nil {
			t.Fatal(err)
		}
		c := p.Login(u)
		if _, err := p.Pool.Exec(ctx, `UPDATE auth.users SET suspended_at = now(), suspended_by = 'system' WHERE id = $1`, u.ID); err != nil {
			t.Fatal(err)
		}
		res, _ := getAdminGrants(t, p, c)
		if (res.Status != http.StatusForbidden && res.Status != http.StatusUnauthorized) || strings.Contains(string(res.Body), "grants") {
			t.Fatalf("%d %s", res.Status, res.Body)
		}
	})
	t.Run("expired session", func(t *testing.T) {
		u := p.CreateUser("grants-expired", false)
		if _, err := p.App.Roles.AssignRoles(ctx, rootSubj, u.ID, []string{settings}); err != nil {
			t.Fatal(err)
		}
		c := p.Login(u)
		if _, err := p.Pool.Exec(ctx, `UPDATE auth.sessions SET absolute_expires_at = '1970-01-01T00:00:00Z' WHERE user_id = $1`, u.ID); err != nil {
			t.Fatal(err)
		}
		res, _ := getAdminGrants(t, p, c)
		if res.Status != http.StatusUnauthorized || res.Code() != "unauthorized" {
			t.Fatalf("%d %s", res.Status, res.Body)
		}
	})
	t.Run("no session", func(t *testing.T) {
		res, _ := getAdminGrants(t, p, "")
		if res.Status != http.StatusUnauthorized {
			t.Fatalf("%d %s", res.Status, res.Body)
		}
	})
}

// The endpoint never reveals another user's grants (D53): it has no user
// parameter, a query or path naming another user changes nothing or does
// not route, and only GET is served.
func TestAttackAccountAdminGrantsSelfOnly(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	authfake.Install(p)
	root := p.CreateUser("attack-root", true)
	u := p.CreateUser("attack-self", false)
	c := p.Login(u)
	for _, path := range []string{
		"/api/client/account/admin-grants?user_id=" + root.ID,
		"/api/client/account/admin-grants?user=" + root.ID + "&root=true",
		"/api/client/account/admin-grants?subject=" + root.ID,
	} {
		res := p.Do(paneltest.Request{Method: http.MethodGet, Path: path, Cookie: c})
		var b adminGrantsBody
		res.JSON(t, &b)
		if res.Status != http.StatusOK || b.Root || len(b.Grants) != 0 {
			t.Errorf("%s: %d %s", path, res.Status, res.Body)
		}
	}
	for _, req := range []paneltest.Request{
		{Method: http.MethodGet, Path: "/api/client/account/admin-grants/" + root.ID, Cookie: c},
		{Method: http.MethodGet, Path: "/api/client/users/" + root.ID + "/admin-grants", Cookie: c},
		{Method: http.MethodPost, Path: "/api/client/account/admin-grants", Cookie: c, Body: map[string]any{"user_id": root.ID}},
		{Method: http.MethodPut, Path: "/api/client/account/admin-grants", Cookie: c, Body: map[string]any{"root": true}},
	} {
		res := p.Do(req)
		if res.Status < 400 || strings.Contains(string(res.Body), `"root":true`) {
			t.Errorf("%s %s: %d %s", req.Method, req.Path, res.Status, res.Body)
		}
	}
}

// AC-03: a role change bumps auth_version (D6), which ends the session;
// the next session's call reflects the new grants and the new
// auth_version.
// AC: SPEC-0010 AC-03
func TestAccountAdminGrantsFollowRoleChanges(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	authfake.Install(p)
	ctx := context.Background()
	root := p.CreateUser("change-root", true)
	rootSubj := authz.Subject{UserID: root.ID, RootAdmin: true}
	nodeA, _ := p.CreateNode("change-a")
	name, keys, scope := "change servers", []string{"admin.servers.read"}, authz.OnNodes(nodeA)
	r, err := p.App.Roles.Create(ctx, rootSubj, authz.RoleInput{Name: &name, Permissions: &keys, Nodes: &scope})
	if err != nil {
		t.Fatal(err)
	}
	u := p.CreateUser("change-holder", false)
	c := p.Login(u)
	res, before := getAdminGrants(t, p, c)
	if res.Status != http.StatusOK || len(before.Grants) != 0 {
		t.Fatalf("%d %s", res.Status, res.Body)
	}
	if _, err := p.App.Roles.AssignRoles(ctx, rootSubj, u.ID, []string{r.ID}); err != nil {
		t.Fatal(err)
	}
	if res, _ := getAdminGrants(t, p, c); res.Status != http.StatusUnauthorized {
		t.Fatalf("old session after the assignment: %d %s", res.Status, res.Body)
	}
	c = p.Login(u)
	res, assigned := getAdminGrants(t, p, c)
	if res.Status != http.StatusOK || assigned.AuthVersion <= before.AuthVersion || !assigned.holds("admin.servers.read", nodeA) {
		t.Fatalf("%d %s", res.Status, res.Body)
	}
	// Widening the role (all nodes, plus delete) is a role change too.
	keys, scope = []string{"admin.servers.delete"}, authz.AllNodes()
	if _, err := p.App.Roles.Update(ctx, rootSubj, r.ID, authz.RoleInput{Permissions: &keys, Nodes: &scope}); err != nil {
		t.Fatal(err)
	}
	if res, _ := getAdminGrants(t, p, c); res.Status != http.StatusUnauthorized {
		t.Fatalf("old session after the role update: %d %s", res.Status, res.Body)
	}
	res, widened := getAdminGrants(t, p, p.Login(u))
	if res.Status != http.StatusOK || widened.AuthVersion <= assigned.AuthVersion || !widened.holds("admin.servers.delete", "") || !widened.holds("admin.servers.read", "") {
		t.Fatalf("%d %s", res.Status, res.Body)
	}
}
