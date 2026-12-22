package main

import (
	"errors"
	"io/fs"
	"strings"
	"time"

	"github.com/halvo/halvo/tools/internal/notes"
)

const (
	d28WaiverPrefix = "D28-"

	// The batched residual acceptance (ADR-0049, tools/releasecheck/signoff.go):
	// Jonas signs residualBatch once, and that covers every item listed under
	// residualItems. TestD28WaiverLayoutMatchesReleasecheck keeps the names
	// equal to those of releasecheck.
	residualSignoff = "v1 residual acceptance"
	residualItems   = "Residual items"
	residualBatch   = "V1-RESIDUALS"
)

// d28Waivers returns the threats whose D28 waiver Jonas signed. A waiver is
// a three-column item D28-<threat> with evidence under "Residual items"; it
// counts only while the six-column row V1-RESIDUALS is signed. The D28-
// prefix distinguishes an explicit waiver from residual acceptance. A
// missing or repeated section, sign-off row or item waives nothing.
func d28Waivers(root string) (map[string]bool, error) {
	path, ok := notes.Resolve(root, "docs/release/jonas-release-checklist.md")
	if !ok {
		return nil, nil
	}
	data, err := readFile(root, path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return parseD28Waivers(string(data)), nil
}

func parseD28Waivers(checklist string) map[string]bool {
	signoffs, ok := checklistRows(checklist, residualSignoff)
	if !ok || !batchSigned(checklist, signoffs) {
		return nil
	}
	items, ok := checklistRows(checklist, residualItems)
	if !ok {
		return nil
	}
	waivers := map[string]bool{}
	for _, row := range items {
		id, explicit := strings.CutPrefix(row[0], d28WaiverPrefix)
		if !explicit || !threatID.MatchString(id) {
			continue
		}
		_, duplicate := waivers[id]
		waivers[id] = !duplicate && len(row) == 3 && strings.TrimSpace(row[1]) != "" && strings.TrimSpace(row[2]) != ""
	}
	return waivers
}

// batchSigned reports whether the section rows hold the only V1-RESIDUALS
// row of the checklist and Jonas signed it.
func batchSigned(checklist string, section [][]string) bool {
	count := 0
	for line := range strings.SplitSeq(checklist, "\n") {
		if row := cells(line); len(row) > 0 && row[0] == residualBatch {
			count++
		}
	}
	if count != 1 {
		return false
	}
	for _, row := range section {
		if row[0] != residualBatch {
			continue
		}
		if len(row) != 6 || strings.TrimSpace(row[1]) == "" || strings.TrimSpace(row[2]) == "" || row[3] != "yes" || row[4] != "Jonas" {
			return false
		}
		_, err := time.Parse(time.DateOnly, row[5])
		return err == nil
	}
	return false
}

// checklistRows returns the table rows of the "## " section whose heading
// starts with prefix, and false unless there is exactly one such section.
func checklistRows(checklist, prefix string) ([][]string, bool) {
	var rows [][]string
	sections, inside := 0, false
	for line := range strings.SplitSeq(checklist, "\n") {
		if heading, ok := strings.CutPrefix(line, "## "); ok {
			inside = strings.HasPrefix(strings.TrimSpace(heading), prefix)
			if inside {
				sections++
			}
			continue
		}
		if row := cells(line); inside && len(row) > 0 {
			rows = append(rows, row)
		}
	}
	return rows, sections == 1
}
