package authz_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"

	"github.com/halvo/halvo/gen/activity"
	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/activity/activitytest"
	"github.com/halvo/halvo/internal/panel/auth"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/migrations"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/halvo/halvo/internal/shared/secret"
)

// rworld is a panel with two nodes and the role writer.
type rworld struct {
	t            *testing.T
	p            *paneltest.Panel
	r            *authz.Roles
	root         paneltest.User
	nodeA, nodeB string
	n            int
}

func newRWorld(t *testing.T) *rworld {
	t.Helper()
	p := paneltest.New(t, paneltest.Options{})
	w := &rworld{t: t, p: p, r: p.App.Roles, root: p.CreateUser("root", true)}
	w.nodeA, _ = p.CreateNode("node-a")
	w.nodeB, _ = p.CreateNode("node-bb")
	return w
}

func (w *rworld) rootSubj() authz.Subject { return subj(w.root) }

// role creates a role as actor.
func (w *rworld) role(actor authz.Subject, scope authz.NodeScope, perms ...permissions.Permission) (authz.Role, error) {
	w.n++
	name := fmt.Sprintf("role-%d", w.n)
	keys := strs(perms...)
	return w.r.Create(context.Background(), actor, authz.RoleInput{Name: &name, Permissions: &keys, Nodes: &scope})
}

// mustRole creates a role as root.
func (w *rworld) mustRole(scope authz.NodeScope, perms ...permissions.Permission) authz.Role {
	w.t.Helper()
	r, err := w.role(w.rootSubj(), scope, perms...)
	if err != nil {
		w.t.Fatalf("create role %v: %v", perms, err)
	}
	return r
}

// holder creates a user holding roles (assigned by root).
func (w *rworld) holder(name string, roles ...authz.Role) paneltest.User {
	w.t.Helper()
	u := w.p.CreateUser(name, false)
	w.mustAssign(u, roles...)
	return u
}

func (w *rworld) mustAssign(u paneltest.User, roles ...authz.Role) {
	w.t.Helper()
	if _, err := w.r.AssignRoles(context.Background(), w.rootSubj(), u.ID, roleIDs(roles...)); err != nil {
		w.t.Fatalf("assign: %v", err)
	}
}

func roleIDs(roles ...authz.Role) []string {
	out := []string{}
	for _, r := range roles {
		out = append(out, r.ID)
	}
	return out
}

func (w *rworld) authVersion(userID string) int64 {
	w.t.Helper()
	var v int64
	if err := w.p.Pool.QueryRow(context.Background(), "SELECT auth_version FROM auth.users WHERE id = $1", userID).Scan(&v); err != nil {
		w.t.Fatal(err)
	}
	return v
}

// userEntries counts the user revocations of userID at version av.
func (w *rworld) userEntries(userID string, av int64) int {
	w.t.Helper()
	var n int
	if err := w.p.Pool.QueryRow(context.Background(), `SELECT count(*) FROM authz.revocation_log WHERE kind = 'user' AND user_id = $1 AND auth_version = $2`,
		userID, av).Scan(&n); err != nil {
		w.t.Fatal(err)
	}
	return n
}

func wantPointers(t *testing.T, err error, pointers ...string) {
	t.Helper()
	var p *problem.Error
	if !errors.As(err, &p) || p.Code != apierrors.ValidationFailed {
		t.Fatalf("err %v, want validation_failed at %v", err, pointers)
	}
	var got []string
	for _, f := range p.Fields {
		got = append(got, f.Pointer)
	}
	if !slices.Equal(got, pointers) {
		t.Fatalf("pointers %v, want %v", got, pointers)
	}
}

