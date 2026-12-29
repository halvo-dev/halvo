package settings_test

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	genactivity "github.com/halvo/halvo/gen/activity"
	apierrors "github.com/halvo/halvo/gen/errors"
	gensettings "github.com/halvo/halvo/gen/settings"
	"github.com/halvo/halvo/internal/panel/activity"
	"github.com/halvo/halvo/internal/panel/activity/activitytest"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/platform/keys"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/panel/settings"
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
