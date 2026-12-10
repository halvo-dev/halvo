package main

import (
	"errors"
	"io/fs"
	"strings"
	"time"

	"github.com/halvo/halvo/tools/internal/notes"
)

const d28WaiverPrefix = "D28-"

// d28Waivers reads the six-column D13 sign-off table used by releasecheck.
// The D28- prefix distinguishes an explicit waiver from residual acceptance.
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
	const heading = "\n## Residual acceptance (SPEC-0015 D13)\n"
	_, section, ok := strings.Cut("\n"+string(data), heading)
	section = "\n" + section
	if !ok || strings.Contains(section, heading) {
		return nil, nil
	}
	section, _, _ = strings.Cut(section, "\n## ")
	const header = "\n| ID | What Jonas confirms | Evidence | Yes/no | Name | Date |\n"
	_, table, ok := strings.Cut(section, header)
	if !ok {
		return nil, nil
	}
	waivers := map[string]bool{}
	for line := range strings.SplitSeq(table, "\n") {
		row := cells(line)
		if len(row) == 0 {
			break
		}
		id, explicit := strings.CutPrefix(row[0], d28WaiverPrefix)
		if !explicit || !threatID.MatchString(id) {
			continue
		}
		_, duplicate := waivers[id]
		waivers[id] = false
		if duplicate || len(row) != 6 || strings.TrimSpace(row[1]) == "" || strings.TrimSpace(row[2]) == "" || row[3] != "yes" || row[4] != "Jonas" {
			continue
		}
		_, err := time.Parse(time.DateOnly, row[5])
		waivers[id] = err == nil
	}
	return waivers, nil
}
