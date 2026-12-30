package main

import (
	"bytes"
	"fmt"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// allBuildTags are the tags of the tagged CI suites. The graph joins the
// listing without tags and the listing with all of them, so a file behind a
// tag has its edges too. TestAllBuildTagsAreListed compares them with the tree.
const allBuildTags = "halvo_acme,halvo_dbhost,halvo_e2e,halvo_evidence,halvo_freshvm,halvo_gitoracle,halvo_restic,halvo_root,halvo_rootless,halvo_systemd,halvo_testkeys"

// goGraph is the import graph of the main module. Keys are directories
// relative to the repository, such as internal/panel/mail.
type goGraph struct {
	packages      map[string]*goPackage
	importers     map[string][]string // non-test code
	testImporters map[string][]string // tests only
}

type goPackage struct {
	embedded, testEmbedded, tests []string
}

func newGoGraph(root string, listings ...[]Package) (*goGraph, error) {
	g := &goGraph{packages: map[string]*goPackage{}, importers: map[string][]string{}, testImporters: map[string][]string{}}
	dirs := map[string]string{} // import path -> directory
	for _, listing := range listings {
		for _, p := range listing {
			if p.Module == nil || !p.Module.Main || p.ForTest != "" || strings.HasSuffix(p.ImportPath, ".test") {
				continue
			}
			rel, err := filepath.Rel(root, p.Dir)
			if err != nil {
				return nil, err
			}
			dir := filepath.ToSlash(rel)
			dirs[p.ImportPath] = dir
			pkg := g.packages[dir]
			if pkg == nil {
				pkg = &goPackage{}
				g.packages[dir] = pkg
			}
			pkg.embedded = append(pkg.embedded, p.EmbedFiles...)
			pkg.testEmbedded = append(append(pkg.testEmbedded, p.TestEmbedFiles...), p.XTestEmbedFiles...)
			pkg.tests = append(append(pkg.tests, p.TestGoFiles...), p.XTestGoFiles...)
		}
	}
	if len(g.packages) == 0 {
		return nil, fmt.Errorf("go list found no package of the main module in %s", root)
	}
	edge := func(edges map[string][]string, imported, importer string) {
		from, ok := dirs[original(imported)]
		to, known := dirs[original(importer)]
		if ok && known && from != to && !slices.Contains(edges[from], to) {
			edges[from] = append(edges[from], to)
		}
	}
	for _, listing := range listings {
		for _, p := range listing {
			// The variants of a test binary name the package under test.
			importer, edges := p.ImportPath, g.importers
			if p.ForTest != "" {
				importer, edges = p.ForTest, g.testImporters
			}
			for _, imported := range p.Imports {
				edge(edges, imported, importer)
			}
			for _, imported := range append(slices.Clone(p.TestImports), p.XTestImports...) {
				edge(g.testImporters, imported, importer)
			}
		}
	}
	return g, nil
}

// owner says which package a changed path belongs to and whether only the
// package's own tests can see the change. ok is false for a path without a
// package, and for a Go file whose package does not exist: it may have been
// deleted, and then its former importers are unknown.
func (g *goGraph) owner(file string) (dir string, testOnly, ok bool) {
	parent := path.Dir(file)
	before, _, inTestdata := strings.Cut(file, "/testdata/")
	isGo := strings.HasSuffix(file, ".go") && !inTestdata
	if isGo {
		_, ok = g.packages[parent]
		return parent, strings.HasSuffix(file, "_test.go"), ok
	}
	if inTestdata {
		parent = before
	}
	for dir = parent; dir != "." && dir != "/"; dir = path.Dir(dir) {
		pkg := g.packages[dir]
		if pkg == nil {
			continue
		}
		name := strings.TrimPrefix(file, dir+"/")
		if slices.Contains(pkg.embedded, name) {
			return dir, false, true
		}
		if slices.Contains(pkg.testEmbedded, name) || inTestdata {
			return dir, true, true
		}
		if strings.HasSuffix(file, ".md") {
			return "", false, false // prose beside the code, no build input
		}
		// Any other file may be a new or deleted match of an embed pattern.
		return dir, false, true
	}
	return "", false, false
}

// affected holds package directories with the path or reason that reached
// them. source: the package's non-test code can behave differently. tests:
// its tests can. searched: only a test that searches the whole tree can.
type affected struct {
	source, tests map[string]string
	searched      map[string]bool
}

func (g *goGraph) affected(changed []string, reads []outsideRead) affected {
	a := affected{map[string]string{}, map[string]string{}, map[string]bool{}}
	var queue []string
	for _, file := range changed {
		dir, testOnly, ok := g.owner(file)
		if !ok {
			continue
		}
		mark(a.tests, dir, file)
		if !testOnly && mark(a.source, dir, file) {
			queue = append(queue, dir)
		}
	}
	for len(queue) > 0 {
		dir := queue[0]
		queue = queue[1:]
		for _, importer := range g.importers[dir] {
			mark(a.tests, importer, a.source[dir])
			if mark(a.source, importer, a.source[dir]) {
				queue = append(queue, importer)
			}
		}
		for _, importer := range g.testImporters[dir] {
			mark(a.tests, importer, a.source[dir])
		}
	}
	for _, r := range reads {
		for _, file := range changed {
			if r.Reads.match(file) {
				if mark(a.tests, r.Package, file) && r.NoFuzz {
					a.searched[r.Package] = true
				}
				break
			}
		}
		for _, dir := range r.Builds {
			if file, ok := a.source[dir]; ok {
				mark(a.tests, r.Package, file)
			}
		}
	}
	return a
}

func mark(set map[string]string, key, reason string) bool {
	if _, ok := set[key]; ok {
		return false
	}
	set[key] = reason
	return true
}

func loadGoGraph(root string) (*goGraph, error) {
	// The platform of the CI jobs: a developer machine plans the same.
	platform := []string{"GOOS=linux", "GOARCH=amd64", "CGO_ENABLED=1"}
	plain, err := listPackages("", []string{"./..."}, platform...)
	if err != nil {
		return nil, err
	}
	tagged, err := listPackages(allBuildTags, []string{"./..."}, platform...)
	if err != nil {
		return nil, err
	}
	return newGoGraph(root, plain, tagged)
}

var fuzzTarget = regexp.MustCompile(`(?m)^func Fuzz[A-Z]`)

// fuzzPackages are the packages whose tests define a fuzz target: `task
// attack` runs all targets, in whichever package they are.
func (g *goGraph) fuzzPackages(root string) (map[string]bool, error) {
	found := map[string]bool{}
	for dir, pkg := range g.packages {
		for _, name := range pkg.tests {
			data, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(dir), name)) //nolint:gosec // a test file that go list named
			if err != nil {
				return nil, err
			}
			if fuzzTarget.Match(data) {
				found[dir] = true
				break
			}
		}
	}
	return found, nil
}

