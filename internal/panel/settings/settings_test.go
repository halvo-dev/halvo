package settings_test

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"

	genactivity "github.com/halvo/halvo/gen/activity"
	apierrors "github.com/halvo/halvo/gen/errors"
	gensettings "github.com/halvo/halvo/gen/settings"
	"github.com/halvo/halvo/internal/panel/activity"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/platform/keys"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/panel/settings"
)

type listedSetting struct {
	Key      string `json:"key"`
	Value    any    `json:"value"`
	HasValue bool   `json:"has_value"`
	Source   string `json:"source"`
	Locked   bool   `json:"locked"`
	Type     string `json:"type"`
}

func byKey(t *testing.T, res paneltest.Response) map[string]listedSetting {
	t.Helper()
	var l struct {
		Data []listedSetting `json:"data"`
	}
	res.JSON(t, &l)
	out := map[string]listedSetting{}
	for _, s := range l.Data {
		out[s.Key] = s
	}
	if len(out) != len(gensettings.All()) {
		t.Fatalf("%d settings listed, catalog has %d", len(out), len(gensettings.All()))
	}
	return out
}

const planted = "smtp-hunter2-planted-value"

// AC-06 (D20, D3, S-13): catalog types and bounds, secrets write-only, an
// audit event with the changed key names only.
// AC: SPEC-0008 AC-06
func TestSettingsOverHTTP(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	ctx := context.Background()
	// SPEC-0009 D84, D87: the mail.* keys are root_only (sudo mode).
	root := p.SudoLogin(p.CreateUser("root", true))
	patch := func(values map[string]any) paneltest.Response {
		return p.Do(paneltest.Request{Method: http.MethodPatch, Path: "/api/application/settings", Cookie: root, Body: map[string]any{"values": values}})
	}
	get := func() map[string]listedSetting {
		res := p.Do(paneltest.Request{Method: http.MethodGet, Path: "/api/application/settings", Cookie: root})
		if res.Status != http.StatusOK {
			t.Fatalf("get: %d %s", res.Status, res.Body)
		}
		return byKey(t, res)
	}
	l := get()
	if s := l["activity.retention_days"]; s.Value != float64(90) || s.Source != "default" || s.Locked || s.Type != "int" {
		t.Fatalf("retention %+v", s)
	}
	if s := l["mail.password"]; s.Value != nil || s.HasValue || s.Type != "string" {
		t.Fatalf("planted %+v", s)
	}
	if s := l["mail.encryption"]; s.Value != "starttls" || s.Type != "enum" {
		t.Fatalf("encryption %+v", s)
	}
	res := patch(map[string]any{"activity.retention_days": 120, "mail.password": planted, "mail.encryption": "tls", "mail.host": "smtp.example.test"})
	if res.Status != http.StatusOK || strings.Contains(string(res.Body), planted) {
		t.Fatalf("patch: %d %s", res.Status, res.Body)
	}
	l = byKey(t, res)
	if s := l["activity.retention_days"]; s.Value != float64(120) || s.Source != "database" {
		t.Fatalf("retention %+v", s)
	}
	if s := l["mail.password"]; s.Value != nil || !s.HasValue || s.Source != "database" {
		t.Fatalf("planted %+v", s)
	}
	// The secret is an envelope, its plaintext appears nowhere else.
	var ciphertext []byte
	if err := p.Pool.QueryRow(ctx, `SELECT ciphertext FROM platform.settings WHERE key = 'mail.password'`).Scan(&ciphertext); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(ciphertext), planted) {
		t.Fatal("planted stored in plaintext")
	}
	if got, err := p.App.Settings.Secret(ctx, nil, gensettings.MailPassword); err != nil || got.Reveal() != planted {
		t.Fatalf("secret: %v", err)
	}
	var props, eventText string
	var n int
	if err := p.Pool.QueryRow(ctx, `SELECT count(*) OVER (), properties::text, e::text FROM activity.events e WHERE event = 'admin:settings.update'`).Scan(&n, &props, &eventText); err != nil {
		t.Fatal(err)
	}
	if n != 1 || props != `{"changed": ["activity.retention_days", "mail.encryption", "mail.host", "mail.password"]}` ||
		strings.Contains(eventText, planted) || strings.Contains(eventText, "smtp.example.test") || strings.Contains(eventText, `"tls"`) {
		t.Fatalf("audit event %d %s", n, eventText)
	}
	if strings.Contains(p.Logs.String(), planted) {
		t.Fatal("planted in the log")
	}
	// Unchanged values record nothing.
	if res := patch(map[string]any{"activity.retention_days": 120}); res.Status != http.StatusOK {
		t.Fatal(res.Status)
	}
	if err := p.Pool.QueryRow(ctx, `SELECT count(*) FROM activity.events WHERE event = 'admin:settings.update'`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("events after a no-op: %d %v", n, err)
	}
	// Bounds and types: 422 setting_invalid; unknown keys validation_failed.
	for name, values := range map[string]map[string]any{
		"below":    {"activity.retention_days": 29},
		"above":    {"activity.retention_days": 3651},
		"fraction": {"activity.retention_days": 30.5},
		"string":   {"activity.retention_days": "90"},
		"bool":     {"activity.show_admin_on_servers": "yes"},
		"enum":     {"mail.encryption": "ssl"},
		"control":  {"mail.host": "a\nb"},
		"long":     {"mail.from_name": strings.Repeat("a", 192)},
		"webhooks": {"webhooks.retention_days": 0},
		"port":     {"mail.port": 70000},
		"secret":   {"mail.password": 5},
		"nul":      {"mail.username": "a\x00"},
	} {
		res := patch(values)
		if res.Status != http.StatusUnprocessableEntity || res.Code() != string(apierrors.SettingInvalid) {
			t.Errorf("%s: %d %s", name, res.Status, res.Body)
		}
	}
	for name, body := range map[string]any{
		"unknown key":   map[string]any{"values": map[string]any{"mail.nope": 1}},
		"unknown field": map[string]any{"values": map[string]any{}, "extra": 1},
		"no values":     map[string]any{},
		"values array":  map[string]any{"values": []int{1}},
	} {
		res := p.Do(paneltest.Request{Method: http.MethodPatch, Path: "/api/application/settings", Cookie: root, Body: body})
		if res.Status != http.StatusUnprocessableEntity || res.Code() != string(apierrors.ValidationFailed) {
			t.Errorf("%s: %d %s", name, res.Status, res.Body)
		}
	}
	// max_len counts code points (the contract): 191 German "ä" (382
	// bytes) fit mail.from_name, 192 do not.
	if res := patch(map[string]any{"mail.from_name": strings.Repeat("ä", 191)}); res.Status != http.StatusOK {
		t.Fatalf("191 code points: %d %s", res.Status, res.Body)
	}
	if s := get()["mail.from_name"]; s.Value != strings.Repeat("ä", 191) {
		t.Fatalf("from_name %v", s.Value)
	}
	if res := patch(map[string]any{"mail.from_name": "Ü" + strings.Repeat("ä", 191)}); res.Status != http.StatusUnprocessableEntity || res.Code() != string(apierrors.SettingInvalid) {
		t.Fatalf("192 code points: %d %s", res.Status, res.Body)
	}
	// null clears the database override; an empty secret clears it too.
	res = patch(map[string]any{"activity.retention_days": nil, "mail.password": ""})
	l = byKey(t, res)
	if s := l["activity.retention_days"]; s.Value != float64(90) || s.Source != "default" {
		t.Fatalf("cleared %+v", s)
	}
	if s := l["mail.password"]; s.HasValue || s.Source != "default" {
		t.Fatalf("cleared secret %+v", s)
	}
}

