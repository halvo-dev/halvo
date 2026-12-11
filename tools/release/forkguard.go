package main

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"go.yaml.in/yaml/v3"
)

// TASK-0325: once the repository is public, code from a fork's pull request
// must never reach the self-hosted runners on the maintainer's Mac
// (HALVO_LINUX_RUNNER, HALVO_ROOT_RUNNER). Every job that can run on a
// self-hosted runner carries forkGuard as its job condition, workflows with
// such jobs start only on triggers that never run fork code with the base
// repository's context, and no checkout keeps credentials on disk.

// forkGuard is the job condition of every job that can run on a self-hosted
// runner: it runs for pushes, schedules and manual runs, and for pull
// requests only when the head branch lives in this repository. A deleted
// fork has a null head repository, which differs too.
const forkGuard = "(github.event_name != 'pull_request' || github.event.pull_request.head.repo.full_name == github.repository)"

// selfHostedTriggers are the only triggers a workflow with a self-hosted job
// may use: each runs code a maintainer pushed, except pull_request, whose
// fork case forkGuard skips.
var selfHostedTriggers = []string{"push", "pull_request", "schedule", "workflow_dispatch"}

// forbiddenTriggers run with the base repository's token, secrets and
// variables while a fork controls the input or the code, so no workflow
// uses them.
var forbiddenTriggers = []string{"pull_request_target", "workflow_run", "issue_comment", "pull_request_review", "pull_request_review_comment"}

// hostedLabel matches the GitHub-hosted runner labels; any other runs-on
// value (a label, a group, an expression) can select a self-hosted runner.
var hostedLabel = regexp.MustCompile(`^(ubuntu|windows|macos)-[0-9a-z.]+(-arm)?$`)

// matrixRef is a runs-on of exactly one matrix value.
var matrixRef = regexp.MustCompile(`^\$\{\{\s*matrix\.([A-Za-z_][A-Za-z0-9_-]*)\s*\}\}$`)

type guardJob struct {
	RunsOn   yaml.Node `yaml:"runs-on"`
	If       string    `yaml:"if"`
	Uses     string    `yaml:"uses"`
	Strategy struct {
		Matrix yaml.Node `yaml:"matrix"`
	} `yaml:"strategy"`
	Steps []struct {
		Uses string         `yaml:"uses"`
		With map[string]any `yaml:"with"`
	} `yaml:"steps"`
}

type guardWorkflow struct {
	On   yaml.Node           `yaml:"on"`
	Jobs map[string]guardJob `yaml:"jobs"`
}

// checkForkGuards checks every workflow file under .github/workflows.
func checkForkGuards(root string) ([]string, error) {
	dir := filepath.Join(root, ".github", "workflows")
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var problems []string
	for _, e := range entries {
		ext := filepath.Ext(e.Name())
		if e.IsDir() || (ext != ".yml" && ext != ".yaml") {
			continue
		}
		data, err := os.ReadFile(filepath.Join(dir, e.Name())) //nolint:gosec // repository file
		if err != nil {
			return nil, err
		}
		problems = append(problems, checkForkGuard(e.Name(), data)...)
	}
	return problems, nil
}

// checkForkGuard checks one workflow (TASK-0325 AC-01, AC-02).
func checkForkGuard(name string, data []byte) []string {
	var problems []string
	add := func(f string, a ...any) { problems = append(problems, name+": "+fmt.Sprintf(f, a...)) }
	var wf guardWorkflow
	if err := yaml.Unmarshal(data, &wf); err != nil {
		return []string{name + ": " + err.Error()}
	}
	triggers, err := workflowTriggers(wf.On)
	if err != nil {
		add("on: %v", err)
	}
	for _, t := range triggers {
		if slices.Contains(forbiddenTriggers, t) {
			add("on.%s: runs with this repository's context for fork input; not allowed (TASK-0325)", t)
		}
	}
	jobNames := make([]string, 0, len(wf.Jobs))
	for n := range wf.Jobs {
		jobNames = append(jobNames, n)
	}
	slices.Sort(jobNames)
	selfHosted := false
	for _, n := range jobNames {
		job := wf.Jobs[n]
		for i, s := range job.Steps {
			if !strings.HasPrefix(s.Uses, "actions/checkout@") {
				continue
			}
			if v, ok := s.With["persist-credentials"].(bool); !ok || v {
				add("jobs.%s.steps[%d]: actions/checkout must set persist-credentials: false", n, i)
			}
		}
		if !mayRunSelfHosted(job) {
			continue
		}
		selfHosted = true
		if !hasForkGuard(job.If) {
			add("jobs.%s: can run on a self-hosted runner but its if: does not start with the fork guard %s (a further condition goes after ` && (`...`)`)", n, forkGuard)
		}
	}
	if selfHosted {
		for _, t := range triggers {
			if !slices.Contains(selfHostedTriggers, t) && !slices.Contains(forbiddenTriggers, t) {
				add("on.%s: a workflow with self-hosted jobs starts only on %s", t, strings.Join(selfHostedTriggers, ", "))
			}
		}
	}
	return problems
}

