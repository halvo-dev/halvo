package main

import (
	"cmp"
	"fmt"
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
			problems = append(problems, fmt.Sprintf("%s is %s: a security-critical task must be done, or not started, for a beta (D26)", t.id, t.status))
			continue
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

// betaParityLink is the known-gaps reference every beta's release notes
// carry (AC-02).
const betaParityLink = "parity/v1-parity-list.md"

// checkBetaNotes adds the beta profile's requirement to criterion 9: the
// release notes link the parity list. checkReleaseNotes has already
// validated the file against the template.
func checkBetaNotes(root, version string) error {
	rel := releaseNotesDir + "/" + version + ".md"
	text, err := readReleaseNotesFile(root, rel)
	if err != nil {
		return fmt.Errorf("release notes missing: %w", err)
	}
	if !strings.Contains(text, betaParityLink) {
		return fmt.Errorf("%s: a beta's release notes must link the parity list (docs/%s) for the known gaps", rel, betaParityLink)
	}
	return nil
}
