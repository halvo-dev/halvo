package app_test

import (
	"slices"
	"strings"
	"testing"

	gensettings "github.com/halvo/halvo/gen/settings"
	"github.com/halvo/halvo/internal/panel/paneltest"
)

// The environment can select reCAPTCHA without its keys, which an update of the
// settings refuses. The panel starts, because an admin can still set the keys,
// and its log names the missing ones.
//
// Task: TASK-0548 AC-01
func TestWarnsAboutRecaptchaWithoutKeys(t *testing.T) {
	const (
		site, secretKey = gensettings.AuthRecaptchaSiteKey, gensettings.AuthRecaptchaSecretKey
		warning         = "reCAPTCHA is selected without its keys"
	)
	for name, c := range map[string]struct {
		env     map[string]string
		missing []gensettings.Key
	}{
		"no key":        {map[string]string{"HALVO_AUTH_CAPTCHA": "recaptcha"}, []gensettings.Key{site, secretKey}},
		"site key only": {map[string]string{"HALVO_AUTH_CAPTCHA": "recaptcha", "HALVO_AUTH_RECAPTCHA_SITE_KEY": "site"}, []gensettings.Key{secretKey}},
		"both keys": {map[string]string{"HALVO_AUTH_CAPTCHA": "recaptcha", "HALVO_AUTH_RECAPTCHA_SITE_KEY": "site",
			"HALVO_AUTH_RECAPTCHA_SECRET_KEY": "planted-secret"}, nil},
		"another kind": {map[string]string{"HALVO_AUTH_CAPTCHA": "pow"}, nil},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			p := paneltest.New(t, paneltest.Options{Env: func(name string) string { return c.env[name] }})
			logged := p.Logs.String()
			if got, want := strings.Contains(logged, warning), len(c.missing) > 0; got != want {
				t.Fatalf("the log has the warning: %v, want %v", got, want)
			}
			for _, key := range []gensettings.Key{site, secretKey} {
				if got, want := strings.Contains(logged, string(key)), slices.Contains(c.missing, key); got != want {
					t.Errorf("the log names %s: %v, want %v", key, got, want)
				}
			}
			if strings.Contains(logged, "planted-secret") {
				t.Error("the log has the secret key")
			}
		})
	}
}