// workflowTriggers returns the event names of on: in its string, list and
// mapping forms.
func workflowTriggers(on yaml.Node) ([]string, error) {
	switch on.Kind {
	case yaml.ScalarNode:
		return []string{on.Value}, nil
	case yaml.SequenceNode:
		var out []string
		for _, n := range on.Content {
			out = append(out, n.Value)
		}
		return out, nil
	case yaml.MappingNode:
		var out []string
		for i := 0; i+1 < len(on.Content); i += 2 {
			out = append(out, on.Content[i].Value)
		}
		return out, nil
	}
	return nil, fmt.Errorf("missing or unreadable trigger")
}

// mayRunSelfHosted reports whether a job can land on a self-hosted runner.
// Only a GitHub-hosted label, or a matrix value whose every entry is one,
// counts as hosted; a reusable workflow call (no runs-on here) does not.
func mayRunSelfHosted(job guardJob) bool {
	if job.RunsOn.Kind != yaml.ScalarNode {
		return true
	}
	label := strings.TrimSpace(job.RunsOn.Value)
	if hostedLabel.MatchString(label) {
		return false
	}
	m := matrixRef.FindStringSubmatch(label)
	if m == nil {
		return true
	}
	values := matrixValues(job.Strategy.Matrix, m[1])
	if len(values) == 0 {
		return true
	}
	for _, v := range values {
		if !hostedLabel.MatchString(v) {
			return true
		}
	}
	return false
}

// matrixValues collects the scalar values of one matrix key from the key's
// list and from include entries. A non-scalar or expression value makes the
// result contain that raw text, which no hosted label matches.
func matrixValues(matrix yaml.Node, key string) []string {
	if matrix.Kind != yaml.MappingNode {
		return []string{"<matrix is not a mapping>"}
	}
	var out []string
	scalars := func(n *yaml.Node) {
		if n.Kind == yaml.ScalarNode {
			out = append(out, n.Value)
			return
		}
		out = append(out, "<non-scalar>")
	}
	for i := 0; i+1 < len(matrix.Content); i += 2 {
		k, v := matrix.Content[i].Value, matrix.Content[i+1]
		switch {
		case k == key && v.Kind == yaml.SequenceNode:
			for _, n := range v.Content {
				scalars(n)
			}
		case k == key:
			scalars(v)
		case k == "include" && v.Kind == yaml.SequenceNode:
			for _, entry := range v.Content {
				if entry.Kind != yaml.MappingNode {
					// An expression entry can expand to any runner.
					out = append(out, "<include entry is not a mapping>")
					continue
				}
				for j := 0; j+1 < len(entry.Content); j += 2 {
					if entry.Content[j].Value == key {
						scalars(entry.Content[j+1])
					}
				}
			}
		case k == "exclude" && v.Kind == yaml.SequenceNode:
			// exclude only removes combinations.
		case k == "include" || k == "exclude":
			// e.g. ${{ fromJSON(vars.X) }}: the runner values are unknown.
			out = append(out, "<"+k+" is not a list>")
		default:
			if strings.Contains(v.Value, "${{") {
				out = append(out, v.Value) // a computed matrix can add any value
			}
		}
	}
	return out
}

// hasForkGuard accepts exactly forkGuard, or forkGuard && (rest) where the
// parenthesis after && closes at the very end, so no || can bypass it. A
// ${{ }} wrapper is allowed.
func hasForkGuard(cond string) bool {
	c := strings.TrimSpace(cond)
	if strings.HasPrefix(c, "${{") && strings.HasSuffix(c, "}}") {
		c = strings.TrimSpace(c[3 : len(c)-2])
	}
	if c == forkGuard {
		return true
	}
	rest, ok := strings.CutPrefix(c, forkGuard+" && (")
	if !ok || !strings.HasSuffix(rest, ")") {
		return false
	}
	// The opening parenthesis consumed above must close at the last byte.
	depth := 1
	quoted := false
	for i := 0; i < len(rest); i++ {
		switch ch := rest[i]; {
		case ch == '\'':
			quoted = !quoted
		case quoted:
		case ch == '(':
			depth++
		case ch == ')':
			depth--
			if depth == 0 {
				return i == len(rest)-1
			}
		}
	}
	return false
}
