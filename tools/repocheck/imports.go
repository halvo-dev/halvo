package main

import (
	"fmt"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

// importRule forbids packages under From from importing packages under any of To.
// Paths are relative to the module root.
type importRule struct {
	From string
	To   []string
}

// importRules are the module boundaries from AGENTS.md §4 (the repository
// layout notes, §1, repeat them).
var importRules = []importRule{
	{From: "internal/panel", To: []string{"internal/daemon", "tools"}},
	{From: "internal/daemon", To: []string{"internal/panel", "tools"}},
	{From: "internal/shared", To: []string{"internal/panel", "internal/daemon", "tools"}},
	{From: "gen", To: []string{"internal", "tools"}},
	{From: "cmd/halvo", To: []string{"internal/daemon", "tools"}},
	{From: "cmd/halvod", To: []string{"internal/panel", "tools"}},
}

// checkImports parses every Go file below root and returns one message per
// forbidden import.
func checkImports(root, module string) ([]string, error) {
	var problems []string
	fset := token.NewFileSet()
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			name := d.Name()
			if p != root && (strings.HasPrefix(name, ".") || name == "node_modules" || name == "testdata") {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(p, ".go") {
			return nil
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		f, err := parser.ParseFile(fset, p, nil, parser.ImportsOnly)
		if err != nil {
			return fmt.Errorf("parse %s: %w", rel, err)
		}
		for _, imp := range f.Imports {
			ip, err := strconv.Unquote(imp.Path.Value)
			if err != nil {
				return fmt.Errorf("%s: bad import %s", rel, imp.Path.Value)
			}
			if msg := violation(rel, ip, module); msg != "" {
				problems = append(problems, fmt.Sprintf("%s: %s", fset.Position(imp.Pos()), msg))
			}
		}
		return nil
	})
	sort.Strings(problems)
	return problems, err
}

// violation returns a message if file rel may not import importPath.
func violation(rel, importPath, module string) string {
	if importPath != module && !strings.HasPrefix(importPath, module+"/") {
		return ""
	}
	target := strings.TrimPrefix(strings.TrimPrefix(importPath, module), "/")
	for _, r := range importRules {
		if !underDir(rel, r.From) {
			continue
		}
		for _, to := range r.To {
			if underDir(target, to) {
				return fmt.Sprintf("%s must not import %s (rule: %s -/-> %s)", r.From, importPath, r.From, to)
			}
		}
	}
	return ""
}

func underDir(p, dir string) bool {
	return p == dir || strings.HasPrefix(p, dir+"/")
}
