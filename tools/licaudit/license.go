package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
)

type component struct {
	Name    string `json:"name"`
	Version string `json:"version"`
	License string `json:"license"`
	Scope   string `json:"scope"`
}

func audit(ctx context.Context, mode string, args []string) error {
	f := flag.NewFlagSet(mode, flag.ContinueOnError)
	root := f.String("root", ".", "repository root")
	input := f.String("inventory", "", "JSON inventory (fixture or external SBOM adapter)")
	out := f.String("out", ".task/release-gates/source.spdx.json", "unsigned SPDX output")
	if err := f.Parse(args); err != nil {
		return err
	}
	if f.NArg() != 0 {
		return fmt.Errorf("unexpected arguments")
	}
	policy, err := readFile(filepath.Join(*root, "docs/licenses.md"))
	if err != nil {
		return err
	}
	var items []component
	if *input != "" {
		b, err := readFile(*input)
		if err != nil {
			return err
		}
		if err := json.Unmarshal(b, &items); err != nil {
			return err
		}
	} else {
		items, err = inventory(ctx, *root)
		if err != nil {
			return err
		}
	}
	if err := checkLicenses(items, string(policy)); err != nil {
		return err
	}
	if mode == "sbom" {
		if err := writeSBOM(items, *out); err != nil {
			return err
		}
	}
	fmt.Printf("%s: %d components have allowed licenses\n", mode, len(items))
	return nil
}

// SPDX expressions are parsed, never substring-matched: OR needs one permitted
// choice, AND needs every license. Unknown identifiers fail closed.
func licenseExpression(expr string, allowed func(string) bool) bool {
	tokens := strings.Fields(strings.NewReplacer("(", " ( ", ")", " ) ").Replace(expr))
	i := 0
	var atom, and, or func() (bool, bool)
	atom = func() (bool, bool) {
		if i == len(tokens) {
			return false, false
		}
		t := tokens[i]
		i++
		if t == "(" {
			v, ok := or()
			if i >= len(tokens) || tokens[i] != ")" {
				return false, false
			}
			i++
			return v, ok
		}
		if t == ")" || t == "AND" || t == "OR" || t == "WITH" {
			return false, false
		}
		return allowed(t), true
	}
	and = func() (bool, bool) {
		v, ok := atom()
		for i < len(tokens) && tokens[i] == "AND" {
			i++
			b, valid := atom()
			v, ok = v && b, ok && valid
		}
		return v, ok
	}
	or = func() (bool, bool) {
		v, ok := and()
		for i < len(tokens) && tokens[i] == "OR" {
			i++
			b, valid := and()
			v, ok = v || b, ok && valid
		}
		return v, ok
	}
	v, ok := or()
	return ok && v && i == len(tokens)
}

var quotedSPDX = regexp.MustCompile("`([^`]+)`")

func exactException(policy string, c component, evidence string) bool {
	for _, row := range strings.Split(policy, "\n") {
		if strings.HasPrefix(row, "| `"+c.Name+"@"+c.Version+"` |") && strings.Contains(row, evidence) && strings.Contains(row, "2026-11-27 by the coordinator on Jonas's behalf (TASK-0165)") {
			return true
		}
	}
	return false
}

