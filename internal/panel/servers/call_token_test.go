package servers_test

import (
	"context"
	"net/http"
	"net/netip"
	"slices"
	"testing"
	"time"

	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/auth"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/infra"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/platform/hook"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/panel/servers"
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/halvo/halvo/internal/shared/secret"
	"github.com/halvo/halvo/internal/shared/tokens"
)

// callWorld is a ready server with a member who has a key for the tools of
// Pterodactyl.
type callWorld struct {
	*lw
	server   string
	member   paneltest.User
	verifier *tokens.DataPathVerifier
}

var fileKeys = []string{"server.files.read", "server.files.read_content", "server.files.create", "server.files.update", "server.files.delete", "server.files.archive"}

func newCallWorld(t *testing.T) *callWorld {
	t.Helper()
	w := &callWorld{lw: newLW(t)}
	w.server = w.ownedServer(nil)
	w.member, _ = w.user("member")
	w.lw.member(w.server, w.member, fileKeys...)
	var err error
	if w.verifier, err = tokens.NewDataPathVerifier(w.d.NodeID, tokens.KeySet{w.p.Signing.KID: w.p.Signing.Public}, w.p.Clock.Now); err != nil {
		t.Fatal(err)
	}
	return w
}

// key is a request with a key of user that has the scopes, or with every
// permission of the account.
func (w *callWorld) key(user paneltest.User, scopes ...permissions.Permission) (context.Context, authz.Subject) {
	w.t.Helper()
	body := map[string]any{"description": "files", "format": "pterodactyl"}
	if len(scopes) > 0 {
		body["scopes"] = scopes
	}
	res := w.do(w.p.SudoLogin(user), http.MethodPost, "/api/client/account/api-keys", body)
	var created struct{ Key string }
	res.JSON(w.t, &created)
	key, err := w.p.App.Auth.AuthenticateCompatKey(w.t.Context(), auth.KeyRequest{Presented: secret.New(created.Key), Client: auth.Client{IP: netip.MustParseAddr("192.0.2.1")}, Class: permissions.ClassClient})
	if err != nil {
		w.t.Fatalf("%d %s: %v", res.Status, res.Body, err)
	}
	return auth.WithAPIKey(context.Background(), key), authz.NewKeySubject(key.User.ID, key.ID, authz.AccountKey, key.Scopes, key.User.RootAdmin)
}

// signed counts the tokens that a service signs.
func (w *callWorld) signed(change func()) (*servers.Service, *int) {
	w.t.Helper()
	s, err := servers.NewService(w.p.App.Servers.Deps)
	if err != nil {
		w.t.Fatal(err)
	}
	n := 0
	s.Hooks.Set(func(_ context.Context, point string) {
		switch {
		case point == hook.TokenLocked:
			n++
		case point == hook.TokenChecked && change != nil:
			change()
		}
	})
	return s, &n
}

// A call token is for one server on its node, has exactly the scope and the
// permissions of the call, and lives for 60 seconds.
//
// Task: TASK-0527 AC-05 (D26, S-02)
func TestCallToken(t *testing.T) {
	t.Parallel()
	w := newCallWorld(t)
	ctx, subj := w.key(w.member)
	for _, tc := range []struct {
		scope tokens.Scope
		perms []string
	}{
		{tokens.ScopeFilesRead, nil},
		{tokens.ScopeFilesRead, []string{tokens.PermFilesReadContent}},
		{tokens.ScopeFilesWrite, []string{tokens.PermFilesCreate}},
		{tokens.ScopeFilesWrite, []string{tokens.PermFilesUpdate}},
		{tokens.ScopeFilesWrite, []string{tokens.PermFilesDelete}},
		{tokens.ScopeFilesWrite, []string{tokens.PermFilesArchive, tokens.PermFilesReadContent}},
	} {
		got, err := w.p.App.Servers.IssueCallToken(ctx, subj, w.server, tc.scope, tc.perms...)
		if err != nil {
			t.Fatalf("%s %v: %v", tc.scope, tc.perms, err)
		}
		c, err := w.verifier.Verify(got.Token.Reveal(), tc.scope, w.server)
		if err != nil {
			t.Fatal(err)
		}
		if c.Scope != tc.scope || !slices.Equal(c.Perms, tc.perms) || c.ExpiresAt.Sub(c.IssuedAt) != 60*time.Second || !got.ExpiresAt.Equal(c.ExpiresAt) ||
			c.UserID != w.member.ID || c.NodeID != w.d.NodeID || got.NodeID != w.d.NodeID || c.AuthVersion < 1 || c.GrantGeneration < 1 || c.DenylistBypass {
			t.Errorf("%s %v: %+v", tc.scope, tc.perms, c)
		}
		for _, other := range []tokens.Scope{tokens.ScopeFilesRead, tokens.ScopeFilesWrite, tokens.ScopeConsole, tokens.ScopeBackupDownload, tokens.ScopeTransfer} {
			if _, err := w.verifier.Verify(got.Token.Reveal(), other, w.server); (err == nil) != (other == tc.scope) {
				t.Errorf("a token for %s as one for %s: %v", tc.scope, other, err)
			}
		}
	}
	// A root admin bypasses the file denylist in a session, but never with a key.
	ctx, subj = w.key(w.root)
	got, err := w.p.App.Servers.IssueCallToken(ctx, subj, w.server, tokens.ScopeFilesRead)
	if err != nil {
		t.Fatal(err)
	}
	if c, err := w.verifier.Verify(got.Token.Reveal(), tokens.ScopeFilesRead, w.server); err != nil || c.DenylistBypass {
		t.Errorf("%+v (%v)", c, err)
	}
}

