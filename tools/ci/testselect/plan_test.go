package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"go.yaml.in/yaml/v4"
)

const forkGuard = "(github.event_name != 'pull_request' || github.event.pull_request.head.repo.full_name == github.repository)"

type plannedWorkflow struct {
	Jobs map[string]struct {
		If    string
		Needs yaml.Node
		Steps []struct {
			Run string
			Env map[string]string
		}
	}
}

func readWorkflow(t *testing.T, name string) plannedWorkflow {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(".github", "workflows", filepath.Base(name)))
	if err != nil {
		t.Fatal(err)
	}
	var w plannedWorkflow
	if err := yaml.Unmarshal(data, &w); err != nil {
		t.Fatal(err)
	}
	return w
}

// unplanned jobs do not follow the plan; the value says when they run.
var unplanned = map[string]string{
	"changes":     "makes the plan",
	"go":          "required check",
	"web-gate":    "required check",
	"in-repo":     "required check",
	"ac-coverage": "every run of a ready pull request; reports a reduced run",
	// Not on pull requests; release-gates.yml audits the licenses there.
	"bot-licenses": "main, tags, the weekly run",
	"fresh-vm":     "manual runs and release candidate tags",
	// TASK-0705 AC-02
	"rootless-install": "main, tags, manual and weekly runs",
}

// Task: TASK-0627 AC-01
// Task: TASK-0627 AC-03
//
// Every job either follows its own entry of the plan or is listed above, and
// the plan names no job that does not exist. A gate therefore never meets a
// job without a decision.
func TestPlannedJobsMatchTheWorkflows(t *testing.T) {
	atRepoRoot(t)
	found := map[string]bool{}
	for _, name := range []string{"ci.yml", "release-gates.yml"} {
		for id, job := range readWorkflow(t, name).Jobs {
			if _, ok := unplanned[id]; ok {
				if slices.Contains(planJobs, id) {
					t.Errorf("%s is planned and unplanned", id)
				}
				continue
			}
			if !slices.Contains(planJobs, id) {
				t.Errorf("%s: job %s has no entry in planJobs", name, id)
				continue
			}
			if found[id] {
				t.Errorf("two workflows have the planned job %s", id)
			}
			found[id] = true
			if want := forkGuard + " && (fromJSON(needs.changes.outputs.jobs)['" + id + "'])"; job.If != want {
				t.Errorf("%s: job %s has the condition %q, want %q", name, id, job.If, want)
			}
			if len(job.Needs.Content) != 1 || job.Needs.Content[0].Value != "changes" {
				t.Errorf("%s: job %s must need only the plan", name, id)
			}
		}
	}
	for _, id := range planJobs {
		if !found[id] {
			t.Errorf("no workflow has the planned job %s", id)
		}
	}
}

