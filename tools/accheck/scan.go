package main

import (
	"bufio"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/halvo/halvo/tools/internal/notes"
)

// TestDecl is one test the readers can report: a Go test or fuzz function,
// a Vitest, Playwright or node:test `test(`/`it(` call, or a bats `@test`.
type TestDecl struct {
	Kind string // "go", "js" or "bats"
	File string // repo-relative, slash-separated
	Line int    // the declaration's first line (Go: `func`; JS: `test`/`it`)
	// TitleLine is the line of the call that takes the title. It differs
	// from Line for a table over several lines (`it.each([ … ])("title")`),
	// and Vitest reports such a test there (JS only).
	TitleLine int
	End       int    // the last line of its body
	Name      string // Go function name, JS title when it is a literal, bats name
	Pkg       string // Go only: the package import path
	// Parent is the enclosing test of a subtest (Go t.Run, node:test t.test).
	Parent *TestDecl
	// Dynamic marks a Go subtest whose name is not a literal (Name ends in
	// "/*"): it counts only when every subtest of the parent passed.
	Dynamic bool
}

func (d *TestDecl) String() string {
	if d.Kind == "go" {
		return fmt.Sprintf("%s %s (%s:%d)", d.Pkg, d.Name, d.File, d.Line)
	}
	return fmt.Sprintf("%s:%d %q", d.File, d.Line, d.Name)
}

// Ref is one canonical reference `AC: SPEC-NNNN AC-NN` (SPEC-0015 D21).
type Ref struct {
	AC   ACID
	File string
	Line int
	// Test is the test the reference belongs to: it stands inside the
	// test's body or directly above its declaration with only comment
	// lines in between. Nil means the reference does not count.
	Test *TestDecl
	// TestFile reports whether File is a test file at all.
	TestFile bool
}

// Finding is a problem at a source position.
type Finding struct {
	File string
	Line int
	Msg  string
}

func (f Finding) String() string { return fmt.Sprintf("%s:%d: %s", f.File, f.Line, f.Msg) }

// Scan is everything the static pass found in the tree.
type Scan struct {
	Tests     []*TestDecl
	Refs      []Ref
	Malformed []Finding
	Problems  []string // files that could not be parsed
}

// comment is one `//` or `#` comment of a source file.
type comment struct {
	Line int
	Text string // after the marker, leading space trimmed
	Full bool   // the comment is the whole line
}

var (
	refRe = regexp.MustCompile(`^AC: (SPEC-\d{4}) (AC-\d+[a-z]?)(?:$|\s+(.*)$)`)
	// Trailing text must not hold another AC: one reference per comment.
	trailingIDRe = regexp.MustCompile(`SPEC-\d{4}|\bAC-\d`)
	// A line comment that starts like a reference, in any source file.
	looseRefRe = regexp.MustCompile(`^\s*(?://|#)\s*(AC:.*)$`)
	jsTestRe   = regexp.MustCompile(`\.(test|spec)\.(ts|tsx|mts|cts|js|mjs|cjs|jsx)$`)
)

// parseRef reads a comment's text. ok is false when the comment is no
// reference attempt at all (it does not start with "AC:"); err is set for a
// malformed attempt.
func parseRef(text string) (id ACID, ok bool, err error) {
	if !strings.HasPrefix(text, "AC:") {
		return ACID{}, false, nil
	}
	m := refRe.FindStringSubmatch(strings.TrimRight(text, " \t\r"))
	if m == nil {
		return ACID{}, true, fmt.Errorf("malformed AC reference %q: the only form is \"AC: SPEC-NNNN AC-NN\"", text)
	}
	if trailingIDRe.MatchString(m[3]) {
		return ACID{}, true, fmt.Errorf("malformed AC reference %q: one reference per comment line", text)
	}
	return ACID{Spec: m[1], ID: m[2]}, true, nil
}

// skipDir lists directories never scanned: dependencies, build output and
// testdata (fixtures, also this tool's own).
func skipDir(rel, name string) bool {
	if strings.HasPrefix(name, ".") {
		return true
	}
	switch name {
	case "node_modules", "testdata", "dist", "vendor", "artifacts", "test-results", "playwright-report", notes.DefaultDir:
		return true
	}
	return rel == "bin"
}

// scannedExt are the source files checked for misplaced references.
var scannedExt = map[string]bool{
	".go": true, ".ts": true, ".tsx": true, ".mts": true, ".cts": true,
	".js": true, ".mjs": true, ".cjs": true, ".jsx": true,
	".sh": true, ".bash": true, ".bats": true, ".yml": true, ".yaml": true,
}

