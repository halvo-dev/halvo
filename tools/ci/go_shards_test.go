package ci_test

import (
	"encoding/json"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"go.yaml.in/yaml/v4"
)

type goJob struct {
	Name            string
	If              string
	Needs           []string
	ContinueOnError string `yaml:"continue-on-error"`
	Env             map[string]string
	Steps           []struct {
		If              string
		Run             string
		ContinueOnError string `yaml:"continue-on-error"`
		Env             map[string]string
	}
}

func readJobNodes(t *testing.T) map[string]yaml.Node {
	t.Helper()
	data, err := os.ReadFile("../../.github/workflows/ci.yml")
	if err != nil {
		t.Fatal(err)
	}
	var workflow struct {
		Jobs map[string]yaml.Node
	}
	if err := yaml.Unmarshal(data, &workflow); err != nil {
		t.Fatal(err)
	}
	return workflow.Jobs
}

func readGoJobs(t *testing.T) map[string]goJob {
	t.Helper()
	jobs := readGates(t)
	maps.DeleteFunc(jobs, func(name string, _ goJob) bool { return name != "go" && !strings.HasPrefix(name, "go-") })
	return jobs
}

type testTaskfile struct {
	Env   map[string]string
	Tasks map[string]struct {
		Cmds []yaml.Node
	}
}

func readTestTaskfile(t *testing.T) testTaskfile {
	t.Helper()
	data, err := os.ReadFile("../../Taskfile.yml")
	if err != nil {
		t.Fatal(err)
	}
	var taskfile testTaskfile
	if err := yaml.Unmarshal(data, &taskfile); err != nil {
		t.Fatal(err)
	}
	return taskfile
}

func TestGoShardRyukTimeouts(t *testing.T) {
	taskfile := readTestTaskfile(t)
	jobs := readGoJobs(t)
	for _, key := range []string{"RYUK_CONNECTION_TIMEOUT", "RYUK_RECONNECTION_TIMEOUT"} {
		value, prefix := strings.CutPrefix(taskfile.Env[key], "{{."+key+" | default \"")
		want, suffix := strings.CutSuffix(value, "\"}}")
		if !prefix || !suffix || want == "" {
			t.Fatalf("Taskfile.yml has no default for %s", key)
		}
		for name, job := range jobs {
			if !strings.HasPrefix(name, "go-tests-") {
				continue
			}
			if got := job.Env[key]; got != want {
				t.Errorf("%s: %s = %q, want Taskfile.yml default %q", name, key, got, want)
			}
			for _, step := range job.Steps {
				if got, ok := step.Env[key]; ok && got != want {
					t.Errorf("%s: step %q overrides %s to %q, want %q", name, step.Run, key, got, want)
				}
			}
		}
	}
}

