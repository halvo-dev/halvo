package main

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"path"
	"regexp"
	"sort"
	"strings"

	"go.yaml.in/yaml/v4"
)

type goProofRun struct {
	packages []string
	run      *regexp.Regexp
	tags     string
	release  bool
	// The CI build of this run: the runner's architectures (none when the
	// runner is not a known Linux runner) and the environment layers the
	// go command sees, outermost first.
	arches []string
	env    []envLayer
	// A root run (rootSelector) resets the environment to the preserved
	// variables and then applies its env assignments.
	sudo     bool
	preserve map[string]bool
	assigned envLayer
}

func (r goProofRun) selectorEnv(outer []envLayer) []envLayer {
	if !r.sudo {
		return outer
	}
	var result []envLayer
	for _, layer := range outer {
		kept := envLayer{}
		for k, v := range layer {
			if k == "*" || r.preserve[k] {
				kept[k] = v
			}
		}
		result = append(result, kept)
	}
	return append(result, r.assigned)
}

type proofJob struct {
	goRuns     []goProofRun
	playwright bool
}

// envLayer maps a variable to its value; unknownEnv marks a value that is
// an expression or not a plain string, and the key "*" a whole layer that
// cannot be read statically.
type envLayer map[string]string

const unknownEnv = "\x00unknown"

// ciRun is one blocking CI run that executes a target, with every build
// context it may use. A test proves D28 through it only when each of them
// builds and registers the test.
type ciRun struct {
	job      string
	variants []buildContext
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
		if r.covers(t) {
			return true
		}
	}
	return false
}

func (r goProofRun) covers(t target) bool {
	if isReleasePackage(t.Package) != r.release {
		return false
	}
	if r.run != nil && !r.run.MatchString(t.Name) {
		return false
	}
	// As in tools/ci/testselect matchPackages: "!" excludes, the last
	// matching pattern decides.
	covered := false
	for _, pattern := range r.packages {
		pattern, exclude := strings.CutPrefix(pattern, "!")
		base, recursive := strings.CutSuffix(pattern, "/...")
		if pattern == "./..." || pattern == t.Package || recursive && (t.Package == base || strings.HasPrefix(t.Package, base+"/")) {
			covered = !exclude
		}
	}
	return covered
}

// ciRuns returns the blocking runs that execute t with their build
// contexts. A test that builds only in CI (T-C11's root suites: linux,
// halvo_root, halvo_restic) is invisible to a host listing on macOS or
// without tags, yet CI runs it. Only a run that executes t lends its
// context; another job's tags never do. A run whose build cannot be derived
// statically lends none (fail closed).
func (m proofMapping) ciRuns(t target) []ciRun {
	if strings.HasPrefix(t.Package, "test/e2e/specs/") || m.quarantined[t] {
		return nil
	}
	var result []ciRun
	for name, j := range m.jobs {
		for _, r := range j.goRuns {
			if !r.covers(t) {
				continue
			}
			if variants, ok := r.variants(); ok {
				result = append(result, ciRun{name, variants})
			}
		}
	}
	sort.Slice(result, func(i, k int) bool { return result[i].job < result[k].job })
	return result
}

// buildVariables change which files a Go build selects. ci.yml sets none
// of them; a run that does is not modeled and lends no context.
var buildVariables = []string{"GOOS", "GOARCH", "GOEXPERIMENT", "GOAMD64", "GOARM", "GOARM64", "GO386", "GOENV", "GOWORK"}

var parallelismOnly = regexp.MustCompile(`^(?:\s*-p=[0-9]+)*\s*$`)

// variants derives every build context the run may use: GOOS linux, each
// architecture its runner may have, cgo as set or else both settings, and
// -race exactly when the selector runs without tags (tools/ci/testselect
// testFlags; Go requires cgo for it on Linux).
func (r goProofRun) variants() ([]buildContext, bool) {
	if len(r.arches) == 0 {
		return nil, false
	}
	values := func(key string) ([]string, bool) {
		var result []string
		for _, layer := range r.env {
			if _, ok := layer["*"]; ok {
				return nil, false
			}
			if v, ok := layer[key]; ok {
				if v == unknownEnv {
					return nil, false
				}
				result = append(result, v)
			}
		}
		return result, true
	}
	for _, key := range buildVariables {
		if v, ok := values(key); !ok || len(v) > 0 {
			return nil, false
		}
	}
	flags, ok := values("GOFLAGS")
	if !ok {
		return nil, false
	}
	for _, f := range flags {
		if !parallelismOnly.MatchString(f) {
			return nil, false
		}
	}
	cgo, ok := values("CGO_ENABLED")
	if !ok {
		return nil, false
	}
	settings := []bool{false, true}
	for i, v := range cgo {
		if v != "0" && v != "1" || i > 0 && v != cgo[0] {
			return nil, false
		}
		settings = []bool{v == "1"}
	}
	race := r.tags == ""
	if race {
		if len(settings) == 1 && !settings[0] {
			return nil, false
		}
		settings = []bool{true}
	}
	var result []buildContext
	for _, arch := range r.arches {
		for _, cgo := range settings {
			result = append(result, buildContext{GOOS: "linux", GOARCH: arch, Tags: r.tags, CGO: cgo, Race: race})
		}
	}
	return result, true
}

