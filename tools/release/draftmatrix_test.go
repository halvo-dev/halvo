package main

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

type draftWorkflow struct {
	On   map[string]yaml.Node `yaml:"on"`
	Jobs map[string]struct {
		Name     string            `yaml:"name"`
		If       string            `yaml:"if"`
		Needs    yaml.Node         `yaml:"needs"`
		Outputs  map[string]string `yaml:"outputs"`
		Strategy struct {
			Matrix map[string]any `yaml:"matrix"`
		} `yaml:"strategy"`
		Steps []workflowStep `yaml:"steps"`
	} `yaml:"jobs"`
}

func readDraftWorkflow(t *testing.T, name string) draftWorkflow {
	t.Helper()
	root, err := os.OpenRoot(filepath.Join(repoRoot, ".github", "workflows"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }()
	data, err := root.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	var wf draftWorkflow
	if err := yaml.Unmarshal(data, &wf); err != nil {
		t.Fatal(err)
	}
	return wf
}

// Task: TASK-0349 AC-01
// Task: TASK-0349 AC-02
// Task: TASK-0349 AC-04
func TestDraftMatrices(t *testing.T) {
	for _, tc := range []struct {
		workflow, job, key, output, name string
		draft, full                      string
	}{
		{"ci.yml", "install-scripts", "distro", "distro", "install scripts (${{ matrix.distro }})",
			`["ubuntu:24.04"]`, `["ubuntu:24.04","ubuntu:26.04","debian:12","debian:13"]`},
		{"ci.yml", "daemon-root", "include", "root_matrix", "daemon root tests (userns-remap ${{ matrix.userns }}, userland proxy ${{ matrix.userland_proxy }})",
			`[{"userns":"off","userland_proxy":"on"}]`, `[{"userns":"off","userland_proxy":"on"},{"userns":"on","userland_proxy":"off"}]`},
		{"ci.yml", "e2e-tiers", "include", "tier_matrix", "end-to-end (${{ matrix.data_fs }}, userns-remap ${{ matrix.userns }})",
			`[{"data_fs":"xfs-prjquota","userns":"on"}]`, `[{"data_fs":"xfs-prjquota","userns":"on"},{"data_fs":"ext4-noproject","userns":"off"}]`},
		{"e2e-eggs.yml", "e2e-eggs", "userns", "egg_userns", "online eggs (userns-remap ${{ matrix.userns }})",
			`["off"]`, `["off","on"]`},
	} {
		t.Run(tc.job, func(t *testing.T) {
			job := readDraftWorkflow(t, tc.workflow).Jobs[tc.job]
			if job.Name != tc.name {
				t.Fatalf("check name = %q, want stable name %q", job.Name, tc.name)
			}
			if len(job.Strategy.Matrix) != 1 {
				t.Fatalf("unexpected extra matrix axes: %v", job.Strategy.Matrix)
			}
			if want := "${{ fromJSON(needs.changes.outputs." + tc.output + ") }}"; job.Strategy.Matrix[tc.key] != want {
				t.Fatalf("matrix must consume the shared CI plan: %v", job.Strategy.Matrix)
			}
			for _, event := range []struct {
				name  string
				draft bool
			}{
				{"pull_request", true}, {"pull_request", false},
				{"push", false}, {"workflow_dispatch", false}, {"schedule", false},
				// A non-PR event must never be reduced, even with draft data.
				{"workflow_dispatch", true},
			} {
				plan, err := executeCIPlan(t, event.name, event.draft, "", nil)
				if err != nil {
					t.Fatal(err)
				}
				branch, want := plan[tc.output], tc.full
				if event.name == "pull_request" && event.draft {
					want = tc.draft
				}
				var gotJSON, wantJSON []any
				if err := json.Unmarshal([]byte(branch), &gotJSON); err != nil {
					t.Fatal(err)
				}
				if err := json.Unmarshal([]byte(want), &wantJSON); err != nil {
					t.Fatal(err)
				}
				if !reflect.DeepEqual(gotJSON, wantJSON) {
					t.Errorf("event=%s draft=%t: got %s, want %s", event.name, event.draft, branch, want)
				}
			}
		})
	}
}

//go:embed ci-plan.sh
var ciPlanScript string

// Task: TASK-0429 AC-02
func TestFullEventPlans(t *testing.T) {
	want := map[string]string{
		"install_scripts": "true", "daemon_root": "true", "e2e": "true",
		"distro":      `["ubuntu:24.04","ubuntu:26.04","debian:12","debian:13"]`,
		"root_matrix": `[{"userns":"off","userland_proxy":"on"},{"userns":"on","userland_proxy":"off"}]`,
		"tier_matrix": `[{"data_fs":"xfs-prjquota","userns":"on"},{"data_fs":"ext4-noproject","userns":"off"}]`,
		"egg_userns":  `["off","on"]`,
	}
	for _, tc := range []struct{ name, event, ref, refType, evidence string }{
		{"manual evidence", "workflow_dispatch", "refs/heads/integration/m5", "branch", "true"},
		{"manual", "workflow_dispatch", "refs/heads/integration/m5", "branch", "false"},
		{"main push", "push", "refs/heads/main", "branch", "false"},
		{"rc tag", "push", "refs/tags/v1.0.0-rc.1", "tag", "true"},
		{"schedule", "schedule", "refs/heads/main", "branch", "false"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("GITHUB_REF", tc.ref)
			t.Setenv("GITHUB_REF_TYPE", tc.refType)
			t.Setenv("HALVO_EVIDENCE_BLOCKING", tc.evidence)
			// Docs-only changes and stale draft data must not reduce a full event.
			plan, err := executeCIPlan(t, tc.event, true, "", []string{"docs/dev/readme.md"})
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(plan, want) {
				t.Fatalf("full plan = %v, want %v", plan, want)
			}
		})
	}
}