// Task: TASK-0627 AC-01
//
// goJobs says which packages a job tests. This reads them from the job's
// `testselect go` and `go test` commands, also behind a task.
func TestGoJobsMatchTheWorkflow(t *testing.T) {
	atRepoRoot(t)
	data, err := os.ReadFile("Taskfile.yml")
	if err != nil {
		t.Fatal(err)
	}
	var taskfile struct {
		Tasks map[string]struct{ Cmds []yaml.Node }
	}
	if err := yaml.Unmarshal(data, &taskfile); err != nil {
		t.Fatal(err)
	}
	selector := regexp.MustCompile(`go run \./tools/ci/testselect go( [^\n]*)?`)
	task := regexp.MustCompile(`(?m)^task ([a-z][a-z0-9:-]*)`)
	workflow := readWorkflow(t, "ci.yml")
	listed := map[string]bool{}
	for _, job := range goJobs {
		listed[job.Job] = true
		if !slices.Contains(planJobs, job.Job) {
			t.Errorf("goJobs names %s, which is not planned", job.Job)
		}
	}
	for id, job := range workflow.Jobs {
		var commands []string
		for _, step := range job.Steps {
			commands = append(commands, step.Run)
			for _, m := range task.FindAllStringSubmatch(step.Run, -1) {
				for _, cmd := range taskfile.Tasks[m[1]].Cmds {
					commands = append(commands, cmd.Value)
				}
			}
		}
		var want []string
		for _, command := range commands {
			for _, m := range selector.FindAllStringSubmatch(command, -1) {
				_, patterns, ok := strings.Cut(m[1], "-- ")
				if !ok {
					patterns = "./..."
				}
				for _, pattern := range strings.Fields(patterns) {
					if pattern = strings.TrimSuffix(strings.Trim(pattern, "'"), "/"); !slices.Contains(want, pattern) {
						want = append(want, pattern)
					}
				}
			}
		}
		if len(want) == 0 {
			if listed[id] {
				t.Errorf("goJobs names %s, which runs no `testselect go`", id)
			}
			continue
		}
		i := slices.IndexFunc(goJobs, func(j goJob) bool { return j.Job == id })
		if i < 0 {
			t.Errorf("job %s runs %q, but goJobs does not name it", id, want)
			continue
		}
		got := slices.Clone(goJobs[i].Patterns)
		if strings.HasPrefix(id, "go-tests-") { // the order of an exclusion counts
			if !slices.Equal(got, want) {
				t.Errorf("goJobs: %s has %q, ci.yml %q", id, got, want)
			}
			continue
		}
		slices.Sort(got)
		slices.Sort(want)
		if !slices.Equal(got, want) {
			t.Errorf("goJobs: %s has %q, ci.yml %q", id, got, want)
		}
	}
}

func planned(p jobPlan) []string {
	var out []string
	for _, job := range planJobs {
		if p.Jobs[job] {
			out = append(out, job)
		}
	}
	return out
}

// changeSample is one kind of change. jobs is nil for a full run.
type changeSample struct {
	name    string
	changed []string
	jobs    []string
	limit   int // runner minutes, TASK-0627 AC-04
}

