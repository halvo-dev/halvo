package auth_test

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/netip"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"golang.org/x/crypto/ssh"

	"github.com/halvo/halvo/gen/activity"
	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/auth"
	"github.com/halvo/halvo/internal/panel/auth/authfake"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/halvo/halvo/internal/shared/secret"
)

// TASK-0545: the admin actions on another user's preferences, keys, identities
// and reset mail, and the account side of the suspension of all servers of a
// user (its servers side: internal/panel/servers).

// accessPerms are the permissions of the eight operations.
var accessPerms = []permissions.Permission{
	permissions.AdminUsersPreferences, permissions.AdminUsersApiKeysRead, permissions.AdminUsersApiKeysDelete,
	permissions.AdminUsersSshKeysRead, permissions.AdminUsersSshKeysDelete, permissions.AdminUsersIdentityUnlink,
	permissions.AdminUsersPasswordReset, permissions.AdminUsersServersSuspension,
}

// accessTarget is a user with one of each credential.
type accessTarget struct {
	paneltest.User
	key    auth.KeyInfo
	rawKey secret.Secret
	ssh    auth.SSHKey
	sshPub ssh.PublicKey
}

type accessWorld struct {
	*adminWorld
	root paneltest.User
	// admin holds every permission of accessPerms and none beside them.
	admin paneltest.User
	// idp is an enabled provider that every accessTarget is linked to.
	idp string
}

func newAccessWorld(t *testing.T) *accessWorld {
	t.Helper()
	w := &accessWorld{adminWorld: newAdminWorld(t)}
	w.root = w.p.CreateUser("access-root", true)
	w.admin = w.p.CreateUser("access-admin", false)
	w.grant(w.admin, accessPerms...)
	w.idp = w.provider("Access GitHub", true)
	return w
}

// grant gives u the permissions on every node.
func (w *accessWorld) grant(u paneltest.User, perms ...permissions.Permission) {
	m := map[permissions.Permission][]string{permissions.AdminUsersRead: all}
	for _, p := range perms {
		m[p] = all
	}
	w.roles.set(u.ID, m)
}

func (w *accessWorld) exec(sql string, args ...any) {
	w.t.Helper()
	if _, err := w.p.Pool.Exec(context.Background(), sql, args...); err != nil {
		w.t.Fatal(err)
	}
}

func (w *accessWorld) provider(name string, enabled bool) string {
	w.t.Helper()
	id := ids.New(ids.IdentityProvider)
	w.exec(`INSERT INTO auth.identity_providers (id, kind, name, client_id, enabled, created_at, updated_at)
		VALUES ($1, 'github', $2, 'client', $3, now(), now())`, id, name, enabled)
	return id
}

func (w *accessWorld) link(u paneltest.User, idpID string) {
	w.t.Helper()
	w.exec(`INSERT INTO auth.identities (id, user_id, idp_id, issuer, subject, created_at)
		VALUES ($1, $2, $3, 'github.com', $4, now())`, ids.New(ids.Identity), u.ID, idpID, idpID+"/"+u.ID)
}

func (w *accessWorld) target(name string, root bool) accessTarget {
	w.t.Helper()
	tg := accessTarget{User: w.p.CreateUser(name, root)}
	tg.key, tg.rawKey = w.accountKey(tg.User)
	tg.ssh, tg.sshPub = w.addSSHKey(w.sudo(tg.User), "Laptop")
	w.link(tg.User, w.idp)
	return tg
}

// row is everything of a user that the operations can change, as text.
func (w *accessWorld) row(userID string) string {
	w.t.Helper()
	var s string
	if err := w.p.Pool.QueryRow(context.Background(), `SELECT concat_ws(' ', u.auth_version, u.suspended_at, p.timezone, p.language,
		(SELECT string_agg(id, ',' ORDER BY id) FROM auth.api_keys WHERE user_id = u.id),
		(SELECT string_agg(id, ',' ORDER BY id) FROM auth.ssh_keys WHERE user_id = u.id),
		(SELECT string_agg(id, ',' ORDER BY id) FROM auth.identities WHERE user_id = u.id),
		(SELECT string_agg(encode(token_sha256, 'hex'), ',') FROM auth.one_time_tokens WHERE user_id = u.id),
		(SELECT count(*) FROM auth.sessions WHERE user_id = u.id),
		(SELECT count(*) FROM authz.revocation_log WHERE user_id = u.id))
		FROM auth.users u LEFT JOIN auth.account_preferences p ON p.user_id = u.id WHERE u.id = $1`, userID).Scan(&s); err != nil {
		w.t.Fatal(err)
	}
	return s
}

// counters is the number of rate limit counters.
func (w *accessWorld) counters() int {
	w.t.Helper()
	return countRows(w.t, w.p, "SELECT count(*) FROM platform.rate_counters")
}

// accessAction is one of the operations, run by actor on tg.
type accessAction struct {
	name  string
	perm  permissions.Permission
	event activity.Name
	// sudo: needs sudo mode; keys: open to application keys.
	sudo, keys bool
	// class is the permission that the dominance rule asks for on the nodes of
	// the target's servers.
	class permissions.Permission
	run   func(w *accessWorld, actor auth.AdminActor, tg accessTarget) error
}

// authorizeSuspension runs the account side of the suspension of all servers.
func (w *accessWorld) authorizeSuspension(actor auth.AdminActor, targetID string) error {
	authorize, err := w.adm.ServersSuspension(actor, targetID)
	if err != nil {
		return err
	}
	ctx := context.Background()
	return db.InTx(ctx, w.p.Pool, func(tx pgx.Tx) error { return authorize(ctx, tx) })
}

