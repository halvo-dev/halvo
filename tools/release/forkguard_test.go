package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

// Task: TASK-0325 AC-01
// Task: TASK-0325 AC-02
// Every real workflow passes: each job that can run on a self-hosted runner
// carries the fork guard and no checkout persists credentials. Only the
// allowlisted S-16 workflow can run on a fork-context trigger.
func TestRepositoryWorkflowsGuardSelfHostedJobs(t *testing.T) {
	p, err := checkForkGuards(repoRoot)
	if err != nil {
		t.Fatal(err)
	}
	if len(p) > 0 {
		t.Fatalf("fork guard problems:\n%s", strings.Join(p, "\n"))
	}
	// The check has something to check: the switched jobs exist.
	ci, err := os.ReadFile(filepath.Join(repoRoot, ".github", "workflows", "ci.yml"))
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(string(ci), "    if: "+forkGuard); n < 20 {
		t.Fatalf("ci.yml has %d guarded jobs, want at least 20", n)
	}
}

func TestS16ReviewTargetGuard(t *testing.T) {
	data, err := os.ReadFile(filepath.Join(repoRoot, s16ReviewWorkflow))
	if err != nil {
		t.Fatal(err)
	}
	if p := checkForkGuard(s16ReviewWorkflow, data); len(p) > 0 {
		t.Fatalf("trusted base workflow refused: %v", p)
	}
	if p := strings.Join(checkForkGuard(".github/workflows/another.yml", data), "\n"); !strings.Contains(p, "on.pull_request_target: runs with this repository's context") {
		t.Fatalf("the exception leaked to a different file: %q", p)
	}
	for _, tt := range []struct{ name, old, new string }{
		{"PR-controlled workflow definition", "  pull_request_target:", "  pull_request:"},
		{"PR can target an unprotected base", "    branches: [main]\n", ""},
		{"self-hosted runner", "runs-on: ubuntu-24.04", "runs-on: [self-hosted, halvo-ci]"},
		{"runner variable", "runs-on: ubuntu-24.04", "runs-on: ${{ vars.HALVO_LINUX_RUNNER }}"},
		{"workflow token can write", "  contents: read\n", "  contents: write\n"},
		{"job token can write", "      pull-requests: read\n", "      pull-requests: write\n"},
		{"job permissions missing", "    permissions:\n      contents: read\n      pull-requests: read\n", ""},
		{"head checkout", "ref: ${{ github.event.pull_request.base.sha }}", "ref: ${{ github.event.pull_request.head.sha }}"},
		{"other ref checkout", "ref: ${{ github.event.pull_request.base.sha }}", "ref: refs/heads/another"},
		{"other repository checkout", "          persist-credentials:", "          repository: other/repo\n          persist-credentials:"},
		{"checkout persists credentials", "persist-credentials: false", "persist-credentials: true"},
		{"secret in environment", "GH_TOKEN: ${{ github.token }}", "GH_TOKEN: ${{ secrets.REVIEW_TOKEN }}"},
		{"cache enabled", "cache: false", "cache: true"},
		{"shell bypass", "env -u GH_TOKEN go run ./tools/repocheck s16review", "true"},
		{"shell fetches PR code", "data=$(mktemp -d)", "git fetch origin \"$HEAD_REF\"\n          data=$(mktemp -d)"},
		{"arbitrary extra step", "      - name: Check the current head", "      - run: true\n      - name: Check the current head"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			mutated := strings.Replace(string(data), tt.old, tt.new, 1)
			if mutated == string(data) {
				t.Fatalf("workflow lacks %q", tt.old)
			}
			if p := checkForkGuard(s16ReviewWorkflow, []byte(mutated)); len(p) == 0 {
				t.Fatal("an unsafe change passed the exception")
			}
		})
	}
}

// Task: TASK-0460 AC-05
func TestCandidateWorkflowUsesPublicHostedRunners(t *testing.T) {
	data := readCandidateWorkflow(t)
	var wf guardWorkflow
	if err := yaml.Unmarshal([]byte(data), &wf); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(data, "Release candidate skipped (private repository)") {
		t.Fatal("private skips must be visible in the run title")
	}
	for name, job := range wf.Jobs {
		if job.If != candidatePublic || mayRunSelfHosted(job) {
			t.Errorf("%s must run only on a public hosted runner", name)
		}
	}
	selfHosted := strings.Replace(data, "runner: ubuntu-24.04\n", "runner: halvo-ci\n", 1)
	if p := strings.Join(checkForkGuard(candidateWorkflow, []byte(selfHosted)), "\n"); !strings.Contains(p, "jobs.image: can run on a self-hosted runner") {
		t.Fatalf("fork guard did not refuse a self-hosted candidate image job: %s", p)
	}
}

const guardedJob = `on:
  push:
    branches: [main]
  pull_request:
jobs:
  go:
    if: ` + forkGuard + `
    runs-on: ${{ fromJSON(vars.HALVO_LINUX_RUNNER || '"ubuntu-24.04"') }}
    steps:
      - uses: actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1 # v7.0.1
        with:
          persist-credentials: false
  hosted:
    runs-on: ubuntu-24.04
    steps:
      - run: true
`

