//go:build !halvo_e2e

package safehttp

import (
	"go/ast"
	"go/build"
	"go/parser"
	"go/token"
	"path/filepath"
	"slices"
	"testing"
)

// AC 3: without the halvo_e2e tag the test allowlist is not compiled into
// the package; a release build therefore cannot reach it.
func TestAttackTestOriginClientAbsentWithoutTag(t *testing.T) {
	pkg, err := build.Default.ImportDir(".", 0)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(pkg.IgnoredGoFiles, "testorigins_e2e.go") {
		t.Fatalf("testorigins_e2e.go is not excluded by its build tag: ignored %v", pkg.IgnoredGoFiles)
	}
	fset := token.NewFileSet()
	for _, name := range pkg.GoFiles {
		f, err := parser.ParseFile(fset, filepath.Join(pkg.Dir, name), nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(f, func(n ast.Node) bool {
			if id, ok := n.(*ast.Ident); ok && (id.Name == "NewTestOriginClient" || id.Name == "testOriginTransport" ||
				id.Name == "NewTestOriginStreamClient" || id.Name == "testOriginStreamTransport") {
				t.Errorf("%s: %s is compiled without the halvo_e2e tag", name, id.Name)
			}
			return true
		})
	}
}
