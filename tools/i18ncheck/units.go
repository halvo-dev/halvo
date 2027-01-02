package main

import (
	"bufio"
	"fmt"
	"go/scanner"
	"go/token"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// unitLiteralRE matches a byte unit used as a unit, binary (IEC: KiB, MiB,
// …) or decimal (SI: kB, MB, …): "5 MB", "10GiB", "%d MiB", "(kB, MB)".
// SPEC-0014 D40: only internal/shared/units and web/app/src/lib/format.ts
// produce unit strings, so both systems are refused elsewhere. Mbit/s
// (network bandwidth) and identifiers such as MBR, MiBPerSec or MB_LIMIT
// do not match (SPEC-0013 D17, D25(18)).
var unitLiteralRE = regexp.MustCompile(`(?:^|[^A-Za-z_]|%[0-9.]*[a-z])(kB|KB|MB|GB|TB|PB|EB|KiB|MiB|GiB|TiB|PiB|EiB)(?:$|[^A-Za-z0-9_])`)

// allowEntry is one line of the allowlist: every literal in files matching
// Glob (Text empty), or exactly the literal Text in them.
type allowEntry struct {
	Glob, Text string
	Line       int
	used       bool
}

// readAllowlist reads "glob" or "glob: exact literal" lines; # starts a
// comment line. Globs are slash paths relative to the root; "**" matches
// any number of path segments and "*" alone matches every file.
func readAllowlist(p string) ([]*allowEntry, error) {
	f, err := os.Open(p) //nolint:gosec // the allowlist of the repository
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	var out []*allowEntry
	sc := bufio.NewScanner(f)
	n := 0
	for sc.Scan() {
		n++
		line := strings.TrimRight(sc.Text(), " \t\r")
		if strings.TrimSpace(line) == "" || strings.HasPrefix(strings.TrimSpace(line), "#") {
			continue
		}
		glob, text, _ := strings.Cut(line, ": ")
		if glob == "" {
			return nil, fmt.Errorf("%s:%d: empty glob", p, n)
		}
		out = append(out, &allowEntry{Glob: glob, Text: text, Line: n})
	}
	return out, sc.Err()
}

// globMatch matches a slash path against a glob with "**" segments.
func globMatch(glob, name string) bool {
	if glob == "*" {
		return true
	}
	return matchSegments(strings.Split(glob, "/"), strings.Split(name, "/"))
}

func matchSegments(g, n []string) bool {
	for len(g) > 0 {
		if g[0] == "**" {
			for i := 0; i <= len(n); i++ {
				if matchSegments(g[1:], n[i:]) {
					return true
				}
			}
			return false
		}
		if len(n) == 0 {
			return false
		}
		if ok, err := path.Match(g[0], n[0]); err != nil || !ok {
			return false
		}
		g, n = g[1:], n[1:]
	}
	return len(n) == 0
}

// allowed reports whether a literal in file is allowlisted and marks the
// entry as used.
func (r *run) allowed(file, text string) bool {
	for _, e := range r.allow {
		if globMatch(e.Glob, file) && (e.Text == "" || e.Text == text) {
			e.used = true
			return true
		}
	}
	return false
}

// namesSameUnits reports whether the English text is allowlisted and its
// translation names the same units. So a choice that names the units needs one
// entry, not one for every machine-translated locale.
func (r *run) namesSameUnits(file, english, translation string) bool {
	units := unitsOf(english)
	return len(units) > 0 && slices.Equal(units, unitsOf(translation)) && r.allowed(file, english)
}

// unitsOf lists the units in text, sorted.
func unitsOf(text string) []string {
	var units []string
	for len(text) > 0 {
		m := unitLiteralRE.FindStringSubmatchIndex(text)
		if m == nil {
			break
		}
		units = append(units, text[m[2]:m[3]])
		// The character after a unit can be the one before the next.
		text = text[m[3]:]
	}
	slices.Sort(units)
	return units
}

// unitLiteral reports a unit in text unless it is allowlisted.
func (r *run) unitLiteral(file string, line int, text, what string) {
	if !unitLiteralRE.MatchString(text) || r.allowed(file, text) {
		return
	}
	m := unitLiteralRE.FindStringSubmatch(text)
	r.add("units", file, line, "unit %q in %s %q: sizes come from internal/shared/units or web/app/src/lib/format.ts (app.units, SPEC-0014 D40), or allowlist it in %s", m[1], what, clip(text), r.cfg.Allowlist)
}

func clip(s string) string {
	if len(s) > 120 {
		return s[:117] + "..."
	}
	return s
}

// checkUnits refuses hard-coded unit literals in the catalogs, the mail
// templates, the string literals of Go and TypeScript sources and JSX text
// (SPEC-0013 D17, D25(18); SPEC-0014 D40).
func (r *run) checkUnits() {
	for _, loc := range slices.Concat(r.cfg.Locales, r.cfg.Community) {
		c := r.catalogs[loc]
		if c == nil {
			continue
		}
		file := r.rel(c.Path)
		for _, key := range c.Order {
			e := c.Entries[key]
			r.unitLiteral(file, e.Line, e.ID, "catalog text")
			if e.Str != e.ID && (!slices.Contains(r.cfg.Community, loc) || !r.namesSameUnits(file, e.ID, e.Str)) {
				r.unitLiteral(file, e.Line, e.Str, "catalog text")
			}
		}
	}
	templates, err := filepath.Glob(filepath.Join(r.path(r.cfg.MailTemplates), "*", "*.tmpl"))
	if err != nil || len(templates) == 0 {
		r.add("units", r.cfg.MailTemplates, 0, "cannot find the mail templates: %v", err)
	}
	for _, p := range templates {
		data, err := os.ReadFile(p) //nolint:gosec // a template of the repository
		if err != nil {
			r.add("units", r.rel(p), 0, "%v", err)
			continue
		}
		for i, line := range strings.Split(string(data), "\n") {
			r.unitLiteral(r.rel(p), i+1, line, "mail template line")
		}
	}
	for _, root := range r.cfg.GoRoots {
		r.walk(root, func(rel string) bool {
			return strings.HasSuffix(rel, ".go") && !strings.HasSuffix(rel, "_test.go")
		}, r.goLiterals)
	}
	for _, root := range r.cfg.TSRoots {
		r.walk(root, func(rel string) bool {
			if (!strings.HasSuffix(rel, ".ts") && !strings.HasSuffix(rel, ".tsx")) || strings.HasSuffix(rel, ".d.ts") {
				return false
			}
			base := path.Base(rel)
			return !strings.Contains(base, ".test.") && !strings.Contains(base, ".spec.") && base != "routeTree.gen.ts"
		}, r.tsFileLiterals)
	}
	for _, e := range r.allow {
		// A whole-file entry (a unit producer) may match nothing; an exact
		// literal that no longer exists is stale.
		if !e.used && e.Text != "" {
			r.add("units", r.cfg.Allowlist, e.Line, "allowlist entry %q matches nothing; remove it", e.Glob+textSuffix(e.Text))
		}
	}
}

func textSuffix(t string) string {
	if t == "" {
		return ""
	}
	return ": " + t
}

// skipDirs are never scanned: generated code, fixtures, dependencies and
// the SPA's test and mock data.
var skipDirs = map[string]bool{"testdata": true, "node_modules": true, "vendor": true, "dist": true, "mocks": true, "test": true, "e2e": true}

func (r *run) walk(root string, want func(rel string) bool, fn func(rel string, data []byte)) {
	base := r.path(root)
	err := filepath.WalkDir(base, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if p != base && (skipDirs[d.Name()] || strings.HasPrefix(d.Name(), ".")) {
				return filepath.SkipDir
			}
			return nil
		}
		rel := r.rel(p)
		if !want(rel) {
			return nil
		}
		data, err := os.ReadFile(p) //nolint:gosec // a source file of the repository
		if err != nil {
			return err
		}
		fn(rel, data)
		return nil
	})
	if err != nil {
		r.add("units", root, 0, "cannot scan: %v", err)
	}
}

// generatedFile is the standard marker of generated Go code.
var generatedFile = regexp.MustCompile(`(?m)^// Code generated .* DO NOT EDIT\.$`)

// goLiterals checks the string literals of one Go file; identifiers and
// numeric constants (MB = 1 << 20) are not literals and pass.
func (r *run) goLiterals(rel string, data []byte) {
	if generatedFile.Match(data) {
		return
	}
	fset := token.NewFileSet()
	file := fset.AddFile(rel, -1, len(data))
	var s scanner.Scanner
	s.Init(file, data, nil, 0)
	for {
		pos, tok, lit := s.Scan()
		if tok == token.EOF {
			return
		}
		if tok != token.STRING {
			continue
		}
		text, err := strconv.Unquote(lit)
		if err != nil {
			text = lit
		}
		r.unitLiteral(rel, fset.Position(pos).Line, text, "Go string literal")
	}
}

func (r *run) tsFileLiterals(rel string, data []byte) {
	for _, l := range tsLiterals(string(data), strings.HasSuffix(rel, ".tsx")) {
		r.unitLiteral(rel, l.Line, l.Text, "TypeScript string literal or JSX text")
	}
}
