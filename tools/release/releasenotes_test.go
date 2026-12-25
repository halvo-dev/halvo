package main

import (
	"bytes"
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

const notesVersion = "1.0.0-rc.1"

type notesCase struct{ name, text, want string }

// sharedNotesCases reads testdata/release-notes/cases.tsv; tools/releasecheck
// runs the same files, so both validators must agree on every case.
func sharedNotesCases(t *testing.T) []notesCase {
	t.Helper()
	dir, err := os.OpenRoot(filepath.Join("testdata", "release-notes"))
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
// (TASK-0516 review finding 2); tools/releasecheck builds the same cases.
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
// (accepted) and one byte more (refused); tools/releasecheck builds the same cases.
func sizeNotesCases(written string) []notesCase {
	at := written + strings.Repeat("x", maxReleaseNotesBytes-len(written)-1) + "\n"
	return []notesCase{
		{"exactly the size limit", at, ""},
		{"one byte over the size limit", at + "x", "larger than 102400 bytes"},
	}
}

func readTemplate(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(repoRoot, "docs", "release", "notes", "TEMPLATE.md"))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func checkNotesCase(t *testing.T, tc notesCase, err error) {
	t.Helper()
	switch {
	case tc.want == "" && err != nil:
		t.Fatalf("written notes refused: %v", err)
	case tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)):
		t.Fatalf("error %v, want %q", err, tc.want)
	}
}

// The validator refuses template, partly edited, wrong-version and
// Security-less notes and accepts written ones.
//
// Task: TASK-0516 AC-04
func TestValidateReleaseNotes(t *testing.T) {
	t.Parallel()
	template := readTemplate(t)
	cases := append(sharedNotesCases(t), templateNotesCases(template)...)
	cases = append(cases, notesCase{"written, CRLF", strings.ReplaceAll(cases[0].text, "\n", "\r\n"), ""})
	cases = append(cases, sizeNotesCases(cases[0].text)...)
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			checkNotesCase(t, tc, validateReleaseNotes("notes.md", notesVersion, tc.text, template))
		})
	}
	if err := validateReleaseNotes("notes.md", notesVersion, cases[0].text, "# no comment\n"); err == nil {
		t.Fatal("a template without its comment was accepted")
	}
}

