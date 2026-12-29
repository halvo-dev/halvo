package http_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"

	genactivity "github.com/halvo/halvo/gen/activity"
	openapi "github.com/halvo/halvo/gen/openapi"
	"github.com/halvo/halvo/internal/panel/activity/activitytest"
	"github.com/halvo/halvo/internal/panel/auth"
	authhttp "github.com/halvo/halvo/internal/panel/auth/http"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/halvo/halvo/internal/shared/secret"
)

// TASK-0148 FT-P1 (PRIV-NC, §4.8 access and portability): GET
// /api/client/account/export returns the caller's own data as a JSON
// attachment (sudo, rate-limited, recorded), never a secret and never
// another user's data.

type exportBody struct {
	Format     string `json:"format"`
	ExportedAt string `json:"exported_at"`
	Account    struct {
		ID       string `json:"id"`
		Username string `json:"username"`
		Email    string `json:"email"`
		Timezone string `json:"timezone"`
	} `json:"account"`
	Mfa *struct {
		Factors []string `json:"factors"`
	} `json:"mfa"`
	Passkeys   []json.RawMessage `json:"passkeys"`
	Identities []json.RawMessage `json:"identities"`
	Sessions   []struct {
		ID        string  `json:"id"`
		IP        *string `json:"ip"`
		UserAgent *string `json:"user_agent"`
		CreatedAt string  `json:"created_at"`
		LastSeen  string  `json:"last_seen_at"`
		Current   bool    `json:"current"`
	} `json:"sessions"`
	APIKeys []struct {
		ID     string `json:"id"`
		Prefix string `json:"prefix"`
	} `json:"api_keys"`
	SSHKeys []struct {
		Fingerprint string `json:"fingerprint"`
	} `json:"ssh_keys"`
	Servers []struct {
		ServerID    string    `json:"server_id"`
		Role        string    `json:"role"`
		Permissions *[]string `json:"permissions"`
	} `json:"servers"`
	Activity []struct {
		Event string `json:"event"`
		Actor struct {
			ID *string `json:"id"`
		} `json:"actor"`
	} `json:"activity"`
	Truncated []string `json:"truncated"`
}

// An unwired export fails before charging the budget. A wired source
// with no activity produces the empty array required by AccountExport.
func TestOwnAccountExportSources(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	u := p.CreateUser("exportsources", false)
	sess, _, err := p.App.Auth.Authenticate(t.Context(), secret.New(sudoLogin(t, p, u)))
	if err != nil {
		t.Fatal(err)
	}
	ctx := auth.WithSession(authz.WithSubject(t.Context(), authz.Subject{UserID: u.ID}), sess)
	req := httptest.NewRequestWithContext(ctx, http.MethodGet, "/api/client/account/export", nil)
	src := authhttp.ExportSources{
		Servers: func(context.Context, db.DBTX, string, int) ([]openapi.AccountExportServer, bool, error) {
			return []openapi.AccountExportServer{}, false, nil
		},
		Activity: func(context.Context, authz.Subject, int) ([]openapi.ActivityEvent, bool, error) {
			return nil, false, nil
		},
		Avatar: func(context.Context, string) (*openapi.AccountExportAvatar, error) { return nil, nil },
	}
	h := authhttp.New(p.App.Auth, nil)
	serve := func(sources authhttp.ExportSources) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		h.WithExportSources(sources).ExportAccount(w, req)
		return w
	}
	for _, missing := range []authhttp.ExportSources{{Activity: src.Activity, Avatar: src.Avatar}, {Servers: src.Servers, Avatar: src.Avatar}, {Servers: src.Servers, Activity: src.Activity}} {
		if w := serve(missing); w.Code != http.StatusInternalServerError {
			t.Fatalf("unwired export returned %d, want 500", w.Code)
		}
	}
	for range auth.ExportsPerUser {
		w := serve(src)
		if w.Code != http.StatusOK {
			t.Fatalf("wired export returned %d before the budget was used", w.Code)
		}
		var doc struct{ Activity json.RawMessage }
		if err := json.Unmarshal(w.Body.Bytes(), &doc); err != nil {
			t.Fatal(err)
		}
		if string(doc.Activity) != "[]" {
			t.Fatalf("empty activity = %s, want []", doc.Activity)
		}
	}
	if w := serve(src); w.Code != http.StatusTooManyRequests {
		t.Fatalf("wired export returned %d after the budget was used, want 429", w.Code)
	}
	if w := serve(authhttp.ExportSources{}); w.Code != http.StatusInternalServerError {
		t.Fatalf("unwired export returned %d after the budget was used, want 500", w.Code)
	}
}

