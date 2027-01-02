package ci_test

import (
	"fmt"
	"go/build/constraint"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"go.yaml.in/yaml/v4"
)

type limitedStep struct {
	ID      string
	Name    string
	Uses    string
	Run     string
	With    map[string]yaml.Node
	Timeout int `yaml:"timeout-minutes"`
	// Any value counts, also one that is always true or false today.
	If              yaml.Node
	ContinueOnError yaml.Node `yaml:"continue-on-error"`
}

type limitedWorkflow struct {
	On          map[string]yaml.Node
	Env         map[string]string
	Concurrency yaml.Node
	Permissions map[string]string
	Jobs        map[string]struct {
		Name            string
		If              string
		Permissions     yaml.Node
		Needs           yaml.Node // a string or a list
		Outputs         map[string]string
		Timeout         int       `yaml:"timeout-minutes"`
		ContinueOnError yaml.Node `yaml:"continue-on-error"`
		Steps           []limitedStep
	}
}

func readLimitedWorkflow(t *testing.T, name string) limitedWorkflow {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", ".github", "workflows", filepath.Base(name)))
	if err != nil {
		t.Fatal(err)
	}
	var workflow limitedWorkflow
	if err := yaml.Unmarshal(data, &workflow); err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	return workflow
}

func workflowFiles(t *testing.T) []string {
	t.Helper()
	files, err := filepath.Glob(filepath.Join("..", "..", ".github", "workflows", "*.yml"))
	if err != nil || len(files) == 0 {
		t.Fatalf("no workflows: %v", err)
	}
	return files
}

var (
	// setupActions download a toolchain; they retry on their own.
	setupActions = regexp.MustCompile(`^(actions/setup-(go|node)|go-task/setup-task|pnpm/action-setup)@`)
	// networkSetup matches a command that downloads tools or packages.
	// `go run ./tools/binaries fetch` is absent: the program itself limits
	// each download, its attempts and its stalls (internal/shared/binaries).
	networkSetup = regexp.MustCompile(`tools/ci/(prepare-host|apt-install|install-chromium|oracle-git)\.sh|\b(curl|wget|apt-get|go install|pnpm install|playwright install)\b|\btask (web:install|vuln|license:audit|audit:bots|release:sbom)\b`)
	retried      = regexp.MustCompile(`tools/ci/(prepare-host|apt-install|install-chromium|oracle-git)\.sh|for attempt in 1 2 3; do|--retry 3 `)
	// pnpm and the audits retry each request on their own.
	ownRetry = regexp.MustCompile(`^(pnpm install --frozen-lockfile|task (web:install|vuln|license:audit|audit:bots))$`)
	// tools/licaudit/syft.sh downloads Syft without a second attempt.
	noRetry = regexp.MustCompile(`^task release:sbom$`)
)

// Task: TASK-0626 AC-02
//
// A mirror that stopped answering held a job until its 90-minute limit, and
// a job without a limit until GitHub's six hours. release-candidate.yml has
// limits per job only, because tools/release allows no other step fields
// (checks.go), and release.yml shares its build steps (TASK-0627).
func TestJobsAndNetworkStepsHaveTimeLimits(t *testing.T) {
	steps := 0
	for _, file := range workflowFiles(t) {
		name := filepath.Base(file)
		for jobName, job := range readLimitedWorkflow(t, name).Jobs {
			if job.Timeout < 1 || job.Timeout > 180 {
				t.Errorf("%s: job %s needs timeout-minutes between 1 and 180, has %d", name, jobName, job.Timeout)
			}
			if name == "release-candidate.yml" || name == "release.yml" {
				continue
			}
			for i, step := range job.Steps {
				run := strings.TrimSpace(step.Run)
				if step.Name == "Run the evidence harness" && strings.Contains(run, "timeout -k 10 300 task web:install\n") {
					continue // the suite itself, with its one download limited inside
				}
				if !setupActions.MatchString(step.Uses) && !networkSetup.MatchString(run) {
					continue
				}
				steps++
				where := fmt.Sprintf("%s: job %s step %d (%s%s)", name, jobName, i+1, step.Uses, strings.SplitN(run, "\n", 2)[0])
				most := 20
				if strings.HasPrefix(run, "bash tools/ci/install-chromium.sh") {
					most = 35 // a throttled mirror needed 19 minutes for its packages
				}
				if step.Timeout < 1 || step.Timeout > most || step.Timeout >= job.Timeout && job.Timeout > 5 {
					t.Errorf("%s needs a time limit below its job's %d minutes and of at most %d, has %d", where, job.Timeout, most, step.Timeout)
				}
				if run != "" && !retried.MatchString(run) && !ownRetry.MatchString(run) && !noRetry.MatchString(run) {
					t.Errorf("%s needs a bounded retry", where)
				}
			}
		}
	}
	if steps < 100 {
		t.Errorf("found only %d network setup steps; the matcher is stale", steps)
	}
}

