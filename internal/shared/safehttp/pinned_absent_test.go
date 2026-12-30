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

// A release does not contain the client that reaches a node on the loopback
// address or without TLS: its file is left out, and what is left has one place
// that says how a peer is verified.
//
// Task: TASK-0698 AC-04
func TestAttackTestPeerAbsentWithoutTag(t *testing.T) {
	pkg, err := build.Default.ImportDir(".", 0)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(pkg.IgnoredGoFiles, "pinned_e2e.go") {
		t.Fatalf("pinned_e2e.go is not excluded by its build tag: ignored %v", pkg.IgnoredGoFiles)
	}
	set, fset := 0, token.NewFileSet()
	for _, name := range pkg.GoFiles {
		f, err := parser.ParseFile(fset, filepath.Join(pkg.Dir, name), nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(f, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.Ident:
				if n.Name == "NewTestPeer" {
					t.Errorf("%s: %s is compiled without the halvo_e2e tag", name, n.Name)
				}
			case *ast.AssignStmt:
				for _, left := range n.Lhs {
					if field, ok := left.(*ast.SelectorExpr); ok && field.Sel.Name == "verify" {
						set++
					}
				}
			case *ast.KeyValueExpr:
				if key, ok := n.Key.(*ast.Ident); ok && key.Name == "verify" {
					set++
				}
			}
			return true
		})
	}
	if set != 1 {
		t.Errorf("the check of a peer is set in %d places, want 1", set)
	}
}
