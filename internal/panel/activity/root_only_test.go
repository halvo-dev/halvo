package activity_test

import (
	"context"
	"net/http"
	"slices"
	"sync/atomic"
	"testing"

	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/paneltest"
)

// settingsManager grants admin.settings.manage to one non-root user (a
// role holder before TASK-0091's roles exist) on top of the M1 grants.
type settingsManager struct{ userID atomic.Value }

func (g *settingsManager) Grants(ctx context.Context, s authz.Subject, r authz.Resource) ([]permissions.Permission, error) {
	held, err := authz.M1Grants{}.Grants(ctx, s, r)
	if id, _ := g.userID.Load().(string); err == nil && id != "" && s.UserID == id && r.Scope == permissions.AdminScope {
		held = append(slices.Clone(held), permissions.AdminSettingsManage, permissions.AdminSettingsRead)
	}
	return held, err
}

func policyVersion(t *testing.T, p *paneltest.Panel) int64 {
	t.Helper()
	var v int64
	if err := p.Pool.QueryRow(context.Background(), `SELECT version FROM auth.policy`).Scan(&v); err != nil {
		t.Fatal(err)
	}
	return v
}

func storedSetting(t *testing.T, p *paneltest.Panel, key string) string {
	t.Helper()
	var v *string
	if err := p.Pool.QueryRow(context.Background(), `SELECT (SELECT value::text FROM platform.settings WHERE key = $1)`, key).Scan(&v); err != nil {
		t.Fatal(err)
	}
	if v == nil {
		return ""
	}
	return *v
}

// SPEC-0009 AC-13 (D49, D84, D87; TASK-0090 F9): PATCH
// /api/application/settings changes a root_only key only for a human root
// admin's session in sudo mode: a root session without sudo gets
// sudo_required, a role holder with admin.settings.manage and an
// application key get root_session_required, and nothing is stored; keys
// that are not root_only stay open to them. A change of
// auth.mfa_required bumps the auth policy version in the same transaction,
// other keys do not, and a logged-in user without a factor drops to
// mfa_setup_required at the next request (D40).
// AC: SPEC-0009 AC-13
func TestRootOnlySettings(t *testing.T) {
	g := &settingsManager{}
	p := paneltest.New(t, paneltest.Options{Grants: g})
	root := p.CreateUser("root", true)
	manager := p.CreateUser("manager", false)
	g.userID.Store(manager.ID)
	member := p.CreateUser("member", false)
	memberCk := p.Login(member)
	patch := func(cookie string, headers map[string]string, values map[string]any) paneltest.Response {
		return p.Do(paneltest.Request{Method: http.MethodPatch, Path: "/api/application/settings", Cookie: cookie, Headers: headers, Body: map[string]any{"values": values}})
	}
	rootSudo := p.SudoLogin(root)

	res := p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/application/api-keys", Cookie: rootSudo,
		Body: map[string]any{"description": "automation", "scopes": []string{"admin.settings.manage"}}})
	if res.Status != http.StatusCreated {
		t.Fatalf("application key: %d %s", res.Status, res.Body)
	}
	var created struct {
		Key string `json:"key"`
	}
	res.JSON(t, &created)
	bearer := map[string]string{"Authorization": "Bearer " + created.Key}

	v0 := policyVersion(t, p)
	for name, c := range map[string]struct {
		cookie  string
		headers map[string]string
		code    apierrors.Code
	}{
		"root without sudo": {p.Login(root), nil, apierrors.SudoRequired},
		"role holder":       {p.SudoLogin(manager), nil, apierrors.RootSessionRequired},
		"application key":   {"", bearer, apierrors.RootSessionRequired},
	} {
		for _, values := range []map[string]any{
			{"auth.mfa_required": "all"},
			{"auth.password_login": "disabled"},
			{"mail.host": "smtp.example.test"},
			{"activity.retention_days": 120, "security.edge": "cloudflare"},
		} {
			res := patch(c.cookie, c.headers, values)
			if res.Status != http.StatusForbidden || res.Code() != string(c.code) {
				t.Errorf("%s %v: %d %s, want 403 %s", name, values, res.Status, res.Body, c.code)
			}
		}
		if res := patch(c.cookie, c.headers, map[string]any{"activity.retention_days": 100}); res.Status != http.StatusOK {
			t.Errorf("%s, a key that is not root_only: %d %s", name, res.Status, res.Body)
		}
	}
	for _, k := range []string{"auth.mfa_required", "auth.password_login", "mail.host", "security.edge"} {
		if v := storedSetting(t, p, k); v != "" {
			t.Fatalf("a refused PATCH stored %s = %s", k, v)
		}
	}
	if v := policyVersion(t, p); v != v0 {
		t.Fatalf("a refused PATCH bumped the policy: %d -> %d", v0, v)
	}

	if res := patch(rootSudo, nil, map[string]any{"mail.host": "smtp.example.test", "activity.retention_days": 110}); res.Status != http.StatusOK {
		t.Fatalf("root in sudo: %d %s", res.Status, res.Body)
	}
	if v := policyVersion(t, p); v != v0 {
		t.Fatalf("a change of other keys bumped the policy: %d -> %d", v0, v)
	}
	if res := patch(rootSudo, nil, map[string]any{"auth.mfa_required": "all"}); res.Status != http.StatusOK {
		t.Fatalf("mfa_required: %d %s", res.Status, res.Body)
	}
	if v := policyVersion(t, p); v != v0+1 {
		t.Fatalf("policy %d after a change of auth.mfa_required, want %d", v, v0+1)
	}
	res = p.Do(paneltest.Request{Method: http.MethodGet, Path: "/api/client/auth/state", Cookie: memberCk})
	var state struct {
		State string `json:"state"`
	}
	res.JSON(t, &state)
	if res.Status != http.StatusOK || state.State != "mfa_setup_required" {
		t.Fatalf("a member without a factor after mfa_required = all: %d %s", res.Status, res.Body)
	}
}
