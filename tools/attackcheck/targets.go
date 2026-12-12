package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"go.yaml.in/yaml/v4"
)

type target struct{ Package, Name string }

const releaseModuleDir = "tools/release"

func isReleasePackage(pkg string) bool {
	const root = "./" + releaseModuleDir
	return pkg == root || strings.HasPrefix(pkg, root+"/")
}

// buildContext is the build a test listing selects files for. The zero
// value is the host without tags (go test -list); any other value is the
// build of a CI run.
type buildContext struct {
	GOOS, GOARCH, Tags string
	CGO, Race          bool
}

type listTests func(context.Context, string, string, buildContext) (map[string]bool, error)

func read(root, name string) ([]byte, error) {
	r, err := os.OpenRoot(root)
	if err != nil {
		return nil, err
	}
	defer func() { _ = r.Close() }()
	return r.ReadFile(name)
}

// declarations is only a package locator. The executable test listing below
// is authoritative, including platform constraints and invalid signatures.
func declarations(root string) (map[string][]target, error) {
	result, _, err := testDeclarations(root)
	return result, err
}

// testDeclarations also returns, per package and name, every test file that
// declares it under any build constraints. A name declared in several files
// (platform alternatives) is ambiguous evidence: a CI result names only the
// package and test, not the declaration that ran.
func testDeclarations(root string) (map[string][]target, map[target][]string, error) {
	result := map[string][]target{}
	files := map[target][]string{}
	for _, base := range []string{"internal", "tools"} {
		err := filepath.WalkDir(filepath.Join(root, base), func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() {
				if d.Name() == "testdata" || d.Name() == "node_modules" || d.Name() == "vendor" {
					return filepath.SkipDir
				}
				if path != filepath.Join(root, base) && path != filepath.Join(root, releaseModuleDir) {
					if _, err := os.Stat(filepath.Join(path, "go.mod")); err == nil {
						return filepath.SkipDir
					}
				}
				return nil
			}
			if !strings.HasSuffix(path, "_test.go") {
				return nil
			}
			file, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
			if err != nil {
				return err
			}
			rel, err := filepath.Rel(root, filepath.Dir(path))
			if err != nil {
				return err
			}
			for _, d := range file.Decls {
				fn, ok := d.(*ast.FuncDecl)
				if !ok || fn.Recv != nil || (!strings.HasPrefix(fn.Name.Name, "Test") && !strings.HasPrefix(fn.Name.Name, "Fuzz")) {
					continue
				}
				t := target{"./" + filepath.ToSlash(rel), fn.Name.Name}
				files[t] = append(files[t], filepath.Base(path))
				duplicate := false
				for _, previous := range result[t.Name] {
					if previous == t {
						duplicate = true // platform-specific alternative declaration
						break
					}
				}
				if !duplicate {
					result[t.Name] = append(result[t.Name], t)
				}
			}
			return nil
		})
		if err != nil {
			return nil, nil, err
		}
	}
	return result, files, nil
}

