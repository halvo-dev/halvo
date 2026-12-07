package authz_test

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"net/netip"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/auth"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/platform/hook"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/halvo/halvo/internal/shared/secret"
)

type sworld struct {
	t        *testing.T
	p        *paneltest.Panel
	s        *authz.Subusers
	admin    string
	root     paneltest.User
	owner    paneltest.User
	nodeID   string
	serverID string
}

func newSWorld(t *testing.T) *sworld {
	t.Helper()
	return newSWorldWith(t, paneltest.Options{})
}

func newSWorldWith(t *testing.T, o paneltest.Options) *sworld {
	t.Helper()
	p := paneltest.New(t, o)
	w := &sworld{t: t, p: p, root: p.CreateUser("root", true), owner: p.CreateUser("owner", false)}
	w.admin = p.Login(w.root)
	w.nodeID = p.EnrollNode("node-a").NodeID
	w.serverID, _ = p.CreateServer(w.admin, w.nodeID, w.owner.ID)
	var err error
	w.s, err = authz.NewSubusers(authz.SubusersDeps{
		Pool: p.Pool, Clock: p.Clock, Logger: p.Logs.Logger(), Revoker: p.App.Revoker, Accounts: p.App.Auth,
	})
	if err != nil {
		t.Fatal(err)
	}
	return w
}

// fastHasher is a cheap stand-in for Argon2id where a test is about lock
// order, not password hashing: three Argon2id runs per password round under
// -race take seconds and would decide the test's timing.
type fastHasher struct{}

func (fastHasher) Hash(p secret.Secret) (string, error) {
	h := sha256.Sum256(p.RevealBytes())
	return "$argon2id$fast$" + hex.EncodeToString(h[:]), nil
}

func (f fastHasher) Verify(p secret.Secret, phc string) (bool, error) {
	want, _ := f.Hash(p)
	return subtle.ConstantTimeCompare([]byte(want), []byte(phc)) == 1, nil
}

func subj(u paneltest.User) authz.Subject { return authz.Subject{UserID: u.ID, RootAdmin: u.Root} }

func (w *sworld) res() authz.Resource { return authz.Server(w.serverID, w.owner.ID) }

// tx runs fn in a transaction that has locked the server row FOR UPDATE,
// as the HTTP handlers do (the precondition of Create).
func (w *sworld) tx(ctx context.Context, serverID string, fn func(tx pgx.Tx) error) error {
	return db.InTx(ctx, w.p.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "SELECT 1 FROM servers.servers WHERE id = $1 FOR UPDATE", serverID); err != nil {
			return err
		}
		return fn(tx)
	})
}

func strs(ps ...permissions.Permission) []string {
	out := make([]string, len(ps))
	for i, p := range ps {
		out[i] = string(p)
	}
	return out
}

func (w *sworld) create(actor authz.Subject, email string, perms ...string) (authz.Subuser, error) {
	var out authz.Subuser
	err := w.tx(context.Background(), w.serverID, func(tx pgx.Tx) error {
		var err error
		out, err = w.s.Create(context.Background(), tx, actor, w.res(), authz.SubuserInput{ServerID: w.serverID, Email: email, Permissions: perms})
		return err
	})
	return out, err
}

func (w *sworld) mustCreate(actor authz.Subject, email string, perms ...permissions.Permission) authz.Subuser {
	w.t.Helper()
	sub, err := w.create(actor, email, strs(perms...)...)
	if err != nil {
		w.t.Fatalf("create %s: %v", email, err)
	}
	return sub
}

func (w *sworld) update(actor authz.Subject, id string, perms ...string) (authz.Subuser, error) {
	var out authz.Subuser
	err := w.tx(context.Background(), w.serverID, func(tx pgx.Tx) error {
		var err error
		out, err = w.s.Update(context.Background(), tx, actor, w.res(), id, perms)
		return err
	})
	return out, err
}

func (w *sworld) remove(actor authz.Subject, id string) error {
	return w.tx(context.Background(), w.serverID, func(tx pgx.Tx) error {
		return w.s.Delete(context.Background(), tx, actor, w.res(), id)
	})
}

type revCounts struct{ grantGeneration, entries int64 }

func (w *sworld) revocations() revCounts {
	w.t.Helper()
	var c revCounts
	if err := w.p.Pool.QueryRow(context.Background(), `SELECT (SELECT grant_generation FROM servers.servers WHERE id = $1),
		(SELECT count(*) FROM authz.revocation_log WHERE kind = 'server' AND server_id = $1)`, w.serverID).Scan(&c.grantGeneration, &c.entries); err != nil {
		w.t.Fatal(err)
	}
	return c
}