// Task: TASK-0325 AC-02
// Each mutation of a guarded workflow is refused with its reason.
func TestForkGuardRefuses(t *testing.T) {
	if p := checkForkGuard("w.yml", []byte(guardedJob)); len(p) > 0 {
		t.Fatalf("baseline refused: %v", p)
	}
	selfHostedRunner := "    runs-on: ${{ fromJSON(vars.HALVO_LINUX_RUNNER || '\"ubuntu-24.04\"') }}"
	tests := []struct {
		name     string
		old, new string
		want     string
	}{
		{"guard missing", "    if: " + forkGuard + "\n", "", "jobs.go: can run on a self-hosted runner"},
		{"guard weakened by or", "    if: " + forkGuard, "    if: " + forkGuard + " || always()", "jobs.go: can run on a self-hosted runner"},
		{"guard behind another condition", "    if: " + forkGuard, "    if: always() && " + forkGuard, "jobs.go: can run on a self-hosted runner"},
		{"guard with an unbalanced tail", "    if: " + forkGuard, "    if: " + forkGuard + " && (true) || (true)", "jobs.go: can run on a self-hosted runner"},
		{"head repo check dropped", "    if: " + forkGuard, "    if: (github.event_name != 'pull_request')", "jobs.go: can run on a self-hosted runner"},
		{"runner switch without the guard", "    if: " + forkGuard + "\n" + selfHostedRunner, selfHostedRunner, "jobs.go: can run on a self-hosted runner"},
		{"hosted job moved to a self-hosted label list", "  hosted:\n    runs-on: ubuntu-24.04", "  hosted:\n    runs-on: [self-hosted, halvo-ci]", "jobs.hosted: can run on a self-hosted runner"},
		{"hosted job moved to a runner switch", "  hosted:\n    runs-on: ubuntu-24.04", "  hosted:\n    runs-on: ${{ fromJSON(vars.HALVO_ROOT_RUNNER || '\"ubuntu-24.04\"') }}", "jobs.hosted: can run on a self-hosted runner"},
		{"hosted job moved to a halvo label", "  hosted:\n    runs-on: ubuntu-24.04", "  hosted:\n    runs-on: halvo-root", "jobs.hosted: can run on a self-hosted runner"},
		{"pull_request_target", "  pull_request:\n", "  pull_request_target:\n", "on.pull_request_target: runs with this repository's context"},
		{"workflow_run", "  pull_request:\n", "  workflow_run:\n    workflows: [ci]\n", "on.workflow_run: runs with this repository's context"},
		{"issue_comment", "  pull_request:\n", "  issue_comment:\n", "on.issue_comment: runs with this repository's context"},
		{"other trigger with a self-hosted job", "  pull_request:\n", "  merge_group:\n", "on.merge_group: a workflow with self-hosted jobs starts only on"},
		{"checkout persists credentials", "          persist-credentials: false", "          persist-credentials: true", "jobs.go.steps[0]: actions/checkout must set persist-credentials: false"},
		{"checkout default credentials", "        with:\n          persist-credentials: false\n", "", "jobs.go.steps[0]: actions/checkout must set persist-credentials: false"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if !strings.Contains(guardedJob, tt.old) {
				t.Fatalf("fixture lacks %q", tt.old)
			}
			p := checkForkGuard("w.yml", []byte(strings.Replace(guardedJob, tt.old, tt.new, 1)))
			for _, line := range p {
				if strings.Contains(line, tt.want) {
					return
				}
			}
			t.Fatalf("want a problem containing %q, got %q", tt.want, p)
		})
	}
}

// Task: TASK-0325 AC-02
// The accepted forms: a ${{ }} wrapper, a further condition in parentheses,
// a hosted matrix, and a trigger list on a hosted-only workflow.
func TestForkGuardAccepts(t *testing.T) {
	for name, wf := range map[string]string{
		"wrapped guard": strings.Replace(guardedJob, "    if: "+forkGuard, "    if: ${{ "+forkGuard+" }}", 1),
		"guard and a further condition": strings.Replace(guardedJob, "    if: "+forkGuard,
			"    if: "+forkGuard+" && (github.event_name == 'pull_request' && !startsWith(github.head_ref, 'integration/'))", 1),
		"guard and a condition with a parenthesis in a string": strings.Replace(guardedJob, "    if: "+forkGuard,
			"    if: "+forkGuard+" && (contains(github.ref_name, ')'))", 1),
		"hosted matrix": `on: [push]
jobs:
  image:
    strategy:
      matrix:
        include:
          - runner: ubuntu-24.04
          - runner: ubuntu-24.04-arm
    runs-on: ${{ matrix.runner }}
    steps:
      - run: true
`,
		"hosted-only workflow may use another trigger": `on:
  release:
jobs:
  a:
    runs-on: ubuntu-24.04
    steps:
      - run: true
`,
	} {
		t.Run(name, func(t *testing.T) {
			if p := checkForkGuard("w.yml", []byte(wf)); len(p) > 0 {
				t.Fatalf("refused: %v", p)
			}
		})
	}
	// A matrix that can name a self-hosted runner, or whose runner values
	// are unknown, is not hosted and needs the guard.
	for name, matrix := range map[string]string{
		"self-hosted label in the list":    "        runner: [ubuntu-24.04, halvo-ci]\n",
		"computed include":                 "        runner: [ubuntu-24.04]\n        include: ${{ fromJSON(vars.X) }}\n",
		"computed exclude":                 "        runner: [ubuntu-24.04]\n        exclude: ${{ fromJSON(vars.X) }}\n",
		"include entry that is no mapping": "        include:\n          - runner: ubuntu-24.04\n          - ${{ fromJSON(vars.X) }}\n",
		"include entry with an expression": "        include:\n          - runner: ${{ vars.HALVO_LINUX_RUNNER }}\n",
		"computed matrix":                  "        runner: ${{ fromJSON(vars.X) }}\n",
	} {
		t.Run("not hosted: "+name, func(t *testing.T) {
			wf := "on: [push]\njobs:\n  image:\n    strategy:\n      matrix:\n" + matrix +
				"    runs-on: ${{ matrix.runner }}\n    steps:\n      - run: true\n"
			if p := checkForkGuard("w.yml", []byte(wf)); len(p) == 0 {
				t.Fatal("passed without the guard")
			}
		})
	}
}