func loadTargets(root string) ([]target, error) {
	b, err := read(root, "Taskfile.yml")
	if err != nil {
		return nil, err
	}
	var tf struct {
		Tasks map[string]struct {
			Vars struct {
				Packaged []string `yaml:"FUZZ_PACKAGED"`
				Located  []string `yaml:"FUZZ_LOCATED"`
			} `yaml:"vars"`
			Cmds []string `yaml:"cmds"`
		} `yaml:"tasks"`
	}
	// Only decode the attack task: other tasks have mapping-valued commands.
	var doc struct {
		Tasks map[string]yaml.Node `yaml:"tasks"`
	}
	if err := yaml.Load(b, &doc); err != nil {
		return nil, err
	}
	n, ok := doc.Tasks["attack"]
	if !ok {
		return nil, fmt.Errorf("taskfile: missing attack task")
	}
	a := tf.Tasks["attack"]
	if err := n.Decode(&a); err != nil {
		return nil, err
	}
	if len(a.Cmds) != 1 || a.Cmds[0] != "go run ./tools/attackcheck short -jobs {{.ATTACK_JOBS}}" {
		return nil, fmt.Errorf("task attack must execute the strict shared attackcheck runner without guards or skipped targets")
	}
	decls, err := declarations(root)
	if err != nil {
		return nil, err
	}
	var ts []target
	for _, row := range a.Vars.Packaged {
		f := strings.Fields(row)
		if len(f) != 2 || !strings.HasPrefix(f[0], "./") || !strings.HasPrefix(f[1], "Fuzz") {
			return nil, fmt.Errorf("invalid FUZZ_PACKAGED entry %q", row)
		}
		ts = append(ts, target{f[0], f[1]})
	}
	for _, name := range a.Vars.Located {
		matches := decls[name]
		if len(matches) != 1 || !strings.HasPrefix(name, "Fuzz") {
			return nil, fmt.Errorf("%s: expected one defining package, found %d", name, len(matches))
		}
		ts = append(ts, matches[0])
	}
	sort.Slice(ts, func(i, j int) bool {
		if ts[i].Package == ts[j].Package {
			return ts[i].Name < ts[j].Name
		}
		return ts[i].Package < ts[j].Package
	})
	if len(ts) == 0 {
		return nil, fmt.Errorf("empty fuzz target manifest")
	}
	for i, t := range ts {
		if i > 0 && t == ts[i-1] {
			return nil, fmt.Errorf("duplicate fuzz target: %v", t)
		}
	}
	return ts, nil
}

func goListing(ctx context.Context, root, pkg string, bc buildContext) (map[string]bool, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	if bc != (buildContext{}) {
		return ciListing(ctx, root, pkg, bc)
	}
	b, err := output(ctx, root, "go", "test", "-p", "2", "-list", "^(Test|Fuzz)", pkg)
	if err != nil {
		return nil, err
	}
	m := map[string]bool{}
	for _, s := range strings.Split(string(b), "\n") {
		if testName.MatchString(s) {
			m[s] = true
		}
	}
	return m, nil
}

// ciListing lists the tests go test registers in a CI build without
// building or running anything, on any host (task release:check runs on
// macOS). go list -test selects the test files exactly as that build does
// (GOOS, GOARCH, cgo, -race, tags) and loads the test main, so it reports
// the registration errors go test reports (a Test, Fuzz or Benchmark
// signature, TestMain, duplicates across the internal and external test
// package); registeredTests then names the registered tests. Nothing here shows that the package compiles
// in that build: a compile in another build (cgo off, no -race) would check
// other files, and a cgo cross-build is not available on every host. Only
// the release-mode pass of the crediting CI job proves the test executable.
func ciListing(ctx context.Context, root, pkg string, bc buildContext) (map[string]bool, error) {
	if bc.GOOS != "linux" || (bc.GOARCH != "amd64" && bc.GOARCH != "arm64") {
		return nil, fmt.Errorf("%s: no listing for CI platform %s/%s", pkg, bc.GOOS, bc.GOARCH)
	}
	args := []string{"list", "-test", "-json", "-tags=" + bc.Tags}
	if bc.Race {
		args = append(args, "-race")
	}
	if isReleasePackage(pkg) {
		if _, err := goModulePath(root, releaseModuleDir+"/go.mod"); err != nil {
			return nil, err
		}
		root = filepath.Join(root, releaseModuleDir)
		pkg = "." + strings.TrimPrefix(pkg, "./"+releaseModuleDir)
	}
	b, err := envOutput(ctx, root, ciEnv(bc), "go", append(args, pkg)...)
	if err != nil {
		return nil, err
	}
	// go list -test prints the package, its test variants and the test
	// main ("<path>.test"); only the package itself names the test files.
	type listed struct {
		ImportPath, Dir, ForTest  string
		TestGoFiles, XTestGoFiles []string
		Error                     *struct{ Err string }
	}
	var p *listed
	dec := json.NewDecoder(bytes.NewReader(b))
	for dec.More() {
		var l listed
		if err := dec.Decode(&l); err != nil {
			return nil, err
		}
		if l.Error != nil {
			return nil, fmt.Errorf("%s: %s", l.ImportPath, l.Error.Err)
		}
		switch {
		case p == nil && l.ForTest == "":
			p = &l
		case p != nil && (l.ForTest != "" || l.ImportPath == p.ImportPath+".test"):
		default:
			return nil, fmt.Errorf("%s: go list returned more than one package", pkg)
		}
	}
	if p == nil {
		return nil, fmt.Errorf("%s: go list returned no package", pkg)
	}
	m := map[string]bool{}
	fset := token.NewFileSet()
	for _, name := range append(p.TestGoFiles, p.XTestGoFiles...) {
		file, err := parser.ParseFile(fset, filepath.Join(p.Dir, name), nil, parser.SkipObjectResolution)
		if err != nil {
			return nil, err
		}
		if err := registeredTests(file, m); err != nil {
			return nil, fmt.Errorf("%s: %w", filepath.Join(p.Dir, name), err)
		}
	}
	return m, nil
}

