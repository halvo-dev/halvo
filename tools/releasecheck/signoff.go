package main

import (
	"fmt"
	"strings"
)

// signoff is one Jonas decision row of the release checklist and the
// criterion whose verdict it gates.
type signoff struct {
	id         string
	criterion  int
	stableOnly bool
}

// signoffSections maps the checklist's "## " sign-off headings (by prefix)
// to the criterion that requires their rows. Every six-column row of these
// sections is required, so a row added to the checklist is gated without a
// code change (TASK-0318). Sections whose rows are checked elsewhere or
// never by releasecheck are listed in notSignoffSections, the item lists of
// a batched sign-off in batchSections; any other section holding table rows
// is gated too, under criterion 9, so a renamed or new section fails closed
// instead of being skipped.
var signoffSections = []struct {
	prefix     string
	criterion  int
	stableOnly bool
}{
	{"v1 residual acceptance", 2, false},
	{"External review", 10, false},
	{"Vulnerability-policy exceptions", 13, false},
	{"Release prerequisites", 9, false},
	{"RC result", 9, true},
}

// batchSections are the item lists behind one batched Jonas sign-off
// (report D P8, ADR-0049): Jonas signs the batch row once; every item must
// be listed exactly once, as a three-column row (ID, what is accepted or
// checked, evidence) with non-empty evidence. Their rows are never signed
// one by one.
var batchSections = []struct {
	prefix     string
	batch      string
	criterion  int
	stableOnly bool
}{
	{"Residual items", "V1-RESIDUALS", 2, false},
	{"RC checks", "RC-RESULT", 9, true},
}

// The manual-AC table is checked by manualDecisions and accheck; FINAL-GO
// is never set by releasecheck.
var notSignoffSections = []string{"Manual acceptance criteria", "Final release go"}

// minimumSignoffs is a floor, not the source of the list: removing one of
// these rows (or its section) from the checklist must not let a release
// pass. Rows are derived from the checklist sections above.
var minimumSignoffs = []signoff{
	{"V1-RESIDUALS", 2, false},
	{"EXTERNAL-REVIEW", 10, false},
	{"BLOCKERS", 9, false}, {"MAIN-PROTECTION", 9, false}, {"RELEASE-KEYS", 9, false},
	{"RC-RESULT", 9, true},
}

// minimumItems is the floor of the batched lists: the residuals of
// ADR-0045 and the threat model, the D28 T-L03 waiver and the S-16 §6
// decisions (V1-RESIDUALS), and the functional rc.1 → rc.2 checks with the
// fixed 72 h soak (RC-RESULT). A walk-through row newly marked "needs
// Jonas" must be added to the residual items as well (checked in evaluate).
var minimumItems = map[string][]string{
	"V1-RESIDUALS": {
		"T-A05", "T-D02", "T-D08", "T-D09", "T-D10", "T-P04", "T-C05", "T-C06", "T-K06", "T-I04",
		"T-I03", "PRIV-NR", "D28-T-L03", "PRIV-DT", "T-B06", "T-L05", "T-L02",
		"S16-UPD-WATCH", "S16-PRESTAGE-NODES", "S16-UPD-STABLE", "S16-PURGE", "S16-RUNNER-ROOT", "S16-QUOTA-PROBE",
	},
	"RC-RESULT": {
		"RC-PRERELEASE", "RC-INSTALL", "RC-INSTALL-BUDGET", "RC-BACKUP", "RC-UPDATE", "RC-REBOOT",
		"RC-PANEL-ROLLBACK", "RC-DAEMON-ROLLBACK", "RC-SOAK",
	},
}

// checklistSignoffs returns every required Jonas sign-off: each data row
// of a sign-off section of the checklist, plus the minimum floor. A row in
// the checklist decides the criterion; IDs appear once, in checklist order.
func checklistSignoffs(text string) []signoff {
	var out []signoff
	seen := map[string]bool{}
	add := func(s signoff) {
		if !seen[s.id] {
			seen[s.id] = true
			out = append(out, s)
		}
	}
	for _, section := range checklistSections(text) {
		criterion, stableOnly, gated := sectionCriterion(section.heading)
		if !gated {
			continue
		}
		for _, row := range tableRows(section.body) {
			if isHeaderOrRule(row) {
				continue
			}
			add(signoff{id: row[0], criterion: criterion, stableOnly: stableOnly})
		}
	}
	for _, s := range minimumSignoffs {
		add(s)
	}
	return out
}