func accessActions() []accessAction {
	ctx := context.Background()
	details, suspend := permissions.AdminServersDetails, permissions.AdminServersSuspend
	return []accessAction{
		{"preferences", permissions.AdminUsersPreferences, activity.AdminUserPreferencesUpdate, false, true, details,
			func(w *accessWorld, a auth.AdminActor, tg accessTarget) error {
				return w.adm.SetPreferences(ctx, a, tg.ID, auth.AdminPreferences{Timezone: ptrTo("America/New_York")})
			}},
		{"list API keys", permissions.AdminUsersApiKeysRead, activity.AdminUserApiKeysRead, false, false, details,
			func(w *accessWorld, a auth.AdminActor, tg accessTarget) error {
				_, err := w.adm.ListKeys(ctx, a, tg.ID, "", 50)
				return err
			}},
		{"delete API key", permissions.AdminUsersApiKeysDelete, activity.AdminUserApiKeyDelete, true, false, details,
			func(w *accessWorld, a auth.AdminActor, tg accessTarget) error {
				return w.adm.DeleteKey(ctx, a, tg.ID, tg.key.ID)
			}},
		{"list SSH keys", permissions.AdminUsersSshKeysRead, activity.AdminUserSshKeysRead, false, false, details,
			func(w *accessWorld, a auth.AdminActor, tg accessTarget) error {
				_, err := w.adm.ListSSHKeys(ctx, a, tg.ID)
				return err
			}},
		{"delete SSH key", permissions.AdminUsersSshKeysDelete, activity.AdminUserSshKeyDelete, true, false, details,
			func(w *accessWorld, a auth.AdminActor, tg accessTarget) error {
				return w.adm.DeleteSSHKey(ctx, a, tg.ID, tg.ssh.ID)
			}},
		{"list identities", permissions.AdminUsersIdentityUnlink, "", false, false, details,
			func(w *accessWorld, a auth.AdminActor, tg accessTarget) error {
				_, err := w.adm.ListIdentities(ctx, a, tg.ID)
				return err
			}},
		{"unlink identity", permissions.AdminUsersIdentityUnlink, activity.AdminUserIdentityUnlink, true, false, details,
			func(w *accessWorld, a auth.AdminActor, tg accessTarget) error {
				return w.adm.UnlinkIdentity(ctx, a, tg.ID, w.idp)
			}},
		{"password reset", permissions.AdminUsersPasswordReset, activity.AdminUserPasswordResetSend, true, false, details,
			func(w *accessWorld, a auth.AdminActor, tg accessTarget) error {
				return w.adm.SendPasswordReset(ctx, a, tg.ID)
			}},
		{"suspend servers", permissions.AdminUsersServersSuspension, "", true, false, suspend,
			func(w *accessWorld, a auth.AdminActor, tg accessTarget) error {
				return w.authorizeSuspension(a, tg.ID)
			}},
	}
}

func ptrTo[T any](v T) *T { return &v }

func without(list []permissions.Permission, p permissions.Permission) []permissions.Permission {
	return slices.DeleteFunc(slices.Clone(list), func(x permissions.Permission) bool { return x == p })
}

// Every operation is refused without its own permission, without sudo mode
// where it is destructive, with an API key where it needs a session or with a
// scope that does not cover it, on a user the admin does not dominate, on the
// own account and on an unknown user. A refusal changes nothing, records
// nothing and sends nothing.
//
// Task: TASK-0545 AC-01
func TestAttackAdminUserAccessRefusals(t *testing.T) {
	w := newAccessWorld(t)
	ctx := context.Background()
	nodeA, nodeB := w.p.EnrollNode("access-a"), w.p.EnrollNode("access-b")
	nodeA.MustHello(t)
	nodeB.MustHello(t)
	plain := w.target("access-plain", false)
	rootTarget := w.target("access-root-two", true)
	stronger := w.target("access-stronger", false)
	w.grant(stronger.User, permissions.AdminNodesManage)
	owner := w.target("access-owner", false)
	member := w.target("access-member", false)
	cookie := w.p.Login(w.root)
	w.p.CreateServer(cookie, nodeA.NodeID, owner.ID)
	foreign, _ := w.p.CreateServer(cookie, nodeB.NodeID, owner.ID)
	w.member(member.User, foreign)
	var self accessTarget
	unknown := accessTarget{User: paneltest.User{ID: ids.New(ids.User)}}
	malformed := accessTarget{User: paneltest.User{ID: "../usr"}}

	for _, a := range accessActions() {
		t.Run(a.name, func(t *testing.T) {
			actor := func(perms ...permissions.Permission) auth.AdminActor {
				w.grant(w.admin, perms...)
				if a.sudo {
					return w.sudoer(w.admin)
				}
				return w.human(w.admin)
			}
			refused := func(why string, act auth.AdminActor, tg accessTarget, code apierrors.Code) {
				t.Helper()
				known := tg.Username != ""
				var before string
				if known {
					before = w.row(tg.ID)
				}
				events, mails := 0, len(w.m.Mails(t, ""))
				if a.event != "" {
					events = len(w.rec.Events(t, a.event))
				}
				if err := a.run(w, act, tg); problemCode(err) != code {
					t.Errorf("%s: %v, want %s", why, err, code)
				}
				if known {
					if after := w.row(tg.ID); after != before {
						t.Errorf("%s changed the user:\n%s\n%s", why, before, after)
					}
				}
				if n := len(w.m.Mails(t, "")); n != mails {
					t.Errorf("%s sent %d mails", why, n-mails)
				}
				if a.event != "" {
					if n := len(w.rec.Events(t, a.event)); n != events {
						t.Errorf("%s recorded %d events", why, n-events)
					}
				}
			}

			// admin.users.manage and the seven other permissions do not cover it.
			refused("without the permission", actor(append(without(accessPerms, a.perm), permissions.AdminUsersManage)...), plain, apierrors.Forbidden)
			w.grant(w.admin, accessPerms...)
			if a.sudo {
				refused("without sudo", w.human(w.admin), plain, apierrors.SudoRequired)
			}
			if a.keys {
				refused("by a key with another scope", w.appKey(w.root, permissions.AdminUsersManage), plain, apierrors.Forbidden)
			} else {
				refused("by an application key", w.appKey(w.root, permissions.AdminUsersManage), plain, apierrors.ApiKeyNotAllowed)
			}

			refused("on a root admin", actor(accessPerms...), rootTarget, apierrors.TargetNotDominated)
			refused("on a stronger role holder", actor(accessPerms...), stronger, apierrors.TargetNotDominated)
			// The server key of the class counts on every node of the user's
			// servers, owned or shared.
			onA := map[permissions.Permission][]string{permissions.AdminUsersRead: all, a.perm: all,
				permissions.AdminServersRead: {nodeA.NodeID}, a.class: {nodeA.NodeID}}
			scoped := actor(accessPerms...)
			w.roles.set(w.admin.ID, onA)
			refused("on an owner with a server on a foreign node", scoped, owner, apierrors.TargetNotDominated)
			refused("on a member of a server on a foreign node", scoped, member, apierrors.TargetNotDominated)

			self = accessTarget{User: w.admin, key: plain.key, ssh: plain.ssh}
			refused("on the own account", actor(accessPerms...), self, apierrors.Forbidden)
			refused("on an unknown user", actor(accessPerms...), unknown, apierrors.NotFound)
			refused("on a malformed user ID", actor(accessPerms...), malformed, apierrors.NotFound)
			// An actor whose session ended after the request was authenticated.
			ended := actor(accessPerms...)
			w.exec("DELETE FROM auth.sessions WHERE user_id = $1", w.admin.ID)
			refused("by an ended session", ended, plain, apierrors.Unauthorized)

			// With the class key on both nodes the owner is dominated again, and
			// the operation goes through and records its event.
			both := []string{nodeA.NodeID, nodeB.NodeID}
			allowed := actor(accessPerms...)
			w.roles.set(w.admin.ID, map[permissions.Permission][]string{permissions.AdminUsersRead: all, a.perm: all,
				permissions.AdminServersRead: both, a.class: both})
			w.exec("DELETE FROM platform.rate_counters")
			if err := a.run(w, allowed, owner); err != nil {
				t.Fatalf("on a dominated owner: %v", err)
			}
			if a.event == "" {
				return
			}
			ev := w.rec.Events(t, a.event)
			if len(ev) != 1 || ev[0].Subject("user") != owner.ID || actorID(ev[0]) != w.admin.ID || !ev[0].Actor.IsAdmin || ev[0].IP == nil {
				t.Fatalf("%s %+v", a.event, ev)
			}
		})
	}
	// The preferences are the one operation of an application key.
	w.grant(w.admin, accessPerms...)
	if err := w.adm.SetPreferences(ctx, w.appKey(w.root, permissions.AdminUsersPreferences), plain.ID, auth.AdminPreferences{Language: ptrTo("de")}); err != nil {
		t.Fatalf("preferences by a key: %v", err)
	}
	if ev := w.rec.Events(t, activity.AdminUserPreferencesUpdate); len(ev) != 2 || ev[1].Actor.Kind != "api_key" || ev[1].Subject("user") != plain.ID {
		t.Fatalf("preferences event of a key %+v", ev)
	}
}