func checkLicenses(items []component, policy string) error {
	_, section, ok := strings.Cut(policy, "## Allowed licenses\n")
	if !ok {
		return fmt.Errorf("missing Allowed licenses table")
	}
	section, _, _ = strings.Cut(section, "\n## ")
	allowed := map[string]bool{}
	for _, row := range strings.Split(section, "\n") {
		if !strings.HasPrefix(row, "|") {
			continue
		}
		cols := strings.Split(row, "|")
		if len(cols) < 3 {
			continue
		}
		// Scoped licenses below are deliberately not generalized from the table.
		for _, m := range quotedSPDX.FindAllStringSubmatch(cols[1], -1) {
			allowed[m[1]] = true
		}
	}
	if len(items) == 0 {
		return fmt.Errorf("empty dependency inventory")
	}
	var failures []string
	for _, c := range items {
		permitted := func(id string) bool {
			switch id {
			case "CC0-1.0":
				return (c.Scope == "tooling" || c.Scope == "graph-only") && allowed[id]
			case "LicenseRef-Graph-Only-No-Grant":
				return c.Name == "github.com/chzyer/logex" && c.Version == "v1.1.10" && c.Scope == "graph-only" && exactException(policy, c, "module graph reference only")
			case "LicenseRef-XZ-Public-Domain":
				return c.Name == "github.com/xi2/xz" && c.Version == "v0.0.0-20171230120015-48954b6210f8" && c.Scope == "graph-only" && exactException(policy, c, "public-domain dedication")
			case "OFL-1.1":
				return strings.HasPrefix(c.Name, "@fontsource/") && allowed[id]
			case "LGPL-2.1-or-later", "LGPL-2.0-or-later", "Zlib", "OLDAP-2.8":
				return false // only the image's pg_dump closure
			case "Python-2.0":
				return c.Name == "argparse" && c.Version == "2.0.1" && c.Scope == "tooling" && strings.Contains(policy, "`argparse` 2.0.1")
			case "LicenseRef-SQLite-Public-Domain":
				return c.Name == "modernc.org/sqlite" && strings.Contains(policy, "Approved by Jonas (ADR-0040)")
			default:
				return allowed[id]
			}
		}
		if c.Name == "" || c.Version == "" || !licenseExpression(c.License, permitted) {
			failures = append(failures, fmt.Sprintf("%s@%s (%s): %s", c.Name, c.Version, c.Scope, c.License))
		}
	}
	if len(failures) != 0 {
		return fmt.Errorf("disallowed or unknown licenses:\n%s", strings.Join(failures, "\n"))
	}
	return nil
}

type module struct {
	Path, Version, Dir string
	Main               bool
	Replace            *module
	Error              *struct{ Err string }
}