// SPEC-0010 AC-02, AC-12 (D4, D27, D30, P-PERM-02, T-A04): the stored
// grant model with roles — implications expanded, per-permission node
// scopes (admin.servers.read on node A plus admin.nodes.manage on node B
// grants no server read on node B), node-independent resources refused to
// node-restricted roles, root bypasses roles, NodeFilterSQL keeps exactly
// the allowed nodes of a list query, and a removed role ends the grants at
// the next request.
// AC: SPEC-0010 AC-02
// AC: SPEC-0010 AC-12
func TestAttackRoleGrantsFromStore(t *testing.T) {
	w := newRWorld(t)
	ctx := context.Background()
	az := w.p.App.Authz
	serversA := w.mustRole(authz.OnNodes(w.nodeA), permissions.AdminServersRead)
	nodesB := w.mustRole(authz.OnNodes(w.nodeB), permissions.AdminNodesManage)
	suspend := w.mustRole(authz.AllNodes(), permissions.AdminServersSuspend)
	alice := w.holder("alice", serversA, nodesB)
	bob := w.holder("bob", suspend)
	carol := w.p.CreateUser("carol", false)
	for _, c := range []struct {
		who  paneltest.User
		p    permissions.Permission
		r    authz.Resource
		want bool
	}{
		{alice, permissions.AdminServersRead, authz.AdminNode(w.nodeA), true},
		{alice, permissions.AdminServersRead, authz.AdminNode(w.nodeB), false},
		{alice, permissions.AdminServersRead, authz.Admin(), false},
		{alice, permissions.AdminNodesManage, authz.AdminNode(w.nodeB), true},
		{alice, permissions.AdminNodesRead, authz.AdminNode(w.nodeB), true},
		{alice, permissions.AdminNodesManage, authz.AdminNode(w.nodeA), false},
		{alice, permissions.AdminNodesManage, authz.Admin(), false},
		{alice, permissions.AdminUsersRead, authz.Admin(), false},
		{bob, permissions.AdminServersSuspend, authz.Admin(), true},
		{bob, permissions.AdminServersRead, authz.Admin(), true}, // D30: a key with only suspend can read servers
		{bob, permissions.AdminServersRead, authz.AdminNode(w.nodeB), true},
		{bob, permissions.AdminServersDelete, authz.Admin(), false},
		{bob, permissions.AdminNodesRead, authz.Admin(), false},
		{carol, permissions.AdminServersRead, authz.AdminNode(w.nodeA), false},
		{w.root, permissions.AdminUsersManage, authz.Admin(), true},
		{w.root, permissions.AdminServersRead, authz.AdminNode(w.nodeB), true},
	} {
		if got := az.Has(ctx, subj(c.who), c.p, c.r); got != c.want {
			t.Errorf("%s %s on %q: %v, want %v", c.who.Username, c.p, c.r.NodeID, got, c.want)
		}
	}
	// D4: the node's resource allowed, another node's resource 404
	// (ErrOtherNode), a node-independent resource refused (403).
	if err := az.CheckAdminNode(ctx, subj(alice), permissions.AdminServersRead, w.nodeA); err != nil {
		t.Fatalf("own node: %v", err)
	}
	if err := az.CheckAdminNode(ctx, subj(alice), permissions.AdminServersRead, w.nodeB); !errors.Is(err, authz.ErrOtherNode) {
		t.Fatalf("other node: %v", err)
	}
	if err := az.CheckAdminNode(ctx, subj(alice), permissions.AdminServersRead, ""); !errors.Is(err, authz.ErrDenied) {
		t.Fatalf("node-independent: %v", err)
	}
	if err := az.CheckAdminNode(ctx, subj(alice), permissions.AdminUsersRead, w.nodeA); !errors.Is(err, authz.ErrDenied) {
		t.Fatalf("a permission held nowhere: %v", err)
	}
	if err := az.CheckAdminNode(ctx, subj(w.root), permissions.AdminServersRead, w.nodeB); err != nil {
		t.Fatalf("root: %v", err)
	}
	g, err := az.AdminGrants(ctx, subj(alice))
	if err != nil {
		t.Fatal(err)
	}
	if sc := g.Nodes(permissions.AdminServersRead); sc.All || !slices.Equal(sc.NodeIDs, []string{w.nodeA}) {
		t.Fatalf("alice servers.read %+v", sc)
	}
	// NodeFilterSQL used by a list query (D4: the filter runs in SQL).
	listNodes := func(scope authz.NodeScope) []string {
		t.Helper()
		where, args := authz.NodeFilterSQL(scope, "n.id", 2)
		rows, err := w.p.Pool.Query(ctx, "SELECT n.id FROM infra.nodes n WHERE n.name <> $1 AND "+where+" ORDER BY n.id", append([]any{"-"}, args...)...)
		if err != nil {
			t.Fatal(err)
		}
		out, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	if got := listNodes(g.Nodes(permissions.AdminServersRead)); !slices.Equal(got, []string{w.nodeA}) {
		t.Fatalf("server-read nodes %v", got)
	}
	if got := listNodes(g.Nodes(permissions.AdminNodesRead)); !slices.Equal(got, []string{w.nodeB}) {
		t.Fatalf("node-read nodes %v", got)
	}
	if got := listNodes(g.Nodes(permissions.AdminUsersRead)); len(got) != 0 {
		t.Fatalf("users.read nodes %v", got)
	}
	rg, _ := az.AdminGrants(ctx, subj(w.root))
	if got := listNodes(rg.Nodes(permissions.AdminServersRead)); len(got) != 2 {
		t.Fatalf("root nodes %v", got)
	}
	// Removing the role ends it at the next decision (no cache across
	// requests); a request's cache is dropped by the role writer.
	cached := authz.WithGrantCache(ctx)
	if !az.Has(cached, subj(alice), permissions.AdminServersRead, authz.AdminNode(w.nodeA)) {
		t.Fatal("before removal")
	}
	if _, err := w.r.AssignRoles(cached, w.rootSubj(), alice.ID, []string{nodesB.ID}); err != nil {
		t.Fatal(err)
	}
	if az.Has(cached, subj(alice), permissions.AdminServersRead, authz.AdminNode(w.nodeA)) || az.Has(ctx, subj(alice), permissions.AdminServersRead, authz.AdminNode(w.nodeA)) {
		t.Fatal("a removed role still grants")
	}
	// A stored row the writer would refuse grants nothing beyond the rule.
	foreign := ids.New(ids.Role)
	if _, err := w.p.Pool.Exec(ctx, `INSERT INTO authz.roles (id, name, permissions, node_ids, created_at, updated_at)
		VALUES ($1, 'foreign', '{admin.users.manage,server.console.read,admin.nope}', $2, now(), now())`, foreign, []string{w.nodeA}); err != nil {
		t.Fatal(err)
	}
	if _, err := w.p.Pool.Exec(ctx, `INSERT INTO authz.user_roles (user_id, role_id, created_at) VALUES ($1, $2, now())`, carol.ID, foreign); err != nil {
		t.Fatal(err)
	}
	cg, err := az.AdminGrants(ctx, subj(carol))
	if err != nil || len(cg.Permissions()) != 0 {
		t.Fatalf("foreign row grants %v (%v)", cg.Permissions(), err)
	}
	if !strings.Contains(w.p.Logs.String(), "ignoring a stored role permission") {
		t.Fatal("ignored keys are not logged")
	}
}

// SPEC-0010 AC-02, AC-12 (D17 of SPEC-0009, D25, D27, D30): an
// application key acts with its scopes expanded, then intersected with its
// node-restricted creator's current grants per node; a demoted creator
// demotes the key, and losing admin.api_keys.manage ends it.
// AC: SPEC-0010 AC-02
// AC: SPEC-0010 AC-12
func TestAttackApplicationKeyFollowsCreatorRoles(t *testing.T) {
	w := newRWorld(t)
	ctx := context.Background()
	az := w.p.App.Authz
	keys := w.mustRole(authz.AllNodes(), permissions.AdminApiKeysManage)
	serversA := w.mustRole(authz.OnNodes(w.nodeA), permissions.AdminServersRead, permissions.AdminServersSuspend)
	creator := w.holder("creator", keys, serversA)
	key := authz.NewKeySubject(creator.ID, ids.New(ids.Key), authz.ApplicationKey, []string{"admin.servers.suspend"}, false)
	for _, c := range []struct {
		p    permissions.Permission
		r    authz.Resource
		want bool
	}{
		{permissions.AdminServersRead, authz.AdminNode(w.nodeA), true}, // expanded from suspend
		{permissions.AdminServersRead, authz.AdminNode(w.nodeB), false},
		{permissions.AdminServersRead, authz.Admin(), false},
		{permissions.AdminServersSuspend, authz.AdminNode(w.nodeA), true},
		{permissions.AdminServersSuspend, authz.AdminNode(w.nodeB), false},
		{permissions.AdminApiKeysManage, authz.Admin(), false}, // not a scope
		{permissions.AdminServersDelete, authz.AdminNode(w.nodeA), false},
	} {
		if got := az.Has(ctx, key, c.p, c.r); got != c.want {
			t.Errorf("key %s on %q: %v, want %v", c.p, c.r.NodeID, got, c.want)
		}
	}
	readKey := authz.NewKeySubject(creator.ID, ids.New(ids.Key), authz.ApplicationKey, []string{"admin.servers.read"}, false)
	g, err := az.AdminGrants(ctx, readKey)
	if err != nil || g.Root() || !slices.Equal(g.Nodes(permissions.AdminServersRead).NodeIDs, []string{w.nodeA}) || g.Nodes(permissions.AdminServersRead).All {
		t.Fatalf("read key grants %+v %v", g.Nodes(permissions.AdminServersRead), err)
	}
	// Demotion: the creator loses the node role → the key loses it.
	w.mustAssign(creator, keys)
	if az.Has(ctx, key, permissions.AdminServersSuspend, authz.AdminNode(w.nodeA)) {
		t.Fatal("a demoted creator's key keeps its grant")
	}
	// The creator loses admin.api_keys.manage → the key holds nothing.
	w.mustAssign(creator, serversA)
	if g, _ := az.AdminGrants(ctx, key); len(g.Permissions()) != 0 || az.Has(ctx, key, permissions.AdminServersRead, authz.AdminNode(w.nodeA)) {
		t.Fatal("a creator without api_keys.manage still has a working key")
	}
	// A root creator's key never acts as root (SPEC-0010 D25).
	rootKey := authz.NewKeySubject(w.root.ID, ids.New(ids.Key), authz.ApplicationKey, []string{"admin.users.manage"}, true)
	if g, _ := az.AdminGrants(ctx, rootKey); g.Root() || !g.Nodes(permissions.AdminUsersManage).All || !g.Nodes(permissions.AdminNodesRead).Empty() {
		t.Fatal("a root creator's key is root or exceeds its scopes")
	}
}

// SPEC-0010 AC-02 (D5, D25, D30, S-01, T-A04): the grant rule. An actor
// lacking a key of the role is refused (403 role_permission_not_held), a
// node-restricted actor cannot create an unrestricted role or one on a
// node it lacks, an update is checked before and after, a delete needs the
// role's keys; assigning needs admin.users.manage and the role's keys;
// nobody assigns roles to themselves (an API key: its creator); a key acts
// with its scopes ∩ its creator's grants.
// AC: SPEC-0010 AC-02
func TestAttackRoleGrantRule(t *testing.T) {
	w := newRWorld(t)
	ctx := context.Background()
	manager := w.mustRole(authz.AllNodes(), permissions.AdminRolesManage, permissions.AdminUsersManage)
	serversA := w.mustRole(authz.OnNodes(w.nodeA), permissions.AdminServersRead, permissions.AdminServersSuspend)
	eve := w.holder("eve", manager, serversA)
	e := subj(eve)

	if _, err := w.role(e, authz.AllNodes(), permissions.AdminSettingsManage); problem.CodeOf(err) != apierrors.RolePermissionNotHeld {
		t.Fatalf("a key the actor lacks: %v", err)
	}
	if _, err := w.role(e, authz.AllNodes(), permissions.AdminServersRead); problem.CodeOf(err) != apierrors.RolePermissionNotHeld {
		t.Fatalf("restricted actor, unrestricted role: %v", err)
	}
	if _, err := w.role(e, authz.OnNodes(w.nodeA, w.nodeB), permissions.AdminServersRead); problem.CodeOf(err) != apierrors.RolePermissionNotHeld {
		t.Fatalf("a node the actor lacks: %v", err)
	}
	mine, err := w.role(e, authz.OnNodes(w.nodeA), permissions.AdminServersSuspend)
	if err != nil {
		t.Fatalf("a role inside the actor's grants: %v", err)
	}
	if mine.Nodes.All || !slices.Equal(mine.Nodes.NodeIDs, []string{w.nodeA}) || !slices.Equal(mine.Permissions, []string{"admin.servers.suspend"}) {
		t.Fatalf("created %+v", mine)
	}
	// The implication does not let a role exceed the actor: servers.delete
	// implies servers.read, which eve holds, but not servers.delete.
	if _, err := w.role(e, authz.OnNodes(w.nodeA), permissions.AdminServersDelete); problem.CodeOf(err) != apierrors.RolePermissionNotHeld {
		t.Fatalf("an implying key: %v", err)
	}
	// Update: before and after.
	wide := w.mustRole(authz.AllNodes(), permissions.AdminServersSuspend)
	desc := "x"
	if _, err := w.r.Update(ctx, e, wide.ID, authz.RoleInput{Description: &desc}); problem.CodeOf(err) != apierrors.RolePermissionNotHeld {
		t.Fatalf("edit of a role the actor does not dominate: %v", err)
	}
	onB := authz.OnNodes(w.nodeB)
	if _, err := w.r.Update(ctx, e, mine.ID, authz.RoleInput{Nodes: &onB}); problem.CodeOf(err) != apierrors.RolePermissionNotHeld {
		t.Fatalf("moving a role to a node the actor lacks: %v", err)
	}
	more := strs(permissions.AdminServersSuspend, permissions.AdminServersDelete)
	if _, err := w.r.Update(ctx, e, mine.ID, authz.RoleInput{Permissions: &more}); problem.CodeOf(err) != apierrors.RolePermissionNotHeld {
		t.Fatalf("widening a role beyond the actor: %v", err)
	}
	if err := w.r.Delete(ctx, e, wide.ID); problem.CodeOf(err) != apierrors.RolePermissionNotHeld {
		t.Fatalf("delete of a role the actor does not dominate: %v", err)
	}
	if err := w.r.Delete(ctx, e, mine.ID); err != nil {
		t.Fatalf("delete of an own role: %v", err)
	}
	// Assignment.
	frank := w.p.CreateUser("frank", false)
	if _, err := w.r.AssignRoles(ctx, e, frank.ID, []string{wide.ID}); problem.CodeOf(err) != apierrors.RolePermissionNotHeld {
		t.Fatalf("assigning a role the actor does not hold: %v", err)
	}
	if _, err := w.r.AssignRoles(ctx, e, frank.ID, []string{serversA.ID}); err != nil {
		t.Fatalf("assigning a held role: %v", err)
	}
	w.mustAssign(frank, serversA, wide)
	if _, err := w.r.AssignRoles(ctx, e, frank.ID, []string{serversA.ID}); problem.CodeOf(err) != apierrors.RolePermissionNotHeld {
		t.Fatalf("removing a role the actor does not hold: %v", err)
	}
	if _, err := w.r.AssignRoles(ctx, e, eve.ID, []string{manager.ID, serversA.ID, wide.ID}); !errors.Is(err, authz.ErrRoleSelf) {
		t.Fatalf("self-assignment: %v", err)
	}
	if _, err := w.r.AssignRoles(ctx, subj(w.root), w.root.ID, []string{wide.ID}); !errors.Is(err, authz.ErrRoleSelf) {
		t.Fatalf("root self-assignment: %v", err)
	}
	// Without the operation's key: 403 forbidden.
	plain := w.holder("plain", serversA)
	if _, err := w.role(subj(plain), authz.OnNodes(w.nodeA), permissions.AdminServersRead); problem.CodeOf(err) != apierrors.Forbidden {
		t.Fatalf("create without roles.manage: %v", err)
	}
	if _, err := w.r.AssignRoles(ctx, subj(plain), frank.ID, nil); problem.CodeOf(err) != apierrors.Forbidden {
		t.Fatalf("assign without users.manage: %v", err)
	}
	if _, err := w.r.List(ctx, subj(plain), "", 10); problem.CodeOf(err) != apierrors.Forbidden {
		t.Fatalf("list without roles.read: %v", err)
	}
	if _, err := w.r.Get(ctx, subj(eve), wide.ID); err != nil {
		t.Fatalf("roles.read is implied by roles.manage: %v", err)
	}
	// A role never grants root.
	if az := w.p.App.Authz; az.Has(ctx, subj(eve), permissions.AdminSettingsManage, authz.Admin()) {
		t.Fatal("a role holder holds a key no role gives")
	}
	// API keys: a root creator's key with only admin.roles.manage cannot
	// create a role with a key outside its scopes (never the root flag).
	rootKey := authz.NewKeySubject(w.root.ID, ids.New(ids.Key), authz.ApplicationKey, strs(permissions.AdminRolesManage), true)
	if _, err := w.role(rootKey, authz.AllNodes(), permissions.AdminUsersRead); problem.CodeOf(err) != apierrors.RolePermissionNotHeld {
		t.Fatalf("a root creator's key: %v", err)
	}
	if _, err := w.role(rootKey, authz.AllNodes(), permissions.AdminRolesRead); err != nil {
		t.Fatalf("a role inside the key's scopes: %v", err)
	}
	// An application key's self is its creator.
	keysRole := w.mustRole(authz.AllNodes(), permissions.AdminApiKeysManage)
	w.mustAssign(eve, manager, serversA, keysRole)
	eveKey := authz.NewKeySubject(eve.ID, ids.New(ids.Key), authz.ApplicationKey, strs(permissions.AdminUsersManage, permissions.AdminServersRead), false)
	if _, err := w.r.AssignRoles(ctx, eveKey, eve.ID, []string{manager.ID, serversA.ID}); !errors.Is(err, authz.ErrRoleSelf) {
		t.Fatalf("a key assigning its creator: %v", err)
	}
	if _, err := w.r.AssignRoles(ctx, eveKey, frank.ID, []string{wide.ID}); problem.CodeOf(err) != apierrors.RolePermissionNotHeld {
		t.Fatalf("a key beyond its creator's nodes: %v", err)
	}
	// Root dominates every role; a demoted root no longer does (the root
	// flag is read under the transaction's lock, not the request's).
	if _, err := w.p.Pool.Exec(ctx, "UPDATE auth.users SET root_admin = false WHERE id = $1", w.root.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := w.role(subj(w.root), authz.AllNodes(), permissions.AdminUsersRead); problem.CodeOf(err) == "" {
		t.Fatal("a demoted root still creates roles")
	}
}

// SPEC-0010 D1, D4, D24 (S-07, S-11): input checks, unique names and the
// limits (100 roles, 20 per user), role_in_use.
func TestRoleValidationAndLimits(t *testing.T) {
	w := newRWorld(t)
	ctx := context.Background()
	root := w.rootSubj()
	create := func(in authz.RoleInput) error {
		_, err := w.r.Create(ctx, root, in)
		return err
	}
	name := func(s string) *string { return &s }
	list := func(s ...string) *[]string { return &s }
	scope := func(all bool, nodes ...string) *authz.NodeScope { return &authz.NodeScope{All: all, NodeIDs: nodes} }
	wantPointers(t, create(authz.RoleInput{}), "/name", "/permissions")
	wantPointers(t, create(authz.RoleInput{Name: name(""), Permissions: list("admin.roles.read")}), "/name")
	wantPointers(t, create(authz.RoleInput{Name: name(strings.Repeat("ä", 65)), Permissions: list("admin.roles.read")}), "/name")
	wantPointers(t, create(authz.RoleInput{Name: name("tab\there"), Permissions: list("admin.roles.read")}), "/name")
	wantPointers(t, create(authz.RoleInput{Name: name("d"), Description: name(strings.Repeat("x", 1025)), Permissions: list("admin.roles.read")}), "/description")
	wantPointers(t, create(authz.RoleInput{Name: name("p"), Permissions: list()}), "/permissions")
	wantPointers(t, create(authz.RoleInput{Name: name("p"), Permissions: list("admin.roles.read", "server.console.read", "admin.nope", "admin.roles.read")}),
		"/permissions/1", "/permissions/2", "/permissions/3")
	many := make([]string, 65)
	for i := range many {
		many[i] = "admin.roles.read"
	}
	wantPointers(t, create(authz.RoleInput{Name: name("p"), Permissions: &many}), "/permissions")
	wantPointers(t, create(authz.RoleInput{Name: name("n"), Permissions: list("admin.servers.read"), Nodes: scope(false)}), "/nodes/node_ids")
	wantPointers(t, create(authz.RoleInput{Name: name("n"), Permissions: list("admin.servers.read"), Nodes: scope(true, w.nodeA)}), "/nodes/node_ids")
	wantPointers(t, create(authz.RoleInput{Name: name("n"), Permissions: list("admin.servers.read"), Nodes: scope(false, w.nodeA, "x", w.nodeA)}),
		"/nodes/node_ids/1", "/nodes/node_ids/2")
	wantPointers(t, create(authz.RoleInput{Name: name("n"), Permissions: list("admin.servers.read"), Nodes: scope(false, w.nodeA, ids.New(ids.Node))}), "/nodes/node_ids/1")
	// D4: a node-independent key needs an unrestricted role.
	wantPointers(t, create(authz.RoleInput{Name: name("n"), Permissions: list("admin.servers.read", "admin.eggs.read"), Nodes: scope(false, w.nodeA)}), "/nodes")
	r := w.mustRole(authz.OnNodes(w.nodeA), permissions.AdminServersRead)
	onlyEggs := []string{"admin.eggs.read"}
	if _, err := w.r.Update(ctx, root, r.ID, authz.RoleInput{Permissions: &onlyEggs}); problem.CodeOf(err) != apierrors.ValidationFailed {
		t.Fatalf("an update adding a node-independent key to a restricted role: %v", err)
	}
	if _, err := w.r.Update(ctx, root, r.ID, authz.RoleInput{}); problem.CodeOf(err) != apierrors.ValidationFailed {
		t.Fatalf("an empty update: %v", err)
	}
	if _, err := w.r.Update(ctx, root, ids.New(ids.Role), authz.RoleInput{Name: name("z")}); !errors.Is(err, authz.ErrRoleNotFound) {
		t.Fatalf("unknown role: %v", err)
	}
	if _, err := w.r.Get(ctx, root, "rol_bad"); !errors.Is(err, authz.ErrRoleNotFound) {
		t.Fatalf("malformed ID: %v", err)
	}
	// Unique names.
	if err := create(authz.RoleInput{Name: &r.Name, Permissions: list("admin.roles.read")}); !errors.Is(err, authz.ErrRoleNameTaken) {
		t.Fatalf("duplicate name: %v", err)
	}
	other := w.mustRole(authz.AllNodes(), permissions.AdminRolesRead)
	if _, err := w.r.Update(ctx, root, other.ID, authz.RoleInput{Name: &r.Name}); !errors.Is(err, authz.ErrRoleNameTaken) {
		t.Fatalf("rename to a taken name: %v", err)
	}
	// 20 roles per user.
	var twentyOne []string
	for range authz.MaxRolesPerUser + 1 {
		twentyOne = append(twentyOne, w.mustRole(authz.AllNodes(), permissions.AdminRolesRead).ID)
	}
	u := w.p.CreateUser("limited", false)
	if _, err := w.r.AssignRoles(ctx, root, u.ID, twentyOne); !errors.Is(err, authz.ErrRoleLimit) {
		t.Fatalf("21 roles: %v", err)
	}
	if _, err := w.r.AssignRoles(ctx, root, u.ID, twentyOne[:authz.MaxRolesPerUser]); err != nil {
		t.Fatalf("20 roles: %v", err)
	}
	if _, err := w.r.AssignRoles(ctx, root, u.ID, []string{ids.New(ids.Role)}); problem.CodeOf(err) != apierrors.ValidationFailed {
		t.Fatalf("an unknown role: %v", err)
	}
	if _, err := w.r.AssignRoles(ctx, root, u.ID, []string{twentyOne[0], twentyOne[0]}); problem.CodeOf(err) != apierrors.ValidationFailed {
		t.Fatalf("a duplicate role: %v", err)
	}
	if _, err := w.r.AssignRoles(ctx, root, ids.New(ids.User), []string{twentyOne[0]}); problem.CodeOf(err) != apierrors.NotFound {
		t.Fatalf("an unknown user: %v", err)
	}
	// role_in_use, then deletable once unassigned.
	if err := w.r.Delete(ctx, root, twentyOne[0]); !errors.Is(err, authz.ErrRoleInUse) {
		t.Fatalf("delete of an assigned role: %v", err)
	}
	if _, err := w.r.AssignRoles(ctx, root, u.ID, nil); err != nil {
		t.Fatal(err)
	}
	if err := w.r.Delete(ctx, root, twentyOne[0]); err != nil {
		t.Fatalf("delete of an unassigned role: %v", err)
	}
	// 100 roles per instance.
	var n int
	if err := w.p.Pool.QueryRow(ctx, "SELECT count(*) FROM authz.roles").Scan(&n); err != nil {
		t.Fatal(err)
	}
	for range authz.MaxRoles - n {
		w.mustRole(authz.AllNodes(), permissions.AdminRolesRead)
	}
	if _, err := w.role(root, authz.AllNodes(), permissions.AdminRolesRead); !errors.Is(err, authz.ErrRoleLimit) {
		t.Fatalf("role 101: %v", err)
	}
	// The list pages in name order through every role.
	var seen []string
	after := ""
	for {
		page, err := w.r.List(ctx, root, after, 30)
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range page {
			seen = append(seen, r.Name)
		}
		if len(page) < 30 {
			break
		}
		after = page[len(page)-1].ID
	}
	if len(seen) != authz.MaxRoles || !slices.IsSorted(seen) {
		t.Fatalf("listed %d roles, sorted %v", len(seen), slices.IsSorted(seen))
	}
	if _, err := w.r.List(ctx, root, ids.New(ids.Role), 10); problem.CodeOf(err) != apierrors.ValidationFailed {
		t.Fatalf("a cursor of no role: %v", err)
	}
}

// failingRecorder fails every event, so the write's transaction rolls back.
type failingRecorder struct{}

func (failingRecorder) Record(context.Context, pgx.Tx, activity.Event, ...activity.RecordOption) error {
	return errors.New("recorder down")
}

// SPEC-0010 AC-02 (D6, S-03, T-D02): every assignment change and every
// change of a role's permissions or nodes bumps the affected users'
// auth_version and records their user revocation in the change
// transaction (a rolled back change bumps nothing); name and description
// changes and no-op assignments revoke nobody; a holder's session ends.
// AC: SPEC-0010 AC-02
func TestAttackRoleRevocation(t *testing.T) {
	w := newRWorld(t)
	ctx := context.Background()
	root := w.rootSubj()
	r := w.mustRole(authz.OnNodes(w.nodeA), permissions.AdminServersRead)
	u := w.p.CreateUser("revoked", false)
	v := w.authVersion(u.ID)
	cookie := w.p.Login(u)

	bumped := func(what string) {
		t.Helper()
		next := w.authVersion(u.ID)
		if next != v+1 || w.userEntries(u.ID, next) != 1 {
			t.Fatalf("%s: auth_version %d → %d, %d revocations", what, v, next, w.userEntries(u.ID, next))
		}
		v = next
	}
	unchanged := func(what string) {
		t.Helper()
		if got := w.authVersion(u.ID); got != v {
			t.Fatalf("%s bumped auth_version %d → %d", what, v, got)
		}
	}
	w.mustAssign(u, r)
	bumped("assign")
	if _, _, err := w.p.App.Auth.Authenticate(ctx, secret.New(cookie)); !errors.Is(err, auth.ErrUnauthorized) {
		t.Fatalf("the holder's session survived the assignment: %v", err)
	}
	w.mustAssign(u, r)
	unchanged("a no-op assignment")
	desc, name := "new description", "renamed"
	if _, err := w.r.Update(ctx, root, r.ID, authz.RoleInput{Description: &desc, Name: &name}); err != nil {
		t.Fatal(err)
	}
	unchanged("a name and description change")
	perms := strs(permissions.AdminServersRead, permissions.AdminServersSuspend)
	if _, err := w.r.Update(ctx, root, r.ID, authz.RoleInput{Permissions: &perms}); err != nil {
		t.Fatal(err)
	}
	bumped("a permission change")
	both := authz.OnNodes(w.nodeA, w.nodeB)
	if _, err := w.r.Update(ctx, root, r.ID, authz.RoleInput{Nodes: &both}); err != nil {
		t.Fatal(err)
	}
	bumped("a node change")
	// A change that fails inside its transaction (the event cannot be
	// recorded) changes nothing and revokes nobody.
	w.r.SetRecorder(failingRecorder{})
	if _, err := w.r.AssignRoles(ctx, root, u.ID, nil); err == nil {
		t.Fatal("assignment without its event")
	}
	all := authz.AllNodes()
	if _, err := w.r.Update(ctx, root, r.ID, authz.RoleInput{Nodes: &all}); err == nil {
		t.Fatal("update without its event")
	}
	w.r.SetRecorder(w.p.App.Recorder)
	unchanged("a rolled back change")
	if got, _ := w.r.Get(ctx, root, r.ID); got.Nodes.All || got.UserCount != 1 {
		t.Fatalf("a rolled back change was kept: %+v", got)
	}
	w.mustAssign(u)
	bumped("removal")
	if g, _ := w.p.App.Authz.AdminGrants(ctx, subj(u)); len(g.Permissions()) != 0 {
		t.Fatal("grants after removal")
	}
}

// SPEC-0010 D52 (T-A04): changing the permissions or nodes of a role with
// holders needs the actor to dominate every holder, their server-scope
// access included; a root holder needs a root actor; a name change and a
// holder-free role need only the grant rule.
func TestAttackRoleHolderDominance(t *testing.T) {
	w := newRWorld(t)
	ctx := context.Background()
	manager := w.mustRole(authz.AllNodes(), permissions.AdminRolesManage)
	serversA := w.mustRole(authz.OnNodes(w.nodeA), permissions.AdminServersRead, permissions.AdminServersSuspend)
	nodesB := w.mustRole(authz.OnNodes(w.nodeB), permissions.AdminNodesManage)
	actor := w.holder("actor", manager, serversA)
	a := subj(actor)
	shared := w.mustRole(authz.OnNodes(w.nodeA), permissions.AdminServersRead, permissions.AdminServersSuspend)

	// A holder with a key the actor lacks (nodes.manage on B).
	stronger := w.holder("stronger", shared, nodesB)
	narrow := strs(permissions.AdminServersRead)
	if _, err := w.r.Update(ctx, a, shared.ID, authz.RoleInput{Permissions: &narrow}); !errors.Is(err, authz.ErrRoleHolderNotDominated) {
		t.Fatalf("narrowing a stronger holder's role: %v", err)
	}
	name := "renamed shared"
	if _, err := w.r.Update(ctx, a, shared.ID, authz.RoleInput{Name: &name}); err != nil {
		t.Fatalf("a rename needs no dominance: %v", err)
	}
	w.mustAssign(stronger, shared)
	if _, err := w.r.Update(ctx, a, shared.ID, authz.RoleInput{Permissions: &narrow}); err != nil {
		t.Fatalf("narrowing a dominated holder's role: %v", err)
	}
	// Server-scope access counts (D52): a holder owning a server on node B.
	d := w.p.EnrollNode("node-c")
	cookie := w.p.Login(w.root)
	owner := w.holder("owner", shared)
	w.p.CreateServer(cookie, d.NodeID, owner.ID)
	both := strs(permissions.AdminServersRead, permissions.AdminServersSuspend)
	if _, err := w.r.Update(ctx, a, shared.ID, authz.RoleInput{Permissions: &both}); !errors.Is(err, authz.ErrRoleHolderNotDominated) {
		t.Fatalf("a holder owning a server on a node the actor lacks: %v", err)
	}
	ok, err := authz.DominatesUser(ctx, w.p.Pool, nil, mustGrants(t, w, w.rootSubj()), owner.ID, false)
	if err != nil || !ok {
		t.Fatalf("root dominates: %v %v", ok, err)
	}
	// A root holder needs a root actor.
	if _, err := w.r.AssignRoles(ctx, w.rootSubj(), owner.ID, nil); err != nil {
		t.Fatal(err)
	}
	other := w.p.CreateUser("otherroot", true)
	w.mustAssign(other, shared)
	if _, err := w.r.Update(ctx, a, shared.ID, authz.RoleInput{Permissions: &both}); !errors.Is(err, authz.ErrRoleHolderNotDominated) {
		t.Fatalf("a root holder: %v", err)
	}
	if _, err := w.r.Update(ctx, w.rootSubj(), shared.ID, authz.RoleInput{Permissions: &both}); err != nil {
		t.Fatalf("root edits any role: %v", err)
	}
}

func mustGrants(t *testing.T, w *rworld, s authz.Subject) authz.AdminGrants {
	t.Helper()
	g, err := w.p.App.Authz.AdminGrants(context.Background(), s)
	if err != nil {
		t.Fatal(err)
	}
	return g
}

// SPEC-0008 D6, SPEC-0010 D50: the role writes record admin:role.create,
// admin:role.update (changed field names), admin:role.delete and
// admin:user.role-assign / admin:user.role-remove (user and role subjects)
// with the actor and the request's origin.
func TestRoleEvents(t *testing.T) {
	w := newRWorld(t)
	ctx := authz.WithClient(context.Background(), authz.Client{UserAgent: "halvo-role-test/1"})
	root := w.rootSubj()
	before := activitytest.LastID(t, w.p.Pool)
	name := "events"
	keys := strs(permissions.AdminRolesRead)
	r, err := w.r.Create(ctx, root, authz.RoleInput{Name: &name, Permissions: &keys})
	if err != nil {
		t.Fatal(err)
	}
	activitytest.AssertOne(t, w.p.Pool, activity.AdminRoleCreate, activitytest.After(before), activitytest.HasSubject("role", r.ID),
		activitytest.Actor(activity.UserActor, w.root.ID), activitytest.Admin(true), activitytest.Props(map[string]any{"name": "events"}))
	desc := "d"
	if _, err := w.r.Update(ctx, root, r.ID, authz.RoleInput{Description: &desc, Permissions: &keys}); err != nil {
		t.Fatal(err)
	}
	activitytest.AssertOne(t, w.p.Pool, activity.AdminRoleUpdate, activitytest.After(before), activitytest.HasSubject("role", r.ID),
		activitytest.Props(map[string]any{"changed": []any{"description"}}))
	u := w.p.CreateUser("evented", false)
	w.mustAssign(u, r)
	activitytest.AssertOne(t, w.p.Pool, activity.AdminUserRoleAssign, activitytest.After(before), activitytest.HasSubject("user", u.ID), activitytest.HasSubject("role", r.ID))
	w.mustAssign(u)
	activitytest.AssertOne(t, w.p.Pool, activity.AdminUserRoleRemove, activitytest.After(before), activitytest.HasSubject("user", u.ID), activitytest.HasSubject("role", r.ID))
	key := authz.NewKeySubject(w.root.ID, ids.New(ids.Key), authz.ApplicationKey, strs(permissions.AdminRolesManage), true)
	if err := w.r.Delete(ctx, key, r.ID); err != nil {
		t.Fatal(err)
	}
	activitytest.AssertOne(t, w.p.Pool, activity.AdminRoleDelete, activitytest.After(before), activitytest.HasSubject("role", r.ID),
		activitytest.Actor(activity.APIKeyActor, key.Key.ID()), activitytest.Props(map[string]any{"name": "events"}))
	// A no-op update records nothing.
	other := w.mustRole(authz.AllNodes(), permissions.AdminRolesRead)
	mark := activitytest.LastID(t, w.p.Pool)
	if _, err := w.r.Update(ctx, root, other.ID, authz.RoleInput{Name: &other.Name}); err != nil {
		t.Fatal(err)
	}
	activitytest.AssertNotRecorded(t, w.p.Pool, activity.AdminRoleUpdate, activitytest.After(mark))
}

// SPEC-0009 AC-20, role part (D40, D82; TASK-0091 AC-4): under
// auth.mfa_required = admins a role grant to a logged-in user without a
// factor ends the session (auth_version), the next login is
// mfa_setup_required, and a session found holding a role without a factor
// drops to mfa_setup_required at its next request even without a bump.
// AC: SPEC-0009 AC-20
func TestRoleGrantDropsToMfaSetup(t *testing.T) {
	w := newRWorld(t)
	ctx := context.Background()
	w.p.App.Auth.SetPolicy(func(context.Context, db.DBTX) (auth.Policy, error) {
		return auth.Policy{MfaRequired: auth.MfaRequiredAdmins, PasswordLogin: true}, nil
	})
	r := w.mustRole(authz.AllNodes(), permissions.AdminRolesRead)
	u := w.p.CreateUser("covered", false)
	cookie := w.p.Login(u)
	sess, _, err := w.p.App.Auth.Authenticate(ctx, secret.New(cookie))
	if err != nil || sess.State != auth.StateAuthenticated {
		t.Fatalf("before the grant: %+v %v", sess.State, err)
	}
	if covered, err := w.p.App.Auth.Covered(ctx, nil, sess.User); err != nil || covered {
		t.Fatalf("covered before the grant: %v %v", covered, err)
	}
	w.mustAssign(u, r)
	if _, _, err := w.p.App.Auth.Authenticate(ctx, secret.New(cookie)); !errors.Is(err, auth.ErrUnauthorized) {
		t.Fatalf("the session survived the role grant: %v", err)
	}
	if ok, err := w.p.App.Auth.Compliant(ctx, nil, sess.User); err != nil || ok {
		t.Fatalf("a role holder without a factor complies: %v %v", ok, err)
	}
	res := w.p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/client/auth/login", Body: map[string]string{"identifier": u.Username, "password": u.Password}})
	var state struct {
		State string `json:"state"`
	}
	res.JSON(t, &state)
	if state.State != auth.StateMfaSetupRequired {
		t.Fatalf("login after the grant: %d %s", res.Status, res.Body)
	}
	// Without a bump (a role row written behind the writer's back): the
	// next request drops the authenticated session.
	v := w.p.CreateUser("covered2", false)
	cookie = w.p.Login(v)
	if _, err := w.p.Pool.Exec(ctx, "INSERT INTO authz.user_roles (user_id, role_id, created_at) VALUES ($1, $2, now())", v.ID, r.ID); err != nil {
		t.Fatal(err)
	}
	dropped, _, err := w.p.App.Auth.Authenticate(ctx, secret.New(cookie))
	if err != nil || dropped.State != auth.StateMfaSetupRequired {
		t.Fatalf("a role holder's session: %+v %v", dropped.State, err)
	}
	// Root admins stay covered, others are not.
	if covered, _ := w.p.App.Auth.Covered(ctx, nil, auth.User{ID: w.root.ID, RootAdmin: true}); !covered {
		t.Fatal("root not covered")
	}
	plain := w.p.CreateUser("plain", false)
	if covered, _ := w.p.App.Auth.Covered(ctx, nil, auth.User{ID: plain.ID}); covered {
		t.Fatal("a user without a role is covered")
	}
}

// S-11 (D1, D24, D58): two concurrent creations at 99 roles leave exactly
// 100; an assignment that commits between an update's holder read and its
// role lock is caught (the update starts again and revokes the new holder
// too); concurrent updates and assignments never deadlock.
func TestRoleConcurrency(t *testing.T) {
	w := newRWorld(t)
	ctx := context.Background()
	root := w.rootSubj()
	for range authz.MaxRoles - 1 {
		w.mustRole(authz.AllNodes(), permissions.AdminRolesRead)
	}
	var wg sync.WaitGroup
	errs := make([]error, 2)
	for i := range errs {
		wg.Go(func() {
			name := fmt.Sprintf("racer-%d", i)
			keys := strs(permissions.AdminRolesRead)
			_, errs[i] = w.r.Create(ctx, root, authz.RoleInput{Name: &name, Permissions: &keys})
		})
	}
	wg.Wait()
	if (errs[0] == nil) == (errs[1] == nil) || (!errors.Is(errs[0], authz.ErrRoleLimit) && !errors.Is(errs[1], authz.ErrRoleLimit)) {
		t.Fatalf("concurrent creations at the limit: %v, %v", errs[0], errs[1])
	}
	if _, err := w.p.Pool.Exec(ctx, "DELETE FROM authz.roles WHERE name LIKE 'role-%'"); err != nil {
		t.Fatal(err)
	}

	// An assignment between the holder read and the role lock.
	r := w.mustRole(authz.AllNodes(), permissions.AdminRolesRead)
	first := w.holder("first", r)
	late := w.p.CreateUser("late", false)
	v := w.authVersion(late.ID)
	paused, resume := make(chan struct{}), make(chan struct{})
	var once sync.Once
	w.r.Hooks.Set(func(ctx context.Context, point string) {
		if point == authz.HookRoleHolders && ctx.Value(updateKey{}) != nil {
			once.Do(func() {
				close(paused)
				<-resume
			})
		}
	})
	done := make(chan error, 1)
	go func() {
		keys := strs(permissions.AdminRolesRead, permissions.AdminRolesManage)
		_, err := w.r.Update(context.WithValue(ctx, updateKey{}, true), root, r.ID, authz.RoleInput{Permissions: &keys})
		done <- err
	}()
	<-paused
	w.mustAssign(late, r)
	close(resume)
	if err := <-done; err != nil {
		t.Fatalf("update after a concurrent assignment: %v", err)
	}
	w.r.Hooks.Set(nil)
	if got := w.authVersion(late.ID); got != v+2 {
		t.Fatalf("the late holder was not revoked by the update: %d → %d", v, got)
	}
	if got := w.userEntries(first.ID, w.authVersion(first.ID)); got != 1 {
		t.Fatalf("the first holder's revocation: %d entries", got)
	}

	// Mixed updates and assignments never deadlock (each finishes).
	users := []paneltest.User{w.p.CreateUser("mixed1", false), w.p.CreateUser("mixed2", false), w.p.CreateUser("mixed3", false)}
	roles := []authz.Role{w.mustRole(authz.AllNodes(), permissions.AdminRolesRead), w.mustRole(authz.AllNodes(), permissions.AdminRolesRead)}
	deadline, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	var mixed sync.WaitGroup
	failures := make(chan error, 64)
	for i := range 8 {
		mixed.Go(func() {
			for j := range 5 {
				var err error
				if (i+j)%2 == 0 {
					desc := fmt.Sprintf("d%d-%d", i, j)
					keys := strs(permissions.AdminRolesRead)
					if j%2 == 0 {
						keys = strs(permissions.AdminRolesRead, permissions.AdminRolesManage)
					}
					_, err = w.r.Update(deadline, root, roles[(i+j)%2].ID, authz.RoleInput{Description: &desc, Permissions: &keys})
				} else {
					_, err = w.r.AssignRoles(deadline, root, users[(i+j)%3].ID, roleIDs(roles[:(i+j)%3%2+1]...))
				}
				if err != nil && problem.CodeOf(err) != apierrors.Conflict {
					failures <- err
				}
			}
		})
	}
	mixed.Wait()
	close(failures)
	for err := range failures {
		t.Errorf("mixed role writes: %v", err)
	}
}

type updateKey struct{}

// 00079 goes down (dropping both tables) and up again with role data.
func TestRoleMigrationRoundtrip(t *testing.T) {
	ctx := context.Background()
	url := paneltest.EmptyDatabaseURL(t)
	pool := paneltest.PoolFor(t, url)
	if err := migrations.Apply(ctx, pool, nil); err != nil {
		t.Fatal(err)
	}
	p := paneltest.New(t, paneltest.Options{DBURL: url})
	u := p.CreateUser("role-migrator", false)
	id := ids.New(ids.Role)
	if _, err := pool.Exec(ctx, `INSERT INTO authz.roles (id, name, permissions, created_at, updated_at) VALUES ($1, 'm', '{admin.roles.read}', now(), now())`, id); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO authz.user_roles (user_id, role_id, created_at) VALUES ($1, $2, now())`, u.ID, id); err != nil {
		t.Fatal(err)
	}
	// The checks hold.
	for _, bad := range []string{
		`INSERT INTO authz.roles (id, name, permissions, created_at, updated_at) VALUES ('rol_x', 'x', '{a}', now(), now())`,
		`INSERT INTO authz.roles (id, name, permissions, created_at, updated_at) VALUES ('` + ids.New(ids.Role) + `', 'm', '{a}', now(), now())`,
		`INSERT INTO authz.roles (id, name, permissions, created_at, updated_at) VALUES ('` + ids.New(ids.Role) + `', 'e', '{}', now(), now())`,
		`INSERT INTO authz.roles (id, name, permissions, node_ids, created_at, updated_at) VALUES ('` + ids.New(ids.Role) + `', 'n', '{a}', '{}', now(), now())`,
		`DELETE FROM authz.roles WHERE id = '` + id + `'`,
	} {
		if _, err := pool.Exec(ctx, bad); err == nil {
			t.Fatalf("accepted: %s", bad)
		}
	}
	sqlDB := stdlib.OpenDBFromPool(pool)
	t.Cleanup(func() { _ = sqlDB.Close() })
	provider, err := goose.NewProvider(goose.DialectPostgres, sqlDB, migrations.FS(),
		goose.WithTableName("platform_goose_version"), goose.WithDisableGlobalRegistry(true))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := provider.DownTo(ctx, 78); err != nil {
		t.Fatalf("down to 00078: %v", err)
	}
	var gone bool
	if err := pool.QueryRow(ctx, `SELECT to_regclass('authz.roles') IS NULL AND to_regclass('authz.user_roles') IS NULL`).Scan(&gone); err != nil || !gone {
		t.Fatalf("00079 left state behind (%v)", err)
	}
	if _, err := provider.Up(ctx); err != nil {
		t.Fatalf("up again: %v", err)
	}
	if roles, err := p.App.Roles.UserRoles(ctx, nil, u.ID); err != nil || len(roles) != 0 {
		t.Fatalf("roles after a roundtrip: %v %v", roles, err)
	}
	// Deleting a user drops its assignments.
	if _, err := pool.Exec(ctx, `INSERT INTO authz.roles (id, name, permissions, created_at, updated_at) VALUES ($1, 'm', '{admin.roles.read}', now(), now())`, id); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO authz.user_roles (user_id, role_id, created_at) VALUES ($1, $2, now())`, u.ID, id); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, "DELETE FROM auth.users WHERE id = $1", u.ID); err != nil {
		t.Fatalf("delete a role holder: %v", err)
	}
}

