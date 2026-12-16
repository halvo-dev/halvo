package main

import (
	"bytes"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

const notesVersion = "1.0.0-rc.1"

type notesCase struct{ name, text, want string }

func releaseNotesTemplate(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile("../../docs/release/notes/TEMPLATE.md")
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// sharedNotesCases reads tools/release/testdata/release-notes/cases.tsv,
// the fixtures tools/release's validator runs too, so both agree.
func sharedNotesCases(t *testing.T) []notesCase {
	t.Helper()
	dir, err := os.OpenRoot(filepath.Join("..", "release", "testdata", "release-notes"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = dir.Close() }()
	table, err := dir.ReadFile("cases.tsv")
	if err != nil {
		t.Fatal(err)
	}
	var cases []notesCase
	for line := range strings.SplitSeq(strings.TrimSpace(string(table)), "\n") {
		file, want, ok := strings.Cut(line, "\t")
		if !ok {
			t.Fatalf("cases.tsv: malformed line %q", line)
		}
		text, err := dir.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		cases = append(cases, notesCase{file, string(text), strings.TrimPrefix(want, "ok")})
	}
	return cases
}

// templateNotesCases derives partly edited copies from the real template
// (TASK-0516 review finding 2), the same cases as in tools/release.
func templateNotesCases(template string) []notesCase {
	_, body, _ := strings.Cut(template, "\n")
	versioned := strings.ReplaceAll(body, "<version>", notesVersion)
	intro := releaseNotesPlaceholder.FindString(strings.SplitN(versioned, "\n## ", 2)[0])
	withIntro := strings.Replace(versioned, intro, "The first release candidate.", 1)
	allButSecurity := withIntro
	for _, p := range releaseNotesPlaceholder.FindAllString(withIntro, -1) {
		if !strings.HasPrefix(p, "<External review status") {
			allButSecurity = strings.Replace(allButSecurity, p, "Written.", 1)
		}
	}
	return []notesCase{
		{"template copy", template, "still the template"},
		{"template without comment, heading set", strings.Replace(body, "# Halvo <version>", "# Halvo "+notesVersion, 1), "equals the template"},
		{"template without comment, CRLF", strings.ReplaceAll(versioned, "\n", "\r\n"), "equals the template"},
		{"intro written, other placeholders left", withIntro, "still contains template placeholders: <user- or admin-visible change>"},
		{"only the Security placeholder left", allButSecurity, "still contains template placeholders: <External review status"},
	}
}

// sizeNotesCases pads written notes to exactly maxReleaseNotesBytes
// (accepted) and one byte more (refused); tools/release builds the same cases.
func sizeNotesCases(written string) []notesCase {
	at := written + strings.Repeat("x", maxReleaseNotesBytes-len(written)-1) + "\n"
	return []notesCase{
		{"exactly the size limit", at, ""},
		{"one byte over the size limit", at + "x", "larger than 102400 bytes"},
	}
}

// docs/release/notes/<version>.md is required and must be written from the
// template: no template comment or placeholder left, not the template
// itself, the version heading first and a non-empty Security section. Each
// refusal fails criterion 9.
//
// Task: TASK-0516 AC-04
func TestReleaseNotesRequired(t *testing.T) {
	cases := append(sharedNotesCases(t), templateNotesCases(releaseNotesTemplate(t))...)
	cases = append(cases,
		notesCase{"missing", "", "release notes missing"},
		notesCase{"written, CRLF", strings.ReplaceAll(cases[0].text, "\n", "\r\n"), ""})
	cases = append(cases, sizeNotesCases(cases[0].text)...)
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			if tc.text == "" {
				if err := os.Remove(filepath.Join(f.c.root, "docs/release/notes/1.0.0-rc.1.md")); err != nil {
					t.Fatal(err)
				}
			} else {
				f.write("docs/release/notes/1.0.0-rc.1.md", tc.text)
			}
			rows := evaluate(f.c, f.run)
			got := strings.Join(rows[8].problems, "\n")
			var b bytes.Buffer
			code := printReport(&b, rows)
			if tc.want == "" {
				if got != "" || code != 0 {
					t.Fatalf("written notes refused (exit %d): %s", code, b.String())
				}
				return
			}
			if !strings.Contains(got, tc.want) || code != 1 {
				t.Fatalf("criterion 9 problems %q (exit %d), want %q", got, code, tc.want)
			}
		})
	}
}

// Without the template the notes cannot be judged, so criterion 9 fails.
//
// Task: TASK-0516 AC-04
func TestReleaseNotesNeedTemplate(t *testing.T) {
	f := newFixture(t)
	if err := os.Remove(filepath.Join(f.c.root, "docs/release/notes/TEMPLATE.md")); err != nil {
		t.Fatal(err)
	}
	if err := checkReleaseNotes(f.c.root, notesVersion); err == nil || !strings.Contains(err.Error(), "release notes template missing") {
		t.Fatalf("missing template: %v", err)
	}
	if err := validateReleaseNotes("n.md", notesVersion, sharedNotesCases(t)[0].text, "# no comment\n"); err == nil {
		t.Fatal("a template without its comment was accepted")
	}
}

// tools/release (its own module) carries the same validator for the
// release.yml gate and publish-channel; the two copies must not drift.
//
// Task: TASK-0516 AC-04
func TestReleaseNotesValidatorCopiesMatch(t *testing.T) {
	const from = "// validateReleaseNotes checks"
	tools, err := os.OpenRoot("..")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tools.Close() }()
	tail := func(path string) string {
		t.Helper()
		b, err := tools.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		_, rest, ok := strings.Cut(string(b), from)
		if !ok {
			t.Fatalf("%s has no %q", path, from)
		}
		return rest
	}
	if tail("releasecheck/releasenotes.go") != tail("release/releasenotes.go") {
		t.Fatal("validateReleaseNotes differs between tools/releasecheck and tools/release; keep both copies identical")
	}
	// Both modules enforce the same size limit (the GitHub release body).
	limit := regexp.MustCompile(`(?m)^\s*maxReleaseNotesBytes\s*=\s*(.+)$`)
	decl := func(path string) string {
		t.Helper()
		b, err := tools.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		m := limit.FindAllStringSubmatch(string(b), -1)
		if len(m) != 1 {
			t.Fatalf("%s: want one maxReleaseNotesBytes declaration, found %d", path, len(m))
		}
		return strings.TrimSpace(m[0][1])
	}
	if a, b := decl("releasecheck/releasenotes.go"), decl("release/releasenotes.go"); a != b {
		t.Fatalf("maxReleaseNotesBytes differs: releasecheck %s, release %s", a, b)
	}
	if maxReleaseNotesBytes != 100<<10 {
		t.Fatalf("maxReleaseNotesBytes = %d, want 100 KiB", maxReleaseNotesBytes)
	}
}
