package main

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"os"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
)

// repositoryInputs loads the real import graph once; the test must be at the
// repository root.
var repositoryInputs = sync.OnceValues(func() (inputs, error) {
	root, err := os.Getwd()
	if err != nil {
		return inputs{}, err
	}
	return loadInputs(root)
})

func repository(t *testing.T) inputs {
	t.Helper()
	atRepoRoot(t)
	in, err := repositoryInputs()
	if err != nil {
		t.Fatal(err)
	}
	return in
}

func trackedFiles(t *testing.T) []string {
	t.Helper()
	data, err := output("git", "ls-files", "-z")
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimSuffix(string(data), "\x00"), "\x00")
}

// Task: TASK-0627 AC-02
func TestFullRunCoversSecurityCriticalPaths(t *testing.T) {
	atRepoRoot(t)
	data, err := os.ReadFile("AGENTS.md")
	if err != nil {
		t.Fatal(err)
	}
	_, text, ok := strings.Cut(string(data), "**Security-critical paths**")
	if !ok {
		t.Fatal("AGENTS.md §6 has no list of security-critical paths")
	}
	_, text, _ = strings.Cut(text, "): ")
	text, _, _ = strings.Cut(text, ". This list is the source")
	var want globs
	for _, m := range regexp.MustCompile("`([^`]+)`").FindAllStringSubmatch(text, -1) {
		want = append(want, strings.TrimSuffix(m[1], "/")+"/**")
	}
	if len(want) < 15 {
		t.Fatalf("read only %d paths from AGENTS.md §6: %v", len(want), want)
	}
	got := slices.Clone(fullRunRules[0].Paths)
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Errorf("full-run paths %v\nAGENTS.md §6     %v", got, want)
	}
	for _, file := range []string{
		"internal/daemon/fs/open.go", "internal/panel/auth/http/login_test.go", "contracts/errors.yaml",
		"internal/panel/migrations/00100_new.sql", "internal/panel/servers/store/queries.sql", "internal/panel/servers/store/sqlc.yaml",
		"deploy/install/install.sh", "deploy/install/test/a.bats", "packaging/systemd/halvod.service",
		".github/workflows/ci.yml", ".github/CODEOWNERS", "tools/ci/prepare-host.sh", "tools/ci/testselect/rules.go",
		"tools/release/ci-plan.sh", "Taskfile.yml", "taskfiles/release.yml", "tools/accheck/run.go", "tools/attackcheck/proof.go",
		"go.mod", "go.sum", "tools/release/go.mod", "tools/release/go.sum", "tools/gen/toolchain.mod",
		"package.json", "web/app/package.json", "pnpm-lock.yaml", "test/perf/bots/pnpm-lock.yaml", "pnpm-workspace.yaml",
		".nvmrc", ".npmrc", ".golangci.yml", "internal/shared/binaries/binaries.lock.json", "test/perf/artifacts.lock",
	} {
		if fullRunReason(file) == "" {
			t.Errorf("%s does not select a full run", file)
		}
	}
}

// Task: TASK-0627 AC-01
//
// Every rule must still match a tracked file, and a tracked file no rule
// knows is worth a decision: it costs a full run on every change.
func TestRulesMatchTheTree(t *testing.T) {
	in := repository(t)
	files := trackedFiles(t)
	for _, r := range slices.Concat(fullRunRules, pathRules) {
		for _, pattern := range r.Paths {
			glob := strings.TrimPrefix(pattern, "!")
			if !slices.ContainsFunc(files, globExpression(glob).MatchString) {
				t.Errorf("pattern %q (%s) matches no file", pattern, r.Why)
			}
		}
		for _, job := range r.Jobs {
			if !slices.Contains(planJobs, job) {
				t.Errorf("rule %q names the unknown job %s", r.Why, job)
			}
		}
	}
	for _, r := range outsideReads {
		if in.graph.packages[r.Package] == nil {
			t.Errorf("outsideReads names %s, which is no package", r.Package)
		}
		for _, dir := range r.Builds {
			if in.graph.packages[dir] == nil {
				t.Errorf("outsideReads: %s builds %s, which is no package", r.Package, dir)
			}
		}
	}
	for _, file := range files {
		if d := decidePath(file, in.graph); d.Why == "no rule names this path" || strings.HasPrefix(d.Why, "a Go file without") {
			t.Errorf("%s: %s; add it to pathRules", file, d.Why)
		}
	}
}

