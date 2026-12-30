// testselect plans affected CI tests and keeps external-state tests uncached.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"go.yaml.in/yaml/v4"
)

func command(name string, args ...string) (*exec.Cmd, error) {
	var cmd *exec.Cmd
	switch name {
	case "go":
		cmd = exec.CommandContext(context.Background(), "go")
	case "git":
		cmd = exec.CommandContext(context.Background(), "git")
	case "node":
		cmd = exec.CommandContext(context.Background(), "node")
	default:
		return nil, fmt.Errorf("unsupported CI executable: %s", name)
	}
	// Each executable is fixed above. Arguments are separate argv entries,
	// never shell text, including Git filenames and test-name patterns.
	cmd.Args = append(cmd.Args, args...)
	return cmd, nil
}

func output(name string, args ...string) ([]byte, error) {
	c, err := command(name, args...)
	if err != nil {
		return nil, err
	}
	c.Stderr = os.Stderr
	return c.Output()
}

func execute(args []string) error {
	fmt.Printf("+ %s\n", strings.Join(args, " "))
	c, err := command(args[0], args[1:]...)
	if err != nil {
		return err
	}
	c.Stdout, c.Stderr, c.Stdin = os.Stdout, os.Stderr, os.Stdin
	return c.Run()
}

// pullRequest reads the draft flag, the base commit and the head commit of
// the event.
func pullRequest() (draft bool, base, head string, err error) {
	file := os.Getenv("GITHUB_EVENT_PATH")
	root, err := os.OpenRoot(filepath.Dir(file))
	if err != nil {
		return false, "", "", err
	}
	defer func() { _ = root.Close() }()
	data, err := root.ReadFile(filepath.Base(file))
	if err != nil {
		return false, "", "", err
	}
	var event struct {
		PullRequest struct {
			Draft *bool
			Base  struct{ SHA string }
			Head  struct{ SHA string }
		} `json:"pull_request"`
	}
	if err := json.Unmarshal(data, &event); err != nil {
		return false, "", "", err
	}
	if event.PullRequest.Draft == nil {
		return false, "", "", errors.New("missing PR draft flag")
	}
	base = event.PullRequest.Base.SHA
	if len(base) != 40 && len(base) != 64 {
		return false, "", "", errors.New("invalid PR base SHA")
	}
	for _, c := range base {
		if !strings.ContainsRune("0123456789abcdef", c) {
			return false, "", "", errors.New("invalid PR base SHA")
		}
	}
	return *event.PullRequest.Draft, base, event.PullRequest.Head.SHA, nil
}

func draftPullRequest() (bool, error) {
	if os.Getenv("GITHUB_EVENT_NAME") != "pull_request" {
		return false, nil
	}
	draft, _, _, err := pullRequest()
	return draft, err
}

// testedBase is the commit a pull request run compares with. GitHub tests a
// merge commit of the base branch and the head; its first parent can be newer
// than the base the event names. A change that main contained and reverted in
// between would be missing from the diff with the older one. Any other
// checkout compares with the base of the event.
func testedBase() (string, error) {
	_, base, head, err := pullRequest()
	if err != nil {
		return "", err
	}
	parents, err := output("git", "rev-parse", "HEAD^@")
	if err != nil {
		return "", fmt.Errorf("parents of the tested commit: %w", err)
	}
	if p := strings.Fields(string(parents)); len(p) == 2 && p[1] == head {
		return p[0], nil
	}
	return base, nil
}

// changes returns the paths a pull request changes, or full for every other
// event. A missing base commit or a failing diff is an error, never "nothing".
func changes(base string, force bool) (changed []string, full bool, err error) {
	if force || os.Getenv("HALVO_CI_FULL") == "1" || os.Getenv("GITHUB_REF_TYPE") == "tag" || strings.HasPrefix(os.Getenv("GITHUB_REF"), "refs/tags/") {
		return nil, true, nil
	}
	if base == "" {
		if os.Getenv("GITHUB_EVENT_NAME") != "pull_request" {
			return nil, true, nil
		}
		if base, err = testedBase(); err != nil {
			return nil, false, err
		}
	}
	data, err := output("git", "diff", "--no-renames", "--name-only", "-z", base+"...HEAD", "--")
	if err != nil {
		return nil, false, fmt.Errorf("changed paths since %s: %w", base, err)
	}
	if len(data) == 0 {
		return nil, false, nil
	}
	return strings.Split(strings.TrimSuffix(string(data), "\x00"), "\x00"), false, nil
}