func inventory(ctx context.Context, root string) ([]component, error) {
	var items []component
	linked := map[string]bool{}
	for _, arch := range []string{"amd64", "arm64"} {
		linkedBytes, err := outputTarget(ctx, root, arch, "list", "-mod=readonly", "-deps", "-f", "{{if .Module}}{{.Module.Path}}@{{.Module.Version}}{{end}}", "./cmd/halvo", "./cmd/halvod")
		if err != nil {
			return nil, err
		}
		for _, m := range strings.Fields(string(linkedBytes)) {
			linked[m] = true
		}
	}
	compiled := map[string]bool{}
	for _, build := range []struct {
		dir  string
		args []string
	}{
		{root, []string{"list", "-mod=readonly", "-deps", "-test", "-f", "{{if .Module}}{{.Module.Path}}@{{.Module.Version}}{{end}}", "./..."}},
		{filepath.Join(root, "tools/release"), []string{"list", "-mod=readonly", "-deps", "-test", "-f", "{{if .Module}}{{.Module.Path}}@{{.Module.Version}}{{end}}", "./..."}},
		{filepath.Join(root, "tools/gen"), []string{"list", "-mod=readonly", "-modfile=toolchain.mod", "-deps", "-f", "{{if .Module}}{{.Module.Path}}@{{.Module.Version}}{{end}}", "tool"}},
	} {
		b, err := output(ctx, build.dir, "go", build.args...)
		if err != nil {
			return nil, err
		}
		for _, m := range strings.Fields(string(b)) {
			compiled[m] = true
		}
	}
	for m := range linked {
		compiled[m] = true
	}
	seen := map[string]bool{}
	for _, modfile := range []string{"go.mod", "tools/release/go.mod", "tools/gen/toolchain.mod"} {
		dir := filepath.Join(root, filepath.Dir(modfile))
		args := []string{"list", "-mod=readonly", "-m", "-json"}
		if strings.HasSuffix(modfile, "toolchain.mod") {
			args = append(args, "-modfile=toolchain.mod")
		}
		args = append(args, "all")
		b, err := output(ctx, dir, "go", args...)
		if err != nil {
			return nil, err
		}
		dec := json.NewDecoder(bytes.NewReader(b))
		for {
			var m module
			err := dec.Decode(&m)
			if errors.Is(err, io.EOF) {
				break
			}
			if err != nil {
				return nil, err
			}
			if m.Main {
				continue
			}
			if m.Path == "github.com/halvo/halvo" {
				continue
			} // tools/release replaces Halvo itself with ../..
			if m.Replace != nil {
				m = *m.Replace
			}
			key := m.Path + "@" + m.Version
			if seen[key] {
				continue
			}
			seen[key] = true
			if m.Dir == "" {
				b, err := output(ctx, dir, "go", "mod", "download", "-json", key)
				if err != nil {
					return nil, err
				}
				if err := json.Unmarshal(b, &m); err != nil {
					return nil, err
				}
			}
			if m.Error != nil {
				return nil, fmt.Errorf("module %s: %s", key, m.Error.Err)
			}
			lic, err := moduleLicense(m.Dir)
			if err != nil {
				lic = "UNKNOWN: " + err.Error()
			}
			scope := "graph-only"
			if compiled[key] {
				scope = "tooling"
			}
			if linked[key] {
				scope = "shipped"
			}
			if m.Path == "github.com/chzyer/logex" && m.Version == "v1.1.10" {
				for _, base := range []string{root, filepath.Join(root, "tools/release"), filepath.Join(root, "tools/gen")} {
					repo, err := os.OpenRoot(base)
					if err != nil {
						return nil, err
					}
					_, err = repo.Stat("vendor/github.com/chzyer/logex")
					_ = repo.Close()
					if err == nil {
						return nil, fmt.Errorf("graph-only logex exception cannot cover copied/vendor source")
					} else if !os.IsNotExist(err) {
						return nil, err
					}
				}
				lic = "LicenseRef-Graph-Only-No-Grant"
			}
			if m.Path == "github.com/xi2/xz" && m.Version == "v0.0.0-20171230120015-48954b6210f8" {
				lic = "LicenseRef-XZ-Public-Domain"
			}
			items = append(items, component{m.Path, m.Version, lic, scope})
		}
	}
	b, err := output(ctx, root, "pnpm", "-r", "licenses", "list", "--json", "--prod")
	if err != nil {
		return nil, err
	}
	var npm map[string][]struct {
		Name     string
		Versions []string
	}
	if err := json.Unmarshal(b, &npm); err != nil {
		return nil, fmt.Errorf("pnpm licenses: %w", err)
	}
	for lic, packages := range npm {
		for _, p := range packages {
			if workspacePackage(p.Name) {
				continue
			}
			for _, version := range p.Versions {
				items = append(items, component{p.Name, version, lic, "shipped"})
			}
		}
	}
	for _, manifest := range []string{"web/app/package.json", "web/api-client/package.json", "web/ws-types/package.json", "web/permissions/package.json"} {
		b, err := readFile(filepath.Join(root, manifest))
		if err != nil {
			return nil, err
		}
		var project struct {
			Dependencies map[string]string `json:"dependencies"`
		}
		if err := json.Unmarshal(b, &project); err != nil {
			return nil, err
		}
		if err := checkProductionCoverage(items, project.Dependencies); err != nil {
			return nil, fmt.Errorf("%s: %w", manifest, err)
		}
	}
	b, err = readFile(filepath.Join(root, "internal/shared/binaries/binaries.lock.json"))
	if err != nil {
		return nil, err
	}
	var binaries map[string]struct{ Version, License string }
	if err := json.Unmarshal(b, &binaries); err != nil {
		return nil, err
	}
	for n, b := range binaries {
		items = append(items, component{n, b.Version, b.License, "shipped"})
	}
	slices.SortFunc(items, func(a, b component) int { return strings.Compare(a.Name+"@"+a.Version, b.Name+"@"+b.Version) })
	return items, nil
}

func workspacePackage(name string) bool {
	// Do not exempt arbitrary registry packages merely because they share
	// Halvo's namespace. Only the repository's actual private workspaces count.
	return slices.Contains([]string{"halvo", "@halvo/app", "@halvo/api-client", "@halvo/ws-types", "@halvo/permissions", "@halvo/e2e"}, name)
}

func checkProductionCoverage(items []component, dependencies map[string]string) error {
	for name, version := range dependencies {
		if strings.HasPrefix(version, "workspace:") {
			continue
		}
		found := false
		for _, c := range items {
			if c.Scope == "shipped" && c.Name == name && c.Version == version {
				found = true
				break
			}
		}
		if !found {
			return fmt.Errorf("production dependency %s@%s missing from npm license report", name, version)
		}
	}
	return nil
}

