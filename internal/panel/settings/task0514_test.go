package settings_test

import (
	"context"
	"strings"
	"testing"

	gensettings "github.com/halvo/halvo/gen/settings"
	"github.com/halvo/halvo/internal/panel/activity"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/platform/keys"
	"github.com/halvo/halvo/internal/panel/settings"
)

// The panel does not start with an environment value that it cannot act on: with
// reCAPTCHA as the captcha kind nobody could sign in with a password. The error
// names the variable and never a value.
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
	for _, kind := range []string{"off", "pow", "turnstile"} {
		if err := start("HALVO_AUTH_CAPTCHA", kind); err != nil {
			t.Errorf("HALVO_AUTH_CAPTCHA=%s: %v", kind, err)
		}
	}
}

// After an update is rolled back, the database may hold values of the newer
// version. They read as the default, as in a version that does not know them.
//
// Task: TASK-0514 AC-03
func TestTASK0514StoredValuesReadAsTheDefault(t *testing.T) {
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
		gensettings.AuthCaptcha:        {Value: "off", Source: settings.SourceDefault},
		gensettings.AppAvatarsProvider: {Value: "initials", Source: settings.SourceDefault},
		gensettings.AppAvatarsUpload:   {Value: false, Source: settings.SourceDefault},
		gensettings.AppUnits:           {Value: "decimal", Source: settings.SourceDatabase},
	}
	for _, v := range list {
		if w, ok := want[v.Key]; ok && (v.Value != w.Value || v.Source != w.Source) {
			t.Errorf("%s = %v from %s, want %v from %s", v.Key, v.Value, v.Source, w.Value, w.Source)
		}
	}
}
