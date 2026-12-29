package http_test

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/halvo/halvo/gen/permissions"
	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/infra"
	"github.com/halvo/halvo/internal/panel/nodelink"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/platform/hook"
	"github.com/halvo/halvo/internal/shared/tokens"
)

// grantSet is a fake grant source: root admins hold everything, a server
// owner holds exactly the configured server permissions (AC-35 fake grant
// sets).
type grantSet struct {
	mu   sync.Mutex
	held []permissions.Permission
}

func (g *grantSet) set(p ...permissions.Permission) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.held = p
}

func (g *grantSet) Grants(ctx context.Context, s authz.Subject, r authz.Resource) ([]permissions.Permission, error) {
	if s.RootAdmin || r.OwnerID != s.UserID {
		return authz.M1Grants{}.Grants(ctx, s, r)
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.held), nil
}

func allServerPerms() []permissions.Permission {
	var out []permissions.Permission
	for _, p := range permissions.All() {
		if d, _ := permissions.Describe(p); d.Scope == permissions.ServerScope {
			out = append(out, p)
		}
	}
	return out
}

type filesWorld struct {
	p        *paneltest.Panel
	g        *grantSet
	d        *paneltest.Daemon
	admin    string
	owner    paneltest.User
	cookie   string
	serverID string
	verifier *tokens.DataPathVerifier
}

func newFilesWorld(t *testing.T) *filesWorld {
	t.Helper()
	g := &grantSet{}
	g.set(allServerPerms()...)
	p := paneltest.New(t, paneltest.Options{Grants: g})
	w := &filesWorld{p: p, g: g, admin: p.Login(p.CreateUser("admin", true)), owner: p.CreateUser("owner", false)}
	w.cookie = p.Login(w.owner)
	w.d = p.EnrollNode("files")
	w.serverID, _ = p.CreateServer(w.admin, w.d.NodeID, w.owner.ID)
	if _, err := p.Pool.Exec(context.Background(), "UPDATE servers.servers SET provisioning = 'ready' WHERE id = $1", w.serverID); err != nil {
		t.Fatal(err)
	}
	w.d.MustHello(t)
	var err error
	if w.verifier, err = tokens.NewDataPathVerifier(w.d.NodeID, tokens.KeySet{p.Signing.KID: p.Signing.Public}, p.Clock.Now); err != nil {
		t.Fatal(err)
	}
	return w
}

type filesTokenJSON struct {
	Token     string    `json:"token"`
	ExpiresAt time.Time `json:"expires_at"`
	Access    string    `json:"access"`
	Perms     []string  `json:"perms"`
	BaseURL   string    `json:"base_url"`

	UploadLimitMiB *int `json:"upload_limit_mib"`
	// EditorMaxBytes is nil when the answer has none.
	EditorMaxBytes *int64 `json:"editor_max_bytes"`
}

func (w *filesWorld) filesToken(cookie, access string) paneltest.Response {
	return w.p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/client/servers/" + w.serverID + "/files-token", Cookie: cookie,
		Body: map[string]string{"access": access}})
}

func (w *filesWorld) consoleToken(cookie string) paneltest.Response {
	return w.p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/client/servers/" + w.serverID + "/console-token", Cookie: cookie})
}

// claims verifies a token response with the scope it must have.
func (w *filesWorld) claims(t *testing.T, res paneltest.Response, scope tokens.Scope) (tokens.DataPathClaims, filesTokenJSON) {
	t.Helper()
	if res.Status != http.StatusOK {
		t.Fatalf("token: %d %s", res.Status, res.Body)
	}
	var body filesTokenJSON
	res.JSON(t, &body)
	c, err := w.verifier.Verify(body.Token, scope, w.serverID)
	if err != nil {
		t.Fatalf("verify %s token: %v", scope, err)
	}
	return c, body
}

