package settings_test

import (
	"context"
	"net/url"
	"strings"
	"testing"

	"github.com/halvo/halvo/gen/activity"
	gensettings "github.com/halvo/halvo/gen/settings"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/settings"
)

// Review R3, promoted from the overlay reproduction; D58.
func TestReviewPublicURLRejectsNumericAliases(t *testing.T) {
	s := &settings.Service{}
	for _, raw := range []string{"https://2130706433", "https://0177.0.0.1", "https://0x7f000001", "https://127.1", "https://127.0.0.1.", "https://0x7f.1", "https://[::ffff:127.0.0.1]", "https://panel.example.com."} {
		t.Run(raw, func(t *testing.T) {
			if err := s.Validate(map[string]settings.Change{"app.public_url": {Value: raw}}); err == nil {
				t.Fatalf("accepted browser-ambiguous origin %q", raw)
			}
		})
	}
}

// Review R4, promoted from the overlay reproduction; all consumers must
// receive the browser's serialization, and the stored setting must match.
func TestReviewPublicURLCanonicalBrowserOrigin(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	for _, tc := range []struct{ raw, want string }{
		{"https://Panel.Example.com:443/", "https://panel.example.com"},
		{"https://BÜCHER.example:443", "https://xn--bcher-kva.example"},
		{"https://XN--BCHER-KVA.example:8443/", "https://xn--bcher-kva.example:8443"},
		{"https://[2001:0DB8:0:0:0:0:0:1]:443/", "https://[2001:db8::1]"},
	} {
		t.Run(tc.raw, func(t *testing.T) {
			if _, err := p.App.Settings.Update(context.Background(), activity.Event{Actor: activity.Actor{Kind: activity.SystemActor}}, map[string]settings.Change{"app.public_url": {Value: tc.raw}}); err != nil {
				t.Fatal(err)
			}
			u, err := url.Parse(tc.want)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.HasPrefix(u.Host, "[") {
				if id, origin, ok := p.App.Auth.PasskeyRP(); !ok || id != u.Hostname() || origin != tc.want {
					t.Fatalf("RP differs from browser origin: %q %q %v", id, origin, ok)
				}
			}
			if got := p.App.Infra.PanelOrigin(); got != tc.want {
				t.Errorf("node receives %q; browser sends %q", got, tc.want)
			}
			if got, err := p.App.Settings.String(context.Background(), nil, gensettings.AppPublicUrl); err != nil || got != tc.want {
				t.Errorf("stored origin = %q, %v; want %q", got, err, tc.want)
			}
		})
	}
}
