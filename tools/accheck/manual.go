package main

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/halvo/halvo/tools/internal/notes"
	"go.yaml.in/yaml/v4"
)

// ManualEntry is one AC checked by hand (test/ac-manual.yaml, SPEC-0015
// D2, D15, D23). Approval is not part of the entry: only Jonas approves,
// in the release checklist (internal notes).
type ManualEntry struct {
	AC       string   `yaml:"ac"`
	Reason   string   `yaml:"reason"`
	Steps    []string `yaml:"steps"`
	Evidence string   `yaml:"evidence"`
	// Document is the named document of a (D) AC; it must exist.
	Document string `yaml:"document,omitempty"`

	id ACID
	// standsIn are the test classes this entry replaces (an AC without a
	// manual part); the checklist row says so where Jonas approves.
	standsIn []string
}

type manualFile struct {
	Entries []ManualEntry `yaml:"entries"`
}

// LoadManual reads the manual entries. Problems are incomplete or
// duplicate entries and unknown ACs.
func LoadManual(root, path string, known map[ACID]AC) (map[ACID]*ManualEntry, []string, error) {
	data, err := os.ReadFile(filepath.Join(root, path)) //nolint:gosec // a repository file named by the layout
	if errors.Is(err, fs.ErrNotExist) {
		return map[ACID]*ManualEntry{}, nil, nil
	}
	if err != nil {
		return nil, nil, fmt.Errorf("read %s: %w", path, err)
	}
	var mf manualFile
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	if err := dec.Decode(&mf); err != nil && !errors.Is(err, io.EOF) {
		return nil, nil, fmt.Errorf("%s: %w", path, err)
	}
	out := map[ACID]*ManualEntry{}
	var problems []string
	for i := range mf.Entries {
		e := &mf.Entries[i]
		where := fmt.Sprintf("%s: entry %d", path, i+1)
		id, ok := ParseACID(e.AC)
		if !ok {
			problems = append(problems, fmt.Sprintf("%s: ac %q is not \"SPEC-NNNN AC-NN\"", where, e.AC))
			continue
		}
		where = fmt.Sprintf("%s (%s)", path, id)
		ac, known := known[id]
		if !known {
			problems = append(problems, fmt.Sprintf("%s: unknown AC", where))
			continue
		}
		if _, dup := out[id]; dup {
			problems = append(problems, fmt.Sprintf("%s: duplicate entry", where))
			continue
		}
		var missing []string
		if strings.TrimSpace(e.Reason) == "" {
			missing = append(missing, "reason")
		}
		if len(e.Steps) == 0 || strings.TrimSpace(strings.Join(e.Steps, "")) == "" {
			missing = append(missing, "steps")
		}
		if strings.TrimSpace(e.Evidence) == "" {
			missing = append(missing, "evidence")
		}
		if ac.HasPart("D") {
			if strings.TrimSpace(e.Document) == "" {
				missing = append(missing, "document")
			} else if _, ok := notes.Resolve(root, e.Document); !ok {
				problems = append(problems, fmt.Sprintf("%s: document %s does not exist", where, e.Document))
				continue
			}
		}
		if len(missing) > 0 {
			problems = append(problems, fmt.Sprintf("%s: incomplete entry, missing %s", where, strings.Join(missing, ", ")))
			continue
		}
		e.id = id
		e.standsIn = StandsIn(ac)
		out[id] = e
	}
	return out, problems, nil
}

// Gaps is test/ac-gaps.yaml: the ACs allowed through while TASK-0140
// closes them (SPEC-0015 AC-01, AC-02). Static lists the first report's
// missing ACs (no reference, no manual entry); Results lists ACs that have
// references but no passing test of their class in CI or D24 evidence.
type Gaps struct {
	Static  []string `yaml:"static"`
	Results []string `yaml:"results"`
}

// GapSets is Gaps parsed.
type GapSets struct {
	Static  map[ACID]bool
	Results map[ACID]bool
}

