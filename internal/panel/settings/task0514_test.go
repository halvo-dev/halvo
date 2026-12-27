package settings_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	genactivity "github.com/halvo/halvo/gen/activity"
	gensettings "github.com/halvo/halvo/gen/settings"
	"github.com/halvo/halvo/internal/panel/activity"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/platform/config"
	"github.com/halvo/halvo/internal/panel/platform/keys"
	"github.com/halvo/halvo/internal/panel/settings"
)

// The panel does not start with an environment value that it cannot act on: with
// reCAPTCHA as the captcha kind nobody could sign in with a password. The error
// names the variable that is set, for a secret from a file its _FILE form, and
// never a value.
//
// Task: TASK-0514 AC-03 AC-05
func TestTASK0514EnvironmentIsRefused(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	master, err := keys.LoadMasterKey(p.KeyPath)
	if err != nil {
		t.Fatal(err)
	}
	rec := activity.NewRecorder(p.Clock)
	start := func(variable, value string) error {
		_, err := settings.New(p.Pool, p.Clock, master, func(name string) string {
			if name == variable {
				return value
			}
			return ""
		}, rec)
		return err
	}
	for variable, value := range map[string]string{
		"HALVO_AUTH_CAPTCHA":              "recaptcha",
		"HALVO_AUTH_RECAPTCHA_SITE_KEY":   "planted-site-key",
		"HALVO_AUTH_RECAPTCHA_SECRET_KEY": "planted-secret-key",
		"HALVO_APP_AVATARS_PROVIDER":      "gravatar",
		"HALVO_APP_AVATARS_UPLOAD":        "true",
	} {
		err := start(variable, value)
		if err == nil || !strings.Contains(err.Error(), variable+": this version of Halvo cannot use") {
			t.Errorf("%s: %v, want an error that names the variable", variable, err)
		} else if strings.Contains(err.Error(), "planted") {
			t.Errorf("%s: the error repeats the value", variable)
		}
	}
	file := filepath.Join(t.TempDir(), "recaptcha")
	if err := os.WriteFile(file, []byte("planted-secret-key\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	const fromFile = "HALVO_AUTH_RECAPTCHA_SECRET_KEY_FILE"
	env, err := config.ResolveSecretFiles(func(name string) string { return map[string]string{fromFile: file}[name] })
	if err != nil {
		t.Fatal(err)
	}
	if _, err := settings.New(p.Pool, p.Clock, master, settings.Env(env), rec); err == nil || !strings.Contains(err.Error(), fromFile+": this version of Halvo cannot use") {
		t.Errorf("%s: %v, want an error that names the variable", fromFile, err)
	} else if strings.Contains(err.Error(), "planted") {
		t.Errorf("%s: the error repeats the value", fromFile)
	}
	for _, kind := range []string{"off", "pow", "turnstile"} {
		if err := start("HALVO_AUTH_CAPTCHA", kind); err != nil {
			t.Errorf("HALVO_AUTH_CAPTCHA=%s: %v", kind, err)
		}
	}
}

// After an update is rolled back, the database may hold values of the newer
// version. They read as the default, as in a version that does not know them,
// but the captcha kind reads as pow: a login that needed a captcha before the
// rollback still needs one, and pow needs no key and no third party.
//
// Task: TASK-0514 AC-03
func TestTASK0514StoredValuesOfANewerVersion(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	ctx := context.Background()
	master, err := keys.LoadMasterKey(p.KeyPath)
	if err != nil {
		t.Fatal(err)
	}
	s, err := settings.New(p.Pool, p.Clock, master, nil, activity.NewRecorder(p.Clock))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.Pool.Exec(ctx, `INSERT INTO platform.settings (key, value, updated_at)
		VALUES ('auth.captcha', '"recaptcha"', now()), ('app.avatars.provider', '"gravatar"', now()), ('app.avatars.upload', 'true', now()), ('app.units', '"decimal"', now())`); err != nil {
		t.Fatal(err)
	}
	list, err := s.List(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	want := map[gensettings.Key]settings.Value{
		gensettings.AuthCaptcha:        {Value: "pow", Source: settings.SourceDatabase, Replaced: true},
		gensettings.AppAvatarsProvider: {Value: "initials", Source: settings.SourceDefault},
		gensettings.AppAvatarsUpload:   {Value: false, Source: settings.SourceDefault},
		gensettings.AppUnits:           {Value: "decimal", Source: settings.SourceDatabase},
	}
	for _, v := range list {
		if w, ok := want[v.Key]; ok && (v.Value != w.Value || v.Source != w.Source || v.Replaced != w.Replaced) {
			t.Errorf("%s = %v from %s (replaced %t), want %v from %s (replaced %t)", v.Key, v.Value, v.Source, v.Replaced, w.Value, w.Source, w.Replaced)
		}
	}

	// The environment still wins.
	locked, err := settings.New(p.Pool, p.Clock, master, func(name string) string { return map[string]string{"HALVO_AUTH_CAPTCHA": "off"}[name] }, nil)
	if err != nil {
		t.Fatal(err)
	}
	if v, err := locked.Get(ctx, nil, gensettings.AuthCaptcha); err != nil || v.Value != "off" || v.Replaced {
		t.Errorf("auth.captcha with HALVO_AUTH_CAPTCHA=off = %+v, %v", v, err)
	}

	// Choosing pow stores it although it already reads as pow: otherwise the
	// next update would bring reCAPTCHA back.
	if _, err := s.Update(ctx, genactivity.Event{Actor: genactivity.Actor{Kind: genactivity.SystemActor}}, map[string]settings.Change{"auth.captcha": {Value: "pow"}}); err != nil {
		t.Fatal(err)
	}
	var stored string
	if err := p.Pool.QueryRow(ctx, `SELECT value #>> '{}' FROM platform.settings WHERE key = 'auth.captcha'`).Scan(&stored); err != nil || stored != "pow" {
		t.Errorf("stored auth.captcha = %q, %v; want pow", stored, err)
	}
	if v, err := s.Get(ctx, nil, gensettings.AuthCaptcha); err != nil || v.Value != "pow" || v.Replaced {
		t.Errorf("auth.captcha after the update = %+v, %v", v, err)
	}
}
