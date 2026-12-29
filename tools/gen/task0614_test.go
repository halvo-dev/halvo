package main

import (
	"regexp"
	"slices"
	"strings"
	"testing"

	"go.yaml.in/yaml/v4"

	"github.com/halvo/halvo/gen/settings"
)

// task0614SettingCount are compat.cors_origins, compat.enabled and
// compat.websocket.enabled (SPEC-0016 D37).
const task0614SettingCount = 3

// SPEC-0016 D5: the format and the identifier of an API key. Both are
// additive: a client that knows neither creates and reads native keys as
// before.
//
// Task: TASK-0614 AC-01
func TestTASK0614ApiKeyShapes(t *testing.T) {
	schemas := componentSchemas(t, "contracts/openapi/panel.yaml")
	property := func(schema, field string) *yaml.Node {
		return lookup(lookup(lookup(schemas, schema), "properties"), field)
	}
	if got := names(lookup(lookup(schemas, "ApiKeyFormat"), "enum")); !slices.Equal(got, []string{"halvo", "pterodactyl", "pelican"}) {
		t.Errorf("ApiKeyFormat = %v", got)
	}
	for _, c := range []struct {
		schema string
		fields []string
	}{{"ApiKey", []string{"format", "identifier"}}, {"ApiKeyCreated", []string{"format", "identifier"}}, {"ApiKeyCreate", []string{"format"}}} {
		for _, field := range c.fields {
			ref := map[string]string{"format": "ApiKeyFormat", "identifier": "ApiKeyIdentifier"}[field]
			if property(c.schema, field) == nil {
				t.Fatalf("%s lacks %s", c.schema, field)
			}
			requireTask0509Value(t, property(c.schema, field), "$ref", componentPrefix+ref)
			if slices.Contains(names(lookup(lookup(schemas, c.schema), "required")), field) {
				t.Errorf("%s.%s must be optional (additive)", c.schema, field)
			}
		}
	}
	if property("ApiKeyCreate", "identifier") != nil {
		t.Error("a client must not choose the identifier")
	}
	requireTask0509Value(t, lookup(schemas, "ApiKeyIdentifier"), "readOnly", "true")
	if description, _ := stringValue(lookup(property("ApiKeyCreate", "format"), "description")); !strings.Contains(description, "Omitted is halvo") {
		t.Errorf("ApiKeyCreate.format does not say what omitted means: %q", description)
	}

	random := strings.Repeat("aZ9", 15)
	native := strings.Repeat("a2", 16)
	for name, c := range map[string]struct {
		node             *yaml.Node
		accepted, refuse []string
	}{
		"ApiKeyIdentifier": {lookup(schemas, "ApiKeyIdentifier"),
			[]string{"halvo_k_" + native[:8], "halvo_a_" + native[:8], "ptlc_" + random[:11], "ptla_" + random[:11], "pacc_" + random[:11], "papp_" + random[:11]},
			[]string{"", "halvo_k_" + random[:8], "halvo_x_" + native[:8], "peli_" + random[:11], "ptlc_" + random[:10], "ptlc_" + random[:12], "ptlc_" + random[:43], "ptlc_" + random[:10] + "_"}},
		"ApiKeyCreated.key": {property("ApiKeyCreated", "key"),
			[]string{"halvo_k_" + native + "_" + native[:7], "halvo_a_" + native + "_" + native[:7], "ptlc_" + random[:43], "ptla_" + random[:43], "pacc_" + random[:43], "papp_" + random[:43]},
			[]string{"", "halvo_k_" + native, "halvo_k_" + random[:32] + "_" + native[:7], "ptlc_" + random[:42], "ptlc_" + random[:44], "peli_" + random[:43]}},
		"ApiKey.prefix":        {property("ApiKey", "prefix"), []string{native[:8], random[:8]}, []string{"", random[:7], random[:9], "ptlc_aaa"}},
		"ApiKeyCreated.prefix": {property("ApiKeyCreated", "prefix"), []string{native[:8], random[:8]}, []string{"", random[:7], random[:9], "ptlc_aaa"}},
	} {
		re, err := regexp.Compile(lookup(c.node, "pattern").Value)
		if err != nil {
			t.Fatal(err)
		}
		for _, value := range c.accepted {
			if !re.MatchString(value) {
				t.Errorf("%s refuses %q", name, value)
			}
		}
		for _, value := range c.refuse {
			if re.MatchString(value) {
				t.Errorf("%s accepts %q", name, value)
			}
		}
	}
}

// SPEC-0016 D37: the three settings, their defaults and who may change them.
//
// Task: TASK-0614 AC-01 AC-05
func TestTASK0614Settings(t *testing.T) {
	schemas := componentSchemas(t, "contracts/openapi/panel.yaml")
	values := lookup(lookup(lookup(lookup(schemas, "SettingsUpdate"), "properties"), "values"), "properties")
	public := names(lookup(lookup(lookup(lookup(schemas, "PublicSetting"), "properties"), "key"), "enum"))
	for key, want := range map[settings.Key]struct {
		typ      string
		def      any
		rootOnly bool
		format   string
		maxItems int
		env      string
	}{
		settings.CompatCorsOrigins:      {"string", "", false, "origin_list", 16, "HALVO_COMPAT_CORS_ORIGINS"},
		settings.CompatEnabled:          {"bool", true, true, "", 0, "HALVO_COMPAT_ENABLED"},
		settings.CompatWebsocketEnabled: {"bool", true, false, "", 0, "HALVO_COMPAT_WEBSOCKET_ENABLED"},
	} {
		d, ok := settings.Describe(key)
		if !ok || d.Type != want.typ || d.Default != want.def || d.RootOnly != want.rootOnly || d.Format != want.format || d.MaxItems != want.maxItems || d.Env != want.env || d.Secret {
			t.Errorf("%s = %+v", key, d)
		}
		if lookup(values, string(key)) == nil {
			t.Errorf("SettingsUpdate lacks %s", key)
		}
		if !slices.Contains(public, string(key)) {
			t.Errorf("PublicSetting lacks %s", key)
		}
	}
	// 16 origins of 250 characters fit.
	if d, _ := settings.Describe(settings.CompatCorsOrigins); d.MaxLen < 16*250+15 {
		t.Errorf("compat.cors_origins max_len = %d", d.MaxLen)
	}
}

// A structured value is a string with a bounded number of items.
//
// Task: TASK-0614 AC-05
func TestTASK0614OriginListFormat(t *testing.T) {
	entry := func(fields string) string {
		return `{"settings": [{"key": "a.b", "default": "", "secret": false, "env": "HALVO_A_B", "max_len": 64, ` + fields + `}]}`
	}
	for fields, ok := range map[string]bool{
		`"type": "string", "format": "origin_list", "max_items": 16`:  true,
		`"type": "string", "format": "cidr_list", "max_items": 16`:    true,
		`"type": "string", "format": "origin_list"`:                   false,
		`"type": "string", "format": "origin_list", "max_items": 257`: false,
		`"type": "string", "format": "url_list", "max_items": 16`:     false,
		`"type": "string", "max_items": 16`:                           false,
	} {
		if _, err := parseSettings(strings.NewReader(entry(fields))); (err == nil) != ok {
			t.Errorf("%s: %v", fields, err)
		}
	}
}
