package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"path"
	"regexp"
	"strings"

	"go.yaml.in/yaml/v4"
)

type goProofRun struct {
	packages []string
	run      *regexp.Regexp
}

type proofJob struct {
	goRuns     []goProofRun
	playwright bool
}

type proofMapping struct {
	jobs        map[string]proofJob
	quarantined map[target]bool
}

func (m proofMapping) allows(job string, t target) bool {
	j := m.jobs[job]
	if strings.HasPrefix(t.Package, "test/e2e/specs/") {
		return j.playwright
	}
	if m.quarantined[t] {
		return false
	}
	for _, r := range j.goRuns {
		if r.run != nil && !r.run.MatchString(t.Name) {
			continue
		}
		for _, pattern := range r.packages {
			if pattern == "./..." || pattern == t.Package {
				return true
			}
			if base, recursive := strings.CutSuffix(pattern, "/..."); recursive && (t.Package == base || strings.HasPrefix(t.Package, base+"/")) {
				return true
			}
		}
	}
	return false
}

func (m proofMapping) mapped(t target) bool {
	for job := range m.jobs {
		if m.allows(job, t) {
			return true
		}
	}
	return false
}

// D35: selection changes which packages a draft runs, not which results
// constitute proof. Map the blocking execution paths; release mode still
// requires an actual passing result for this target and candidate commit.
func loadProofMapping(root string) (proofMapping, error) {
	m := proofMapping{jobs: map[string]proofJob{}, quarantined: map[target]bool{}}
	b, err := read(root, "tools/ci/quarantine.json")
	if err != nil {
		return m, err
	}
	var quarantine []struct{ Kind, File, Test string }
	if err := json.Unmarshal(b, &quarantine); err != nil {
		return m, err
	}
	for _, q := range quarantine {
		if q.Kind == "go" {
			m.quarantined[target{"./" + path.Dir(q.File), q.Test}] = true
		}
	}
	b, err = read(root, "Taskfile.yml")
	if err != nil {
		return m, err
	}
	var taskfile struct {
		Tasks map[string]struct {
			Dir  string      `yaml:"dir"`
			Cmds []yaml.Node `yaml:"cmds"`
		} `yaml:"tasks"`
	}
	if err := yaml.Load(b, &taskfile); err != nil {
		return m, err
	}
	b, err = read(root, ".github/workflows/ci.yml")
	if err != nil {
		return m, err
	}
	type gate struct {
		If              string `yaml:"if"`
		ContinueOnError string `yaml:"continue-on-error"`
	}
	type defaults struct {
		Run struct {
			Dir string `yaml:"working-directory"`
		} `yaml:"run"`
	}
	var workflow struct {
		Defaults defaults `yaml:"defaults"`
		Jobs     map[string]struct {
			gate     `yaml:",inline"`
			Defaults defaults `yaml:"defaults"`
			Steps    []struct {
				gate `yaml:",inline"`
				Run  string `yaml:"run"`
				Dir  string `yaml:"working-directory"`
			} `yaml:"steps"`
		} `yaml:"jobs"`
	}
	if err := yaml.Load(b, &workflow); err != nil {
		return m, err
	}
	blocking := func(g gate) bool {
		return proofCondition(g.If) && (g.ContinueOnError == "" || g.ContinueOnError == "false")
	}
	for name, job := range workflow.Jobs {
		if !blocking(job.gate) {
			continue
		}
		var mapped proofJob
		add := func(command string) {
			if run, ok := selectorProofRun(command); ok {
				mapped.goRuns = append(mapped.goRuns, run)
			}
			if strings.HasPrefix(name, "e2e") && command == "go run ./tools/ci/testselect playwright" {
				mapped.playwright = true
			}
		}
		for _, step := range job.Steps {
			dir := workflow.Defaults.Run.Dir
			if job.Defaults.Run.Dir != "" {
				dir = job.Defaults.Run.Dir
			}
			if step.Dir != "" {
				dir = step.Dir
			}
			if !blocking(step.gate) || (dir != "" && dir != ".") {
				continue
			}
			add(step.Run)
			match := taskInvocation.FindStringSubmatch(step.Run)
			if match == nil {
				continue
			}
			task := taskfile.Tasks[match[1]]
			if task.Dir != "" && task.Dir != "." {
				continue
			}
			for _, cmd := range task.Cmds {
				if cmd.Kind == yaml.ScalarNode {
					add(cmd.Value)
				}
			}
		}
		if len(mapped.goRuns) > 0 || mapped.playwright {
			m.jobs[name] = mapped
		}
	}
	return m, nil
}

