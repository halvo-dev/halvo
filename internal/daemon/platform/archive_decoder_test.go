package platform

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"maps"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// TestAttackOnlyTheHelperDecodes: outside of tests, the two modules that parse
// 7z and rar are imported by the decoder alone, the decoder by cmd/halvod
// alone, and halvod uses nothing of it but Main, which refuses outside the
// sandbox. So the daemon's own process never decodes these formats.
// Task: TASK-0577
func TestAttackOnlyTheHelperDecodes(t *testing.T) {
	const (
		module  = "github.com/halvo/halvo/"
		decoder = "internal/daemon/archive/decoder"
	)
	root := filepath.Join("..", "..", "..")
	importers := map[string]map[string]bool{"the modules": {}, "the decoder": {}, "the decoder for tests": {}}
	files, used := 0, map[string]int{}
	walk := func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") {
			return err
		}
		files++
		rel, err := filepath.Rel(root, filepath.Dir(p))
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		f, err := parser.ParseFile(token.NewFileSet(), p, nil, 0)
		if err != nil {
			return err
		}
		for _, i := range f.Imports {
			name, err := strconv.Unquote(i.Path.Value)
			if err != nil {
				return err
			}
			switch {
			case strings.HasPrefix(name, "github.com/bodgit/"), strings.HasPrefix(name, "github.com/nwaples/"):
				importers["the modules"][rel] = true
			case name == module+decoder:
				importers["the decoder"][rel] = true
			case name == path.Join(module, decoder, "decodertest"):
				importers["the decoder for tests"][rel] = true
			}
		}
		if rel != "cmd/halvod" {
			return nil
		}
		ast.Inspect(f, func(n ast.Node) bool {
			if s, ok := n.(*ast.SelectorExpr); ok {
				if x, ok := s.X.(*ast.Ident); ok && x.Name == "decoder" {
					used[s.Sel.Name]++
				}
			}
			return true
		})
		return nil
	}
	// Everything that halvod can be built from.
	for _, dir := range []string{"cmd/halvod", "internal/daemon", "internal/shared"} {
		if err := filepath.WalkDir(filepath.Join(root, dir), walk); err != nil {
			t.Fatal(err)
		}
	}
	if files < 300 {
		t.Fatal("only", files, "files")
	}
	for what, want := range map[string][]string{
		"the modules": {decoder}, "the decoder": {"cmd/halvod", decoder + "/decodertest"}, "the decoder for tests": nil,
	} {
		if got := slices.Sorted(maps.Keys(importers[what])); !slices.Equal(got, want) {
			t.Errorf("%s: imported by %v, want %v", what, got, want)
		}
	}
	if !maps.Equal(used, map[string]int{"Main": 1}) {
		t.Errorf("halvod uses %v of the decoder, want Main once", used)
	}
}