func changePassword(t *testing.T, p *paneltest.Panel, cookie string, u paneltest.User, next string) string {
	t.Helper()
	// SPEC-0009 D9 (TASK-0081, coordinator-approved): the change needs sudo mode.
	sudoRes := p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/client/auth/sudo", Cookie: cookie,
		Body: map[string]string{"method": "password", "password": u.Password}})
	if sudoRes.Status != http.StatusOK {
		t.Fatalf("sudo: %d %s", sudoRes.Status, sudoRes.Body)
	}
	for _, c := range (&http.Response{Header: sudoRes.Header}).Cookies() {
		cookie = c.Value
	}
	res := p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/client/account/password", Cookie: cookie,
		Body: map[string]string{"current_password": u.Password, "new_password": next}})
	if res.Status != http.StatusNoContent {
		t.Fatalf("change password: %d %s", res.Status, res.Body)
	}
	for _, c := range (&http.Response{Header: res.Header}).Cookies() {
		if c.Name == "__Host-halvo_session" {
			return c.Value
		}
	}
	t.Fatal("no new session cookie")
	return ""
}

const nextPassword = "another long passphrase for the test"

// SPEC-0003 AC-34 (§ Behavior 2, D2, D25, D28, D47, D49): a read token has
// scope files.read, perms files.read_content and a lifetime of 60 s (a fresh
// token per download); a write token has scope files.write with every held
// write perm plus files.read_content and 10 min; both carry the user's
// auth_version as av and the server's grant_generation as gg, and base_url
// is the node's File API base. After a password change av follows the user,
// after a server revocation gg follows the server.
// AC: SPEC-0003 AC-34
func TestFilesToken(t *testing.T) {
	w := newFilesWorld(t)
	read, body := w.claims(t, w.filesToken(w.cookie, "read"), tokens.ScopeFilesRead)
	if !slices.Equal(read.Perms, []string{tokens.PermFilesReadContent}) || body.Access != "read" || !slices.Equal(body.Perms, read.Perms) {
		t.Fatalf("read perms %v %v %s", read.Perms, body.Perms, body.Access)
	}
	if read.ExpiresAt.Sub(read.IssuedAt) != 60*time.Second || read.AuthVersion != 1 || read.GrantGeneration != 1 || read.UserID != w.owner.ID || read.NodeID != w.d.NodeID {
		t.Fatalf("read claims %+v", read)
	}
	if want := "http://127.0.0.1:18005/api/servers/" + w.serverID + "/fs"; body.BaseURL != want || !body.ExpiresAt.Equal(read.ExpiresAt) {
		t.Fatalf("base_url %q (want %q), expires_at %v", body.BaseURL, want, body.ExpiresAt)
	}
	write, body := w.claims(t, w.filesToken(w.cookie, "write"), tokens.ScopeFilesWrite)
	wantWrite := []string{tokens.PermFilesCreate, tokens.PermFilesUpdate, tokens.PermFilesDelete, tokens.PermFilesArchive, tokens.PermFilesReadContent}
	if !slices.Equal(write.Perms, wantWrite) || body.Access != "write" || write.ExpiresAt.Sub(write.IssuedAt) != tokens.DataPathLifetime {
		t.Fatalf("write claims %+v", write)
	}

	// gg follows a server-scoped revocation (test-only trigger, AC-38).
	if err := db.InTx(context.Background(), w.p.Pool, func(tx pgx.Tx) error {
		_, _, err := w.p.App.Revoker.RevokeServer(context.Background(), tx, w.serverID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if c, _ := w.claims(t, w.filesToken(w.cookie, "read"), tokens.ScopeFilesRead); c.GrantGeneration != 2 {
		t.Fatalf("gg after RevokeServer: %d", c.GrantGeneration)
	}
	if c, _ := w.claims(t, w.consoleToken(w.cookie), tokens.ScopeConsole); c.GrantGeneration != 2 || c.AuthVersion != 1 {
		t.Fatalf("console after RevokeServer: av %d gg %d", c.AuthVersion, c.GrantGeneration)
	}
	// av follows the user's auth_version.
	fresh := changePassword(t, w.p, w.cookie, w.owner, nextPassword)
	if res := w.filesToken(w.cookie, "read"); res.Status != http.StatusUnauthorized {
		t.Fatalf("old session after the change: %d", res.Status)
	}
	for _, c := range []tokens.DataPathClaims{
		func() tokens.DataPathClaims {
			c, _ := w.claims(t, w.filesToken(fresh, "write"), tokens.ScopeFilesWrite)
			return c
		}(),
		func() tokens.DataPathClaims {
			c, _ := w.claims(t, w.consoleToken(fresh), tokens.ScopeConsole)
			return c
		}(),
	} {
		if c.AuthVersion != 2 || c.GrantGeneration != 2 {
			t.Fatalf("after the change: av %d gg %d", c.AuthVersion, c.GrantGeneration)
		}
	}
	if logs := w.p.Logs.String(); strings.Contains(logs, body.Token) || strings.Contains(logs, nextPassword) {
		t.Fatal("a token or password reached the log (S-13)")
	}
}

// Both tokens name the editor limit of the server's node: the setting for a
// v1.13 node, nothing for an older one, which keeps its 4 MiB.
//
// Task: TASK-0691 AC-01 AC-03
func TestFilesTokenEditorLimit(t *testing.T) {
	node, link := infra.SupportedContractVersions, nodelink.SupportedContractVersions
	infra.SupportedContractVersions = append([]string{infra.EditorLimitContractVersion}, node...)
	nodelink.SupportedContractVersions = infra.SupportedContractVersions
	t.Cleanup(func() { infra.SupportedContractVersions, nodelink.SupportedContractVersions = node, link })
	w := newFilesWorld(t)
	want := func(when string, limit int64) {
		t.Helper()
		for access, scope := range map[string]tokens.Scope{"read": tokens.ScopeFilesRead, "write": tokens.ScopeFilesWrite} {
			_, body := w.claims(t, w.filesToken(w.cookie, access), scope)
			if got := body.EditorMaxBytes; (got == nil) != (limit == 0) || got != nil && *got != limit {
				t.Errorf("%s, %s token: editor_max_bytes %v, want %d", when, access, got, limit)
			}
		}
	}
	for _, contract := range []string{"v1.10", "v1.11", "v1.12"} {
		w.d.Contract = contract
		w.d.MustHello(t)
		want(contract, 0)
	}
	w.d.Contract = infra.EditorLimitContractVersion
	w.d.MustHello(t)
	want("the default", 4<<20)
	for _, limit := range []int64{1, 16 << 20} {
		res := w.p.Do(paneltest.Request{Method: http.MethodPatch, Path: "/api/application/settings", Cookie: w.admin,
			Body: map[string]any{"values": map[string]any{"files.editor_max_bytes": limit}}})
		if res.Status != http.StatusOK {
			t.Fatalf("settings: %d %s", res.Status, res.Body)
		}
		want("after a change", limit)
	}
	w.d.Contract = "v1.12"
	w.d.MustHello(t)
	want("after a rollback of the node", 0)
}

// SPEC-0003 AC-34 (D18, § Error cases): 404 without visibility, 403 without
// server.files.read, 409 node_offline, 409 server_not_ready, 422 for a bad
// body; nothing is signed.
// AC: SPEC-0003 AC-34
func TestFilesTokenErrors(t *testing.T) {
	w := newFilesWorld(t)
	stranger := w.p.Login(w.p.CreateUser("stranger", false))
	if res := w.filesToken(stranger, "read"); res.Status != http.StatusNotFound || res.Code() != "not_found" {
		t.Fatalf("stranger: %d %s", res.Status, res.Body)
	}
	for _, body := range []any{map[string]string{"access": "admin"}, map[string]any{"access": "read", "x": 1}, map[string]any{}, map[string]any{"access": 1}} {
		res := w.p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/client/servers/" + w.serverID + "/files-token", Cookie: w.cookie, Body: body})
		if res.Status != http.StatusUnprocessableEntity {
			t.Fatalf("body %v: %d %s", body, res.Status, res.Body)
		}
	}
	w.g.set(permissions.ServerDetailsRead, permissions.ServerFilesCreate)
	if res := w.filesToken(w.cookie, "write"); res.Status != http.StatusForbidden || res.Code() != "forbidden" {
		t.Fatalf("without files.read: %d %s", res.Status, res.Body)
	}
	w.g.set(allServerPerms()...)
	if _, err := w.p.Pool.Exec(context.Background(), "UPDATE servers.servers SET provisioning = 'pending' WHERE id = $1", w.serverID); err != nil {
		t.Fatal(err)
	}
	if res := w.filesToken(w.cookie, "read"); res.Status != http.StatusConflict || res.Code() != "server_not_ready" {
		t.Fatalf("not provisioned: %d %s", res.Status, res.Body)
	}
	w.p.Clock.Advance(time.Minute) // the node is offline after 45 s
	if res := w.filesToken(w.cookie, "read"); res.Status != http.StatusConflict || res.Code() != "node_offline" {
		t.Fatalf("offline: %d %s", res.Status, res.Body)
	}
}

// SPEC-0003 AC-35 (D18, D25): the write rule of the files token on its own:
// access write needs server.files.read and at least one of
// server.files.create, .update, .delete, .archive; the token carries exactly
// the held write perms, plus files.read_content only when that is held too;
// a read token carries files.read_content only when held.
// AC: SPEC-0003 AC-35
func TestFilesTokenWriteRule(t *testing.T) {
	w := newFilesWorld(t)
	base := []permissions.Permission{permissions.ServerDetailsRead, permissions.ServerFilesRead}
	w.g.set(base...)
	if res := w.filesToken(w.cookie, "write"); res.Status != http.StatusForbidden {
		t.Fatalf("write with read only: %d %s", res.Status, res.Body)
	}
	if c, _ := w.claims(t, w.filesToken(w.cookie, "read"), tokens.ScopeFilesRead); len(c.Perms) != 0 {
		t.Fatalf("read without read_content carries %v", c.Perms)
	}
	// Without files.read even a full write set is refused.
	w.g.set(permissions.ServerDetailsRead, permissions.ServerFilesCreate, permissions.ServerFilesUpdate, permissions.ServerFilesDelete, permissions.ServerFilesArchive)
	if res := w.filesToken(w.cookie, "write"); res.Status != http.StatusForbidden {
		t.Fatalf("write without files.read: %d", res.Status)
	}
	for perm, tok := range map[permissions.Permission]string{
		permissions.ServerFilesCreate: tokens.PermFilesCreate, permissions.ServerFilesUpdate: tokens.PermFilesUpdate,
		permissions.ServerFilesDelete: tokens.PermFilesDelete, permissions.ServerFilesArchive: tokens.PermFilesArchive,
	} {
		w.g.set(append(slices.Clone(base), perm)...)
		if c, _ := w.claims(t, w.filesToken(w.cookie, "write"), tokens.ScopeFilesWrite); !slices.Equal(c.Perms, []string{tok}) {
			t.Fatalf("only %s: perms %v", perm, c.Perms)
		}
		w.g.set(append(slices.Clone(base), perm, permissions.ServerFilesReadContent)...)
		if c, _ := w.claims(t, w.filesToken(w.cookie, "write"), tokens.ScopeFilesWrite); !slices.Equal(c.Perms, []string{tok, tokens.PermFilesReadContent}) {
			t.Fatalf("%s + read_content: perms %v", perm, c.Perms)
		}
	}
	// files.read_content alone is no write permission.
	w.g.set(append(slices.Clone(base), permissions.ServerFilesReadContent, permissions.ServerFilesSftp)...)
	if res := w.filesToken(w.cookie, "write"); res.Status != http.StatusForbidden {
		t.Fatalf("write with read_content and sftp only: %d", res.Status)
	}
}

// pauseOnce blocks the first call at point until release closes.
func pauseOnce(point string) (fn func(context.Context, string), ready, release chan struct{}) {
	ready, release = make(chan struct{}), make(chan struct{})
	var n atomic.Int64
	return func(_ context.Context, p string) {
		if p != point || n.Add(1) != 1 {
			return
		}
		close(ready)
		<-release
	}, ready, release
}

type issuer struct {
	name  string
	scope tokens.Scope
	call  func(w *filesWorld, cookie string) paneltest.Response
}

var issuers = []issuer{
	{"files", tokens.ScopeFilesWrite, func(w *filesWorld, c string) paneltest.Response { return w.filesToken(c, "write") }},
	{"console", tokens.ScopeConsole, func(w *filesWorld, c string) paneltest.Response { return w.consoleToken(c) }},
}

// maxRevokedVersion is the highest auth_version the revocation log holds
// for the user: a credential with a lower av is revoked on every node.
func maxRevokedVersion(t *testing.T, p *paneltest.Panel, userID string) int64 {
	t.Helper()
	var v int64
	if err := p.Pool.QueryRow(context.Background(), "SELECT coalesce(max(auth_version), 0) FROM authz.revocation_log WHERE user_id = $1", userID).Scan(&v); err != nil {
		t.Fatal(err)
	}
	return v
}

// SPEC-0003 AC-36 (D28, D43, R2), deterministic with paused hooks, for the
// files and the console token: in every interleaving with a password
// change no token with an old version survives (it is not signed, or the
// revocation log holds a higher auth_version for its user).
// AC: SPEC-0003 AC-36
func TestTokenIssuanceRaces(t *testing.T) {
	for _, is := range issuers {
		// A pause right after RequireSession, before the handler's first
		// version read: the stale session must not sign.
		t.Run(is.name+"/after RequireSession", func(t *testing.T) {
			w := newFilesWorld(t)
			fn, ready, release := pauseOnce(hook.SessionAuthenticated)
			w.p.App.Auth.Hooks.Set(fn)
			done := make(chan paneltest.Response, 1)
			go func() { done <- is.call(w, w.cookie) }()
			paneltest.Wait(t, ready)
			changePassword(t, w.p, w.cookie, w.owner, nextPassword)
			close(release)
			if res := <-done; res.Status != http.StatusUnauthorized || res.Code() != "unauthorized" {
				t.Fatalf("stale session signed: %d %s", res.Status, res.Body)
			}
		})
		// After the authorization read, before the signing transaction.
		t.Run(is.name+"/after the authz read", func(t *testing.T) {
			w := newFilesWorld(t)
			fn, ready, release := pauseOnce(hook.TokenChecked)
			w.p.App.Servers.Hooks.Set(fn)
			done := make(chan paneltest.Response, 1)
			go func() { done <- is.call(w, w.cookie) }()
			paneltest.Wait(t, ready)
			changePassword(t, w.p, w.cookie, w.owner, nextPassword)
			close(release)
			if res := <-done; res.Status != http.StatusUnauthorized {
				t.Fatalf("token signed after the change: %d %s", res.Status, res.Body)
			}
		})
		// Inside the signing transaction, rows locked: the password change
		// waits on the user row; the token is signed with the old version,
		// and the change commits a revocation above it.
		t.Run(is.name+"/locked before signing", func(t *testing.T) {
			w := newFilesWorld(t)
			// SPEC-0009 D9 (TASK-0081, coordinator-approved): the change needs sudo mode.
			sudoRes := w.p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/client/auth/sudo", Cookie: w.cookie,
				Body: map[string]string{"method": "password", "password": w.owner.Password}})
			if sudoRes.Status != http.StatusOK {
				t.Fatalf("sudo: %d %s", sudoRes.Status, sudoRes.Body)
			}
			for _, c := range (&http.Response{Header: sudoRes.Header}).Cookies() {
				w.cookie = c.Value
			}
			fn, ready, release := pauseOnce(hook.TokenLocked)
			w.p.App.Servers.Hooks.Set(fn)
			done := make(chan paneltest.Response, 1)
			go func() { done <- is.call(w, w.cookie) }()
			paneltest.Wait(t, ready)
			changed := make(chan int, 1)
			go func() {
				changed <- w.p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/client/account/password", Cookie: w.cookie,
					Body: map[string]string{"current_password": w.owner.Password, "new_password": nextPassword}}).Status
			}()
			never := make(chan struct{})
			w.p.WaitReadyOrBlocked(t, never) // the change waits on the user row lock
			if maxRevokedVersion(t, w.p, w.owner.ID) != 0 {
				t.Fatal("the change committed while the token transaction held the user row")
			}
			close(release)
			c, _ := w.claims(t, <-done, is.scope)
			if st := <-changed; st != http.StatusNoContent {
				t.Fatalf("password change: %d", st)
			}
			if c.AuthVersion != 1 || maxRevokedVersion(t, w.p, w.owner.ID) <= int64(c.AuthVersion) {
				t.Fatalf("token av %d survives: revoked up to %d", c.AuthVersion, maxRevokedVersion(t, w.p, w.owner.ID))
			}
		})
		// A slow password-change commit (paused after the bump): issuance
		// waits on the user lock and then fails, its session is gone.
		t.Run(is.name+"/slow password commit", func(t *testing.T) {
			w := newFilesWorld(t)
			// SPEC-0009 D9 (TASK-0081, coordinator-approved): the change needs sudo mode.
			sudoRes := w.p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/client/auth/sudo", Cookie: w.cookie,
				Body: map[string]string{"method": "password", "password": w.owner.Password}})
			if sudoRes.Status != http.StatusOK {
				t.Fatalf("sudo: %d %s", sudoRes.Status, sudoRes.Body)
			}
			for _, c := range (&http.Response{Header: sudoRes.Header}).Cookies() {
				w.cookie = c.Value
			}
			fn, ready, release := pauseOnce(hook.PasswordBumped)
			w.p.App.Auth.Hooks.Set(fn)
			changed := make(chan int, 1)
			go func() {
				changed <- w.p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/client/account/password", Cookie: w.cookie,
					Body: map[string]string{"current_password": w.owner.Password, "new_password": nextPassword}}).Status
			}()
			paneltest.Wait(t, ready)
			done := make(chan paneltest.Response, 1)
			go func() { done <- is.call(w, w.cookie) }()
			never := make(chan struct{})
			w.p.WaitReadyOrBlocked(t, never) // issuance waits on the user row
			close(release)
			if st := <-changed; st != http.StatusNoContent {
				t.Fatalf("change: %d", st)
			}
			if res := <-done; res.Status != http.StatusUnauthorized {
				t.Fatalf("issuance during the slow commit: %d %s", res.Status, res.Body)
			}
		})
	}
}