// Task: TASK-0627 AC-01
func TestAllBuildTagsAreListed(t *testing.T) {
	atRepoRoot(t)
	tag := regexp.MustCompile(`\bhalvo_[a-z0-9]+\b`)
	found := map[string]bool{}
	for _, file := range trackedFiles(t) {
		if !strings.HasSuffix(file, ".go") || strings.Contains(file, "/testdata/") {
			continue
		}
		data, err := os.ReadFile(file) //nolint:gosec // a file of this repository
		if os.IsNotExist(err) {
			continue // deleted in the working tree
		}
		if err != nil {
			t.Fatal(err)
		}
		for line := range strings.Lines(string(data)) {
			if strings.HasPrefix(line, "//go:build ") {
				for _, name := range tag.FindAllString(line, -1) {
					found[name] = true
				}
			}
			if strings.HasPrefix(line, "package ") {
				break
			}
		}
	}
	if got := strings.Join(slices.Sorted(maps.Keys(found)), ","); got != allBuildTags {
		t.Errorf("allBuildTags is %s\nthe tree has     %s", allBuildTags, got)
	}
}

// pathLiterals returns the string literals of a Go file that may name a
// path: each literal, and the literals of one call joined, for
// filepath.Join(root, "web", "app").
func pathLiterals(t *testing.T, file string) []string {
	t.Helper()
	f, err := parser.ParseFile(token.NewFileSet(), file, nil, parser.SkipObjectResolution)
	if err != nil {
		t.Fatal(err)
	}
	var found []string
	literal := func(e ast.Expr) (string, bool) {
		lit, ok := e.(*ast.BasicLit)
		if !ok || lit.Kind != token.STRING {
			return "", false
		}
		s, err := strconv.Unquote(lit.Value)
		return s, err == nil
	}
	ast.Inspect(f, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.ImportSpec:
			return false
		case *ast.CallExpr:
			var parts []string
			for _, arg := range n.Args {
				if s, ok := literal(arg); ok {
					parts = append(parts, s)
				}
			}
			if len(parts) > 1 {
				found = append(found, path.Join(parts...))
			}
		case *ast.BasicLit:
			if s, ok := literal(n); ok {
				found = append(found, s)
			}
		}
		return true
	})
	return found
}

// namedOnly are paths that a test names but does not read.
var namedOnly = map[string]globs{
	"tools/ci/testselect": {"tools/release/**", "deploy/compose/**", "docs/operator/docker-daemon.md", "docs/licenses.md", "web/app/src/**", "docs/dev/**"}, // this table and samples
	"internal/panel/eggs": {"internal/panel/eggs/format/**"},                                                                                                // "format" is a key of the JSON it reads
	"tools/attackcheck":   {"tools/release/**"},                                                                                                             // the module's directory
	"tools/deps":          {"web/app/**"},                                                                                                                   // an importer in the lockfile
	"tools/gen":           {"internal/**"},                                                                                                                  // package patterns of ci.yml
	"tools/release":       {"test/e2e/**", "docs/dev/**", "deploy/compose/README.md"},                                                                       // cases of the path filter tests
}

// Task: TASK-0627 AC-01
//
// The import graph does not show the files a test reads. This finds the ones
// it names; a test that walks the whole tree from a variable stays invisible
// here, and only the full run on main notices it.
func TestOutsideReadsAreComplete(t *testing.T) {
	in := repository(t)
	files := trackedFiles(t)
	below := map[string][]string{}
	for _, file := range files {
		for dir := file; dir != "."; dir = path.Dir(dir) {
			below[dir] = append(below[dir], file)
		}
	}
	plans := map[string]jobPlan{}
	plan := func(file string) jobPlan {
		p, ok := plans[file]
		if !ok {
			p = planChange([]string{file}, false, in)
			plans[file] = p
		}
		return p
	}
	missing := map[string][]string{}
	used := map[string]bool{}
	for _, file := range files {
		if !strings.HasSuffix(file, "_test.go") || strings.Contains(file, "/testdata/") {
			continue
		}
		dir := path.Dir(file)
		for _, text := range pathLiterals(t, file) {
			for _, name := range []string{path.Clean(text), path.Join(dir, text)} {
				if !strings.Contains(name, "/") || strings.HasPrefix(dir+"/", name+"/") {
					continue
				}
				_, isPackage := in.graph.packages[name]
				for _, read := range below[name] {
					// A test that names a package builds, runs or scans it.
					if isPackage && name != read && (!strings.HasSuffix(read, ".go") || strings.HasSuffix(read, "_test.go")) {
						continue
					}
					p := plan(read)
					_, tested := p.Tests[dir]
					if dir == "tools/release" || strings.HasPrefix(dir, "tools/release/") {
						tested = p.Jobs["go-release"]
					}
					if p.All || tested {
						continue
					}
					if namedOnly[dir].match(read) {
						used[dir] = true
						continue
					}
					if key := fmt.Sprintf("%s -> %s", dir, name); true {
						missing[key] = append(missing[key], file+" "+read)
						break
					}
				}
			}
		}
	}
	for _, key := range slices.Sorted(maps.Keys(missing)) {
		t.Errorf("a test reads a path that does not select it; add it to outsideReads: %s: %s", key, missing[key][0])
	}
	for dir := range namedOnly {
		if !used[dir] {
			t.Errorf("namedOnly: %s names none of these paths any more", dir)
		}
	}
}

