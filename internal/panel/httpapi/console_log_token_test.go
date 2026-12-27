package httpapi_test

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/platform/hook"
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/halvo/halvo/internal/shared/tokens"
)

func (w *tokenWorld) consoleLogToken(cookie string, headers map[string]string) paneltest.Response {
	return w.p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/client/servers/" + w.serverID + "/console-log-token", Cookie: cookie, Headers: headers})
}

func (w *tokenWorld) exec(query string, args ...any) {
	w.t.Helper()
	if _, err := w.p.Pool.Exec(context.Background(), query, args...); err != nil {
		w.t.Fatal(err)
	}
}

// subuser returns the session of a new subuser of the server with the stored
// permissions; server.details.read is implicit.
func (w *tokenWorld) subuser(name, permissions string) string {
	w.t.Helper()
	user := w.p.CreateUser(name, false)
	w.exec(`INSERT INTO authz.subusers (id, server_id, user_id, permissions, created_at, updated_at) VALUES ($1, $2, $3, $4, now(), now())`,
		ids.New(ids.Subuser), w.serverID, user.ID, permissions)
	return w.p.Login(user)
}

// createConsoleLogToken signs console.read without perms for a caller with
// server.console.read, bound to the server and its node and stamped with the
// versions a revocation raises (S-03). Everyone else gets 404, never 403. The
// permission removal passes are in TestPermissionMatrix.
// Task: TASK-0560 AC-04
func TestConsoleLogToken(t *testing.T) {
	parallelPanelTest(t)
	w := newTokenWorld(t)
	w.exec(`UPDATE auth.users SET auth_version = 7 WHERE id = $1`, w.owner.ID)
	owner := w.p.Login(w.owner)
	w.exec(`UPDATE servers.servers SET grant_generation = 9 WHERE id = $1`, w.serverID)
	res := w.consoleLogToken(owner, nil)
	c := w.verify(res, tokens.ScopeConsoleRead) // with node a's ID and the server's
	if len(c.Perms) != 0 || c.DenylistBypass || c.UserID != w.owner.ID || c.AuthVersion != 7 || c.GrantGeneration != 9 {
		t.Fatalf("claims: %+v", c)
	}
	var body struct {
		Token  string `json:"token"`
		LogURL string `json:"log_url"`
	}
	res.JSON(t, &body)
	if !strings.HasSuffix(body.LogURL, "/api/servers/"+w.serverID+"/console/log") || !strings.HasPrefix(body.LogURL, "http") {
		t.Fatalf("log_url = %q", body.LogURL)
	}
	otherNode, err := tokens.NewDataPathVerifier(w.b.NodeID, tokens.KeySet{w.p.Signing.KID: w.p.Signing.Public}, w.p.Clock.Now)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := otherNode.Verify(body.Token, tokens.ScopeConsoleRead, w.serverID); err == nil {
		t.Error("the token is valid on another node")
	}
	for _, scope := range tokens.Scopes() {
		if _, err := w.verifier.Verify(body.Token, scope, w.serverID); err == nil && scope != tokens.ScopeConsoleRead {
			t.Errorf("the token passes for %s", scope)
		}
	}
	_, key := accountKey(t, w.p, w.owner)
	w.verify(w.consoleLogToken("", key), tokens.ScopeConsoleRead)
	if res := w.consoleLogToken(w.p.Login(w.p.CreateUser("stranger", false)), nil); res.Status != http.StatusNotFound {
		t.Errorf("stranger: %d %s", res.Status, res.Body)
	}
	if res := w.consoleLogToken("", nil); res.Status != http.StatusUnauthorized {
		t.Errorf("anonymous: %d %s", res.Status, res.Body)
	}

	node := func(version, seen string) {
		t.Helper()
		w.exec(`UPDATE infra.nodes SET contract_version = $2, last_seen_at = $3::timestamptz - $4::interval WHERE id = $1`, w.a.NodeID, version, w.p.Clock.Now(), seen)
	}
	for _, tc := range []struct {
		version, seen string
		status        int
		code          string
	}{
		{"v1.12", "0", http.StatusOK, ""},
		{"v1.11", "0", http.StatusOK, ""},
		{"v1.10", "0", http.StatusServiceUnavailable, "feature_unavailable"},
		{"v1.11", "1 hour", http.StatusConflict, "node_offline"},
	} {
		node(tc.version, tc.seen)
		if res := w.consoleLogToken(owner, nil); res.Status != tc.status || res.Code() != tc.code {
			t.Errorf("%s seen %s ago: %d %s, want %d %s", tc.version, tc.seen, res.Status, res.Body, tc.status, tc.code)
		}
	}
	// Without server.console.read the answer does not depend on the node: it
	// would tell the caller about a console they cannot read.
	if res := w.consoleLogToken(w.subuser("blind", "{}"), nil); res.Status != http.StatusNotFound || res.Code() != "not_found" {
		t.Errorf("subuser without server.console.read, node offline: %d %s", res.Status, res.Body)
	}
	node("v1.11", "0")
	w.exec(`UPDATE servers.servers SET suspended_at = now() WHERE id = $1`, w.serverID)
	if res := w.consoleLogToken(owner, nil); res.Status != http.StatusConflict || res.Code() != "server_suspended" {
		t.Errorf("suspended: %d %s", res.Status, res.Body)
	}
}

