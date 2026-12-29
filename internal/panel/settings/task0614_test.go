package settings_test

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"testing"

	genactivity "github.com/halvo/halvo/gen/activity"
	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/gen/permissions"
	gensettings "github.com/halvo/halvo/gen/settings"
	"github.com/halvo/halvo/internal/panel/activity"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/platform/keys"
	"github.com/halvo/halvo/internal/panel/settings"
)

// SPEC-0016 D4, D37 (TASK-0614): the settings of the compatibility API.

// Task: TASK-0614 AC-05
func TestTASK0614ParseOriginList(t *testing.T) {
	got, err := settings.ParseOriginList(" https://shop.example.com ,http://10.0.0.5:8080,https://[2001:db8::1]:8443", 16)
	if want := []string{"https://shop.example.com", "http://10.0.0.5:8080", "https://[2001:db8::1]:8443"}; err != nil || !slices.Equal(got, want) {
		t.Fatalf("%v %v, want %v", got, err, want)
	}
	for _, empty := range []string{"", "  "} {
		if got, err := settings.ParseOriginList(empty, 16); err != nil || len(got) != 0 {
			t.Errorf("%q: %v %v", empty, got, err)
		}
	}
	for _, bad := range []string{
		"*", "null", "https://*.example.com", "https://shop.example.com/", "https://shop.example.com/path", "https://Shop.example.com",
		"https://shop.example.com:443", "http://shop.example.com:80", "ftp://shop.example.com", "shop.example.com", "https://user@shop.example.com",
		"https://shop.example.com?x", "https://shop.example.com#x", "https://a.example.com,", ",https://a.example.com", "https://a.example.com,,https://b.example.com",
		"https://a.example.com https://b.example.com", "https://a_b.example.com", "https://localhost.", "https://-a.example.com", "https://a..b",
		"https://a.example.com:0", "https://a.example.com:", "https://a.example.com:08443", "https://[::ffff:102:304]", "https://[2001:DB8::1]", "https://127.1",
	} {
		if got, err := settings.ParseOriginList(bad, 16); err == nil {
			t.Errorf("%q: %v", bad, got)
		}
	}
	many := strings.TrimSuffix(strings.Repeat("https://a.example.com,", 17), ",")
	if _, err := settings.ParseOriginList(many, 16); err == nil {
		t.Error("17 origins with a limit of 16")
	}
	if got, err := settings.ParseOriginList(many, 0); err != nil || len(got) != 17 {
		t.Errorf("no limit: %d %v", len(got), err)
	}
}

// The defaults, the environment and what the database accepts.
//
// Task: TASK-0614 AC-05
func TestTASK0614CompatSettings(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	ctx := context.Background()
	master, err := keys.LoadMasterKey(p.KeyPath)
	if err != nil {
		t.Fatal(err)
	}
	load := func(env map[string]string) (*settings.Service, error) {
		return settings.New(p.Pool, p.Clock, master, func(name string) string { return env[name] }, activity.NewRecorder(p.Clock))
	}
	s, err := load(nil)
	if err != nil {
		t.Fatal(err)
	}
	for key, want := range map[gensettings.Key]any{
		gensettings.CompatEnabled: true, gensettings.CompatWebsocketEnabled: true, gensettings.CompatCorsOrigins: "",
	} {
		if v, err := s.Get(ctx, nil, key); err != nil || v.Value != want || v.Source != settings.SourceDefault {
			t.Errorf("%s = %+v %v, want the default %v", key, v, err, want)
		}
	}
	system := genactivity.Event{Actor: genactivity.Actor{Kind: genactivity.SystemActor}}
	const origins = "https://shop.example.com, http://localhost:3000"
	if _, err := s.Update(ctx, system, map[string]settings.Change{"compat.cors_origins": {Value: origins}, "compat.websocket.enabled": {Value: false}}); err != nil {
		t.Fatal(err)
	}
	if v, err := s.Get(ctx, nil, gensettings.CompatCorsOrigins); err != nil || v.Value != origins || v.Source != settings.SourceDatabase {
		t.Errorf("stored origins = %+v %v", v, err)
	}
	if _, err := s.Update(ctx, system, map[string]settings.Change{"compat.cors_origins": {Value: "*"}}); err == nil {
		t.Error("a wildcard was stored")
	}

	locked, err := load(map[string]string{"HALVO_COMPAT_ENABLED": "false", "HALVO_COMPAT_CORS_ORIGINS": "https://panel.example.com"})
	if err != nil {
		t.Fatal(err)
	}
	for key, want := range map[gensettings.Key]any{gensettings.CompatEnabled: false, gensettings.CompatCorsOrigins: "https://panel.example.com"} {
		if v, err := locked.Get(ctx, nil, key); err != nil || v.Value != want || v.Source != settings.SourceEnvironment {
			t.Errorf("%s from the environment = %+v %v", key, v, err)
		}
	}
	for variable, value := range map[string]string{"HALVO_COMPAT_CORS_ORIGINS": "https://panel.example.com/", "HALVO_COMPAT_ENABLED": "maybe"} {
		if _, err := load(map[string]string{variable: value}); err == nil || !strings.Contains(err.Error(), variable) {
			t.Errorf("%s=%s: %v, want an error that names the variable", variable, value, err)
		}
	}
}

