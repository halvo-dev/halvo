package auth_test

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/halvo/halvo/gen/activity"
	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/auth"
	"github.com/halvo/halvo/internal/panel/auth/authfake"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/halvo/halvo/internal/shared/secret"
)

// SPEC-0010 AC-09, AC-13, AC-14 (TASK-0155): auth.Admin against the real
// database, the authfake Recorder and mailer, the real server-scope access
// (authz.Subusers) and a fake role source standing in for TASK-0091's
// roles (auth.AdminRoles).

// fakeRoles is an auth.AdminRoles with fixed per-user grants (implications
// already expanded, as TASK-0091's source returns them).
type fakeRoles struct {
	mu sync.Mutex
	m  map[string]map[permissions.Permission]auth.NodeScope
}

func (f *fakeRoles) RoleGrants(_ context.Context, _ db.DBTX, userID string) (map[permissions.Permission]auth.NodeScope, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return maps.Clone(f.m[userID]), nil
}

func (f *fakeRoles) RoleHolders(context.Context, db.DBTX) ([]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Sorted(maps.Keys(f.m)), nil
}

// set gives userID the permissions on nodes ("*" alone: every node).
func (f *fakeRoles) set(userID string, perms map[permissions.Permission][]string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.m == nil {
		f.m = map[string]map[permissions.Permission]auth.NodeScope{}
	}
	g := map[permissions.Permission]auth.NodeScope{}
	for p, nodes := range perms {
		if len(nodes) == 1 && nodes[0] == "*" {
			g[p] = auth.NodeScope{All: true}
		} else {
			g[p] = auth.NodeScope{Nodes: nodes}
		}
	}
	f.m[userID] = g
}

type adminWorld struct {
	*mfaWorld
	roles *fakeRoles
	adm   auth.Admin
}

func newAdminWorld(t *testing.T) *adminWorld {
	t.Helper()
	w := newMfaWorld(t)
	roles := &fakeRoles{}
	w.p.App.Auth.SetAdminRoles(roles)
	return &adminWorld{mfaWorld: w, roles: roles, adm: w.p.App.Auth.Admin()}
}

// human is a plain authenticated session of u as the actor.
func (w *adminWorld) human(u paneltest.User) auth.AdminActor {
	w.t.Helper()
	s, _ := w.session(u)
	return auth.HumanAdmin(s, testClient)
}

// sudoer is a session of u in sudo mode as the actor.
func (w *adminWorld) sudoer(u paneltest.User) auth.AdminActor {
	w.t.Helper()
	return auth.HumanAdmin(w.sudo(u), testClient)
}

// appKey is an application key of creator with scopes as the actor.
func (w *adminWorld) appKey(creator paneltest.User, scopes ...permissions.Permission) auth.AdminActor {
	w.t.Helper()
	ctx := context.Background()
	strs := make([]string, 0, len(scopes))
	for _, p := range scopes {
		strs = append(strs, string(p))
	}
	_, raw, err := w.p.App.Auth.CreateKey(ctx, w.sudo(creator), auth.CreateKeyInput{Kind: auth.KeyApplication, Description: "admin", Scopes: strs, Client: testClient})
	if err != nil {
		w.t.Fatal(err)
	}
	k, err := w.p.App.Auth.AuthenticateKey(ctx, auth.KeyRequest{Presented: raw, Client: testClient, Class: permissions.ClassApplication})
	if err != nil {
		w.t.Fatal(err)
	}
	return auth.KeyAdmin(k, testClient)
}

// member gives u a subuser membership on serverID.
func (w *adminWorld) member(u paneltest.User, serverID string) {
	w.t.Helper()
	if _, err := w.p.Pool.Exec(context.Background(), `INSERT INTO authz.subusers (id, server_id, user_id, permissions, created_at, updated_at)
		VALUES ($1, $2, $3, '{server.console.read}', now(), now())`, ids.New(ids.Subuser), serverID, u.ID); err != nil {
		w.t.Fatal(err)
	}
}

func (w *adminWorld) pending(name string) auth.User {
	w.t.Helper()
	var u auth.User
	if err := inTx(w.t, w.p, func(tx pgx.Tx) error {
		var err error
		u, err = w.p.App.Auth.CreateUserPasswordless(context.Background(), tx, auth.PasswordlessUser{
			Username: name, Email: name + "@example.test", Source: auth.SourceCLI, Actor: activity.Actor{Kind: activity.SystemActor},
		})
		return err
	}); err != nil {
		w.t.Fatal(err)
	}
	return u
}

func (w *adminWorld) suspendedAt(userID string) (bool, string) {
	w.t.Helper()
	var at *time.Time
	var by *string
	if err := w.p.Pool.QueryRow(context.Background(), "SELECT suspended_at, suspended_by FROM auth.users WHERE id = $1", userID).Scan(&at, &by); err != nil {
		w.t.Fatal(err)
	}
	if by == nil {
		return at != nil, ""
	}
	return at != nil, *by
}

func actorID(ev authfake.Event) string {
	if ev.Actor.ID == nil {
		return ""
	}
	return *ev.Actor.ID
}

var all = []string{"*"}