// Static eligibility follows only the reviewed full-matrix guards in ci.yml.
// Arbitrary expressions may restrict execution to another event/ref or a
// failure path, so recognizing a safe substring would overstate coverage.
func proofCondition(condition string) bool {
	condition = strings.TrimSpace(condition)
	if strings.HasPrefix(condition, "${{") && strings.HasSuffix(condition, "}}") {
		condition = strings.TrimSpace(condition[3 : len(condition)-2])
		if condition == "" {
			return false
		}
	}
	condition = strings.Join(strings.Fields(condition), " ")
	const forkGuard = "(github.event_name != 'pull_request' || github.event.pull_request.head.repo.full_name == github.repository)"
	switch condition {
	case "", "!cancelled()", forkGuard,
		forkGuard + " && (needs.changes.outputs.daemon_root == 'true')",
		forkGuard + " && (needs.changes.outputs.e2e == 'true')",
		forkGuard + " && (needs.changes.outputs.install_scripts == 'true')",
		"matrix.userns == 'off'":
		return true
	default:
		return false
	}
}

var (
	taskInvocation = regexp.MustCompile(`^task ([a-z][a-z0-9:-]*)(?: [A-Z_]+="[A-Za-z0-9_$/{.}:-]+")*$`)
	rootSelector   = regexp.MustCompile(`^sudo --preserve-env=[A-Z_,]+ env(?: "[A-Z_]+=[A-Za-z0-9_$/{.}:-]*")+ $`)
)

// Only recognize executable selector invocations, never an echo, a shell
// guard or dry run. loadProofMapping checks the effective working directory.
// Unsupported syntax fails closed until its mapping is reviewed.
func selectorProofRun(command string) (goProofRun, bool) {
	const runner = "go run ./tools/ci/testselect go"
	prefix, args, ok := strings.Cut(command, runner)
	if !ok || (prefix != "" && !rootSelector.MatchString(prefix)) || (args != "" && !strings.HasPrefix(args, " ")) {
		return goProofRun{}, false
	}
	if strings.ContainsAny(args, "\n\r") {
		return goProofRun{}, false
	}
	fs := flag.NewFlagSet("proof", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.String("base", "", "")
	fs.Bool("full", false, "")
	dry := fs.Bool("dry-run", false, "")
	fs.String("tags", "", "")
	run := fs.String("run", "", "")
	fs.Duration("timeout", 0, "")
	words := strings.Fields(args)
	for i, word := range words {
		if strings.HasPrefix(word, "'") && strings.HasSuffix(word, "'") && len(word) >= 2 {
			word = word[1 : len(word)-1]
		} else if strings.ContainsAny(word, ";&|<>`$\\\"()") {
			return goProofRun{}, false
		}
		if strings.ContainsRune(word, '\'') {
			return goProofRun{}, false
		}
		words[i] = word
	}
	if err := fs.Parse(words); err != nil || *dry {
		return goProofRun{}, false
	}
	r := goProofRun{packages: fs.Args()}
	if len(r.packages) == 0 {
		r.packages = []string{"./..."}
	}
	for i, pkg := range r.packages {
		if !strings.HasSuffix(pkg, "/.../") {
			pkg = strings.TrimSuffix(pkg, "/")
		}
		base := strings.TrimSuffix(pkg, "/...")
		if pkg != "./..." && (!strings.HasPrefix(pkg, "./") || path.Clean(base) != strings.TrimPrefix(base, "./") || strings.Contains(base, "...")) {
			return goProofRun{}, false
		}
		r.packages[i] = pkg
	}
	if *run != "" {
		var err error
		r.run, err = regexp.Compile(*run)
		if err != nil {
			return goProofRun{}, false
		}
	}
	return r, true
}

func (m proofMapping) require(t target) error {
	if !m.mapped(t) {
		return fmt.Errorf("no blocking CI job runs proving test: %s %s", t.Package, t.Name)
	}
	return nil
}