// writeNotesTree lays out root/docs/release/notes with the real template
// and, unless text is "-", the notes of notesVersion.
func writeNotesTree(t *testing.T, text string) string {
	t.Helper()
	root := t.TempDir()
	dir := filepath.Join(root, "docs", "release", "notes")
	if err := os.MkdirAll(dir, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "TEMPLATE.md"), []byte(readTemplate(t)), 0o600); err != nil {
		t.Fatal(err)
	}
	if text != "-" {
		if err := os.WriteFile(filepath.Join(dir, notesVersion+".md"), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

// release.yml's build job runs exactly `release notes`, before the build;
// publish-channel passes the same file. The static check refuses each
// weakening.
//
// Task: TASK-0516 AC-04
func TestWorkflowRequiresReleaseNotes(t *testing.T) {
	t.Parallel()
	wf := readWorkflow(t)
	replace := func(old, new string) string {
		t.Helper()
		if !strings.Contains(wf, old) {
			t.Fatalf("release.yml lacks %q", old)
		}
		return strings.Replace(wf, old, new, 1)
	}
	for name, tc := range map[string]struct{ wf, want string }{
		"step removed":      {replace("      - name: Require the release notes\n", "      - name: Release notes\n"), `job build has no "Require the release notes" step`},
		"other command":     {replace(releaseNotesStepRun, `test -s "docs/release/notes/$VERSION.md"`), "must run exactly " + releaseNotesStepRun},
		"gate made lenient": {replace(releaseNotesStepRun, releaseNotesStepRun+" || true"), "must run exactly"},
		"build before notes": {replace("      - name: Require the release notes\n", "      - run: task release:build VERSION=\"$VERSION\" IMAGES=false\n      - name: Require the release notes\n"),
			`runs release:build before the "Require the release notes" step`},
		"published without notes": {replace(" \\\n            "+releaseNotesPublish, ""), "publish-channel must pass " + releaseNotesPublish},
		"other notes published":   {replace(releaseNotesPublish, `-notes "CHANGELOG.md"`), "publish-channel must pass"},
	} {
		t.Run(name, func(t *testing.T) {
			p := strings.Join(checkWorkflow([]byte(tc.wf)), "\n")
			if !strings.Contains(p, tc.want) {
				t.Fatalf("problems %q, want %q", p, tc.want)
			}
		})
	}
}

// The build-job step, run as release.yml runs it (its arguments taken from
// the workflow), accepts written notes and refuses the negative cases.
//
// Task: TASK-0516 AC-04
func TestReleaseNotesStep(t *testing.T) {
	t.Parallel()
	var wf workflowDoc
	if err := yaml.Unmarshal([]byte(readWorkflow(t)), &wf); err != nil {
		t.Fatal(err)
	}
	steps := wf.Jobs["build"].Steps
	i := slices.IndexFunc(steps, func(s workflowStep) bool { return s.Name == releaseNotesStepName })
	if i < 0 {
		t.Fatal("no release-notes step")
	}
	fields := strings.Fields(steps[i].Run)
	const prefix = "go -C tools/release run . notes"
	if len(fields) < 6 || strings.Join(fields[:6], " ") != prefix {
		t.Fatalf("step %q does not run %q", steps[i].Run, prefix)
	}
	cases := append(sharedNotesCases(t), templateNotesCases(readTemplate(t))...)
	cases = append(cases, notesCase{"missing", "-", "release notes missing"})
	cases = append(cases, sizeNotesCases(cases[0].text)...)
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root := writeNotesTree(t, tc.text)
			args := slices.Clone(fields[6:])
			for j, a := range args {
				switch a {
				case `"$VERSION"`:
					args[j] = notesVersion
				case "../..":
					args[j] = root
				}
			}
			checkNotesCase(t, tc, runNotes(args, &bytes.Buffer{}))
		})
	}
}

// publish-channel publishes the validated notes file as the body of the
// release in the same edit that undrafts it, and refuses to run without
// written notes before any gh call.
//
// Task: TASK-0516 AC-04
func TestPublishChannelPublishesNotes(t *testing.T) {
	t.Parallel()
	g := &ghPublication{repo: "halvo-dev/halvo", version: "1.0.0", target: "commit", channelsExist: true, notes: "/abs/docs/release/notes/1.0.0.md"}
	var edit []string
	g.run = func(_ context.Context, args ...string) ([]byte, error) {
		if args[1] == "list" {
			return []byte(`[]`), nil
		}
		edit = args
		return nil, nil
	}
	if err := g.MakePublic(t.Context()); err != nil {
		t.Fatal(err)
	}
	i := slices.Index(edit, "--notes-file")
	if i < 0 || i+1 >= len(edit) || edit[i+1] != g.notes || !slices.Contains(edit, "--draft=false") {
		t.Fatalf("undraft edit %q does not publish the notes file", edit)
	}
	if slices.Contains(edit, "--notes") {
		t.Fatalf("undraft edit %q sets an inline body", edit)
	}
	g.notes = ""
	edits := 0
	g.run = func(_ context.Context, args ...string) ([]byte, error) {
		if args[1] == "list" {
			return []byte(`[]`), nil
		}
		edits++
		return nil, nil
	}
	if err := g.MakePublic(t.Context()); err == nil || edits != 0 {
		t.Fatalf("published without notes: %v (edits %d)", err, edits)
	}

	written := sharedNotesCases(t)[0].text
	for _, tc := range []struct{ name, text, want string }{
		{"no -notes flag", "", "-notes docs/release/notes/<version>.md is required"},
		{"template copy", readTemplate(t), "still the template"},
		{"partly edited template", templateNotesCases(readTemplate(t))[3].text, "still contains template placeholders"},
		// No -repo: valid notes pass the notes check and stop at the next
		// one, still before any gh call.
		{"written", written, "-repo owner/name is required"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			args := []string{"-version", notesVersion}
			if tc.text != "" {
				root := writeNotesTree(t, tc.text)
				args = append(args, "-notes", filepath.Join(root, "docs", "release", "notes", notesVersion+".md"))
			}
			err := runPublishChannel(t.Context(), args, &bytes.Buffer{})
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error %v, want %q", err, tc.want)
			}
		})
	}
	err := runPublishChannel(t.Context(), []string{"-version", notesVersion, "-notes", "notes/1.0.0.md"}, &bytes.Buffer{})
	if err == nil || !strings.Contains(err.Error(), "is not named 1.0.0-rc.1.md") {
		t.Fatalf("notes of another version accepted: %v", err)
	}
}