var exportDisposition = regexp.MustCompile(`^attachment; filename="halvo-account-export-[0-9]{4}-[0-9]{2}-[0-9]{2}\.json"$`)

func exportAccount(t *testing.T, p *paneltest.Panel, cookie string) (paneltest.Response, exportBody) {
	t.Helper()
	res := p.Do(paneltest.Request{Method: http.MethodGet, Path: "/api/client/account/export", Cookie: cookie})
	var b exportBody
	if res.Status == http.StatusOK {
		res.JSON(t, &b)
	}
	return res, b
}

func TestAccountExportHTTP(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	ctx := context.Background()
	root := p.CreateUser("exportroot", true)
	owner, member := p.CreateUser("exportowner", false), p.CreateUser("exportmember", false)
	d := p.EnrollNode("n")
	d.MustHello(t)
	srv, _ := p.CreateServer(p.Login(root), d.NodeID, owner.ID)
	sub := ids.New(ids.Subuser)
	if _, err := p.Pool.Exec(ctx, `INSERT INTO authz.subusers (id, server_id, user_id, permissions, created_at, updated_at)
		VALUES ($1, $2, $3, '{server.details.read,server.console.read}', now(), now())`, sub, srv, member.ID); err != nil {
		t.Fatal(err)
	}

	// The owner's data: an account key, an SSH key, a session.
	ownerKey := createKey(t, p, owner, "/api/client/account/api-keys", map[string]any{"description": "ci"})
	memberKey := createKey(t, p, member, "/api/client/account/api-keys", map[string]any{"description": "member-ci"})
	plain := p.Login(owner)
	ck := sudo(t, p, plain, owner.Password)
	line, pub := sshKeyLine(t, "owner@laptop")
	res := p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/client/account/ssh-keys", Cookie: ck, Body: map[string]any{"name": "Laptop", "public_key": line}})
	if res.Status != http.StatusCreated {
		t.Fatalf("ssh key: %d %s", res.Status, res.Body)
	}
	ck = sessionCookieOr(res, ck)
	memberCk := sudoLogin(t, p, member)

	// Without sudo 403 sudo_required; an API key 403 api_key_not_allowed.
	if res, _ := exportAccount(t, p, p.Login(owner)); res.Status != http.StatusForbidden || res.Code() != "sudo_required" {
		t.Fatalf("without sudo: %d %s", res.Status, res.Body)
	}
	res = p.Do(paneltest.Request{Method: http.MethodGet, Path: "/api/client/account/export", Headers: bearerHeader(ownerKey.Key)})
	if res.Status != http.StatusForbidden || res.Code() != "api_key_not_allowed" {
		t.Fatalf("api key: %d %s", res.Status, res.Body)
	}

	res, b := exportAccount(t, p, ck)
	if res.Status != http.StatusOK || !exportDisposition.MatchString(res.Header.Get("Content-Disposition")) ||
		res.Header.Get("Cache-Control") != "no-store" || !strings.HasPrefix(res.Header.Get("Content-Type"), "application/json") {
		t.Fatalf("export: %d %v %s", res.Status, res.Header, res.Body)
	}
	body := string(res.Body)

	// Content: the owner's own data in every section.
	if b.Format != "halvo.account-export.v1" || b.Account.ID != owner.ID || b.Account.Username != owner.Username ||
		b.Account.Email != owner.Email || b.Mfa == nil || b.Passkeys == nil || b.Identities == nil || len(b.Truncated) != 0 {
		t.Fatalf("export account: %s", body)
	}
	if len(b.APIKeys) != 1 || b.APIKeys[0].ID != ownerKey.ID || b.APIKeys[0].Prefix != ownerKey.Prefix {
		t.Fatalf("export api keys: %+v", b.APIKeys)
	}
	if len(b.SSHKeys) != 1 || b.SSHKeys[0].Fingerprint != ssh.FingerprintSHA256(pub) {
		t.Fatalf("export ssh keys: %+v", b.SSHKeys)
	}
	current := 0
	for _, s := range b.Sessions {
		if s.IP == nil || s.UserAgent == nil || s.CreatedAt == "" || s.LastSeen == "" {
			t.Fatalf("export session without client data: %s", body)
		}
		if s.Current {
			current++
		}
	}
	if len(b.Sessions) < 1 || current != 1 {
		t.Fatalf("export sessions: %+v", b.Sessions)
	}
	if len(b.Servers) != 1 || b.Servers[0].ServerID != srv || b.Servers[0].Role != "owner" || b.Servers[0].Permissions != nil {
		t.Fatalf("export servers: %+v", b.Servers)
	}
	events := map[string]bool{}
	for _, e := range b.Activity {
		events[e.Event] = true
	}
	// The sign-ins stand for auth.users.last_sign_in_at (TASK-0548).
	if !events["account:api-key.create"] || !events["account:ssh-key.create"] || !events["auth:login"] {
		t.Fatalf("export activity: %+v", b.Activity)
	}

	// No secret: no API key, no key or session token, no password or its
	// hash, no SSH public key body or comment.
	for name, s := range map[string]string{
		"api key": ownerKey.Key, "session token": ck, "password": owner.Password, "password hash": "$argon2id$",
		"ssh key body": strings.Fields(line)[1], "ssh comment": "owner@laptop", "member key": memberKey.Key,
	} {
		if s != "" && strings.Contains(body, s) {
			t.Fatalf("export contains the %s", name)
		}
	}
	// Never another user's data: neither the member nor the root admin.
	for _, other := range []paneltest.User{member, root} {
		for _, s := range []string{other.ID, other.Username, other.Email} {
			if strings.Contains(body, s) {
				t.Fatalf("owner export contains %s's %q", other.Username, s)
			}
		}
	}
	if strings.Contains(body, memberKey.Prefix) || strings.Contains(body, sub) {
		t.Fatal("owner export contains the member's key or membership")
	}

	// The member sees the membership with its permissions and nothing of
	// the owner.
	res, mb := exportAccount(t, p, memberCk)
	if res.Status != http.StatusOK || mb.Account.ID != member.ID || len(mb.Servers) != 1 || mb.Servers[0].ServerID != srv ||
		mb.Servers[0].Role != "subuser" || mb.Servers[0].Permissions == nil || len(*mb.Servers[0].Permissions) != 2 {
		t.Fatalf("member export: %d %s", res.Status, res.Body)
	}
	for _, s := range []string{owner.ID, owner.Username, owner.Email, ownerKey.Prefix, ssh.FingerprintSHA256(pub)} {
		if strings.Contains(string(res.Body), s) {
			t.Fatalf("member export contains the owner's %q", s)
		}
	}

	// Recorded: exactly one account:data.export of the owner, by the owner.
	activitytest.AssertOne(t, p.Pool, genactivity.AccountDataExport,
		activitytest.Actor(genactivity.UserActor, owner.ID), activitytest.HasSubject("user", owner.ID))
	act := p.Do(paneltest.Request{Method: http.MethodGet, Path: "/api/client/account/activity", Cookie: ck})
	if act.Status != http.StatusOK || !strings.Contains(string(act.Body), `"account:data.export"`) {
		t.Fatalf("export event: %d %s", act.Status, act.Body)
	}

	// Rate limit: auth.ExportsPerUser per hour and user, then 429 with
	// Retry-After; the member's own budget is untouched.
	for i := 1; i < auth.ExportsPerUser; i++ {
		if res, _ := exportAccount(t, p, ck); res.Status != http.StatusOK {
			t.Fatalf("export %d: %d %s", i+1, res.Status, res.Body)
		}
	}
	res, _ = exportAccount(t, p, ck)
	if res.Status != http.StatusTooManyRequests || res.Code() != "rate_limited" || res.Header.Get("Retry-After") == "" {
		t.Fatalf("over the limit: %d %v %s", res.Status, res.Header, res.Body)
	}
	if res, _ := exportAccount(t, p, memberCk); res.Status != http.StatusOK {
		t.Fatalf("member after owner's limit: %d %s", res.Status, res.Body)
	}
}