// Task: TASK-0626 AC-01
//
// With always() a job of a cancelled run still waits for a runner, and the
// concurrency group of the run stays taken until it had one.
func TestCancelledRunsLeaveTheirConcurrencyGroup(t *testing.T) {
	groups := 0
	for _, file := range workflowFiles(t) {
		workflow := readLimitedWorkflow(t, filepath.Base(file))
		if workflow.Concurrency.Kind == 0 {
			continue
		}
		groups++
		for name, job := range workflow.Jobs {
			if strings.Contains(job.If, "always()") {
				t.Errorf("%s: job %s uses always(); !cancelled() also runs after failed and skipped jobs", filepath.Base(file), name)
			}
		}
	}
	if groups < 5 {
		t.Errorf("found %d workflows with a concurrency group, want ci, e2e-eggs, pull-request, release-gates and release-candidate", groups)
	}
}

// Task: TASK-0626 AC-04
//
// A test behind halvo_restic runs in the restic jobs only, so a package
// missing from their lists would run nowhere, and so would a file whose other
// tags the listing job does not set.
func TestResticJobsCoverTaggedPackages(t *testing.T) {
	restic := regexp.MustCompile(`(?m)^//go:build .*\bhalvo_restic\b.*$`)
	tagged := map[string]map[string]constraint.Expr{} // package, file
	root := filepath.Join("..", "..")
	for _, tree := range []string{"cmd", "deploy", "gen", "internal", "test", "tools"} {
		err := filepath.WalkDir(filepath.Join(root, tree), func(path string, entry os.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if entry.IsDir() && entry.Name() == "node_modules" {
				return filepath.SkipDir
			}
			if entry.IsDir() || filepath.Ext(path) != ".go" {
				return nil
			}
			data, err := os.ReadFile(path) //nolint:gosec // Go files of this repository
			if err != nil {
				return err
			}
			if line := restic.Find(data); line != nil {
				dir, err := filepath.Rel(root, filepath.Dir(path))
				if err != nil {
					return err
				}
				expr, err := constraint.Parse(string(line))
				if err != nil {
					return fmt.Errorf("%s: %w", path, err)
				}
				pkg := "./" + filepath.ToSlash(dir)
				if tagged[pkg] == nil {
					tagged[pkg] = map[string]constraint.Expr{}
				}
				tagged[pkg][entry.Name()] = expr
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	covered := map[string]string{}
	for name, job := range readLimitedWorkflow(t, "ci.yml").Jobs {
		for _, step := range job.Steps {
			_, args, found := strings.Cut(step.Run, " ./tools/ci/testselect go ")
			options, packages, listed := strings.Cut(args, "-- ")
			if !found || !listed || !strings.Contains(options, "halvo_restic") {
				continue
			}
			fields := strings.Fields(options)
			tags := append(strings.Split(fields[slices.Index(fields, "-tags")+1], ","), "linux", "unix", "amd64", "cgo")
			for _, pkg := range strings.Fields(packages) {
				for file, expr := range tagged[pkg] {
					if !expr.Eval(func(tag string) bool { return slices.Contains(tags, tag) }) {
						t.Errorf("%s runs %s without %s, which needs %s", name, pkg, file, expr)
					}
				}
				if other := covered[pkg]; other != "" {
					t.Errorf("%s is in both %s and %s", pkg, other, name)
				}
				covered[pkg] = name
			}
		}
	}
	got, want := slices.Sorted(maps.Keys(covered)), slices.Sorted(maps.Keys(tagged))
	if len(want) == 0 || !slices.Equal(got, want) {
		t.Errorf("restic jobs run %v, the packages with halvo_restic files are %v", got, want)
	}
}

// Task: TASK-0626 AC-06
//
// Every e2e task starts with the harness unit tests. The job that
// HALVO_CI_HARNESS_JOB names must exist, run them, and run whenever another
// job leaves them to it.
func TestHarnessUnitTestsRunInOneJob(t *testing.T) {
	workflow := readLimitedWorkflow(t, "ci.yml")
	owner := workflow.Env["HALVO_CI_HARNESS_JOB"]
	job, ok := workflow.Jobs[owner]
	if !ok {
		t.Fatalf("ci.yml leaves the harness unit tests to %q, which is no job", owner)
	}
	if !slices.ContainsFunc(job.Steps, func(s limitedStep) bool { return s.Run == "task e2e" }) {
		t.Errorf("job %s does not run `task e2e`", owner)
	}
	if job.If != planned(owner) {
		t.Errorf("job %s does not follow the CI plan: %q", owner, job.If)
	}
	// TASK-0627: the plan never names another e2e job without this one
	// (tools/ci/testselect TestPlanInvariants).
	others := 0
	for name, other := range workflow.Jobs {
		for _, step := range other.Steps {
			if name == owner || !strings.HasPrefix(step.Run, "task e2e:") {
				continue
			}
			others++
			if other.If != planned(name) {
				t.Errorf("job %s can run without %s, and then nothing runs the harness unit tests: %q", name, owner, other.If)
			}
		}
	}
	if others < 9 {
		t.Errorf("found %d other e2e jobs; the matcher is stale", others)
	}
	// A job, a step or a script that sets the variable again would switch the
	// tests off unnoticed, so only the two workflow-level settings may name it.
	for _, file := range workflowFiles(t) {
		data, err := os.ReadFile(file) //nolint:gosec // workflows of this repository
		if err != nil {
			t.Fatal(err)
		}
		named, want := 0, 0
		for line := range strings.Lines(string(data)) {
			if !strings.HasPrefix(strings.TrimSpace(line), "#") && strings.Contains(line, "HALVO_CI_HARNESS_JOB") {
				named++
			}
		}
		if name := filepath.Base(file); name == "ci.yml" || name == "e2e-eggs.yml" {
			want = 1
		}
		if named != want {
			t.Errorf("%s names HALVO_CI_HARNESS_JOB in %d lines, want %d", filepath.Base(file), named, want)
		}
	}
	online := readLimitedWorkflow(t, "e2e-eggs.yml")
	if eggs := online.Env["HALVO_CI_HARNESS_JOB"]; eggs != "${{ github.event_name == 'pull_request' && 'none' || '' }}" {
		t.Errorf("e2e-eggs.yml may leave the harness unit tests to ci.yml on pull requests only, has %q", eggs)
	}
	// Outside of pull requests they run there in every job, and need the browser.
	suites := 0
	for name, job := range online.Jobs {
		suite := slices.IndexFunc(job.Steps, func(s limitedStep) bool { return strings.HasPrefix(s.Run, "task e2e:") })
		if suite < 0 {
			continue
		}
		suites++
		if !slices.ContainsFunc(job.Steps[:suite], func(s limitedStep) bool { return s.Run == "bash tools/ci/install-chromium.sh" }) {
			t.Errorf("e2e-eggs.yml: job %s runs the harness unit tests without the browser", name)
		}
	}
	if suites != 2 {
		t.Errorf("found %d suites in e2e-eggs.yml, want 2; the matcher is stale", suites)
	}
}

// Task: TASK-0627 AC-10
//
// A cache restored into a release build could carry content of another run.
// egg-catalog.yml builds the catalog that is signed offline.
// setup-node restores one on its own unless it is told not to.
func TestReleaseWorkflowsRestoreNoCache(t *testing.T) {
	setups := 0
	for _, name := range []string{"release.yml", "release-candidate.yml", "release-evidence.yml", "egg-catalog.yml"} {
		for jobName, job := range readLimitedWorkflow(t, name).Jobs {
			for _, step := range job.Steps {
				where := fmt.Sprintf("%s: job %s: %s", name, jobName, step.Uses)
				input := ""
				switch action, _, _ := strings.Cut(step.Uses, "@"); {
				case strings.HasPrefix(action, "actions/cache"):
					t.Errorf("%s restores a cache", where)
				case action == "actions/setup-go":
					input = "cache"
				case action == "actions/setup-node":
					input = "package-manager-cache"
					if _, ok := step.With["cache"]; ok {
						t.Errorf("%s restores a cache", where)
					}
				case action == "pnpm/action-setup":
					if _, ok := step.With["cache"]; ok {
						t.Errorf("%s restores a cache", where)
					}
				}
				if input == "" {
					continue
				}
				setups++
				if value := step.With[input]; value.Value != "false" {
					t.Errorf("%s must set %s: false, has %q", where, input, value.Value)
				}
			}
		}
	}
	if setups < 11 {
		t.Errorf("found only %d toolchain setups; the matcher is stale", setups)
	}
}

// Task: TASK-0626 AC-06
//
// Each of these checks runs in one place only, so a condition or a tolerated
// failure on its step or on the job would leave the change without it. The
// condition of each job is pinned elsewhere: TestRequiredGatesFollowThePlan
// and, for every planned job, tools/ci/testselect.
func TestChecksThatRunOnceAlwaysCount(t *testing.T) {
	for _, tc := range []struct{ workflow, job, run string }{
		{"ci.yml", "go-lint", "task lint"},
		{"ci.yml", "go-lint", "task vuln"},
		{"ci.yml", "go-lint", "go run ./tools/ci/testselect vet"}, // TASK-0705 AC-03
		{"ci.yml", "go-attack", "task attack"},
		{"ci.yml", "web", "task web:check"},
		{"ci.yml", "a11y", "task a11y SHARD=${{ matrix.shard }}"},
		{"release-gates.yml", "release-gates", "task license:audit"},
	} {
		found := 0
		job := readLimitedWorkflow(t, tc.workflow).Jobs[tc.job]
		if job.ContinueOnError.Kind != 0 {
			t.Errorf("%s: job %s must not have continue-on-error", tc.workflow, tc.job)
		}
		for _, step := range job.Steps {
			if strings.TrimSpace(step.Run) != tc.run {
				continue
			}
			found++
			if step.If.Kind != 0 || step.ContinueOnError.Kind != 0 {
				t.Errorf("%s: job %s: `%s` must have neither if nor continue-on-error", tc.workflow, tc.job, tc.run)
			}
		}
		if found != 1 {
			t.Errorf("%s: job %s runs `%s` in %d steps, want 1", tc.workflow, tc.job, tc.run, found)
		}
	}
	// Coverage also reports after a failed or skipped test job; as "skipped"
	// it would look passed (TASK-0350).
	want := "(github.event_name != 'pull_request' || github.event.pull_request.head.repo.full_name == github.repository) && (!cancelled() && (github.event_name != 'pull_request' || !github.event.pull_request.draft))"
	if got := readLimitedWorkflow(t, "ci.yml").Jobs["ac-coverage"].If; got != want {
		t.Errorf("ac-coverage runs if %q, want %q", got, want)
	}
}

// Task: TASK-0627 AC-01
// Task: TASK-0627 AC-07
//
// Both workflows make their own plan and have a manual run for any branch. An
// error in the plan fails the run: no tolerated failure, no condition and no
// other command in that step.
func TestPlanStepBlocks(t *testing.T) {
	for _, name := range []string{"ci.yml", "release-gates.yml"} {
		workflow := readLimitedWorkflow(t, name)
		if _, ok := workflow.On["workflow_dispatch"]; !ok {
			t.Errorf("%s has no manual run", name)
		}
		found := 0
		for _, step := range workflow.Jobs["changes"].Steps {
			if step.ContinueOnError.Kind != 0 || step.If.Kind != 0 {
				t.Errorf("%s: a step of the CI plan has an if or a continue-on-error: %q", name, step.Name)
			}
			if strings.Contains(step.Run, "testselect") {
				found++
				if step.Run != "go run ./tools/ci/testselect plan" {
					t.Errorf("%s: the plan step runs %q", name, step.Run)
				}
			}
		}
		if found != 1 {
			t.Errorf("%s has %d plan steps, want 1", name, found)
		}
	}
}

// Task: TASK-0627 AC-03
// Task: TASK-0627 AC-10
// Task: TASK-0629 AC-02
// Task: TASK-0629 AC-03
//
// A tolerated failure looks like a success to the required checks and to the
// verdict of a full run, so the two workflows that follow the CI plan may have
// only these: `continue-on-error`, or a command that hides its result with
// `||`. No job gets more than the read-only token; tools/accheck pins the one
// of ac-coverage and the harness tests the empty one of in-repo.
func TestResultsAndTokenOfPlannedWorkflows(t *testing.T) {
	const quarantine = "Report quarantined tests (one attempt)"
	for name, want := range map[string]struct{ tolerated, hidden []string }{
		"release-gates.yml": {},
		"ci.yml": {
			tolerated: []string{
				"ac-coverage: AC coverage of this run", // TestEvidenceGatesBlockOnFullRuns
				"ac-coverage: Same-commit e2e-eggs run",
				"ac-coverage: actions/download-artifact",
				"ac-coverage: actions/download-artifact",
				"go-tests-1: " + quarantine,
				"go-tests-2: " + quarantine,
				"go-tests-3: " + quarantine,
				"release-evidence: Threat model, walk-through and S-rule evidence", // the same test
			},
			// Each copies a report that may be missing into the summary.
			hidden: []string{"ac-coverage: Job summary", "fresh-vm: Job summary", "release-evidence: Job summary"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			workflow := readLimitedWorkflow(t, name)
			if len(workflow.Permissions) != 1 || workflow.Permissions["contents"] != "read" {
				t.Errorf("permissions %v, want contents: read", workflow.Permissions)
			}
			var tolerated, hidden []string
			for id, job := range workflow.Jobs {
				if job.Permissions.Kind != 0 && id != "ac-coverage" && id != "in-repo" {
					t.Errorf("job %s has permissions of its own", id)
				}
				if job.ContinueOnError.Kind != 0 {
					t.Errorf("job %s tolerates its failure", id)
				}
				for _, step := range job.Steps {
					action, _, _ := strings.Cut(step.Uses, "@")
					if step.ContinueOnError.Kind != 0 {
						tolerated = append(tolerated, id+": "+step.Name+action)
					}
					if strings.Contains(step.Run, "||") {
						hidden = append(hidden, id+": "+step.Name)
						if step.Name == "" {
							t.Logf("job %s: %s", id, step.Run)
						}
					}
				}
			}
			slices.Sort(tolerated)
			slices.Sort(hidden)
			if !slices.Equal(tolerated, want.tolerated) {
				t.Errorf("steps with continue-on-error\n got %q\nwant %q", tolerated, want.tolerated)
			}
			if !slices.Equal(hidden, want.hidden) {
				t.Errorf("steps with ||\n got %q\nwant %q", hidden, want.hidden)
			}
		})
	}
}

// Task: TASK-0627 AC-08
//
// The two evidence gates block wherever HALVO_EVIDENCE_BLOCKING is true and
// the run is full. A reduced run lacks results by design and only reports.
func TestEvidenceGatesBlockOnFullRuns(t *testing.T) {
	jobs := readLimitedWorkflow(t, "ci.yml").Jobs
	for _, tc := range []struct{ job, id, condition, tolerated string }{
		{"ac-coverage", "coverage", "needs.changes.outputs.full == 'true'", "${{ env.HALVO_EVIDENCE_BLOCKING != 'true' }}"},
		{"release-evidence", "evidence", "", "${{ env.HALVO_EVIDENCE_BLOCKING != 'true' || needs.changes.outputs.full != 'true' }}"},
	} {
		found := false
		for _, step := range jobs[tc.job].Steps {
			if step.ID != tc.id {
				continue
			}
			found = true
			if step.If.Value != tc.condition || step.ContinueOnError.Value != tc.tolerated {
				t.Errorf("%s runs if %q and tolerates a failure if %q, want %q and %q", tc.job, step.If.Value, step.ContinueOnError.Value, tc.condition, tc.tolerated)
			}
		}
		if !found {
			t.Errorf("%s has no step %s", tc.job, tc.id)
		}
	}
}

// Task: TASK-0626 AC-07
//
// setup-go never overwrites a cache, so jobs that share a key get what the
// first of them to finish had built. A job family that builds much has a key
// of its own: go.sum plus one file of tools/ci/go-cache, whose number is
// raised to refill that cache from main.
//
// TASK-0627: a pull request that changes a key uses no cache in ci.yml, so it
// cannot push the entries of main out of GitHub's 10 GB.
func TestGoCacheKeys(t *testing.T) {
	jobs := readLimitedWorkflow(t, "ci.yml").Jobs
	// An output that is not there is empty, and then no job uses the cache
	// without any error: the plan must hand it on and the job must need it.
	if got := jobs["changes"].Outputs["go_cache"]; got != "${{ steps.jobs.outputs.go_cache }}" {
		t.Errorf("ci.yml: the CI plan has the output go_cache %q", got)
	}
	cached := 0
	for name, job := range jobs {
		for _, step := range job.Steps {
			if !strings.HasPrefix(step.Uses, "actions/setup-go@") {
				continue
			}
			switch got := step.With["cache"].Value; got {
			case "false":
			case "${{ runner.environment != 'self-hosted' && needs.changes.outputs.go_cache == 'true' }}":
				cached++
				if !slices.ContainsFunc(append(job.Needs.Content, &job.Needs), func(n *yaml.Node) bool { return n.Value == "changes" }) {
					t.Errorf("ci.yml: job %s reads go_cache but does not need the job changes, so it never uses the cache", name)
				}
			default:
				t.Errorf("ci.yml: job %s uses the Go cache if %q", name, got)
			}
		}
	}
	if cached < 20 {
		t.Errorf("only %d jobs of ci.yml use the Go cache; the matcher is stale", cached)
	}
	used := map[string][]string{}
	for _, name := range []string{"ci.yml", "e2e-eggs.yml"} {
		for jobName, job := range readLimitedWorkflow(t, name).Jobs {
			for _, step := range job.Steps {
				dependency, ok := step.With["cache-dependency-path"]
				if !ok {
					continue
				}
				value := strings.ReplaceAll(dependency.Value, "${{ matrix.userns }}", "on")
				lines := strings.Fields(value)
				if len(lines) != 2 || lines[0] != "go.sum" {
					t.Errorf("%s: job %s: cache key %q must be go.sum plus one file", name, jobName, lines)
					continue
				}
				key, ok := strings.CutPrefix(value, "go.sum\ntools/ci/go-cache/")
				if !ok {
					t.Errorf("%s: job %s: cache key %q must be go.sum plus one file of tools/ci/go-cache", name, jobName, lines)
					continue
				}
				key = strings.TrimSpace(key)
				used[key] = append(used[key], jobName)
				if key != "e2e" && len(used[key]) > 1 {
					t.Errorf("jobs %v share the cache key %s; the first to finish decides its content", used[key], key)
				}
			}
		}
	}
	used["daemon-root-userns-off"] = used["daemon-root-userns-on"]
	entries, err := os.ReadDir("go-cache")
	if err != nil {
		t.Fatal(err)
	}
	var files []string
	for _, entry := range entries {
		files = append(files, entry.Name())
		data, err := os.ReadFile(filepath.Join("go-cache", entry.Name()))
		if err != nil {
			t.Fatal(err)
		}
		// setup-go hashes contents, not names: equal files are equal keys.
		if !strings.HasPrefix(string(data), entry.Name()+" ") {
			t.Errorf("tools/ci/go-cache/%s must start with its own name, or two keys can be equal", entry.Name())
		}
	}
	if want := slices.Sorted(maps.Keys(used)); !slices.Equal(files, want) {
		t.Errorf("tools/ci/go-cache has %v, the workflows use %v", files, want)
	}
}
