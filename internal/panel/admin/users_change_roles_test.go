package admin_test

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"

	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/paneltest"
)

// Several changes of the roles of one user at the same time all count, and the
// rules of SetRoles hold: nobody gives or takes a role that they do not hold
// themselves, or changes their own.
//
// Task: TASK-0528 AC-04, negative case 1
func TestAttackChangeRoles(t *testing.T) {
	t.Parallel()
	p := paneltest.New(t, paneltest.Options{})
	ctx, users := context.Background(), p.App.AdminUsers
	root := paneltest.Subject(p.CreateUser("root", true))
	target, manager := p.CreateUser("target", false), p.CreateUser("manager", false)
	role := func(name string, list ...permissions.Permission) string {
		t.Helper()
		keys := make([]string, len(list))
		for i, key := range list {
			keys[i] = string(key)
		}
		r, err := p.App.Roles.Create(ctx, root, authz.RoleInput{Name: &name, Permissions: &keys})
		if err != nil {
			t.Fatal(err)
		}
		return r.ID
	}
	held := func(userID string) []string {
		t.Helper()
		refs, err := p.App.Roles.UserRoles(ctx, p.Pool, userID)
		if err != nil {
			t.Fatal(err)
		}
		out := make([]string, len(refs))
		for i, r := range refs {
			out[i] = r.ID
		}
		slices.Sort(out)
		return out
	}
	want := func(userID string, roleIDs ...string) {
		t.Helper()
		slices.Sort(roleIDs)
		if got := held(userID); !slices.Equal(got, roleIDs) {
			t.Fatalf("roles %v, want %v", got, roleIDs)
		}
	}
	kept := role("Kept", permissions.AdminNodesRead)
	list := []string{role("A", permissions.AdminEggsRead), role("B", permissions.AdminEggsRead), role("C", permissions.AdminEggsRead)}
	if err := users.ChangeRoles(ctx, root, target.ID, []string{kept}, nil); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	failed := make([]error, len(list))
	for i, id := range list {
		wg.Go(func() { failed[i] = users.ChangeRoles(ctx, root, target.ID, []string{id}, nil) })
	}
	wg.Wait()
	if err := errors.Join(failed...); err != nil {
		t.Fatal(err)
	}
	want(target.ID, append([]string{kept}, list...)...)

	// A role that the user has already, and one that they do not have.
	if err := users.ChangeRoles(ctx, root, target.ID, []string{kept}, nil); err != nil {
		t.Fatal(err)
	}
	if err := users.ChangeRoles(ctx, root, target.ID, nil, list); err != nil {
		t.Fatal(err)
	}
	if err := users.ChangeRoles(ctx, root, target.ID, nil, list); err != nil {
		t.Fatal(err)
	}
	want(target.ID, kept)

	own := role("Managers", permissions.AdminUsersManage, permissions.AdminNodesRead)
	if err := users.ChangeRoles(ctx, root, manager.ID, []string{own}, nil); err != nil {
		t.Fatal(err)
	}
	subject := paneltest.Subject(manager)
	if err := users.ChangeRoles(ctx, subject, target.ID, []string{list[0]}, nil); !errors.Is(err, authz.ErrRolePermissionNotHeld) {
		t.Errorf("a role beyond the own ones: %v", err)
	}
	if err := users.ChangeRoles(ctx, subject, manager.ID, nil, []string{own}); !errors.Is(err, authz.ErrRoleSelf) {
		t.Errorf("the own roles: %v", err)
	}
	want(target.ID, kept)
	want(manager.ID, own)
	if err := users.ChangeRoles(ctx, subject, target.ID, nil, []string{kept}); err != nil {
		t.Fatal(err)
	}
	want(target.ID)
}
