package settings_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	genactivity "github.com/halvo/halvo/gen/activity"
	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/gen/permissions"
	gensettings "github.com/halvo/halvo/gen/settings"
	"github.com/halvo/halvo/internal/panel/activity"
	"github.com/halvo/halvo/internal/panel/activity/activitytest"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/platform/keys"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/panel/settings"
	"github.com/halvo/halvo/internal/shared/ids"
)

var systemActor = genactivity.Event{Actor: genactivity.Actor{Kind: genactivity.SystemActor}}

// Every change of a captcha service and of an avatar provider records which
// outside service was turned off and which one was turned on, with the admin as
// the actor. Uploads leave nothing, so their switch records no such event.
//
// Task: TASK-0548 AC-01 AC-03
func TestIntegrationSwitchEvents(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	root := p.CreateUser("root", true)
	sudo := p.SudoLogin(root)
	recorded := func(name genactivity.Name) (services []string) {
		for _, e := range activitytest.Events(t, p.Pool, name) {
			services = append(services, e.Properties["integration"].(string))
		}
		return services
	}
	var on, off []string
	for _, step := range []struct {
		values  map[string]any
		on, off string
	}{
		{map[string]any{"auth.recaptcha.site_key": "site", "auth.recaptcha.secret_key": "secret", "app.name": "Renamed"}, "", ""},
		{map[string]any{"auth.captcha": "recaptcha"}, "recaptcha", ""},
		{map[string]any{"auth.captcha": "recaptcha"}, "", ""},
		{map[string]any{"auth.captcha": "turnstile"}, "turnstile", "recaptcha"},
		{map[string]any{"auth.captcha": "pow"}, "", "turnstile"},
		{map[string]any{"app.avatars.provider": "gravatar", "app.avatars.upload": true}, "gravatar", ""},
		{map[string]any{"app.avatars.provider": "uiavatars"}, "uiavatars", "gravatar"},
		{map[string]any{"app.avatars.provider": nil}, "", "uiavatars"},
		{map[string]any{"app.avatars.provider": "initials", "app.avatars.upload": false}, "", ""},
	} {
		if got := p.Do(paneltest.Request{Method: http.MethodPatch, Path: "/api/application/settings", Cookie: sudo, Body: map[string]any{"values": step.values}}); got.Status != http.StatusOK {
			t.Fatalf("%v: %d %s", step.values, got.Status, got.Body)
		}
		if step.on != "" {
			on = append(on, step.on)
		}
		if step.off != "" {
			off = append(off, step.off)
		}
		if gotOn, gotOff := recorded(genactivity.AdminIntegrationEnable), recorded(genactivity.AdminIntegrationDisable); !slices.Equal(gotOn, on) || !slices.Equal(gotOff, off) {
			t.Fatalf("after %v: turned on %v, off %v; want %v and %v", step.values, gotOn, gotOff, on, off)
		}
	}
	activitytest.AssertRecorded(t, p.Pool, genactivity.AdminIntegrationEnable, activitytest.Actor(genactivity.UserActor, root.ID))
	activitytest.AssertRecorded(t, p.Pool, genactivity.AdminIntegrationDisable, activitytest.Actor(genactivity.UserActor, root.ID))
}

// refusedKeys returns the pointers of an integration_not_configured refusal,
// or fails the test.
func refusedKeys(t *testing.T, err error) (pointers []string) {
	t.Helper()
	pe, ok := errors.AsType[*problem.Error](err)
	if !ok || pe.Code != apierrors.IntegrationNotConfigured {
		t.Fatalf("%v, want integration_not_configured", err)
	}
	for _, f := range pe.Fields {
		pointers = append(pointers, f.Pointer)
	}
	return pointers
}