var changeSamples = []changeSample{
	{"docs only", []string{"docs/dev/ci.md", "README-new.md"}, jobs("go-lint", "go-tests-1", "go-tests-3"), 40},
	{"operator guide", []string{"docs/operators/backups.md"}, jobs("go-lint", "go-tests-1", "go-tests-3"), 40},
	{"web only", []string{"web/app/src/main.tsx", "web/app/src/features/nodes/install-command.ts"}, jobs("go-lint", "go-tests-1", "go-tests-3", "web", e2eJobs, "a11y"), 200},
	{"web component", []string{"web/app/src/main.tsx"}, jobs("go-lint", "go-tests-1", "go-tests-3", "web", e2eJobs, "a11y"), 200},
	{"web unit test", []string{"web/app/src/lib/new.test.ts"}, jobs("go-lint", "go-tests-1", "go-tests-3", "web", "release-evidence"), 40},
	{"one end-to-end spec", []string{"test/e2e/specs/backups-flow.spec.ts"}, jobs("go-lint", "go-tests-1", "go-tests-3", e2eJobs, "release-evidence", "a11y"), 0},
	{"config of the browser suite", []string{"test/e2e/a11y/playwright.config.ts"}, jobs("go-lint", "go-tests-1", "go-tests-3", "go-release", "release-gates", "a11y"), 0},
	{"harness unit test", []string{"test/e2e/harness/ac-ci.test.ts"}, jobs("go-lint", "go-tests-1", "go-tests-3", "e2e", "release-evidence"), 0},
	{"one daemon package", []string{"internal/daemon/server/server.go"},
		jobs("go-lint", "go-tests-1", "go-tests-2", "go-tests-3", "go-release", "go-attack", "dbhost", "daemon-root", e2eJobs), 0},
	{"one daemon test", []string{"internal/daemon/server/server_test.go"},
		jobs("go-lint", "go-tests-1", "go-tests-2", "go-tests-3", "go-attack", "dbhost", "daemon-root", "release-evidence"), 0},
	// TASK-0705 AC-01
	{"the daemon's platform code", []string{"internal/daemon/platform/rootless_kit.go"},
		jobs("go-lint", "go-tests-1", "go-tests-2", "go-tests-3", "go-release", "go-attack", "dbhost", "daemon-root", e2eJobs, "rootless"), 0},
	{"the daemon's network code", []string{"internal/daemon/network/nft.go"},
		jobs("go-lint", "go-tests-1", "go-tests-2", "go-tests-3", "go-release", "go-attack", "restic-daemon-root", "dbhost", "daemon-root", e2eJobs, "rootless"), 0},
	{"the daemon's runtime code", []string{"internal/daemon/runtime/docker/docker.go"},
		jobs("go-lint", "go-tests-1", "go-tests-2", "go-tests-3", "go-release", "go-attack", "dbhost", "daemon-root", e2eJobs, "rootless"), 0},
	{"the daemon's user IDs", []string{"internal/daemon/idmap/idmap.go"},
		jobs("go-lint", "go-tests-1", "go-tests-2", "go-tests-3", "go-release", "go-attack", "restic-daemon-root", "dbhost", "daemon-root", e2eJobs, "rootless"), 0},
	{"a test against a real rootless Docker", []string{"internal/daemon/platform/rootless_real_linux_test.go"},
		jobs("go-lint", "go-tests-1", "go-tests-2", "go-tests-3", "go-attack", "dbhost", "daemon-root", "rootless", "release-evidence"), 0},
	{"another test of the platform code", []string{"internal/daemon/platform/egg_test.go"},
		jobs("go-lint", "go-tests-1", "go-tests-2", "go-tests-3", "go-attack", "dbhost", "daemon-root", "release-evidence"), 0},
	{"script of the rootless tests", []string{"test/install/rootless.sh"}, jobs("go-lint", "go-tests-1", "go-tests-3", "install-scripts", "rootless"), 0},
	{"one panel package", []string{"internal/panel/mail/new.txt"},
		jobs("go-lint", "go-tests-1", "go-tests-2", "go-tests-3", "go-release", "go-attack", "restic-panel", "dbhost", "daemon-root", e2eJobs, "release-gates"), 0},
	{"Compose recipe of the panel", []string{"deploy/compose/init.sh"}, jobs("go-lint", "go-tests-1", "go-tests-3", "go-release", "install-scripts"), 0},
	// TASK-0701 AC-02: TestDaemonRecipe is a test of the release tool.
	{"Compose recipe of the daemon", []string{"deploy/compose/daemon/compose.yaml"}, jobs("go-lint", "go-tests-1", "go-tests-3", "go-release", "install-scripts"), 0},
	// TASK-0706 AC-01: TestPermissiveSources compares the table of the panel image.
	{"license list", []string{"docs/licenses.md"}, jobs("go-lint", "go-tests-1", "go-tests-3", "go-release", "go-attack", "e2e", "release-gates"), 0},
	{"operator guide of the daemon recipe", []string{"docs/operator/docker-daemon.md"}, jobs("go-lint", "go-tests-1", "go-tests-3", "go-release", "web"), 0},
	{"release tool", []string{"tools/release/checks.go"}, jobs("go-lint", "go-tests-1", "go-tests-3", "go-release", "go-attack"), 0},
	{"security-critical path", []string{"internal/daemon/fs/open.go"}, nil, 0},
	{"migration", []string{"internal/panel/migrations/00999_new.sql"}, nil, 0},
	{"contract", []string{"contracts/openapi/panel.yaml"}, nil, 0},
	{"installer script", []string{"deploy/install/install.sh"}, nil, 0},
	{"package script", []string{"packaging/scripts/new.sh"}, nil, 0},
	{"workflow", []string{".github/workflows/e2e-eggs.yml"}, nil, 0},
	{"workflow of the planned jobs", []string{".github/workflows/ci.yml"}, nil, 0},
	{"the plan itself", []string{"tools/ci/testselect/rules.go"}, nil, 0},
	{"lockfile", []string{"pnpm-lock.yaml"}, nil, 0},
	{"unknown path", []string{"new-directory/file.txt"}, nil, 0},
	{"docs and an unknown path", []string{"docs/dev/ci.md", "Makefile"}, nil, 0},
	// Without rename detection both names are in the diff.
	{"rename out of a security-critical path", []string{"internal/daemon/fs/walk.go", "internal/daemon/server/walk.go"}, nil, 0},
	{"rename between documents and the SPA", []string{"docs/new.md", "web/app/src/new.ts"}, jobs("go-lint", "go-tests-1", "go-tests-3", "web", e2eJobs, "a11y"), 200},
	{"deleted document", []string{"docs/dev/deleted.md"}, jobs("go-lint", "go-tests-1", "go-tests-3"), 40},
	{"deleted package", []string{"internal/daemon/deleted/deleted.go"}, nil, 0},
	{"empty change", nil, nil, 0},
	{"file name with a line break", []string{"docs/a\nb.md"}, jobs("go-lint", "go-tests-1", "go-tests-3"), 40},
}