func listPackages(tags string, patterns []string, env ...string) ([]Package, error) {
	args := []string{"list", "-deps", "-test", "-json"}
	if tags != "" {
		args = append(args, "-tags", tags)
	}
	args = append(args, patterns...)
	c, err := command("go", args...)
	if err != nil {
		return nil, err
	}
	c.Stderr = os.Stderr
	if len(env) > 0 {
		c.Env = append(os.Environ(), env...)
	}
	data, err := c.Output()
	if err != nil {
		return nil, err
	}
	return decodePackages(bytes.NewReader(data))
}

func goTests(args []string, entries []quarantine) error {
	fs := flag.NewFlagSet("go", flag.ContinueOnError)
	base := fs.String("base", "", "explicit merge-base ref (local dry runs)")
	full := fs.Bool("full", false, "select every package")
	dry := fs.Bool("dry-run", false, "list selected packages and cache policy")
	tags := fs.String("tags", "", "Go build tags (always external-state tests)")
	run := fs.String("run", "", "Go test name filter")
	timeout := fs.Duration("timeout", 0, "package timeout (default 30m; root suites 25m; other tagged suites 10m)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *timeout < 0 {
		return errors.New("test timeout must be positive")
	}
	if *timeout == 0 {
		*timeout = defaultTestTimeout(*tags)
	}
	patterns := fs.Args()
	if len(patterns) == 0 {
		patterns = []string{"./..."}
	}
	root, err := os.Getwd()
	if err != nil {
		return err
	}
	// The same decision as the CI plan: a package runs here exactly when the
	// plan needs its job for it.
	plan, err := planRun(*base, *full, func() (inputs, error) { return loadInputs(root) })
	if err != nil {
		return err
	}
	all := plan.All
	packages, err := listPackages(*tags, []string{"./..."})
	if err != nil {
		return err
	}
	selected := selectPackages(root, packages, plan)
	wanted, err := requestedPackages(root, *tags, patterns)
	if err != nil {
		return err
	}
	type group struct {
		external bool
		skip     string
	}
	groups := map[group][]string{}
	for _, p := range selected {
		if wanted[p.ImportPath] && len(p.TestGoFiles)+len(p.XTestGoFiles) > 0 {
			ext := externalState(p, packages, *tags)
			var quarantined []quarantine
			for _, e := range entries {
				if e.Kind == "go" && filepath.Join(root, filepath.Dir(e.File)) == p.Dir {
					quarantined = append(quarantined, e)
				}
			}
			key := group{ext, skipPattern(quarantined, "go")}
			groups[key] = append(groups[key], p.ImportPath)
		}
	}
	keys := make([]group, 0, len(groups))
	for key := range groups {
		keys = append(keys, key)
	}
	slices.SortFunc(keys, func(a, b group) int {
		if a.external != b.external {
			if a.external {
				return 1
			}
			return -1
		}
		return strings.Compare(a.skip, b.skip)
	})
	started := time.Now()
	for i, key := range keys {
		pkgs := groups[key]
		policy := "cached"
		if key.external {
			policy = "external"
		} else if all {
			policy = "uncached"
		}
		if *dry {
			for _, p := range pkgs {
				fmt.Printf("%s\t%s\n", policy, p)
			}
			continue
		}
		argv := goTestCommand(fmt.Sprintf("go-%s-%d", policy, i), key.external, all, *tags, *run, key.skip, *timeout, pkgs)
		if err := execute(argv); err != nil {
			return err
		}
	}
	if plan.Full && !*dry && *tags == "" && *run == "" {
		times, err := loadTimes()
		if err != nil {
			return err
		}
		// ShardSetup starts with the job, this clock with the first package.
		if warning := shardDrift(os.Getenv("GITHUB_JOB"), time.Since(started)+shardPreparation, times); warning != "" {
			fmt.Println(warning)
		}
	}
	return nil
}

// shardPreparation is the time of a shard's steps before `testselect go`
// starts its first test command, measured at 70 s (TASK-0627).
const shardPreparation = 70 * time.Second

// requestedPackages resolves package patterns to import paths. go list knows
// no exclusions, so it gets the other patterns and "!" is applied to the
// result; without an exclusion every form go list understands works.
func requestedPackages(root, tags string, patterns []string) (map[string]bool, error) {
	var include []string
	for _, p := range patterns {
		if !strings.HasPrefix(p, "!") {
			include = append(include, p)
		}
	}
	if len(include) == 0 {
		return nil, fmt.Errorf("the patterns %q name no package", patterns)
	}
	listed, err := listPackages(tags, include)
	if err != nil {
		return nil, err
	}
	wanted := map[string]bool{}
	for _, p := range listed {
		if p.DepOnly || p.ForTest != "" {
			continue
		}
		if len(include) < len(patterns) {
			dir, err := filepath.Rel(root, p.Dir)
			if err != nil {
				return nil, err
			}
			if !matchPackages(patterns, filepath.ToSlash(dir)) {
				continue
			}
		}
		wanted[p.ImportPath] = true
	}
	return wanted, nil
}

