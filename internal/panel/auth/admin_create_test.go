package auth_test

import (
	"context"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/halvo/halvo/gen/activity"
	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/auth"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/halvo/halvo/internal/shared/secret"
)

// TASK-0181 (SPEC-0010 D8, D25, D33, D52; SPEC-0008 D15, AC-09; T-A01,
// S-01, S-16): auth.Admin.Create and auth.Admin.SetUsername, the services
// behind TASK-0092's createAdminUser and the username of updateAdminUser.

// create runs Admin.Create in its own transaction, as TASK-0092's handler
// does (with the role assignment joined).
func (w *adminWorld) create(actor auth.AdminActor, name string, password *secret.Secret) (auth.User, error) {
	w.t.Helper()
	var u auth.User
	err := inTx(w.t, w.p, func(tx pgx.Tx) error {
		var err error
		u, err = w.adm.Create(context.Background(), tx, actor, auth.AdminCreate{Username: name, Email: name + "@example.test", Password: password})
		return err
	})
	return u, err
}

// createdState counts the rows, events and mails a creation leaves.
type createdState struct{ users, events, mails int }

func (w *adminWorld) createdState(name string) createdState {
	w.t.Helper()
	var s createdState
	if err := w.p.Pool.QueryRow(context.Background(), `SELECT
		(SELECT count(*) FROM auth.users WHERE username = $1 OR email = $1 || '@example.test'),
		(SELECT count(*) FROM authfake.mails WHERE address = $1 || '@example.test')`, name).Scan(&s.users, &s.mails); err != nil {
		w.t.Fatal(err)
	}
	s.events = len(w.rec.Events(w.t, activity.AdminUserCreate))
	return s
}

// refusedCreate checks that a refused creation answers code and leaves no
// row, no mail and no event.
func (w *adminWorld) refusedCreate(actor auth.AdminActor, name string, password *secret.Secret, code apierrors.Code) {
	w.t.Helper()
	before := w.createdState(name)
	_, err := w.create(actor, name, password)
	wantCode(w.t, err, code)
	if after := w.createdState(name); after != before {
		w.t.Fatalf("refused creation %q left %+v (before %+v)", name, after, before)
	}
}

func (w *adminWorld) suspend(u paneltest.User, on bool) {
	w.t.Helper()
	q := "UPDATE auth.users SET suspended_at = NULL, suspended_by = NULL WHERE id = $1"
	if on {
		q = "UPDATE auth.users SET suspended_at = now(), suspended_by = 'system' WHERE id = $1"
	}
	if _, err := w.p.Pool.Exec(context.Background(), q, u.ID); err != nil {
		w.t.Fatal(err)
	}
}

func pw(s string) *secret.Secret {
	p := secret.New(s)
	return &p
}

