package ci_test

import (
	"go/build/constraint"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// Task: TASK-0716 AC-01
//
// A test that only a build with halvo_e2e has runs in one step of ci.yml,
// which names its packages and filters by name. A test the step misses would
// run nowhere. TestGoShardPartition compares the step with `task test`.
func TestE2ETagStepRunsEveryTest(t *testing.T) {
	const selector = "go run ./tools/ci/testselect go -tags halvo_e2e -run "
	var filter *regexp.Regexp
	var packages []string
	for name, job := range readGates(t) {
		for _, step := range job.Steps {
			args, ok := strings.CutPrefix(strings.TrimSpace(step.Run), selector)
			if !ok {
				continue
			}
			if filter != nil {
				t.Fatalf("a second step with the tag halvo_e2e in %s", name)
			}
			pattern, list, ok := strings.Cut(args, " -- ")
			if !ok {
				t.Fatalf("%s: no package list in %q", name, step.Run)
			}
			filter = regexp.MustCompile(strings.Trim(pattern, "'"))
			packages = strings.Fields(list)
		}
	}
	if filter == nil {
		t.Fatal("no step of ci.yml runs the tests with the tag halvo_e2e")
	}

	tests := e2eTagTests(t)
	for pkg, names := range tests {
		if !slices.Contains(packages, pkg) {
			t.Errorf("%s has tests behind halvo_e2e, but the step does not name it: %v", pkg, names)
		}
		for _, name := range names {
			if !filter.MatchString(name) {
				t.Errorf("%s: %s needs halvo_e2e, but the filter %q of the step leaves it out", pkg, name, filter)
			}
		}
	}
	for _, pkg := range packages {
		if len(tests[pkg]) == 0 {
			t.Errorf("the step names %s, which has no test behind halvo_e2e", pkg)
		}
	}
}

// e2eTagTests returns the names of the tests that exist only with the tag
// halvo_e2e, by package.
func e2eTagTests(t *testing.T) map[string][]string {
	t.Helper()
	line := regexp.MustCompile(`(?m)^//go:build .*\bhalvo_e2e\b.*$`)
	function := regexp.MustCompile(`(?m)^func ((?:Test|Fuzz)\w*)\(`)
	platform := []string{"linux", "unix", "amd64", "cgo"}
	root := filepath.Join("..", "..")
	tests := map[string][]string{}
	for _, tree := range []string{"cmd", "deploy", "gen", "internal", "test", "tools"} {
		err := filepath.WalkDir(filepath.Join(root, tree), func(path string, entry os.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if entry.IsDir() && entry.Name() == "node_modules" {
				return filepath.SkipDir
			}
			if entry.IsDir() || !strings.HasSuffix(path, "_test.go") {
				return nil
			}
			data, err := os.ReadFile(path) //nolint:gosec // Go files of this repository
			if err != nil {
				return err
			}
			found := line.Find(data)
			if found == nil {
				return nil
			}
			expr, err := constraint.Parse(string(found))
			if err != nil {
				return err
			}
			with := expr.Eval(func(tag string) bool { return tag == "halvo_e2e" || slices.Contains(platform, tag) })
			without := expr.Eval(func(tag string) bool { return slices.Contains(platform, tag) })
			if !with || without {
				return nil
			}
			dir, err := filepath.Rel(root, filepath.Dir(path))
			if err != nil {
				return err
			}
			pkg := "./" + filepath.ToSlash(dir)
			for _, m := range function.FindAllSubmatch(data, -1) {
				tests[pkg] = append(tests[pkg], string(m[1]))
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	return tests
}