// batchItem is one listed item of a batched sign-off.
type batchItem struct {
	batch      string
	criterion  int
	stableOnly bool
	id         string
	row        []string
}

// checklistItems returns the rows of every batch item section, in
// checklist order.
func checklistItems(text string) []batchItem {
	var out []batchItem
	for _, section := range checklistSections(text) {
		for _, b := range batchSections {
			if !strings.HasPrefix(section.heading, b.prefix) {
				continue
			}
			for _, row := range tableRows(section.body) {
				if !isHeaderOrRule(row) {
					out = append(out, batchItem{b.batch, b.criterion, b.stableOnly, row[0], row})
				}
			}
		}
	}
	return out
}

// batchProblems checks the item lists against the floor plus extra
// required IDs of a batch: each listed once, three columns, evidence set.
// It returns the problems per criterion; a stable-only batch (the RC
// checks) is skipped for a pre-release.
func batchProblems(text string, extra map[string][]string, stable bool) map[int][]string {
	problems := map[int][]string{}
	count := map[string]int{}
	listed := map[string][]batchItem{}
	for _, item := range checklistItems(text) {
		count[item.batch+"/"+item.id]++
		listed[item.batch] = append(listed[item.batch], item)
	}
	for _, b := range batchSections {
		if b.stableOnly && !stable {
			continue
		}
		required := append(append([]string{}, minimumItems[b.batch]...), extra[b.batch]...)
		for _, id := range required {
			if count[b.batch+"/"+id] == 0 {
				problems[b.criterion] = append(problems[b.criterion], fmt.Sprintf("%s: not listed in the %s items (%s)", id, b.batch, b.prefix))
			}
		}
		for _, item := range listed[b.batch] {
			switch {
			case count[b.batch+"/"+item.id] != 1:
				problems[b.criterion] = append(problems[b.criterion], item.id+": listed more than once in the "+b.batch+" items")
			case len(item.row) != 3:
				problems[b.criterion] = append(problems[b.criterion], item.id+": require a three-column item row (ID, what, evidence)")
			case strings.TrimSpace(item.row[2]) == "":
				problems[b.criterion] = append(problems[b.criterion], item.id+": "+b.batch+" item has no evidence")
			}
		}
	}
	return problems
}

type checklistSection struct{ heading, body string }

// checklistSections splits the checklist at "## " headings. Text before
// the first heading has an empty heading and is not a sign-off section.
func checklistSections(text string) []checklistSection {
	var sections []checklistSection
	current := checklistSection{}
	var body strings.Builder
	for line := range strings.SplitSeq(text, "\n") {
		if heading, ok := strings.CutPrefix(line, "## "); ok {
			current.body = body.String()
			sections = append(sections, current)
			current = checklistSection{heading: strings.TrimSpace(heading)}
			body.Reset()
			continue
		}
		body.WriteString(line)
		body.WriteByte('\n')
	}
	current.body = body.String()
	return append(sections, current)
}

func sectionCriterion(heading string) (criterion int, stableOnly, gated bool) {
	if heading == "" {
		return 0, false, false
	}
	for _, s := range notSignoffSections {
		if strings.HasPrefix(heading, s) {
			return 0, false, false
		}
	}
	for _, b := range batchSections {
		if strings.HasPrefix(heading, b.prefix) {
			return 0, false, false
		}
	}
	for _, s := range signoffSections {
		if strings.HasPrefix(heading, s.prefix) {
			return s.criterion, s.stableOnly, true
		}
	}
	return 9, false, true
}

func isHeaderOrRule(row []string) bool {
	if row[0] == "ID" {
		return true
	}
	for _, cell := range row {
		if strings.Trim(cell, "-: ") != "" {
			return false
		}
	}
	return true
}
