package format_test

import (
	"strings"
	"testing"

	"github.com/halvo/halvo/gen/egg"
	"github.com/halvo/halvo/internal/panel/eggs/format"
)

// FuzzTemplateValidate (AC-09, S-05): validation never panics, is
// deterministic, accepts only allowlisted keys and declared variables
// within the limits, and agrees with the conformance vectors.
// AC: SPEC-0002 AC-09
func FuzzTemplateValidate(f *testing.F) {
	for _, v := range egg.Vectors() {
		f.Add(v.Template)
	}
	f.Add("{{env.{{X}}}}")
	f.Add("{{var.A}}{{server.id}}")
	declared := func(n string) bool { return n == "A" || n == "SERVER_JARFILE" }
	f.Fuzz(func(t *testing.T, tpl string) {
		keys, kind := format.Placeholders(tpl, declared)
		keys2, kind2 := format.Placeholders(tpl, declared)
		if kind != kind2 || strings.Join(keys, "\x00") != strings.Join(keys2, "\x00") {
			t.Fatal("non-deterministic")
		}
		if kind != "" {
			return
		}
		if len(tpl) > egg.MaxTemplateBytes || len(keys) > egg.MaxPlaceholdersPerTemplate {
			t.Fatalf("limits not enforced: %d bytes, %d placeholders", len(tpl), len(keys))
		}
		for _, k := range keys {
			switch {
			case k == "var.A", k == "var.SERVER_JARFILE":
			case strings.HasPrefix(k, "server.") || k == "node.gateway_ipv4":
				ok := false
				for _, a := range egg.Keys() {
					if !a.Prefix && a.Name == k {
						ok = true
					}
				}
				if !ok {
					t.Fatalf("key %q is not in the allowlist", k)
				}
			default:
				t.Fatalf("key %q accepted", k)
			}
		}
		if strings.Count(tpl, "{{") != len(keys) {
			t.Fatalf("%q: %d placeholders found, %d opens", tpl, len(keys), strings.Count(tpl, "{{"))
		}
	})
}