// SPEC-0010 AC-09 (D25, D40, D41, D52; TASK-0090 F2), T-A04, S-01: the
// dominance and root rules.
// AC: SPEC-0010 AC-09
func TestAttackAdminDominanceAndRootRules(t *testing.T) {
	w := newAdminWorld(t)
	ctx := context.Background()
	adm := w.adm
	root := w.p.CreateUser("dom-root", true)
	root2 := w.p.CreateUser("dom-root-two", true)
	usersAdmin := w.p.CreateUser("dom-users", false)
	nodesAdmin := w.p.CreateUser("dom-nodes", false)
	serverAdmin := w.p.CreateUser("dom-servers", false)
	noManage := w.p.CreateUser("dom-reader", false)
	plain := w.p.CreateUser("dom-plain", false)
	ownerA := w.p.CreateUser("dom-owner-a", false)
	ownerAB := w.p.CreateUser("dom-owner-ab", false)
	memberB := w.p.CreateUser("dom-member-b", false)
	nodeA := w.p.EnrollNode("dom-a")
	nodeA.MustHello(t)
	nodeB := w.p.EnrollNode("dom-b")
	nodeB.MustHello(t)
	cookie := w.p.Login(root)
	w.p.CreateServer(cookie, nodeA.NodeID, ownerA.ID)
	w.p.CreateServer(cookie, nodeA.NodeID, ownerAB.ID)
	serverB, _ := w.p.CreateServer(cookie, nodeB.NodeID, ownerAB.ID)
	w.member(memberB, serverB)
	users := map[permissions.Permission][]string{permissions.AdminUsersManage: all, permissions.AdminUsersRead: all, permissions.AdminUsersSetup: all}
	w.roles.set(usersAdmin.ID, users)
	w.roles.set(nodesAdmin.ID, map[permissions.Permission][]string{
		permissions.AdminUsersManage: all, permissions.AdminUsersRead: all, permissions.AdminNodesManage: all, permissions.AdminNodesRead: all,
	})
	w.roles.set(serverAdmin.ID, map[permissions.Permission][]string{
		permissions.AdminUsersManage: all, permissions.AdminUsersRead: all, permissions.AdminUsersSetup: all,
		permissions.AdminServersRead: {nodeA.NodeID}, permissions.AdminServersDetails: {nodeA.NodeID}, permissions.AdminServersSuspend: {nodeA.NodeID},
	})
	w.roles.set(noManage.ID, map[permissions.Permission][]string{permissions.AdminUsersRead: all})
	pw := secret.New("a new password for this target")
	setPw := func(actor auth.AdminActor, target paneltest.User) error {
		return adm.SetPassword(ctx, actor, target.ID, pw)
	}

	// A root creator's key with only admin.users.manage cannot touch an
	// admin with admin.nodes.manage, nor a root (never the creator's flag).
	key := w.appKey(root, permissions.AdminUsersManage)
	wantCode(t, setPw(key, nodesAdmin), apierrors.TargetNotDominated)
	wantCode(t, adm.Suspend(ctx, key, nodesAdmin.ID), apierrors.TargetNotDominated)
	wantCode(t, adm.Suspend(ctx, key, root2.ID), apierrors.TargetNotDominated)
	if err := setPw(key, plain); err != nil {
		t.Fatalf("key on a plain user: %v", err)
	}
	plain.Password = pw.Reveal()
	if ev := w.rec.Events(t, activity.AdminUserPasswordSet); len(ev) != 1 || ev[0].Actor.Kind != "api_key" || ev[0].Subject("user") != plain.ID || len(ev[0].Properties) != 0 {
		t.Fatalf("admin:user.password-set by the key %+v", ev)
	}

	// Two incomparable role sets refuse each other both ways.
	wantCode(t, setPw(w.sudoer(nodesAdmin), serverAdmin), apierrors.TargetNotDominated)
	wantCode(t, setPw(w.sudoer(serverAdmin), nodesAdmin), apierrors.TargetNotDominated)
	// A role holder never dominates a root.
	wantCode(t, setPw(w.sudoer(nodesAdmin), root2), apierrors.TargetNotDominated)

	// D52: an admin.users.manage-only role cannot set the email or the
	// password of a non-admin server owner, reset their factors or delete
	// them.
	ua := w.sudoer(usersAdmin)
	wantCode(t, adm.SetEmail(ctx, ua, ownerA.ID, "new-owner@example.test", false), apierrors.TargetNotDominated)
	wantCode(t, setPw(ua, ownerA), apierrors.TargetNotDominated)
	wantCode(t, adm.ResetMFA(ctx, w.sudoer(usersAdmin), ownerA.ID), apierrors.TargetNotDominated)
	wantCode(t, adm.Delete(ctx, ua, ownerA.ID), apierrors.TargetNotDominated)
	// Server keys on node A cover an owner whose servers are all on A, not
	// one with a server on B; subuser grants count like ownership; the
	// mutated class counts (no admin.servers.delete on A).
	sa := w.sudoer(serverAdmin)
	if err := setPw(sa, ownerA); err != nil {
		t.Fatalf("node-A server admin on a node-A owner: %v", err)
	}
	if err := adm.Suspend(ctx, w.human(serverAdmin), ownerA.ID); err != nil {
		t.Fatalf("suspend with admin.servers.suspend on A: %v", err)
	}
	if err := adm.Unsuspend(ctx, w.human(serverAdmin), ownerA.ID); err != nil {
		t.Fatal(err)
	}
	wantCode(t, setPw(w.sudoer(serverAdmin), ownerAB), apierrors.TargetNotDominated)
	wantCode(t, setPw(w.sudoer(serverAdmin), memberB), apierrors.TargetNotDominated)
	wantCode(t, adm.Delete(ctx, w.human(serverAdmin), ownerA.ID), apierrors.TargetNotDominated)

	// admin.users.setup resend (D40) for a target not dominated: a
	// setup-pending subuser on node B.
	pending := w.pending("dom-invitee")
	w.member(paneltest.User{ID: pending.ID}, serverB)
	wantCode(t, adm.ResendSetup(ctx, w.human(serverAdmin), pending.ID), apierrors.TargetNotDominated)
	if err := adm.ResendSetup(ctx, w.human(root), pending.ID); err != nil {
		t.Fatalf("root resend: %v", err)
	}

	// The operation's permission, held unrestricted.
	wantCode(t, setPw(w.sudoer(noManage), plain), apierrors.Forbidden)
	wantCode(t, setPw(w.sudoer(plain), noManage), apierrors.Forbidden)

	// Root flag: a role holder in sudo, an API key and a root session
	// without sudo are refused; a human root in sudo changes it.
	_, err := adm.SetRoot(ctx, w.sudoer(nodesAdmin), plain.ID, true)
	wantCode(t, err, apierrors.RootSessionRequired)
	_, err = adm.SetRoot(ctx, key, plain.ID, true)
	wantCode(t, err, apierrors.ApiKeyNotAllowed)
	_, err = adm.SetRoot(ctx, w.human(root), plain.ID, true)
	wantCode(t, err, apierrors.SudoRequired)
	before := stateOf(t, w.p, plain.ID)
	head := revocationHead(t, w.p)
	changed, err := adm.SetRoot(ctx, w.sudoer(root), plain.ID, true)
	if err != nil || !changed {
		t.Fatalf("root grant: %v %v", changed, err)
	}
	if after := stateOf(t, w.p, plain.ID); after.authVersion != before.authVersion+1 || after.sessions != 0 ||
		!userRevoked(t, w.p, plain.ID, after.authVersion, head) {
		t.Fatalf("root grant without revocation: %+v → %+v", before, after)
	}
	if ev := w.rec.Events(t, activity.AdminUserRootGrant); len(ev) != 1 || ev[0].Subject("user") != plain.ID || actorID(ev[0]) != root.ID || !ev[0].Actor.IsAdmin {
		t.Fatalf("admin:user.root-grant %+v", ev)
	}
	if changed, err := adm.SetRoot(ctx, w.sudoer(root), plain.ID, true); err != nil || changed {
		t.Fatalf("unchanged flag: %v %v", changed, err)
	}
	if n := len(w.rec.Events(t, activity.AdminUserRootGrant)); n != 1 {
		t.Fatalf("an unchanged flag recorded (%d)", n)
	}
	if changed, err := adm.SetRoot(ctx, w.sudoer(root), plain.ID, false); err != nil || !changed {
		t.Fatalf("root revoke: %v %v", changed, err)
	}
	if ev := w.rec.Events(t, activity.AdminUserRootRevoke); len(ev) != 1 || ev[0].Subject("user") != plain.ID {
		t.Fatalf("admin:user.root-revoke %+v", ev)
	}

	// Marking an address verified needs a human root in sudo.
	wantCode(t, adm.SetEmail(ctx, w.sudoer(usersAdmin), plain.ID, "plain-new@example.test", true), apierrors.RootSessionRequired)
	wantCode(t, adm.SetEmail(ctx, key, plain.ID, "plain-new@example.test", true), apierrors.RootSessionRequired)
	wantCode(t, adm.SetEmail(ctx, w.human(root), plain.ID, "plain-new@example.test", true), apierrors.SudoRequired)

	// Self-edit through the admin services is refused (D25): own email,
	// password, factors, suspension and root flag; a key's self is its
	// creator.
	wantCode(t, adm.SetEmail(ctx, w.human(usersAdmin), usersAdmin.ID, "me@example.test", false), apierrors.Forbidden)
	wantCode(t, setPw(w.sudoer(usersAdmin), usersAdmin), apierrors.Forbidden)
	wantCode(t, adm.ResetMFA(ctx, w.sudoer(usersAdmin), usersAdmin.ID), apierrors.Forbidden)
	wantCode(t, adm.Suspend(ctx, w.human(usersAdmin), usersAdmin.ID), apierrors.Forbidden)
	_, err = adm.SetRoot(ctx, w.sudoer(root), root.ID, false)
	wantCode(t, err, apierrors.Forbidden)
	wantCode(t, adm.Suspend(ctx, key, root.ID), apierrors.Forbidden)
	// The MFA reset is session-only.
	wantCode(t, adm.ResetMFA(ctx, key, plain.ID), apierrors.ApiKeyNotAllowed)
	// Unknown and malformed targets.
	wantCode(t, setPw(w.sudoer(root), paneltest.User{ID: ids.New(ids.User)}), apierrors.NotFound)
	wantCode(t, setPw(w.sudoer(root), paneltest.User{ID: "../usr"}), apierrors.NotFound)

	// D41: the CLI acts as system without a session, under the root guard.
	if changed, err := adm.SetRoot(ctx, auth.SystemAdmin(), plain.ID, true); err != nil || !changed {
		t.Fatalf("cli set-root: %v %v", changed, err)
	}
	if ev := w.rec.Events(t, activity.AdminUserRootGrant); len(ev) != 2 || ev[1].Actor.Kind != "system" || ev[1].Actor.ID != nil {
		t.Fatalf("cli root-grant %+v", ev)
	}
	for _, id := range []string{plain.ID, root2.ID} {
		if _, err := adm.SetRoot(ctx, auth.SystemAdmin(), id, false); err != nil {
			t.Fatal(err)
		}
	}
	_, err = adm.SetRoot(ctx, auth.SystemAdmin(), root.ID, false)
	wantCode(t, err, apierrors.LastRootAdmin)
}

