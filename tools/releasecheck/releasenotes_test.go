package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// docs/release/notes/<version>.md is required, must be written (not the
// template) and must carry the version heading and a Security section.
//
// Task: TASK-0516 AC-04
func TestReleaseNotesRequired(t *testing.T) {
	const good = "# Halvo 1.0.0-rc.1\n\nIntro.\n\n## Security\n\nWaiver text.\n"
	for _, tc := range []struct {
		name, text, want string
	}{
		{"missing", "", "release notes missing"},
		{"template copy", "<!-- release-notes-template: copy me -->\n" + good, "still the template"},
		{"other version", strings.Replace(good, "1.0.0-rc.1", "1.0.0-rc.2", 1), `the first line must be "# Halvo 1.0.0-rc.1"`},
		{"heading not first", "Intro.\n" + good, "the first line must be"},
		{"no security section", "# Halvo 1.0.0-rc.1\n\nIntro.\n", `non-empty "## Security" section`},
		{"empty security section", "# Halvo 1.0.0-rc.1\n\n## Security\n\n## Known issues\n\nNone.\n", `non-empty "## Security" section`},
		{"security section last and empty", "# Halvo 1.0.0-rc.1\n\n## Security\n", `non-empty "## Security" section`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			path := filepath.Join(f.c.root, "docs/release/notes/1.0.0-rc.1.md")
			if tc.text == "" {
				if err := os.Remove(path); err != nil {
					t.Fatal(err)
				}
			} else {
				f.write("docs/release/notes/1.0.0-rc.1.md", tc.text)
			}
			rows := evaluate(f.c, f.run)
			if got := strings.Join(rows[8].problems, "\n"); !strings.Contains(got, tc.want) {
				t.Fatalf("criterion 9 problems %q, want %q", got, tc.want)
			}
			var b bytes.Buffer
			if code := printReport(&b, rows); code != 1 {
				t.Fatalf("exit %d: %s", code, b.String())
			}
		})
	}
	f := newFixture(t)
	f.write("docs/release/notes/1.0.0-rc.1.md", strings.ReplaceAll(good, "\n", "\r\n"))
	if err := checkReleaseNotes(f.c.root, "1.0.0-rc.1"); err != nil {
		t.Fatalf("CRLF notes refused: %v", err)
	}
}

// The repository template is what the check recognises as unwritten, and
// it carries the sections the check requires.
//
// Task: TASK-0516 AC-04
func TestRepositoryReleaseNotesTemplate(t *testing.T) {
	b, err := os.ReadFile("../../docs/release/notes/TEMPLATE.md")
	if err != nil {
		t.Fatal(err)
	}
	text := string(b)
	if !strings.HasPrefix(text, releaseNotesTemplateMarker) {
		t.Fatalf("TEMPLATE.md must start with %q", releaseNotesTemplateMarker)
	}
	for _, want := range []string{"\n# Halvo <version>\n", "\n" + releaseNotesSecurity + "\n"} {
		if !strings.Contains(text, want) {
			t.Errorf("TEMPLATE.md lacks %q", want)
		}
	}
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, releaseNotesDir), 0o700); err != nil {
		t.Fatal(err)
	}
	copied := strings.ReplaceAll(text, "<version>", "1.0.0")
	if err := os.WriteFile(filepath.Join(root, releaseNotesDir, "1.0.0.md"), []byte(copied), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := checkReleaseNotes(root, "1.0.0"); err == nil || !strings.Contains(err.Error(), "still the template") {
		t.Fatalf("an unedited template copy passed: %v", err)
	}
}