// AC-01, AC-03: the actors, the validation, the password and the
// passwordless path, the conflicts and the events; no row, mail or event
// on any refusal.
// AC: SPEC-0010 AC-01
// AC: SPEC-0010 AC-03
func TestAttackAdminCreate(t *testing.T) {
	w := newAdminWorld(t)
	root := w.p.CreateUser("ac-root", true)
	usersAdmin := w.p.CreateUser("ac-users", false)
	nodeAdmin := w.p.CreateUser("ac-node", false)
	reader := w.p.CreateUser("ac-reader", false)
	plain := w.p.CreateUser("ac-plain", false)
	suspended := w.p.CreateUser("ac-suspended", false)
	nodeA := ids.New(ids.Node)
	w.roles.set(usersAdmin.ID, map[permissions.Permission][]string{permissions.AdminUsersManage: all, permissions.AdminUsersRead: all})
	w.roles.set(suspended.ID, map[permissions.Permission][]string{permissions.AdminUsersManage: all, permissions.AdminUsersRead: all})
	w.roles.set(nodeAdmin.ID, map[permissions.Permission][]string{permissions.AdminUsersManage: {nodeA}, permissions.AdminUsersRead: {nodeA}})
	w.roles.set(reader.ID, map[permissions.Permission][]string{permissions.AdminUsersRead: all})

	// A root admin (a plain session, no sudo) with a password: the account
	// is ready, logs in, is no root, and the event carries source api, the
	// human actor and the client, never the password or its hash.
	const rootPw = "the root chose this password"
	var u auth.User
	err := inTx(t, w.p, func(tx pgx.Tx) error {
		var err error
		u, err = w.adm.Create(context.Background(), tx, w.human(root), auth.AdminCreate{
			Username: " AC-Made-By-Root ", Email: " AC-Made-By-Root@Example.test ", Password: pw(rootPw),
		})
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if u.Username != "ac-made-by-root" || u.Email != "ac-made-by-root@example.test" || u.RootAdmin || !ids.Valid(ids.User, u.ID) {
		t.Fatalf("created %+v", u)
	}
	var rootFlag, pending bool
	var hash *string
	if err := w.p.Pool.QueryRow(context.Background(), "SELECT root_admin, setup_pending, password_hash FROM auth.users WHERE id = $1", u.ID).
		Scan(&rootFlag, &pending, &hash); err != nil || rootFlag || pending || hash == nil || !strings.HasPrefix(*hash, "$argon2id$") {
		t.Fatalf("row root %v pending %v hash %v (%v)", rootFlag, pending, hash != nil, err)
	}
	loginAs(t, w.p, paneltest.User{Username: u.Username, Password: rootPw}, false)
	cliCreates := len(w.rec.Events(t, activity.AdminUserCreate)) - 1 // paneltest.CreateUser records its own
	ev := w.rec.Events(t, activity.AdminUserCreate)[cliCreates:]
	if len(ev) != 1 || ev[0].Subject("user") != u.ID || ev[0].Actor.Kind != "user" || actorID(ev[0]) != root.ID || !ev[0].Actor.IsAdmin ||
		ev[0].Properties["source"] != auth.SourceAPI || ev[0].Properties["setup_pending"] != false ||
		ev[0].IP == nil || *ev[0].IP != testClient.IP.String() {
		t.Fatalf("admin:user.create %+v", ev)
	}
	if strings.Contains(ev[0].Raw, rootPw) || strings.Contains(ev[0].Raw, "argon2") {
		t.Fatalf("the event carries the password: %s", ev[0].Raw)
	}
	if n := w.createdState("ac-made-by-root").mails; n != 0 {
		t.Fatalf("%d mails for an account with a password", n)
	}

	// A role holder with admin.users.manage on every node, without a
	// password: setup_pending with its account_setup mail.
	p, err := w.create(w.human(usersAdmin), "ac-invited", nil)
	if err != nil {
		t.Fatal(err)
	}
	if st := stateOf(t, w.p, p.ID); !st.pending || st.openTokens != 1 {
		t.Fatalf("passwordless account %+v", st)
	}
	if m := w.m.Last(t, auth.TemplateAccountSetup, p.ID); m.Address != "ac-invited@example.test" {
		t.Fatalf("setup mail %+v", m)
	}
	ev = w.rec.Events(t, activity.AdminUserCreate)[cliCreates:]
	if len(ev) != 2 || ev[1].Subject("user") != p.ID || actorID(ev[1]) != usersAdmin.ID || ev[1].Properties["setup_pending"] != true ||
		ev[1].Properties["source"] != auth.SourceAPI {
		t.Fatalf("admin:user.create (passwordless) %+v", ev)
	}

	// An application key of the root with admin.users.manage: actor_kind
	// api_key, never a root account.
	key := w.appKey(root, permissions.AdminUsersManage)
	k, err := w.create(key, "ac-by-key", pw("the key chose this password"))
	if err != nil {
		t.Fatal(err)
	}
	if err := w.p.Pool.QueryRow(context.Background(), "SELECT root_admin FROM auth.users WHERE id = $1", k.ID).Scan(&rootFlag); err != nil || rootFlag {
		t.Fatalf("key-created account root %v (%v)", rootFlag, err)
	}
	ev = w.rec.Events(t, activity.AdminUserCreate)[cliCreates:]
	if len(ev) != 3 || ev[2].Subject("user") != k.ID || ev[2].Actor.Kind != "api_key" || actorID(ev[2]) != key.Key.ID || ev[2].Actor.IsAdmin {
		t.Fatalf("admin:user.create by the key %+v", ev)
	}

	// The CLI actor records source cli and the system actor.
	if _, err := w.create(auth.SystemAdmin(), "ac-by-cli", nil); err != nil {
		t.Fatal(err)
	}
	ev = w.rec.Events(t, activity.AdminUserCreate)[cliCreates:]
	if len(ev) != 4 || ev[3].Actor.Kind != "system" || ev[3].Properties["source"] != auth.SourceCLI {
		t.Fatalf("admin:user.create by the CLI %+v", ev)
	}

	// Refusals: each leaves no row, no mail and no event.
	good := pw("a perfectly fine password")
	// The permission, held on every node (users are node-independent, D4).
	w.refusedCreate(w.human(nodeAdmin), "ac-refused-node", good, apierrors.Forbidden)
	w.refusedCreate(w.human(nodeAdmin), "ac-refused-node-nopw", nil, apierrors.Forbidden)
	w.refusedCreate(w.human(reader), "ac-refused-reader", good, apierrors.Forbidden)
	w.refusedCreate(w.human(plain), "ac-refused-plain", good, apierrors.Forbidden)
	// A key with only admin.users.read.
	w.refusedCreate(w.appKey(root, permissions.AdminUsersRead), "ac-refused-key", good, apierrors.Forbidden)
	// A suspended actor (its session predates the suspension).
	sus := w.human(suspended)
	w.suspend(suspended, true)
	w.refusedCreate(sus, "ac-refused-suspended", good, apierrors.AccountSuspended)
	w.refusedCreate(sus, "ac-refused-suspended-nopw", nil, apierrors.AccountSuspended)
	w.suspend(suspended, false)
	// A session after an auth_version bump acts no more; nor does no
	// actor at all.
	stale := w.human(usersAdmin)
	if err := w.adm.RevokeSessions(context.Background(), w.human(root), usersAdmin.ID); err != nil {
		t.Fatal(err)
	}
	w.refusedCreate(stale, "ac-refused-stale", good, apierrors.Unauthorized)
	w.refusedCreate(auth.AdminActor{}, "ac-refused-anonymous", good, apierrors.Unauthorized)
	// Mail not configured: no passwordless account (409
	// mail_not_configured); with a password it still works.
	w.m.SetConfigured(false)
	w.refusedCreate(w.human(root), "ac-refused-nomail", nil, apierrors.MailNotConfigured)
	// A refused actor learns nothing about the mail setup.
	w.refusedCreate(w.human(plain), "ac-refused-nomail-plain", nil, apierrors.Forbidden)
	if _, err := w.create(w.human(root), "ac-nomail-pw", good); err != nil {
		t.Fatalf("a password account without mail: %v", err)
	}
	w.m.SetConfigured(true)
	// Validation (SPEC-0001, SPEC-0009 rules).
	w.refusedCreate(w.human(root), "x", good, apierrors.ValidationFailed)
	w.refusedCreate(w.human(root), "-ac-leading-dash", good, apierrors.ValidationFailed)
	w.refusedCreate(w.human(root), "ac-short-pw", pw("short"), apierrors.ValidationFailed)
	w.refusedCreate(w.human(root), "ac-long-pw", pw(strings.Repeat("ä", 600)), apierrors.ValidationFailed)
	err = inTx(t, w.p, func(tx pgx.Tx) error {
		_, err := w.adm.Create(context.Background(), tx, w.human(root), auth.AdminCreate{Username: "ac-bad-email-two", Email: "no address"})
		return err
	})
	wantCode(t, err, apierrors.ValidationFailed)
	// Conflicts: a taken username, a taken email (case-insensitive).
	events := len(w.rec.Events(t, activity.AdminUserCreate))
	for _, in := range []auth.AdminCreate{
		{Username: "ac-made-by-root", Email: "fresh-one@example.test", Password: good},
		{Username: "ac-fresh-two", Email: "AC-Made-By-Root@Example.test", Password: good},
		{Username: "ac-invited", Email: "fresh-three@example.test"},
	} {
		var users int
		err := inTx(t, w.p, func(tx pgx.Tx) error {
			_, err := w.adm.Create(context.Background(), tx, w.human(root), in)
			// The savepoint keeps the caller's transaction usable.
			if qerr := tx.QueryRow(context.Background(), "SELECT count(*) FROM auth.users").Scan(&users); qerr != nil {
				t.Fatalf("transaction aborted after the conflict: %v", qerr)
			}
			return err
		})
		wantCode(t, err, apierrors.Conflict)
	}
	if n := len(w.rec.Events(t, activity.AdminUserCreate)); n != events {
		t.Fatalf("%d events after conflicts, want %d", n, events)
	}
}

// AC-03: two concurrent creations of one username, one waiting on the
// other's uncommitted row: exactly one account and one event, the other
// answers 409 conflict.
// AC: SPEC-0010 AC-03
func TestAttackAdminCreateUsernameRace(t *testing.T) {
	w := newAdminWorld(t)
	ctx := context.Background()
	root := w.p.CreateUser("acr-root", true)
	other := w.p.CreateUser("acr-other", true)
	first, second := w.human(root), w.human(other)
	events := len(w.rec.Events(t, activity.AdminUserCreate))

	tx, err := w.p.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := w.adm.Create(ctx, tx, first, auth.AdminCreate{Username: "acr-same", Email: "acr-one@example.test", Password: pw("the first password here")}); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		done <- inTx(t, w.p, func(tx pgx.Tx) error {
			_, err := w.adm.Create(ctx, tx, second, auth.AdminCreate{Username: "acr-same", Email: "acr-two@example.test", Password: pw("the second password here")})
			return err
		})
	}()
	// The second creation waits for the first one's unique index entry.
	w.p.WaitReadyOrBlocked(t, nil)
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	wantCode(t, <-done, apierrors.Conflict)
	if st := w.createdState("acr-same"); st.users != 1 || st.events != events+1 {
		t.Fatalf("after the race %+v", st)
	}

	// Free-running: several creations of one name at once.
	beforeMany := w.createdState("acr-many")
	const n = 6
	errs := make([]error, n)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := range n {
		actor := first
		if i%2 == 1 {
			actor = second
		}
		wg.Go(func() {
			<-start
			errs[i] = inTx(t, w.p, func(tx pgx.Tx) error {
				_, err := w.adm.Create(ctx, tx, actor, auth.AdminCreate{
					Username: "acr-many", Email: "acr-many-" + strconv.Itoa(i) + "@example.test", Password: pw("a password for the race"),
				})
				return err
			})
		})
	}
	close(start)
	wg.Wait()
	ok := 0
	for _, err := range errs {
		switch {
		case err == nil:
			ok++
		case problemCode(err) == apierrors.Conflict:
		default:
			t.Fatalf("unexpected error: %v", err)
		}
	}
	if st := w.createdState("acr-many"); ok != 1 || st.users != 1 || st.events != beforeMany.events+1 || st.mails != beforeMany.mails {
		t.Fatalf("%d creations succeeded, after %+v (before %+v)", ok, st, beforeMany)
	}
}

// AC-01: TASK-0092's createAdminUser runs Create and
// authz.Roles.SetUserRoles in one transaction. Concurrent creations by one
// actor, each joined by a role assignment, all commit: the actor's row is
// locked FOR UPDATE from the start, so the role writer's FOR UPDATE never
// upgrades a share lock another creation holds (no deadlock).
// AC: SPEC-0010 AC-01
func TestAttackAdminCreateJoinsRoleAssignment(t *testing.T) {
	w := newMfaWorld(t)
	ctx := context.Background()
	adm := w.p.App.Auth.Admin()
	root := w.p.CreateUser("acj-root", true)
	rootSubj := authz.Subject{UserID: root.ID, RootAdmin: true}
	name, scope, keys := "acj-users", authz.AllNodes(), []string{string(permissions.AdminUsersRead)}
	role, err := w.p.App.Roles.Create(ctx, rootSubj, authz.RoleInput{Name: &name, Permissions: &keys, Nodes: &scope})
	if err != nil {
		t.Fatal(err)
	}
	s, _ := w.session(root)
	actor := auth.HumanAdmin(s, testClient)
	events := len(w.rec.Events(t, activity.AdminUserCreate))
	const n = 6
	errs := make([]error, n)
	made := make([]string, n)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := range n {
		wg.Go(func() {
			<-start
			errs[i] = inTx(t, w.p, func(tx pgx.Tx) error {
				u, err := adm.Create(ctx, tx, actor, auth.AdminCreate{Username: "acj-user-" + strconv.Itoa(i), Email: "acj-" + strconv.Itoa(i) + "@example.test"})
				if err != nil {
					return err
				}
				made[i] = u.ID
				_, err = w.p.App.Roles.SetUserRoles(ctx, tx, rootSubj, u.ID, []string{role.ID})
				return err
			})
		})
	}
	close(start)
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Fatalf("creation %d: %v", i, err)
		}
	}
	var assigned int
	if err := w.p.Pool.QueryRow(ctx, "SELECT count(*) FROM authz.user_roles WHERE user_id = ANY($1) AND role_id = $2", made, role.ID).Scan(&assigned); err != nil || assigned != n {
		t.Fatalf("%d role assignments (%v), want %d", assigned, err, n)
	}
	if ev := w.rec.Events(t, activity.AdminUserCreate); len(ev) != events+n {
		t.Fatalf("%d admin:user.create events, want %d", len(ev)-events, n)
	}

	// A role assignment that fails rolls the creation back with it: no
	// account, no setup token, no queued mail and no event, with and
	// without a password.
	type leftovers struct{ users, tokens, mails, events int }
	state := func() leftovers {
		t.Helper()
		var l leftovers
		if err := w.p.Pool.QueryRow(ctx, `SELECT
			(SELECT count(*) FROM auth.users WHERE username = 'acj-rolled-back'),
			(SELECT count(*) FROM auth.one_time_tokens),
			(SELECT count(*) FROM authfake.mails)`).Scan(&l.users, &l.tokens, &l.mails); err != nil {
			t.Fatal(err)
		}
		l.events = len(w.rec.Events(t, activity.AdminUserCreate))
		return l
	}
	for _, password := range []*secret.Secret{pw("a password rolled back"), nil} {
		before := state()
		created := false
		err = inTx(t, w.p, func(tx pgx.Tx) error {
			u, err := adm.Create(ctx, tx, actor, auth.AdminCreate{Username: "acj-rolled-back", Email: "acj-rolled-back@example.test", Password: password})
			if err != nil {
				return err
			}
			created = true
			_, err = w.p.App.Roles.SetUserRoles(ctx, tx, rootSubj, u.ID, []string{ids.New(ids.Role)})
			return err
		})
		if err == nil || !created {
			t.Fatalf("password %v: created %v, role assignment with an unknown role: %v", password != nil, created, err)
		}
		if after := state(); after != before {
			t.Fatalf("password %v: rollback left %+v (before %+v)", password != nil, after, before)
		}
	}
}