// No other scope, no second one and no permission of another scope is signed,
// also for a root admin.
//
// Task: TASK-0527 AC-05 (S-02)
func TestAttackCallTokenScopes(t *testing.T) {
	t.Parallel()
	w := newCallWorld(t)
	ctx, subj := w.key(w.root)
	s, signed := w.signed(nil)
	for _, tc := range []struct {
		scope tokens.Scope
		perms []string
	}{
		{"", nil},
		{"files", nil},
		{"files.read files.write", nil},
		{"files.read,files.write", nil},
		{tokens.ScopeConsole, nil},
		{tokens.ScopeConsoleRead, nil},
		{tokens.ScopeInstallRead, nil},
		{tokens.ScopeBackupDownload, nil},
		{tokens.ScopeTransfer, nil},
		{tokens.ScopeFilesWrite, nil},
		{tokens.ScopeFilesWrite, []string{""}},
		{tokens.ScopeFilesRead, []string{""}},
		{tokens.ScopeFilesRead, []string{tokens.PermFilesCreate}},
		{tokens.ScopeFilesRead, []string{"", tokens.PermFilesReadContent}},
		{tokens.ScopeFilesWrite, []string{tokens.PermConsoleCommand}},
		{tokens.ScopeFilesWrite, []string{tokens.PermFilesCreate, tokens.PermFilesCreate}},
	} {
		if got, err := s.IssueCallToken(ctx, subj, w.server, tc.scope, tc.perms...); err == nil || !got.Token.IsZero() || problem.CodeOf(err) != apierrors.Internal {
			t.Errorf("%q %q: %v", tc.scope, tc.perms, err)
		}
	}
	if *signed != 0 {
		t.Errorf("%d tokens signed", *signed)
	}
}

