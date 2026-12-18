package main

import (
	"cmp"
	"fmt"
	"path"
	"regexp"
	"slices"
	"strings"
)

// Release profiles (TASK-0613, docs/release/beta.md). A stable X.Y.Z and an
// X.Y.Z-rc.N get the full criteria; an X.Y.Z-beta.N gets the beta profile:
// every security criterion binds unchanged, open parity work is reported as
// known gaps instead of failing criterion 1, and the release notes must link
// the parity list. Any other version has no profile and is refused.
const (
	profileStable = "stable"
	profileRC     = "rc"
	profileBeta   = "beta"
)

var preReleasePattern = regexp.MustCompile(`^(rc|beta)\.[1-9][0-9]*$`)

// releaseProfile returns the profile of version, or false when version is
// not X.Y.Z, X.Y.Z-rc.N or X.Y.Z-beta.N (N ≥ 1, no leading zero).
func releaseProfile(version string) (string, bool) {
	if !validVersion(version) {
		return "", false
	}
	_, pre, hasPre := strings.Cut(version, "-")
	if !hasPre {
		return profileStable, true
	}
	m := preReleasePattern.FindStringSubmatch(pre)
	if m == nil {
		return "", false
	}
	return m[1], true
}

// betaBlockingStatuses are the task states in which a security-critical
// task's code may already be on main, or about to land, without the task
// being done. Under the beta profile such a task fails criterion 1; open,
// ready, draft or not-started security-critical tasks are known gaps.
var betaBlockingStatuses = []string{"review", "in_progress"}

// checkParityBeta is criterion 1 under the beta profile: inventory errors
// and security-critical tasks in review or in progress fail; every other
// unfinished parity item is returned as a "known gap:" note, grouped by
// area and listed once per task.
func checkParityBeta(root string) ([]string, error) {
	inv, err := parityInventory(root)
	if err != nil {
		return nil, err
	}
	problems := inv.problems
	// The blocker binds every parsed task, whether or not a claimed parity
	// row links it: an active security-critical task may be on main.
	for _, t := range inv.tasks {
		if t.securityCritical && slices.Contains(betaBlockingStatuses, t.status) {
			problems = append(problems, fmt.Sprintf("%s is %s: a security-critical task must be done, or not started, for a beta (D26)", t.id, t.status))
		}
	}
	type gapNote struct{ area, id, text string }
	var gaps []gapNote
	listed := map[string]bool{}
	for _, g := range inv.gaps {
		if g.task == nil {
			if !listed[g.row] {
				listed[g.row] = true
				gaps = append(gaps, gapNote{"parity coverage", g.row, fmt.Sprintf("%s (%s)", g.row, g.status)})
			}
			continue
		}
		t := g.task
		if t.securityCritical && slices.Contains(betaBlockingStatuses, t.status) {
			continue // reported above
		}
		if listed[t.id] {
			continue
		}
		listed[t.id] = true
		area := cmp.Or(t.area, "unassigned")
		text := fmt.Sprintf("%s (%s): %s", t.id, t.status, cmp.Or(t.title, "untitled"))
		if t.securityCritical {
			text += " [security-critical, not started]"
		}
		gaps = append(gaps, gapNote{area, t.id, text})
	}
	slices.SortFunc(gaps, func(a, b gapNote) int {
		return cmp.Or(cmp.Compare(a.area, b.area), cmp.Compare(a.id, b.id))
	})
	var notes []string
	if len(gaps) > 0 {
		notes = append(notes, fmt.Sprintf("note: beta profile: %d known gaps (not failing; list them in the release notes)", len(gaps)))
	}
	for _, g := range gaps {
		notes = append(notes, "known gap: "+g.area+": "+g.text)
	}
	return notes, problemsError(problems)
}

// betaParityList is the known-gaps reference every beta's release notes
// link (AC-02), as a repository path.
const betaParityList = "docs/parity/v1-parity-list.md"

var (
	htmlComment = regexp.MustCompile(`(?s)<!--.*?-->`)
	codeFences  = []*regexp.Regexp{regexp.MustCompile("(?ms)^ {0,3}```.*?^ {0,3}```[^\n]*$"), regexp.MustCompile("(?ms)^ {0,3}~~~.*?^ {0,3}~~~[^\n]*$")}
	codeSpan    = regexp.MustCompile("`[^`\\n]*`")
	// An inline link [text](target "title") or <target>, and a reference
	// definition [label]: target.
	inlineLink = regexp.MustCompile(`\[[^\]\n]*\]\(\s*<?([^)\s>]+)>?(?:\s+"[^"\n]*")?\s*\)`)
	refLink    = regexp.MustCompile(`(?m)^ {0,3}\[[^\]\n]+\]:\s*<?([^\s>]+)>?`)
	urlScheme  = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9+.-]*:`)
)

// markdownLinkTargets returns the targets of the rendered Markdown links of
// text: HTML comments and code are no links.
func markdownLinkTargets(text string) []string {
	text = htmlComment.ReplaceAllString(text, "")
	for _, re := range codeFences {
		text = re.ReplaceAllString(text, "")
	}
	text = codeSpan.ReplaceAllString(text, "")
	var out []string
	for _, re := range []*regexp.Regexp{inlineLink, refLink} {
		for _, m := range re.FindAllStringSubmatch(text, -1) {
			out = append(out, m[1])
		}
	}
	return out
}

// linksTo reports whether target, a link in the file rel, resolves to the
// repository path want: relative to rel's directory or repository-absolute
// ("/docs/…"). External URLs never count.
func linksTo(rel, target, want string) bool {
	target, _, _ = strings.Cut(target, "#")
	if target == "" || urlScheme.MatchString(target) || strings.HasPrefix(target, "//") {
		return false
	}
	var resolved string
	if strings.HasPrefix(target, "/") {
		resolved = path.Clean(strings.TrimPrefix(target, "/"))
	} else {
		resolved = path.Join(path.Dir(rel), target)
	}
	return resolved == want
}

// checkBetaNotes adds the beta profile's requirement to criterion 9: the
// release notes have a Markdown link to the parity list. checkReleaseNotes
// has already validated the file against the template.
func checkBetaNotes(root, version string) error {
	rel := releaseNotesDir + "/" + version + ".md"
	text, err := readReleaseNotesFile(root, rel)
	if err != nil {
		return fmt.Errorf("release notes missing: %w", err)
	}
	for _, target := range markdownLinkTargets(text) {
		if linksTo(rel, target, betaParityList) {
			return nil
		}
	}
	return fmt.Errorf("%s: a beta's release notes must link the parity list (%s) with a Markdown link for the known gaps", rel, betaParityList)
}