func LoadGaps(root, path string, known map[ACID]AC) (GapSets, []string, error) {
	gs := GapSets{Static: map[ACID]bool{}, Results: map[ACID]bool{}}
	data, err := os.ReadFile(filepath.Join(root, path)) //nolint:gosec // a repository file named by the layout
	if errors.Is(err, fs.ErrNotExist) {
		return gs, nil, nil
	}
	if err != nil {
		return gs, nil, fmt.Errorf("read %s: %w", path, err)
	}
	var g Gaps
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	if err := dec.Decode(&g); err != nil && !errors.Is(err, io.EOF) {
		return gs, nil, fmt.Errorf("%s: %w", path, err)
	}
	var problems []string
	add := func(section string, list []string, set map[ACID]bool) {
		for _, s := range list {
			id, ok := ParseACID(s)
			switch {
			case !ok:
				problems = append(problems, fmt.Sprintf("%s: %s: %q is not \"SPEC-NNNN AC-NN\"", path, section, s))
			case !isKnown(known, id):
				problems = append(problems, fmt.Sprintf("%s: %s: unknown AC %s", path, section, id))
			case set[id]:
				problems = append(problems, fmt.Sprintf("%s: %s: duplicate %s", path, section, id))
			default:
				set[id] = true
			}
		}
	}
	add("static", g.Static, gs.Static)
	add("results", g.Results, gs.Results)
	for id := range gs.Results {
		if gs.Static[id] {
			problems = append(problems, fmt.Sprintf("%s: %s is in both static and results", path, id))
		}
	}
	return gs, problems, nil
}

func isKnown(known map[ACID]AC, id ACID) bool {
	_, ok := known[id]
	return ok
}

// WriteGaps rewrites the gaps file with the given lists.
func WriteGaps(root, path string, static, results []ACID) error {
	var b strings.Builder
	b.WriteString(gapsHeader)
	writeList := func(key string, ids []ACID) {
		if len(ids) == 0 {
			fmt.Fprintf(&b, "%s: []\n", key)
			return
		}
		fmt.Fprintf(&b, "%s:\n", key)
		for _, id := range ids {
			fmt.Fprintf(&b, "  - %s\n", id)
		}
	}
	writeList("static", static)
	writeList("results", results)
	if err := os.WriteFile(filepath.Join(root, path), []byte(b.String()), 0o644); err != nil { //nolint:gosec // repository file, not a secret
		return fmt.Errorf("write %s: %w", path, err)
	}
	return nil
}

const gapsHeader = `# AC coverage gaps allowed through tools/accheck (SPEC-0015 AC-01, AC-02).
#
# static:  ACs with neither a counting test reference (D21 position, in a
#          test file a CI job runs, D15) nor a test/ac-manual.yaml entry;
#          the first report's missing list (TASK-0139). task lint
#          fails on a missing AC not listed here and on a listed AC that is
#          no longer missing.
# results: ACs with references but no passing test of their class in the
#          CI results or a D24 evidence file (the ac-coverage job).
#
# TASK-0140 empties both lists. Regenerate with
# go run ./tools/accheck -write-gaps (static mode) or with -results DIR.
`

// ---- the release checklist (D23) -------------------------------------------

const (
	checklistBegin = "<!-- accheck:manual:begin -->"
	checklistEnd   = "<!-- accheck:manual:end -->"
)

// Approval is a filled checklist row.
type Approval struct {
	Name, Date string
	Row        string // the row as Jonas filled it
	Current    bool   // reason, steps and evidence still match the entry
}

