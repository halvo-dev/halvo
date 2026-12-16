package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

func releaseNotesStep(t *testing.T) workflowStep {
	t.Helper()
	var wf workflowDoc
	if err := yaml.Unmarshal([]byte(readWorkflow(t)), &wf); err != nil {
		t.Fatal(err)
	}
	for _, s := range wf.Jobs["build"].Steps {
		if s.Name == releaseNotesStepName {
			return s
		}
	}
	t.Fatalf("release.yml build job has no %q step", releaseNotesStepName)
	return workflowStep{}
}

// release.yml refuses a tag without written release notes before the build
// runs: the static check refuses each weakening of the step.
//
// Task: TASK-0516 AC-04
func TestWorkflowRequiresReleaseNotes(t *testing.T) {
	wf := readWorkflow(t)
	replace := func(old, new string) string {
		t.Helper()
		if !strings.Contains(wf, old) {
			t.Fatalf("release.yml lacks %q", old)
		}
		return strings.Replace(wf, old, new, 1)
	}
	step := releaseNotesStep(t)
	for name, tc := range map[string]struct{ wf, want string }{
		"step removed":        {replace("      - name: Require the release notes\n", "      - name: Release notes\n"), `job build has no "Require the release notes" step`},
		"other notes file":    {replace(`notes="docs/release/notes/$VERSION.md"`, `notes="CHANGELOG.md"`), "must check notes=\"docs/release/notes/$VERSION.md\""},
		"template accepted":   {replace(`grep -Fq '<!-- release-notes-template:' "$notes"`, `false`), "release-notes-template"},
		"heading unchecked":   {replace(`!= "# Halvo $VERSION" ]`, `= "" ]`), "# Halvo $VERSION"},
		"security unchecked":  {replace(`grep -qx '## Security' "$notes"`, `true`), "## Security"},
		"empty file accepted": {replace(`[ ! -s "$notes" ]`, `[ ! -e "$notes" ]`), `[ ! -s "$notes" ]`},
		"build before notes": {replace("      - name: Require the release notes\n", "      - run: task release:build VERSION=\"$VERSION\" IMAGES=false\n      - name: Require the release notes\n"),
			`runs release:build before the "Require the release notes" step`},
	} {
		t.Run(name, func(t *testing.T) {
			p := strings.Join(checkWorkflow([]byte(tc.wf)), "\n")
			if !strings.Contains(p, tc.want) {
				t.Fatalf("problems %q, want %q", p, tc.want)
			}
		})
	}
	if !strings.Contains(step.Run, "set -eu") {
		t.Fatal("the release-notes step must run with set -eu")
	}
}

// The step's script itself, run with bash against notes files, accepts
// written notes and refuses missing, empty, template, wrong-version and
// Security-less ones, like tools/releasecheck.
//
// Task: TASK-0516 AC-04
func TestReleaseNotesStepScript(t *testing.T) {
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Fatal(err)
	}
	script := releaseNotesStep(t).Run
	template, err := os.ReadFile(filepath.Join(repoRoot, "docs", "release", "notes", "TEMPLATE.md"))
	if err != nil {
		t.Fatal(err)
	}
	const good = "# Halvo 1.0.0-rc.1\n\nIntro.\n\n## Security\n\nWaiver.\n"
	for _, tc := range []struct {
		name, notes string
		ok          bool
	}{
		{"written", good, true},
		{"leading blank lines", "\n\n" + good, true},
		{"missing", "-", false},
		{"empty", "", false},
		{"template copy", strings.ReplaceAll(string(template), "<version>", "1.0.0-rc.1"), false},
		{"other version", strings.Replace(good, "rc.1", "rc.2", 1), false},
		{"no security section", "# Halvo 1.0.0-rc.1\n\nIntro.\n", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			if tc.notes != "-" {
				if err := os.MkdirAll(filepath.Join(dir, "docs", "release", "notes"), 0o750); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(dir, "docs", "release", "notes", "1.0.0-rc.1.md"), []byte(tc.notes), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			cmd := exec.CommandContext(t.Context(), bash, "-e", "-c", script) //nolint:gosec // the reviewed workflow step
			cmd.Dir = dir
			cmd.Env = append(os.Environ(), "VERSION=1.0.0-rc.1")
			out, err := cmd.CombinedOutput()
			if (err == nil) != tc.ok {
				t.Fatalf("ok=%v, err=%v, output:\n%s", tc.ok, err, out)
			}
			if !tc.ok && !strings.Contains(string(out), "::error::docs/release/notes/1.0.0-rc.1.md") {
				t.Fatalf("no annotated error: %s", out)
			}
		})
	}
}
