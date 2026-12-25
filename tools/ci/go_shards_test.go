package ci_test

import (
	"encoding/json"
	"os"
	"os/exec"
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

func readGoJobs(t *testing.T) map[string]goJob {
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
	jobs := map[string]goJob{}
	for name, node := range workflow.Jobs {
		if name != "go" && !strings.HasPrefix(name, "go-") {
			continue
		}
		var job goJob
		if err := node.Decode(&job); err != nil {
			t.Fatal(err)
		}
		jobs[name] = job
	}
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
		if !strings.HasPrefix(name, "go-tests-") {
			continue
		}
		shards++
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
				if step.If != "${{ !cancelled() }}" || step.ContinueOnError != "true" || step.Env["GOFLAGS"] != "-p=2" {
					t.Fatalf("%s quarantine report must run once, even after failure, with -p=2", name)
				}
				reportPatterns = strings.TrimPrefix(args, " -- ")
			}
		}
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

func listShardPackages(t *testing.T, patterns ...string) []string {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "go", append([]string{"list"}, patterns...)...) //nolint:gosec // repository package patterns
	cmd.Dir = "../.."
	cmd.Env = append(os.Environ(), "GOOS=linux", "GOARCH=amd64", "CGO_ENABLED=1")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("go list %v: %v\n%s", patterns, err, out)
	}
	return strings.Fields(string(out))
}

// Task: TASK-0495 AC-02
// Task: TASK-0495 AC-03
func TestRequiredGoGate(t *testing.T) {
	jobs := readGoJobs(t)
	gate := jobs["go"]
	const guard = "(github.event_name != 'pull_request' || github.event.pull_request.head.repo.full_name == github.repository)"
	if gate.Name != "lint and test" || gate.If != guard+" && (!cancelled())" || gate.ContinueOnError != "" {
		// TASK-0626: !cancelled() still runs after a failed, timed-out or
		// skipped job, but does not keep a cancelled run alive (docs/dev/ci.md).
		t.Fatal("the required gate must evaluate its dependencies on every in-repository run that is not cancelled")
	}
	var want []string
	for name, job := range jobs {
		if name == "go" {
			continue
		}
		if job.If != guard || len(job.Needs) != 0 || job.ContinueOnError != "" {
			t.Errorf("%s must be an independent, blocking, fork-guarded job", name)
		}
		want = append(want, name)
	}
	slices.Sort(want)
	slices.Sort(gate.Needs)
	if !slices.Equal(gate.Needs, want) {
		t.Fatalf("gate needs %v, want %v", gate.Needs, want)
	}
	if len(gate.Steps) != 1 || gate.Steps[0].If != "" || gate.Steps[0].ContinueOnError != "" ||
		gate.Steps[0].Env["GO_RESULTS"] != "${{ toJSON(needs) }}" {
		t.Fatal("the gate must make a blocking check of the actual job results")
	}
	for _, result := range []string{"success", "failure", "cancelled", "skipped"} {
		for _, name := range want {
			t.Run(result+"/"+name, func(t *testing.T) {
				results := map[string]map[string]string{}
				for _, need := range want {
					results[need] = map[string]string{"result": "success"}
				}
				results[name]["result"] = result
				payload, err := json.Marshal(results)
				if err != nil {
					t.Fatal(err)
				}
				cmd := exec.CommandContext(t.Context(), "bash", "-e", "-c", gate.Steps[0].Run) //nolint:gosec // exercise the gate from the checked-in workflow
				cmd.Env = append(os.Environ(), "GO_RESULTS="+string(payload))
				out, err := cmd.CombinedOutput()
				if (err == nil) != (result == "success") {
					t.Errorf("gate returned %v\n%s", err, out)
				}
			})
		}
	}
}
