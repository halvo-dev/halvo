package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"

	"go.yaml.in/yaml/v4"
)

// SPEC-0015 AC-01, D27 (TASK-0139): static mode runs in task lint, results
// mode in the CI job ac-coverage after every job that records results, and
// Taskfile.yml includes the M7 task files.

func readYAML(t *testing.T, path string, v any) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("../..", path)) //nolint:gosec // a repository file
	if err != nil {
		t.Fatal(err)
	}
	if err := yaml.Unmarshal(data, v); err != nil {
		t.Fatalf("%s: %v", path, err)
	}
	return string(data)
}

type taskfile struct {
	Includes map[string]struct {
		Taskfile string `yaml:"taskfile"`
		Flatten  bool   `yaml:"flatten"`
		Optional bool   `yaml:"optional"`
	} `yaml:"includes"`
	Tasks map[string]struct {
		Cmds []any  `yaml:"cmds"`
		Dir  string `yaml:"dir"`
	} `yaml:"tasks"`
}

func cmds(t *testing.T, tf taskfile, name string) []string {
	t.Helper()
	task, ok := tf.Tasks[name]
	if !ok {
		t.Fatalf("no task %s", name)
	}
	var out []string
	for _, c := range task.Cmds {
		if s, ok := c.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

// AC: SPEC-0015 AC-01
func TestWiringTaskfile(t *testing.T) {
	var tf taskfile
	readYAML(t, "Taskfile.yml", &tf)
	if !contains(cmds(t, tf, "lint"), "go run ./tools/accheck") {
		t.Error("task lint does not run go run ./tools/accheck")
	}
	var names []string
	for name, inc := range tf.Includes {
		names = append(names, name)
		if inc.Taskfile != "./taskfiles/"+name+".yml" || !inc.Flatten || !inc.Optional {
			t.Errorf("include %s: %+v (D27: ./taskfiles/<name>.yml, flatten, optional)", name, inc)
		}
	}
	sort.Strings(names)
	if want := "attack-long demo docs egg-catalog perf release release-check upgrade"; strings.Join(names, " ") != want {
		t.Errorf("includes %q, want %q", names, want)
	}
	if _, ok := tf.Tasks["vuln"]; ok {
		t.Error("vuln is still in Taskfile.yml (D27 moves it to taskfiles/release.yml)")
	}
	var rel taskfile
	readYAML(t, "taskfiles/release.yml", &rel)
	// TASK-0165 moved the policy into tools/licaudit; TASK-0195 added the
	// isolated codegen tool graph as a second command.
	if got := cmds(t, rel, "vuln"); len(got) < 1 || got[0] != "go run ./tools/licaudit vuln" {
		t.Errorf("taskfiles/release.yml vuln: %q", got)
	}
	// Follow delegated commands to the actual execution builders. Task/job
	// names may change, but each framework must still record its AC results.
	plan := loadTestWiring(t)
	for task, format := range map[string]string{
		"test": "gotest", "test:dbhost": "gotest", "test:daemon-root": "gotest", "web:check": "vitest", "e2e": "playwright",
	} {
		found := false
		for _, c := range cmds(t, tf, task) {
			found = found || recordsFramework(plannedCommand(c, plan, tf.Tasks[task].Dir), format)
		}
		if !found {
			t.Errorf("task %s does not record %s results", task, format)
		}
	}
	// TASK-0431: the installer's bats tests print TAP that accheck records.
	installRecords := false
	for _, c := range cmds(t, tf, "test:install") {
		installRecords = installRecords || (strings.Contains(c, "go run ./tools/accheck run -name bats -format bats-tap -- docker run ") &&
			strings.Contains(c, "bats --tap deploy/install/test") && !strings.Contains(c, "&& bats deploy/install/test"))
	}
	if !installRecords {
		t.Error("task test:install does not record its bats TAP results")
	}
	for name := range tf.Tasks {
		if !strings.HasPrefix(name, "e2e") {
			continue
		}
		for _, c := range cmds(t, tf, name) {
			words := plannedCommand(c, plan, tf.Tasks[name].Dir)
			if adjacent(words, "pnpm", "--dir", "test/e2e", "test") && !recordsFramework(words, "playwright") {
				t.Errorf("task %s runs Playwright without accheck run: %q", name, c)
			}
			if adjacent(words, "node", "--test") && !recordsFramework(words, "node-tap") {
				t.Errorf("task %s runs node --test without accheck run: %q", name, c)
			}
		}
	}
}

func loadTestWiring(t *testing.T) map[string][]string {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "go", "run", "-p=1", "./tools/ci/testselect", "wiring")
	cmd.Dir = "../.."
	data, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	var output map[string]json.RawMessage
	if err := json.Unmarshal(data, &output); err != nil {
		t.Fatal(err)
	}
	commands := map[string][]string{}
	for _, kind := range []string{"go", "harness", "playwright"} {
		var args []string
		if err := json.Unmarshal(output[kind], &args); err != nil {
			t.Fatal(err)
		}
		commands[kind] = args
	}
	return commands
}

func plannedCommand(command string, plan map[string][]string, dir string) []string {
	words := strings.Fields(command)
	for i, word := range words {
		if i < 2 || words[i-2] != "go" || words[i-1] != "run" {
			continue
		}
		tool := filepath.ToSlash(filepath.Clean(filepath.Join(dir, word)))
		if tool == "tools/accheck" {
			words[i] = "./tools/accheck"
		}
		if tool == "tools/ci/testselect" && i+1 < len(words) {
			if resolved, ok := plan[words[i+1]]; ok {
				return resolved
			}
		}
	}
	return words
}

func adjacent(words []string, want ...string) bool {
	for i := 0; i+len(want) <= len(words); i++ {
		match := true
		for j, value := range want {
			if words[i+j] != value {
				match = false
				break
			}
		}
		if match {
			return true
		}
	}
	return false
}

func recordingFlag(words []string, name string) string {
	for i, word := range words {
		if word == name && i+1 < len(words) {
			return words[i+1]
		}
		if strings.HasPrefix(word, name+"=") {
			return strings.TrimPrefix(word, name+"=")
		}
	}
	return ""
}

func recordsFramework(words []string, format string) bool {
	words = executableWords(words)
	if len(words) < 4 || !adjacent(words[:4], "go", "run", "./tools/accheck", "run") {
		return false
	}
	end := -1
	for i, word := range words {
		if word == "--" {
			end = i
			break
		}
	}
	if end < 0 || recordingFlag(words[:end], "-format") != format || recordingFlag(words[:end], "-name") == "" {
		return false
	}
	child := executableWords(words[end+1:])
	switch format {
	case "gotest":
		return len(child) >= 2 && child[0] == "go" && child[1] == "test"
	case "vitest":
		return recordingFlag(words[:end], "-root") == "../.." && len(child) > 0 && child[0] == "pnpm" && contains(child, "test")
	case "playwright":
		return recordingFlag(words[:end], "-reporter") == "./harness/reporter.ts" && len(child) > 0 && child[0] == "pnpm" && recordingFlag(child, "--dir") == "test/e2e" && contains(child, "test")
	case "node-tap":
		return len(child) > 0 && child[0] == "node" && contains(child, "--test")
	}
	return false
}

func executableWords(words []string) []string {
	for len(words) > 0 {
		switch words[0] {
		case "sudo", "env":
			words = words[1:]
			for len(words) > 0 && strings.HasPrefix(words[0], "-") {
				option := words[0]
				words = words[1:]
				if (option == "-u" || option == "--user" || option == "--unset") && len(words) > 0 {
					words = words[1:]
				}
			}
		default:
			if key, _, ok := strings.Cut(strings.Trim(words[0], "\"'"), "="); ok && regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`).MatchString(key) {
				words = words[1:]
				continue
			}
			return words
		}
	}
	return words
}

// Task: TASK-0351 AC-06
func TestRecordingPropertiesRejectLostEvidence(t *testing.T) {
	for _, command := range []string{
		"go test ./...",
		"go run ./tools/accheck run -name go -- go test ./...",
		"go run ./tools/accheck run -format gotest -- go test ./...",
		"go run ./tools/accheck run -name go -format gotest -- echo go",
		"go run ./tools/accheck run -name go -format gotest -- echo go test ./...",
		"echo go run ./tools/accheck run -name go -format gotest -- go test ./...",
	} {
		if recordsFramework(strings.Fields(command), "gotest") {
			t.Errorf("accepted missing evidence: %s", command)
		}
	}
	if !recordsFramework(strings.Fields("go run ./tools/accheck run -format gotest -name root -- sudo env PATH=$PATH go test ./..."), "gotest") {
		t.Fatal("root wrapper lost AC evidence")
	}
	for format, command := range map[string]string{
		"vitest":     "go run ./tools/accheck run -name web -format vitest -root ../.. -- echo pnpm run test",
		"playwright": "go run ./tools/accheck run -name e2e -format playwright -reporter ./harness/reporter.ts -- echo pnpm --dir test/e2e test",
		"node-tap":   "go run ./tools/accheck run -name harness -format node-tap -- echo node --test fixture.test.ts",
	} {
		if recordsFramework(strings.Fields(command), format) {
			t.Errorf("accepted echoed %s command", format)
		}
	}
}

type workflow struct {
	Env  map[string]string `yaml:"env"`
	Jobs map[string]struct {
		Needs       any               `yaml:"needs"`
		Permissions map[string]string `yaml:"permissions"`
		Steps       []struct {
			ID   string            `yaml:"id"`
			Uses string            `yaml:"uses"`
			Run  string            `yaml:"run"`
			With map[string]string `yaml:"with"`
		} `yaml:"steps"`
	} `yaml:"jobs"`
}

var artifactJobRe = regexp.MustCompile(`^ac-results-([a-z0-9-]+?)(?:--.*)?$`)

// hostedJobs are class jobs (SPEC-0015 D22) that run as a step of another
// ci.yml job: the SPEC-0012 D36 systemd suites run in daemon-root.
var hostedJobs = map[string]string{"systemd": "daemon-root"}

// AC: SPEC-0015 AC-01
func TestWiringCI(t *testing.T) {
	var wf workflow
	readYAML(t, ".github/workflows/ci.yml", &wf)
	cov, ok := wf.Jobs["ac-coverage"]
	if !ok {
		t.Fatal("no ac-coverage job")
	}
	needs := map[string]bool{}
	if list, ok := cov.Needs.([]any); ok {
		for _, n := range list {
			needs[n.(string)] = true //nolint:forcetypeassert // needs is a list of job IDs
		}
	}
	runs := false
	for _, s := range cov.Steps {
		runs = runs || strings.Contains(s.Run, "go run ./tools/accheck -results")
	}
	if !runs {
		t.Error("ac-coverage does not run accheck -results")
	}
	// TASK-0431: where the gate blocks, the e2e-eggs results of the same
	// head commit join this run's before accheck reads them.
	online, fetched, order := false, false, 0
	for i, s := range cov.Steps {
		if strings.Contains(s.Run, "go run ./tools/ci/peerrun -workflow e2e-eggs.yml -sha \"$HEAD_SHA\" -event \"$EVENT_NAME\" -ref \"$HEAD_REF\" -pr \"$PR_NUMBER\"") && s.ID == "online" {
			online = true
		}
		if strings.HasPrefix(s.Uses, "actions/download-artifact@") && s.With["run-id"] == "${{ steps.online.outputs.run_id }}" &&
			s.With["pattern"] == "ac-results-e2e-eggs--*" && s.With["path"] == "${{ runner.temp }}/ac-results" {
			fetched = online
		}
		if strings.Contains(s.Run, "go run ./tools/accheck -results") {
			order = i
		}
	}
	if !online || !fetched || order == 0 {
		t.Error("ac-coverage does not read the same-commit e2e-eggs results before accheck")
	}
	if cov.Permissions["actions"] != "read" || len(cov.Permissions) != 2 || cov.Permissions["contents"] != "read" {
		t.Errorf("ac-coverage permissions %v, want contents: read and actions: read", cov.Permissions)
	}
	uploads := 0
	hosted := map[string]bool{}
	for name, job := range wf.Jobs {
		records := false
		initializes := false
		var uploaded []string
		for _, s := range job.Steps {
			for _, line := range strings.Split(s.Run, "\n") {
				initializes = initializes || strings.TrimSpace(line) == "bash tools/ci/ac-results.sh"
			}
			if strings.Contains(s.Run, "accheck run") || strings.Contains(s.Run, "go run ./tools/ci/testselect go ") ||
				regexp.MustCompile(`^task (attack|test|test:dbhost|test:daemon-root|test:install|web:check|e2e(:[a-z-]+)?)( |$)`).MatchString(s.Run) {
				records = true
			}
			if strings.HasPrefix(s.Uses, "actions/upload-artifact@") && strings.HasPrefix(s.With["name"], "ac-results-") {
				uploaded = append(uploaded, s.With["name"])
			}
		}
		if records && len(uploaded) == 0 {
			t.Errorf("job %s records results but does not upload them", name)
		}
		if len(uploaded) == 0 {
			continue
		}
		if !initializes {
			t.Errorf("job %s does not initialize job-local %s", name, ResultsDirEnv)
		}
		uploads++
		for _, u := range uploaded {
			m := artifactJobRe.FindStringSubmatch(u)
			switch {
			case m != nil && m[1] == name:
			case m != nil && hostedJobs[m[1]] == name:
				hosted[m[1]] = true
			default:
				t.Errorf("job %s uploads %q; the artifact must name the job (ac-results-<job>[--<leg>])", name, u)
			}
		}
		if !needs[name] {
			t.Errorf("ac-coverage does not wait for job %s", name)
		}
	}
	// TASK-0431: every class job a step of another job runs uploads its
	// results under its own name, from the step that runs it.
	for job, host := range hostedJobs {
		if !hosted[job] {
			t.Errorf("job %s does not upload the results of %s (ac-results-%s--<leg>)", host, job, job)
		}
	}
	routed := false
	for _, s := range wf.Jobs["daemon-root"].Steps {
		if strings.Contains(s.Run, "halvo_systemd") {
			routed = strings.HasPrefix(s.Run, `AC_RESULTS_DIR="$AC_SYSTEMD_RESULTS_DIR" go run ./tools/ci/testselect go `)
		}
	}
	if !routed {
		t.Error("the systemd step does not record into AC_SYSTEMD_RESULTS_DIR")
	}
	// F1: an evidence kind never shares a name with a CI job (D24 evidence
	// is for classes no CI job runs); install-scripts leaves EvidenceKinds
	// when TASK-0119 adds that job.
	for name := range wf.Jobs {
		// TASK-0214 permits the expensive fresh-vm run outside CI, with
		// the same declaration and candidate commit; failure still wins.
		if EvidenceKinds[name] && name != "fresh-vm" {
			t.Errorf("ci.yml job %s is also a D24 evidence kind; remove it from EvidenceKinds", name)
		}
	}
	if uploads < 10 {
		t.Errorf("only %d jobs upload AC results", uploads)
	}
}
