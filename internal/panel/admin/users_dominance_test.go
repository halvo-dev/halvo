package admin_test

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/halvo/halvo/internal/panel/auth"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/paneltest"
)

// TASK-0228 (PANEL-03, SPEC-0010 D25/D52): the dominance check of SetRoles
// under the account locks reads the actor's committed grants, never the
// request's grant cache. The request primes the cache while the actor still
// dominates the target; another admin then removes the actor's powerful
// role; the role change in the same request is target_not_dominated and
// assigns nothing.
func TestSetRolesDominanceIgnoresRequestCache(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	bg := context.Background()
	root := p.CreateUser("root", true)
	rootSubj := authz.Subject{UserID: root.ID, RootAdmin: true}
	nodeA, _ := p.CreateNode("node-a")
	actor := p.CreateUser("actor", false)
	target := p.CreateUser("target", false)
	str := func(v string) *string { return &v }
	role := func(name string, keys []string, scope *authz.NodeScope) string {
		t.Helper()
		r, err := p.App.Roles.Create(bg, rootSubj, authz.RoleInput{Name: str(name), Permissions: &keys, Nodes: scope})
		if err != nil {
			t.Fatal(err)
		}
		return r.ID
	}
	manager := role("Manager", []string{"admin.users.manage", "admin.users.read"}, nil)
	powerful := role("Powerful", []string{"admin.nodes.manage"}, nil)
	nodes := role("Nodes on A", []string{"admin.nodes.manage"}, &authz.NodeScope{NodeIDs: []string{nodeA}})
	small := role("Readers", []string{"admin.users.read"}, nil)
	if _, err := p.App.Roles.AssignRoles(bg, rootSubj, actor.ID, []string{manager, powerful}); err != nil {
		t.Fatal(err)
	}
	if _, err := p.App.Roles.AssignRoles(bg, rootSubj, target.ID, []string{nodes}); err != nil {
		t.Fatal(err)
	}

	// The request's cache holds the actor's grants from before the change.
	reqCtx := authz.WithGrantCache(bg)
	subj := authz.Subject{UserID: actor.ID}
	g, err := p.App.Authz.AdminGrants(reqCtx, subj)
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := authz.DominatesUser(bg, p.Pool, nil, g, target.ID, false, auth.ClassCredentials); err != nil || !ok {
		t.Fatalf("precondition: the cached grants dominate the target (%v, %v)", ok, err)
	}

	// Another admin commits the removal of the actor's powerful role.
	if err := p.App.AdminUsers.SetRoles(bg, rootSubj, actor.ID, []string{manager}); err != nil {
		t.Fatal(err)
	}

	err = p.App.AdminUsers.SetRoles(reqCtx, subj, target.ID, []string{nodes, small})
	if !errors.Is(err, auth.ErrTargetNotDominated) {
		t.Fatalf("SetRoles with a stale request cache: %v, want target_not_dominated", err)
	}
	got, err := p.App.Roles.UserRoles(bg, p.Pool, target.ID)
	if err != nil {
		t.Fatal(err)
	}
	ids := make([]string, 0, len(got))
	for _, r := range got {
		ids = append(ids, r.ID)
	}
	if !slices.Equal(ids, []string{nodes}) {
		t.Fatalf("target roles %v changed, want only %s", ids, nodes)
	}
}
