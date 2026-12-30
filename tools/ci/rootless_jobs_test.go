package ci_test

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// Task: TASK-0705 AC-01
// Task: TASK-0705 AC-02
// Task: TASK-0705 AC-04
//
// Two jobs of ci.yml need a rootless Docker. `rootless` tests the daemon on
// every system of the install matrix and follows the CI plan
// (tools/ci/testselect TestSampleChanges); `rootless-install` runs the whole
// installer scenario and never on a pull request. Both start a privileged
// container, so they run on GitHub's machines only.
func TestRootlessJobs(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "..", ".github", "workflows", "ci.yml"))
	if err != nil {
		t.Fatal(err)
	}
	jobs := readLimitedWorkflow(t, "ci.yml").Jobs
	pinned := regexp.MustCompile(`^[a-z-]+/[a-z-]+@[0-9a-f]{40}$`)
	for name, want := range map[string]struct{ condition, run string }{
		"rootless":         {planned("rootless"), `test/install/rootless.sh daemon "$DISTRO"`},
		"rootless-install": {"github.event_name != 'pull_request'", `test/install/rootless.sh install "${RUNNER_TEMP}/rootless-install"`},
	} {
		job, ok := jobs[name]
		if !ok {
			t.Errorf("ci.yml has no job %s", name)
			continue
		}
		if job.If != want.condition {
			t.Errorf("%s runs if %q, want %q", name, job.If, want.condition)
		}
		runs := 0
		for _, step := range job.Steps {
			if strings.TrimSpace(step.Run) == want.run {
				runs++
				if step.If.Kind != 0 || step.ContinueOnError.Kind != 0 {
					t.Errorf("%s: `%s` must have neither if nor continue-on-error", name, want.run)
				}
			}
			if step.Uses != "" && !pinned.MatchString(step.Uses) {
				t.Errorf("%s: %s is not pinned to a commit", name, step.Uses)
			}
			if strings.HasPrefix(step.Uses, "actions/checkout@") && step.With["persist-credentials"].Value != "false" {
				t.Errorf("%s: the checkout keeps its token", name)
			}
		}
		if runs != 1 {
			t.Errorf("%s runs `%s` in %d steps, want 1", name, want.run, runs)
		}
		text := jobText(string(data), name)
		if !strings.Contains(text, "\n    runs-on: ubuntu-24.04\n") {
			t.Errorf("%s must run on a machine of GitHub", name)
		}
		if strings.Contains(text, "secrets.") || strings.Contains(text, "github.token") {
			t.Errorf("%s uses a secret", name)
		}
	}
	if text := jobText(string(data), "rootless"); !strings.Contains(text, "\n        distro: ${{ fromJSON(needs.changes.outputs.distro) }}\n") || !strings.Contains(text, "\n          DISTRO: ${{ matrix.distro }}\n") {
		t.Error("rootless does not test every system of the install matrix")
	}
	var needs []string
	for _, n := range jobs["rootless-install"].Needs.Content {
		needs = append(needs, n.Value)
	}
	if !slices.Contains(needs, "go") || !slices.Contains(needs, "web") {
		t.Errorf("rootless-install needs %q; it must wait for the required checks", needs)
	}
}

// jobText is the YAML of one job.
func jobText(workflow, name string) string {
	_, text, _ := strings.Cut(workflow, "\n  "+name+":\n")
	if end := regexp.MustCompile(`(?m)^ {2}[a-z]`).FindStringIndex(text); end != nil {
		text = text[:end[0]]
	}
	return "\n" + text
}