func defaultTestTimeout(tags string) time.Duration {
	// The timeout covers the whole package, not each test. The root Docker
	// package had nearly spent ten minutes before TestRootPortPublishing began
	// (TASK-0418). Root CI jobs allow at least 40m: 10m for setup/build,
	// this 25m package alarm, then 5m for diagnostics and result upload.
	for _, tag := range strings.FieldsFunc(tags, func(r rune) bool { return r == ',' || r == ' ' }) {
		if tag == "halvo_root" {
			return 25 * time.Minute
		}
	}
	if tags != "" {
		return 10 * time.Minute
	}
	return 30 * time.Minute
}

func goTestCommand(name string, external, full bool, tags, run, skip string, timeout time.Duration, packages []string) []string {
	argv := []string{"go", "run", "./tools/accheck", "run", "-name", name, "-format", "gotest", "--", "go", "test"}
	argv = append(argv, testFlags(external, full, tags, run, skip, timeout)...)
	return append(argv, packages...)
}

func testFlags(external, full bool, tags, run, skip string, timeout time.Duration) []string {
	args := []string{"-timeout", timeout.String()}
	if tags == "" {
		args = append(args, "-race")
	} else {
		args = append(args, "-tags", tags)
	}
	// Evidence must execute tests instead of trusting results in the persistent,
	// job-writable GOCACHE. Compiled packages may still use the build cache.
	if external || full || tags != "" {
		args = append(args, "-count=1")
	}
	if external {
		args = append(args, "-shuffle=on")
	}
	if skip != "a^" {
		args = append(args, "-skip", skip)
	}
	if run != "" {
		args = append(args, "-run", run)
	}
	return args
}

func harness(args []string, entries []quarantine) error {
	if job := harnessJob(os.Getenv); job != "" && len(args) == 0 {
		workflow, err := os.ReadFile(filepath.Join(".github", "workflows", "ci.yml"))
		if err != nil {
			return err
		}
		if err := checkHarnessJob(job, workflow); err != nil {
			return err
		}
		fmt.Printf("harness unit tests: left to the CI job %q (HALVO_CI_HARNESS_JOB)\n", job)
		return nil
	}
	return execute(harnessCommand(args, entries))
}

// harnessJob names the CI job this one leaves the harness unit tests to, or
// "" when they run here. Every e2e task starts with them; a workflow whose
// jobs share a commit runs them in the job HALVO_CI_HARNESS_JOB names
// (TASK-0626).
func harnessJob(getenv func(string) string) string {
	if job := getenv("HALVO_CI_HARNESS_JOB"); job != getenv("GITHUB_JOB") {
		return job
	}
	return ""
}

// checkHarnessJob refuses a name that leaves the tests to nobody: it must be
// a job of ci.yml, or "none", which e2e-eggs.yml sets on pull requests, where
// ci.yml runs beside it.
func checkHarnessJob(job string, ciWorkflow []byte) error {
	var workflow struct{ Jobs map[string]yaml.Node }
	if err := yaml.Unmarshal(ciWorkflow, &workflow); err != nil {
		return fmt.Errorf("read ci.yml: %w", err)
	}
	if _, ok := workflow.Jobs[job]; !ok && job != "none" {
		return fmt.Errorf("HALVO_CI_HARNESS_JOB names %q, which is no job of ci.yml: nothing would run the harness unit tests", job)
	}
	return nil
}

func harnessCommand(args []string, entries []quarantine) []string {
	argv := []string{"go", "run", "./tools/accheck", "run", "-name", "harness", "-format", "node-tap", "--", "node", "--test", "--test-skip-pattern", skipPattern(entries, "node")}
	if len(args) == 0 {
		args = []string{"test/e2e/harness/*.test.ts"}
	}
	return append(argv, args...)
}

func playwright(args []string) error {
	fs := flag.NewFlagSet("playwright", flag.ContinueOnError)
	base := fs.String("base", "", "merge-base ref")
	dry := fs.Bool("dry-run", false, "list specs")
	full := fs.Bool("full", false, "all specs")
	if err := fs.Parse(args); err != nil {
		return err
	}
	changed, all, err := changes(*base, *full)
	if err != nil {
		return err
	}
	specs := playwrightSpecs(changed, all || len(changed) == 0)
	if *dry {
		if specs == nil {
			fmt.Println("all")
		} else {
			fmt.Println(strings.Join(specs, "\n"))
		}
		return nil
	}
	return execute(playwrightCommand(specs))
}