// The preferences change only what the request names, are checked like the
// user's own, record the names of the changed fields and end no session.
//
// Task: TASK-0545 AC-01
func TestAdminSetPreferences(t *testing.T) {
	w := newAccessWorld(t)
	ctx := context.Background()
	u := w.p.CreateUser("prefs-user", false)
	w.session(u)
	version := stateOf(t, w.p, u.ID)
	stored := func() string {
		t.Helper()
		var tz, lang string
		if err := w.p.Pool.QueryRow(ctx, "SELECT coalesce(timezone, '-'), coalesce(language, '-') FROM auth.account_preferences WHERE user_id = $1", u.ID).Scan(&tz, &lang); err != nil {
			t.Fatal(err)
		}
		return tz + " " + lang
	}
	set := func(in auth.AdminPreferences) error { return w.adm.SetPreferences(ctx, w.human(w.admin), u.ID, in) }

	if err := set(auth.AdminPreferences{Timezone: ptrTo("Europe/Berlin"), Language: ptrTo("de")}); err != nil {
		t.Fatal(err)
	}
	if got := stored(); got != "Europe/Berlin de" {
		t.Fatalf("stored %q", got)
	}
	if err := set(auth.AdminPreferences{Language: ptrTo("en")}); err != nil {
		t.Fatal(err)
	}
	if got := stored(); got != "Europe/Berlin en" {
		t.Fatalf("a language alone: stored %q", got)
	}
	// Stored values change and record nothing.
	if err := set(auth.AdminPreferences{Timezone: ptrTo("Europe/Berlin"), Language: ptrTo("en")}); err != nil {
		t.Fatal(err)
	}
	ev := w.rec.Events(t, activity.AdminUserPreferencesUpdate)
	if len(ev) != 2 || fmt.Sprint(ev[0].Properties) != "map[changed:[language timezone]]" && fmt.Sprint(ev[0].Properties) != "map[changed:[timezone language]]" ||
		fmt.Sprint(ev[1].Properties) != "map[changed:[language]]" {
		t.Fatalf("events %+v", ev)
	}
	for name, in := range map[string]auth.AdminPreferences{
		"nothing":                {},
		"an unknown time zone":   {Timezone: ptrTo("Mars/Olympus")},
		"a path as time zone":    {Timezone: ptrTo("../../etc/passwd")},
		"the server's time zone": {Timezone: ptrTo("Local")},
		"an unknown language":    {Language: ptrTo("xx")},
		"one bad of two":         {Timezone: ptrTo("Europe/Paris"), Language: ptrTo("")},
	} {
		if err := set(in); problemCode(err) != apierrors.ValidationFailed {
			t.Errorf("%s: %v", name, err)
		}
	}
	if got := stored(); got != "Europe/Berlin en" {
		t.Fatalf("a refused request stored %q", got)
	}
	if after := stateOf(t, w.p, u.ID); after != version {
		t.Fatalf("a preference ended a session: %+v → %+v", version, after)
	}
}