// rv0091 P2 (SPEC-0010 D25, D30, D52): an application key carries its
// creator's user ID but narrower grants and never the creator's root flag,
// so changing a role its creator holds needs the key to dominate the
// creator like every other holder: a key that does not is refused with
// target_not_dominated, the role is unchanged and nobody is revoked. A
// human editing a role it holds itself is not compared with itself.
func TestAttackKeyCreatorIsAHolderLikeAnyOther(t *testing.T) {
	w := newRWorld(t)
	ctx := context.Background()
	for _, c := range []struct {
		name string
		root bool
	}{{"root creator", true}, {"role creator", false}} {
		t.Run(c.name, func(t *testing.T) {
			role := w.mustRole(authz.AllNodes(), permissions.AdminServersRead, permissions.AdminServersSuspend)
			creator := w.p.CreateUser(strings.ReplaceAll(c.name, " ", "-"), c.root)
			held := []authz.Role{role}
			if !c.root {
				// Grants outside the key's scopes: roles.manage for the key,
				// nodes.manage the key lacks.
				held = append(held, w.mustRole(authz.AllNodes(), permissions.AdminRolesManage, permissions.AdminApiKeysManage, permissions.AdminNodesManage))
			}
			w.mustAssign(creator, held...)
			key := authz.NewKeySubject(creator.ID, ids.New(ids.Key), authz.ApplicationKey, strs(permissions.AdminRolesManage, permissions.AdminServersSuspend), c.root)
			g := mustGrants(t, w, key)
			if ok, err := authz.DominatesUser(ctx, w.p.Pool, nil, g, creator.ID, c.root); err != nil || ok {
				t.Fatalf("the key dominates its creator: %v %v", ok, err)
			}
			v := w.authVersion(creator.ID)
			narrow := strs(permissions.AdminServersRead)
			if _, err := w.r.Update(ctx, key, role.ID, authz.RoleInput{Permissions: &narrow}); !errors.Is(err, authz.ErrRoleHolderNotDominated) {
				t.Fatalf("a key narrowed its creator's role: %v", err)
			}
			if got, _ := w.r.Get(ctx, w.rootSubj(), role.ID); !slices.Equal(got.Permissions, strs(permissions.AdminServersRead, permissions.AdminServersSuspend)) {
				t.Fatalf("the role changed: %v", got.Permissions)
			}
			if got := w.authVersion(creator.ID); got != v || w.userEntries(creator.ID, v+1) != 0 {
				t.Fatalf("the creator was revoked: %d → %d", v, got)
			}
			// The creator's own session (a human actor holding the role)
			// is not compared with itself.
			if !c.root {
				if _, err := w.r.Update(ctx, subj(creator), role.ID, authz.RoleInput{Permissions: &narrow}); err != nil {
					t.Fatalf("the creator narrowing its own role: %v", err)
				}
				if w.authVersion(creator.ID) != v+1 {
					t.Fatal("the creator's own change did not revoke it")
				}
			}
		})
	}
}