// linuxRunners resolves runs-on exactly; any other value, including an
// expression that merely contains one of these labels, is not a known Linux
// runner. The repository variables point at the maintainers' self-hosted
// Linux runners and are unset in a fork (CONTRIBUTING.md); their
// architecture is not recorded in the repository, so both count.
var linuxRunners = map[string][]string{
	"ubuntu-24.04":     {"amd64"},
	"ubuntu-22.04":     {"amd64"},
	"ubuntu-latest":    {"amd64"},
	"ubuntu-24.04-arm": {"arm64"},
	"ubuntu-22.04-arm": {"arm64"},
	`${{ fromJSON(vars.HALVO_LINUX_RUNNER || '"ubuntu-24.04"') }}`: {"amd64", "arm64"},
	`${{ fromJSON(vars.HALVO_ROOT_RUNNER || '"ubuntu-24.04"') }}`:  {"amd64", "arm64"},
}

func runnerArches(n yaml.Node) []string {
	if n.Kind != yaml.ScalarNode {
		return nil
	}
	return linuxRunners[strings.Join(strings.Fields(n.Value), " ")]
}

func writesEnvFile(script string) bool {
	return strings.Contains(script, "GITHUB_ENV") || strings.Contains(script, "GITHUB_PATH")
}

// These runner setup commands have reviewed effects. The AC helper writes
// only results-directory variables. A content change requires re-review,
// including any new commands the script calls.
const acResultsDigest = "eb99a4482baa5a8ecd2c12d82248a97c530576fb47090db3c03c8a93a7b0d5cd"

// aptInstallDigest covers one script; its callers differ in the packages.
const aptInstallDigest = "7c2b8db5809e4d4df8d2d04949eea45ab701e28ccc9555d8c9e90e64f971cc48"

var reviewedScripts = map[string]string{
	"bash tools/ci/prepare-host.sh":                                                           "9056aadf34d589fe0320b6cf88467122d76b5dbacc9fdab98b4743e7242a0c05",
	"bash tools/ci/ac-results.sh":                                                             acResultsDigest,
	"bash tools/ci/ac-results.sh AC_SYSTEMD_RESULTS_DIR":                                      acResultsDigest,
	"bash tools/ci/apt-install.sh make gcc libc6-dev zlib1g-dev xz-utils":                     aptInstallDigest,
	"bash tools/ci/apt-install.sh nftables e2fsprogs":                                         aptInstallDigest,
	"bash tools/ci/apt-install.sh nftables e2fsprogs jq":                                      aptInstallDigest,
	"bash tools/ci/apt-install.sh nftables e2fsprogs util-linux iproute2":                     aptInstallDigest,
	"bash tools/ci/apt-install.sh nftables e2fsprogs xfsprogs dmsetup":                        aptInstallDigest,
	"bash tools/ci/apt-install.sh nftables e2fsprogs xfsprogs dmsetup jq":                     aptInstallDigest,
	"bash tools/ci/apt-install.sh nftables e2fsprogs xfsprogs jq":                             aptInstallDigest,
	"bash tools/ci/retry.sh pnpm --dir test/e2e exec playwright install --with-deps chromium": "4c6ec79738093b880660bbe718987950b304ee22af8bb0163d0145c0b9fe982c",
	`.github/workflows/scripts/docker-userns.sh "$USERNS"`:                                    "5742114cbd3816a3bb9a3697c7a9f44587191ee499a19d067dc13843d4222d88",
	`.github/workflows/scripts/docker-userland-proxy.sh "$USERLAND_PROXY"`:                    "0c226625c42a1f7ca02624a0ea8a2550998bdef2b9e96e33eff954c7622b3e8e",
}