// ScanTree walks root and collects test declarations and references.
func ScanTree(root string) (*Scan, error) {
	s := &Scan{}
	mods := newModules(root)
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if d.IsDir() {
			if rel != "." && skipDir(rel, d.Name()) {
				return filepath.SkipDir
			}
			return nil
		}
		if !d.Type().IsRegular() || !scannedExt[filepath.Ext(rel)] {
			return nil
		}
		data, err := os.ReadFile(path) //nolint:gosec // a file of the scanned tree
		if err != nil {
			return fmt.Errorf("read %s: %w", rel, err)
		}
		src := string(data)
		switch {
		case strings.HasSuffix(rel, "_test.go"):
			pkg, err := mods.importPath(filepath.Dir(path))
			if err != nil {
				s.Problems = append(s.Problems, fmt.Sprintf("%s: %v", rel, err))
				return nil
			}
			decls, comments, err := scanGo(rel, pkg, data)
			if err != nil {
				s.Problems = append(s.Problems, fmt.Sprintf("%s: %v", rel, err))
				return nil
			}
			s.addFile(rel, src, decls, comments, isSlashComment)
		case jsTestRe.MatchString(rel):
			decls, comments := scanJS(rel, src)
			s.addFile(rel, src, decls, comments, isSlashComment)
		case strings.HasSuffix(rel, ".bats"):
			decls, comments := scanBats(rel, src)
			s.addFile(rel, src, decls, comments, isHashComment)
		default:
			s.addLoose(rel, src)
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("scan %s: %w", root, err)
	}
	sort.SliceStable(s.Refs, func(i, j int) bool {
		if s.Refs[i].File != s.Refs[j].File {
			return s.Refs[i].File < s.Refs[j].File
		}
		return s.Refs[i].Line < s.Refs[j].Line
	})
	return s, nil
}

func isSlashComment(line string) bool {
	t := strings.TrimSpace(line)
	return strings.HasPrefix(t, "//") || strings.HasPrefix(t, "/*") || strings.HasPrefix(t, "*")
}

func isHashComment(line string) bool {
	return strings.HasPrefix(strings.TrimSpace(line), "#")
}

// addFile records a test file's declarations and attaches its references.
func (s *Scan) addFile(rel, src string, decls []*TestDecl, comments []comment, isComment func(string) bool) {
	s.Tests = append(s.Tests, decls...)
	lines := strings.Split(src, "\n")
	for _, c := range comments {
		id, ok, err := parseRef(c.Text)
		if !ok {
			continue
		}
		if err != nil {
			s.Malformed = append(s.Malformed, Finding{File: rel, Line: c.Line, Msg: err.Error()})
			continue
		}
		s.Refs = append(s.Refs, Ref{AC: id, File: rel, Line: c.Line, Test: attach(decls, c, lines, isComment), TestFile: true})
	}
}

// attach finds the test a comment belongs to (D21): the next test
// declaration when only comment lines stand in between, else the innermost
// test whose body holds it. The first check comes first because a
// comment directly above a declaration can never be in another test's body.
func attach(decls []*TestDecl, c comment, lines []string, isComment func(string) bool) *TestDecl {
	if c.Full {
		var next *TestDecl
		for _, d := range decls {
			if d.Line > c.Line && (next == nil || d.Line < next.Line) {
				next = d
			}
		}
		if next != nil && onlyComments(lines, c.Line+1, next.Line, isComment) {
			return next
		}
	}
	var in *TestDecl
	for _, d := range decls {
		if d.Line <= c.Line && c.Line <= d.End && (in == nil || d.Line >= in.Line) {
			in = d
		}
	}
	return in
}

// onlyComments reports whether lines [from, to) (1-based) are all comment lines.
func onlyComments(lines []string, from, to int, isComment func(string) bool) bool {
	for l := from; l < to; l++ {
		if l-1 >= len(lines) || !isComment(lines[l-1]) {
			return false
		}
	}
	return true
}

// addLoose checks a file that is not a test file: a reference there never
// counts, but it must still be well-formed and name a known AC.
func (s *Scan) addLoose(rel, src string) {
	sc := bufio.NewScanner(strings.NewReader(src))
	sc.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	for n := 1; sc.Scan(); n++ {
		m := looseRefRe.FindStringSubmatch(sc.Text())
		if m == nil {
			continue
		}
		id, _, err := parseRef(m[1])
		if err != nil {
			s.Malformed = append(s.Malformed, Finding{File: rel, Line: n, Msg: err.Error()})
			continue
		}
		s.Refs = append(s.Refs, Ref{AC: id, File: rel, Line: n})
	}
}

// modules maps a directory to the import path of its Go package through the
// nearest go.mod (the repository has more than one module, e.g.
// tools/release).
type modules struct {
	root  string
	cache map[string]string // dir with go.mod -> module path ("" none)
}

func newModules(root string) *modules {
	return &modules{root: root, cache: map[string]string{}}
}

func (m *modules) importPath(dir string) (string, error) {
	for d := dir; ; d = filepath.Dir(d) {
		mod, ok := m.cache[d]
		if !ok {
			mod = readModulePath(filepath.Join(d, "go.mod"))
			m.cache[d] = mod
		}
		if mod != "" {
			rel, err := filepath.Rel(d, dir)
			if err != nil {
				return "", err
			}
			if rel == "." {
				return mod, nil
			}
			return mod + "/" + filepath.ToSlash(rel), nil
		}
		if r, err := filepath.Rel(m.root, d); err != nil || r == "." || strings.HasPrefix(r, "..") {
			return "", fmt.Errorf("no go.mod above %s", dir)
		}
	}
}

func readModulePath(gomod string) string {
	data, err := os.ReadFile(gomod) //nolint:gosec // a go.mod of the scanned tree
	if err != nil {
		return ""
	}
	for _, line := range strings.Split(string(data), "\n") {
		if f := strings.Fields(line); len(f) == 2 && f[0] == "module" {
			return strings.Trim(f[1], `"`)
		}
	}
	return ""
}