// Task: TASK-0627 AC-01
// Task: TASK-0627 AC-02
// Task: TASK-0627 AC-04
// Task: TASK-0701 AC-02
func TestSampleChanges(t *testing.T) {
	in := repository(t)
	times, err := loadTimes()
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range changeSamples {
		t.Run(tc.name, func(t *testing.T) {
			plan := planChange(tc.changed, false, in)
			minutes := times.runnerMinutes(plan)
			t.Logf("| %s | %s | %d |", tc.name, strings.Join(planned(plan), ", "), minutes)
			if tc.jobs == nil {
				if !plan.Full || !slices.Equal(planned(plan), planJobs) {
					t.Errorf("want a full run, got %v", planned(plan))
				}
				draft := planChange(tc.changed, true, in)
				if draft.Full || !draft.All || !slices.Equal(planned(draft), planJobs) {
					t.Errorf("a draft must run every job and must not count as a full run: %+v", draft)
				}
				return
			}
			want := slices.Clone(tc.jobs)
			slices.SortFunc(want, func(a, b string) int { return slices.Index(planJobs, a) - slices.Index(planJobs, b) })
			if plan.Full || plan.All || !slices.Equal(planned(plan), want) {
				t.Errorf("jobs\n got %v\nwant %v", planned(plan), want)
			}
			if tc.limit > 0 && minutes > tc.limit {
				t.Errorf("costs %d runner minutes, at most %d", minutes, tc.limit)
			}
		})
	}
}

// Task: TASK-0627 AC-01
// Task: TASK-0627 AC-03
//
// For every tracked file as the only change: each job has a decision, the
// lint job always runs, and the harness unit tests run with the other
// end-to-end jobs. The search for minisign secret keys always runs. A file
// added to a change never removes a job.
func TestPlanInvariants(t *testing.T) {
	in := repository(t)
	docs := planChange([]string{"docs/dev/ci.md"}, false, in)
	full := 0
	for _, file := range trackedFiles(t) {
		plan := planChange([]string{file}, false, in)
		if len(plan.Jobs) != len(planJobs) {
			t.Fatalf("%s: %d decisions for %d jobs", file, len(plan.Jobs), len(planJobs))
		}
		if plan.Full != plan.All || plan.Full && len(planned(plan)) != len(planJobs) {
			t.Fatalf("%s: full run with the jobs %v", file, planned(plan))
		}
		if !plan.Jobs["go-lint"] {
			t.Errorf("%s: no go lint", file)
		}
		// TestNoPrivateKeyMaterialInRepository searches every tracked file.
		if _, ok := plan.Tests["internal/shared/release"]; !plan.All && (!ok || !plan.Jobs["go-tests-1"]) {
			t.Errorf("%s: the search for minisign secret keys does not run", file)
		}
		for _, job := range e2eJobs {
			if plan.Jobs[job] && !plan.Jobs["e2e"] {
				t.Errorf("%s: %s runs without the harness unit tests", file, job)
			}
		}
		if plan.Full {
			full++
			continue
		}
		both := planChange([]string{file, "docs/dev/ci.md"}, false, in)
		for job, on := range plan.Jobs {
			if (on || docs.Jobs[job]) && !both.Jobs[job] {
				t.Errorf("%s: a further file removes %s", file, job)
			}
		}
	}
	if full == 0 {
		t.Error("no file selects a full run")
	}
}