func setupAction(uses string, with yaml.Node) bool {
	switch uses {
	case "", "actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1",
		"actions/setup-go@d8cbb8045d7f43706b9177cceb36c1f91a6644d5",
		"go-task/setup-task@a00fbb05ce67b35648be3c78cbc9fd85354c757e",
		"actions/setup-node@949feb2413d6458794dcd2491c4babbbce0c15c1":
		return true
	case "pnpm/action-setup@73e46992e05b19abd31f2f3c20e0e7370d762115":
		// pnpm setup can run arbitrary package lifecycle scripts if asked.
		return with.Kind == 0
	default:
		return false
	}
}

// shellScriptCall recognizes shell interpreters and direct file execution
// in the shell forms the CI uses. Treat indirection through source or eval
// as opaque. This is a conservative check of CI wiring, not a shell parser.
func shellScriptCall(line string) bool {
	for _, segment := range shellSeparator.Split(line, -1) {
		for _, field := range strings.Fields(segment) {
			word := strings.Trim(field, `"'`)
			if word == "" {
				continue
			}
			switch path.Base(word) {
			case "bash", "sh", "dash", "zsh", "ksh", "source", ".", "eval":
				return true
			}
			switch word {
			case "if", "elif", "then", "else", "do", "!", "{", "sudo", "env", "exec", "command", "time":
				continue
			}
			if strings.Contains(word, "=") || strings.HasPrefix(word, "-") {
				continue
			}
			if strings.Contains(word, "/") || strings.HasSuffix(word, ".sh") || strings.HasPrefix(word, "$") {
				return true
			}
			break
		}
	}
	return false
}

func ciScriptWritesEnvFile(root, dir, script string) bool {
	if writesEnvFile(script) {
		return true
	}
	for raw := range strings.SplitSeq(script, "\n") {
		line := strings.TrimSpace(raw)
		if line == "" || strings.HasPrefix(line, "#") || !shellScriptCall(line) {
			continue
		}
		digest, ok := reviewedScripts[line]
		if !ok || (dir != "" && dir != ".") || strings.Contains(script, "cd ") || strings.Contains(script, "pushd ") {
			return true
		}
		file := strings.Fields(strings.TrimPrefix(line, "bash "))[0]
		data, err := read(root, file)
		if err != nil || fmt.Sprintf("%x", sha256.Sum256(data)) != digest {
			return true
		}
	}
	return false
}

var (
	shellSeparator = regexp.MustCompile("[;&|()`]")
	taskName       = regexp.MustCompile(`^[a-z][a-z0-9:-]*$`)
	taskVariable   = regexp.MustCompile(`^[A-Z_]+=`)
)

// taskCalls returns the tasks a shell script runs with the task CLI: every
// name after a "task" word up to the next shell separator or "--". ok is
// false when such a call has an argument it cannot read (a flag other than
// --silent, a variable, a template), so the caller fails closed. Comment
// lines run nothing.
func taskCalls(script string) (names []string, ok bool) {
	for line := range strings.SplitSeq(script, "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), "#") {
			continue
		}
		for _, segment := range shellSeparator.Split(line, -1) {
			fields := strings.Fields(segment)
			for i, f := range fields {
				if f != "task" && !strings.HasSuffix(f, "/task") {
					continue
				}
			args:
				for _, a := range fields[i+1:] {
					a = strings.Trim(a, `"'`)
					switch {
					case a == "--":
						break args
					case a == "-s" || a == "--silent":
					case taskName.MatchString(a):
						names = append(names, a)
					case taskVariable.MatchString(a):
					default:
						return nil, false
					}
				}
				break
			}
		}
	}
	return names, true
}

// taskfileTasks holds every task of the Taskfile as written, to find env
// file writes in any command form: a scalar, a cmd: or defer: mapping, a
// for: loop, a task: call, deps, or sh: variables.
type taskfileTasks map[string]yaml.Node

// writesEnvFile reports whether running the task can write GITHUB_ENV or
// GITHUB_PATH, following the tasks it calls. A task this Taskfile does not
// define (an include, a template) cannot be read, so it counts as a write.
func (ts taskfileTasks) writesEnvFile(name string, seen map[string]bool) bool {
	if seen[name] {
		return false
	}
	seen[name] = true
	n, ok := ts[name]
	if !ok {
		return true
	}
	return ts.nodeWritesEnvFile(&n, seen, false)
}