// Task: TASK-0495 AC-01
func TestGoShardPartition(t *testing.T) {
	const selector = "go run ./tools/ci/testselect go"
	const quarantinePrefix = "go run ./tools/ci/testselect quarantine"
	const release = "go run ./tools/accheck run -name go-release -format gotest -C tools/release -- go test -race -shuffle=on -timeout 90m ./..."
	taskRuns := map[string]int{}
	for _, node := range readTestTaskfile(t).Tasks["test"].Cmds {
		if node.Kind != yaml.ScalarNode || node.Tag != "!!str" {
			t.Fatalf("task test command on line %d needs an explicit CI mapping", node.Line)
		}
		command := strings.TrimSpace(node.Value)
		if _, ok := taskRuns[command]; ok {
			t.Fatalf("task test repeats command %q", command)
		}
		taskRuns[command] = 0
	}
	for _, command := range []string{selector, release} {
		if _, ok := taskRuns[command]; !ok {
			t.Fatalf("task test is missing %q", command)
		}
	}
	// The package selector is covered by the complete, disjoint union below.
	// Every other task test command must run in exactly one shard.
	delete(taskRuns, selector)
	owners := map[string]string{}
	var shards, nodeReports int
	for name, job := range readGoJobs(t) {
		var patterns, reportPatterns string
		for _, step := range job.Steps {
			command := strings.TrimSpace(step.Run)
			if args, ok := strings.CutPrefix(command, selector+" -- "); ok {
				if patterns != "" || step.If != "" || step.ContinueOnError != "" {
					t.Fatalf("%s must run one blocking selector step", name)
				}
				patterns = args
			}
			if _, ok := taskRuns[command]; ok {
				// TASK-0627: only the shards were measured with -p=3.
				if step.If != "" || step.ContinueOnError != "" || step.Env["GOFLAGS"] != "-p=2" {
					t.Fatalf("%s must run %q as a blocking step with -p=2", name, command)
				}
				taskRuns[command]++
			}
			if args, ok := strings.CutPrefix(step.Run, quarantinePrefix); ok {
				if rest, node := strings.CutPrefix(args, " -node"); node {
					nodeReports++
					args = rest
				}
				if step.If != "${{ !cancelled() }}" || step.ContinueOnError != "true" || step.Env["GOFLAGS"] != "-p=3" {
					t.Fatalf("%s quarantine report must run once, even after failure, with -p=3", name)
				}
				reportPatterns = strings.TrimPrefix(args, " -- ")
			}
		}
		// TASK-0627: the job go-release runs the nested module only.
		if !strings.HasPrefix(name, "go-tests-") {
			if patterns != "" || reportPatterns != "" {
				t.Errorf("%s runs packages but is no shard", name)
			}
			continue
		}
		shards++
		if patterns == "" || patterns != reportPatterns {
			t.Fatalf("%s has mismatched test and quarantine patterns: %q, %q", name, patterns, reportPatterns)
		}
		for _, pkg := range listShardPackages(t, strings.Fields(patterns)...) {
			if prev := owners[pkg]; prev != "" {
				t.Errorf("%s is in both %s and %s", pkg, prev, name)
			}
			owners[pkg] = name
		}
	}
	if shards != 3 || nodeReports != 1 {
		t.Errorf("want three shards and one Node quarantine report, got %d and %d", shards, nodeReports)
	}
	for command, runs := range taskRuns {
		if runs != 1 {
			t.Errorf("task test command %q runs %d times in CI shards, want 1", command, runs)
		}
	}
	want := listShardPackages(t, "./...")
	for _, pkg := range want {
		if owners[pkg] == "" {
			t.Errorf("%s is missing from the shard partition", pkg)
		}
	}
	if len(owners) != len(want) {
		t.Errorf("shards cover %d packages, want %d", len(owners), len(want))
	}
}

// listShardPackages resolves the patterns of a shard; '!pattern' excludes, as
// in tools/ci/testselect.
func listShardPackages(t *testing.T, patterns ...string) []string {
	t.Helper()
	var include, exclude []string
	for _, pattern := range patterns {
		if rest, ok := strings.CutPrefix(strings.Trim(pattern, "'"), "!"); ok {
			exclude = append(exclude, rest)
		} else {
			include = append(include, pattern)
		}
	}
	if len(exclude) > 0 {
		drop := listShardPackages(t, exclude...)
		return slices.DeleteFunc(listShardPackages(t, include...), func(pkg string) bool { return slices.Contains(drop, pkg) })
	}
	cmd := exec.CommandContext(t.Context(), "go", append([]string{"list"}, patterns...)...) //nolint:gosec // repository package patterns
	cmd.Dir = "../.."
	cmd.Env = append(os.Environ(), "GOOS=linux", "GOARCH=amd64", "CGO_ENABLED=1")
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil || stderr.Len() > 0 {
		t.Fatalf("go list %v: %v\n%s", patterns, err, &stderr)
	}
	return strings.Fields(string(out))
}

const forkGuard = "(github.event_name != 'pull_request' || github.event.pull_request.head.repo.full_name == github.repository)"

// planned is the condition of a job that runs exactly when the CI plan of
// this run names it (TASK-0627).
func planned(job string) string {
	return forkGuard + " && (fromJSON(needs.changes.outputs.jobs)['" + job + "'])"
}

type gateNeed struct {
	Result  string            `json:"result"`
	Outputs map[string]string `json:"outputs"`
}

// runGate executes the gate's script from the checked-in workflow.
func runGate(t *testing.T, script string, needs map[string]gateNeed) error {
	t.Helper()
	payload, err := json.Marshal(needs)
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), "bash", "-e", "-c", script) //nolint:gosec // the reviewed workflow step
	cmd.Env = append(os.Environ(), "NEEDS="+string(payload))
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Logf("gate: %v\n%s", err, out)
	}
	return err
}