// Each permission of a call is needed: from the grant of the user and from
// the scopes of the key, whatever else both have.
//
// Task: TASK-0527 AC-05 (S-01)
func TestAttackCallTokenPermissions(t *testing.T) {
	t.Parallel()
	w := newCallWorld(t)
	calls := []struct {
		scope  tokens.Scope
		perms  []string
		needed []string
	}{
		{tokens.ScopeFilesRead, nil, []string{"server.files.read"}},
		{tokens.ScopeFilesRead, []string{tokens.PermFilesReadContent}, []string{"server.files.read_content"}},
		{tokens.ScopeFilesWrite, []string{tokens.PermFilesCreate}, []string{"server.files.create"}},
		{tokens.ScopeFilesWrite, []string{tokens.PermFilesUpdate}, []string{"server.files.update"}},
		{tokens.ScopeFilesWrite, []string{tokens.PermFilesDelete}, []string{"server.files.delete"}},
		{tokens.ScopeFilesWrite, []string{tokens.PermFilesArchive, tokens.PermFilesReadContent}, []string{"server.files.archive", "server.files.read_content"}},
		{tokens.ScopeFilesWrite, []string{tokens.PermFilesArchive, tokens.PermFilesCreate}, []string{"server.files.archive", "server.files.create"}},
	}
	grant := func(perms ...string) {
		w.exec("UPDATE authz.subusers SET permissions = $1 WHERE user_id = $2", perms, w.member.ID)
	}
	ctx, subj := w.key(w.member)
	s, signed := w.signed(nil)
	issue := func(subj authz.Subject, scope tokens.Scope, perms []string) apierrors.Code {
		_, err := s.IssueCallToken(ctx, subj, w.server, scope, perms...)
		if err == nil {
			return ""
		}
		return problem.CodeOf(err)
	}
	for _, call := range calls {
		*signed = 0
		grant(call.needed...)
		if got := issue(subj, call.scope, call.perms); got != "" || *signed != 1 {
			t.Errorf("%s %v with its permissions: %s", call.scope, call.perms, got)
		}
		*signed = 0
		for _, missing := range call.needed {
			rest := slices.DeleteFunc(slices.Clone(fileKeys), func(p string) bool { return p == missing })
			grant(rest...)
			if got := issue(subj, call.scope, call.perms); got != apierrors.Forbidden {
				t.Errorf("%s %v for a user without %s: %q", call.scope, call.perms, missing, got)
			}
			grant(fileKeys...)
			narrow := authz.NewKeySubject(w.member.ID, "key", authz.AccountKey, append(rest, "server.details.read"), false)
			if got := issue(narrow, call.scope, call.perms); got != apierrors.Forbidden {
				t.Errorf("%s %v for a key without %s: %q", call.scope, call.perms, missing, got)
			}
		}
		if *signed != 0 {
			t.Errorf("%s %v: %d tokens signed", call.scope, call.perms, *signed)
		}
	}
	// A server of somebody else is not there.
	stranger, _ := w.user("stranger")
	ctx, subj = w.key(stranger)
	if got := issue(subj, tokens.ScopeFilesRead, nil); got != apierrors.NotFound {
		t.Errorf("for a stranger: %q", got)
	}
	// A key counts only for its own user.
	if got := issue(authz.Subject{UserID: w.root.ID, RootAdmin: true}, tokens.ScopeFilesRead, nil); got != apierrors.Unauthorized {
		t.Errorf("for another user than the one of the key: %q", got)
	}
}