// loadTaskfileTasks reads the tasks of Taskfile.yml and of the Taskfiles it
// includes (flattened or under their namespace). globalWrites reports
// whether a top-level env or sh: variable of any of them, which runs with
// every task, can write an env file. An include that itself includes
// Taskfiles is not followed, so its tasks stay undefined (fail closed).
func loadTaskfileTasks(root string, b []byte) (tasks taskfileTasks, globalWrites bool, err error) {
	type rawTaskfile struct {
		Env      yaml.Node            `yaml:"env"`
		Vars     yaml.Node            `yaml:"vars"`
		Includes map[string]yaml.Node `yaml:"includes"`
		Tasks    taskfileTasks        `yaml:"tasks"`
	}
	var top rawTaskfile
	if err := yaml.Load(b, &top); err != nil {
		return nil, false, err
	}
	tasks = taskfileTasks{}
	files := []rawTaskfile{top}
	for ns, n := range top.Includes {
		var include struct {
			Taskfile string `yaml:"taskfile"`
			Flatten  bool   `yaml:"flatten"`
			Optional bool   `yaml:"optional"`
		}
		switch n.Kind {
		case yaml.ScalarNode:
			include.Taskfile = n.Value
		case yaml.MappingNode:
			for i := 0; i+1 < len(n.Content); i += 2 {
				k, v := n.Content[i].Value, n.Content[i+1].Value
				switch k {
				case "taskfile":
					include.Taskfile = v
				case "flatten":
					include.Flatten = v == "true"
				case "optional":
					include.Optional = v == "true"
				}
			}
		}
		b, err := read(root, path.Clean(include.Taskfile))
		if errors.Is(err, fs.ErrNotExist) && include.Optional {
			continue
		}
		if err != nil {
			return nil, false, fmt.Errorf("include %s of Taskfile.yml: %w", ns, err)
		}
		var f rawTaskfile
		if err := yaml.Load(b, &f); err != nil {
			return nil, false, fmt.Errorf("include %s of Taskfile.yml: %w", ns, err)
		}
		if len(f.Includes) > 0 {
			continue
		}
		prefix := ns + ":"
		if include.Flatten {
			prefix = ""
		}
		for name, task := range f.Tasks {
			tasks[prefix+name] = task
		}
		files = append(files, f)
	}
	for name, task := range top.Tasks {
		tasks[name] = task
	}
	for _, f := range files {
		globalWrites = globalWrites || tasks.nodeWritesEnvFile(&f.Env, map[string]bool{}, false) || tasks.nodeWritesEnvFile(&f.Vars, map[string]bool{}, false)
	}
	return tasks, globalWrites, nil
}

func (ts taskfileTasks) nodeWritesEnvFile(n *yaml.Node, seen map[string]bool, command bool) bool {
	switch n.Kind {
	case yaml.ScalarNode:
		// A Taskfile command may change directory before running a script.
		// Only the workflow's explicit root calls may use reviewed scripts.
		if writesEnvFile(n.Value) || command && ciScriptWritesEnvFile("", "task", n.Value) {
			return true
		}
		calls, ok := taskCalls(n.Value)
		if !ok {
			return true
		}
		for _, c := range calls {
			if ts.writesEnvFile(c, seen) {
				return true
			}
		}
	case yaml.MappingNode:
		for i := 0; i+1 < len(n.Content); i += 2 {
			k, v := n.Content[i], n.Content[i+1]
			switch k.Value {
			case "desc", "summary", "label", "prompt":
				continue
			case "task":
				if v.Kind != yaml.ScalarNode || ts.writesEnvFile(v.Value, seen) {
					return true
				}
				continue
			case "deps":
				if v.Kind != yaml.SequenceNode {
					return true
				}
				for _, d := range v.Content {
					if d.Kind == yaml.ScalarNode && ts.writesEnvFile(d.Value, seen) || d.Kind != yaml.ScalarNode && ts.nodeWritesEnvFile(d, seen, false) {
						return true
					}
				}
				continue
			}
			isCommand := k.Value == "cmds" || k.Value == "cmd" || k.Value == "defer" || k.Value == "sh"
			if ts.nodeWritesEnvFile(v, seen, isCommand) {
				return true
			}
		}
	case yaml.SequenceNode, yaml.DocumentNode:
		for _, c := range n.Content {
			if ts.nodeWritesEnvFile(c, seen, command) {
				return true
			}
		}
	case yaml.AliasNode:
		if n.Alias == nil || ts.nodeWritesEnvFile(n.Alias, seen, command) {
			return true
		}
	}
	return false
}