// outsideGate are the jobs of ci.yml that `lint and test` does not cover, each
// with its reason. Every other job must be in the plan and in its needs.
var outsideGate = map[string]string{
	"go":           "is the check",
	"web":          "covered by the required check `web checks`",
	"web-gate":     "a required check of its own",
	"in-repo":      "a required check of its own",
	"ac-coverage":  "waits for this check and every test job, has no entry in the plan, and drafts skip it",
	"bot-licenses": "never runs on a pull request, where release-gates.yml audits the same licenses",
	"fresh-vm":     "never runs on a pull request, and waits for this check",
	// TASK-0705 AC-02
	"rootless-install": "never runs on a pull request, and waits for this check",
}

// planTable asks the planner for every job it knows.
func planTable(t *testing.T) map[string]bool {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "go", "run", "./tools/ci/testselect", "plan", "-full")
	cmd.Dir = "../.."
	// No GITHUB_OUTPUT or GITHUB_STEP_SUMMARY of the job that runs this test.
	cmd.Env = slices.DeleteFunc(os.Environ(), func(e string) bool { return strings.HasPrefix(e, "GITHUB_") })
	out, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	_, encoded, _ := strings.Cut(string(out), "\njobs=")
	var table map[string]bool
	if err := json.Unmarshal([]byte(encoded), &table); err != nil || len(table) == 0 {
		t.Fatalf("the full plan is %q: %v", out, err)
	}
	return table
}