// reCAPTCHA cannot be selected without both keys, and neither key can be
// cleared while it is selected: nobody could sign in with a password. A refused
// update changes nothing.
//
// Task: TASK-0548 AC-01
func TestRecaptchaNeedsItsKeys(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	ctx := context.Background()
	const siteKey, secretKey = "/values/auth.recaptcha.site_key", "/values/auth.recaptcha.secret_key" //nolint:gosec // names
	update := func(values map[string]any) error {
		changes := map[string]settings.Change{}
		for k, v := range values {
			changes[k] = settings.Change{Clear: v == nil, Value: v}
		}
		_, err := p.App.Settings.Update(ctx, systemActor, changes)
		return err
	}
	kind := func() string {
		t.Helper()
		v, err := p.App.Settings.String(ctx, nil, gensettings.AuthCaptcha)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	for _, c := range []struct {
		values  map[string]any
		missing []string
	}{
		{map[string]any{"auth.captcha": "recaptcha"}, []string{secretKey, siteKey}},
		{map[string]any{"auth.captcha": "recaptcha", "auth.recaptcha.site_key": "site"}, []string{secretKey}},
		{map[string]any{"auth.captcha": "recaptcha", "auth.recaptcha.site_key": "site", "auth.recaptcha.secret_key": ""}, []string{secretKey}},
		{map[string]any{"auth.captcha": "recaptcha", "auth.recaptcha.site_key": "", "auth.recaptcha.secret_key": "secret"}, []string{siteKey}},
	} {
		if got := refusedKeys(t, update(c.values)); !slices.Equal(got, c.missing) {
			t.Errorf("%v: refused for %v, want %v", c.values, got, c.missing)
		}
		if got := kind(); got != "off" {
			t.Fatalf("%v: auth.captcha = %s after a refusal", c.values, got)
		}
	}
	if err := update(map[string]any{"auth.captcha": "recaptcha", "auth.recaptcha.site_key": "site", "auth.recaptcha.secret_key": "secret"}); err != nil {
		t.Fatalf("with both keys: %v", err)
	}
	for _, values := range []map[string]any{{"auth.recaptcha.site_key": nil}, {"auth.recaptcha.site_key": ""}} {
		if got := refusedKeys(t, update(values)); !slices.Equal(got, []string{siteKey}) {
			t.Errorf("%v while selected: refused for %v", values, got)
		}
	}
	if got := refusedKeys(t, update(map[string]any{"auth.recaptcha.secret_key": nil})); !slices.Equal(got, []string{secretKey}) {
		t.Errorf("clearing the secret key while selected: refused for %v", got)
	}
	if v, err := p.App.Settings.Secret(ctx, nil, gensettings.AuthRecaptchaSecretKey); err != nil || v.Reveal() != "secret" || kind() != "recaptcha" {
		t.Errorf("a refusal changed the settings: %s, %v", kind(), err)
	}
	if err := update(map[string]any{"auth.captcha": nil, "auth.recaptcha.site_key": nil, "auth.recaptcha.secret_key": nil}); err != nil || kind() != "off" {
		t.Errorf("clearing the keys together with the kind: %v, auth.captcha = %s", err, kind())
	}
	if err := update(map[string]any{"auth.recaptcha.site_key": "site"}); err != nil {
		t.Errorf("a single key while off: %v", err)
	}
	if err := update(map[string]any{"auth.recaptcha.site_key": ""}); err != nil {
		t.Errorf("clearing a key while off: %v", err)
	}
}

// The environment can select reCAPTCHA before the keys are there; the admin
// then stores them one after the other.
//
// Task: TASK-0548 AC-01
func TestRecaptchaKeysOneAfterTheOther(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	ctx := context.Background()
	master, err := keys.LoadMasterKey(p.KeyPath)
	if err != nil {
		t.Fatal(err)
	}
	s, err := settings.New(p.Pool, p.Clock, master, func(name string) string {
		return map[string]string{"HALVO_AUTH_CAPTCHA": "recaptcha", "HALVO_APP_AVATARS_PROVIDER": "gravatar", "HALVO_APP_AVATARS_UPLOAD": "true"}[name]
	}, activity.NewRecorder(p.Clock))
	if err != nil {
		t.Fatal(err)
	}
	if v, err := s.Get(ctx, nil, gensettings.AppAvatarsProvider); err != nil || v.Value != "gravatar" || !v.Locked {
		t.Errorf("app.avatars.provider = %+v, %v; want gravatar from the environment", v, err)
	}
	for _, key := range []string{"auth.recaptcha.secret_key", "auth.recaptcha.site_key"} {
		if _, err := s.Update(ctx, systemActor, map[string]settings.Change{key: {Value: "value"}}); err != nil {
			t.Errorf("%s: %v", key, err)
		}
	}
	_, err = s.Update(ctx, systemActor, map[string]settings.Change{"auth.recaptcha.site_key": {Clear: true}})
	if got := refusedKeys(t, err); !slices.Equal(got, []string{"/values/auth.recaptcha.site_key"}) {
		t.Errorf("clearing a key: refused for %v", got)
	}
}

// One admin selects reCAPTCHA while another one clears its site key: the second
// update waits for the first one and is refused, so the panel never asks for a
// captcha that it cannot verify.
//
// Task: TASK-0548 AC-01
func TestRecaptchaSelectedWhileAKeyIsCleared(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	ctx := context.Background()
	s := p.App.Settings
	if _, err := s.Update(ctx, systemActor, map[string]settings.Change{"auth.recaptcha.site_key": {Value: "site"}, "auth.recaptcha.secret_key": {Value: "secret"}}); err != nil {
		t.Fatal(err)
	}
	written, waiting := make(chan struct{}), make(chan struct{})
	s.SetChangeHook(func(_ context.Context, _ pgx.Tx, changed []string) error {
		if slices.Contains(changed, "auth.captcha") {
			close(written)
			<-waiting
		}
		return nil
	})
	selected := make(chan error, 1)
	go func() {
		_, err := s.Update(ctx, systemActor, map[string]settings.Change{"auth.captcha": {Value: "recaptcha"}})
		selected <- err
	}()
	<-written
	cleared := make(chan error, 1)
	go func() {
		_, err := s.Update(ctx, systemActor, map[string]settings.Change{"auth.recaptcha.site_key": {Clear: true}})
		cleared <- err
	}()
	paneltest.Eventually(t, 10*time.Second, "the second update waits or ends", func() bool {
		var n int
		if err := p.Pool.QueryRow(ctx, "SELECT count(*) FROM pg_stat_activity WHERE datname = current_database() AND wait_event_type = 'Lock'").Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n > 0 || len(cleared) > 0
	})
	close(waiting)
	if err := <-selected; err != nil {
		t.Fatalf("selecting reCAPTCHA: %v", err)
	}
	refusedKeys(t, <-cleared)
}

// The integrations are off on a new panel and have no address. Only a root
// admin with a sudo ticket switches them, not without an address, and every
// switch is recorded next to the update of the settings.
//
// Task: TASK-0543 AC-01
// Task: TASK-0543 AC-03
func TestIntegrationSettings(t *testing.T) {
	const pasteToken = "planted-paste-token"
	p := paneltest.New(t, paneltest.Options{})
	root := p.CreateUser("root", true)
	sudo := p.SudoLogin(root)
	patch := func(cookie string, values map[string]any) paneltest.Response {
		t.Helper()
		return p.Do(paneltest.Request{Method: http.MethodPatch, Path: "/api/application/settings", Cookie: cookie, Body: map[string]any{"values": values}})
	}
	list := func() map[string]listedSetting {
		t.Helper()
		return byKey(t, p.Do(paneltest.Request{Method: http.MethodGet, Path: "/api/application/settings", Cookie: sudo}))
	}
	policy := func() string {
		t.Helper()
		return p.Do(paneltest.Request{Method: http.MethodGet, Path: "/login"}).Header.Get("Content-Security-Policy")
	}
	fresh := policy()
	for key, want := range map[string]any{
		"integrations.paste.enabled": false, "integrations.paste.url": "", "integrations.paste.allow_private_network": false,
		"integrations.telemetry.enabled": false, "integrations.telemetry.url": "", "integrations.telemetry.allow_private_network": false,
	} {
		if s, ok := list()[key]; !ok || s.Value != want || s.Source != "default" {
			t.Errorf("%s on a new panel: %+v", key, s)
		}
	}

	// events counts the switches since the last call.
	last := activitytest.LastID(t, p.Pool)
	events := func(what string, on, off []string) {
		t.Helper()
		for name, want := range map[genactivity.Name][]string{genactivity.AdminIntegrationEnable: on, genactivity.AdminIntegrationDisable: off} {
			var got []string
			for _, e := range activitytest.Events(t, p.Pool, name) {
				if e.ID > last {
					got = append(got, e.Properties["integration"].(string))
				}
			}
			if !slices.Equal(got, want) {
				t.Errorf("%s: %s for %v, want %v", what, name, got, want)
			}
		}
		last = activitytest.LastID(t, p.Pool)
	}
	ok := func(what string, values map[string]any, on, off []string) {
		t.Helper()
		if res := patch(sudo, values); res.Status != http.StatusOK || strings.Contains(string(res.Body), pasteToken) {
			t.Errorf("%s: %d %s", what, res.Status, res.Body)
		}
		events(what, on, off)
	}
	refused := func(what string, res paneltest.Response, status int, code apierrors.Code, pointers ...string) {
		t.Helper()
		var body struct {
			Errors []problem.FieldError `json:"errors"`
		}
		_ = json.Unmarshal(res.Body, &body)
		var got []string
		for _, f := range body.Errors {
			got = append(got, f.Pointer)
		}
		if res.Status != status || res.Code() != string(code) || !slices.Equal(got, pointers) {
			t.Errorf("%s: %d %s, want %d %s at %v", what, res.Status, res.Body, status, code, pointers)
		}
		events(what, nil, nil)
	}
	const pasteURL = "/values/integrations.paste.url"
	on := map[string]any{"integrations.paste.enabled": true, "integrations.paste.url": "https://paste.example.com/new", "integrations.paste.token": pasteToken}

	holder := p.CreateUser("holder", false)
	role := ids.New(ids.Role)
	for _, q := range []struct {
		sql  string
		args []any
	}{
		{`INSERT INTO authz.roles (id, name, permissions, created_at, updated_at) VALUES ($1, 'settings', $2, now(), now())`, []any{role, []permissions.Permission{permissions.AdminSettingsManage}}},
		{`INSERT INTO authz.user_roles (user_id, role_id, created_at) VALUES ($1, $2, now())`, []any{holder.ID, role}},
	} {
		if _, err := p.Pool.Exec(t.Context(), q.sql, q.args...); err != nil {
			t.Fatal(err)
		}
	}
	refused("without sudo", patch(p.Login(root), on), http.StatusForbidden, apierrors.SudoRequired)
	refused("a role holder", patch(p.SudoLogin(holder), on), http.StatusForbidden, apierrors.RootSessionRequired)
	refused("no address", patch(sudo, map[string]any{"integrations.paste.enabled": true, "app.name": "Renamed"}), http.StatusUnprocessableEntity, apierrors.IntegrationNotConfigured, pasteURL)
	refused("an http address", patch(sudo, map[string]any{"integrations.paste.url": "http://paste.example.com"}), http.StatusUnprocessableEntity, apierrors.SettingInvalid, pasteURL)
	if l := list(); l["integrations.paste.enabled"].Value != false || l["app.name"].Value == "Renamed" {
		t.Error("a refused update changed the settings")
	}

	ok("the address alone", map[string]any{"integrations.paste.url": "https://paste.example.com/new"}, nil, nil)
	ok("on", on, []string{"paste"}, nil)
	ok("on again", on, nil, nil)
	ok("another setting", map[string]any{"app.name": "Panel"}, nil, nil)
	refused("no address while on", patch(sudo, map[string]any{"integrations.paste.url": nil}), http.StatusUnprocessableEntity, apierrors.IntegrationNotConfigured, pasteURL)
	refused("an empty address while on", patch(sudo, map[string]any{"integrations.paste.url": ""}), http.StatusUnprocessableEntity, apierrors.IntegrationNotConfigured, pasteURL)
	if got := policy(); got != fresh || strings.Contains(got, "paste.example.com") {
		t.Errorf("the content security policy while on: %q, want %q", got, fresh)
	}
	ok("off by null, with the address", map[string]any{"integrations.paste.enabled": nil, "integrations.paste.url": nil}, nil, []string{"paste"})
	ok("off again", map[string]any{"integrations.paste.enabled": false}, nil, nil)
	ok("Turnstile", map[string]any{"auth.captcha": "turnstile"}, []string{"turnstile"}, nil)
	ok("another captcha", map[string]any{"auth.captcha": "pow"}, nil, []string{"turnstile"})

	activitytest.AssertRecorded(t, p.Pool, genactivity.AdminIntegrationEnable, activitytest.Actor(genactivity.UserActor, root.ID), activitytest.Props(map[string]any{"integration": "paste"}))
	activitytest.AssertRecorded(t, p.Pool, genactivity.AdminIntegrationDisable, activitytest.Actor(genactivity.UserActor, root.ID), activitytest.Props(map[string]any{"integration": "paste"}))
	for _, name := range []genactivity.Name{genactivity.AdminSettingsUpdate, genactivity.AdminIntegrationEnable} {
		for _, e := range activitytest.Events(t, p.Pool, name) {
			if strings.Contains(e.Raw, "planted") || strings.Contains(e.Raw, "example.com") {
				t.Errorf("%s holds a value: %s", name, e.Raw)
			}
		}
	}
	if strings.Contains(p.Logs.String(), pasteToken) {
		t.Error("the log holds the token")
	}
}

// The address of telemetry stays while telemetry is on.
//
// Task: TASK-0543 AC-03
func TestTelemetryAddressWhileOn(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	root := p.CreateUser("root", true)
	sudo := p.SudoLogin(root)
	patch := func(value any) paneltest.Response {
		return p.Do(paneltest.Request{Method: http.MethodPatch, Path: "/api/application/settings", Cookie: sudo, Body: map[string]any{"values": map[string]any{"integrations.telemetry.url": value}}})
	}
	if res := patch("https://telemetry.example.com"); res.Status != http.StatusOK {
		t.Fatalf("the address: %d %s", res.Status, res.Body)
	}
	preview, err := p.App.Telemetry.Preview(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if err := p.App.Telemetry.Enable(t.Context(), paneltest.Subject(root), preview.Sha256); err != nil {
		t.Fatal(err)
	}
	if res := patch(nil); res.Status != http.StatusUnprocessableEntity || res.Code() != string(apierrors.IntegrationNotConfigured) {
		t.Errorf("no address while on: %d %s", res.Status, res.Body)
	}
	if res := patch("https://other.example.com"); res.Status != http.StatusOK {
		t.Errorf("another address while on: %d %s", res.Status, res.Body)
	}
	if err := p.App.Telemetry.Disable(t.Context(), paneltest.Subject(root)); err != nil {
		t.Fatal(err)
	}
	if res := patch(nil); res.Status != http.StatusOK {
		t.Errorf("no address after disable: %d %s", res.Status, res.Body)
	}
}
