package safehttp

import (
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// safehttptest trusts a throwaway CA and routes public names to a local
// listener; only tests may import it, so no binary can contain it
// (TASK-0326 review nit c). Every non-test Go file of the repository and of
// its tool modules is checked.
func TestSafehttptestOnlyImportedByTests(t *testing.T) {
	const pkg = "github.com/halvo/halvo/internal/shared/safehttp/safehttptest"
	root, err := filepath.Abs(filepath.Join("..", "..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	checked := 0
	err = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			switch d.Name() {
			case ".git", "node_modules", "testdata", "dist", ".cache":
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") {
			return nil
		}
		f, err := parser.ParseFile(fset, p, nil, parser.ImportsOnly)
		if err != nil {
			return err
		}
		checked++
		for _, imp := range f.Imports {
			if path, _ := strconv.Unquote(imp.Path.Value); path == pkg {
				rel, _ := filepath.Rel(root, p)
				t.Errorf("%s imports %s outside a _test.go file", rel, pkg)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if checked < 100 {
		t.Fatalf("checked only %d Go files below %s", checked, root)
	}
}
