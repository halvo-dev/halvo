package servers_test

import (
	"context"
	"testing"

	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/panel/servers"
)

// Task: TASK-0658. A change of a role locks its actor and all of its holders
// FOR UPDATE in ID order. A request names its caller, with its Idempotency-Key
// or with a transfer, and reaches the owner of its server through a foreign
// key, and a new subuser. Two of them can hold the role.
//
// Both wait for the caller here, who has the highest ID: the request first, the
// role change with the lock of the other users. The request must not need one
// of them after the caller.
// Task: TASK-0658 AC-01
func TestCallerVersusRoleChangeLockOrder(t *testing.T) {
	t.Parallel()
	for _, tc := range keyedRequests() {
		for _, keyed := range []bool{true, false} {
			name := tc.name
			if !keyed {
				name += " without a key"
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				w, caller, subj := newKeyedWorld(t, tc)
				perms := []string{"admin.servers.read"}
				roleName := "support"
				root := authz.Subject{UserID: w.root.ID, RootAdmin: true}
				role, err := w.p.App.Roles.Create(t.Context(), root, authz.RoleInput{Name: &roleName, Permissions: &perms, Nodes: &authz.NodeScope{All: true}})
				if err != nil {
					t.Fatal(err)
				}
				w.exec(`INSERT INTO authz.user_roles (user_id, role_id, created_at) SELECT id, $1, now() FROM auth.users`, role.ID)
				if n := w.n(`SELECT count(*) FROM auth.users WHERE id > $1`, caller.ID); n != 0 {
					t.Fatalf("%d users have a higher ID than the caller", n)
				}

				hold, err := w.p.Pool.Begin(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				defer hold.Rollback(context.Background()) //nolint:errcheck // rolled back below
				if _, err := hold.Exec(t.Context(), `SELECT id FROM auth.users WHERE id = $1 FOR UPDATE`, caller.ID); err != nil {
					t.Fatal(err)
				}
				var key *string
				if keyed {
					key = new(string)
					*key = "key"
				}
				waits := 1
				requested := untilBlocked(t, w.p, waits, func() error {
					_, err := tc.run(context.Background(), w, w.p.App.Servers, subj, key)
					return err
				})
				if len(requested) == 0 {
					waits++ // it needs the caller
				}
				changed := untilBlocked(t, w.p, waits, func() error {
					more := []string{"admin.servers.read", "admin.nodes.read"}
					_, err := w.p.App.Roles.Update(context.Background(), root, role.ID, authz.RoleInput{Permissions: &more})
					return err
				})
				if err := hold.Rollback(context.Background()); err != nil {
					t.Fatal(err)
				}
				wantNoError(t, map[string]error{"request": paneltest.Outcome(t, requested), "role change": paneltest.Outcome(t, changed)})
				if n := tc.effect(w); n != tc.want {
					t.Errorf("effect %d, want %d", n, tc.want)
				}
			})
		}
	}
}

// The owner of a new server is looked at under its lock: an account that is
// deleted while the create waits for it does not exist.
// Task: TASK-0658 AC-01
func TestCreateForAnOwnerThatIsGone(t *testing.T) {
	t.Parallel()
	w := newTW(t)
	owner := w.p.CreateUser("second", false)
	s, ready, release := pausedService(t, w.p, "SELECT id FROM auth.users WHERE id = ANY($1) ORDER BY id FOR KEY SHARE")
	errCreate, errDelete := raceNodeLock(t, w.p, ready, release,
		func() error {
			_, err := keyedCreate(func(_ *tw, in *servers.CreateInput) { in.OwnerID = &owner.ID })(context.Background(), w, s, authz.Subject{UserID: w.root.ID, RootAdmin: true}, nil)
			return err
		},
		func() error { return deleteAccount(w.p, owner) })
	if errDelete != nil || problem.CodeOf(errCreate) != apierrors.NotFound {
		t.Errorf("create: %v, want %s; account deletion: %v", errCreate, apierrors.NotFound, errDelete)
	}
}