func expectProblem(t *testing.T, err error, sentinel error, code apierrors.Code, pointers ...string) {
	t.Helper()
	if !errors.Is(err, sentinel) || problem.CodeOf(err) != code {
		t.Fatalf("err %v, want %v (%s)", err, sentinel, code)
	}
	var p *problem.Error
	_ = errors.As(err, &p)
	var got []string
	for _, f := range p.Fields {
		got = append(got, f.Pointer)
	}
	if !slices.Equal(got, pointers) {
		t.Fatalf("pointers %v, want %v", got, pointers)
	}
}

// SPEC-0005 AC-04 (D16, S-01, T-B14) against PostgreSQL: add a held key,
// add a non-held key, remove a non-held key from another subuser, unknown,
// non-grantable and duplicate keys, self-edit, self-removal, owner as
// subuser; owner and root grant every grantable key.
// AC: SPEC-0005 AC-04
func TestSubuserGrantingRule(t *testing.T) {
	w := newSWorld(t)
	alice, bob := w.p.CreateUser("alice", false), w.p.CreateUser("bob", false)
	all := grantable()
	// Owner and root can grant every grantable key.
	a := w.mustCreate(subj(w.owner), alice.Email, permissions.ServerConsoleRead, permissions.ServerFilesRead,
		permissions.ServerSubusersCreate, permissions.ServerSubusersUpdate)
	b := w.mustCreate(subj(w.root), bob.Email, all...)
	if !slices.Equal(b.Permissions, all) {
		t.Fatalf("root granted %v", b.Permissions)
	}
	actor := subj(alice)

	// Add a held key (to a new subuser).
	if _, err := w.create(actor, "carol@example.test", strs(permissions.ServerConsoleRead)...); err != nil {
		t.Fatal(err)
	}
	// Add a non-held key: 403 at its entry.
	_, err := w.create(actor, "dave@example.test", strs(permissions.ServerConsoleRead, permissions.ServerFilesUpdate)...)
	expectProblem(t, err, authz.ErrNotHeld, apierrors.Forbidden, "/permissions/1")
	// Remove a non-held key from another subuser: 403 at /permissions.
	_, err = w.update(actor, b.ID, strs(slices.DeleteFunc(slices.Clone(all), func(p permissions.Permission) bool { return p == permissions.ServerPowerStart })...)...)
	expectProblem(t, err, authz.ErrNotHeld, apierrors.Forbidden, "/permissions")
	// Unknown, non-grantable and duplicate keys: 422 with pointers.
	_, err = w.create(subj(w.owner), "erin@example.test", "server.console.read", "server.nope.nope", string(permissions.AdminUsersRead), "server.console.read")
	expectProblem(t, err, authz.ErrNotGrantable, apierrors.ValidationFailed, "/permissions/1", "/permissions/2", "/permissions/3")
	// Self-edit: 403, also for an otherwise allowed change.
	_, err = w.update(actor, a.ID, strs(permissions.ServerConsoleRead)...)
	if !errors.Is(err, authz.ErrSelfEdit) || problem.CodeOf(err) != apierrors.Forbidden {
		t.Fatalf("self-edit: %v", err)
	}
	// Without server.subusers.delete a subuser cannot remove others…
	if err := w.remove(actor, b.ID); !errors.Is(err, authz.ErrNotHeld) {
		t.Fatalf("remove other without permission: %v", err)
	}
	// …but may leave (self-removal).
	if err := w.remove(actor, a.ID); err != nil {
		t.Fatalf("leave: %v", err)
	}
	// The owner cannot become a subuser of its own server: 422 /email.
	_, err = w.create(subj(w.root), "  "+strings.ToUpper(w.owner.Email)+" ")
	expectProblem(t, err, authz.ErrOwnerSubuser, apierrors.ValidationFailed, "/email")
	// A stranger without server.subusers.create is refused before anything.
	_, err = w.create(subj(w.p.CreateUser("stranger", false)), "frank@example.test")
	if !errors.Is(err, authz.ErrNotHeld) {
		t.Fatalf("stranger create: %v", err)
	}
	// A membership ID of another server is 404 (D21).
	other, _ := w.p.CreateServer(w.admin, w.nodeID, w.owner.ID)
	err = w.tx(context.Background(), other, func(tx pgx.Tx) error {
		_, err := w.s.Update(context.Background(), tx, subj(w.owner), authz.Server(other, w.owner.ID), b.ID, nil)
		return err
	})
	if !errors.Is(err, authz.ErrSubuserNotFound) || problem.CodeOf(err) != apierrors.NotFound {
		t.Fatalf("foreign membership: %v", err)
	}
	// An existing membership is 409 conflict.
	_, err = w.create(subj(w.owner), bob.Email)
	if !errors.Is(err, authz.ErrSubuserExists) || problem.CodeOf(err) != apierrors.Conflict {
		t.Fatalf("existing membership: %v", err)
	}
	// A resource with a stale owner fails closed.
	err = w.tx(context.Background(), w.serverID, func(tx pgx.Tx) error {
		_, err := w.s.Create(context.Background(), tx, subj(alice), authz.Server(w.serverID, alice.ID), authz.SubuserInput{Email: "x@example.test"})
		return err
	})
	if problem.CodeOf(err) != apierrors.Conflict {
		t.Fatalf("stale owner: %v", err)
	}
}