// AC-02, AC-03: the rename by every actor kind, the dominance refusal, the
// username rules, the conflict, no auth_version bump and no change limit,
// admin:user.update with changed [username]; no change and no event on
// any refusal.
// AC: SPEC-0010 AC-02
// AC: SPEC-0010 AC-03
func TestAttackAdminSetUsername(t *testing.T) {
	w := newAdminWorld(t)
	ctx := context.Background()
	root := w.p.CreateUser("asu-root", true)
	usersAdmin := w.p.CreateUser("asu-users", false)
	nodeAdmin := w.p.CreateUser("asu-node", false)
	nodesAdmin := w.p.CreateUser("asu-nodes", false)
	suspended := w.p.CreateUser("asu-suspended", false)
	plain := w.p.CreateUser("asu-plain", false)
	taken := w.p.CreateUser("asu-taken", false)
	target := w.p.CreateUser("asu-target", false)
	nodeA := ids.New(ids.Node)
	users := map[permissions.Permission][]string{permissions.AdminUsersManage: all, permissions.AdminUsersRead: all}
	w.roles.set(usersAdmin.ID, users)
	w.roles.set(suspended.ID, users)
	w.roles.set(nodeAdmin.ID, map[permissions.Permission][]string{permissions.AdminUsersManage: {nodeA}, permissions.AdminUsersRead: {nodeA}})
	w.roles.set(nodesAdmin.ID, map[permissions.Permission][]string{
		permissions.AdminUsersManage: all, permissions.AdminUsersRead: all, permissions.AdminNodesManage: all, permissions.AdminNodesRead: all,
	})

	nameOf := func(id string) string {
		t.Helper()
		var n string
		if err := w.p.Pool.QueryRow(ctx, "SELECT username FROM auth.users WHERE id = $1", id).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	updates := func() []string {
		var out []string
		for _, ev := range w.rec.Events(t, activity.AdminUserUpdate) {
			out = append(out, ev.Subject("user")+":"+strings.Join(changedKeys(ev), ","))
		}
		return out
	}
	refused := func(actor auth.AdminActor, u paneltest.User, name string, code apierrors.Code) {
		t.Helper()
		before, events := nameOf(u.ID), len(updates())
		wantCode(t, w.adm.SetUsername(ctx, actor, u.ID, name), code)
		if nameOf(u.ID) != before || len(updates()) != events {
			t.Fatalf("refused rename of %s changed something", u.Username)
		}
	}

	// A root admin (no sudo): the name changes, auth_version and the
	// sessions stay, the target's own change limit is not spent, the new
	// name logs in.
	w.session(target)
	before, head := stateOf(t, w.p, target.ID), revocationHead(t, w.p)
	if err := w.adm.SetUsername(ctx, w.human(root), target.ID, " ASU-Renamed "); err != nil {
		t.Fatal(err)
	}
	after := stateOf(t, w.p, target.ID)
	if nameOf(target.ID) != "asu-renamed" || after.authVersion != before.authVersion || after.sessions != before.sessions ||
		userRevoked(t, w.p, target.ID, before.authVersion+1, head) {
		t.Fatalf("rename: %q %+v → %+v", nameOf(target.ID), before, after)
	}
	var spent int
	if err := w.p.Pool.QueryRow(ctx, "SELECT count(*) FROM auth.account_changes WHERE user_id = $1", target.ID).Scan(&spent); err != nil || spent != 0 {
		t.Fatalf("%d own changes spent (%v)", spent, err)
	}
	target.Username = "asu-renamed"
	loginAs(t, w.p, target, false)
	ev := w.rec.Events(t, activity.AdminUserUpdate)
	if len(ev) != 1 || ev[0].Subject("user") != target.ID || actorID(ev[0]) != root.ID || !ev[0].Actor.IsAdmin ||
		strings.Join(changedKeys(ev[0]), ",") != "username" || ev[0].IP == nil {
		t.Fatalf("admin:user.update %+v", ev)
	}
	// Unchanged: nothing recorded.
	if err := w.adm.SetUsername(ctx, w.human(root), target.ID, "asu-renamed"); err != nil || len(updates()) != 1 {
		t.Fatalf("unchanged rename: %v %v", err, updates())
	}

	// A role holder with admin.users.manage on every node.
	if err := w.adm.SetUsername(ctx, w.human(usersAdmin), target.ID, "asu-by-holder"); err != nil {
		t.Fatal(err)
	}
	// An application key of the root.
	key := w.appKey(root, permissions.AdminUsersManage)
	if err := w.adm.SetUsername(ctx, key, target.ID, "asu-by-key"); err != nil {
		t.Fatal(err)
	}
	ev = w.rec.Events(t, activity.AdminUserUpdate)
	if len(ev) != 3 || actorID(ev[1]) != usersAdmin.ID || ev[2].Actor.Kind != "api_key" || actorID(ev[2]) != key.Key.ID {
		t.Fatalf("admin:user.update by holder and key %+v", ev)
	}
	target.Username = "asu-by-key"

	// Refusals.
	refused(w.human(nodeAdmin), target, "asu-refused", apierrors.Forbidden)
	refused(w.human(plain), target, "asu-refused", apierrors.Forbidden)
	refused(w.appKey(root, permissions.AdminUsersRead), target, "asu-refused", apierrors.Forbidden)
	sus := w.human(suspended)
	w.suspend(suspended, true)
	refused(sus, target, "asu-refused", apierrors.AccountSuspended)
	w.suspend(suspended, false)
	// Dominance (D25): the users admin does not dominate an admin with
	// admin.nodes.manage nor a root; the root's key never acts as root.
	refused(w.human(usersAdmin), nodesAdmin, "asu-refused", apierrors.TargetNotDominated)
	refused(w.human(nodesAdmin), root, "asu-refused", apierrors.TargetNotDominated)
	refused(key, w.p.CreateUser("asu-root-two", true), "asu-refused", apierrors.TargetNotDominated)
	// The own account goes through the account route (sudo, limit).
	refused(w.human(usersAdmin), usersAdmin, "asu-refused", apierrors.Forbidden)
	refused(key, root, "asu-refused", apierrors.Forbidden)
	// Username rules, conflict, missing target.
	refused(w.human(root), target, "x", apierrors.ValidationFailed)
	refused(w.human(root), target, "-dash-first", apierrors.ValidationFailed)
	refused(w.human(root), target, strings.Repeat("a", 33), apierrors.ValidationFailed)
	refused(w.human(root), target, taken.Username, apierrors.Conflict)
	refused(w.human(root), target, " ASU-Taken ", apierrors.Conflict)
	wantCode(t, w.adm.SetUsername(ctx, w.human(root), ids.New(ids.User), "asu-nobody"), apierrors.NotFound)

	// Two concurrent renames of different users to one name: one wins.
	a, b := w.p.CreateUser("asu-race-a", false), w.p.CreateUser("asu-race-b", false)
	events := len(updates())
	errs := make([]error, 2)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i, u := range []paneltest.User{a, b} {
		wg.Go(func() {
			<-start
			errs[i] = w.adm.SetUsername(ctx, auth.SystemAdmin(), u.ID, "asu-race-same")
		})
	}
	close(start)
	wg.Wait()
	if (errs[0] == nil) == (errs[1] == nil) {
		t.Fatalf("race: %v / %v", errs[0], errs[1])
	}
	for _, err := range errs {
		if err != nil {
			wantCode(t, err, apierrors.Conflict)
		}
	}
	winner, loser := a, b
	if errs[0] != nil {
		winner, loser = b, a
	}
	if nameOf(winner.ID) != "asu-race-same" || nameOf(loser.ID) != loser.Username {
		t.Fatalf("after the race: winner %q, loser %q (was %q)", nameOf(winner.ID), nameOf(loser.ID), loser.Username)
	}
	if got := updates(); len(got) != events+1 || got[len(got)-1] != winner.ID+":username" {
		t.Fatalf("admin:user.update after the race %v", got[events:])
	}
}