// What commits between the first checks and the signature refuses the token:
// the decision is made again on the locked rows (S-01, S-03).
// Task: TASK-0560 AC-04
func TestConsoleLogTokenRechecksUnderTheLock(t *testing.T) {
	parallelPanelTest(t)
	w := newTokenWorld(t)
	heir := w.p.CreateUser("heir", false)
	owner := w.p.Login(w.owner)
	member := w.subuser("member", "{server.console.read}")
	var change func()
	w.p.App.Servers.Hooks.Set(func(_ context.Context, point string) {
		if point == hook.TokenChecked && change != nil {
			change()
		}
	})
	for _, tc := range []struct {
		name, cookie, do, undo string
		args                   []any
		status                 int
		code                   string
	}{
		{"maintenance", owner, `UPDATE infra.nodes SET maintenance_mode = true WHERE id = $1`, `UPDATE infra.nodes SET maintenance_mode = false WHERE id = $1`, []any{w.a.NodeID}, http.StatusConflict, "node_maintenance"},
		{"suspended", owner, `UPDATE servers.servers SET suspended_at = now() WHERE id = $1`, `UPDATE servers.servers SET suspended_at = NULL WHERE id = $1`, []any{w.serverID}, http.StatusConflict, "server_suspended"},
		// The member still sees the server, only its console no longer.
		{"permission removed", member, `UPDATE authz.subusers SET permissions = '{}' WHERE server_id = $1`, `UPDATE authz.subusers SET permissions = '{server.console.read}' WHERE server_id = $1`, []any{w.serverID}, http.StatusNotFound, "not_found"},
		// A token for the new node must not come with the old node's log_url.
		{"moved to another node", owner, `UPDATE servers.servers SET node_id = $2 WHERE id = $1 AND node_id = $3`, `UPDATE servers.servers SET node_id = $3 WHERE id = $1 AND node_id = $2`, []any{w.serverID, w.b.NodeID, w.a.NodeID}, http.StatusNotFound, "not_found"},
		{"access lost", owner, `UPDATE servers.servers SET owner_id = $2 WHERE id = $1`, "", []any{w.serverID, heir.ID}, http.StatusNotFound, "not_found"},
	} {
		ran := false
		change = func() { ran = true; w.exec(tc.do, tc.args...) }
		res := w.consoleLogToken(tc.cookie, nil)
		change = nil
		if !ran || res.Status != tc.status || res.Code() != tc.code {
			t.Errorf("%s: %d %s, want %d %s (changed %t)", tc.name, res.Status, res.Body, tc.status, tc.code, ran)
		}
		if tc.undo != "" {
			w.exec(tc.undo, tc.args...)
			w.verify(w.consoleLogToken(tc.cookie, nil), tokens.ScopeConsoleRead)
		}
	}
}