// What changes between the check and the signature counts: a permission that
// was removed, a suspended or signed-out user, a deleted key, and the state
// of the server.
//
// Task: TASK-0527 AC-05 (S-01, S-03)
func TestAttackCallTokenAfterAChange(t *testing.T) {
	t.Parallel()
	w := newCallWorld(t)
	w.user("other")
	target, _ := w.p.CreateNode("target")
	memberOf := func(sql string) func() { return func() { w.exec(sql, w.member.ID) } }
	serverOf := func(sql string) func() { return func() { w.exec(sql, w.server) } }
	for _, tc := range []struct {
		name         string
		change, undo func()
		want         apierrors.Code
		read         bool // refused for a call that only reads too
	}{
		{"a permission is removed", memberOf("UPDATE authz.subusers SET permissions = '{server.files.read}' WHERE user_id = $1"),
			memberOf("UPDATE authz.subusers SET permissions = '{server.files.read,server.files.create}' WHERE user_id = $1"), apierrors.Forbidden, false},
		{"the membership ends", memberOf("UPDATE authz.subusers SET user_id = (SELECT id FROM auth.users WHERE username = 'other') WHERE user_id = $1"),
			memberOf("UPDATE authz.subusers SET user_id = $1"), apierrors.NotFound, true},
		{"the user is suspended", memberOf("UPDATE auth.users SET suspended_at = now(), suspended_by = 'system' WHERE id = $1"),
			memberOf("UPDATE auth.users SET suspended_at = NULL, suspended_by = NULL WHERE id = $1"), apierrors.AccountSuspended, true},
		{"the sessions of the user end", memberOf("UPDATE auth.users SET auth_version = auth_version + 1 WHERE id = $1"),
			memberOf("UPDATE auth.users SET auth_version = auth_version - 1 WHERE id = $1"), apierrors.TokenInvalid, true},
		{"the key expires", memberOf("UPDATE auth.api_keys SET created_at = created_at - interval '2 hours', expires_at = created_at - interval '1 hour' WHERE user_id = $1"),
			memberOf("UPDATE auth.api_keys SET expires_at = NULL WHERE user_id = $1"), apierrors.TokenInvalid, true},
		{"the server is suspended", serverOf("UPDATE servers.servers SET suspended_at = now() WHERE id = $1"),
			serverOf("UPDATE servers.servers SET suspended_at = NULL WHERE id = $1"), apierrors.ServerSuspended, true},
		{"the server is being restored", serverOf("UPDATE servers.servers SET restore_state = 'running' WHERE id = $1"),
			serverOf("UPDATE servers.servers SET restore_state = NULL WHERE id = $1"), apierrors.ServerRestoring, false},
		{"the server is transferred", func() {
			w.exec(`INSERT INTO servers.transfers (id, server_id, source_node_id, target_node_id, state, take_node_local_repository, start_on_completion, created_at)
				VALUES ($1, $2, $3, $4, 'streaming', false, false, now())`, ids.New(ids.Transfer), w.server, w.d.NodeID, target)
		}, func() { w.exec("DELETE FROM servers.transfers") }, apierrors.ServerTransferring, true},
		{"the server is not ready", serverOf("UPDATE servers.servers SET provisioning = 'pending' WHERE id = $1"),
			serverOf("UPDATE servers.servers SET provisioning = 'ready' WHERE id = $1"), apierrors.ServerNotReady, true},
		{"the server is deleted", serverOf("UPDATE servers.servers SET deletion_state = 'pending' WHERE id = $1"),
			serverOf("UPDATE servers.servers SET deletion_state = NULL WHERE id = $1"), apierrors.NotFound, true},
		{"the node is in maintenance", func() { w.exec("UPDATE infra.nodes SET maintenance_mode = true WHERE id = $1", w.d.NodeID) },
			func() { w.exec("UPDATE infra.nodes SET maintenance_mode = false WHERE id = $1", w.d.NodeID) }, apierrors.NodeMaintenance, true},
	} {
		for _, late := range []bool{true, false} {
			ctx, subj := w.key(w.member)
			var change func()
			if late {
				change = tc.change
			} else {
				tc.change()
			}
			for scope, perms := range map[tokens.Scope][]string{tokens.ScopeFilesWrite: {tokens.PermFilesCreate}, tokens.ScopeFilesRead: nil} {
				want := tc.want
				if scope == tokens.ScopeFilesRead && !tc.read {
					want = ""
				}
				s, signed := w.signed(change)
				_, err := s.IssueCallToken(ctx, subj, w.server, scope, perms...)
				if got := problem.CodeOf(err); err != nil && got != want || (err == nil) != (want == "") || *signed != 0 && want != "" {
					t.Errorf("%s (late: %v), %s: %v, want %q", tc.name, late, scope, err, want)
				}
				if late {
					tc.undo()
				}
			}
			if !late {
				tc.undo()
			}
		}
	}

	// Nobody checked whether the node is online that the server moved to.
	ctx, subj := w.key(w.member)
	s, signed := w.signed(func() { w.exec("UPDATE servers.servers SET node_id = $2 WHERE id = $1", w.server, target) })
	if _, err := s.IssueCallToken(ctx, subj, w.server, tokens.ScopeFilesRead); problem.CodeOf(err) != apierrors.NotFound || *signed != 0 {
		t.Errorf("the server moves: %v", err)
	}
	w.exec("UPDATE servers.servers SET node_id = $2 WHERE id = $1", w.server, w.d.NodeID)

	// Without a heartbeat the node is offline, which only a user with the
	// permission learns.
	w.p.Clock.Advance(infra.OnlineWindow)
	s, signed = w.signed(nil)
	if _, err := s.IssueCallToken(ctx, subj, w.server, tokens.ScopeFilesRead); problem.CodeOf(err) != apierrors.NodeOffline || *signed != 0 {
		t.Errorf("on an offline node: %v", err)
	}
	if _, err := s.IssueCallToken(ctx, subj, w.server, tokens.ScopeFilesWrite, tokens.PermFilesDelete); problem.CodeOf(err) != apierrors.Forbidden || *signed != 0 {
		t.Errorf("without the permission on an offline node: %v", err)
	}
}