// settingsRole gives everybody but root admins nothing but the settings.
type settingsRole struct{}

func (settingsRole) Grants(ctx context.Context, s authz.Subject, r authz.Resource) ([]permissions.Permission, error) {
	held, err := authz.M1Grants{}.Grants(ctx, s, r)
	if err == nil && r.Scope == permissions.AdminScope && !slices.Contains(held, permissions.AdminSettingsManage) {
		held = append(slices.Clone(held), permissions.AdminSettingsManage, permissions.AdminSettingsRead)
	}
	return held, err
}

// Only a human root admin in sudo mode turns the compatibility API on or off
// (D37); the other two keys need admin.settings.manage.
//
// Task: TASK-0614 AC-05
func TestAttackTASK0614RootOnly(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{Grants: settingsRole{}})
	root, manager := p.CreateUser("compatroot", true), p.CreateUser("compatmanager", false)
	patch := func(cookie string, headers map[string]string, values map[string]any) paneltest.Response {
		return p.Do(paneltest.Request{Method: http.MethodPatch, Path: "/api/application/settings", Cookie: cookie, Headers: headers, Body: map[string]any{"values": values}})
	}
	stored := func(key string) (n int) {
		t.Helper()
		if err := p.Pool.QueryRow(t.Context(), "SELECT count(*) FROM platform.settings WHERE key = $1", key).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	sudo := p.SudoLogin(root)
	res := p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/application/api-keys", Cookie: sudo,
		Body: map[string]any{"description": "automation", "scopes": []string{string(permissions.AdminSettingsManage)}}})
	var created struct {
		Key string `json:"key"`
	}
	res.JSON(t, &created)
	if res.Status != http.StatusCreated {
		t.Fatalf("application key: %d %s", res.Status, res.Body)
	}
	for name, c := range map[string]struct {
		cookie  string
		headers map[string]string
		code    apierrors.Code
	}{
		"root without sudo": {p.Login(root), nil, apierrors.SudoRequired},
		"role holder":       {p.SudoLogin(manager), nil, apierrors.RootSessionRequired},
		"application key":   {"", map[string]string{"Authorization": "Bearer " + created.Key}, apierrors.RootSessionRequired},
	} {
		for _, values := range []map[string]any{{"compat.enabled": false}, {"compat.enabled": nil}, {"compat.enabled": false, "compat.cors_origins": "https://a.example.com"}} {
			if res := patch(c.cookie, c.headers, values); res.Status != http.StatusForbidden || res.Code() != string(c.code) {
				t.Errorf("%s %v: %d %s, want 403 %s", name, values, res.Status, res.Body, c.code)
			}
		}
		if stored("compat.enabled")+stored("compat.cors_origins") != 0 {
			t.Fatalf("%s: a refused change was stored", name)
		}
		if res := patch(c.cookie, c.headers, map[string]any{"compat.websocket.enabled": false}); res.Status != http.StatusOK {
			t.Errorf("%s, the console bridge: %d %s", name, res.Status, res.Body)
		}
	}
	if res := patch(sudo, nil, map[string]any{"compat.cors_origins": "https://a.example.com/"}); res.Status != http.StatusUnprocessableEntity || res.Code() != string(apierrors.SettingInvalid) {
		t.Errorf("an origin with a path: %d %s", res.Status, res.Body)
	}
	if res := patch(sudo, nil, map[string]any{"compat.enabled": false, "compat.cors_origins": "https://a.example.com"}); res.Status != http.StatusOK {
		t.Fatalf("root in sudo mode: %d %s", res.Status, res.Body)
	}
	if stored("compat.enabled") != 1 || stored("compat.cors_origins") != 1 {
		t.Fatal("the change was not stored")
	}
}
