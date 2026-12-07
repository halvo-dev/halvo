package main

import (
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
// never by releasecheck are listed in notSignoffSections; any other section
// holding table rows is gated too, under criterion 9, so a renamed or new
// section fails closed instead of being skipped.
var signoffSections = []struct {
	prefix     string
	criterion  int
	stableOnly bool
}{
	{"Residual acceptance", 2, false},
	{"S-16 packet refresh", 2, false},
	{"Performance", 4, false},
	{"External review", 10, false},
	{"Vulnerability-policy exceptions", 13, false},
	{"Release prerequisites", 9, false},
	{"RC plan", 9, true},
}

// The manual-AC table and its yes/no companion are checked by
// manualDecisions and accheck; FINAL-GO is never set by releasecheck.
var notSignoffSections = []string{"Manual acceptance criteria", "Manual-AC yes/no decisions", "Final release go"}

// minimumSignoffs is a floor, not the source of the list: removing one of
// these rows (or its section) from the checklist must not let a release
// pass. Rows are derived from the checklist sections above.
var minimumSignoffs = []signoff{
	{"T-A05", 2, false}, {"T-D02", 2, false}, {"T-D08", 2, false}, {"T-D09", 2, false}, {"T-D10", 2, false},
	{"T-P04", 2, false}, {"T-C05", 2, false}, {"T-C06", 2, false}, {"T-K06", 2, false}, {"T-I04", 2, false},
	{"T-I03", 2, false}, {"PRIV-NR", 2, false}, {"PRIV-DT", 2, false}, {"T-B06", 2, false}, {"T-L05", 2, false},
	{"T-L02", 2, false},
	{"S16-UPD-WATCH", 2, false}, {"S16-PRESTAGE-NODES", 2, false}, {"S16-UPD-STABLE", 2, false},
	{"S16-PURGE", 2, false}, {"S16-RUNNER-ROOT", 2, false}, {"S16-QUOTA-PROBE", 2, false},
	{"M3-GATE", 4, false},
	{"EXTERNAL-REVIEW", 10, false},
	{"BLOCKERS", 9, false}, {"MAIN-PROTECTION", 9, false}, {"RELEASE-KEYS", 9, false},
	{"RC-INSTALL", 9, true}, {"RC-INSTALL-BUDGET", 9, true}, {"RC-BACKUP", 9, true}, {"RC-UPDATE", 9, true},
	{"RC-REBOOT", 9, true}, {"RC-PANEL-ROLLBACK", 9, true}, {"RC-DAEMON-ROLLBACK", 9, true}, {"RC-SOAK", 9, true},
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
