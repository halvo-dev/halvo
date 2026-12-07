package authz

import (
	"context"
	"log/slog"
	"slices"
	"strings"
	"testing"

	"github.com/halvo/halvo/gen/permissions"
)

// SPEC-0010 D27, AC-12: grants are kept per (permission, NodeScope) and
// merged per permission (union of node sets), never as permission-union ×
// node-union; implications are expanded per role with the role's nodes
// (§ Permission implications); a node-independent key is granted only by
// an unrestricted role; unknown and non-grantable stored keys grant
// nothing.
// AC: SPEC-0010 AC-12
func TestAttackRoleGrantsPerPermissionNodeScope(t *testing.T) {
	ctx := context.Background()
	g := roleGrants(ctx, slog.Default(), []roleGrant{
		{id: "rol_a", keys: []string{"admin.servers.read"}, nodeIDs: []string{"node_a"}},
		{id: "rol_b", keys: []string{"admin.nodes.manage"}, nodeIDs: []string{"node_b"}},
		{id: "rol_c", keys: []string{"admin.servers.suspend"}, nodeIDs: []string{"node_c"}},
		{id: "rol_d", keys: []string{"admin.users.manage", "admin.eggs.manage"}, nodeIDs: []string{"node_a"}}, // a foreign row: refused by the writer
		{id: "rol_e", keys: []string{"admin.roles.manage", "server.console.read", "admin.unknown", strings.Repeat("x", 300)}},
	})
	for _, c := range []struct {
		p    permissions.Permission
		node string
		want bool
	}{
		{permissions.AdminServersRead, "node_a", true},
		{permissions.AdminServersRead, "node_b", false}, // D27: nodes.manage on B grants no server read on B
		{permissions.AdminServersRead, "node_c", true},  // implied by servers.suspend on C
		{permissions.AdminServersRead, "", false},       // node-independent needs unrestricted
		{permissions.AdminNodesManage, "node_b", true},
		{permissions.AdminNodesRead, "node_b", true}, // implied
		{permissions.AdminNodesRead, "node_a", false},
		{permissions.AdminNodesManage, "node_a", false},
		{permissions.AdminServersSuspend, "node_c", true},
		{permissions.AdminServersSuspend, "node_a", false},
		{permissions.AdminUsersManage, "node_a", false}, // node-independent key of a restricted role
		{permissions.AdminUsersManage, "", false},
		{permissions.AdminUsersRead, "", false},
		{permissions.AdminEggsRead, "", false},
		{permissions.AdminRolesManage, "", true},
		{permissions.AdminRolesRead, "", true}, // implied
		{permissions.AdminRolesRead, "node_x", true},
	} {
		if got := g.Nodes(c.p).Covers(c.node); got != c.want {
			t.Errorf("%s on %q: %v, want %v", c.p, c.node, got, c.want)
		}
		if got := CheckAdmin(g, c.p, c.node) == nil; got != c.want {
			t.Errorf("CheckAdmin %s on %q: %v, want %v", c.p, c.node, got, c.want)
		}
	}
	if sc := g.Nodes(permissions.AdminServersRead); sc.All || !slices.Equal(sc.NodeIDs, []string{"node_a", "node_c"}) {
		t.Fatalf("servers.read scope %+v", sc)
	}
	if g.Nodes(permissions.Permission("server.console.read")).Covers("") || g.Root() {
		t.Fatal("a server key or root through a role")
	}
	if err := CheckAdmin(g, permissions.ServerConsoleRead, ""); err == nil {
		t.Fatal("CheckAdmin accepted a server key")
	}
	// Merging: one unrestricted role makes the permission unrestricted.
	m := roleGrants(ctx, slog.Default(), []roleGrant{
		{id: "rol_1", keys: []string{"admin.servers.read"}, nodeIDs: []string{"node_a"}},
		{id: "rol_2", keys: []string{"admin.servers.create"}},
	})
	if !m.Nodes(permissions.AdminServersRead).All || !m.Nodes(permissions.AdminServersCreate).All {
		t.Fatalf("merge %+v", m.m)
	}
	// Every implication of the catalog follows its key, with the key's nodes.
	for _, p := range adminKeys {
		if !adminRoleGrantable[p] {
			continue
		}
		g := roleGrants(ctx, slog.Default(), []roleGrant{{id: "rol_x", keys: []string{string(p)}}})
		for _, implied := range permissions.Expand(p) {
			if !g.Nodes(implied).All {
				t.Errorf("%s does not grant its implication %s", p, implied)
			}
		}
		if got := g.Permissions(); len(got) != len(permissions.Expand(p)) {
			t.Errorf("%s grants %v, want exactly %v", p, got, permissions.Expand(p))
		}
		if NodeScoped(p) {
			r := roleGrants(ctx, slog.Default(), []roleGrant{{id: "rol_y", keys: []string{string(p)}, nodeIDs: []string{"node_a"}}})
			for _, implied := range permissions.Expand(p) {
				if sc := r.Nodes(implied); sc.All || !slices.Equal(sc.NodeIDs, []string{"node_a"}) {
					t.Errorf("%s on node_a: %s scope %+v", p, implied, sc)
				}
			}
		}
	}
}

