package main

import (
	"errors"
	"fmt"
	"strings"
)

// Release notes are public and live in the repository, one file per
// version (TASK-0516 AC-04). The external-review waiver and the vulnerability
// policy publish their statements there, so a release without them is not
// ready. release.yml refuses a tag without the same file.
const (
	releaseNotesDir = "docs/release/notes"
	// releaseNotesTemplateMarker is the first line of TEMPLATE.md; a copy
	// that still carries it has not been written yet.
	releaseNotesTemplateMarker = "<!-- release-notes-template:"
	releaseNotesSecurity       = "## Security"
)

// checkReleaseNotes requires docs/release/notes/<version>.md with the
// heading "# Halvo <version>", a non-empty "## Security" section and no
// template marker. version is already SemVer-validated (no path elements).
func checkReleaseNotes(root, version string) error {
	rel := releaseNotesDir + "/" + version + ".md"
	text, err := readFile(root, rel)
	if err != nil {
		return fmt.Errorf("release notes missing: %w (copy %s/TEMPLATE.md)", err, releaseNotesDir)
	}
	return validateReleaseNotes(rel, version, text)
}

// validateReleaseNotes checks the text of the notes file rel.
func validateReleaseNotes(rel, version, text string) error {
	if strings.Contains(text, releaseNotesTemplateMarker) {
		return fmt.Errorf("%s: still the template; replace every placeholder and remove the template comment", rel)
	}
	var lines []string
	for l := range strings.SplitSeq(strings.ReplaceAll(text, "\r\n", "\n"), "\n") {
		if l = strings.TrimSpace(l); l != "" {
			lines = append(lines, l)
		}
	}
	if len(lines) == 0 || lines[0] != "# Halvo "+version {
		return fmt.Errorf("%s: the first line must be %q", rel, "# Halvo "+version)
	}
	security := -1
	for i, l := range lines {
		if l == releaseNotesSecurity {
			security = i
			break
		}
	}
	if security < 0 || security+1 >= len(lines) || strings.HasPrefix(lines[security+1], "#") {
		return errors.New(rel + ": needs a non-empty \"" + releaseNotesSecurity + "\" section (external review status, how to report a vulnerability)")
	}
	return nil
}
