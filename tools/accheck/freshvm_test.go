package main

import (
	"fmt"
	"strings"
	"testing"
)

// AC: SPEC-0015 AC-01
func TestFreshVMEvidence(t *testing.T) {
	for _, tc := range []struct {
		name, kind, commit, exit, status string
		want                             State
	}{
		{"passing", "fresh-vm", "abc1234", "- Exit code: 0\n", "pass", Covered},
		{"wrong kind", "perf-smoke", "abc1234", "- Exit code: 0\n", "pass", Missing},
		{"wrong commit", "fresh-vm", "def5678", "- Exit code: 0\n", "pass", Missing},
		{"failed command", "fresh-vm", "abc1234", "- Exit code: 1\n", "pass", Missing},
		{"missing exit", "fresh-vm", "abc1234", "", "pass", Missing},
		{"duplicate exit", "fresh-vm", "abc1234", "- Exit code: 0\n- Exit code: 1\n", "pass", Missing},
		{"failed test", "fresh-vm", "abc1234", "- Exit code: 0\n", "fail", Missing},
		{"skipped test", "fresh-vm", "abc1234", "- Exit code: 0\n", "skip", Missing},
		{"online remains online", "e2e-eggs", "abc1234", "- Exit code: 0\n", "pass", Missing},
		// TASK-0431: `task test:upgrade` evidence (D24, SPEC-0015 AC-07).
		{"upgrade passing", "upgrade", "abc1234", "- Exit code: 0\n", "pass", Covered},
		{"upgrade wrong commit", "upgrade", "def5678", "- Exit code: 0\n", "pass", Missing},
		{"upgrade failed command", "upgrade", "abc1234", "- Exit code: 1\n", "pass", Missing},
		{"upgrade missing exit", "upgrade", "abc1234", "", "pass", Missing},
		{"upgrade duplicate exit", "upgrade", "abc1234", "- Exit code: 0\n- Exit code: 1\n", "pass", Missing},
		{"upgrade failed test", "upgrade", "abc1234", "- Exit code: 0\n", "fail", Missing},
		// The quoted log's own exit codes are not the run's.
		{"logged exit codes", "upgrade", "abc1234", "- Exit code: 0\n\n## Log\n\n    exit code: 0\n    exit code: 1\n", "pass", Covered},
		{"fenced exit codes", "fresh-vm", "abc1234", "- Exit code: 0\n\n```text\nexit code: 1\n```\n", "pass", Covered},
		{"only logged exit code", "upgrade", "abc1234", "## Log\n\n    exit code: 0\n", "pass", Missing},
		{"tab-indented exit code", "fresh-vm", "abc1234", "\texit code: 0\n", "pass", Missing},
		// TASK-0431 review P2: only the metadata field counts, never quoted text.
		{"blockquote only", "upgrade", "abc1234", "> exit code: 0\n", "pass", Missing},
		{"blockquoted field", "upgrade", "abc1234", "> - Exit code: 0\n", "pass", Missing},
		{"bare line, not a field", "upgrade", "abc1234", "exit code: 0\n", "pass", Missing},
		{"longer fence holds a shorter one", "upgrade", "abc1234", "````text\n```\n- Exit code: 0\n```\n````\n", "pass", Missing},
		{"tilde fence is not closed by backticks", "fresh-vm", "abc1234", "~~~\n```\n- Exit code: 0\n", "pass", Missing},
		{"field after a long fence", "upgrade", "abc1234", "````text\n```\n- Exit code: 1\n```\n````\n- Exit code: 0\n", "pass", Covered},
		{"field below a section heading", "upgrade", "abc1234", "## Log\n\n- Exit code: 0\n", "pass", Missing},
		{"field below an indented heading", "upgrade", "abc1234", "  ## Log\n- Exit code: 0\n", "pass", Missing},
		{"field below a tab heading", "upgrade", "abc1234", "##\tLog\n- Exit code: 0\n", "pass", Missing},
		{"field below a level-3 heading", "upgrade", "abc1234", "### Log\n- Exit code: 0\n", "pass", Missing},
		{"field below an empty heading", "fresh-vm", "abc1234", "#\n- Exit code: 0\n", "pass", Missing},
		{"not a heading: #tag and 7 hashes", "upgrade", "abc1234", "#tag\n####### x\n- Exit code: 0\n", "pass", Covered},
		{"blockquote beside the field", "fresh-vm", "abc1234", "- Exit code: 0\n> exit code: 1\n", "pass", Covered},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := writeTree(t, map[string]string{
				"go.mod":               "module example.com/freshvm\n",
				"specs/SPEC-0405-x.md": "## Acceptance criteria\n\n- **AC-01 (E)** fresh VM.\n- **AC-02 (E, online)** online.\n",
				"test/install/freshvm/acceptance_test.go": `//go:build halvo_freshvm
package main
import "testing"
// AC: SPEC-0405 AC-01
// AC: SPEC-0405 AC-02
func TestFreshVMAcceptance(t *testing.T) {}
`,
				"results/ac-results-go/go.tsv": "",
				fmt.Sprintf("docs/release/evidence/%s/2026-11-28-%s.md", tc.kind, tc.commit): fmt.Sprintf("- Commit: `%s`\n%s\n```tsv\nexample.com/freshvm/test/install/freshvm\tTestFreshVMAcceptance\t%s\n```\n", tc.commit, tc.exit, tc.status),
			})
			cfg := resultsConfig(root)
			cfg.Same = func(commit string) (bool, error) { return commit == "abc1234", nil }
			vs, _ := verdicts(t, cfg)
			if v := vs["AC-01"]; v.State != tc.want {
				t.Errorf("fresh VM: %v, want %v (%s)", v.State, tc.want, strings.Join(v.Why, "; "))
			}
			wantOnline := Missing
			if tc.kind == "e2e-eggs" {
				wantOnline = Covered
			}
			if v := vs["AC-02"]; v.State != wantOnline {
				t.Errorf("online: %v, want %v", v.State, wantOnline)
			}
		})
	}
}

// The harness reports open with a document title (run 50899634385); the
// title must not end the metadata block, any later heading does.
func TestEvidenceExitCodesTitle(t *testing.T) {
	for _, tc := range []struct {
		name, text string
		want       []string
	}{
		{"title before the fields", "# Upgrade evidence\n\n- Commit: `abc1234`\n- Exit code: 0\n\n## Log\n\n    exit code: 1\n", []string{"0"}},
		{"title after blank lines", "\n\n# Fresh VM\n- Exit code: 0\n", []string{"0"}},
		{"failed run below a title", "# Upgrade evidence\n- Exit code: 1\n", []string{"1"}},
		{"second title ends the block", "# Upgrade evidence\n# Again\n- Exit code: 0\n", nil},
		{"heading after the field", "- Exit code: 0\n# Later\n- Exit code: 1\n", []string{"0"}},
		{"level-2 first line still ends the block", "## Upgrade evidence\n- Exit code: 0\n", nil},
		{"empty level-1 heading still ends the block", "#\n- Exit code: 0\n", nil},
		{"title after metadata is a heading", "- Commit: `abc1234`\n# Title\n- Exit code: 0\n", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := evidenceExitCodes(tc.text); strings.Join(got, ",") != strings.Join(tc.want, ",") {
				t.Errorf("evidenceExitCodes = %q, want %q", got, tc.want)
			}
		})
	}
}
