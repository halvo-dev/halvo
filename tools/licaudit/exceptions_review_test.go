package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const reviewHeading = "## Signed exceptions\n\n"
const reviewTable = "| Advisory | Module | Version | Scanned module | Expires | Reason | Yes/no | Name | Date |\n|---|---|---|---|---|---|---|---|---|\n"
const reviewRow = "| GO-2099-9000 | example.org/synthetic | v1.2.3 | . | 2099-12-31 | synthetic test | yes | Jonas | 2026-12-11 |\n"
const reviewUnsigned = "| GO-2099-9000 | example.org/synthetic | v1.2.3 | . | 2099-12-31 | synthetic test | | | |\n"
const reviewConfig = `{"config":{}}`
const reviewFinding = `{"finding":{"osv":"GO-2099-9000","trace":[{"module":"example.org/synthetic","version":"v1.2.3","function":"Synthetic"},{"module":"example.org/consumer","version":"v2.0.0","function":"Consumer"}]}}`

func TestVulnExceptionExceptionParserBoundaries(t *testing.T) {
	const fence = "```\n"
	for _, tc := range []struct {
		name, policy string
		want         bool
	}{
		{"canonical", reviewHeading + reviewTable + reviewRow, true},
		{"whitespace-and-balanced-backticks", reviewHeading + reviewTable + strings.Replace(reviewRow, " yes | Jonas ", "  `yes`  |  `Jonas`  ", 1), true},
		{"unpaired-backticks", reviewHeading + reviewTable + strings.Replace(reviewRow, " yes | Jonas ", " `yes | Jonas` ", 1), false},
		{"preceding-section", "## Earlier\n\n" + reviewTable + reviewRow + "\n" + reviewHeading + reviewTable + reviewUnsigned, false},
		{"following-canonical-heading", reviewHeading + reviewTable + reviewUnsigned + "\n## Notes\n\n" + reviewTable + reviewRow, false},
		{"following-indented-heading", reviewHeading + reviewTable + reviewUnsigned + "\n  ## Notes\n\n" + reviewTable + reviewRow, false},
		{"prefix-heading", "## Signed exceptions examples\n\n" + reviewTable + reviewRow, false},
		{"fenced-example", fence + reviewHeading + reviewTable + reviewRow + fence, false},
		{"second-table", reviewHeading + reviewTable + reviewUnsigned + "\nExamples\n\n" + reviewTable + reviewRow, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rows, err := goExceptions(tc.policy)
			if err != nil {
				if tc.want {
					t.Fatal(err)
				}
				return
			}
			err = checkGoFindingsWith([]byte(reviewConfig+"\n"+reviewFinding), ".", rows, "2026-12-11")
			if got := err == nil; got != tc.want {
				t.Errorf("waived = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestVulnExceptionScopeExpiryAndMixedFindings(t *testing.T) {
	policy := strings.Replace(reviewHeading+reviewTable+reviewRow, " | . | 2099-12-31 ", " | tools/release | 2026-12-11 ", 1)
	rows, err := goExceptions(policy)
	if err != nil {
		t.Fatal(err)
	}
	report := reviewConfig + "\n" + reviewFinding
	if err := checkGoFindingsWith([]byte(report), "tools/release", rows, "2026-12-11"); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ scope, day, extra, blocked string }{
		{".", "2026-12-11", "", "GO-2099-9000"},
		{"tools/release", "2026-12-12", "", "GO-2099-9000"},
		{"tools/release", "2026-12-11", "\n" + strings.Replace(reviewFinding, "GO-2099-9000", "GO-2099-9001", 1), "GO-2099-9001"},
		{"tools/release", "2026-12-11", "\n" + strings.Replace(reviewFinding, "v1.2.3", "v1.2.4", 1), "GO-2099-9000"},
		{"tools/release", "2026-12-11", "\n" + strings.Replace(reviewFinding, "example.org/synthetic", "example.org/other", 1), "GO-2099-9000"},
	} {
		err := checkGoFindingsWith([]byte(report+tc.extra), tc.scope, rows, tc.day)
		if err == nil || !strings.Contains(err.Error(), "reachable vulnerability "+tc.blocked) {
			t.Errorf("scope %q day %q extra %q: got %v, want advisory %s to block", tc.scope, tc.day, tc.extra, err, tc.blocked)
		}
	}
}

func TestVulnExceptionFixtureHasNoRepositoryWaiver(t *testing.T) {
	scratch := t.TempDir()
	t.Chdir(scratch)
	t.Setenv("PATH", filepath.Join(scratch, "bin")+string(os.PathListSeparator)+os.Getenv("PATH"))
	for _, dir := range []string{"bin", "docs/release", "tools/licaudit/testdata/synthetic"} {
		if err := os.MkdirAll(dir, 0o750); err != nil {
			t.Fatal(err)
		}
	}
	for path, data := range map[string]string{
		"docs/release/vuln-policy.md": reviewHeading + reviewTable + reviewRow,
		"bin/go":                      "#!/bin/sh\nprintf '%s\\n' '" + reviewConfig + "' '" + reviewFinding + "'\n",
		"bin/pnpm":                    "#!/bin/sh\nprintf '%s\\n' '{\"metadata\":{\"vulnerabilities\":{\"high\":0,\"critical\":0}}}'\n",
	} {
		mode := os.FileMode(0o600)
		if strings.HasPrefix(path, "bin/") {
			mode = 0o700
		}
		if err := os.WriteFile(path, []byte(data), mode); err != nil {
			t.Fatal(err)
		}
	}
	err := vuln(context.Background(), []string{"--root", "tools/licaudit/testdata/synthetic"})
	if err == nil || !strings.Contains(err.Error(), "reachable vulnerability GO-2099-9000") {
		t.Fatalf("fixture inherited the repository waiver: %v", err)
	}
}
