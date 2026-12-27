package servers_test

import (
	"context"
	"testing"
	"time"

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

// The daily cleanup deletes the expired keys in the order of the table, the
// deletion of an account those of its user in the order of the index.
// Task: TASK-0658 AC-01
func TestIdempotencyKeyCleanupVersusAccountDeletionLockOrder(t *testing.T) {
	t.Parallel()
	w := newTW(t)
	user := w.p.CreateUser("second", true)
	insert := `INSERT INTO servers.idempotency_keys (caller_id, key, request_sha256, created_at) SELECT $1, k, sha256(k::bytea), $2 FROM unnest($3::text[]) k`
	expired := w.p.Clock.Now().Add(-servers.IdempotencyRetention - time.Hour)
	w.exec(insert, user.ID, expired, []string{"b", "a"})
	// Enough keys for the index to be used.
	w.exec(`INSERT INTO servers.idempotency_keys (caller_id, key, request_sha256, created_at) SELECT $1, 'k' || n, sha256('k'), $2 FROM generate_series(1, 5000) n`, w.root.ID, w.p.Clock.Now())
	w.exec(`ANALYZE servers.idempotency_keys`)

	// Both wait for the key "b", the cleanup first.
	hold, err := w.p.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer hold.Rollback(context.Background()) //nolint:errcheck // rolled back below
	if _, err := hold.Exec(t.Context(), `SELECT key FROM servers.idempotency_keys WHERE caller_id = $1 AND key = 'b' FOR UPDATE`, user.ID); err != nil {
		t.Fatal(err)
	}
	pruned := untilBlocked(t, w.p, 1, func() error { return w.p.App.Servers.PruneIdempotencyKeys(context.Background()) })
	waits := 2
	if len(pruned) > 0 {
		waits = 1
	}
	deleted := untilBlocked(t, w.p, waits, func() error { return deleteAccount(w.p, user) })
	if err := hold.Rollback(context.Background()); err != nil {
		t.Fatal(err)
	}
	wantNoError(t, map[string]error{"cleanup": paneltest.Outcome(t, pruned), "account deletion": paneltest.Outcome(t, deleted)})
	if n := w.keys(); n != 5000 {
		t.Errorf("%d keys left, want 5000", n)
	}
}
