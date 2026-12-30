package main

import (
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"strconv"
	"strings"
)

// This exact allowlist is documented in README.md. Names alone never exempt a
// package: every non-test import, including platform-specific files, is checked.
var helperPackages = []string{
	"internal/panel/auth/authfake",
	"internal/panel/auth/idptest",
	"internal/panel/auth/webauthntest",
	"internal/shared/release/releasetest",
	// TASK-0326 test fake for the safehttp public and release clients;
	// safehttp's own TestSafehttptestOnlyImportedByTests guards it too.
	"internal/shared/safehttp/safehttptest",
	// TASK-0577: hostile 7z and rar archives for tests, and the archive decoder
	// inside a test process. Production code must never import them.
	"internal/daemon/archive/archivetest",
	"internal/daemon/archive/decoder/decodertest",
	// These two non-S-16 fixture packages consume the helpers above. They
	// participate in the same import check; a production caller of either
	// revokes the exemptions of their helper dependencies as well.
	"internal/panel/paneltest",
	"test/install/freshvm",
}

func testOnlyHelpers(root string) (map[string]bool, error) {
	mod, err := read(root, "go.mod")
	if err != nil {
		return nil, err
	}
	var module string
	for _, line := range strings.Split(string(mod), "\n") {
		fields := strings.Fields(line)
		if len(fields) == 2 && fields[0] == "module" {
			module = strings.Trim(fields[1], `"`)
			break
		}
	}
	// A missing module cannot prove any exemption.
	if module == "" {
		return map[string]bool{}, nil
	}
	helpers := map[string]bool{}
	for _, pkg := range helperPackages {
		helpers["./"+pkg] = true
	}
	type edge struct{ from, to string }
	var imports []edge
	err = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if path != root && (strings.HasPrefix(d.Name(), ".") || d.Name() == "node_modules" || d.Name() == "vendor" || d.Name() == "testdata") {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		file, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.ImportsOnly)
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, filepath.Dir(path))
		if err != nil {
			return err
		}
		for _, imp := range file.Imports {
			name, err := strconv.Unquote(imp.Path.Value)
			if err != nil {
				return err
			}
			if pkg, ok := strings.CutPrefix(name, module+"/"); ok {
				imports = append(imports, edge{"./" + filepath.ToSlash(rel), "./" + pkg})
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	// Fixed point: production use of one helper also revokes exemptions from
	// helpers it imports. Cycles cannot hide a production caller.
	for changed := true; changed; {
		changed = false
		for _, imp := range imports {
			if helpers[imp.to] && !helpers[imp.from] {
				delete(helpers, imp.to)
				changed = true
			}
		}
	}
	return helpers, nil
}