// Recognize complete standard license grants in the downloaded module's own
// top-level license files. Unknown/custom grants require a reviewed adapter.
func moduleLicense(dir string) (string, error) {
	var licenses []string
	entries, err := os.ReadDir(dir)
	if err != nil {
		return "", err
	}
	hasRootLicense := false
	for _, e := range entries {
		if licenseFilename(e.Name()) {
			hasRootLicense = true
		}
	}
	err = filepath.WalkDir(dir, func(path string, e os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if e.IsDir() {
			if e.Name() == "testdata" || e.Name() == "vendor" || (hasRootLicense && path != dir) {
				return filepath.SkipDir
			}
			return nil
		}
		n := strings.ToUpper(e.Name())
		if !licenseFilename(n) && (n != "README.MD" || hasRootLicense) {
			return nil
		} // logo attribution is not a code license
		b, err := readFile(path)
		if err != nil {
			return err
		}
		s := strings.Join(strings.Fields(strings.ToLower(strings.NewReplacer("“", "\"", "”", "\"").Replace(string(b)))), " ")
		switch {
		case strings.Contains(s, "permission is hereby granted, free of charge") && strings.Contains(s, "without restriction") && strings.Contains(s, "the software is provided \"as is\""):
			licenses = append(licenses, "MIT")
		case strings.Contains(s, "apache license") && strings.Contains(s, "version 2.0"):
			licenses = append(licenses, "Apache-2.0")
		case strings.Contains(s, "mozilla public license") && strings.Contains(s, "2.0"):
			licenses = append(licenses, "MPL-2.0")
		case strings.Contains(s, "redistribution and use in source and binary forms") && strings.Contains(s, "redistributions of source code") && strings.Contains(s, "redistributions in binary form"):
			if strings.Contains(s, "advertising materials") {
				licenses = append(licenses, "BSD-4-Clause")
			} else if strings.Contains(s, "neither the name") {
				licenses = append(licenses, "BSD-3-Clause")
			} else {
				licenses = append(licenses, "BSD-2-Clause")
			}
		case (strings.Contains(s, "permission to use, copy, modify, and/or distribute") || strings.Contains(s, "permission to use, copy, modify, and distribute")) && strings.Contains(s, "purpose with or without fee"):
			licenses = append(licenses, "ISC")
		case strings.Contains(s, "cc0 1.0 universal"):
			licenses = append(licenses, "CC0-1.0")
		case strings.Contains(s, "sqlite is public domain"):
			licenses = append(licenses, "LicenseRef-SQLite-Public-Domain")
		case strings.Contains(s, "postgresql database management system") && strings.Contains(s, "permission to use, copy, modify, and distribute"):
			licenses = append(licenses, "PostgreSQL")
		default:
			if n == "README.MD" {
				return nil
			}
			return fmt.Errorf("unrecognized license file %s", path)
		}
		return nil
	})
	if err != nil {
		return "", err
	}
	if len(licenses) == 0 {
		return "", fmt.Errorf("no recognizable top-level license in %s", dir)
	}
	slices.Sort(licenses)
	licenses = slices.Compact(licenses)
	return strings.Join(licenses, " AND "), nil
}

func licenseFilename(name string) bool {
	n := strings.ToUpper(name)
	// Only code-license documents, not Go files named license.go, CI configs,
	// logo usage policies or separately licensed documentation/brand assets.
	return regexp.MustCompile(`^LICEN[CS]E$`).MatchString(n) || (strings.HasPrefix(n, "LICENSE-") && strings.HasSuffix(n, ".TXT")) || slices.Contains([]string{"LICENSE.TXT", "LICENSE.MD", "LICENSE.BSD", "LICENSE.MPL-2.0", "LICENSE-APACHE", "LICENSE-MIT", "LICENSE-SQLITE", "LICENSE-SQLITE_VEC", "LICENSE.POSTGRESQL", "COPYING", "COPYING.TXT", "COPYING.MD"}, n)
}

func writeSBOM(items []component, path string) error {
	packages := make([]map[string]any, 0, len(items))
	for i, c := range items {
		packages = append(packages, map[string]any{
			"name": c.Name, "versionInfo": c.Version, "SPDXID": fmt.Sprintf("SPDXRef-Package-%d", i),
			"downloadLocation": "NOASSERTION", "filesAnalyzed": false, "licenseConcluded": c.License,
			"licenseDeclared": c.License, "copyrightText": "NOASSERTION",
		})
	}
	doc := map[string]any{"spdxVersion": "SPDX-2.3", "dataLicense": "CC0-1.0", "SPDXID": "SPDXRef-DOCUMENT", "name": "halvo-source-dependencies", "documentNamespace": "https://spdx.halvo.invalid/source/" + time.Now().UTC().Format("20060102T150405.000000000"), "creationInfo": map[string]any{"created": time.Now().UTC().Format(time.RFC3339), "creators": []string{"Tool: halvo-licaudit"}}, "packages": packages}
	b, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return err
	}
	return writeFile(path, append(b, '\n'))
}
