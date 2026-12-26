package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// jobPlan is the decision for one run. Every job has an entry, so a gate can
// tell a job the plan left out from one it never heard of.
type jobPlan struct {
	// Full: the run executes every job and every test with the full
	// matrices. Only such a run can become release evidence (AC-06).
	Full bool
	// All: the change needs every job and package. Unlike Full it is also
	// set for a draft, whose matrices stay narrow.
	All   bool
	Jobs  map[string]bool
	Paths []pathDecision
	// Tests are the packages whose tests can notice the change; nil with All.
	Tests map[string]string
	// GoCache: setup-go may use its cache (goCacheKeys).
	GoCache bool
}

// goCacheKeys are the files setup-go's cache keys follow. setup-go saves an
// entry when it found none for its key. A change to one of these files would
// save a second set of about 6 GB that only its own pull request can read, and
// GitHub evicts entries of main above 10 GB. Such a run therefore uses no Go
// cache, and only main saves (docs/dev/ci-selection.md).
var goCacheKeys = globs{"go.mod", "go.sum", "tools/ci/go-cache/**"}

func mayUseGoCache(changed []string) bool {
	return !slices.ContainsFunc(changed, goCacheKeys.match)
}

type pathDecision struct {
	Path, Why string
	Jobs      []string
}

// inputs is everything of the repository the plan depends on.
type inputs struct {
	graph          *goGraph
	fuzz           map[string]bool
	releaseImports map[string]bool
}

func loadInputs(root string) (inputs, error) {
	var in inputs
	var err error
	if in.graph, err = loadGoGraph(root); err != nil {
		return in, err
	}
	if in.fuzz, err = in.graph.fuzzPackages(root); err != nil {
		return in, err
	}
	in.releaseImports, err = releaseModuleImports(root)
	return in, err
}

func everyJob(full bool, why string) jobPlan {
	p := jobPlan{Full: full, All: true, Jobs: map[string]bool{}}
	for _, job := range planJobs {
		p.Jobs[job] = true
	}
	if why != "" {
		p.Paths = []pathDecision{{Path: "*", Why: why, Jobs: []string{"every job"}}}
	}
	return p
}

// planChange maps the changed paths of a pull request to jobs. It fails
// closed: an empty change and an unknown path select everything.
func planChange(changed []string, draft bool, in inputs) jobPlan {
	if len(changed) == 0 {
		return everyJob(!draft, "the change is empty, which a pull request cannot be")
	}
	plan := jobPlan{Jobs: map[string]bool{}}
	for _, job := range planJobs {
		plan.Jobs[job] = slices.Contains(alwaysJobs, job)
	}
	for _, file := range changed {
		d := decidePath(file, in.graph)
		plan.All = plan.All || slices.Equal(d.Jobs, everything)
		plan.Paths = append(plan.Paths, d)
	}
	if plan.All {
		paths := plan.Paths
		plan = everyJob(!draft, "")
		plan.Paths = paths
		return plan
	}
	add := func(d *pathDecision, names ...string) {
		for _, name := range names {
			plan.Jobs[name] = true
			if d != nil && !slices.Contains(d.Jobs, name) {
				d.Jobs = append(d.Jobs, name)
			}
		}
	}
	decision := map[string]*pathDecision{}
	for i := range plan.Paths {
		decision[plan.Paths[i].Path] = &plan.Paths[i]
		add(nil, plan.Paths[i].Jobs...)
	}
	hit := in.graph.affected(changed, outsideReads)
	plan.Tests = hit.tests
	for dir, file := range hit.tests {
		for _, job := range goJobs {
			if matchPackages(job.Patterns, dir) {
				add(decision[file], job.Job)
			}
		}
		if in.fuzz[dir] && !hit.searched[dir] {
			add(decision[file], "go-attack")
		}
	}
	for dir, file := range hit.source {
		for _, b := range buildJobs {
			if matchPackages(directoryPatterns(b.Packages), dir) {
				add(decision[file], b.Jobs...)
			}
		}
		if in.releaseImports[dir] {
			add(decision[file], "go-release")
		}
	}
	for i := range plan.Paths {
		if harnessReads.match(plan.Paths[i].Path) {
			add(&plan.Paths[i], "e2e")
		}
	}
	// The job e2e runs the harness unit tests for all of them.
	for _, job := range e2eJobs {
		if plan.Jobs[job] {
			plan.Jobs["e2e"] = true
		}
	}
	for i := range plan.Paths {
		slices.SortFunc(plan.Paths[i].Jobs, func(a, b string) int {
			return slices.Index(planJobs, a) - slices.Index(planJobs, b)
		})
	}
	return plan
}

// directoryPatterns turns "a/**" into the Go pattern "a/...".
func directoryPatterns(dirs []string) []string {
	out := make([]string, 0, len(dirs))
	for _, dir := range dirs {
		out = append(out, strings.ReplaceAll(dir, "/**", "/..."))
	}
	return out
}

var everything = []string{"every job"}

func decidePath(file string, graph *goGraph) pathDecision {
	d := pathDecision{Path: file}
	if why := fullRunReason(file); why != "" {
		d.Why, d.Jobs = why, everything
		return d
	}
	var why []string
	known := false
	if dir, testOnly, ok := graph.owner(file); ok {
		known = true
		if testOnly {
			why = append(why, "tests of "+dir)
		} else {
			why = append(why, dir+" and its importers")
		}
	} else if strings.HasSuffix(file, ".go") && !strings.HasPrefix(file, "tools/release/") && !strings.Contains(file, "/testdata/") {
		d.Why, d.Jobs = "a Go file without a package: its importers are unknown", everything
		return d
	}
	for _, r := range pathRules {
		if !r.Paths.match(file) {
			continue
		}
		known = true
		why = append(why, r.Why)
		for _, job := range r.Jobs {
			if !slices.Contains(d.Jobs, job) {
				d.Jobs = append(d.Jobs, job)
			}
		}
	}
	if !known {
		d.Why, d.Jobs = "no rule names this path", everything
		return d
	}
	d.Why = strings.Join(why, "; ")
	return d
}