// rv0091 probe, converted by TASK-0092 (SPEC-0010 D4, D27; coordinator
// msg_de639055b365): a node-restricted role holding every node-scoped key
// still passes no node-independent admin check; on the converted admin
// routes it gets 200 with only its node's rows, and 404 for a resource of
// another node.
func TestAttackRestrictedRoleConvertedChecks(t *testing.T) {
	w := newRWorld(t)
	ctx := context.Background()
	var keys []permissions.Permission
	for _, k := range permissions.All() {
		if authz.NodeScoped(k) && authz.GrantableToAdminRoles(k) {
			keys = append(keys, k)
		}
	}
	user := w.holder("restricted", w.mustRole(authz.OnNodes(w.nodeA), keys...))
	for _, k := range permissions.All() {
		if d, _ := permissions.Describe(k); d.Scope == permissions.AdminScope && w.p.App.Authz.Has(ctx, subj(user), k, authz.Admin()) {
			t.Errorf("a restricted role passed the node-independent check of %s", k)
		}
	}
	cookie := w.p.Login(user)
	get := func(route string) paneltest.Response {
		t.Helper()
		return w.p.Do(paneltest.Request{Method: http.MethodGet, Path: route, Cookie: cookie})
	}
	nodeIDs := func(res paneltest.Response, key string) []string {
		t.Helper()
		var body struct {
			Data []map[string]any `json:"data"`
		}
		res.JSON(t, &body)
		var out []string
		for _, e := range body.Data {
			s, _ := e[key].(string)
			out = append(out, s)
		}
		return out
	}
	if res := get("/api/application/nodes"); res.Status != http.StatusOK || !slices.Equal(nodeIDs(res, "id"), []string{w.nodeA}) {
		t.Errorf("a restricted role on /api/application/nodes: %d %s", res.Status, res.Body)
	}
	// No server exists here; the node scoping of server rows is
	// TestAttackNodeScopedAdminCallers (internal/panel/admin/http).
	if res := get("/api/application/servers"); res.Status != http.StatusOK || len(nodeIDs(res, "id")) != 0 {
		t.Errorf("a restricted role on /api/application/servers: %d %s", res.Status, res.Body)
	}
	if res := get("/api/application/nodes/" + w.nodeA + "/allocations"); res.Status != http.StatusOK {
		t.Errorf("a restricted role on node A's allocations: %d %s", res.Status, res.Body)
	}
	for _, route := range []string{"/api/application/nodes/" + w.nodeB, "/api/application/nodes/" + w.nodeB + "/allocations",
		"/api/application/nodes/" + w.nodeB + "/server-tombstones", "/api/application/servers?node_id=" + w.nodeB} {
		res := get(route)
		if strings.Contains(route, "?") {
			if res.Status != http.StatusOK || len(nodeIDs(res, "id")) != 0 {
				t.Errorf("a restricted role on %s: %d %s, want an empty page", route, res.Status, res.Body)
			}
			continue
		}
		if res.Status != http.StatusNotFound {
			t.Errorf("a restricted role on %s (another node): %d %s, want 404", route, res.Status, res.Body)
		}
	}
}

