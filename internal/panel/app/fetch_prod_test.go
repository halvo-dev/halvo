//go:build !halvo_e2e

package app

import (
	"go/ast"
	"go/build"
	"go/parser"
	"go/token"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/halvo/halvo/internal/shared/safehttp"
)

// D38(13): without the halvo_e2e tag the panel has no test-origin path; its
// release and egg index client is the public client and the variable is
// refused.
func TestAttackPanelTestOriginsAbsentWithoutTag(t *testing.T) {
	public, err := safehttp.NewPublic(safehttp.PublicConfig{})
	if err != nil {
		t.Fatal(err)
	}
	f, err := releaseFetch(public.Unary(), safehttp.PolicyClientOptions{}, func(string) string { return "" })
	if err != nil || f != public.Unary() {
		t.Fatalf("release build client: %v, %T", err, f)
	}
	set := func(k string) string {
		if k == TestOriginsEnv {
			return "https://10.0.2.2:8443"
		}
		return ""
	}
	if _, err := releaseFetch(public.Unary(), safehttp.PolicyClientOptions{}, set); err == nil || !strings.Contains(err.Error(), "only in test builds") {
		t.Fatalf("%s accepted in a release build: %v", TestOriginsEnv, err)
	}
	pkg, err := build.Default.ImportDir(".", 0)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(pkg.IgnoredGoFiles, "fetch_e2e.go") {
		t.Fatalf("fetch_e2e.go is not excluded by its build tag: ignored %v", pkg.IgnoredGoFiles)
	}
	fset := token.NewFileSet()
	for _, name := range pkg.GoFiles {
		file, err := parser.ParseFile(fset, filepath.Join(pkg.Dir, name), nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(file, func(n ast.Node) bool {
			if id, ok := n.(*ast.Ident); ok && (id.Name == "NewTestOriginClient" || id.Name == "ErrInvalidTestOrigin") {
				t.Errorf("%s: %s is compiled without the halvo_e2e tag", name, id.Name)
			}
			return true
		})
	}
}
