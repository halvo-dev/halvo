package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path"
	"path/filepath"
	"slices"
	"strings"
)

// Package includes the test variants emitted by go list -deps -test.
type Package struct {
	ImportPath, Dir, ForTest                                      string
	Imports, TestImports, XTestImports, TestGoFiles, XTestGoFiles []string
	DepOnly                                                       bool
	EmbedFiles, TestEmbedFiles, XTestEmbedFiles                   []string
	Module                                                        *struct{ Main bool }
	Error                                                         *struct{ Err string }
}

func decodePackages(r io.Reader) ([]Package, error) {
	var out []Package
	d := json.NewDecoder(r)
	for {
		var p Package
		if err := d.Decode(&p); errors.Is(err, io.EOF) {
			return out, nil
		} else if err != nil {
			return nil, err
		}
		if p.Error != nil {
			return nil, fmt.Errorf("go list: %s", p.Error.Err)
		}
		out = append(out, p)
	}
}

func original(s string) string { return strings.Split(s, " [")[0] }

func allInput(p string) bool {
	if slices.Contains([]string{"go.mod", "go.sum", "Taskfile.yml", "package.json", "pnpm-lock.yaml", "pnpm-workspace.yaml", ".nvmrc", "sqlc.yaml"}, p) {
		return true
	}
	for _, prefix := range []string{"deploy/install/", "tools/gen/", "taskfiles/", ".github/workflows/", "tools/ci/", "tools/release/", "contracts/", "gen/", "migrations/", "web/api-client/", "web/ws-types/", "web/permissions/"} {
		if strings.HasPrefix(p, prefix) {
			return true
		}
	}
	return strings.Contains(p, "/store/") || strings.HasSuffix(p, ".gen.go") || strings.HasSuffix(p, "_gen.go")
}

func documentationInput(f string) bool {
	if f == "" {
		return true
	}
	for _, prefix := range []string{"docs/", "tasks/", "specs/"} {
		if strings.HasPrefix(f, prefix) {
			return true
		}
	}
	return slices.Contains([]string{"README.md", "AGENTS.md", "CLAUDE.md", "CONTRIBUTING.md", "CHANGELOG.md", "LICENSE"}, f)
}

// selectPackages walks reverse edges, including internal and external test imports.
// Deleted/unknown Go directories fail closed: their old importers may have changed.
func selectPackages(root string, packages []Package, changed []string, full bool) []Package {
	local := map[string]Package{}
	reverse := map[string][]string{}
	for _, p := range packages {
		if p.Module != nil && p.Module.Main && p.ForTest == "" && !strings.Contains(p.ImportPath, " [") && !strings.HasSuffix(p.ImportPath, ".test") {
			local[p.ImportPath] = p
		}
		name := original(p.ImportPath)
		if p.ForTest != "" {
			name = p.ForTest
		}
		for _, imp := range append(append(slices.Clone(p.Imports), p.TestImports...), p.XTestImports...) {
			reverse[original(imp)] = append(reverse[original(imp)], name)
		}
	}
	selected := map[string]bool{}
	for _, f := range changed {
		if allInput(f) {
			full = true
		}
		matched := false
		// writers_test.go scans every Go/SQL writer rather than importing them.
		if strings.HasSuffix(f, ".go") || strings.HasSuffix(f, ".sql") {
			for name, p := range local {
				rel, err := filepath.Rel(root, p.Dir)
				if err == nil && filepath.ToSlash(rel) == "internal/panel/auth" {
					selected[name] = true
				}
			}
		}
		for name, p := range local {
			rel, err := filepath.Rel(root, p.Dir)
			embedded := append(append(slices.Clone(p.EmbedFiles), p.TestEmbedFiles...), p.XTestEmbedFiles...)
			embedPath := strings.TrimPrefix(f, filepath.ToSlash(rel)+"/")
			if err == nil && (path.Dir(f) == filepath.ToSlash(rel) || strings.HasPrefix(f, filepath.ToSlash(rel)+"/testdata/") || slices.Contains(embedded, embedPath)) {
				selected[name], matched = true, true
			}
		}
		if !matched && strings.HasSuffix(f, ".go") && !strings.HasPrefix(f, "tools/release/") {
			full = true
		}
		if !matched && !strings.HasSuffix(f, ".go") && !documentationInput(f) {
			full = true
		}
	}
	queue := make([]string, 0, len(selected))
	for name := range selected {
		queue = append(queue, name)
	}
	for len(queue) > 0 {
		name := queue[0]
		queue = queue[1:]
		for _, caller := range reverse[name] {
			if !selected[caller] {
				selected[caller] = true
				queue = append(queue, caller)
			}
		}
	}
	var out []Package
	for name, p := range local {
		if full || selected[name] {
			out = append(out, p)
		}
	}
	slices.SortFunc(out, func(a, b Package) int { return strings.Compare(a.ImportPath, b.ImportPath) })
	return out
}

// Conservative external-state classification: walk both production and test
// imports, including helper packages. Unknown dependencies are never cached.
func externalState(p Package, packages []Package, tags string) bool {
	if tags != "" {
		return true
	}
	byName := map[string]Package{}
	for _, dep := range packages {
		byName[dep.ImportPath] = dep
	}
	seen := map[string]bool{}
	var external func(string) bool
	external = func(name string) bool {
		if seen[name] {
			return false
		}
		seen[name] = true
		for _, prefix := range []string{"net", "os/exec", "syscall", "database/sql", "github.com/testcontainers/", "github.com/jackc/pgx/", "golang.org/x/sys/"} {
			if name == prefix || strings.HasPrefix(name, prefix+"/") || (strings.HasSuffix(prefix, "/") && strings.HasPrefix(name, prefix)) {
				return true
			}
		}
		if !strings.Contains(name, ".") {
			return false
		}
		dep, ok := byName[name]
		if !ok {
			return true
		}
		for _, imp := range dep.Imports {
			if external(imp) {
				return true
			}
		}
		return false
	}
	// syscall is also used internally by os/testing on every platform; ignore
	// standard-library implementation details and inspect explicit test inputs.
	for _, imp := range append(append(slices.Clone(p.Imports), p.TestImports...), p.XTestImports...) {
		if external(imp) {
			return true
		}
	}
	return false
}

func playwrightSpecs(changed []string, full bool) []string {
	if full {
		return nil
	}
	specs := map[string]bool{"m1-flow.spec.ts": true}
	for _, f := range changed {
		if allInput(f) || strings.HasPrefix(f, "test/e2e/harness/") || f == "test/e2e/playwright.config.ts" {
			return nil
		}
		if strings.HasPrefix(f, "test/e2e/specs/") && strings.HasSuffix(f, ".spec.ts") {
			specs[path.Base(f)] = true
			continue
		}
		// Shared application/backend changes have no reliable narrower mapping.
		if strings.HasPrefix(f, "internal/") || strings.HasPrefix(f, "cmd/") || strings.HasPrefix(f, "web/") || strings.HasPrefix(f, "test/") || strings.HasPrefix(f, "deploy/") {
			return nil
		}
		if !documentationInput(f) {
			return nil
		}
	}
	out := make([]string, 0, len(specs))
	for s := range specs {
		out = append(out, s)
	}
	slices.Sort(out)
	return out
}