// releaseModuleImports lists the main module's packages that the separate
// module tools/release imports, as directories.
func releaseModuleImports(root string) (map[string]bool, error) {
	mod, err := os.ReadFile(filepath.Join(root, "go.mod")) //nolint:gosec // the module file
	if err != nil {
		return nil, err
	}
	line, _, _ := bytes.Cut(mod, []byte("\n"))
	module, ok := strings.CutPrefix(string(line), "module ")
	if !ok {
		return nil, fmt.Errorf("go.mod does not start with the module path")
	}
	found := map[string]bool{}
	err = filepath.WalkDir(filepath.Join(root, "tools", "release"), func(file string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(file, ".go") {
			return err
		}
		if strings.Contains(filepath.ToSlash(file), "/testdata/") {
			return nil
		}
		f, err := parser.ParseFile(token.NewFileSet(), file, nil, parser.ImportsOnly)
		if err != nil {
			return err
		}
		for _, spec := range f.Imports {
			name, err := strconv.Unquote(spec.Path.Value)
			if err != nil {
				return err
			}
			dir, ours := strings.CutPrefix(name, strings.TrimSpace(module)+"/")
			if ours && dir != "tools/release" && !strings.HasPrefix(dir, "tools/release/") {
				found[dir] = true
			}
		}
		return nil
	})
	return found, err
}