// planRun decides for the event of this workflow run.
func planRun(base string, force bool, load func() (inputs, error)) (jobPlan, error) {
	changed, full, err := changes(base, force)
	if err != nil {
		return jobPlan{}, err
	}
	if full {
		plan := everyJob(true, "this event always runs everything")
		plan.GoCache = os.Getenv("GITHUB_REF") == "refs/heads/main"
		return plan, nil
	}
	draft, err := draftPullRequest()
	if err != nil {
		return jobPlan{}, err
	}
	in, err := load()
	if err != nil {
		return jobPlan{}, err
	}
	plan := planChange(changed, draft, in)
	plan.GoCache = mayUseGoCache(changed)
	return plan, nil
}

func planCommand(args []string) error {
	fs := flag.NewFlagSet("plan", flag.ContinueOnError)
	base := fs.String("base", "", "explicit merge-base ref (local dry runs)")
	force := fs.Bool("full", false, "plan a full run")
	files := fs.String("files", "", "dry run: read changed paths from this file, one per line")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return fmt.Errorf("unexpected arguments %q", fs.Args())
	}
	root, err := os.Getwd()
	if err != nil {
		return err
	}
	load := func() (inputs, error) { return loadInputs(root) }
	if *files != "" {
		if os.Getenv("GITHUB_ACTIONS") == "true" {
			return errors.New("-files is for local dry runs only")
		}
		return dryPlan(*files, load)
	}
	plan, err := planRun(*base, *force, load)
	if err != nil {
		return err
	}
	return writePlan(plan, os.Stdout)
}

func dryPlan(file string, load func() (inputs, error)) error {
	data, err := os.ReadFile(file) //nolint:gosec // the caller's list of paths
	if err != nil {
		return err
	}
	in, err := load()
	if err != nil {
		return err
	}
	var changed []string
	for line := range strings.Lines(string(data)) {
		if line = strings.TrimRight(line, "\r\n"); line != "" {
			changed = append(changed, line)
		}
	}
	plan := planChange(changed, false, in)
	plan.GoCache = mayUseGoCache(changed)
	return writePlan(plan, os.Stdout)
}

func writePlan(plan jobPlan, w io.Writer) error {
	times, err := loadTimes()
	if err != nil {
		return err
	}
	summary := planSummary(plan, times)
	encoded, err := json.Marshal(plan.Jobs)
	if err != nil {
		return err
	}
	if err := appendFile("GITHUB_STEP_SUMMARY", summary); err != nil {
		return err
	}
	// Last: without these outputs no planned job starts and the gates fail.
	lines := fmt.Sprintf("full=%t\ngo_cache=%t\njobs=%s\n", plan.Full, plan.GoCache, encoded)
	if err := appendFile("GITHUB_OUTPUT", lines); err != nil {
		return err
	}
	_, err = fmt.Fprint(w, summary, "\n", lines)
	return err
}

// appendFile appends to the runner file that an environment variable names;
// without the variable (a developer machine) it does nothing.
func appendFile(variable, text string) error {
	file := os.Getenv(variable)
	if file == "" {
		return nil
	}
	root, err := os.OpenRoot(filepath.Dir(file))
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	f, err := root.OpenFile(filepath.Base(file), os.O_APPEND|os.O_WRONLY|os.O_CREATE, 0o600)
	if err != nil {
		return err
	}
	_, err = f.WriteString(text)
	return errors.Join(err, f.Close())
}

func planSummary(plan jobPlan, times recordedTimes) string {
	var out strings.Builder
	kind := "Reduced run"
	switch {
	case plan.Full:
		kind = "Full run"
	case plan.All:
		kind = "Draft run: every job, narrow matrices"
	}
	var skipped []string
	for _, job := range planJobs {
		if !plan.Jobs[job] {
			skipped = append(skipped, job)
		}
	}
	fmt.Fprintf(&out, "## CI plan: %s\n\n", kind)
	if plan.Full || !plan.All {
		fmt.Fprintf(&out, "About %d runner minutes, from recorded job times.\n\n", times.runnerMinutes(plan))
	}
	if len(skipped) > 0 {
		fmt.Fprintf(&out, "Left out: %s. The full run on main covers them (docs/dev/ci-selection.md).\n\n", strings.Join(skipped, ", "))
	}
	out.WriteString("| Changed path | Jobs | Why |\n|---|---|---|\n")
	const limit = 200
	for i, d := range plan.Paths {
		if i == limit {
			fmt.Fprintf(&out, "| … %d more | | |\n", len(plan.Paths)-limit)
			break
		}
		needed := strings.Join(d.Jobs, ", ")
		if needed == "" {
			needed = strings.Join(alwaysJobs, ", ")
		}
		fmt.Fprintf(&out, "| %s | %s | %s |\n", tableCell(d.Path), needed, d.Why)
	}
	return out.String()
}

// tableCell shows a path of a pull request without letting it write Markdown.
func tableCell(path string) string {
	quoted := fmt.Sprintf("%q", path)
	return "`" + strings.NewReplacer("`", "'", "|", "\\|", "<", "&lt;").Replace(quoted[1:len(quoted)-1]) + "`"
}