func executeCIPlan(t *testing.T, event string, draft bool, base string, paths []string) (map[string]string, error) {
	t.Helper()
	dir := t.TempDir()
	run(t, dir, "git", "init", "-q")
	writeFile(t, filepath.Join(dir, "README.md"), "base\n")
	run(t, dir, "git", "add", ".")
	run(t, dir, "git", "-c", "user.name=CI test", "-c", "user.email=ci@example.invalid", "-c", "commit.gpgsign=false", "commit", "-qm", "base")
	if base == "" {
		base = strings.TrimSpace(run(t, dir, "git", "rev-parse", "HEAD"))
	}
	for _, path := range paths {
		writeFile(t, filepath.Join(dir, path), "changed\n")
	}
	if len(paths) > 0 {
		run(t, dir, "git", "add", ".")
		run(t, dir, "git", "-c", "user.name=CI test", "-c", "user.email=ci@example.invalid", "-c", "commit.gpgsign=false", "commit", "-qm", "change")
	}
	payload, err := json.Marshal(map[string]any{"pull_request": map[string]any{"draft": draft, "base": map[string]string{"sha": base}}})
	if err != nil {
		t.Fatal(err)
	}
	eventPath := filepath.Join(t.TempDir(), "event.json")
	writeFile(t, eventPath, string(payload))
	t.Setenv("GITHUB_EVENT_NAME", event)
	t.Setenv("GITHUB_EVENT_PATH", eventPath)
	cmd := exec.CommandContext(t.Context(), "bash")
	cmd.Stdin = strings.NewReader(ciPlanScript)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	plan := make(map[string]string)
	for line := range strings.SplitSeq(strings.TrimSpace(string(out)), "\n") {
		if key, value, ok := strings.Cut(line, "="); ok {
			plan[key] = value
		}
	}
	return plan, err
}