// SPEC-0010 AC-13 (D7, D26, D38; S-11): the root guard serializes every
// root-removing transition through one advisory lock taken before any user
// row; concurrent suspensions of the last two roots, and mixed
// delete/demote/suspend/self-delete races, leave exactly one usable root.
// AC: SPEC-0010 AC-13
func TestAttackRootGuardRaces(t *testing.T) {
	type transition struct {
		name string
		run  func(w *adminWorld, target, other paneltest.User, otherSudo auth.Session) error
	}
	suspend := transition{"suspend", func(w *adminWorld, target, _ paneltest.User, _ auth.Session) error {
		return w.adm.Suspend(context.Background(), auth.SystemAdmin(), target.ID)
	}}
	demote := transition{"demote", func(w *adminWorld, target, _ paneltest.User, _ auth.Session) error {
		_, err := w.adm.SetRoot(context.Background(), auth.SystemAdmin(), target.ID, false)
		return err
	}}
	remove := transition{"delete", func(w *adminWorld, target, _ paneltest.User, _ auth.Session) error {
		return w.adm.Delete(context.Background(), auth.SystemAdmin(), target.ID)
	}}
	byOther := transition{"suspend by the other root", func(w *adminWorld, target, _ paneltest.User, otherSudo auth.Session) error {
		return w.adm.Suspend(context.Background(), auth.HumanAdmin(otherSudo, testClient), target.ID)
	}}
	pairs := [][2]transition{{suspend, suspend}, {suspend, demote}, {remove, demote}, {remove, suspend}, {demote, demote}, {byOther, byOther}}
	for _, pair := range pairs {
		t.Run(pair[0].name+"+"+pair[1].name, func(t *testing.T) {
			w := newAdminWorld(t)
			r1 := w.p.CreateUser("race-root-one", true)
			r2 := w.p.CreateUser("race-root-two", true)
			s1, s2 := w.sudo(r1), w.sudo(r2)
			var wg sync.WaitGroup
			errs := make([]error, 2)
			start := make(chan struct{})
			for i, tr := range pair {
				target, other, otherSudo := r1, r2, s2
				if i == 1 {
					target, other, otherSudo = r2, r1, s1
				}
				wg.Add(1)
				go func() {
					defer wg.Done()
					<-start
					errs[i] = tr.run(w, target, other, otherSudo)
				}()
			}
			close(start)
			wg.Wait()
			oneRoot(t, w, errs)
		})
	}
	// Self-deletion (SPEC-0009 D26) against an admin suspension of the
	// other root.
	t.Run("self-delete+suspend", func(t *testing.T) {
		w := newAdminWorld(t)
		r1 := w.p.CreateUser("race-root-one", true)
		r2 := w.p.CreateUser("race-root-two", true)
		s1 := w.sudo(r1)
		var wg sync.WaitGroup
		errs := make([]error, 2)
		start := make(chan struct{})
		wg.Add(2)
		go func() {
			defer wg.Done()
			<-start
			errs[0] = w.p.App.Auth.DeleteAccount(context.Background(), auth.DeleteAccountInput{
				Session: s1, Password: secret.New(r1.Password), HasPassword: true, Client: testClient,
			})
		}()
		go func() {
			defer wg.Done()
			<-start
			errs[1] = w.adm.Suspend(context.Background(), auth.SystemAdmin(), r2.ID)
		}()
		close(start)
		wg.Wait()
		oneRoot(t, w, errs)
	})
}