func grantable() []permissions.Permission {
	var out []permissions.Permission
	for _, p := range permissions.All() {
		if authz.GrantableToSubusers(p) {
			out = append(out, p)
		}
	}
	return out
}

// SPEC-0005 AC-05 (D17, D52, D73): an existing account becomes a member;
// an unknown email creates a passwordless setup_pending account with the
// username scheme and a member row; both results carry the same fields
// with an opaque sub_ ID.
// AC: SPEC-0005 AC-05
func TestSubuserAddFlow(t *testing.T) {
	w := newSWorld(t)
	known := w.p.CreateUser("known", false)
	existing := w.mustCreate(subj(w.owner), "  "+strings.ToUpper(known.Email), permissions.ServerConsoleRead)
	created := w.mustCreate(subj(w.owner), "New.Person+tag@Example.TEST", permissions.ServerConsoleRead)
	for _, s := range []authz.Subuser{existing, created} {
		if !ids.Valid(ids.Subuser, s.ID) || s.CreatedAt.IsZero() || !s.CreatedAt.Equal(s.UpdatedAt) {
			t.Fatalf("membership %+v", s)
		}
		v := reflect.ValueOf(s)
		for i := range v.NumField() {
			if v.Field(i).IsZero() {
				t.Fatalf("field %s empty in %+v", v.Type().Field(i).Name, s)
			}
		}
	}
	if existing.UserID != known.ID || existing.Email != known.Email || created.Email != "new.person+tag@example.test" {
		t.Fatalf("existing %+v created %+v", existing, created)
	}
	var username string
	var hash *string
	var pending bool
	if err := w.p.Pool.QueryRow(context.Background(), "SELECT username, password_hash, setup_pending FROM auth.users WHERE id = $1", created.UserID).Scan(&username, &hash, &pending); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(username, "new.persontag-") || len(username) != len("new.persontag-")+4 || hash != nil || !pending {
		t.Fatalf("passwordless account %q hash %v pending %v", username, hash, pending)
	}
	var knownPending bool
	if err := w.p.Pool.QueryRow(context.Background(), "SELECT setup_pending FROM auth.users WHERE id = $1", known.ID).Scan(&knownPending); err != nil || knownPending {
		t.Fatalf("existing account changed: %v %v", knownPending, err)
	}
	// List shows both, ordered by email, without the implicit key.
	list, err := w.s.List(context.Background(), w.p.Pool, w.serverID)
	if err != nil || len(list) != 2 || list[0].Email != known.Email || list[1].ID != created.ID {
		t.Fatalf("list %+v %v", list, err)
	}
	if !slices.Equal(list[1].Permissions, []permissions.Permission{permissions.ServerConsoleRead}) {
		t.Fatalf("listed permissions %v", list[1].Permissions)
	}
	// A failed create rolls the new account back with it.
	_, err = w.create(subj(w.owner), "rolled.back@example.test", "server.nope")
	if !errors.Is(err, authz.ErrNotGrantable) {
		t.Fatal(err)
	}
	var n int
	_ = w.p.Pool.QueryRow(context.Background(), "SELECT count(*) FROM auth.users WHERE email = 'rolled.back@example.test'").Scan(&n)
	if n != 0 {
		t.Fatal("a refused create left an account behind")
	}
	// An invalid email is 422 at /email.
	_, err = w.create(subj(w.owner), "not an email")
	if problem.CodeOf(err) != apierrors.ValidationFailed {
		t.Fatalf("invalid email: %v", err)
	}
}

