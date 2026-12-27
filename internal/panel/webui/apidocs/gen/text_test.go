package main

import (
	"encoding/json"
	"regexp"
	"testing"
)

// Task: TASK-0591 AC-02
func TestWithoutReferences(t *testing.T) {
	t.Parallel()
	text := prose{map[string]bool{"url": true, "argv": true, "kill": true}}
	for in, want := range map[string]string{
		"SPEC-0010 D3. S-01/D9: the saving caller must hold every action permission.": "The saving caller must hold every action permission.",
		"Starts the server.": "Starts the server.",
		"kill needs server.power.stop (SPEC-0005 D31). Stop stays possible.":                                                                          "kill needs server.power.stop. Stop stays possible.",
		"SPEC-0002 D72 (TASK-0513, implemented by TASK-0564): start answers 503.":                                                                     "Start answers 503.",
		"SPEC-0014 D20; 1 to 16 comma-separated node tags (AND).":                                                                                     "1 to 16 comma-separated node tags (AND).",
		"TASK-0093 implements this SPEC-0010 operation (D14, D31). It has no permission.":                                                             "It has no permission.",
		"TASK-0092 implements this SPEC-0010 operation through the auth.Admin services (D33; no direct auth.* writes) and authz. Absent fields stay.": "Absent fields stay.",
		"SPEC-0007; implementation owner TASK-0062.":                                                                                                  "",
		"SPEC-0014 D1.": "",
		"TASK-0508 F2-ER-09 (Wings pids_limit). The default is 512.":                                                           "The default is 512.",
		"SPEC-0017 D1; external_id wins.":                                                                                      "external_id wins.",
		"Replaces the pool (IPv4 only, D32(2)).":                                                                               "Replaces the pool (IPv4 only).",
		"The suspension state (narrow result, D53).":                                                                           "The suspension state (narrow result).",
		"TASK-0116 implements this SPEC-0012 operation (D24, D38(13)). url is an absolute https URL.":                          "url is an absolute https URL.",
		"TASK-0508 (D34). argv (default; D34 unchanged) runs it.":                                                              "argv (default) runs it.",
		"SPEC-0014 D20. true: the export has HEAD.":                                                                            "true: the export has HEAD.",
		"Moves a node. Until implemented, returns 501.":                                                                        "Moves a node.",
		"Lists it. Until then it answers 501 not_implemented. Sorted by name.":                                                 "Lists it. Sorted by name.",
		"TASK-0511 contract for TASK-0551 (C6-1); a panel without the implementation answers 501 not_implemented. Deletes it.": "Deletes it.",
		"TASK-0510 contract for TASK-0570 (upstream: Pelican 1.0 (CheckEggUpdatesCommand) and its list). Checks it.":           "Checks it.",
		"Two signals. TASK-0510 adds SIGKILL, as Wings does (environment/docker/power.go).":                                    "Two signals. adds SIGKILL, as Wings does.",
		"D58 (TASK-0136 format, TASK-0134 editors) adds ini.":                                                                  "Adds ini.",
		"A code from contracts/errors.yaml.":                                                                                   "A code from the error catalog.",
		"Fetched through internal/shared/safehttp only (https only).":                                                          "Fetched (https only).",
		"Two formats. v1 and v2 added by Ada on 2026-12-02.":                                                                   "Two formats. v1 and v2 are accepted too.",
		"Only the servers this user owns (TASK-0221, audit J-13).":                                                             "Only the servers this user owns.",
		"Absent before TASK-0548.":                                                                                             "Absent before TASK-0548.",
	} {
		if got := text.clean(in); got != want {
			t.Errorf("%q:\n got %q\nwant %q", in, got, want)
		}
	}
}

// Whatever the contract says about its own making, the shipped texts name no
// person, no audit finding, no task as their subject, no file of the
// repository, and no operation that answers 501.
//
// Task: TASK-0591 AC-02
func TestTextsAreForReaders(t *testing.T) {
	t.Parallel()
	doc, err := generate(repository)
	if err != nil {
		t.Fatal(err)
	}
	var tree any
	if err := json.Unmarshal(doc, &tree); err != nil {
		t.Fatal(err)
	}
	unwanted := map[string]*regexp.Regexp{
		"a person or a date":       regexp.MustCompile(`\b(?:by|with|from) \p{Lu}\p{Ll}+ on \d|\b20\d\d-\d\d-\d\d\b`),
		"an audit finding":         regexp.MustCompile(`(?i)\baudit [A-Z]-\d`),
		"a task as the subject":    regexp.MustCompile(`(?:^|[.;:] |\()TASK-\d`),
		"a file of the repository": regexp.MustCompile(`(?:^|[^/\w])(?:app|cmd|contracts|deploy|docs|environment|gen|internal|test|tools|web)/[a-z]|\.(?:go|php|proto|sql|tsx?)\b`),
		"an unbuilt operation":     regexp.MustCompile(`\b501\b|not_implemented`),
	}
	texts := 0
	var visit func(at string, node any)
	visit = func(at string, node any) {
		switch v := node.(type) {
		case []any:
			for _, child := range v {
				visit(at, child)
			}
		case object:
			for name, child := range v {
				text, isText := child.(string)
				if !isText || name != "description" && name != "summary" {
					visit(at+"/"+name, child)
					continue
				}
				texts++
				for what, pattern := range unwanted {
					if found := pattern.FindString(text); found != "" {
						t.Errorf("%s names %s (%q): %s", at, what, found, text)
					}
				}
			}
		}
	}
	visit("", tree)
	if texts < 500 {
		t.Errorf("found only %d texts", texts)
	}
	if regexp.MustCompile(`"x-halvo-errors":\[[^\]]*"not_implemented"`).Match(doc) {
		t.Error("an operation lists not_implemented")
	}
}