// AC-06 (D11, D20, P-BASE-04): an environment value locks its key; reads
// report it with source environment; invalid environment values stop the
// panel from starting; the retention reaches the database (D55).
// AC: SPEC-0008 AC-06
func TestSettingsEnvironmentLock(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	ctx := context.Background()
	master, err := keys.LoadMasterKey(p.KeyPath)
	if err != nil {
		t.Fatal(err)
	}
	env := map[string]string{"HALVO_ACTIVITY_RETENTION_DAYS": "45", "HALVO_MAIL_PASSWORD": planted, "HALVO_MAIL_ENCRYPTION": "tls"}
	rec := activity.NewRecorder(p.Clock)
	s, err := settings.New(p.Pool, p.Clock, master, func(k string) string { return env[k] }, rec)
	if err != nil {
		t.Fatal(err)
	}
	list, err := s.List(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range list {
		switch v.Key {
		case gensettings.ActivityRetentionDays:
			if v.Value != int64(45) || v.Source != settings.SourceEnvironment || !v.Locked {
				t.Fatalf("retention %+v", v)
			}
		case gensettings.MailPassword:
			if v.Value != nil || !v.HasValue || !v.Locked || v.Source != settings.SourceEnvironment {
				t.Fatalf("planted %+v", v)
			}
		case gensettings.MailHost:
			if v.Locked {
				t.Fatal("unset environment locked a key")
			}
		}
	}
	if got, err := s.Secret(ctx, nil, gensettings.MailPassword); err != nil || got.Reveal() != planted {
		t.Fatalf("secret %v", err)
	}
	_, err = s.Update(ctx, genactivity.Event{Actor: genactivity.Actor{Kind: genactivity.SystemActor}}, map[string]settings.Change{
		"activity.retention_days": {Value: float64(60)}, "mail.host": {Value: "smtp.example.test"},
	})
	var pe *problem.Error
	if !errors.As(err, &pe) || pe.Code != apierrors.SettingLocked || len(pe.Fields) != 1 || pe.Fields[0].Pointer != "/values/activity.retention_days" {
		t.Fatalf("locked update: %v", err)
	}
	if err := s.SyncEnvironment(ctx); err != nil {
		t.Fatal(err)
	}
	var stored string
	if err := p.Pool.QueryRow(ctx, `SELECT value::text FROM platform.settings WHERE key = 'activity.retention_days'`).Scan(&stored); err != nil || stored != "45" {
		t.Fatalf("synced %q %v", stored, err)
	}
	for name, bad := range map[string]map[string]string{
		"not int":      {"HALVO_ACTIVITY_RETENTION_DAYS": "ninety"},
		"out of range": {"HALVO_ACTIVITY_RETENTION_DAYS": "10"},
		"enum":         {"HALVO_MAIL_ENCRYPTION": "ssl"},
		"bool":         {"HALVO_ACTIVITY_SHOW_ADMIN_ON_SERVERS": "maybe"},
	} {
		if _, err := settings.New(p.Pool, p.Clock, master, func(k string) string { return bad[k] }, rec); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}
