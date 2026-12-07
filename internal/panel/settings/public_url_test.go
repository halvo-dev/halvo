package settings_test

import (
	"context"
	"errors"
	"net/url"
	"testing"

	apierrors "github.com/halvo/halvo/gen/errors"
	gensettings "github.com/halvo/halvo/gen/settings"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/platform/config"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/panel/settings"
	"github.com/halvo/halvo/internal/shared/secret"
)

// TASK-0189 AC-01: HTTPS origins only, no URL credentials, paths or tokens;
// the effective environment lock wins over an existing database value.
func TestPublicURLValidationAndEnvironmentLock(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	s := p.App.Settings
	for _, raw := range []string{"", "http://panel.example.com", "https://panel.example.com/path", "https://user@panel.example.com", "https://panel.example.com?", "https://panel.example.com#", "https://panel.example.com:0", "https://panel.example.com:65536", "https://panel.example.com:", "https://-bad.example.com", "https://[fe80::1%25en0]", "https://panel.example.com\n"} {
		t.Run(raw, func(t *testing.T) {
			if err := s.Validate(map[string]settings.Change{"app.public_url": {Value: raw}}); err == nil {
				t.Fatalf("accepted invalid origin %q", raw)
			}
		})
	}
	for _, raw := range []string{"https://panel.example.com", "https://panel.example.com:8443", "https://192.0.2.10", "https://[2001:db8::1]"} {
		if err := s.Validate(map[string]settings.Change{"app.public_url": {Value: raw}}); err != nil {
			t.Fatalf("refused %q: %v", raw, err)
		}
	}
	if err := s.Validate(map[string]settings.Change{"app.public_url": {Clear: true}}); err == nil {
		t.Fatal("clearing the required origin was accepted")
	}
	locked, err := settings.New(p.Pool, p.Clock, secret.Secret{}, func(k string) string {
		if k == config.EnvPublicURL {
			return "https://locked.example.com"
		}
		return ""
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	v, err := locked.Get(ctx, nil, gensettings.AppPublicUrl)
	if err != nil || !v.Locked || v.Source != settings.SourceEnvironment || v.Value != "https://locked.example.com" {
		t.Fatalf("environment lock: %+v, %v", v, err)
	}
	for _, change := range []settings.Change{{Value: "https://other.example.com"}, {Clear: true}} {
		var p *problem.Error
		if err := locked.Validate(map[string]settings.Change{"app.public_url": change}); !errors.As(err, &p) || p.Code != apierrors.SettingLocked {
			t.Fatalf("locked update = %v", err)
		}
	}
}

// TASK-0189 AC-02: later starts and installer reruns cannot overwrite the
// wizard/admin value; the installer seed does not lock the field.
func TestPublicURLInitialValueIsPersistedOnce(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	ctx := context.Background()
	initial, _ := url.Parse("https://192.0.2.10")
	if err := p.App.Settings.InitializePublicURL(ctx, initial, false); err != nil {
		t.Fatal(err)
	}
	v, err := p.App.Settings.Get(ctx, nil, gensettings.AppPublicUrl)
	if err != nil || v.Value != initial.String() || v.Locked || v.Source != settings.SourceDatabase {
		t.Fatalf("initial value: %+v, %v", v, err)
	}
	other, _ := url.Parse("https://different.example.com")
	if err := p.App.Settings.InitializePublicURL(ctx, other, false); err != nil {
		t.Fatal(err)
	}
	// Seeding is distinct from publishing an accepted runtime transition.
	got, err := p.App.Settings.RequestedPublicURL(ctx, nil, other, false)
	if err != nil || got.String() != initial.String() {
		t.Fatalf("seed replaced the database value: %v, %v", got, err)
	}
}