// SPEC-0003 AC-38: RevokeServer bumps grant_generation under the server row
// lock: while a token transaction holds the server row FOR SHARE, the bump
// waits; afterwards the log holds the server entry with the new generation
// for the server's node, above the token's gg.
// AC: SPEC-0003 AC-38
func TestRevokeServerWaitsForIssuance(t *testing.T) {
	w := newFilesWorld(t)
	fn, ready, release := pauseOnce(hook.TokenLocked)
	w.p.App.Servers.Hooks.Set(fn)
	done := make(chan paneltest.Response, 1)
	go func() { done <- w.filesToken(w.cookie, "read") }()
	paneltest.Wait(t, ready)
	revoked := make(chan error, 1)
	go func() {
		revoked <- db.InTx(context.Background(), w.p.Pool, func(tx pgx.Tx) error {
			_, _, err := w.p.App.Revoker.RevokeServer(context.Background(), tx, w.serverID)
			return err
		})
	}()
	never := make(chan struct{})
	w.p.WaitReadyOrBlocked(t, never)
	close(release)
	c, _ := w.claims(t, <-done, tokens.ScopeFilesRead)
	if err := <-revoked; err != nil {
		t.Fatal(err)
	}
	var kind, node string
	var gg int64
	if err := w.p.Pool.QueryRow(context.Background(), "SELECT kind, node_id, grant_generation FROM authz.revocation_log WHERE server_id = $1", w.serverID).Scan(&kind, &node, &gg); err != nil {
		t.Fatal(err)
	}
	if kind != "server" || node != w.d.NodeID || gg != 2 || c.GrantGeneration != 1 {
		t.Fatalf("entry %s %s gg %d, token gg %d", kind, node, gg, c.GrantGeneration)
	}
}