func decodeEnv(n yaml.Node) envLayer {
	layer := envLayer{}
	switch n.Kind {
	case 0:
		return layer
	case yaml.MappingNode:
		for i := 0; i+1 < len(n.Content); i += 2 {
			k, v := n.Content[i], n.Content[i+1]
			if v.Kind == yaml.ScalarNode && !strings.Contains(v.Value, "${{") {
				layer[k.Value] = v.Value
			} else {
				layer[k.Value] = unknownEnv
			}
		}
		return layer
	default:
		return envLayer{"*": unknownEnv}
	}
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
		Env   yaml.Node `yaml:"env"`
		Tasks map[string]struct {
			Dir  string      `yaml:"dir"`
			Env  yaml.Node   `yaml:"env"`
			Cmds []yaml.Node `yaml:"cmds"`
		} `yaml:"tasks"`
	}
	if err := yaml.Load(b, &taskfile); err != nil {
		return m, err
	}
	tasks, globalWrites, err := loadTaskfileTasks(root, b)
	if err != nil {
		return m, err
	}
	stepWritesEnvFile := func(dir, script string) bool {
		calls, ok := taskCalls(script)
		if !ok || len(calls) > 0 && globalWrites || ciScriptWritesEnvFile(root, dir, script) {
			return true
		}
		for _, c := range calls {
			if tasks.writesEnvFile(c, map[string]bool{}) {
				return true
			}
		}
		return false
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
		Defaults defaults  `yaml:"defaults"`
		Env      yaml.Node `yaml:"env"`
		Jobs     map[string]struct {
			gate     `yaml:",inline"`
			RunsOn   yaml.Node `yaml:"runs-on"`
			Env      yaml.Node `yaml:"env"`
			Defaults defaults  `yaml:"defaults"`
			Strategy struct {
				Matrix yaml.Node `yaml:"matrix"`
			} `yaml:"strategy"`
			Steps []struct {
				gate `yaml:",inline"`
				Run  string    `yaml:"run"`
				Dir  string    `yaml:"working-directory"`
				Env  yaml.Node `yaml:"env"`
				Uses string    `yaml:"uses"`
				With yaml.Node `yaml:"with"`
			} `yaml:"steps"`
		} `yaml:"jobs"`
	}
	if err := yaml.Load(b, &workflow); err != nil {
		return m, err
	}
	blocking := func(g gate, job string, offLeg bool) bool {
		return proofCondition(g.If, job, offLeg) && (g.ContinueOnError == "" || g.ContinueOnError == "false")
	}
	for name, job := range workflow.Jobs {
		if !blocking(job.gate, name, false) {
			continue
		}
		var mapped proofJob
		arches := runnerArches(job.RunsOn)
		offLeg := matrixHasUsernsOff(job.Strategy.Matrix)
		add := func(command string, env []envLayer, prior bool) {
			const releaseTests = "go run ./tools/accheck run -name go-release -format gotest -C " + releaseModuleDir + " -- go test -race -shuffle=on -timeout 90m ./..."
			run, ok := selectorProofRun(command)
			if command == releaseTests {
				run, ok = goProofRun{packages: []string{"./" + releaseModuleDir + "/..."}, release: true}, true
			}
			if ok {
				run.arches = arches
				run.env = run.selectorEnv(env)
				mapped.goRuns = append(mapped.goRuns, run)
			}
			if !prior && strings.HasPrefix(name, "e2e") && command == "go run ./tools/ci/testselect playwright" {
				mapped.playwright = true
			}
		}
		// A step that writes GITHUB_ENV or GITHUB_PATH changes the
		// environment of every later step in ways env maps do not show, so
		// later runs lend no build (fail closed). This applies to any such
		// step, blocking or not, and to every task it runs.
		tainted := false
		for _, step := range job.Steps {
			prior := tainted
			// A one-line block scalar (run: |) runs the same command.
			run := strings.TrimSpace(step.Run)
			dir := workflow.Defaults.Run.Dir
			if job.Defaults.Run.Dir != "" {
				dir = job.Defaults.Run.Dir
			}
			if step.Dir != "" {
				dir = step.Dir
			}
			tainted = tainted || stepWritesEnvFile(dir, step.Run) || !setupAction(step.Uses, step.With)
			if !blocking(step.gate, "", offLeg) || (dir != "" && dir != ".") {
				continue
			}
			env := []envLayer{decodeEnv(workflow.Env), decodeEnv(job.Env), decodeEnv(step.Env)}
			if prior {
				env = append(env, envLayer{"*": unknownEnv})
			}
			add(run, env, prior)
			match := taskInvocation.FindStringSubmatch(run)
			if match == nil {
				continue
			}
			task := taskfile.Tasks[match[1]]
			if task.Dir != "" && task.Dir != "." {
				continue
			}
			env = append(env, decodeEnv(taskfile.Env), decodeEnv(task.Env))
			for _, cmd := range task.Cmds {
				if cmd.Kind == yaml.ScalarNode {
					add(cmd.Value, env, prior)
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
// TASK-0627: a job may follow the CI plan, but only its own entry; the
// results of a run count for a release only when that plan was a full one
// (verdict.go). job is empty for a step, which has no entry.
func proofCondition(condition, job string, offLeg bool) bool {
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
	case "", "!cancelled()", forkGuard:
		return true
	case forkGuard + " && (fromJSON(needs.changes.outputs.jobs)['" + job + "'])":
		return job != ""
	case "matrix.userns == 'off'":
		return offLeg
	default:
		return false
	}
}

// Credit the guarded step only when a literal matrix shows an off leg.
// Includes can add legs, while exclusions and expressions can remove them
// or make them unknowable here.
func matrixHasUsernsOff(matrix yaml.Node) bool {
	if matrix.Kind != yaml.MappingNode {
		return false
	}
	var axisOff, includeOff bool
	for i := 0; i+1 < len(matrix.Content); i += 2 {
		key, value := matrix.Content[i].Value, matrix.Content[i+1]
		if value.Kind != yaml.SequenceNode {
			return false
		}
		switch key {
		case "exclude":
			if len(value.Content) != 0 {
				return false
			}
		case "include":
			for _, leg := range value.Content {
				if leg.Kind != yaml.MappingNode {
					return false
				}
				for j := 0; j+1 < len(leg.Content); j += 2 {
					k, v := leg.Content[j].Value, leg.Content[j+1]
					if k == "userns" && v.Kind == yaml.ScalarNode && v.Value == "off" {
						includeOff = true
					}
				}
			}
		default:
			if len(value.Content) == 0 {
				return false
			}
			for _, v := range value.Content {
				if v.Kind != yaml.ScalarNode || strings.Contains(v.Value, "${{") {
					return false
				}
				axisOff = axisOff || key == "userns" && v.Value == "off"
			}
		}
	}
	return axisOff || includeOff
}

var (
	taskInvocation = regexp.MustCompile(`^task ([a-z][a-z0-9:-]*)(?: [A-Z_]+="[A-Za-z0-9_$/{.}:-]+")*$`)
	rootSelector   = regexp.MustCompile(`^sudo --preserve-env=([A-Z_,]+) env((?: "[A-Z_]+=[A-Za-z0-9_$/{.}:-]*")+) $`)
	rootAssignment = regexp.MustCompile(`"([A-Z_]+)=([^"]*)"`)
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
	tags := fs.String("tags", "", "")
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
	r := goProofRun{packages: fs.Args(), tags: *tags}
	if m := rootSelector.FindStringSubmatch(prefix); m != nil {
		r.sudo, r.preserve, r.assigned = true, map[string]bool{}, envLayer{}
		for _, k := range strings.Split(m[1], ",") {
			r.preserve[k] = true
		}
		for _, a := range rootAssignment.FindAllStringSubmatch(m[2], -1) {
			r.assigned[a[1]] = a[2]
			if strings.Contains(a[2], "$") {
				r.assigned[a[1]] = unknownEnv // shell expansion
			}
		}
	}
	if len(r.packages) == 0 {
		r.packages = []string{"./..."}
	}
	for i, pkg := range r.packages {
		pkg, exclude := strings.CutPrefix(pkg, "!")
		if !strings.HasSuffix(pkg, "/.../") {
			pkg = strings.TrimSuffix(pkg, "/")
		}
		base := strings.TrimSuffix(pkg, "/...")
		if pkg != "./..." && (!strings.HasPrefix(pkg, "./") || path.Clean(base) != strings.TrimPrefix(base, "./") || strings.Contains(base, "...")) {
			return goProofRun{}, false
		}
		if exclude {
			pkg = "!" + pkg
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