// oneRoot checks that exactly one transition succeeded, the other was
// refused with last_root_admin (or, for a transition by a root another
// one removed first, its session ended), and exactly one usable root is
// left.
func oneRoot(t *testing.T, w *adminWorld, errs []error) {
	t.Helper()
	ok := 0
	for _, err := range errs {
		switch {
		case err == nil:
			ok++
		case problemCode(err) == apierrors.LastRootAdmin, problemCode(err) == apierrors.Unauthorized, problemCode(err) == apierrors.AccountSuspended:
		default:
			t.Fatalf("unexpected error: %v", err)
		}
	}
	var roots int
	if err := w.p.Pool.QueryRow(context.Background(), "SELECT count(*) FROM auth.users WHERE root_admin AND suspended_at IS NULL").Scan(&roots); err != nil {
		t.Fatal(err)
	}
	if ok != 1 || roots != 1 {
		t.Fatalf("%d transitions succeeded (%v), %d usable roots left", ok, errs, roots)
	}
}

// SPEC-0010 AC-14 (D9, D33; SPEC-0009 D51), S-03, T-D02: a suspension
// deletes the sessions, bumps auth_version and revokes in its
// transaction; login (identical floor as a wrong password), every session
// creator, session authentication, API keys, LockForIssue(Key), SFTP
// grants (password and key) and renewals refuse the suspended user; the
// root guard counts only roots that are not suspended; an unsuspension
// lets the user in again.
// AC: SPEC-0010 AC-14
func TestAttackSuspensionEverywhere(t *testing.T) {
	w := newAdminWorld(t)
	ctx := context.Background()
	root := w.p.CreateUser("sus-root", true)
	root2 := w.p.CreateUser("sus-root-two", true)
	u := w.p.CreateUser("sus-ursula", false)
	_, pub := w.addSSHKey(w.sudo(u), "Laptop")
	kinfo, rawKey := w.accountKey(u)
	sess, tok := w.session(u)
	before := stateOf(t, w.p, u.ID)
	head := revocationHead(t, w.p)
	admin := w.sudoer(root)
	if err := w.adm.Suspend(ctx, admin, u.ID); err != nil {
		t.Fatal(err)
	}
	after := stateOf(t, w.p, u.ID)
	if after.authVersion != before.authVersion+1 || after.sessions != 0 || !userRevoked(t, w.p, u.ID, after.authVersion, head) {
		t.Fatalf("suspension without revocation: %+v → %+v", before, after)
	}
	if on, by := w.suspendedAt(u.ID); !on || by != root.ID {
		t.Fatalf("suspended %v by %q", on, by)
	}
	if ev := w.rec.Events(t, activity.AdminUserSuspend); len(ev) != 1 || ev[0].Subject("user") != u.ID || actorID(ev[0]) != root.ID {
		t.Fatalf("admin:user.suspend %+v", ev)
	}
	// Suspending again changes and records nothing.
	if err := w.adm.Suspend(ctx, admin, u.ID); err != nil || stateOf(t, w.p, u.ID).authVersion != after.authVersion {
		t.Fatalf("second suspension: %v", err)
	}
	if n := len(w.rec.Events(t, activity.AdminUserSuspend)); n != 1 {
		t.Fatalf("%d suspend events", n)
	}

	// Login: a correct password answers account_suspended, a wrong one
	// invalid_credentials, both after the same response floor; no failure
	// is counted for the suspended answer.
	var waits []time.Duration
	w.p.App.Auth.SetWait(func(_ context.Context, d time.Duration) error { waits = append(waits, d); return nil })
	login := func(password string) paneltest.Response {
		return w.p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/client/auth/login", Body: map[string]string{"identifier": u.Username, "password": password}})
	}
	if res := login(u.Password); res.Status != http.StatusForbidden || res.Code() != string(apierrors.AccountSuspended) {
		t.Fatalf("suspended login: %d %s", res.Status, res.Body)
	}
	if res := login("not the password at all"); res.Status != http.StatusUnauthorized || res.Code() != string(apierrors.InvalidCredentials) {
		t.Fatalf("wrong password: %d %s", res.Status, res.Body)
	}
	if len(waits) != 2 || waits[0] != waits[1] || waits[0] != auth.ResponseFloor {
		t.Fatalf("floors %v", waits)
	}
	_, err := w.p.App.Auth.Login(ctx, auth.LoginInput{Identifier: u.Username, Password: secret.New(u.Password), ClientIP: testClient.IP})
	wantCode(t, err, apierrors.AccountSuspended)
	// The old session is gone; every other session creator refuses.
	if _, err := authenticate(t, w.p, tok); !errors.Is(err, auth.ErrUnauthorized) {
		t.Fatalf("old session: %v", err)
	}
	err = inTx(t, w.p, func(tx pgx.Tx) error {
		_, err := w.p.App.Auth.EstablishSession(ctx, tx, auth.EstablishInput{
			User: auth.User{ID: u.ID}, Method: auth.MethodPasskey, Satisfied: auth.FactorSet{auth.SatisfiedPasskeyUV}, Client: testClient,
		})
		return err
	})
	wantCode(t, err, apierrors.AccountSuspended)
	// API keys and SFTP.
	_, err = w.p.App.Auth.AuthenticateKey(ctx, auth.KeyRequest{Presented: rawKey, Client: testClient, Class: permissions.ClassClient})
	wantCode(t, err, apierrors.AccountSuspended)
	if err := w.sftpPassword(u.Username, u.Password, "192.0.2.41"); !errors.Is(err, auth.ErrInvalidCredentials) {
		t.Fatalf("sftp password: %v", err)
	}
	if _, err := w.sftpKey(u.Username, pub, "192.0.2.42"); !errors.Is(err, auth.ErrInvalidCredentials) {
		t.Fatalf("sftp key: %v", err)
	}
	if vs, err := w.p.App.Auth.UserVersions(ctx, w.p.Pool, []string{u.ID, root.ID}); err != nil || len(vs) != 1 {
		t.Fatalf("renewal versions %v %v", vs, err)
	}

	// Defense in depth: a session and a key of a user marked suspended
	// behind the services' back (no deletion, no bump) are refused by
	// session authentication, LockForIssue and LockForIssueKey.
	if err := w.adm.Unsuspend(ctx, admin, u.ID); err != nil {
		t.Fatal(err)
	}
	if ev := w.rec.Events(t, activity.AdminUserUnsuspend); len(ev) != 1 || ev[0].Subject("user") != u.ID {
		t.Fatalf("admin:user.unsuspend %+v", ev)
	}
	sess, tok = w.session(u)
	key, err := w.p.App.Auth.AuthenticateKey(ctx, auth.KeyRequest{Presented: rawKey, Client: testClient, Class: permissions.ClassClient})
	if err != nil || key.ID != kinfo.ID {
		t.Fatalf("key after unsuspension: %v", err)
	}
	if _, err := w.p.Pool.Exec(ctx, "UPDATE auth.users SET suspended_at = now(), suspended_by = 'system' WHERE id = $1", u.ID); err != nil {
		t.Fatal(err)
	}
	_, err = authenticate(t, w.p, tok)
	wantCode(t, err, apierrors.AccountSuspended)
	err = inTx(t, w.p, func(tx pgx.Tx) error { _, err := w.p.App.Auth.LockForIssue(ctx, tx, sess); return err })
	wantCode(t, err, apierrors.AccountSuspended)
	err = inTx(t, w.p, func(tx pgx.Tx) error { _, err := w.p.App.Auth.LockForIssueKey(ctx, tx, key); return err })
	wantCode(t, err, apierrors.AccountSuspended)
	if _, err := w.p.Pool.Exec(ctx, "UPDATE auth.users SET suspended_at = NULL, suspended_by = NULL WHERE id = $1", u.ID); err != nil {
		t.Fatal(err)
	}

	// The root guard counts only roots that are not suspended: with root2
	// suspended, root is the last usable root.
	if err := w.adm.Suspend(ctx, w.sudoer(root), root2.ID); err != nil {
		t.Fatal(err)
	}
	_, err = w.adm.SetRoot(ctx, auth.SystemAdmin(), root.ID, false)
	wantCode(t, err, apierrors.LastRootAdmin)
	wantCode(t, w.adm.Suspend(ctx, auth.SystemAdmin(), root.ID), apierrors.LastRootAdmin)
	wantCode(t, w.adm.Delete(ctx, auth.SystemAdmin(), root.ID), apierrors.LastRootAdmin)
	// A suspended actor acts no more.
	if _, err := w.p.Pool.Exec(ctx, "UPDATE auth.users SET suspended_at = now(), suspended_by = 'system' WHERE id = $1", u.ID); err != nil {
		t.Fatal(err)
	}
	w.roles.set(u.ID, map[permissions.Permission][]string{permissions.AdminUsersManage: all, permissions.AdminUsersRead: all})
	wantCode(t, w.adm.RevokeSessions(ctx, auth.HumanAdmin(sess, testClient), root2.ID), apierrors.AccountSuspended)

	// After unsuspension the user logs in again.
	if _, err := w.p.Pool.Exec(ctx, "UPDATE auth.users SET suspended_at = NULL, suspended_by = NULL WHERE id = $1", u.ID); err != nil {
		t.Fatal(err)
	}
	loginAs(t, w.p, u, false)
}