// SPEC-0005 AC-06 (D18, S-11): 50 subusers admitted, the 51st 409; two
// creates for the last slot serialize on the server row: one succeeds, the
// other gets subuser_limit_reached.
// AC: SPEC-0005 AC-06
func TestSubuserLimit(t *testing.T) {
	w := newSWorld(t)
	for i := range authz.MaxSubusers - 1 {
		w.mustCreate(subj(w.owner), fmt.Sprintf("member%02d@example.test", i))
	}
	// The first create for the last slot pauses after its count, holding
	// the server row; the second must wait for that lock (the S-11
	// precondition), not count 49 as well.
	ready, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	w.s.Hooks.Set(func(_ context.Context, point string) {
		if point == authz.HookSubuserLocked {
			once.Do(func() { close(ready); <-release })
		}
	})
	first, second := make(chan error, 1), make(chan error, 1)
	go func() { _, err := w.create(subj(w.owner), "last-a@example.test"); first <- err }()
	paneltest.Wait(t, ready)
	go func() {
		// Without the caller's lock: Create takes the server row itself.
		err := db.InTx(context.Background(), w.p.Pool, func(tx pgx.Tx) error {
			_, err := w.s.Create(context.Background(), tx, subj(w.owner), w.res(), authz.SubuserInput{Email: "last-b@example.test"})
			return err
		})
		second <- err
	}()
	w.p.WaitReadyOrBlocked(t, make(chan struct{}))
	close(release)
	if err := paneltest.Outcome(t, first); err != nil {
		t.Fatalf("first: %v", err)
	}
	err := paneltest.Outcome(t, second)
	if !errors.Is(err, authz.ErrSubuserLimit) || problem.CodeOf(err) != apierrors.SubuserLimitReached {
		t.Fatalf("second: %v", err)
	}
	w.s.Hooks.Set(nil)
	_, err = w.create(subj(w.owner), "over@example.test")
	if !errors.Is(err, authz.ErrSubuserLimit) {
		t.Fatalf("51st: %v", err)
	}
	var n int
	_ = w.p.Pool.QueryRow(context.Background(), "SELECT count(*) FROM authz.subusers WHERE server_id = $1", w.serverID).Scan(&n)
	if n != authz.MaxSubusers {
		t.Fatalf("%d subusers", n)
	}
	// Free one slot, then race two creates without barriers.
	list, _ := w.s.List(context.Background(), w.p.Pool, w.serverID)
	if err := w.remove(subj(w.owner), list[0].ID); err != nil {
		t.Fatal(err)
	}
	errs := make(chan error, 2)
	for _, e := range []string{"race-a@example.test", "race-b@example.test"} {
		go func() { _, err := w.create(subj(w.owner), e); errs <- err }()
	}
	e1, e2 := paneltest.Outcome(t, errs), paneltest.Outcome(t, errs)
	if (e1 == nil) == (e2 == nil) || !errors.Is(errors.Join(e1, e2), authz.ErrSubuserLimit) {
		t.Fatalf("race outcomes %v / %v", e1, e2)
	}
}

// SPEC-0005 AC-06 (D52, S-09): every attempt is charged against 10 / 15 min
// per server and 20 / 24 h per actor, whatever the outcome (existing,
// unknown, duplicate, later validation failure); 429 with Retry-After;
// buckets per server and per actor, never global; injected clock.
// AC: SPEC-0005 AC-06
func TestSubuserBudget(t *testing.T) {
	w := newSWorld(t)
	ctx := context.Background()
	known := w.p.CreateUser("known", false)
	owner := subj(w.owner)
	outcomes := []func() error{
		func() error { _, err := w.create(owner, known.Email); return err },                     // existing account
		func() error { _, err := w.create(owner, "unknown@example.test"); return err },          // unknown email
		func() error { _, err := w.create(owner, known.Email); return err },                     // duplicate membership
		func() error { _, err := w.create(owner, "later@example.test", "bad.key"); return err }, // later validation failure
	}
	for i := range 10 {
		if err := w.s.Budget(ctx, owner, w.serverID); err != nil {
			t.Fatalf("attempt %d: %v", i+1, err)
		}
		_ = outcomes[i%len(outcomes)]()
	}
	err := w.s.Budget(ctx, owner, w.serverID)
	var p *problem.Error
	if !errors.Is(err, authz.ErrRateLimited) || !errors.As(err, &p) || p.Code != apierrors.RateLimited || p.RetryAfter != 90*time.Second {
		t.Fatalf("11th attempt: %v", err)
	}
	// Another actor is limited by the same server bucket (per server)…
	if err := w.s.Budget(ctx, subj(known), w.serverID); !errors.Is(err, authz.ErrRateLimited) {
		t.Fatalf("server budget is not per server: %v", err)
	}
	// …while the actor still has budget on another server (not global).
	if err := w.s.Budget(ctx, owner, ids.New(ids.Server)); err != nil {
		t.Fatalf("other server: %v", err)
	}
	// One token refills after 90 s.
	w.p.Clock.Advance(90 * time.Second)
	if err := w.s.Budget(ctx, owner, w.serverID); err != nil {
		t.Fatalf("after refill: %v", err)
	}
	if err := w.s.Budget(ctx, owner, w.serverID); !errors.Is(err, authz.ErrRateLimited) {
		t.Fatalf("second after refill: %v", err)
	}

	// Actor budget: 20 per 24 h over servers whose own budgets are fresh.
	actor := subj(w.p.CreateUser("inviter", false))
	servers := []string{ids.New(ids.Server), ids.New(ids.Server), ids.New(ids.Server)}
	for i := range 20 {
		if err := w.s.Budget(ctx, actor, servers[i%3]); err != nil {
			t.Fatalf("actor attempt %d: %v", i+1, err)
		}
	}
	err = w.s.Budget(ctx, actor, ids.New(ids.Server))
	if !errors.Is(err, authz.ErrRateLimited) || !errors.As(err, &p) || p.RetryAfter != 72*time.Minute {
		t.Fatalf("21st actor attempt: %v", err)
	}
	// Another actor on a fresh server is unaffected.
	if err := w.s.Budget(ctx, subj(w.root), ids.New(ids.Server)); err != nil {
		t.Fatalf("other actor: %v", err)
	}
	if err := w.s.Budget(ctx, authz.Subject{}, w.serverID); err == nil {
		t.Fatal("anonymous budget")
	}
}

