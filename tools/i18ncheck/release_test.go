package main

import (
	"bytes"
	"encoding/json"
	"os"
	"strings"
	"testing"
)

// AC: SPEC-0015 AC-11
func TestSeededReleaseCatalogViolations(t *testing.T) {
	b, err := os.ReadFile("testdata/release-violations.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []struct{ Name, File, Old, New, Finding string }
	if err := json.Unmarshal(b, &cases); err != nil {
		t.Fatal(err)
	}
	for _, tc := range cases {
		t.Run(tc.Name, func(t *testing.T) {
			cfg := fixtureConfig(t)
			edit(t, cfg, tc.File, tc.Old, tc.New)
			var out, stderr bytes.Buffer
			if code := cli(nil, &out, &stderr, func(string) Config { return cfg }); code != 1 || !strings.Contains(out.String(), tc.Finding) {
				t.Fatalf("exit=%d out=%s err=%s", code, out.String(), stderr.String())
			}
		})
	}
}

func TestFormalExceptionIsExactAndJustified(t *testing.T) {
	cfg := fixtureConfig(t)
	edit(t, cfg, dePO, "{kind} wurde nicht gefunden.", "Du hast {kind} nicht gefunden.")
	edit(t, cfg, "tools/i18ncheck/formal-exceptions.json", "[]", `[{"File":"web/app/src/locales/de/messages.po","Text":"Du hast {kind} nicht gefunden.","Reason":"Quoted fixture only"}]`)
	if got := run1(t, cfg); len(got) != 0 {
		t.Fatal(got)
	}
	edit(t, cfg, dePO, "Du hast {kind} nicht gefunden.", "Du hast {kind} nie gefunden.")
	got := strings.Join(run1(t, cfg), "\n")
	if !strings.Contains(got, "unused exception") || !strings.Contains(got, "German copy uses Sie") {
		t.Fatal(got)
	}
}