type sftpJSON struct {
	Enabled            bool    `json:"enabled"`
	Host               *string `json:"host"`
	Port               *int    `json:"port"`
	Username           string  `json:"username"`
	HostKeyFingerprint *string `json:"host_key_fingerprint"`
}

const fingerprint = "SHA256:AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"

// SPEC-0003 AC-39 (D37): GET …/sftp is disabled until the node reports
// Hello.sftp and again after a Hello without it; the host comes from the
// public URL through net/url (an IPv6 literal without brackets); the
// username is <caller>.<server_id>; 404 before 403 (server.files.sftp).
// Node gains sftp_port and sftp_host_key_fingerprint.
// AC: SPEC-0003 AC-39
func TestSftpDetails(t *testing.T) {
	w := newFilesWorld(t)
	get := func(cookie, serverID string) (paneltest.Response, sftpJSON) {
		res := w.p.Do(paneltest.Request{Method: http.MethodGet, Path: "/api/client/servers/" + serverID + "/sftp", Cookie: cookie})
		var d sftpJSON
		if res.Status == http.StatusOK {
			res.JSON(t, &d)
			for _, k := range []string{`"host":`, `"port":`, `"host_key_fingerprint":`} {
				if !strings.Contains(string(res.Body), k) {
					t.Fatalf("%s missing in %s", k, res.Body)
				}
			}
		}
		return res, d
	}
	res, d := get(w.cookie, w.serverID)
	if res.Status != http.StatusOK || d.Enabled || d.Host != nil || d.Port != nil || d.HostKeyFingerprint != nil || d.Username != "owner."+w.serverID {
		t.Fatalf("before Hello.sftp: %d %s", res.Status, res.Body)
	}
	if _, err := w.d.HelloWith(&daemonv1.SftpInfo{Port: 2022, HostKeyFingerprint: fingerprint}, 0); err != nil {
		t.Fatal(err)
	}
	if _, d = get(w.cookie, w.serverID); !d.Enabled || *d.Host != "127.0.0.1" || *d.Port != 2022 || *d.HostKeyFingerprint != fingerprint {
		t.Fatalf("after Hello.sftp: %+v", d)
	}
	// TASK-0536 AC-03: the node's alias replaces the host, nothing else.
	setAlias := func(alias *string) {
		t.Helper()
		if _, err := w.p.Pool.Exec(t.Context(), `UPDATE infra.nodes SET sftp_alias = $2 WHERE id = $1`, w.d.NodeID, alias); err != nil {
			t.Fatal(err)
		}
	}
	for _, alias := range []string{"sftp.example.test", "2001:db8::7"} {
		setAlias(&alias)
		if _, d = get(w.cookie, w.serverID); !d.Enabled || *d.Host != alias || *d.Port != 2022 || *d.HostKeyFingerprint != fingerprint {
			t.Fatalf("with alias %s: %+v", alias, d)
		}
	}
	setAlias(nil)
	// The root admin sees its own username.
	if _, d = get(w.admin, w.serverID); d.Username != "admin."+w.serverID {
		t.Fatalf("admin username %q", d.Username)
	}
	var node struct {
		SftpPort    *int    `json:"sftp_port"`
		Fingerprint *string `json:"sftp_host_key_fingerprint"`
	}
	nres := w.p.Do(paneltest.Request{Method: http.MethodGet, Path: "/api/application/nodes/" + w.d.NodeID, Cookie: w.admin})
	nres.JSON(t, &node)
	if node.SftpPort == nil || *node.SftpPort != 2022 || node.Fingerprint == nil || *node.Fingerprint != fingerprint {
		t.Fatalf("node: %s", nres.Body)
	}
	if _, err := w.d.HelloWith(nil, 0); err != nil {
		t.Fatal(err)
	}
	if _, d = get(w.cookie, w.serverID); d.Enabled || d.Host != nil {
		t.Fatalf("after Hello without sftp: %+v", d)
	}
	nres = w.p.Do(paneltest.Request{Method: http.MethodGet, Path: "/api/application/nodes/" + w.d.NodeID, Cookie: w.admin})
	node.SftpPort, node.Fingerprint = nil, nil
	nres.JSON(t, &node)
	if node.SftpPort != nil || node.Fingerprint != nil {
		t.Fatalf("node after disable: %s", nres.Body)
	}

	// Visibility and permission.
	stranger := w.p.Login(w.p.CreateUser("stranger", false))
	if res, _ := get(stranger, w.serverID); res.Status != http.StatusNotFound {
		t.Fatalf("stranger: %d", res.Status)
	}
	w.g.set(permissions.ServerDetailsRead, permissions.ServerFilesRead)
	if res, _ := get(w.cookie, w.serverID); res.Status != http.StatusForbidden || res.Code() != "forbidden" {
		t.Fatalf("without files.sftp: %d %s", res.Status, res.Body)
	}
	w.g.set(allServerPerms()...)

	// An IPv6 public URL: the host without brackets.
	node6, enr, err := w.p.App.Infra.CreateNode(context.Background(), "v6", "http://[::1]:18600")
	if err != nil {
		t.Fatal(err)
	}
	d6, _, err := w.p.EnrollWith(enr.Token)
	if err != nil {
		t.Fatal(err)
	}
	srv6, _ := w.p.CreateServer(w.admin, node6.ID, w.owner.ID)
	if _, err := d6.HelloWith(&daemonv1.SftpInfo{Port: 2222, HostKeyFingerprint: fingerprint}, 0); err != nil {
		t.Fatal(err)
	}
	if _, d = get(w.cookie, srv6); !d.Enabled || *d.Host != "::1" || *d.Port != 2222 {
		t.Fatalf("IPv6: %+v", d)
	}
}