// SPEC-0005 AC-07 (D19, S-03): update with a change, delete, leave and
// RemoveUser plus the caller's revoke each bump grant_generation and write
// one revocation entry in the same transaction; create and a no-op update
// write nothing; a forced failure after the revocation rolls both back.
// AC: SPEC-0005 AC-07
func TestSubuserRevocation(t *testing.T) {
	w := newSWorld(t)
	alice, bob, carol := w.p.CreateUser("alice", false), w.p.CreateUser("bob", false), w.p.CreateUser("carol", false)
	start := w.revocations()
	a := w.mustCreate(subj(w.owner), alice.Email, permissions.ServerConsoleRead)
	b := w.mustCreate(subj(w.owner), bob.Email, permissions.ServerConsoleRead)
	w.mustCreate(subj(w.owner), carol.Email)
	expect := func(step string, want revCounts) {
		t.Helper()
		if got := w.revocations(); got != want {
			t.Fatalf("%s: %+v, want %+v", step, got, want)
		}
	}
	expect("create", start)
	if _, err := w.update(subj(w.owner), a.ID, strs(permissions.ServerConsoleRead)...); err != nil {
		t.Fatal(err)
	}
	expect("no-op update", start)
	if _, err := w.update(subj(w.owner), a.ID, strs(permissions.ServerConsoleRead, permissions.ServerFilesRead)...); err != nil {
		t.Fatal(err)
	}
	expect("update", revCounts{start.grantGeneration + 1, start.entries + 1})

	// Rollback: the change and its revocation go together.
	forced := errors.New("forced failure")
	err := w.tx(context.Background(), w.serverID, func(tx pgx.Tx) error {
		if _, err := w.s.Update(context.Background(), tx, subj(w.owner), w.res(), a.ID, nil); err != nil {
			return err
		}
		return forced
	})
	if !errors.Is(err, forced) {
		t.Fatal(err)
	}
	expect("rolled back update", revCounts{start.grantGeneration + 1, start.entries + 1})
	list, _ := w.s.List(context.Background(), w.p.Pool, w.serverID)
	if len(list[0].Permissions) != 2 {
		t.Fatalf("rolled back permissions changed: %+v", list[0])
	}
	var head int64
	_ = w.p.Pool.QueryRow(context.Background(), "SELECT head FROM authz.revocation_log_head").Scan(&head)
	if head != start.entries+1 {
		t.Fatalf("rollback consumed a seq: head %d", head)
	}

	if err := w.remove(subj(w.owner), b.ID); err != nil {
		t.Fatal(err)
	}
	expect("delete", revCounts{start.grantGeneration + 2, start.entries + 2})
	if err := w.remove(subj(alice), a.ID); err != nil {
		t.Fatal(err)
	}
	expect("leave", revCounts{start.grantGeneration + 3, start.entries + 3})
	// RemoveUser revokes nothing itself; the owner change revokes once.
	err = w.tx(context.Background(), w.serverID, func(tx pgx.Tx) error {
		if err := w.s.RemoveUser(context.Background(), tx, w.serverID, carol.ID); err != nil {
			return err
		}
		if err := w.s.RemoveUser(context.Background(), tx, w.serverID, carol.ID); err != nil { // no row: no error
			return err
		}
		_, _, err := w.p.App.Revoker.RevokeServer(context.Background(), tx, w.serverID)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	expect("RemoveUser + revoke", revCounts{start.grantGeneration + 4, start.entries + 4})
	if id, _ := w.s.MembershipID(context.Background(), w.p.Pool, w.serverID, carol.ID); id != "" {
		t.Fatal("RemoveUser left the membership")
	}
}

// countingDB counts the queries Grants sends (the counting store of AC-08).
type countingDB struct {
	pool *pgxpool.Pool
	n    atomic.Int64
}

func (c *countingDB) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	c.n.Add(1)
	return c.pool.Exec(ctx, sql, args...)
}

func (c *countingDB) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	c.n.Add(1)
	return c.pool.Query(ctx, sql, args...)
}