// accountKey creates an account key of u and returns it with its secret.
func (w *adminWorld) accountKey(u paneltest.User) (auth.KeyInfo, secret.Secret) {
	w.t.Helper()
	info, raw, err := w.p.App.Auth.CreateKey(context.Background(), w.sudo(u), auth.CreateKeyInput{Kind: auth.KeyAccount, Description: "account", Client: testClient})
	if err != nil {
		w.t.Fatal(err)
	}
	return info, raw
}

// SPEC-0010 AC-14 (D8), S-03: the MFA reset needs a session in sudo mode,
// removes every factor and recovery code, deletes the sessions, bumps
// auth_version, revokes, records admin:user.mfa-reset and queues a
// factor_removed notice per removed kind.
// AC: SPEC-0010 AC-14
func TestAdminResetMfa(t *testing.T) {
	w := newAdminWorld(t)
	ctx := context.Background()
	root := w.p.CreateUser("mfa-root", true)
	u := w.p.CreateUser("mfa-target", false)
	w.enrollTotp(u)
	wantCode(t, w.adm.ResetMFA(ctx, w.human(root), u.ID), apierrors.SudoRequired)
	before := stateOf(t, w.p, u.ID)
	head := revocationHead(t, w.p)
	if err := w.adm.ResetMFA(ctx, w.sudoer(root), u.ID); err != nil {
		t.Fatal(err)
	}
	after := stateOf(t, w.p, u.ID)
	if after.authVersion != before.authVersion+1 || after.sessions != 0 || !userRevoked(t, w.p, u.ID, after.authVersion, head) {
		t.Fatalf("reset without revocation: %+v → %+v", before, after)
	}
	if kinds, err := w.p.App.Auth.UserFactors(ctx, nil, u.ID); err != nil || len(kinds) != 0 {
		t.Fatalf("factors after reset %v %v", kinds, err)
	}
	var codes int
	if err := w.p.Pool.QueryRow(ctx, "SELECT count(*) FROM auth.recovery_codes WHERE user_id = $1", u.ID).Scan(&codes); err != nil || codes != 0 {
		t.Fatalf("%d recovery codes left (%v)", codes, err)
	}
	if ev := w.rec.Events(t, activity.AdminUserMfaReset); len(ev) != 1 || ev[0].Subject("user") != u.ID || actorID(ev[0]) != root.ID {
		t.Fatalf("admin:user.mfa-reset %+v", ev)
	}
	removed := 0
	for _, m := range w.m.Mails(t, auth.TemplateFactorRemoved) {
		if m.UserID == u.ID && m.Data["kind"] == string(auth.FactorTOTP) {
			removed++
		}
	}
	if removed != 1 {
		t.Fatalf("%d factor_removed notices", removed)
	}
	// The user logs in with the password alone again.
	if res := loginAs(t, w.p, u, false); res.Session.State != auth.StateAuthenticated {
		t.Fatalf("state after reset %s", res.Session.State)
	}
}