// The key lists show the keys of this user only, both kinds of API key, page
// by page.
//
// Task: TASK-0545 AC-01
func TestAdminListsKeysOfOneUser(t *testing.T) {
	w := newAccessWorld(t)
	ctx := context.Background()
	u, other := w.target("list-user", false), w.target("list-other", false)
	want := []string{u.key.ID}
	for i := range 4 {
		id := ids.New(ids.Key)
		w.exec(`INSERT INTO auth.api_keys (id, kind, user_id, prefix, key_sha256, description, scopes, created_at)
			VALUES ($1, 'application', $2, translate(substr(md5($1), 1, 8), '0189', 'wxyz'), sha256(convert_to($1, 'UTF8')), $3, '{admin.users.read}', now())`,
			id, u.ID, fmt.Sprintf("billing %d", i))
		want = append(want, id)
	}
	slices.Sort(want)
	var got []string
	kinds := map[auth.KeyKind]int{}
	pages := 0
	for after := ""; ; pages++ {
		page, err := w.adm.ListKeys(ctx, w.human(w.admin), u.ID, after, 2)
		if err != nil {
			t.Fatal(err)
		}
		if len(page) == 0 {
			break
		}
		for _, k := range page {
			got = append(got, k.ID)
			kinds[k.Kind]++
			if k.Description == "" || k.CreatedAt.IsZero() {
				t.Fatalf("key %+v", k)
			}
		}
		after = page[len(page)-1].ID
	}
	if !slices.Equal(got, want) || pages != 3 || kinds[auth.KeyAccount] != 1 || kinds[auth.KeyApplication] != 4 {
		t.Fatalf("keys %v in %d pages (%v), want %v", got, pages, kinds, want)
	}
	keys, err := w.adm.ListSSHKeys(ctx, w.human(w.admin), u.ID)
	if err != nil || len(keys) != 1 || !sameSSHKey(keys[0], u.ssh) {
		t.Fatalf("SSH keys %+v (%v), want %+v and not %s", keys, err, u.ssh, other.ssh.ID)
	}
	// Every answer recorded who read whose keys, the empty last page too.
	for _, c := range []struct {
		name string
		ev   []authfake.Event
		want int
	}{
		{"API keys", w.rec.Events(t, activity.AdminUserApiKeysRead), pages + 1},
		{"SSH keys", w.rec.Events(t, activity.AdminUserSshKeysRead), 1},
	} {
		if len(c.ev) != c.want {
			t.Fatalf("%s: %d events, want %d", c.name, len(c.ev), c.want)
		}
		for _, ev := range c.ev {
			if ev.Subject("user") != u.ID || len(ev.Subjects) != 1 || len(ev.Properties) != 0 || actorID(ev) != w.admin.ID {
				t.Errorf("%s: event %+v", c.name, ev)
			}
		}
	}
}

