package httpapi_test

import (
	"bytes"
	"context"
	"net/http"
	"slices"
	"strings"
	"testing"

	genactivity "github.com/halvo/halvo/gen/activity"
	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/settings"
)

// The avatar settings and the keys of reCAPTCHA are root-only: a change needs a
// human root session with sudo, an application key of the root admin is refused.
// The secret key is never read back.
//
// Task: TASK-0548 AC-01 AC-03, TASK-0514 AC-05
func TestTASK0548SettingsAreRootOnly(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	root := p.CreateUser("root", true)
	cookie, sudo := p.Login(root), p.SudoLogin(root)
	patch := func(cookie string, headers map[string]string, values map[string]any) paneltest.Response {
		return p.Do(paneltest.Request{Method: http.MethodPatch, Path: "/api/application/settings", Cookie: cookie, Headers: headers, Body: map[string]any{"values": values}})
	}
	_, key := applicationKey(t, p, root, permissions.AdminSettingsManage)
	const secretValue = "planted-recaptcha-secret"
	values := map[string]any{"app.avatars.provider": "gravatar", "app.avatars.upload": true, "auth.recaptcha.secret_key": secretValue, "auth.recaptcha.site_key": "site-key"}
	for name, value := range values {
		if got := patch(cookie, nil, map[string]any{name: value}); got.Status != http.StatusForbidden || got.Code() != string(apierrors.SudoRequired) {
			t.Errorf("%s without sudo: %d %s, want sudo_required", name, got.Status, got.Body)
		}
		if got := patch("", key, map[string]any{name: value}); got.Status != http.StatusForbidden || got.Code() != string(apierrors.RootSessionRequired) {
			t.Errorf("%s with an API key: %d %s, want root_session_required", name, got.Status, got.Body)
		}
	}
	if got := patch(sudo, nil, map[string]any{"auth.captcha": "recaptcha"}); got.Status != http.StatusUnprocessableEntity || got.Code() != string(apierrors.IntegrationNotConfigured) {
		t.Errorf("reCAPTCHA without its keys: %d %s, want integration_not_configured", got.Status, got.Body)
	}
	values["auth.captcha"] = "recaptcha"
	got := patch(sudo, nil, values)
	if got.Status != http.StatusOK || bytes.Contains(got.Body, []byte(secretValue)) || strings.Contains(p.Logs.String(), secretValue) {
		t.Fatalf("all settings: %d %s, want 200 without the secret key, in the log neither", got.Status, got.Body)
	}
	var list struct {
		Data []struct {
			Key    string `json:"key"`
			Value  any    `json:"value"`
			Source string `json:"source"`
		} `json:"data"`
	}
	got.JSON(t, &list)
	want := map[string]any{"app.avatars.provider": "gravatar", "app.avatars.upload": true, "auth.captcha": "recaptcha", "auth.recaptcha.secret_key": nil, "auth.recaptcha.site_key": "site-key"}
	for _, s := range list.Data {
		if v, ok := want[s.Key]; ok && (s.Value != v || s.Source != "database") {
			t.Errorf("%s = %v from %s, want %v from database", s.Key, s.Value, s.Source, v)
		}
		delete(want, s.Key)
	}
	if len(want) != 0 {
		t.Errorf("settings not listed: %v", want)
	}
}