// SPEC-0010 D8, D9, D33, S-03: email, password, session and deletion
// services: each change bumps auth_version and revokes in its transaction
// and records its event; refusals of taken addresses, owners of servers
// and the last root.
func TestAdminCredentialServices(t *testing.T) {
	w := newAdminWorld(t)
	ctx := context.Background()
	root := w.p.CreateUser("cred-root", true)
	u := w.p.CreateUser("cred-target", false)
	taken := w.p.CreateUser("cred-taken", false)
	owner := w.p.CreateUser("cred-owner", false)
	node := w.p.EnrollNode("cred")
	node.MustHello(t)
	w.p.CreateServer(w.p.Login(root), node.NodeID, owner.ID)
	admin := w.sudoer(root)

	// Email.
	wantCode(t, w.adm.SetEmail(ctx, admin, u.ID, taken.Email, false), apierrors.Conflict)
	wantCode(t, w.adm.SetEmail(ctx, admin, u.ID, "not an address", false), apierrors.ValidationFailed)
	w.session(u)
	before, head := stateOf(t, w.p, u.ID), revocationHead(t, w.p)
	if err := w.adm.SetEmail(ctx, admin, u.ID, "Cred-New@Example.test", false); err != nil {
		t.Fatal(err)
	}
	after := stateOf(t, w.p, u.ID)
	if after.authVersion != before.authVersion+1 || after.sessions != 0 || !userRevoked(t, w.p, u.ID, after.authVersion, head) {
		t.Fatalf("email change without revocation: %+v → %+v", before, after)
	}
	var email string
	var verified bool
	if err := w.p.Pool.QueryRow(ctx, "SELECT email, email_verified FROM auth.users WHERE id = $1", u.ID).Scan(&email, &verified); err != nil || email != "cred-new@example.test" || verified {
		t.Fatalf("email %q verified %v (%v)", email, verified, err)
	}
	if err := w.adm.SetEmail(ctx, admin, u.ID, email, true); err != nil {
		t.Fatal(err)
	}
	ev := w.rec.Events(t, activity.AdminUserUpdate)
	if len(ev) != 2 || slices.Compare(changedKeys(ev[0]), []string{"email"}) != 0 || slices.Compare(changedKeys(ev[1]), []string{"email_verified"}) != 0 {
		t.Fatalf("admin:user.update %+v", ev)
	}
	// An unchanged address (verified stays) records nothing.
	if err := w.adm.SetEmail(ctx, admin, u.ID, email, false); err != nil || len(w.rec.Events(t, activity.AdminUserUpdate)) != 2 {
		t.Fatalf("unchanged email: %v", err)
	}

	// Password: the new one logs in; a setup-pending account leaves the
	// state.
	u.Password = "the admin set this password"
	if err := w.adm.SetPassword(ctx, admin, u.ID, secret.New(u.Password)); err != nil {
		t.Fatal(err)
	}
	loginAs(t, w.p, u, false)
	pending := w.pending("cred-pending")
	if err := w.adm.SetPassword(ctx, admin, pending.ID, secret.New("first password of pending")); err != nil {
		t.Fatal(err)
	}
	if st := stateOf(t, w.p, pending.ID); st.pending || st.openTokens != 0 {
		t.Fatalf("pending account after the admin password %+v", st)
	}
	wantCode(t, w.adm.SetPassword(ctx, admin, u.ID, secret.New("short")), apierrors.ValidationFailed)

	// Sessions.
	w.session(u)
	before, head = stateOf(t, w.p, u.ID), revocationHead(t, w.p)
	if err := w.adm.RevokeSessions(ctx, admin, u.ID); err != nil {
		t.Fatal(err)
	}
	if after := stateOf(t, w.p, u.ID); after.authVersion != before.authVersion+1 || after.sessions != 0 || !userRevoked(t, w.p, u.ID, after.authVersion, head) {
		t.Fatalf("sessions revoke: %+v → %+v", before, after)
	}

	// Deletion.
	wantCode(t, w.adm.Delete(ctx, admin, owner.ID), apierrors.AccountOwnsServers)
	av := stateOf(t, w.p, u.ID).authVersion
	head = revocationHead(t, w.p)
	if err := w.adm.Delete(ctx, admin, u.ID); err != nil {
		t.Fatal(err)
	}
	var exists bool
	if err := w.p.Pool.QueryRow(ctx, "SELECT EXISTS (SELECT 1 FROM auth.users WHERE id = $1)", u.ID).Scan(&exists); err != nil || exists {
		t.Fatalf("user row left (%v)", err)
	}
	if !userRevoked(t, w.p, u.ID, av+1, head) {
		t.Fatal("deletion without revocation")
	}
	if ev := w.rec.Events(t, activity.AdminUserDelete); len(ev) != 1 || ev[0].Subject("user") != u.ID || ev[0].Properties["username"] != u.Username {
		t.Fatalf("admin:user.delete %+v", ev)
	}
	wantCode(t, w.adm.Delete(ctx, admin, u.ID), apierrors.NotFound)
}