func playwrightCommand(specs []string) []string {
	argv := []string{"go", "run", "./tools/accheck", "run", "-name", "e2e", "-format", "playwright", "-reporter", "./harness/reporter.ts", "--", "pnpm", "--dir", "test/e2e", "test"}
	return append(argv, playwrightFilters(specs)...)
}

func playwrightFilters(specs []string) []string {
	var filters []string
	for _, spec := range specs {
		filters = append(filters, "(^|/)"+regexp.QuoteMeta(spec)+"$")
	}
	return filters
}

func runQuarantine(entries []quarantine) error {
	var failures []error
	var report strings.Builder
	report.WriteString("## Quarantined tests (one attempt, non-blocking)\n\n")
	for _, e := range entries {
		argv := []string{"go", "test", "-race", "-count=1", "-timeout", "30m", "-run", "^" + e.Test + "$", "./" + filepath.ToSlash(filepath.Dir(e.File))}
		if e.Kind == "node" {
			argv = []string{"node", "--test", "--test-name-pattern", "^" + e.Test + "$", e.File}
		}
		err := executeQuarantine(argv)
		state := "PASS"
		if err != nil {
			state = "FAIL"
			failures = append(failures, err)
		}
		fmt.Fprintf(&report, "- %s `%s`: %s (%s, %s).\n", state, e.Test, e.Reason, e.Owner, e.Date)
	}
	fmt.Print(report.String())
	if file := os.Getenv("GITHUB_STEP_SUMMARY"); file != "" {
		root, err := os.OpenRoot(filepath.Dir(file))
		if err != nil {
			return err
		}
		defer func() { _ = root.Close() }()
		f, err := root.OpenFile(filepath.Base(file), os.O_APPEND|os.O_WRONLY, 0)
		if err != nil {
			return err
		}
		_, err = f.WriteString(report.String())
		closeErr := f.Close()
		if err != nil {
			return err
		}
		if closeErr != nil {
			return closeErr
		}
	}
	return errors.Join(failures...)
}

func quarantineTests(args []string, entries []quarantine) error {
	fs := flag.NewFlagSet("quarantine", flag.ContinueOnError)
	node := fs.Bool("node", false, "include Node tests when reporting a Go shard")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() == 0 {
		return runQuarantine(entries)
	}
	selected := slices.DeleteFunc(slices.Clone(entries), func(e quarantine) bool {
		if e.Kind == "node" {
			return !*node
		}
		return !matchPackages(fs.Args(), filepath.ToSlash(filepath.Dir(e.File)))
	})
	return runQuarantine(selected)
}

func executeQuarantine(args []string) error {
	fmt.Printf("+ %s\n", strings.Join(args, " "))
	c, err := command(args[0], args[1:]...)
	if err != nil {
		return err
	}
	var out bytes.Buffer
	c.Stdout, c.Stderr, c.Stdin = io.MultiWriter(os.Stdout, &out), os.Stderr, os.Stdin
	err = c.Run()
	if strings.Contains(out.String(), "[no tests to run]") || strings.Contains(out.String(), "warning: no tests to run") {
		return errors.Join(err, errors.New("quarantined test did not run"))
	}
	return err
}

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(args []string) error {
	if len(args) == 0 {
		return errors.New("usage: testselect plan|go|harness|playwright|quarantine|check|times|vet")
	}
	if args[0] == "plan" {
		return planCommand(args[1:])
	}
	if args[0] == "times" {
		return timesCommand(args[1:], os.Stdout)
	}
	if args[0] == "wiring" {
		return emitWiringPlan()
	}
	if args[0] == "vet" {
		return vet()
	}
	entries, err := loadQuarantine()
	if err != nil {
		return err
	}
	switch args[0] {
	case "go":
		return goTests(args[1:], entries)
	case "harness":
		return harness(args[1:], entries)
	case "playwright":
		return playwright(args[1:])
	case "quarantine":
		return quarantineTests(args[1:], entries)
	case "check":
		fmt.Printf("quarantine checked: %d entries\n", len(entries))
		return nil
	}
	return fmt.Errorf("unknown command %q (want %s)", args[0], strings.Join(slices.Clone([]string{"plan", "go", "harness", "playwright", "quarantine", "check", "times", "vet"}), ", "))
}