// Task: TASK-0495 AC-02
// Task: TASK-0495 AC-03
// Task: TASK-0627 AC-03
//
// The required checks `lint and test` and `web checks` always report on a run
// that was not cancelled, and compare every job with the plan of that run.
// Together they cover every planned job of ci.yml.
func TestRequiredGatesFollowThePlan(t *testing.T) {
	workflow := readGates(t)
	table := planTable(t)
	for name := range outsideGate {
		if _, ok := workflow[name]; !ok {
			t.Errorf("outsideGate names %s, which is no job of ci.yml", name)
		}
	}
	for name := range workflow {
		_, planned := table[name]
		if _, outside := outsideGate[name]; name != "changes" && !outside && !planned {
			t.Errorf("job %s is neither in the CI plan nor in outsideGate, so no required check covers it", name)
		}
	}
	names := map[string]int{}
	for _, file := range workflowFiles(t) {
		for _, job := range readLimitedWorkflow(t, filepath.Base(file)).Jobs {
			names[job.Name]++
		}
	}
	for _, tc := range []struct {
		id, check string
		member    func(job string) bool
	}{
		{"go", "lint and test", func(job string) bool {
			_, planned := table[job]
			return planned && outsideGate[job] == ""
		}},
		{"web-gate", "web checks", func(job string) bool { return job == "web" }},
	} {
		t.Run(tc.check, func(t *testing.T) {
			if names[tc.check] != 1 {
				t.Errorf("%d jobs have the name %q", names[tc.check], tc.check)
			}
			gate := workflow[tc.id]
			// TASK-0626: !cancelled() still runs after a failed, timed-out or
			// skipped job, but does not keep a cancelled run alive
			// (docs/dev/ci.md).
			if gate.Name != tc.check || gate.If != forkGuard+" && (!cancelled())" || gate.ContinueOnError != "" {
				t.Fatal("the required gate must evaluate its dependencies on every in-repository run that is not cancelled")
			}
			var want []string
			for name, job := range workflow {
				if !tc.member(name) {
					continue
				}
				if job.If != planned(name) || !slices.Equal(job.Needs, []string{"changes"}) || job.ContinueOnError != "" {
					t.Errorf("%s must be a blocking, fork-guarded job that follows only its own entry of the CI plan", name)
				}
				want = append(want, name)
			}
			slices.Sort(want)
			needs := slices.Clone(gate.Needs)
			slices.Sort(needs)
			if len(want) == 0 || !slices.Equal(needs, slices.Sorted(slices.Values(append(slices.Clone(want), "changes")))) {
				t.Fatalf("gate needs %v, want changes and %v", needs, want)
			}
			if len(gate.Steps) != 1 || gate.Steps[0].If != "" || gate.Steps[0].ContinueOnError != "" ||
				gate.Steps[0].Env["NEEDS"] != "${{ toJSON(needs) }}" {
				t.Fatal("the gate must make a blocking check of the actual job results")
			}
			script := gate.Steps[0].Run
			// check runs the gate with every job as planned, one job changed.
			check := func(planOf func(map[string]bool), change func(map[string]gateNeed)) error {
				plan := maps.Clone(table)
				needs := map[string]gateNeed{}
				if planOf != nil {
					planOf(plan)
				}
				for _, name := range want {
					result := "success"
					if !plan[name] {
						result = "skipped"
					}
					needs[name] = gateNeed{Result: result}
				}
				data, err := json.Marshal(plan)
				if err != nil {
					t.Fatal(err)
				}
				needs["changes"] = gateNeed{Result: "success", Outputs: map[string]string{"full": "false", "jobs": string(data)}}
				if change != nil {
					change(needs)
				}
				return runGate(t, script, needs)
			}
			if err := check(nil, nil); err != nil {
				t.Error("every planned job passed, but the gate is red")
			}
			if err := check(func(p map[string]bool) {
				for _, name := range want {
					p[name] = false
				}
			}, nil); err != nil {
				t.Error("the plan left every job out, but the gate is red")
			}
			for _, name := range want {
				for _, inPlan := range []bool{true, false} {
					for _, result := range []string{"success", "failure", "cancelled", "skipped", ""} {
						err := check(func(p map[string]bool) { p[name] = inPlan }, func(n map[string]gateNeed) { n[name] = gateNeed{Result: result} })
						ok := inPlan && result == "success" || !inPlan && result == "skipped"
						if (err == nil) != ok {
							t.Errorf("%s in the plan: %t, result %q: gate returned %v", name, inPlan, result, err)
						}
					}
				}
				if check(func(p map[string]bool) { delete(p, name) }, func(n map[string]gateNeed) { n[name] = gateNeed{Result: "skipped"} }) == nil {
					t.Errorf("the plan has no decision about %s, but the gate is green", name)
				}
				if check(nil, func(n map[string]gateNeed) { delete(n, name) }) == nil {
					t.Errorf("the planned job %s is missing, but the gate is green", name)
				}
			}
			if tc.id == "go" && check(func(p map[string]bool) { p["new-job"] = true }, nil) == nil {
				t.Error("the gate does not know a planned job, but it is green")
			}
			nothing, err := json.Marshal(nonePlanned(slices.Collect(maps.Keys(table))))
			if err != nil {
				t.Fatal(err)
			}
			for name, changes := range map[string]gateNeed{
				"failed plan": {Result: "failure"},
				// A job keeps the outputs it wrote before it failed.
				"failed after the plan": {Result: "failure", Outputs: map[string]string{"jobs": string(nothing)}},
				"cancelled plan":        {Result: "cancelled"},
				"no plan":               {Result: "success"},
				"empty plan":            {Result: "success", Outputs: map[string]string{"jobs": "{}"}},
				"unreadable plan":       {Result: "success", Outputs: map[string]string{"jobs": "{"}},
				"other type":            {Result: "success", Outputs: map[string]string{"jobs": "false"}},
			} {
				// What GitHub does without a plan: every planned job is skipped.
				if check(nil, func(n map[string]gateNeed) {
					for _, job := range want {
						n[job] = gateNeed{Result: "skipped"}
					}
					n["changes"] = changes
				}) == nil {
					t.Errorf("%s: the gate is green", name)
				}
			}
			if runGate(t, script, map[string]gateNeed{"changes": {Result: "success", Outputs: map[string]string{"jobs": "{}"}}}) == nil {
				t.Error("a gate without jobs is green")
			}
		})
	}
}

// nonePlanned is a plan that leaves every one of the jobs out.
func nonePlanned(jobs []string) map[string]bool {
	plan := map[string]bool{}
	for _, name := range jobs {
		plan[name] = false
	}
	return plan
}

func readGates(t *testing.T) map[string]goJob {
	t.Helper()
	jobs := map[string]goJob{}
	for name, node := range readJobNodes(t) {
		var job goJob
		if err := node.Decode(&job); err != nil {
			t.Fatal(err)
		}
		jobs[name] = job
	}
	return jobs
}