// SPEC-0010 D50, ADR-0029: AdminsWithoutFactor lists root admins and role
// holders that are not suspended and have no second factor.
func TestAdminsWithoutFactor(t *testing.T) {
	w := newAdminWorld(t)
	ctx := context.Background()
	bare := w.p.CreateUser("awf-bare", true)
	secured := w.p.CreateUser("awf-secured", true)
	suspended := w.p.CreateUser("awf-suspended", true)
	holder := w.p.CreateUser("awf-holder", false)
	w.p.CreateUser("awf-plain", false)
	w.enrollTotp(secured)
	w.roles.set(holder.ID, map[permissions.Permission][]string{permissions.AdminNodesRead: all})
	if err := w.adm.Suspend(ctx, auth.SystemAdmin(), suspended.ID); err != nil {
		t.Fatal(err)
	}
	got, err := w.adm.AdminsWithoutFactor(ctx)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{bare.ID, holder.ID}
	slices.Sort(want)
	var ids []string
	for _, u := range got {
		ids = append(ids, u.ID)
	}
	if slices.Compare(ids, want) != 0 {
		t.Fatalf("admins without factor %v, want %v", ids, want)
	}
}

// rv0155 F1 (SPEC-0010 D8, D25; SPEC-0009 D9): a sudo ticket that expires
// while a sensitive mutation waits for a locked user row is expired when
// the mutation decides. Another transaction holds the row; the mutation
// starts with a valid ticket and blocks; the clock moves past
// SudoLifetime; after the release the mutation answers sudo_required and
// changes, records and revokes nothing. Covers the root flag, a verified
// email, the MFA reset, a new password and the API key creation (the earlier SPEC-0009
// path that read the clock before its lock).
func TestAttackSudoExpiresDuringLockWait(t *testing.T) {
	w := newAdminWorld(t)
	ctx := context.Background()
	cases := []struct {
		name string
		// run performs the mutation; held is the user row it waits for.
		run func(root paneltest.User, sudo auth.Session, target paneltest.User) error
		// lockActor holds the actor's row instead of the target's.
		lockActor bool
	}{
		{name: "root flag", run: func(_ paneltest.User, s auth.Session, target paneltest.User) error {
			_, err := w.adm.SetRoot(ctx, auth.HumanAdmin(s, testClient), target.ID, true)
			return err
		}},
		{name: "verified email", run: func(_ paneltest.User, s auth.Session, target paneltest.User) error {
			return w.adm.SetEmail(ctx, auth.HumanAdmin(s, testClient), target.ID, "verified-"+target.Email, true)
		}},
		{name: "mfa reset", run: func(_ paneltest.User, s auth.Session, target paneltest.User) error {
			return w.adm.ResetMFA(ctx, auth.HumanAdmin(s, testClient), target.ID)
		}},
		{name: "password", run: func(_ paneltest.User, s auth.Session, target paneltest.User) error {
			return w.adm.SetPassword(ctx, auth.HumanAdmin(s, testClient), target.ID, secret.New("a password that comes too late"))
		}},
		{name: "api key creation", lockActor: true, run: func(_ paneltest.User, s auth.Session, _ paneltest.User) error {
			_, _, err := w.p.App.Auth.CreateKey(ctx, s, auth.CreateKeyInput{Kind: auth.KeyAccount, Description: "late", Client: testClient})
			return err
		}},
	}
	for i, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			root := w.p.CreateUser(fmt.Sprintf("late-root-%d", i), true)
			target := w.p.CreateUser(fmt.Sprintf("late-target-%d", i), false)
			s := w.sudo(root)
			held := target.ID
			if c.lockActor {
				held = root.ID
			}
			before, rootBefore := stateOf(t, w.p, target.ID), stateOf(t, w.p, root.ID)
			head := revocationHead(t, w.p)
			events := len(w.rec.Events(t, ""))
			var keys int
			if err := w.p.Pool.QueryRow(ctx, "SELECT count(*) FROM auth.api_keys WHERE user_id = $1", root.ID).Scan(&keys); err != nil {
				t.Fatal(err)
			}
			holder, err := w.p.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := holder.Exec(ctx, "SELECT 1 FROM auth.users WHERE id = $1 FOR UPDATE", held); err != nil {
				t.Fatal(err)
			}
			done := make(chan error, 1)
			go func() { done <- c.run(root, s, target) }()
			w.p.WaitReadyOrBlocked(t, nil) // the mutation waits for the held row
			w.p.Clock.Advance(auth.SudoLifetime + time.Second)
			if err := holder.Rollback(ctx); err != nil {
				t.Fatal(err)
			}
			wantCode(t, <-done, apierrors.SudoRequired)
			var keysAfter int
			if err := w.p.Pool.QueryRow(ctx, "SELECT count(*) FROM auth.api_keys WHERE user_id = $1", root.ID).Scan(&keysAfter); err != nil {
				t.Fatal(err)
			}
			if after, rootAfter := stateOf(t, w.p, target.ID), stateOf(t, w.p, root.ID); after != before || rootAfter != rootBefore ||
				revocationHead(t, w.p) != head || len(w.rec.Events(t, "")) != events || keysAfter != keys {
				t.Fatalf("an expired sudo ticket changed something: %+v → %+v, %+v → %+v", before, after, rootBefore, rootAfter)
			}
		})
	}
}

