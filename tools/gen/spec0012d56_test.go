package main

import (
	"regexp"
	"slices"
	"testing"

	"github.com/halvo/halvo/gen/settings"
)

// D56 adds one public origin after the earlier settings freezes. Existing
// settings retain their frozen definitions; their tests add this delta.
const spec0012D56SettingCount = 1

var spec0012D56Settings = []settings.Key{settings.AppPublicUrl}

// TASK-0189 AC-01: catalog and API agree on the additive trust setting.
func TestSPEC0012D56Settings(t *testing.T) {
	if len(spec0012D56Settings) != spec0012D56SettingCount {
		t.Fatal("D56 adds exactly one setting")
	}
	d, ok := settings.Describe(spec0012D56Settings[0])
	if !ok || string(d.Key) != "app.public_url" || d.Type != "string" || d.Default != "" ||
		d.Env != "HALVO_PUBLIC_URL" || d.MaxLen != 255 || d.Secret || !d.RootOnly {
		t.Fatalf("D56 public URL metadata: %+v", d)
	}
	schemas := lookup(lookup(loadPanel(t, "contracts/openapi/panel.yaml"), "components"), "schemas")
	values := lookup(lookup(lookup(schemas, "SettingsUpdate"), "properties"), "values")
	p := lookup(lookup(values, "properties"), "app.public_url")
	if p == nil {
		t.Fatal("SettingsUpdate must include app.public_url")
	}
	if lookup(p, "type").Value != "string" || lookup(p, "minLength").Value != "1" || lookup(p, "maxLength").Value != "255" {
		t.Fatal("public URL must be a non-empty bounded string, without a null/clear branch")
	}
	pattern := regexp.MustCompile(lookup(p, "pattern").Value)
	for raw, want := range map[string]bool{
		"https://panel.example.com":         true,
		"https://panel.example.com:8443":    true,
		"https://[2001:db8::1]:8443":        true,
		"":                                  false,
		"http://panel.example.com":          false,
		"https://user@panel.example.com":    false,
		"https://panel.example.com/path":    false,
		"https://panel.example.com?token=x": false,
		"https://panel.example.com#token=x": false,
		"https://panel.example.com\x00evil": false,
		"https://panel.example.com\n":       false,
	} {
		if pattern.MatchString(raw) != want {
			t.Errorf("public URL pattern for %q: want %v", raw, want)
		}
	}
	key := lookup(lookup(lookup(schemas, "PublicSetting"), "properties"), "key")
	if !slices.Contains(names(lookup(key, "enum")), "app.public_url") {
		t.Fatal("PublicSetting.key must include app.public_url")
	}
}
