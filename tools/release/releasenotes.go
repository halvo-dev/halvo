package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// Release notes are public and live in the repository, one file per
// version (TASK-0516 AC-04). The build job of release.yml refuses a tag
// without written notes (`release notes`), publish-channel publishes the
// same file as the body of the GitHub release, and task release:check
// applies the same rule.
//
// validateReleaseNotes is kept identical to tools/releasecheck/
// releasenotes.go (a separate module); both run the shared fixtures in
// testdata/release-notes.
const (
	releaseNotesDir = "docs/release/notes"
	// releaseNotesTemplateMarker opens the first line of TEMPLATE.md; a copy
	// that still carries it has not been written yet.
	releaseNotesTemplateMarker = "<!-- release-notes-template:"
	releaseNotesSecurity       = "## Security"
	// maxReleaseNotesBytes stays below GitHub's release body limit.
	maxReleaseNotesBytes = 100 << 10
	// maxReleaseBody is GitHub's limit for a release body, in characters.
	maxReleaseBody = 125000
)

// releaseNotesPlaceholder matches a template placeholder such as <version>
// or <One paragraph: …>.
var releaseNotesPlaceholder = regexp.MustCompile(`<[^<>\n]+>`)

// releaseNotesLink matches the target of an inline link or image and of a
// link reference definition.
var releaseNotesLink = regexp.MustCompile(`(?m)(\]\(|^ {0,3}\[[^\]\n]+\]:[ \t]+)([^()\s<>]+)`)

// absoluteURL matches a target that does not depend on the page it is on.
var absoluteURL = regexp.MustCompile(`^(?:[A-Za-z][A-Za-z0-9+.-]*:|//)`)

// releaseBody returns the notes text with every relative link replaced by its
// absolute address at the release's tag. The notes link relative to
// docs/release/notes, which works in the repository but not on the release
// page. A link that leaves the repository is refused.
func releaseBody(text, repo, version string) (string, error) {
	base := "https://github.com/" + repo + "/blob/v" + version + "/"
	var bad []string
	body := releaseNotesLink.ReplaceAllStringFunc(text, func(m string) string {
		sub := releaseNotesLink.FindStringSubmatch(m)
		prefix, target := sub[1], sub[2]
		if absoluteURL.MatchString(target) {
			return m
		}
		file, fragment, hasFragment := strings.Cut(target, "#")
		switch {
		case file == "":
			file = releaseNotesDir + "/" + version + ".md"
		case strings.HasPrefix(file, "/"):
			file = path.Clean(file)[1:]
		default:
			file = path.Join(releaseNotesDir, file)
		}
		if file == "" || file == "." || file == ".." || strings.HasPrefix(file, "../") {
			bad = append(bad, target)
			return m
		}
		if hasFragment {
			file += "#" + fragment
		}
		return prefix + base + file
	})
	if len(bad) > 0 {
		return "", fmt.Errorf("release notes: links outside the repository: %s", strings.Join(bad, ", "))
	}
	if n := len([]rune(body)); n > maxReleaseBody {
		return "", fmt.Errorf("release notes: %d characters with absolute links, the GitHub release body limit is %d", n, maxReleaseBody)
	}
	return body, nil
}

// readReleaseNotes reads the notes file at path and validates it against
// TEMPLATE.md in the same directory.
func readReleaseNotes(path, version string) ([]byte, error) {
	if err := checkReleaseVersion(version); err != nil {
		return nil, err
	}
	if filepath.Base(path) != version+".md" {
		return nil, fmt.Errorf("release notes: %s is not named %s.md", path, version)
	}
	text, err := readReleaseNotesFile(path)
	if err != nil {
		return nil, fmt.Errorf("release notes missing: %w (copy %s/TEMPLATE.md)", err, releaseNotesDir)
	}
	template, err := readLimitedFile(filepath.Join(filepath.Dir(path), "TEMPLATE.md"), maxReleaseNotesBytes)
	if err != nil {
		return nil, fmt.Errorf("release notes template missing: %w", err)
	}
	if err := validateReleaseNotes(path, version, string(text), string(template)); err != nil {
		return nil, err
	}
	return text, nil
}

// readReleaseNotesFile reads at most one byte more than maxReleaseNotesBytes,
// so validateReleaseNotes refuses an oversized file with its own message.
func readReleaseNotesFile(path string) ([]byte, error) {
	f, err := os.OpenInRoot(filepath.Dir(path), filepath.Base(path))
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	return io.ReadAll(io.LimitReader(f, maxReleaseNotesBytes+1))
}

// runNotes is the release.yml build-job gate: release notes -version V
// [-root R] checks R/docs/release/notes/V.md.
func runNotes(args []string, stdout io.Writer) error {
	fs := newFlags("notes")
	version := fs.String("version", "", "release version")
	root := fs.String("root", "../..", "repository root")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return errors.New("notes: unexpected arguments")
	}
	path := filepath.Join(*root, filepath.FromSlash(releaseNotesDir), *version+".md")
	if _, err := readReleaseNotes(path, *version); err != nil {
		return err
	}
	_, err := fmt.Fprintf(stdout, "release notes ok: %s\n", path)
	return err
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