// SPEC-0010 AC-09 with TASK-0091's real roles (the app.go wiring of
// auth.AdminRoles, D25, D27, D50, D52): a holder of an unrestricted
// admin.users.manage role and a node-A role with admin.servers.details and
// .suspend manages an owner whose servers are on node A and not one on
// node B; two holders of incomparable role sets refuse each other both
// ways; AdminsWithoutFactor lists the role holders.
// AC: SPEC-0010 AC-09
func TestAttackAdminWithRoles(t *testing.T) {
	w := newMfaWorld(t)
	ctx := context.Background()
	adm := w.p.App.Auth.Admin()
	root := w.p.CreateUser("rr-root", true)
	rootSubj := authz.Subject{UserID: root.ID, RootAdmin: true}
	nodeA := w.p.EnrollNode("rr-a")
	nodeA.MustHello(t)
	nodeB := w.p.EnrollNode("rr-b")
	nodeB.MustHello(t)
	ownerA := w.p.CreateUser("rr-owner-a", false)
	ownerB := w.p.CreateUser("rr-owner-b", false)
	cookie := w.p.Login(root)
	w.p.CreateServer(cookie, nodeA.NodeID, ownerA.ID)
	w.p.CreateServer(cookie, nodeB.NodeID, ownerB.ID)
	role := func(name string, scope authz.NodeScope, perms ...permissions.Permission) string {
		t.Helper()
		keys := make([]string, 0, len(perms))
		for _, p := range perms {
			keys = append(keys, string(p))
		}
		r, err := w.p.App.Roles.Create(ctx, rootSubj, authz.RoleInput{Name: &name, Permissions: &keys, Nodes: &scope})
		if err != nil {
			t.Fatalf("role %s: %v", name, err)
		}
		return r.ID
	}
	usersRole := role("rr-users", authz.AllNodes(), permissions.AdminUsersManage)
	serversA := role("rr-servers-a", authz.OnNodes(nodeA.NodeID), permissions.AdminServersDetails, permissions.AdminServersSuspend)
	nodesRole := role("rr-nodes", authz.AllNodes(), permissions.AdminNodesManage)
	holder := func(name string, roles ...string) paneltest.User {
		t.Helper()
		u := w.p.CreateUser(name, false)
		if _, err := w.p.App.Roles.AssignRoles(ctx, rootSubj, u.ID, roles); err != nil {
			t.Fatal(err)
		}
		return u
	}
	serverAdmin := holder("rr-server-admin", usersRole, serversA)
	nodesAdmin := holder("rr-nodes-admin", usersRole, nodesRole)
	act := func(u paneltest.User) auth.AdminActor {
		t.Helper()
		return auth.HumanAdmin(w.sudo(u), testClient)
	}
	pw := secret.New("a password the admin chose")
	if err := adm.SetPassword(ctx, act(serverAdmin), ownerA.ID, pw); err != nil {
		t.Fatalf("node-A admin on a node-A owner: %v", err)
	}
	if err := adm.Suspend(ctx, act(serverAdmin), ownerA.ID); err != nil {
		t.Fatalf("suspend on node A: %v", err)
	}
	if err := adm.Unsuspend(ctx, act(serverAdmin), ownerA.ID); err != nil {
		t.Fatal(err)
	}
	wantCode(t, adm.SetPassword(ctx, act(serverAdmin), ownerB.ID, pw), apierrors.TargetNotDominated)
	wantCode(t, adm.Delete(ctx, act(serverAdmin), ownerA.ID), apierrors.TargetNotDominated)
	wantCode(t, adm.SetPassword(ctx, act(serverAdmin), nodesAdmin.ID, pw), apierrors.TargetNotDominated)
	wantCode(t, adm.SetPassword(ctx, act(nodesAdmin), serverAdmin.ID, pw), apierrors.TargetNotDominated)
	wantCode(t, adm.SetPassword(ctx, act(nodesAdmin), root.ID, pw), apierrors.TargetNotDominated)
	// Own account through the admin services stays refused.
	wantCode(t, adm.SetPassword(ctx, act(nodesAdmin), nodesAdmin.ID, pw), apierrors.Forbidden)
	// Root dominates every holder.
	if err := adm.RevokeSessions(ctx, act(root), nodesAdmin.ID); err != nil {
		t.Fatal(err)
	}
	got, err := adm.AdminsWithoutFactor(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, u := range got {
		ids = append(ids, u.ID)
	}
	want := []string{root.ID, serverAdmin.ID, nodesAdmin.ID}
	slices.Sort(want)
	if slices.Compare(ids, want) != 0 {
		t.Fatalf("admins without factor %v, want %v", ids, want)
	}
}