// Task: TASK-0627 AC-01
//
// A plan that cannot be computed is an error without outputs. Then no
// planned job starts and the required checks fail.
func TestPlanErrorsWriteNoOutput(t *testing.T) {
	atRepoRoot(t)
	head, err := output("git", "rev-parse", "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	for name, event := range map[string]string{
		"missing base commit": `{"pull_request":{"draft":false,"base":{"sha":"` + strings.Repeat("a", 40) + `"}}}`,
		"no base commit":      `{"pull_request":{"draft":false,"base":{}}}`,
		"option as base":      `{"pull_request":{"draft":false,"base":{"sha":"--output=/tmp/x"}}}`,
		"no draft flag":       `{"pull_request":{"base":{"sha":"` + strings.TrimSpace(string(head)) + `"}}}`,
		"no pull request":     `{}`,
		"no JSON":             `x`,
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			outputs := filepath.Join(dir, "output")
			for file, text := range map[string]string{"event.json": event, "output": ""} {
				if err := os.WriteFile(filepath.Join(dir, file), []byte(text), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			t.Setenv("GITHUB_EVENT_NAME", "pull_request")
			t.Setenv("GITHUB_EVENT_PATH", filepath.Join(dir, "event.json"))
			t.Setenv("GITHUB_REF", "refs/pull/1/merge")
			t.Setenv("GITHUB_REF_TYPE", "branch")
			t.Setenv("HALVO_CI_FULL", "")
			t.Setenv("GITHUB_OUTPUT", outputs)
			t.Setenv("GITHUB_STEP_SUMMARY", filepath.Join(dir, "summary"))
			if err := planCommand(nil); err == nil {
				t.Error("no error")
			}
			if data, err := os.ReadFile(outputs); err != nil || len(data) > 0 { //nolint:gosec // this test's private temporary directory
				t.Errorf("outputs %q, %v", data, err)
			}
		})
	}
}

// Task: TASK-0627 AC-01
// Task: TASK-0627 AC-06
func TestPlanOutput(t *testing.T) {
	in := repository(t)
	for name, tc := range map[string]struct {
		plan jobPlan
		full string
		text []string
	}{
		"full":    {everyJob(true, "this event always runs everything"), "full=true", []string{"Full run", "every job"}},
		"draft":   {planChange([]string{"go.mod"}, true, in), "full=false", []string{"Draft run", "narrow matrices"}},
		"reduced": {planChange([]string{"docs/<b>|`x`.md"}, false, in), "full=false", []string{"Reduced run", "Left out: go-tests-2", "`docs/&lt;b>\\|'x'.md`"}},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			t.Setenv("GITHUB_OUTPUT", filepath.Join(dir, "output"))
			t.Setenv("GITHUB_STEP_SUMMARY", filepath.Join(dir, "summary"))
			if err := writePlan(tc.plan, &bytes.Buffer{}); err != nil {
				t.Fatal(err)
			}
			data, err := os.ReadFile(filepath.Join(dir, "output")) //nolint:gosec // this test's private temporary directory
			if err != nil {
				t.Fatal(err)
			}
			full, rest, _ := strings.Cut(string(data), "\n")
			cache, rest, _ := strings.Cut(rest, "\n")
			encoded, ok := strings.CutPrefix(strings.TrimSuffix(rest, "\n"), "jobs=")
			var got map[string]bool
			if err := json.Unmarshal([]byte(encoded), &got); err != nil || !ok || full != tc.full || cache != "go_cache=false" || len(got) != len(planJobs) {
				t.Errorf("output %q: %v", data, err)
			}
			summary, err := os.ReadFile(filepath.Join(dir, "summary")) //nolint:gosec // this test's private temporary directory
			if err != nil {
				t.Fatal(err)
			}
			for _, text := range tc.text {
				if !strings.Contains(string(summary), text) {
					t.Errorf("summary lacks %q:\n%s", text, summary)
				}
			}
		})
	}
}