// ciEnv pins the CI build: GOENV=off and an explicit GOFLAGS keep the host's
// go env file and GOFLAGS (for example -tags or -ldflags) out of it.
func ciEnv(bc buildContext) []string {
	enabled := "0"
	if bc.CGO {
		enabled = "1"
	}
	return []string{"GOENV=off", "GOWORK=off", "GOFLAGS=-mod=readonly", "GOOS=" + bc.GOOS, "GOARCH=" + bc.GOARCH, "CGO_ENABLED=" + enabled, "GOEXPERIMENT=", "GOAMD64=v1", "GOARM64=v8.0"}
}

// registeredTests adds the tests and fuzz targets go test registers from
// one test file (cmd/go load.formatTestmain): top-level functions named
// Test or Fuzz followed by a non-lower-case character, with the *T or *F
// parameter. TestMain(*testing.M) is the test main, not a test. A wrongly
// declared Test or Fuzz function fails the go test build, so it fails here.
func registeredTests(file *ast.File, m map[string]bool) error {
	for _, d := range file.Decls {
		fn, ok := d.(*ast.FuncDecl)
		if !ok || fn.Recv != nil {
			continue
		}
		name := fn.Name.Name
		switch {
		case name == "TestMain" && testFunc(fn, "M"):
			continue
		case isTest(name, "Test"):
			if !testFunc(fn, "T") || fn.Type.TypeParams != nil {
				return fmt.Errorf("wrong signature for %s", name)
			}
			m[name] = true
		case isTest(name, "Fuzz"):
			if !testFunc(fn, "F") || fn.Type.TypeParams != nil {
				return fmt.Errorf("wrong signature for %s", name)
			}
			m[name] = true
		}
	}
	return nil
}

// isTest follows cmd/go: after the prefix the next character must not be a
// lower-case letter, so Testify is an ordinary function and TestFuzzlower a
// test.
func isTest(name, prefix string) bool {
	rest, ok := strings.CutPrefix(name, prefix)
	if !ok {
		return false
	}
	r, _ := utf8.DecodeRuneInString(rest)
	return rest == "" || !unicode.IsLower(r)
}

// testFunc follows cmd/go isTestFunc: one parameter of type *arg or
// *something.arg and no results.
func testFunc(fn *ast.FuncDecl, arg string) bool {
	t := fn.Type
	if t.Results != nil && len(t.Results.List) > 0 || t.Params == nil || len(t.Params.List) != 1 || len(t.Params.List[0].Names) > 1 {
		return false
	}
	ptr, ok := t.Params.List[0].Type.(*ast.StarExpr)
	if !ok {
		return false
	}
	if id, ok := ptr.X.(*ast.Ident); ok && id.Name == arg {
		return true
	}
	sel, ok := ptr.X.(*ast.SelectorExpr)
	return ok && sel.Sel.Name == arg
}

func validateTargets(ctx context.Context, root string, ts []target, list listTests) error {
	cache := map[string]map[string]bool{}
	for _, t := range ts {
		if cache[t.Package] == nil {
			m, err := list(ctx, root, t.Package, buildContext{})
			if err != nil {
				return err
			}
			cache[t.Package] = m
		}
		if !cache[t.Package][t.Name] {
			return fmt.Errorf("%s %s: go test -list does not list target", t.Package, t.Name)
		}
	}
	return nil
}
