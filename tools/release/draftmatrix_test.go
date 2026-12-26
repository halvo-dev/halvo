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
				plan, err := executeCIPlan(t, event.name, event.draft)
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
			// Stale draft data must not reduce a full event.
			plan, err := executeCIPlan(t, tc.event, true)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(plan, want) {
				t.Fatalf("full plan = %v, want %v", plan, want)
			}
		})
	}
}

func executeCIPlan(t *testing.T, event string, draft bool) (map[string]string, error) {
	t.Helper()
	payload, err := json.Marshal(map[string]any{"pull_request": map[string]any{"draft": draft}})
	if err != nil {
		t.Fatal(err)
	}
	return runCIPlan(t, event, string(payload))
}

func runCIPlan(t *testing.T, event, payload string) (map[string]string, error) {
	t.Helper()
	eventPath := filepath.Join(t.TempDir(), "event.json")
	writeFile(t, eventPath, payload)
	t.Setenv("GITHUB_EVENT_NAME", event)
	t.Setenv("GITHUB_EVENT_PATH", eventPath)
	cmd := exec.CommandContext(t.Context(), "bash")
	cmd.Stdin = strings.NewReader(ciPlanScript)
	out, err := cmd.CombinedOutput()
	plan := make(map[string]string)
	for line := range strings.SplitSeq(strings.TrimSpace(string(out)), "\n") {
		if key, value, ok := strings.Cut(line, "="); ok {
			plan[key] = value
		}
	}
	return plan, err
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
		}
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
//
// Without a readable draft flag there is no matrix, so no job of it starts.
// The changed paths belong to tools/ci/testselect since TASK-0627; its tests
// refuse a bad base commit.
func TestDraftPlanFailsClosed(t *testing.T) {
	for name, event := range map[string]string{
		"no pull request": "{}",
		"no draft flag":   `{"pull_request":{}}`,
		"text as flag":    `{"pull_request":{"draft":"false"}}`,
		"no JSON":         "draft",
	} {
		if plan, err := runCIPlan(t, "pull_request", event); err == nil || len(plan) > 0 {
			t.Errorf("%s: plan %v, err %v", name, plan, err)
		}
	}
}

// Task: TASK-0349 AC-04
// Task: TASK-0627 AC-01
//
// Two planners, one job: ci-plan.sh gives the matrices, tools/ci/testselect
// the jobs. The jobs' own conditions are checked in tools/ci/testselect
// (TestPlannedJobsMatchTheWorkflows).
func TestPlannerWiring(t *testing.T) {
	const matrices, jobs = `bash tools/release/ci-plan.sh >> "$GITHUB_OUTPUT"`, "go run ./tools/ci/testselect plan"
	matrix := func(key string) string { return "${{ steps.plan.outputs." + key + " }}" }
	for name, tc := range map[string]struct {
		steps   []string
		outputs map[string]string
	}{
		"ci.yml": {[]string{matrices, jobs}, map[string]string{
			"distro": matrix("distro"), "root_matrix": matrix("root_matrix"), "tier_matrix": matrix("tier_matrix"),
			"full": "${{ steps.jobs.outputs.full }}", "jobs": "${{ steps.jobs.outputs.jobs }}",
			"go_cache": "${{ steps.jobs.outputs.go_cache }}",
		}},
		"e2e-eggs.yml":      {[]string{matrices}, map[string]string{"egg_userns": matrix("egg_userns")}},
		"release-gates.yml": {[]string{jobs}, map[string]string{"jobs": "${{ steps.jobs.outputs.jobs }}"}},
	} {
		wf := readDraftWorkflow(t, name)
		planner := wf.Jobs["changes"]
		if planner.If != forkGuard {
			t.Fatalf("%s: planner lost fork guard", name)
		}
		var got []string
		for _, step := range planner.Steps {
			if step.Run != "" {
				got = append(got, step.Run)
			}
		}
		if !slices.Equal(got, tc.steps) {
			t.Errorf("%s: planner runs %q, want %q", name, got, tc.steps)
		}
		if !reflect.DeepEqual(planner.Outputs, tc.outputs) {
			t.Errorf("%s: planner outputs %v, want %v", name, planner.Outputs, tc.outputs)
		}
		for jobName, job := range wf.Jobs {
			if len(job.Strategy.Matrix) == 0 {
				continue
			}
			for _, value := range job.Strategy.Matrix {
				text, ok := value.(string)
				if ok && strings.Contains(text, "needs.changes.outputs.") && !strings.Contains(needList(t, job.Needs), " changes ") {
					t.Errorf("%s/%s does not depend on changes", name, jobName)
				}
			}
		}
	}
}

