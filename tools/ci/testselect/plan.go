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

func documentationInput(f string) bool {
	return globs{"docs/**", "**/*.md", "LICENSE"}.match(f)
}

// selectPackages returns the main module's packages of one listing whose
// tests the plan needs.
func selectPackages(root string, packages []Package, plan jobPlan) []Package {
	var out []Package
	for _, p := range packages {
		if p.Module == nil || !p.Module.Main || p.ForTest != "" || strings.HasSuffix(p.ImportPath, ".test") {
			continue
		}
		dir, err := filepath.Rel(root, p.Dir)
		if _, ok := plan.Tests[filepath.ToSlash(dir)]; plan.All || err != nil || ok {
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
		if fullRunReason(f) != "" || strings.HasPrefix(f, "test/e2e/harness/") || f == "test/e2e/playwright.config.ts" {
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