// Get and List tell when a role was last changed.
//
// Task: TASK-0528 AC-04
func TestRoleUpdatedAt(t *testing.T) {
	w := newRWorld(t)
	ctx := context.Background()
	role := w.mustRole(authz.AllNodes(), permissions.AdminRolesRead)
	read := func() authz.Role {
		t.Helper()
		got, err := w.r.Get(ctx, w.rootSubj(), role.ID)
		if err != nil {
			t.Fatal(err)
		}
		list, err := w.r.List(ctx, w.rootSubj(), "", 1)
		if err != nil {
			t.Fatal(err)
		}
		if len(list) != 1 || !list[0].UpdatedAt.Equal(got.UpdatedAt) || !list[0].CreatedAt.Equal(role.CreatedAt) {
			t.Errorf("the list has %+v, the single read %+v", list, got)
		}
		return got
	}
	if got := read(); !got.UpdatedAt.Equal(role.CreatedAt) {
		t.Errorf("a new role: %v, created %v", got.UpdatedAt, role.CreatedAt)
	}
	w.p.Clock.Advance(time.Hour)
	desc := "changed"
	if _, err := w.r.Update(ctx, w.rootSubj(), role.ID, authz.RoleInput{Description: &desc}); err != nil {
		t.Fatal(err)
	}
	if got := read(); !got.UpdatedAt.Equal(role.CreatedAt.Add(time.Hour)) {
		t.Errorf("after an update: %v, created %v", got.UpdatedAt, role.CreatedAt)
	}
}