// What a newer version stored can be cleared after a rollback, so that no
// secret stays behind that nobody can remove. That includes the integrations
// of TASK-0512, whose values are still refused; only their telemetry switch is
// refused with null too.
//
// Task: TASK-0514 AC-03 AC-05
func TestTASK0514LeftoversCanBeCleared(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	root := p.CreateUser("root", true)
	cookie, sudo := p.Login(root), p.SudoLogin(root)
	leftovers := map[string]any{
		"app.avatars.provider": "gravatar", "app.avatars.upload": true, "auth.captcha": "recaptcha", "auth.recaptcha.secret_key": "planted-recaptcha-secret",
		"auth.recaptcha.site_key": "site-key", "integrations.paste.token": "planted-paste-token", "integrations.paste.url": "https://paste.example.com",
	}
	changes, cleared := map[string]settings.Change{}, map[string]any{}
	for key, value := range leftovers {
		changes[key], cleared[key] = settings.Change{Value: value}, nil
	}
	if _, err := p.App.Settings.Update(context.Background(), genactivity.Event{Actor: genactivity.Actor{Kind: genactivity.SystemActor}}, changes); err != nil {
		t.Fatal(err)
	}
	stored := func() (n int) {
		t.Helper()
		if err := p.Pool.QueryRow(context.Background(), `SELECT count(*) FROM platform.settings WHERE key LIKE 'app.avatars.%' OR key LIKE 'auth.%captcha%' OR key LIKE 'integrations.%'`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if n := stored(); n != len(leftovers) {
		t.Fatalf("%d rows stored, want %d", n, len(leftovers))
	}
	patch := func(cookie string, values map[string]any) paneltest.Response {
		return p.Do(paneltest.Request{Method: http.MethodPatch, Path: "/api/application/settings", Cookie: cookie, Body: map[string]any{"values": values}})
	}
	if got := patch(cookie, cleared); got.Status != http.StatusForbidden || got.Code() != string(apierrors.SudoRequired) {
		t.Errorf("clearing without sudo: %d %s, want sudo_required", got.Status, got.Body)
	}
	if got := patch(sudo, map[string]any{"integrations.telemetry.enabled": nil}); !refusesField(got, "/values/integrations.telemetry.enabled") {
		t.Errorf("clearing the telemetry switch: %d %s, want 422", got.Status, got.Body)
	}
	got := patch(sudo, cleared)
	if n := stored(); got.Status != http.StatusOK || n != 0 {
		t.Fatalf("clearing: %d %s, %d rows left; want 200 and none", got.Status, got.Body, n)
	}
	var list struct {
		Data []struct {
			Key      string `json:"key"`
			HasValue bool   `json:"has_value"`
			Source   string `json:"source"`
		} `json:"data"`
	}
	got.JSON(t, &list)
	for _, s := range list.Data {
		if _, leftover := leftovers[s.Key]; leftover && s.Source != "default" {
			t.Errorf("%s after clearing: source %s", s.Key, s.Source)
		}
		if s.Key == "auth.recaptcha.secret_key" && s.HasValue {
			t.Error("the secret key still has a value")
		}
	}
}

// The new provider kinds are stored disabled (TASK-0547), so no login page
// offers them.
//
// Task: TASK-0514 AC-03, TASK-0547 AC-01
func TestTASK0514Kinds(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	root := p.CreateUser("root", true)
	sudo := p.SudoLogin(root)
	const providers = "/api/application/identity-providers"
	create := func(kind string) paneltest.Response {
		return p.Do(paneltest.Request{Method: http.MethodPost, Path: providers, Cookie: sudo, Body: map[string]any{"kind": kind, "name": "Provider", "client_id": "client", "client_secret": "planted-client-secret"}})
	}
	kinds := []string{"facebook", "x", "bitbucket"}
	for _, kind := range kinds {
		got := create(kind)
		if got.Status != http.StatusCreated {
			t.Errorf("%s: %d %s, want 201", kind, got.Status, got.Body)
		}
		if bytes.Contains(got.Body, []byte("planted-client-secret")) {
			t.Errorf("%s: the answer repeats the client secret", kind)
		}
	}
	type provider struct {
		Kind    string `json:"kind"`
		Enabled bool   `json:"enabled"`
	}
	var stored struct {
		Data []provider `json:"data"`
	}
	list := p.Do(paneltest.Request{Method: http.MethodGet, Path: providers, Cookie: sudo})
	list.JSON(t, &stored)
	if len(stored.Data) != len(kinds) || slices.ContainsFunc(stored.Data, func(s provider) bool { return s.Enabled || !slices.Contains(kinds, s.Kind) }) {
		t.Errorf("stored providers: %+v, want the three kinds, disabled", stored.Data)
	}
	if bytes.Contains(list.Body, []byte("planted-client-secret")) {
		t.Error("the list shows a client secret")
	}
	if got := create("github"); got.Status != http.StatusCreated {
		t.Errorf("github: %d %s, want 201", got.Status, got.Body)
	}
}
