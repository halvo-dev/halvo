package main

import (
	"fmt"
	"io"
	"os"
	"regexp"
	"slices"
	"strings"
)

// Release notes are public and live in the repository, one file per
// version (TASK-0516 AC-04). The external-review waiver and the vulnerability
// policy publish their statements there, so a release without them is not
// ready. release.yml refuses a tag without the same file (`tools/release
// notes`) and publish-channel publishes it as the release body.
//
// validateReleaseNotes is kept identical to tools/release/releasenotes.go
// (a separate module); both run the shared fixtures in
// tools/release/testdata/release-notes.
const (
	releaseNotesDir = "docs/release/notes"
	// releaseNotesTemplateMarker opens the first line of TEMPLATE.md; a copy
	// that still carries it has not been written yet.
	releaseNotesTemplateMarker = "<!-- release-notes-template:"
	releaseNotesSecurity       = "## Security"
	// maxReleaseNotesBytes stays below GitHub's release body limit.
	maxReleaseNotesBytes = 100 << 10
)

// releaseNotesPlaceholder matches a template placeholder such as <version>
// or <One paragraph: …>.
var releaseNotesPlaceholder = regexp.MustCompile(`<[^<>\n]+>`)

// checkReleaseNotes requires docs/release/notes/<version>.md, written from
// docs/release/notes/TEMPLATE.md. version is already SemVer-validated (no
// path elements).
func checkReleaseNotes(root, version string) error {
	rel := releaseNotesDir + "/" + version + ".md"
	text, err := readReleaseNotesFile(root, rel)
	if err != nil {
		return fmt.Errorf("release notes missing: %w (copy %s/TEMPLATE.md)", err, releaseNotesDir)
	}
	template, err := readFile(root, releaseNotesDir+"/TEMPLATE.md")
	if err != nil {
		return fmt.Errorf("release notes template missing: %w", err)
	}
	return validateReleaseNotes(rel, version, text, template)
}

// readReleaseNotesFile reads at most one byte more than maxReleaseNotesBytes,
// so validateReleaseNotes refuses an oversized file with its own message.
func readReleaseNotesFile(root, rel string) (string, error) {
	f, err := os.OpenInRoot(root, rel)
	if err != nil {
		return "", fmt.Errorf("%s: %w", rel, err)
	}
	defer func() { _ = f.Close() }()
	b, err := io.ReadAll(io.LimitReader(f, maxReleaseNotesBytes+1))
	if err != nil {
		return "", fmt.Errorf("%s: %w", rel, err)
	}
	return string(b), nil
}

// validateReleaseNotes checks the notes text of file name against the
// template text: at most maxReleaseNotesBytes, no template comment, not the template itself, none of the
// template's placeholders left, the heading "# Halvo <version>" first and a
// non-empty "## Security" section.
func validateReleaseNotes(name, version, text, template string) error {
	if len(text) > maxReleaseNotesBytes {
		return fmt.Errorf("%s: larger than %d bytes (the GitHub release body limit)", name, maxReleaseNotesBytes)
	}
	text = strings.ReplaceAll(text, "\r\n", "\n")
	template = strings.ReplaceAll(template, "\r\n", "\n")
	if strings.Contains(text, releaseNotesTemplateMarker) {
		return fmt.Errorf("%s: still the template; replace every placeholder and remove the template comment", name)
	}
	first, body, _ := strings.Cut(template, "\n")
	if !strings.HasPrefix(first, releaseNotesTemplateMarker) {
		return fmt.Errorf("%s: TEMPLATE.md must start with the template comment", name)
	}
	lines := nonEmptyLines(text)
	if slices.Equal(lines, nonEmptyLines(strings.ReplaceAll(body, "<version>", version))) {
		return fmt.Errorf("%s: equals the template; write the release notes", name)
	}
	var left []string
	for _, p := range releaseNotesPlaceholder.FindAllString(body, -1) {
		if strings.Contains(text, p) && !slices.Contains(left, p) {
			left = append(left, p)
		}
	}
	if len(left) > 0 {
		for i, p := range left {
			if r := []rune(p); len(r) > 40 {
				left[i] = string(r[:39]) + "…"
			}
		}
		return fmt.Errorf("%s: still contains template placeholders: %s", name, strings.Join(left, ", "))
	}
	if len(lines) == 0 || lines[0] != "# Halvo "+version {
		return fmt.Errorf("%s: the first line must be %q", name, "# Halvo "+version)
	}
	security := slices.Index(lines, releaseNotesSecurity)
	if security < 0 || security+1 >= len(lines) || strings.HasPrefix(lines[security+1], "#") {
		return fmt.Errorf("%s: needs a non-empty %q section (external review status, how to report a vulnerability)", name, releaseNotesSecurity)
	}
	return nil
}

func nonEmptyLines(text string) []string {
	var lines []string
	for l := range strings.SplitSeq(text, "\n") {
		if l = strings.TrimSpace(l); l != "" {
			lines = append(lines, l)
		}
	}
	return lines
}