// Deleting a key or unlinking a provider raises auth_version, ends every
// session of the user and writes the revocation entry, all in the transaction
// of the deletion (S-03); the user's other credentials, the other users and the
// admin keep theirs. Neither the event nor the log holds key material (S-13).
//
// Task: TASK-0545 AC-02
func TestAttackAdminCredentialRemovalRevokes(t *testing.T) {
	ctx := context.Background()
	for _, c := range []struct {
		name          string
		events        func(t *testing.T, w *accessWorld) []authfake.Event
		subject, left string
		id            func(w *accessWorld, tg accessTarget) string
		remove        func(w *accessWorld, a auth.AdminActor, userID string, tg accessTarget) error
		missing       error
	}{
		{"API key",
			func(t *testing.T, w *accessWorld) []authfake.Event {
				return w.rec.Events(t, activity.AdminUserApiKeyDelete)
			},
			"api_key", "ssh,identity",
			func(_ *accessWorld, tg accessTarget) string { return tg.key.ID },
			func(w *accessWorld, a auth.AdminActor, userID string, tg accessTarget) error {
				return w.adm.DeleteKey(ctx, a, userID, tg.key.ID)
			}, auth.ErrKeyNotFound},
		{"SSH key",
			func(t *testing.T, w *accessWorld) []authfake.Event {
				return w.rec.Events(t, activity.AdminUserSshKeyDelete)
			},
			"ssh_key", "api,identity",
			func(_ *accessWorld, tg accessTarget) string { return tg.ssh.ID },
			func(w *accessWorld, a auth.AdminActor, userID string, tg accessTarget) error {
				return w.adm.DeleteSSHKey(ctx, a, userID, tg.ssh.ID)
			}, auth.ErrSSHKeyNotFound},
		{"identity",
			func(t *testing.T, w *accessWorld) []authfake.Event {
				return w.rec.Events(t, activity.AdminUserIdentityUnlink)
			},
			"identity_provider", "api,ssh",
			func(w *accessWorld, _ accessTarget) string { return w.idp },
			func(w *accessWorld, a auth.AdminActor, userID string, _ accessTarget) error {
				return w.adm.UnlinkIdentity(ctx, a, userID, w.idp)
			}, auth.ErrIdentityNotFound},
	} {
		t.Run(c.name, func(t *testing.T) {
			w := newAccessWorld(t)
			tg, other := w.target("revoke-user", false), w.target("revoke-other", false)
			_, token := w.session(tg.User)
			w.session(other.User)
			key, err := w.p.App.Auth.AuthenticateKey(ctx, auth.KeyRequest{Presented: tg.rawKey, Client: testClient, Class: permissions.ClassClient})
			if err != nil {
				t.Fatal(err)
			}
			admin := w.sudoer(w.admin)
			before, otherBefore, head := stateOf(t, w.p, tg.ID), w.row(other.ID), revocationHead(t, w.p)

			// The key of another user under this user's path: 404, and neither
			// of the two changes. A provider without a link is the same case.
			if c.subject == "identity_provider" {
				w.exec("DELETE FROM auth.identities WHERE user_id = $1", other.ID)
				otherBefore = w.row(other.ID)
				if err := c.remove(w, admin, other.ID, tg); !errors.Is(err, c.missing) {
					t.Fatalf("a provider the user has no link to: %v", err)
				}
				if err := w.adm.UnlinkIdentity(ctx, admin, tg.ID, ids.New(ids.IdentityProvider)); !errors.Is(err, c.missing) {
					t.Fatalf("an unknown provider: %v", err)
				}
				if err := w.adm.UnlinkIdentity(ctx, admin, tg.ID, tg.key.ID); !errors.Is(err, c.missing) {
					t.Fatalf("a malformed provider ID: %v", err)
				}
			} else {
				if err := c.remove(w, admin, tg.ID, other); !errors.Is(err, c.missing) {
					t.Fatalf("another user's %s: %v", c.name, err)
				}
				swapped := tg
				swapped.key.ID, swapped.ssh.ID = tg.ssh.ID, tg.key.ID
				if err := c.remove(w, admin, tg.ID, swapped); !errors.Is(err, c.missing) {
					t.Fatalf("an ID of the wrong kind: %v", err)
				}
			}
			if after := stateOf(t, w.p, tg.ID); after != before || w.row(other.ID) != otherBefore {
				t.Fatalf("a refused removal changed a user: %+v → %+v", before, after)
			}

			identity := (&idpWorld{mfaWorld: w.mfaWorld}).identityOf(tg.ID, w.idp)
			logged := len(w.p.Logs.String())
			if err := c.remove(w, admin, tg.ID, tg); err != nil {
				t.Fatal(err)
			}
			after := stateOf(t, w.p, tg.ID)
			if after.authVersion != before.authVersion+1 || after.sessions != 0 || after.revocations != before.revocations+1 ||
				!userRevoked(t, w.p, tg.ID, after.authVersion, head) {
				t.Fatalf("removal without revocation: %+v → %+v", before, after)
			}
			if _, err := authenticate(t, w.p, token); !errors.Is(err, auth.ErrUnauthorized) {
				t.Fatalf("the user's session: %v", err)
			}
			if w.row(other.ID) != otherBefore {
				t.Fatal("the removal changed another user")
			}
			// The console, file and download tokens of the user carry the old
			// version: the renewal of their leases finds another one.
			if vs, err := w.p.App.Auth.UserVersions(ctx, w.p.Pool, []string{tg.ID}); err != nil || vs[tg.ID].AuthVersion != before.authVersion+1 {
				t.Fatalf("renewal versions %v (%v)", vs, err)
			}

			// The credential itself is dead, the others are not.
			_, keyErr := w.p.App.Auth.AuthenticateKey(ctx, auth.KeyRequest{Presented: tg.rawKey, Client: testClient, Class: permissions.ClassClient})
			_, sshErr := w.sftpKey(tg.Username, tg.sshPub, "192.0.2.61")
			var links int
			if err := w.p.Pool.QueryRow(ctx, "SELECT count(*) FROM auth.identities WHERE user_id = $1", tg.ID).Scan(&links); err != nil {
				t.Fatal(err)
			}
			for _, l := range []struct {
				kind  string
				works bool
			}{{"api", keyErr == nil}, {"ssh", sshErr == nil}, {"identity", links == 1}} {
				if want := strings.Contains(c.left, l.kind); l.works != want {
					t.Errorf("%s credential works: %v, want %v", l.kind, l.works, want)
				}
			}
			if c.subject == "api_key" {
				// A request that authenticated with the key before its deletion
				// issues nothing any more.
				err := inTx(t, w.p, func(tx pgx.Tx) error { _, err := w.p.App.Auth.LockForIssueKey(ctx, tx, key); return err })
				if code := problemCode(err); code != apierrors.TokenInvalid {
					t.Errorf("a token issued with the deleted key: %v", err)
				}
			}

			ev, subjects, props := c.events(t, w), 2, map[string]any{}
			if c.subject == "identity_provider" {
				subjects, props = 3, map[string]any{"kind": auth.KindGitHub} // the facts of the user's own unlink
			}
			if len(ev) != 1 || ev[0].Subject("user") != tg.ID || ev[0].Subject(c.subject) != c.id(w, tg) || len(ev[0].Subjects) != subjects ||
				!maps.Equal(ev[0].Properties, props) || actorID(ev[0]) != w.admin.ID {
				t.Fatalf("event %+v", ev)
			}
			if subjects == 3 && ev[0].Subject("identity") != identity {
				t.Fatalf("the event names the identity %q, want %q", ev[0].Subject("identity"), identity)
			}
			w.noSecrets(tg, ev[0].Raw+w.p.Logs.String()[logged:])
			// Again: gone, and nothing more is revoked.
			if err := c.remove(w, admin, tg.ID, tg); !errors.Is(err, c.missing) {
				t.Fatalf("second removal: %v", err)
			}
			if again := stateOf(t, w.p, tg.ID); again != after {
				t.Fatalf("second removal: %+v → %+v", after, again)
			}
		})
	}
}

// noSecrets checks that an event and the log lines of its request hold no key
// material.
func (w *accessWorld) noSecrets(tg accessTarget, raw string) {
	w.t.Helper()
	if !strings.Contains(raw, "an admin removed a credential") {
		w.t.Fatalf("no log line of the removal: %s", raw)
	}
	for name, s := range map[string]string{
		"API key": tg.rawKey.Reveal(), "key prefix": tg.key.Prefix, "key description": tg.key.Description,
		"SSH fingerprint": tg.ssh.Fingerprint, "SSH key name": tg.ssh.Name,
	} {
		if s == "" {
			w.t.Fatalf("no %s to look for", name)
		}
		if strings.Contains(raw, s) {
			w.t.Errorf("the %s is in the event or the log", name)
		}
	}
}