// SPEC-0010 D25, D5: dominance and the grant rule compare per (permission,
// node); a root target needs a root actor.
func TestAttackDominanceAndGrantRule(t *testing.T) {
	ctx := context.Background()
	mk := func(roles ...roleGrant) AdminGrants { return roleGrants(ctx, slog.Default(), roles) }
	onA := mk(roleGrant{id: "r1", keys: []string{"admin.servers.read"}, nodeIDs: []string{"node_a"}})
	onAB := mk(roleGrant{id: "r2", keys: []string{"admin.servers.read"}, nodeIDs: []string{"node_a", "node_b"}})
	nodesB := mk(roleGrant{id: "r3", keys: []string{"admin.nodes.manage"}, nodeIDs: []string{"node_b"}})
	all := mk(roleGrant{id: "r4", keys: []string{"admin.servers.read", "admin.nodes.manage"}})
	root := rootAdminGrants()
	for _, c := range []struct {
		name          string
		actor, target AdminGrants
		want          bool
	}{
		{"wider nodes", onAB, onA, true},
		{"narrower nodes", onA, onAB, false},
		{"incomparable", onA, nodesB, false},
		{"incomparable reverse", nodesB, onA, false},
		{"unrestricted", all, onAB, true},
		{"root target", all, root, false},
		{"root actor", root, all, true},
		{"empty target", onA, AdminGrants{}, true},
		{"self", onA, onA, true},
	} {
		if got := Dominates(c.actor, c.target); got != c.want {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
	for _, c := range []struct {
		name  string
		actor AdminGrants
		perms []string
		scope NodeScope
		want  bool
	}{
		{"held on the role's node", onA, []string{"admin.servers.read"}, OnNodes("node_a"), true},
		{"not on every node", onA, []string{"admin.servers.read"}, OnNodes("node_a", "node_b"), false},
		{"restricted actor, unrestricted role", onAB, []string{"admin.servers.read"}, AllNodes(), false},
		{"implication needs the implied key too", onA, []string{"admin.servers.suspend"}, OnNodes("node_a"), false},
		{"unknown key", root, []string{"admin.nope"}, AllNodes(), false},
		{"root", root, []string{"admin.users.manage", "admin.servers.delete"}, AllNodes(), true},
	} {
		if got := HoldsRoleGrant(c.actor, c.perms, c.scope); got != c.want {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
}

// SPEC-0010 D27: the SQL filter of a node scope.
func TestNodeFilterSQL(t *testing.T) {
	if q, args := NodeFilterSQL(AllNodes(), "v.node_id"); q != "TRUE" || args != nil {
		t.Fatalf("all: %q %v", q, args)
	}
	if q, args := NodeFilterSQL(NodeScope{}, "node_id"); q != "FALSE" || args != nil {
		t.Fatalf("empty: %q %v", q, args)
	}
	q, args := NodeFilterSQL(OnNodes("node_b", "node_a", "node_a"), "servers.servers.node_id", 3)
	if q != "(servers.servers.node_id = ANY($3::text[]))" || len(args) != 1 || !slices.Equal(args[0].([]string), []string{"node_a", "node_b"}) {
		t.Fatalf("set: %q %v", q, args)
	}
	for _, bad := range []string{"", "node_id; DROP TABLE x", "a.b.c.d", "Node", "1x", "node_id --"} {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("column %q accepted", bad)
				}
			}()
			NodeFilterSQL(AllNodes(), bad)
		}()
	}
}

// SPEC-0010 D30, AC-12: an application key's grants are its expanded
// scopes with exactly the creator's node scope per permission; never root,
// nothing without the creator's admin.api_keys.manage.
// AC: SPEC-0010 AC-12
func TestAttackApplicationKeyNodeScopes(t *testing.T) {
	ctx := context.Background()
	creator := roleGrants(ctx, slog.Default(), []roleGrant{
		{id: "r1", keys: []string{"admin.api_keys.manage"}},
		{id: "r2", keys: []string{"admin.servers.read", "admin.servers.suspend"}, nodeIDs: []string{"node_a"}},
	})
	key := NewKeySubject("usr_x", "key_x", ApplicationKey, []string{"admin.servers.suspend", "admin.nodes.read"}, false).Key
	g := key.narrowAdmin(creator)
	if sc := g.Nodes(permissions.AdminServersRead); sc.All || !slices.Equal(sc.NodeIDs, []string{"node_a"}) {
		t.Fatalf("expanded servers.read %+v", sc)
	}
	if !g.Nodes(permissions.AdminServersSuspend).Covers("node_a") || g.Nodes(permissions.AdminServersSuspend).Covers("node_b") {
		t.Fatal("servers.suspend outside the creator's node")
	}
	if !g.Nodes(permissions.AdminNodesRead).Empty() || !g.Nodes(permissions.AdminApiKeysManage).Empty() {
		t.Fatal("a scope the creator lacks, or a key permission not in the scopes")
	}
	if got := key.narrowAdmin(rootAdminGrants()); got.Root() || !got.Nodes(permissions.AdminServersRead).All || !got.Nodes(permissions.AdminUsersRead).Empty() {
		t.Fatal("a root creator's key is root or exceeds its scopes")
	}
	without := roleGrants(ctx, slog.Default(), []roleGrant{{id: "r2", keys: []string{"admin.servers.suspend"}}})
	if got := key.narrowAdmin(without); len(got.Permissions()) != 0 {
		t.Fatalf("a creator without api_keys.manage: %v", got.Permissions())
	}
	restrictedManage := roleGrants(ctx, slog.Default(), []roleGrant{{id: "r3", keys: []string{"admin.api_keys.manage", "admin.servers.suspend"}, nodeIDs: []string{"node_a"}}})
	if got := key.narrowAdmin(restrictedManage); len(got.Permissions()) != 0 {
		t.Fatalf("api_keys.manage from a restricted role: %v", got.Permissions())
	}
	account := NewKeySubject("usr_x", "key_y", AccountKey, nil, true).Key
	if got := account.narrowAdmin(rootAdminGrants()); len(got.Permissions()) != 0 {
		t.Fatal("an account key holds admin grants")
	}
	// Check through an Authorizer agrees per node (flat fakes are unrestricted).
	a := New(fixedAdmin{creator})
	sub := NewKeySubject("usr_x", "key_x", ApplicationKey, []string{"admin.servers.suspend"}, false)
	for _, c := range []struct {
		p    permissions.Permission
		r    Resource
		want bool
	}{
		{permissions.AdminServersRead, AdminNode("node_a"), true},
		{permissions.AdminServersRead, AdminNode("node_b"), false},
		{permissions.AdminServersRead, Admin(), false},
		{permissions.AdminServersSuspend, AdminNode("node_a"), true},
		{permissions.AdminServersDelete, AdminNode("node_a"), false},
		{permissions.AdminNodesRead, AdminNode("node_a"), false},
	} {
		if got := a.Has(ctx, sub, c.p, c.r); got != c.want {
			t.Errorf("key %s on %+v: %v, want %v", c.p, c.r, got, c.want)
		}
	}
	ag, err := a.AdminGrants(ctx, sub)
	if err != nil || !slices.Equal(ag.Permissions(), []permissions.Permission{permissions.AdminServersRead, permissions.AdminServersSuspend}) {
		t.Fatalf("authorizer admin grants %v %v", ag.Permissions(), err)
	}
}

// fixedAdmin is a node-scoped grant source with fixed role grants for
// every non-root user.
type fixedAdmin struct{ g AdminGrants }

func (f fixedAdmin) AdminGrants(_ context.Context, s Subject) (AdminGrants, error) {
	if s.RootAdmin {
		return rootAdminGrants(), nil
	}
	return f.g, nil
}

func (f fixedAdmin) Grants(ctx context.Context, s Subject, r Resource) ([]permissions.Permission, error) {
	if r.Scope != permissions.AdminScope {
		return nil, nil
	}
	g, _ := f.AdminGrants(ctx, s)
	return g.on(r.NodeID), nil
}

// A flat grant source (a test fake) yields unrestricted admin grants; a
// root admin with the whole catalog stays root.
func TestFlatAdminGrants(t *testing.T) {
	ctx := context.Background()
	a := New(M1Grants{})
	g, err := a.AdminGrants(ctx, Subject{UserID: "usr_r", RootAdmin: true})
	if err != nil || !g.Root() {
		t.Fatalf("root %v %v", g, err)
	}
	g, err = a.AdminGrants(ctx, Subject{UserID: "usr_u"})
	if err != nil || len(g.Permissions()) != 0 {
		t.Fatalf("user %v %v", g.Permissions(), err)
	}
	f := New(fixedGrants{base: []permissions.Permission{permissions.AdminNodesManage}})
	g, err = f.AdminGrants(ctx, Subject{UserID: "usr_u"})
	if err != nil || !g.Nodes(permissions.AdminNodesManage).All || g.Root() {
		t.Fatalf("flat %v %v", g.Permissions(), err)
	}
}