// Task: TASK-0627 AC-10
//
// Only main saves Go caches. A pull request reads them unless it changes a
// key, and any other event uses them on main only.
func TestOnlyMainSavesGoCaches(t *testing.T) {
	in := repository(t)
	clearCIEnvironment(t)
	load := func() (inputs, error) { return in, nil }
	for ref, want := range map[string]bool{"refs/heads/main": true, "refs/heads/feature": false, "refs/tags/v1.0.0-rc.1": false, "": false} {
		for _, event := range []string{"push", "schedule", "workflow_dispatch"} {
			t.Setenv("GITHUB_EVENT_NAME", event)
			t.Setenv("GITHUB_REF", ref)
			plan, err := planRun("", false, load)
			if err != nil {
				t.Fatal(err)
			}
			if plan.GoCache != want {
				t.Errorf("%s on %q: Go cache %t, want %t", event, ref, plan.GoCache, want)
			}
		}
	}
	for changed, want := range map[string]bool{
		"go.mod": false, "go.sum": false, "tools/ci/go-cache/e2e": false,
		"tools/release/go.sum": true, "cmd/halvo/main.go": true, "docs/go.sum.md": true,
	} {
		if got := mayUseGoCache([]string{"README.md", changed}); got != want {
			t.Errorf("a change of %s uses the Go cache: %t, want %t", changed, got, want)
		}
	}
}

// Task: TASK-0627 AC-01
func TestDryRunListIsRefusedInCI(t *testing.T) {
	t.Setenv("GITHUB_ACTIONS", "true")
	if err := planCommand([]string{"-files", "x"}); err == nil || !strings.Contains(err.Error(), "local dry runs only") {
		t.Fatalf("a workflow can choose its own changed paths: %v", err)
	}
}

// Task: TASK-0627 AC-10
//
// The shards are split by recorded time, and the test fails when the split
// no longer fits the record. A full run warns when the record is old.
func TestShardsAreBalanced(t *testing.T) {
	in := repository(t)
	times, err := loadTimes()
	if err != nil {
		t.Fatal(err)
	}
	names, loads := times.shardLoads()
	if len(names) != 3 {
		t.Fatalf("shards %v", names)
	}
	sum := 0
	for _, load := range loads {
		sum += load
	}
	for i, name := range names {
		if ratio := float64(loads[i]) * float64(len(loads)) / float64(sum); ratio > 1.25 || ratio < 0.75 {
			t.Errorf("%s has %d of %d package seconds, %.0f%% of an even share; split the shards again", name, loads[i], sum, 100*ratio)
		}
	}
	t.Logf("package seconds %v: %v", names, loads)
	// The two slowest test binaries of the tools never run in one job.
	if dir := "tools/gen"; !matchPackages(shardPatterns("go-tests-3"), dir) || in.graph.packages["tools/release"] != nil {
		t.Error("tools/release and tools/gen share a shard")
	}
	for dir := range times.Packages {
		if in.graph.packages[dir] == nil {
			t.Errorf("times.json names %s, which is no package; renew it with `testselect times`", dir)
		}
	}
	for _, job := range planJobs {
		if shardPatterns(job) == nil && len(times.Jobs[job]) == 0 {
			t.Errorf("times.json has no time for the job %s", job)
		}
	}
	for job := range times.Jobs {
		if !slices.Contains(planJobs, job) {
			t.Errorf("times.json names the unknown job %s", job)
		}
	}
	for id, job := range readWorkflow(t, "ci.yml").Jobs {
		if !strings.HasPrefix(id, "go-tests-") {
			continue
		}
		for _, step := range job.Steps {
			if strings.HasPrefix(step.Run, "go run ./tools/ci/testselect go") && step.Env["GOFLAGS"] != fmt.Sprintf("-p=%d", times.Parallel) {
				t.Errorf("%s runs with GOFLAGS %q, times.json was recorded with -p=%d", id, step.Env["GOFLAGS"], times.Parallel)
			}
		}
	}
}