var (
	approverRe = regexp.MustCompile(`^Jonas\b`)
	dateRe     = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}$`)
)

// LoadApprovals reads the filled rows of the manual-AC table. A row counts
// only when its name is Jonas's and its date is a date; nobody else
// approves (D23).
func LoadApprovals(root, path string, manual map[ACID]*ManualEntry) (map[ACID]Approval, []string, error) {
	data, err := os.ReadFile(filepath.Join(root, path)) //nolint:gosec // a repository file named by the layout
	if errors.Is(err, fs.ErrNotExist) {
		return map[ACID]Approval{}, nil, nil
	}
	if err != nil {
		return nil, nil, fmt.Errorf("read %s: %w", path, err)
	}
	rows, _, _, ok := checklistRows(string(data))
	if !ok {
		return map[ACID]Approval{}, []string{fmt.Sprintf("%s: no %s … %s section", path, checklistBegin, checklistEnd)}, nil
	}
	out := map[ACID]Approval{}
	var problems []string
	for _, r := range rows {
		cells := splitRow(r)
		if len(cells) != 6 {
			continue
		}
		id, ok := ParseACID(cells[0])
		if !ok {
			continue
		}
		name, date := cells[4], cells[5]
		if name == "" && date == "" {
			continue
		}
		if !approverRe.MatchString(name) || !dateRe.MatchString(date) {
			problems = append(problems, fmt.Sprintf("%s: %s: a row is approved by Jonas with a YYYY-MM-DD date only (D23)", path, id))
			continue
		}
		a := Approval{Name: name, Date: date, Row: r}
		if e := manual[id]; e != nil {
			want := splitRow(checklistRow(e))
			a.Current = cells[1] == want[1] && cells[2] == want[2] && cells[3] == want[3]
		}
		out[id] = a
	}
	return out, problems, nil
}

// checklistRows returns the table rows between the markers and the text
// before and after the section.
func checklistRows(text string) (rows []string, before, after string, ok bool) {
	b := strings.Index(text, checklistBegin)
	e := strings.Index(text, checklistEnd)
	if b < 0 || e < b {
		return nil, text, "", false
	}
	for _, line := range strings.Split(text[b+len(checklistBegin):e], "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "|") && !strings.HasPrefix(line, "|---") && !strings.HasPrefix(line, "| AC |") {
			rows = append(rows, line)
		}
	}
	return rows, text[:b], text[e+len(checklistEnd):], true
}

func splitRow(row string) []string {
	row = strings.TrimSpace(row)
	row = strings.TrimPrefix(row, "|")
	row = strings.TrimSuffix(row, "|")
	var cells []string
	var cur strings.Builder
	for i := 0; i < len(row); i++ {
		switch {
		case row[i] == '\\' && i+1 < len(row) && row[i+1] == '|':
			cur.WriteString(`\|`)
			i++
		case row[i] == '|':
			cells = append(cells, strings.TrimSpace(cur.String()))
			cur.Reset()
		default:
			cur.WriteByte(row[i])
		}
	}
	return append(cells, strings.TrimSpace(cur.String()))
}

func cell(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	return strings.ReplaceAll(s, "|", `\|`)
}

func checklistRow(e *ManualEntry) string {
	steps := make([]string, len(e.Steps))
	for i, s := range e.Steps {
		steps[i] = fmt.Sprintf("%d. %s", i+1, cell(s))
	}
	reason := cell(e.Reason)
	if len(e.standsIn) > 0 {
		reason += fmt.Sprintf(" **Stands in for the (%s) test.**", strings.Join(e.standsIn, "+"))
	}
	return fmt.Sprintf("| %s | %s | %s | %s |  |  |", e.id, reason, strings.Join(steps, "<br>"), cell(e.Evidence))
}

const checklistHeader = `# Jonas release checklist

Generated by ` + "`go run ./tools/accheck -checklist`" + ` (SPEC-0015 D23). Only Jonas
approves: he fills Name and Date (YYYY-MM-DD) of each row once, at the end,
as a release step. Regeneration keeps filled rows and everything after the
manual-AC table (the other sign-offs of SPEC-0015, TASK-0160). No agent and
no coordinator fills a row.

## Manual acceptance criteria

`

// WriteChecklist regenerates the manual-AC table: one row per manual entry
// in AC order; a row Jonas filled stays as he filled it. Text before and
// after the table is kept.
func WriteChecklist(root, path string, acs []AC, manual map[ACID]*ManualEntry) error {
	full := filepath.Join(root, path)
	before, after := checklistHeader, "\n"
	filled := map[ACID]string{}
	if data, err := os.ReadFile(full); err == nil { //nolint:gosec // the checklist path of the layout
		rows, b, a, ok := checklistRows(string(data))
		if ok {
			before, after = b, a
			for _, r := range rows {
				cells := splitRow(r)
				if len(cells) == 6 && (cells[4] != "" || cells[5] != "") {
					if id, ok := ParseACID(cells[0]); ok {
						filled[id] = r
					}
				}
			}
		} else {
			// Keep an existing file's text and append the table after it.
			before = strings.TrimRight(string(data), "\n") + "\n\n## Manual acceptance criteria\n\n"
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("read %s: %w", path, err)
	}
	var b strings.Builder
	b.WriteString(before)
	b.WriteString(checklistBegin + "\n")
	b.WriteString("| AC | Reason | Steps | Evidence | Name | Date |\n|---|---|---|---|---|---|\n")
	for _, ac := range acs {
		e := manual[ac.ID]
		if e == nil {
			continue
		}
		if row, ok := filled[ac.ID]; ok {
			b.WriteString(row + "\n")
			continue
		}
		b.WriteString(checklistRow(e) + "\n")
	}
	b.WriteString(checklistEnd)
	b.WriteString(after)
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil { //nolint:gosec // repository directory
		return fmt.Errorf("write %s: %w", path, err)
	}
	if err := os.WriteFile(full, []byte(b.String()), 0o644); err != nil { //nolint:gosec // repository file, not a secret
		return fmt.Errorf("write %s: %w", path, err)
	}
	return nil
}