// A failed revocation or event keeps the credential: they are one transaction.
//
// Task: TASK-0545 AC-02
func TestAdminCredentialRemovalIsAtomic(t *testing.T) {
	w := newAccessWorld(t)
	ctx := context.Background()
	tg := w.target("atomic-user", false)
	admin := w.sudoer(w.admin)
	before := w.row(tg.ID)
	w.exec("ALTER TABLE authfake.events ADD CONSTRAINT refuse CHECK (name NOT LIKE 'admin:user.%-delete' AND name <> 'admin:user.identity-unlink')")
	for name, err := range map[string]error{
		"API key":  w.adm.DeleteKey(ctx, admin, tg.ID, tg.key.ID),
		"SSH key":  w.adm.DeleteSSHKey(ctx, admin, tg.ID, tg.ssh.ID),
		"identity": w.adm.UnlinkIdentity(ctx, admin, tg.ID, w.idp),
	} {
		if err == nil || problemCode(err) != "" {
			t.Errorf("%s: %v, want the injected failure", name, err)
		}
	}
	if after := w.row(tg.ID); after != before {
		t.Fatalf("a failed removal changed the user:\n%s\n%s", before, after)
	}
}

// The last way to sign in stays, by the rule of the own account (SPEC-0009
// D14, D70): a password, a passkey or an identity of another enabled provider
// has to be left. For a root admin a root who can sign in has to be left too.
//
// Task: TASK-0545 AC-02
func TestAttackAdminUnlinkKeepsLoginMethod(t *testing.T) {
	w := newAccessWorld(t)
	ctx := context.Background()
	u := w.p.CreateUser("unlink-user", false)
	w.link(u, w.idp)
	w.exec("UPDATE auth.users SET password_hash = NULL, setup_pending = false WHERE id = $1", u.ID)
	second := w.provider("Access GitHub 2", false)
	w.link(u, second)
	admin := w.sudoer(w.admin)
	unlink := func() error { return w.adm.UnlinkIdentity(ctx, admin, u.ID, w.idp) }
	before := w.row(u.ID)

	// The other link is one of a disabled provider: no way to sign in.
	err := unlink()
	if !errors.Is(err, auth.ErrLastLoginMethodOfUser) || problemCode(err) != apierrors.IdentityLastLoginMethod {
		t.Fatalf("the last way to sign in: %v", err)
	}
	if after := w.row(u.ID); after != before || len(w.rec.Events(t, activity.AdminUserIdentityUnlink)) != 0 {
		t.Fatalf("the refusal changed the user:\n%s\n%s", before, after)
	}
	w.exec("UPDATE auth.identity_providers SET enabled = true WHERE id = $1", second)
	if err := unlink(); err != nil {
		t.Fatalf("with another enabled provider: %v", err)
	}
	// And now the second is the last one.
	if err := w.adm.UnlinkIdentity(ctx, admin, u.ID, second); !errors.Is(err, auth.ErrLastLoginMethodOfUser) {
		t.Fatalf("the second provider: %v", err)
	}
	// A passkey is a way to sign in.
	w.exec(`INSERT INTO auth.passkeys (id, user_id, credential_id, public_key, sign_count, backup_eligible, backup_state, aaguid, name, created_at)
		VALUES ($1, $2, '\x01', '\x01', 0, false, false, decode(repeat('00', 16), 'hex'), 'Key', now())`, ids.New(ids.Passkey), u.ID)
	if err := w.adm.UnlinkIdentity(ctx, admin, u.ID, second); err != nil {
		t.Fatalf("with a passkey: %v", err)
	}

	// With the password login off, the password of a root is stored but signs
	// nobody in: the identity of the second root is the only usable login of
	// all roots.
	root2 := w.p.CreateUser("unlink-root", true)
	w.link(root2, w.idp)
	actor := w.sudoer(w.root)
	(&idpWorld{mfaWorld: w.mfaWorld}).passwordLoginOff()
	before = w.row(root2.ID)
	if err := w.adm.UnlinkIdentity(ctx, actor, root2.ID, w.idp); !errors.Is(err, auth.ErrLastLoginMethodOfUser) {
		t.Fatalf("the last usable root: %v", err)
	}
	if after := w.row(root2.ID); after != before {
		t.Fatalf("the refusal changed the root:\n%s\n%s", before, after)
	}
	w.link(w.root, w.idp)
	if err := w.adm.UnlinkIdentity(ctx, actor, root2.ID, w.idp); err != nil {
		t.Fatalf("with another usable root: %v", err)
	}
}

// An admin's unlink and the user's own of the other provider are serialized on
// the login-method lock: only one of them finds another way to sign in.
//
// Task: TASK-0545 AC-02
func TestAttackAdminUnlinkRacesOwnUnlink(t *testing.T) {
	w := newAccessWorld(t)
	ctx := context.Background()
	iw := &idpWorld{mfaWorld: w.mfaWorld}
	second := w.provider("Access GitHub 2", true)
	u, s := iw.passwordless("unlink-racer")
	w.link(u, w.idp)
	w.link(u, second)
	admin := w.sudoer(w.admin)
	own, byAdmin := iw.race(
		func() error { return w.p.App.Auth.UnlinkIdentity(ctx, s, iw.identityOf(u.ID, second), testClient) },
		func() error { return w.adm.UnlinkIdentity(ctx, admin, u.ID, w.idp) })
	if own != nil || !errors.Is(byAdmin, auth.ErrLastLoginMethodOfUser) {
		t.Fatalf("own %v, admin %v", own, byAdmin)
	}
	if n := iw.loginMethods(u.ID); n != 1 {
		t.Fatalf("%d ways to sign in left", n)
	}
}