// Task: TASK-0627 AC-01
//
// go-attack follows the packages that define a fuzz target now, so it does
// not notice a deleted one. tools/attackcheck checks FUZZ_LOCATED against
// the tree on every Go change; this checks FUZZ_PACKAGED.
func TestPackagedFuzzTargetsExist(t *testing.T) {
	in := repository(t)
	data, err := os.ReadFile("Taskfile.yml")
	if err != nil {
		t.Fatal(err)
	}
	items := regexp.MustCompile(`(?m)^ {8}- \./(\S+) (Fuzz\w+)$`).FindAllStringSubmatch(string(data), -1)
	if len(items) < 10 {
		t.Fatalf("read only %d packaged fuzz targets from Taskfile.yml", len(items))
	}
	for _, item := range items {
		dir, target := item[1], item[2]
		pkg := in.graph.packages[dir]
		if pkg == nil || !slices.ContainsFunc(pkg.tests, func(name string) bool {
			source, err := os.ReadFile(path.Join(dir, name)) //nolint:gosec // a test file that go list named
			return err == nil && strings.Contains(string(source), "\nfunc "+target+"(")
		}) {
			t.Errorf("task attack lists %s %s, which does not exist", dir, target)
		}
		if !in.fuzz[dir] {
			t.Errorf("a change of %s does not start go-attack", dir)
		}
	}
}

// Task: TASK-0627 AC-01
func TestHarnessReadsAreComplete(t *testing.T) {
	in := repository(t)
	files := trackedFiles(t)
	quoted := regexp.MustCompile("\"[^\"\n]*\"|`[^`\n]*`")
	named := 0
	for _, source := range files {
		if path.Dir(source) != "test/e2e/harness" || !strings.HasSuffix(source, ".ts") {
			continue
		}
		data, err := os.ReadFile(source) //nolint:gosec // a file of this repository
		if err != nil {
			t.Fatal(err)
		}
		for _, literal := range quoted.FindAllString(string(data), -1) {
			name := path.Clean(strings.Trim(literal, "\"`"))
			if !slices.Contains(files, name) {
				continue
			}
			named++
			if p := planChange([]string{name}, false, in); !p.Jobs["e2e"] {
				t.Errorf("%s names %s, but a change of it does not start the job e2e; add it to harnessReads", source, name)
			}
		}
	}
	if named < 30 {
		t.Errorf("found only %d files named by the harness; the matcher is stale", named)
	}
}

// Task: TASK-0591 AC-02
//
// The document of the API page holds what the panel's handlers answer: an
// operation joins it when its stub goes, and leaves it when its service
// refuses keys. TestDocumentIsCurrent must run for both.
func TestAPIDocumentFollowsTheHandlers(t *testing.T) {
	in := repository(t)
	const generator = "internal/panel/webui/apidocs/gen"
	for _, file := range []string{
		"internal/panel/httpapi/spec0015_wow_stubs.go", "internal/panel/admin/users.go",
		"internal/panel/notifications/http/handlers.go",
	} {
		plan := planChange([]string{file}, false, in)
		if _, ok := plan.Tests[generator]; !plan.All && (!ok || !plan.Jobs["go-tests-2"]) {
			t.Errorf("a change of %s does not run the tests of %s", file, generator)
		}
	}
	document := path.Join(path.Dir(generator), "openapi.json")
	if plan := planChange([]string{document}, false, in); !plan.Jobs["web"] || !plan.Jobs["a11y"] {
		t.Errorf("a change of %s starts %v, not the SPA's checks and its browser suite", document, planned(plan))
	}
}

// Task: TASK-0627 AC-01
//
// The SPA's unit tests and scripts run in the job web only.
func TestWebReadsAreComplete(t *testing.T) {
	in := repository(t)
	files := trackedFiles(t)
	outside := regexp.MustCompile(`(?:\.\./)+((?:cmd|contracts|deploy|docs|gen|internal|packaging|scripts|test|tools)/[\w./-]+)`)
	named := 0
	for _, source := range files {
		if !strings.HasPrefix(source, "web/app/src/") && !strings.HasPrefix(source, "web/app/scripts/") || !regexp.MustCompile(`\.(ts|tsx|mjs)$`).MatchString(source) {
			continue
		}
		data, err := os.ReadFile(source) //nolint:gosec // a file of this repository
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range outside.FindAllStringSubmatch(string(data), -1) {
			for _, file := range files {
				if file != m[1] && !strings.HasPrefix(file, m[1]+"/") {
					continue
				}
				named++
				if p := planChange([]string{file}, false, in); !p.Jobs["web"] {
					t.Errorf("%s reads %s, but a change of it does not start the job web", source, file)
				}
			}
		}
	}
	if named == 0 {
		t.Error("found no file outside web/app; the matcher is stale")
	}
}