// Task: TASK-0349 AC-01
// Coordinator addition: draft-only path filtering, with a real PR-base diff.
func TestDraftPathFilters(t *testing.T) {
	for _, tc := range []struct {
		path               string
		install, root, e2e bool
	}{
		{"docs/dev/readme.md", false, false, false},
		{"deploy/install/install.sh", true, true, false},
		{"deploy/install/test/install.bats", true, true, false},
		{"packaging/halvo/postinst", true, false, false},
		{"test/install/case.bats", true, false, false},
		{"deploy/compose.yaml", false, true, false},
		{"internal/daemon/fs/file.go", false, true, true},
		{"internal/shared/tokens/token.go", false, true, true},
		{"internal/panel/auth/auth.go", false, true, true},
		{"internal/panel/platform/updates/helper/systemd_test.go", false, true, true},
		{"cmd/halvo/main.go", false, true, true},
		{"cmd/halvod/main.go", false, true, true},
		{"contracts/openapi/daemon.yaml", false, true, true},
		{"gen/daemonapi/api.go", false, true, true},
		{"test/images/Dockerfile", false, false, true},
		{"test/eggs/paper.json", false, false, true},
		{"go.mod", false, true, true},
		{"go.sum", false, true, true},
		{"Taskfile.yml", true, true, true},
		{"taskfiles/release.yml", true, true, true},
		{"package.json", false, false, true},
		{"pnpm-lock.yaml", false, false, true},
		{"pnpm-workspace.yaml", false, false, true},
		{".nvmrc", false, false, true},
		{"tools/ci/prepare-host.sh", false, true, true},
		{"tools/ci/another-helper.sh", false, true, true},
		{"tools/accheck/run.go", false, true, true},
		{"tools/binaries/main.go", false, true, true},
		{"tools/release/ci-plan.sh", true, true, true},
		{".github/workflows/scripts/docker-userns.sh", true, true, true},
		{".github/workflows/scripts/docker-userland-proxy.sh", true, true, true},
		{".github/workflows/ci.yml", false, true, true},
		{".github/CODEOWNERS", false, true, true},
		{"deploy/compose/up.sh", true, true, false},
		{"deploy/compose/README.md", false, true, false},
		{"web/app/long name\ncomponent.tsx", false, false, true},
		{"test/e2e/specs/install.spec.ts", false, false, true},
		{"internal-other/daemon.go", false, false, false},
	} {
		t.Run(tc.path, func(t *testing.T) {
			plan, err := executeCIPlan(t, "pull_request", true, "", []string{tc.path})
			if err != nil {
				t.Fatal(err)
			}
			for key, want := range map[string]bool{"install_scripts": tc.install, "daemon_root": tc.root, "e2e": tc.e2e} {
				if plan[key] != fmt.Sprint(want) {
					t.Errorf("%s = %s, want %t", key, plan[key], want)
				}
			}
		})
	}
	for _, event := range []string{"pull_request", "push", "schedule", "workflow_dispatch"} {
		plan, err := executeCIPlan(t, event, false, "", []string{"docs/dev/readme.md"})
		if err != nil {
			t.Fatal(err)
		}
		for _, key := range []string{"install_scripts", "daemon_root", "e2e"} {
			if plan[key] != "true" {
				t.Errorf("full %s filtered %s", event, key)
			}
		}
	}
}