// The release page is not in docs/release/notes, so the published body needs
// absolute links to the files of the tag.
func TestReleaseBodyLinks(t *testing.T) {
	const blob = "https://github.com/halvo-dev/halvo/blob/v1.0.0-rc.1/"
	for _, tc := range []struct{ name, in, want string }{
		{"up two levels", "[p](../../parity/list.md)", "[p](" + blob + "docs/parity/list.md)"},
		{"sibling folder with fragment", "[k](../keys.md#rotate)", "[k](" + blob + "docs/release/keys.md#rotate)"},
		{"repository root", "[s](../../../SECURITY.md).", "[s](" + blob + "SECURITY.md)."},
		{"root-relative", "[s](/SECURITY.md)", "[s](" + blob + "SECURITY.md)"},
		{"own heading", "[s](#security)", "[s](" + blob + "docs/release/notes/1.0.0-rc.1.md#security)"},
		{"title and image", `![i](../a.png "A")`, `![i](` + blob + `docs/release/a.png "A")`},
		{"reference definition", "[x][k]\n\n[k]: ../keys.md\n", "[x][k]\n\n[k]: " + blob + "docs/release/keys.md\n"},
		{"absolute stays", "[a](https://halvo.dev/x) [m](mailto:a@example.com)", "[a](https://halvo.dev/x) [m](mailto:a@example.com)"},
		{"plain text stays", "see docs/release (../x) [y]", "see docs/release (../x) [y]"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := releaseBody(tc.in, "halvo-dev/halvo", notesVersion)
			if err != nil || got != tc.want {
				t.Fatalf("got %q (%v), want %q", got, err, tc.want)
			}
		})
	}
	for _, in := range []string{"[o](../../../../other/README.md)", "[r](../../..)"} {
		if got, err := releaseBody(in, "halvo-dev/halvo", notesVersion); err == nil {
			t.Errorf("%s accepted: %q", in, got)
		}
	}
	if _, err := releaseBody(strings.Repeat("a", maxReleaseBody+1), "halvo-dev/halvo", notesVersion); err == nil {
		t.Error("a body above the GitHub limit was accepted")
	}
}

// Every relative link of the committed notes and of the template names a file
// of the repository, so the published links work.
func TestCommittedNotesLinksExist(t *testing.T) {
	root, err := os.OpenRoot(repoRoot)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }()
	files, err := fs.Glob(root.FS(), releaseNotesDir+"/*.md")
	if err != nil || len(files) < 2 {
		t.Fatalf("notes: %v (%d files)", err, len(files))
	}
	const base = "https://github.com/o/r/blob/v1.0.0/"
	for _, f := range files {
		text, err := root.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		body, err := releaseBody(string(text), "o/r", "1.0.0")
		if err != nil {
			t.Fatalf("%s: %v", f, err)
		}
		for _, m := range releaseNotesLink.FindAllStringSubmatch(body, -1) {
			file, ok := strings.CutPrefix(m[2], base)
			if !ok {
				continue
			}
			file, _, _ = strings.Cut(file, "#")
			if _, err := root.Stat(file); err != nil {
				t.Errorf("%s links to a missing file: %v", f, err)
			}
		}
	}
}