// An update can compute the permissions from those that the role has under its
// lock. What another update took away in between does not come back, and the
// result has the checks and the consequences of a list in the request.
//
// Task: TASK-0528 AC-04 (S-01, S-03, T-A04)
func TestAttackRolePermissionsFromStored(t *testing.T) {
	w := newRWorld(t)
	ctx := context.Background()
	scope := authz.OnNodes(w.nodeA)
	with := func(add ...permissions.Permission) func([]string) []string {
		return func(stored []string) []string { return append(stored, strs(add...)...) }
	}
	without := func(p permissions.Permission) func([]string) []string {
		return func(stored []string) []string {
			return slices.DeleteFunc(stored, func(key string) bool { return key == string(p) })
		}
	}
	stored := func(r authz.Role) []string {
		t.Helper()
		got, err := w.r.Get(ctx, w.rootSubj(), r.ID)
		if err != nil {
			t.Fatal(err)
		}
		return got.Permissions
	}
	manager := w.mustRole(authz.AllNodes(), permissions.AdminRolesManage)
	held := w.mustRole(scope, permissions.AdminServersRead, permissions.AdminServersSuspend, permissions.AdminServersDetails)
	actor := subj(w.holder("actor", manager, held))

	// Another update between the read of the holders and the lock.
	r := w.mustRole(scope, permissions.AdminServersRead, permissions.AdminServersSuspend)
	holder := w.holder("holder", r)
	less := strs(permissions.AdminServersRead)
	var once sync.Once
	w.r.Hooks.Set(func(ctx context.Context, point string) {
		if point == authz.HookRoleHolders && ctx.Value(updateKey{}) != nil {
			once.Do(func() {
				if _, err := w.r.Update(context.WithoutCancel(t.Context()), w.rootSubj(), r.ID, authz.RoleInput{Permissions: &less}); err != nil {
					t.Error(err)
				}
			})
		}
	})
	got, err := w.r.Update(context.WithValue(ctx, updateKey{}, true), actor, r.ID, authz.RoleInput{PermissionsFrom: with(permissions.AdminServersDetails)})
	w.r.Hooks.Set(nil)
	want := strs(permissions.AdminServersRead, permissions.AdminServersDetails)
	slices.Sort(want)
	for what, list := range map[string][]string{"answer": got.Permissions, "stored": stored(r)} {
		if list = slices.Sorted(slices.Values(list)); err != nil || !slices.Equal(list, want) {
			t.Errorf("%s after another update: %v %v, want %v", what, list, err, want)
		}
	}

	// A holder who loses a permission is revoked; the same result revokes nobody.
	v := w.authVersion(holder.ID)
	cookie := w.p.Login(holder)
	same := func(stored []string) []string { return stored }
	if _, err := w.r.Update(ctx, actor, r.ID, authz.RoleInput{PermissionsFrom: same}); err != nil {
		t.Fatal(err)
	}
	if now := w.authVersion(holder.ID); now != v {
		t.Errorf("the same permissions revoked the holder: %d → %d", v, now)
	}
	if _, err := w.r.Update(ctx, actor, r.ID, authz.RoleInput{PermissionsFrom: without(permissions.AdminServersDetails)}); err != nil {
		t.Fatal(err)
	}
	if now := w.authVersion(holder.ID); now != v+1 || w.userEntries(holder.ID, now) != 1 {
		t.Errorf("a lost permission: auth_version %d → %d, %d revocations", v, now, w.userEntries(holder.ID, now))
	}
	if _, _, err := w.p.App.Auth.Authenticate(ctx, secret.New(cookie)); !errors.Is(err, auth.ErrUnauthorized) {
		t.Errorf("the session of the holder survived: %v", err)
	}

	// Refusals change nothing and revoke nobody.
	before, v := stored(r), w.authVersion(holder.ID)
	refused := func(what string, in authz.RoleInput, check func(error)) {
		t.Helper()
		_, err := w.r.Update(ctx, actor, r.ID, in)
		check(err)
		if now := stored(r); !slices.Equal(now, before) || w.authVersion(holder.ID) != v {
			t.Errorf("%s: %v, was %v, auth_version %d → %d", what, now, before, v, w.authVersion(holder.ID))
		}
	}
	is := func(target error) func(error) {
		return func(err error) {
			t.Helper()
			if !errors.Is(err, target) {
				t.Errorf("%v, want %v", err, target)
			}
		}
	}
	at := func(pointers ...string) func(error) {
		return func(err error) { t.Helper(); wantPointers(t, err, pointers...) }
	}
	refused("a permission that the actor lacks", authz.RoleInput{PermissionsFrom: with(permissions.AdminServersDelete)}, is(authz.ErrRolePermissionNotHeld))
	refused("no permission", authz.RoleInput{PermissionsFrom: func([]string) []string { return nil }}, at("/permissions"))
	refused("one twice", authz.RoleInput{PermissionsFrom: with(permissions.AdminServersRead)}, at("/permissions/1"))
	refused("an unknown one", authz.RoleInput{PermissionsFrom: func([]string) []string { return []string{"admin.everything"} }}, at("/permissions/0"))
	refused("both", authz.RoleInput{Permissions: &less, PermissionsFrom: same}, at("/permissions"))
	w.holder("stronger", r, w.mustRole(authz.OnNodes(w.nodeB), permissions.AdminNodesManage))
	refused("a holder with more rights", authz.RoleInput{PermissionsFrom: with(permissions.AdminServersSuspend)}, is(authz.ErrRoleHolderNotDominated))
	name := "new"
	_, err = w.r.Create(ctx, w.rootSubj(), authz.RoleInput{Name: &name, PermissionsFrom: with(permissions.AdminServersRead)})
	wantPointers(t, err, "/permissions")
}