func needList(t *testing.T, node yaml.Node) string {
	t.Helper()
	needs := []string{node.Value}
	if node.Kind == yaml.SequenceNode {
		if err := node.Decode(&needs); err != nil {
			t.Fatal(err)
		}
	}
	return " " + strings.Join(needs, " ") + " "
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
		// TASK-0627: no `edited`; pull-request.yml checks an edited pull
		// request and refuses it after a changed base branch (TASK-0350).
		if want := []string{"opened", "synchronize", "reopened", "ready_for_review", "converted_to_draft"}; !slices.Equal(pr.Types, want) {
			t.Errorf("%s runs on the pull request events %v, want %v", name, pr.Types, want)
		}
	}
	ci := readDraftWorkflow(t, "ci.yml")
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
// Task: TASK-0627 AC-10
// A ready PR retargeted to main needs a new run (`task scope` in
// pull-request.yml is red until then, tools/ci/peerrun -into). The evidence
// gates of that run block: the switch reads the current base branch, no job
// depends on the kind of event, and the PR gets the full matrices.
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
	for _, part := range []string{"github.base_ref == 'main'", "!github.event.pull_request.draft", "startsWith(github.ref, 'refs/tags/v')", "inputs.evidence", "github.event_name == 'push' && github.ref == 'refs/heads/main'"} {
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
	plan, err := executeCIPlan(t, "pull_request", false)
	if err != nil {
		t.Fatal(err)
	}
	if want := `["ubuntu:24.04","ubuntu:26.04","debian:12","debian:13"]`; plan["distro"] != want {
		t.Errorf("retargeted ready PR plan distro = %q, want %q", plan["distro"], want)
	}
}

// Task: TASK-0630 AC-02
// Task: TASK-0630 AC-03
//
// The browser suite of the web app runs in parallel parts of one job of
// ci.yml, where a required check covers it, and in no other workflow. A
// missing part would skip its tests without a red check, so the parts must be
// 1/n to n/n. Each part has the same list of tests: HALVO_A11Y_ENGINES puts
// the WebKit and Firefox tests first, so part 1 needs these browsers.
func TestAccessibilityPartsAreComplete(t *testing.T) {
	workflows, err := filepath.Glob(filepath.Join("..", "..", ".github", "workflows", "*.yml"))
	if err != nil || len(workflows) == 0 {
		t.Fatalf("no workflows: %v", err)
	}
	for _, file := range workflows {
		for name, job := range readDraftWorkflow(t, filepath.Base(file)).Jobs {
			if filepath.Base(file) == "ci.yml" && name == "a11y" {
				continue
			}
			for _, s := range job.Steps {
				if strings.Contains(s.Run, "task a11y") || strings.Contains(s.Run, "a11y/playwright.config.ts") {
					t.Errorf("%s: job %s runs the browser suite a second time", filepath.Base(file), name)
				}
			}
		}
	}
	job, ok := readDraftWorkflow(t, "ci.yml").Jobs["a11y"]
	if !ok {
		t.Fatal("ci.yml has no a11y job")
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
		return s.Run == "task a11y SHARD=${{ matrix.shard }}" && s.Env["HALVO_A11Y_ENGINES"] == "all"
	}) {
		t.Error("the a11y job does not pass its part and every browser engine to task a11y")
	}
	if !slices.ContainsFunc(job.Steps, func(s workflowStep) bool {
		return s.Run == "bash tools/ci/install-chromium.sh webkit firefox"
	}) {
		t.Error("the a11y job does not install WebKit and Firefox")
	}
	// The variable and the browsers have no effect when the config drops the
	// projects: the suite would lose tests and stay green.
	config, err := os.ReadFile(filepath.Join("..", "..", "test", "e2e", "a11y", "playwright.config.ts"))
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range []string{
		`if (process.env.HALVO_A11Y_ENGINES === "all") engines.push("mock-webkit", "mock-firefox");`,
		"    ...editors,",
	} {
		if !slices.Contains(strings.Split(string(config), "\n"), line) {
			t.Errorf("a11y/playwright.config.ts does not run WebKit and Firefox: it has no line %q", line)
		}
	}
}
