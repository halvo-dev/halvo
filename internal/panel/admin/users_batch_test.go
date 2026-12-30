package admin_test

import (
	"context"
	"slices"
	"testing"

	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/admin"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/shared/ids"
)

// The batched reads say what the single read says, and who may not read or
// manage users gets nothing from them.
//
// Task: TASK-0528 AC-03, negative case 1
func TestAttackUserBatch(t *testing.T) {
	t.Parallel()
	p := paneltest.New(t, paneltest.Options{})
	ctx, users := context.Background(), p.App.AdminUsers
	root := paneltest.Subject(p.CreateUser("root", true))
	alice, bob := p.CreateUser("alice", false), p.CreateUser("bob", false)
	role := func(name string, perms ...permissions.Permission) authz.Role {
		t.Helper()
		keys := make([]string, len(perms))
		for i, perm := range perms {
			keys[i] = string(perm)
		}
		r, err := p.App.Roles.Create(ctx, root, authz.RoleInput{Name: &name, Permissions: &keys})
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	assign := func(user paneltest.User, roles ...authz.Role) {
		t.Helper()
		var list []string
		for _, r := range roles {
			list = append(list, r.ID)
		}
		if err := users.SetRoles(ctx, root, user.ID, list); err != nil {
			t.Fatal(err)
		}
	}
	reader, manager := role("Reader", permissions.AdminUsersRead), role("Manager", permissions.AdminUsersManage, permissions.AdminApiKeysManage)
	assign(alice, reader, manager)
	assign(bob, reader)
	for _, sql := range []string{
		`UPDATE auth.users SET external_id = 'ext-1', first_name = 'Alice', last_name = 'Example', is_managed_externally = true WHERE id = $1`,
		`INSERT INTO auth.account_preferences (user_id, language, timezone, updated_at) VALUES ($1, 'de', 'Europe/Berlin', now())`,
		`INSERT INTO auth.email_mfa (user_id, created_at) VALUES ($1, now())`,
	} {
		if _, err := p.Pool.Exec(ctx, sql, alice.ID); err != nil {
			t.Fatal(err)
		}
	}

	all := []string{alice.ID, bob.ID, root.UserID}
	got, err := users.Records(ctx, root, append([]string{ids.New(ids.User), "nonsense", alice.ID}, all...))
	if err != nil || len(got) != 3 {
		t.Fatalf("%d records, %v", len(got), err)
	}
	for _, id := range all {
		want, err := users.Get(ctx, root, id)
		if err != nil {
			t.Fatal(err)
		}
		r := got[id]
		if r.ID != want.ID || r.Username != want.Username || r.Email != want.Email || r.EmailVerified != want.EmailVerified || r.RootAdmin != want.RootAdmin ||
			r.FirstName != want.FirstName || r.LastName != want.LastName || r.IsManagedExternally != want.IsManagedExternally || r.HasPassword != want.HasPassword ||
			r.MFAEnabled != want.MFAEnabled || !r.CreatedAt.Equal(want.CreatedAt) || !slices.Equal(r.Roles, want.Roles) || (r.ExternalID == nil) != (want.ExternalID == nil) {
			t.Errorf("record %+v\nsingle read %+v", r, want)
		}
	}
	if a := got[alice.ID]; !a.MFAEnabled || len(a.Roles) != 2 || *a.ExternalID != "ext-1" || a.Language == nil || *a.Language != "de" || a.Timezone == nil || *a.Timezone != "Europe/Berlin" {
		t.Errorf("%+v", a)
	}
	if b := got[bob.ID]; b.MFAEnabled || b.Language != nil {
		t.Errorf("%+v", b)
	}
	if _, err := users.Records(ctx, root, make([]string, admin.MaxUserRecords+1)); err == nil {
		t.Error("the bound of one read is not checked")
	}

	var listed []string
	for after := ""; ; {
		page, next, err := users.Index(ctx, root, after, 2)
		if err != nil {
			t.Fatal(err)
		}
		for _, it := range page {
			listed = append(listed, it.ID)
			if r := got[it.ID]; it.Username != r.Username || it.Email != r.Email || (it.ExternalID == nil) != (r.ExternalID == nil) {
				t.Errorf("index %+v", it)
			}
		}
		if after = next; after == "" {
			break
		}
	}
	if slices.Sort(all); !slices.Equal(listed, all) {
		t.Errorf("index %v, want %v", listed, all)
	}

	external := "ext-1"
	for _, tt := range []struct {
		id, username, email string
		externalID          *string
		want                admin.Taken
	}{
		{"", " ALICE ", "Bob@Example.test", &external, admin.Taken{Username: true, Email: true, ExternalID: true}},
		{alice.ID, "alice", "alice@example.test", &external, admin.Taken{}},
		{bob.ID, "alice", "new@example.test", nil, admin.Taken{Username: true}},
		{"", "", "", nil, admin.Taken{}},
	} {
		if got, err := users.TakenBy(ctx, root, tt.id, tt.username, tt.email, tt.externalID); err != nil || got != tt.want || got.Any() != (tt.want != admin.Taken{}) {
			t.Errorf("%+v: %+v, %v", tt, got, err)
		}
	}

	nobody := p.CreateUser("nobody", false)
	for name, tt := range map[string]struct {
		subject      authz.Subject
		read, manage bool
	}{
		"manager":              {paneltest.Subject(alice), true, true},
		"reader":               {paneltest.Subject(bob), true, false},
		"nobody":               {paneltest.Subject(nobody), false, false},
		"a key without scope":  {authz.NewKeySubject(root.UserID, ids.New(ids.Key), authz.ApplicationKey, []string{string(permissions.AdminNodesRead)}, true), false, false},
		"a key of the manager": {authz.NewKeySubject(alice.ID, ids.New(ids.Key), authz.ApplicationKey, []string{string(permissions.AdminUsersRead), string(permissions.AdminUsersManage)}, false), true, true},
	} {
		check := func(what string, err error, allowed bool) {
			t.Helper()
			if allowed != (err == nil) || err != nil && problem.CodeOf(err) != apierrors.Forbidden {
				t.Errorf("%s, %s: %v", name, what, err)
			}
		}
		_, err := users.Records(ctx, tt.subject, all)
		check("records", err, tt.read)
		_, _, err = users.Index(ctx, tt.subject, "", 10)
		check("index", err, tt.read)
		_, err = users.TakenBy(ctx, tt.subject, "", "alice", "", nil)
		check("taken", err, tt.manage)
	}
}