// The admin's reset mail is the regular one: the same template, token and
// lifetime, to the stored address; it replaces the link the user asked for. The
// admin learns nothing of it: no token or address in the event or the log.
//
// Task: TASK-0545 AC-01
func TestAdminSendsPasswordReset(t *testing.T) {
	w := newAccessWorld(t)
	ctx := context.Background()
	u := w.p.CreateUser("reset-user", false)
	if err := w.p.App.Auth.RequestPasswordReset(ctx, u.Email, auth.CaptchaSolution{}, testClient); err != nil {
		t.Fatal(err)
	}
	old := w.m.Last(t, auth.TemplatePasswordReset, u.ID)
	version := stateOf(t, w.p, u.ID)
	if err := w.adm.SendPasswordReset(ctx, w.sudoer(w.admin), u.ID); err != nil {
		t.Fatal(err)
	}
	mail := w.m.Last(t, auth.TemplatePasswordReset, u.ID)
	if len(w.m.Mails(t, "")) != 2 || mail.Address != u.Email || len(mail.Data) != 0 || mail.Token.Reveal() == old.Token.Reveal() {
		t.Fatalf("mail %+v", mail)
	}
	// Nothing ends before the user follows the link.
	if after := stateOf(t, w.p, u.ID); after != version {
		t.Fatalf("sending the mail changed the user: %+v → %+v", version, after)
	}
	ev := w.rec.Events(t, activity.AdminUserPasswordResetSend)
	if len(ev) != 1 || ev[0].Subject("user") != u.ID || len(ev[0].Subjects) != 1 || len(ev[0].Properties) != 0 || actorID(ev[0]) != w.admin.ID {
		t.Fatalf("event %+v", ev)
	}
	if n := len(w.rec.Events(t, activity.AccountPasswordResetRequest)); n != 1 {
		t.Fatalf("%d requests of the user, want only their own", n)
	}
	log := w.p.Logs.String()
	for name, s := range map[string]string{"token": mail.Token.Reveal(), "address": u.Email} {
		if strings.Contains(ev[0].Raw, s) || strings.Contains(log, s) {
			t.Errorf("the %s is in the event or the log", name)
		}
	}
	if err := w.p.App.Auth.ConfirmPasswordReset(ctx, old.Token, secret.New(resetPhrase), testClient); !errors.Is(err, auth.ErrTokenInvalid) {
		t.Fatalf("the replaced link: %v", err)
	}
	if err := w.p.App.Auth.ConfirmPasswordReset(ctx, mail.Token, secret.New(resetPhrase), testClient); err != nil {
		t.Fatalf("the admin's link: %v", err)
	}
	if loginStatus(w.p, u.Username, resetPhrase) != 200 {
		t.Fatal("the new password does not sign in")
	}
}

// The admin's mail reaches exactly the accounts that the user's own request
// reaches: a suspended, an externally managed, a passwordless and an unverified
// account get it from both. An account whose setup is open gets it from
// neither, and the admin learns why (409 conflict).
//
// Task: TASK-0545 AC-01
func TestAdminPasswordResetAudience(t *testing.T) {
	w := newAccessWorld(t)
	ctx := context.Background()
	admin := w.sudoer(w.admin)
	for name, c := range map[string]struct {
		sql  string
		mail bool
	}{
		"plain":              {"SELECT $1::text", true},
		"suspended":          {"UPDATE auth.users SET suspended_at = now(), suspended_by = 'system' WHERE id = $1", true},
		"managed externally": {"UPDATE auth.users SET is_managed_externally = true WHERE id = $1", true},
		"without a password": {"UPDATE auth.users SET password_hash = NULL, setup_pending = false WHERE id = $1", true},
		"unverified address": {"UPDATE auth.users SET email_verified = false WHERE id = $1", true},
		"setup open":         {"UPDATE auth.users SET password_hash = NULL, setup_pending = true WHERE id = $1", false},
	} {
		t.Run(name, func(t *testing.T) {
			w.exec("DELETE FROM platform.rate_counters")
			u := w.p.CreateUser("aud-"+strings.ReplaceAll(name, " ", "-"), false)
			w.link(u, w.idp)
			w.exec(c.sql, u.ID)
			count := func() (n int) {
				for _, m := range w.m.Mails(t, auth.TemplatePasswordReset) {
					if m.UserID == u.ID {
						n++
					}
				}
				return n
			}
			if err := w.p.App.Auth.RequestPasswordReset(ctx, u.Email, auth.CaptchaSolution{}, testClient); err != nil {
				t.Fatal(err)
			}
			if got := count(); got == 1 != c.mail {
				t.Fatalf("%d mails after the user's own request, want one: %v", got, c.mail)
			}
			own, events := count(), len(w.rec.Events(t, activity.AdminUserPasswordResetSend))
			switch err := w.adm.SendPasswordReset(ctx, admin, u.ID); {
			case !c.mail:
				wantCode(t, err, apierrors.Conflict)
			case err != nil:
				t.Fatal(err)
			}
			if got := count() - own; got == 1 != c.mail {
				t.Fatalf("%d mails after the admin's request, want one: %v", got, c.mail)
			}
			if got := len(w.rec.Events(t, activity.AdminUserPasswordResetSend)) - events; got == 1 != c.mail {
				t.Fatalf("%d events, want one: %v", got, c.mail)
			}
		})
	}
}