// The write token tells the browser the upload limit the node applies, so that
// it refuses a larger file before it sends anything. It says nothing for a node
// without a limit and for one that does not apply the stored value.
//
// Task: TASK-0578 AC-02
func TestFilesTokenUploadLimit(t *testing.T) {
	w := newFilesWorld(t)
	want := func(step, access string, limit int) {
		t.Helper()
		res := w.filesToken(w.cookie, access)
		if res.Status != http.StatusOK {
			t.Fatalf("%s: %d %s", step, res.Status, res.Body)
		}
		var tok filesTokenJSON
		res.JSON(t, &tok)
		if got := tok.UploadLimitMiB; limit == 0 && got != nil || limit != 0 && (got == nil || *got != limit) {
			t.Fatalf("%s: want %d, got %s", step, limit, res.Body)
		}
	}
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := w.p.Pool.Exec(t.Context(), sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	w.d.Contract = infra.UploadSFTPContractVersion
	w.d.MustHello(t)
	want("no limit", "write", 0)
	exec(`UPDATE infra.nodes SET upload_limit_mib = 50 WHERE id = $1`, w.d.NodeID)
	want("limit", "write", 50)
	want("a read token uploads nothing", "read", 0)

	node, err := w.p.App.Infra.GetNode(t.Context(), nil, w.d.NodeID)
	if err != nil {
		t.Fatal(err)
	}
	registry, ok := w.p.App.Registry.(*nodelink.MemRegistry)
	if !ok {
		t.Fatal("unexpected registry")
	}
	conn := registry.Attach(w.d.NodeID, node.Epoch)
	registry.SetUnsupportedNodeSettings(conn, node.HelloSession, []string{"upload_limit_mib"})
	want("reported as unsupported", "write", 0)
	registry.SetUnsupportedNodeSettings(conn, node.HelloSession, []string{"sftp_key_only"})
	want("another field is unsupported", "write", 50)
	registry.Detach(conn)

	exec(`UPDATE infra.nodes SET runtime_reported_at = now(), remote_settings_locked_fields = '{upload_limit_mib}' WHERE id = $1`, w.d.NodeID)
	want("locked on the node", "write", 0)
	exec(`UPDATE infra.nodes SET remote_settings_locked_fields = '{pids}' WHERE id = $1`, w.d.NodeID)
	want("another field is locked", "write", 50)

	w.d.Contract = infra.ContractVersion
	w.d.MustHello(t)
	want("a node below v1.12", "write", 0)
}