func (c *countingDB) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	c.n.Add(1)
	return c.pool.QueryRow(ctx, sql, args...)
}

// SPEC-0005 AC-03 (I) and AC-08: Grants reads the stored set from
// PostgreSQL (stored ∩ grantable + server.details.read, unknown keys
// ignored and logged) once per (subject, resource) per request; a subuser
// update in the same request re-reads.
// AC: SPEC-0005 AC-03
// AC: SPEC-0005 AC-08
func TestGrantsFromStore(t *testing.T) {
	w := newSWorld(t)
	alice := w.p.CreateUser("alice", false)
	a := w.mustCreate(subj(w.owner), alice.Email, permissions.ServerConsoleRead, permissions.ServerPowerStart)
	if _, err := w.p.Pool.Exec(context.Background(), "UPDATE authz.subusers SET permissions = permissions || '{server.removed.key}' WHERE id = $1", a.ID); err != nil {
		t.Fatal(err)
	}
	cdb := &countingDB{pool: w.p.Pool}
	g := authz.NewGrants(cdb).WithLogger(w.p.Logs.Logger())
	az := authz.New(g)
	ctx := authz.WithGrantCache(context.Background())
	held, err := g.Grants(ctx, subj(alice), w.res())
	want := []permissions.Permission{permissions.ServerConsoleRead, permissions.ServerDetailsRead, permissions.ServerPowerStart}
	if err != nil || !slices.Equal(held, want) {
		t.Fatalf("held %v %v, want %v", held, err, want)
	}
	if !strings.Contains(w.p.Logs.String(), "server.removed.key") {
		t.Fatal("unknown stored key not logged")
	}
	for range 3 {
		if !az.Has(ctx, subj(alice), permissions.ServerPowerStart, w.res()) {
			t.Fatal("denied")
		}
	}
	if cdb.n.Load() != 1 {
		t.Fatalf("%d queries, want 1", cdb.n.Load())
	}
	// A subuser update in the same request: the re-check reads again.
	err = w.tx(ctx, w.serverID, func(tx pgx.Tx) error {
		_, err := w.s.Update(ctx, tx, subj(w.owner), w.res(), a.ID, strs(permissions.ServerConsoleRead))
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if az.Has(ctx, subj(alice), permissions.ServerPowerStart, w.res()) {
		t.Fatal("re-check after the update used the stale cache")
	}
	if cdb.n.Load() != 2 {
		t.Fatalf("%d queries after the update, want 2", cdb.n.Load())
	}
	// Suspended and deleting states of the stored grant (D15, D55).
	if held, _ := g.Grants(ctx, subj(alice), authz.ServerState(w.serverID, w.owner.ID, true, false)); !slices.Equal(held, []permissions.Permission{permissions.ServerDetailsRead}) {
		t.Fatalf("suspended %v", held)
	}
	if held, _ := g.Grants(ctx, subj(w.root), authz.ServerState(w.serverID, w.owner.ID, false, true)); len(held) != 0 {
		t.Fatalf("root on a deleting server holds %v", held)
	}
	// A stranger holds nothing.
	if held, _ := g.Grants(ctx, subj(w.p.CreateUser("stranger", false)), w.res()); len(held) != 0 {
		t.Fatalf("stranger %v", held)
	}
}

// Task AC-9 (D22, D52, D54): NodeUserIDs lists only memberships on the
// node's servers, keyset paginated; MembershipID returns the caller's own
// membership; ServerIDsFor pages a user's servers.
func TestSubuserMemberships(t *testing.T) {
	w := newSWorld(t)
	ctx := context.Background()
	nodeB := w.p.EnrollNode("node-b").NodeID
	serverA2, _ := w.p.CreateServer(w.admin, w.nodeID, w.owner.ID)
	serverB, _ := w.p.CreateServer(w.admin, nodeB, w.owner.ID)
	u1, u2, u3 := w.p.CreateUser("one", false), w.p.CreateUser("two", false), w.p.CreateUser("three", false)
	add := func(serverID string, u paneltest.User) authz.Subuser {
		t.Helper()
		var out authz.Subuser
		err := w.tx(ctx, serverID, func(tx pgx.Tx) error {
			var err error
			out, err = w.s.Create(ctx, tx, subj(w.owner), authz.Server(serverID, w.owner.ID), authz.SubuserInput{Email: u.Email})
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	m1 := add(w.serverID, u1)
	add(serverA2, u1)
	add(serverA2, u2)
	add(serverB, u3)
	var pageIDs []string
	after := ""
	for {
		got, err := w.s.NodeUserIDs(ctx, w.p.Pool, w.nodeID, after, 1)
		if err != nil {
			t.Fatal(err)
		}
		if len(got) == 0 {
			break
		}
		pageIDs = append(pageIDs, got...)
		after = got[len(got)-1]
	}
	want := []string{u1.ID, u2.ID}
	slices.Sort(want)
	if !slices.Equal(pageIDs, want) {
		t.Fatalf("node A users %v, want %v (u3 is on node B)", pageIDs, want)
	}
	if got, _ := w.s.NodeUserIDs(ctx, w.p.Pool, nodeB, "", 100); !slices.Equal(got, []string{u3.ID}) {
		t.Fatalf("node B users %v", got)
	}
	if id, err := w.s.MembershipID(ctx, w.p.Pool, w.serverID, u1.ID); err != nil || id != m1.ID {
		t.Fatalf("membership %q %v, want %s", id, err, m1.ID)
	}
	if id, _ := w.s.MembershipID(ctx, w.p.Pool, w.serverID, u2.ID); id != "" {
		t.Fatalf("u2 has no membership on server A1, got %q", id)
	}
	wantServers := []string{w.serverID, serverA2}
	slices.Sort(wantServers)
	first, _ := w.s.ServerIDsFor(ctx, w.p.Pool, u1.ID, "", 1)
	rest, _ := w.s.ServerIDsFor(ctx, w.p.Pool, u1.ID, first[0], 10)
	if !slices.Equal(append(first, rest...), wantServers) {
		t.Fatalf("servers of u1 %v %v, want %v", first, rest, wantServers)
	}
	if _, err := w.s.NodeUserIDs(ctx, w.p.Pool, w.nodeID, "", 0); err == nil {
		t.Fatal("limit 0 accepted")
	}
}

func sessionOf(t *testing.T, a *auth.Service, u paneltest.User, password string) auth.Session {
	t.Helper()
	res, err := a.Login(context.Background(), auth.LoginInput{Identifier: u.Username, Password: secret.New(password), ClientIP: netip.MustParseAddr("192.0.2.10")})
	if err != nil {
		t.Fatal(err)
	}
	// SPEC-0009 D9: a password change needs sudo mode.
	first, _, err := a.Authenticate(context.Background(), res.Token)
	if err != nil {
		t.Fatal(err)
	}
	g, err := a.EnterSudoPassword(context.Background(), first, secret.New(password), auth.Client{IP: netip.MustParseAddr("192.0.2.10")})
	if err != nil {
		t.Fatal(err)
	}
	sess, _, err := a.Authenticate(context.Background(), g.Token)
	if err != nil {
		t.Fatal(err)
	}
	return sess
}

func changePassword(a *auth.Service, sess auth.Session, current, next string) error {
	_, err := a.ChangePassword(context.Background(), auth.ChangePasswordInput{
		Session: sess, Current: secret.New(current), HasCurrent: true, New: secret.New(next), ClientIP: netip.MustParseAddr("192.0.2.10"),
	})
	return err
}

func pauseAt(point string) (fn func(context.Context, string), ready, release chan struct{}) {
	ready, release = make(chan struct{}), make(chan struct{})
	var once sync.Once
	return func(_ context.Context, p string) {
		if p == point {
			once.Do(func() { close(ready); <-release })
		}
	}, ready, release
}

// Task AC-10 (D37): the subuser lock order (server row → user row →
// membership → revocation head) does not deadlock against the password
// change (user row FOR UPDATE → revocation head) in each interleaving, and
// a concurrent loop of both ends without a deadlock. The password hash is
// cheap so that both loops take comparable time and actually interleave.
func TestSubuserLockOrderVersusPasswordChange(t *testing.T) {
	w := newSWorldWith(t, paneltest.Options{Hasher: fastHasher{}})
	a := w.p.App.Auth
	member := w.p.CreateUser("member", false)
	other := w.p.CreateUser("other", false)
	pw := []string{member.Password, "the second passphrase of member", "the third passphrase of member"}
	cur := 0
	nextPassword := func() (string, string) {
		c, n := pw[cur%len(pw)], pw[(cur+1)%len(pw)]
		cur++
		return c, n
	}
	o := w.mustCreate(subj(w.owner), other.Email, permissions.ServerConsoleRead)

	// 1. The password change holds the user row and the head; a create for
	//    that user holds the server row and waits for the user row.
	fn, ready, release := pauseAt(hook.PasswordBumped)
	a.Hooks.Set(fn)
	c, n := nextPassword()
	sess := sessionOf(t, a, member, c)
	pwDone := make(chan error, 1)
	go func() { pwDone <- changePassword(a, sess, c, n) }()
	paneltest.Wait(t, ready)
	created := make(chan error, 1)
	var m authz.Subuser
	go func() {
		var err error
		m, err = w.create(subj(w.owner), member.Email, strs(permissions.ServerConsoleRead)...)
		created <- err
	}()
	w.p.WaitReadyOrBlocked(t, make(chan struct{}))
	close(release)
	if err := paneltest.Outcome(t, pwDone); err != nil {
		t.Fatalf("password change: %v", err)
	}
	if err := paneltest.Outcome(t, created); err != nil {
		t.Fatalf("create: %v", err)
	}
	a.Hooks.Set(nil)

	// 2. An update holds the server row and the head (after RevokeServer);
	//    the password change takes the user row and waits for the head.
	fn, ready, release = pauseAt(authz.HookSubuserWritten)
	w.s.Hooks.Set(fn)
	updated := make(chan error, 1)
	go func() {
		_, err := w.update(subj(w.owner), o.ID, strs(permissions.ServerConsoleRead, permissions.ServerFilesRead)...)
		updated <- err
	}()
	paneltest.Wait(t, ready)
	c, n = nextPassword()
	sess = sessionOf(t, a, member, c)
	go func() { pwDone <- changePassword(a, sess, c, n) }()
	w.p.WaitReadyOrBlocked(t, make(chan struct{}))
	close(release)
	if err := paneltest.Outcome(t, updated); err != nil {
		t.Fatalf("update: %v", err)
	}
	if err := paneltest.Outcome(t, pwDone); err != nil {
		t.Fatalf("password change: %v", err)
	}

	// 3. A delete of the member's membership holds server row, membership
	//    and head; the password change of the member waits, then succeeds.
	fn, ready, release = pauseAt(authz.HookSubuserWritten)
	w.s.Hooks.Set(fn)
	deleted := make(chan error, 1)
	go func() { deleted <- w.remove(subj(w.owner), m.ID) }()
	paneltest.Wait(t, ready)
	c, n = nextPassword()
	sess = sessionOf(t, a, member, c)
	go func() { pwDone <- changePassword(a, sess, c, n) }()
	w.p.WaitReadyOrBlocked(t, make(chan struct{}))
	close(release)
	if err := paneltest.Outcome(t, deleted); err != nil {
		t.Fatalf("delete: %v", err)
	}
	if err := paneltest.Outcome(t, pwDone); err != nil {
		t.Fatalf("password change: %v", err)
	}
	w.s.Hooks.Set(nil)

	// 4. Both loops concurrently; PostgreSQL would abort one side with a
	//    deadlock error (40P01) if the orders could form a cycle.
	const rounds = 30
	errs := make(chan error, 2)
	go func() {
		for range rounds {
			c, n := nextPassword()
			res, err := a.Login(context.Background(), auth.LoginInput{Identifier: member.Username, Password: secret.New(c), ClientIP: netip.MustParseAddr("192.0.2.11")})
			if err != nil {
				errs <- fmt.Errorf("login: %w", err)
				return
			}
			s, _, err := a.Authenticate(context.Background(), res.Token)
			if err != nil {
				errs <- err
				return
			}
			// SPEC-0009 D9: the change needs sudo mode.
			g, err := a.EnterSudoPassword(context.Background(), s, secret.New(c), auth.Client{IP: netip.MustParseAddr("192.0.2.11")})
			if err != nil {
				errs <- fmt.Errorf("sudo: %w", err)
				return
			}
			if s, _, err = a.Authenticate(context.Background(), g.Token); err != nil {
				errs <- err
				return
			}
			if err := changePassword(a, s, c, n); err != nil {
				errs <- fmt.Errorf("change: %w", err)
				return
			}
		}
		errs <- nil
	}()
	go func() {
		for i := range rounds {
			sub, err := w.create(subj(w.owner), member.Email, strs(permissions.ServerConsoleRead)...)
			if err != nil {
				errs <- fmt.Errorf("round %d create: %w", i, err)
				return
			}
			if _, err := w.update(subj(w.owner), sub.ID, strs(permissions.ServerFilesRead)...); err != nil {
				errs <- fmt.Errorf("round %d update: %w", i, err)
				return
			}
			if err := w.remove(subj(w.owner), sub.ID); err != nil {
				errs <- fmt.Errorf("round %d delete: %w", i, err)
				return
			}
		}
		errs <- nil
	}()
	for range 2 {
		select {
		case err := <-errs:
			if err != nil {
				t.Fatal(err)
			}
		case <-time.After(2 * time.Minute):
			t.Fatal("lock-order loop did not finish")
		}
	}
}