// Task: TASK-0349 AC-04
func TestDraftEggTriggerPaths(t *testing.T) {
	wf := readDraftWorkflow(t, "e2e-eggs.yml")
	var pr struct {
		Paths []string `yaml:"paths"`
	}
	on := wf.On["pull_request"]
	if err := on.Decode(&pr); err != nil {
		t.Fatal(err)
	}
	if len(pr.Paths) == 0 {
		t.Fatal("missing online-egg trigger paths")
	}
	var excluded []string
	for _, pattern := range pr.Paths {
		if strings.HasPrefix(pattern, "!") {
			excluded = append(excluded, pattern)
			continue // starts nothing
		}
		t.Run(pattern, func(t *testing.T) {
			path := strings.ReplaceAll(pattern, "**", "fixture/file")
			path = strings.ReplaceAll(path, "*", "fixture")
			plan, err := executeCIPlan(t, "pull_request", true, "", []string{path})
			if err != nil {
				t.Fatal(err)
			}
			if plan["e2e"] != "true" {
				t.Errorf("online-egg trigger %q was filtered out by the draft plan", pattern)
			}
		})
	}
	// TASK-0626: a change the suite cannot notice does not start it. Every
	// exclusion is reviewed here; the sample paths below cannot cover them all.
	if want := []string{"!**/*.md", "!**/*_test.go", "!test/e2e/**/*.test.ts", "!test/e2e/a11y/**", "!test/e2e/specs/**"}; !slices.Equal(excluded, want) {
		t.Errorf("e2e-eggs.yml excludes %q, reviewed are %q", excluded, want)
	}
	for path, want := range map[string]bool{
		"contracts/openapi/panel.yaml":               true,
		"cmd/halvod/main.go":                         true,
		"internal/panel/eggs/import.go":              true,
		"internal/panel/servers/query.sql":           true,
		"internal/daemon/docker/create.go":           true,
		"test/images/fake/Dockerfile":                true,
		"test/eggs/paper.json":                       true,
		"test/e2e/harness/run-state.ts":              true,
		"test/e2e/playwright.config.ts":              true,
		"test/e2e/specs/m1-flow.spec.ts":             true,
		"test/e2e/specs/eggs-online.spec.ts":         true,
		"test/e2e/specs/resources-online.spec.ts":    true,
		"test/e2e/specs/artifacts.spec.ts":           true,
		"Taskfile.yml":                               true,
		".github/workflows/e2e-eggs.yml":             true,
		".github/workflows/scripts/docker-userns.sh": true,
		".github/workflows/ci.yml":                   false,
		".github/workflows/release-gates.yml":        false,
		"internal/daemon/docker/create_test.go":      false,
		"internal/panel/eggs/README.md":              false,
		"test/e2e/harness/ci-runner.test.ts":         false,
		"test/e2e/a11y/pages.spec.ts":                false,
		"test/e2e/specs/backups-flow.spec.ts":        false,
		"docs/dev/ci.md":                             false,
		"web/src/main.tsx":                           false,
	} {
		if got := triggersOn(pr.Paths, path); got != want {
			t.Errorf("online eggs start for %s: got %v, want %v", path, got, want)
		}
	}
	// The specs the suite runs must never be excluded.
	config, err := os.ReadFile(filepath.Join(repoRoot, "test", "e2e", "playwright.config.ts"))
	if err != nil {
		t.Fatal(err)
	}
	online := regexp.MustCompile(`[a-z0-9-]+-online\\\.spec\\\.ts`).FindAllString(string(config), -1)
	if len(online) != 3 {
		t.Errorf("playwright.config.ts names %d online specs, want 3: %q", len(online), online)
	}
	for _, spec := range append(online, `m1-flow\.spec\.ts`, `artifacts\.spec\.ts`) {
		if !triggersOn(pr.Paths, "test/e2e/specs/"+strings.ReplaceAll(spec, `\`, "")) {
			t.Errorf("a change to %s, which the online suite runs, does not start it", spec)
		}
	}
}

// triggersOn evaluates a workflow path filter: the last pattern that matches
// decides, "!" excludes, "*" stops at a slash and "**" does not.
func triggersOn(patterns []string, path string) bool {
	matched := false
	for _, pattern := range patterns {
		glob, exclude := strings.CutPrefix(pattern, "!")
		expr := regexp.QuoteMeta(glob)
		expr = strings.ReplaceAll(expr, `\*\*/`, "(?:.*/)?")
		expr = strings.ReplaceAll(expr, `\*\*`, ".*")
		expr = strings.ReplaceAll(expr, `\*`, "[^/]*")
		if regexp.MustCompile("^" + expr + "$").MatchString(path) {
			matched = !exclude
		}
	}
	return matched
}

// Task: TASK-0349 AC-04
func TestDraftPlanFailsClosed(t *testing.T) {
	for _, base := range []string{"not-a-commit", strings.Repeat("a", 40)} {
		plan, err := executeCIPlan(t, "pull_request", true, base, nil)
		if err == nil || len(plan) > 0 {
			t.Fatalf("bad base %q produced plan %v, err %v", base, plan, err)
		}
	}
}

// Task: TASK-0349 AC-04
func TestDraftPathFilterWiring(t *testing.T) {
	for _, name := range []string{"ci.yml", "e2e-eggs.yml"} {
		wf := readDraftWorkflow(t, name)
		planner := wf.Jobs["changes"]
		if planner.If != forkGuard {
			t.Fatalf("%s: planner lost fork guard", name)
		}
		found := false
		for _, step := range planner.Steps {
			if step.Run == `bash tools/release/ci-plan.sh >> "$GITHUB_OUTPUT"` {
				found = true
			}
		}
		if !found {
			t.Fatalf("%s does not run the shared planner", name)
		}
		for _, key := range []string{"install_scripts", "daemon_root", "e2e", "distro", "root_matrix", "tier_matrix", "egg_userns"} {
			if planner.Outputs[key] != "${{ steps.plan.outputs."+key+" }}" {
				t.Errorf("%s missing planner output %s", name, key)
			}
		}
		for jobName, job := range wf.Jobs {
			key := ""
			switch {
			case jobName == "install-scripts":
				key = "install_scripts"
			case jobName == "daemon-root":
				key = "daemon_root"
			case strings.HasPrefix(jobName, "e2e"):
				key = "e2e"
			}
			if key == "" {
				continue
			}
			if want := forkGuard + " && (needs.changes.outputs." + key + " == 'true')"; job.If != want {
				t.Errorf("%s/%s condition %q, want %q", name, jobName, job.If, want)
			}
			needs := []string{job.Needs.Value}
			if job.Needs.Kind == yaml.SequenceNode {
				if err := job.Needs.Decode(&needs); err != nil {
					t.Fatal(err)
				}
			}
			if !slices.Contains(needs, "changes") {
				t.Errorf("%s/%s does not depend on changes", name, jobName)
			}
		}
	}
}

// Task: TASK-0349 AC-02
func TestDraftWorkflowTriggers(t *testing.T) {
	for _, name := range []string{"ci.yml", "e2e-eggs.yml", "release-gates.yml"} {
		wf := readDraftWorkflow(t, name)
		var pr struct {
			Types []string `yaml:"types"`
		}
		on := wf.On["pull_request"]
		if err := on.Decode(&pr); err != nil {
			t.Fatal(err)
		}
		for _, event := range []string{"opened", "synchronize", "reopened", "ready_for_review", "converted_to_draft"} {
			if !slices.Contains(pr.Types, event) {
				t.Errorf("%s does not run on pull_request.%s", name, event)
			}
		}
	}
	ci := readDraftWorkflow(t, "ci.yml")
	var ciPR struct {
		Types []string `yaml:"types"`
	}
	ciOn := ci.On["pull_request"]
	if err := ciOn.Decode(&ciPR); err != nil {
		t.Fatal(err)
	}
	// TASK-0350: retargeting a PR (edited, changes.base.ref) starts a run.
	if !slices.Contains(ciPR.Types, "edited") {
		t.Error("ci.yml does not run on pull_request.edited")
	}
	for _, event := range []string{"push", "workflow_dispatch"} {
		if _, ok := ci.On[event]; !ok {
			t.Errorf("ci.yml lost trigger %s", event)
		}
	}
	eggs := readDraftWorkflow(t, "e2e-eggs.yml")
	for _, event := range []string{"schedule", "workflow_dispatch"} {
		if _, ok := eggs.On[event]; !ok {
			t.Errorf("e2e-eggs.yml missing full-run trigger %s", event)
		}
	}
}

// Task: TASK-0349 AC-03
// Task: TASK-0349 AC-04
func TestDraftACCoverageSkipsOnlyDrafts(t *testing.T) {
	wf := readDraftWorkflow(t, "ci.yml")
	coverage := wf.Jobs["ac-coverage"]
	// TASK-0350: !cancelled() keeps the required check from passing as
	// "skipped" when a test job failed (SPEC-0015 D35).
	if want := forkGuard + " && (!cancelled() && (github.event_name != 'pull_request' || !github.event.pull_request.draft))"; coverage.If != want {
		t.Fatalf("ac-coverage condition = %q, want %q", coverage.If, want)
	}
	strict := `go run ./tools/accheck -results "${RUNNER_TEMP}/ac-results" -report "${RUNNER_TEMP}/ac-report.md"`
	found := false
	for _, step := range coverage.Steps {
		if strings.Contains(step.Run, "go run ./tools/accheck") {
			found = true
			if step.Run != strict {
				t.Fatalf("full-run aggregation changed: %q", step.Run)
			}
		}
	}
	if !found {
		t.Fatal("missing strict AC aggregation")
	}
	for name, job := range wf.Jobs {
		if name != "ac-coverage" && strings.Contains(job.If, "pull_request.draft") {
			t.Errorf("unrelated job %s is draft-gated", name)
		}
	}
}

// Task: TASK-0350 AC-02
// Retargeting a ready PR to main without a new commit (pull_request.edited
// with changes.base.ref) starts a run whose evidence gates block: the
// blocking switch reads the current base branch, no job skips an edited
// event, and the planner gives a non-draft PR the full matrices.
func TestRetargetToMainStartsBlockingRun(t *testing.T) {
	root, err := os.OpenRoot(filepath.Join(repoRoot, ".github", "workflows"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }()
	data, err := root.ReadFile("ci.yml")
	if err != nil {
		t.Fatal(err)
	}
	var wf struct {
		Env  map[string]string `yaml:"env"`
		Jobs map[string]struct {
			If string `yaml:"if"`
		} `yaml:"jobs"`
	}
	if err := yaml.Unmarshal(data, &wf); err != nil {
		t.Fatal(err)
	}
	blocking := wf.Env["HALVO_EVIDENCE_BLOCKING"]
	for _, part := range []string{"github.base_ref == 'main'", "!github.event.pull_request.draft", "startsWith(github.ref, 'refs/tags/v')", "inputs.evidence"} {
		if !strings.Contains(blocking, part) {
			t.Errorf("HALVO_EVIDENCE_BLOCKING lacks %q: %q", part, blocking)
		}
	}
	for name, job := range wf.Jobs {
		// Skipping on an edit would report the job as passed over an
		// earlier failure of the same check.
		if strings.Contains(job.If, "github.event.action") || strings.Contains(job.If, "changes.base") {
			t.Errorf("job %s depends on the edit kind: %q", name, job.If)
		}
	}
	plan, err := executeCIPlan(t, "pull_request", false, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	for key, want := range map[string]string{"install_scripts": "true", "daemon_root": "true", "e2e": "true", "distro": `["ubuntu:24.04","ubuntu:26.04","debian:12","debian:13"]`} {
		if plan[key] != want {
			t.Errorf("retargeted ready PR plan %s = %q, want %q", key, plan[key], want)
		}
	}
}

// The accessibility gate runs in parallel parts. A missing part would skip
// its tests without a red check, so the parts must be 1/n to n/n.
func TestAccessibilityPartsAreComplete(t *testing.T) {
	job, ok := readDraftWorkflow(t, "release-gates.yml").Jobs["a11y"]
	if !ok {
		t.Fatal("release-gates.yml has no a11y job")
	}
	parts, ok := job.Strategy.Matrix["shard"].([]any)
	if !ok || len(parts) == 0 || len(job.Strategy.Matrix) != 1 {
		t.Fatalf("matrix = %v, want only a list of shards", job.Strategy.Matrix)
	}
	for i, part := range parts {
		if want := fmt.Sprintf("%d/%d", i+1, len(parts)); part != want {
			t.Errorf("part %d is %v, want %s", i+1, part, want)
		}
	}
	if !slices.ContainsFunc(job.Steps, func(s workflowStep) bool {
		return s.Run == "task a11y SHARD=${{ matrix.shard }}"
	}) {
		t.Error("the a11y job does not pass its part to task a11y")
	}
}