// The admin's mail counts against the limits of the user's own request, per
// address and per IP. A refused admin charges nothing: the limit of a user is
// no lever for somebody who may not send them mail.
//
// Task: TASK-0545 AC-01
func TestAttackAdminPasswordResetLimits(t *testing.T) {
	w := newAccessWorld(t)
	ctx := context.Background()
	u := w.p.CreateUser("limit-user", false)
	other := auth.Client{IP: netip.MustParseAddr("198.51.100.7"), UserAgent: "other"}
	admin := w.sudoer(w.admin)
	send := func(id string) error { return w.adm.SendPasswordReset(ctx, admin, id) }
	mails := func() int { return len(w.m.Mails(t, auth.TemplatePasswordReset)) }

	weak := w.p.CreateUser("limit-weak", false)
	w.grant(weak)
	refused := w.sudoer(weak)
	counters := w.counters()
	for range auth.ResetPerIP + 1 {
		wantCode(t, w.adm.SendPasswordReset(ctx, refused, u.ID), apierrors.Forbidden)
	}
	w.m.SetConfigured(false)
	for range auth.ResetPerIP + 1 {
		wantCode(t, send(u.ID), apierrors.MailNotConfigured)
	}
	w.m.SetConfigured(true)
	if n := w.counters(); n != counters {
		t.Fatalf("refused requests left %d counters", n-counters)
	}

	// Per address: the user's own requests from elsewhere count too.
	if err := w.p.App.Auth.RequestPasswordReset(ctx, u.Email, auth.CaptchaSolution{}, other); err != nil {
		t.Fatal(err)
	}
	for range auth.ResetPerEmail - 1 {
		if err := send(u.ID); err != nil {
			t.Fatal(err)
		}
	}
	events := len(w.rec.Events(t, activity.AdminUserPasswordResetSend))
	wantCode(t, send(u.ID), apierrors.RateLimited)
	if mails() != auth.ResetPerEmail || len(w.rec.Events(t, activity.AdminUserPasswordResetSend)) != events {
		t.Fatalf("%d mails after the limit", mails())
	}
	wantCode(t, w.p.App.Auth.RequestPasswordReset(ctx, u.Email, auth.CaptchaSolution{}, other), apierrors.RateLimited)

	// Per IP: the admin's requests for other users, up to the limit of an IP.
	// The refused one above counted.
	n := 0
	for ; ; n++ {
		v := w.p.CreateUser(fmt.Sprintf("limit-ip-%d", n), false)
		err := send(v.ID)
		if problemCode(err) == apierrors.RateLimited {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	if want := auth.ResetPerIP - auth.ResetPerEmail; n != want {
		t.Fatalf("%d more mails of one IP, want %d", n, want)
	}
	wantCode(t, w.p.App.Auth.RequestPasswordReset(ctx, weak.Email, auth.CaptchaSolution{}, testClient), apierrors.RateLimited)
}

// The mail goes to the address the user has when the token is issued, and that
// address is the one that is charged. The request waits for the change without
// holding the user row, which the public request takes after the limits as well.
//
// Task: TASK-0545 AC-01
func TestAdminPasswordResetFollowsAddressChange(t *testing.T) {
	w := newAccessWorld(t)
	ctx := context.Background()
	u := w.p.CreateUser("moving-user", false)
	admin := w.sudoer(w.admin)
	const moved = "moved@example.test"
	counters := w.counters()
	done := make(chan error, 1)
	if err := inTx(t, w.p, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "UPDATE auth.users SET email = $2 WHERE id = $1", u.ID, moved); err != nil {
			return err
		}
		go func() { done <- w.adm.SendPasswordReset(ctx, admin, u.ID) }()
		w.p.WaitReadyOrBlocked(t, never)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := paneltest.Outcome(t, done); err != nil {
		t.Fatal(err)
	}
	mails := w.m.Mails(t, auth.TemplatePasswordReset)
	if len(mails) != 1 || mails[0].Address != moved {
		t.Fatalf("mails %+v", mails)
	}
	if n := w.counters() - counters; n != 2 {
		t.Fatalf("%d limits charged, want the new address and the IP", n)
	}
	if n := len(w.rec.Events(t, activity.AdminUserPasswordResetSend)); n != 1 {
		t.Fatalf("%d events", n)
	}

	// The limits before the user row: while another request holds the
	// counters, this one waits and holds no user row.
	if err := inTx(t, w.p, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "SELECT 1 FROM platform.rate_counters FOR UPDATE"); err != nil {
			return err
		}
		go func() { done <- w.adm.SendPasswordReset(ctx, admin, u.ID) }()
		w.p.WaitReadyOrBlocked(t, never)
		_, err := tx.Exec(ctx, "SELECT 1 FROM auth.users WHERE id = $1 FOR UPDATE NOWAIT", u.ID)
		return err
	}); err != nil {
		t.Fatalf("the waiting request holds the user row: %v", err)
	}
	if err := paneltest.Outcome(t, done); err != nil {
		t.Fatal(err)
	}

	// Both requests were charged to the new address and none to the old one.
	for i, c := range []struct {
		address string
		left    int
	}{{moved, auth.ResetPerEmail - 2}, {u.Email, auth.ResetPerEmail}} {
		client := auth.Client{IP: netip.AddrFrom4([4]byte{198, 51, 100, byte(20 + i)}), UserAgent: "other"}
		n := 0
		var err error
		for ; n <= auth.ResetPerEmail && err == nil; n++ {
			err = w.p.App.Auth.RequestPasswordReset(ctx, c.address, auth.CaptchaSolution{}, client)
		}
		wantCode(t, err, apierrors.RateLimited)
		if n-1 != c.left {
			t.Errorf("%s: %d requests left, want %d", c.address, n-1, c.left)
		}
	}
}

// The decision about the suspension of all servers keeps the user row locked
// until the caller's transaction ends: no server is created for the user, or
// given to them, meanwhile.
//
// Task: TASK-0545 AC-03
func TestAdminServersSuspensionLocksOwner(t *testing.T) {
	w := newAccessWorld(t)
	ctx := context.Background()
	u := w.p.CreateUser("suspension-owner", false)
	authorize, err := w.adm.ServersSuspension(w.sudoer(w.admin), u.ID)
	if err != nil {
		t.Fatal(err)
	}
	owner := func() error { // what an insert of a server with this owner takes
		_, err := w.p.Pool.Exec(ctx, "SELECT 1 FROM auth.users WHERE id = $1 FOR KEY SHARE NOWAIT", u.ID)
		return err
	}
	if err := inTx(t, w.p, func(tx pgx.Tx) error {
		if err := authorize(ctx, tx); err != nil {
			return err
		}
		var pe *pgconn.PgError
		if err := owner(); !errors.As(err, &pe) || pe.Code != "55P03" {
			t.Errorf("the owner row is free during the suspension: %v", err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := owner(); err != nil {
		t.Fatal(err)
	}
	// The decision is taken again in every transaction, on the current rights.
	w.grant(w.admin)
	wantCode(t, inTx(t, w.p, func(tx pgx.Tx) error { return authorize(ctx, tx) }), apierrors.Forbidden)
}