// Task: TASK-0627 AC-10
func TestShardDrift(t *testing.T) {
	times := recordedTimes{Parallel: 2, ShardSetup: 100, Packages: map[string]int{"cmd/halvo": 1800}}
	for _, tc := range []struct {
		job  string
		took time.Duration
		warn bool
	}{
		{"go-tests-1", 1000 * time.Second, false},
		{"go-tests-1", 1300 * time.Second, false},
		{"go-tests-1", 1500 * time.Second, true},
		{"go-tests-1", 500 * time.Second, true},
		{"dbhost", 5 * time.Second, false},
		{"", 5 * time.Second, false},
	} {
		if got := shardDrift(tc.job, tc.took, times); (got != "") != tc.warn {
			t.Errorf("%s in %s: %q", tc.job, tc.took, got)
		}
	}
}

func TestTimesCommand(t *testing.T) {
	var log strings.Builder
	for i := range 100 {
		fmt.Fprintf(&log, "go tests (shard 1/3)\tstep\t2026-12-25T00:00:00Z ok  \tgithub.com/halvo/halvo/internal/p%d\t%d.4s\n", i, i)
	}
	log.WriteString("go tests (shard 1/3)\tstep\t2026-12-25T00:00:00Z ok  \tgithub.com/halvo/halvo/internal/p9\t11.4s\n")
	// The median: p9 has two times, p50 a third one of a slow runner.
	log.WriteString("go tests (shard 1/3)\tstep\t2026-12-25T00:00:00Z ok  \tgithub.com/halvo/halvo/internal/p50\t52.4s\n")
	log.WriteString("go tests (shard 1/3)\tstep\t2026-12-25T00:00:00Z ok  \tgithub.com/halvo/halvo/internal/p50\t200s\n")
	log.WriteString("restic panel tests\tstep\t2026-12-25T00:00:00Z ok  \tgithub.com/halvo/halvo/internal/p9\t900s\n")
	file := filepath.Join(t.TempDir(), "log")
	if err := os.WriteFile(file, []byte(log.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := timesCommand([]string{"-source", "run 1", file}, &out); err != nil {
		t.Fatal(err)
	}
	var got recordedTimes
	if err := json.Unmarshal(out.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.Source != "run 1" || got.Packages["internal/p9"] != 10 || got.Packages["internal/p40"] != 40 || got.Packages["internal/p50"] != 52 || len(got.Packages) != 99 || len(got.Jobs) == 0 {
		t.Errorf("got %+v", got)
	}
	if err := timesCommand([]string{"-source", "run 1", os.DevNull}, &out); err == nil {
		t.Error("accepted a log without package times")
	}
}

// Task: TASK-0627 AC-01
//
// A rename and a deletion as git reports them: both names count, so a file
// cannot leave a security-critical path unnoticed.
func TestRenameAndDeletionCount(t *testing.T) {
	in := repository(t)
	clearCIEnvironment(t)
	t.Chdir(t.TempDir())
	git := func(args ...string) {
		t.Helper()
		if _, err := output("git", append([]string{"-c", "user.name=CI test", "-c", "user.email=ci@example.invalid", "-c", "commit.gpgsign=false"}, args...)...); err != nil {
			t.Fatal(err)
		}
	}
	git("init", "-q")
	for _, dir := range []string{"internal/daemon/fs", "docs"} {
		if err := os.MkdirAll(dir, 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "old.txt"), []byte(strings.Repeat("same content\n", 50)), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	git("add", ".")
	git("commit", "-qm", "base")
	git("branch", "base")
	git("mv", "internal/daemon/fs/old.txt", "docs/new.txt")
	git("commit", "-qm", "rename")
	changed, full, err := changes("base", false)
	if err != nil || full || !slices.Equal(changed, []string{"docs/new.txt", "internal/daemon/fs/old.txt"}) {
		t.Fatalf("rename: %q, full %t, %v", changed, full, err)
	}
	if plan := planChange(changed, false, in); !plan.Full {
		t.Errorf("a file left a security-critical path in a reduced run: %v", planned(plan))
	}
	git("branch", "-f", "base")
	git("rm", "-q", "docs/old.txt")
	git("commit", "-qm", "delete")
	if changed, _, err = changes("base", false); err != nil || !slices.Equal(changed, []string{"docs/old.txt"}) {
		t.Fatalf("deletion: %q, %v", changed, err)
	}
}
