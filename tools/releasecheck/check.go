package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/halvo/halvo/tools/internal/notes"
)

var (
	versionPattern = regexp.MustCompile(`^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$`)
	parityID       = regexp.MustCompile(`\b[PD]-[A-Z]+-[0-9]{2}\b`)
	specID         = regexp.MustCompile(`SPEC-[0-9]{4}`)
	commitPattern  = regexp.MustCompile(`^[0-9a-f]{40}$`)
	parityBugID    = regexp.MustCompile(`^[DE][123]-[0-9]{2}$`)
)

func validVersion(version string) bool {
	core, pre, hasPre := strings.Cut(version, "-")
	if !versionPattern.MatchString(core) {
		return false
	}
	if !hasPre {
		return true
	}
	for _, part := range strings.Split(pre, ".") {
		if !regexp.MustCompile(`^[0-9A-Za-z-]+$`).MatchString(part) {
			return false
		}
		if strings.Trim(part, "0123456789") == "" && len(part) > 1 && part[0] == '0' {
			return false
		}
	}
	return true
}

var titles = []string{
	"Parity and done tasks", "Threat walk-through and residuals", "S-rule completeness",
	"Absolute performance smoke", "Ran-and-passed AC coverage and manual ACs",
	"Fresh install without repair, times recorded", "Upgrade from published versions and rollback", "Operator guide",
	"No open release blockers and release prerequisites", "External review or explicit waiver",
	"Parity sections D and E", "License audit", "Vulnerability policy", "SBOM and reproducibility",
	"Accessibility", "Internationalization", "Priority-h threats passed in CI",
}

// Each command is fixed, sequential and local. A failing criterion never stops
// the remaining report. No command can be supplied by a checklist or report.
func evaluate(c config, run runner) []criterion {
	rows := make([]criterion, len(titles))
	for i, title := range titles {
		rows[i] = criterion{id: i + 1, title: title}
	}
	runCommand := func(name string, args ...string) (string, error) {
		text, err := run(name, args...)
		if err == nil {
			return text, nil
		}
		if len(text) > 6000 {
			text = text[len(text)-6000:]
		}
		return text, fmt.Errorf("%s %s: %w\n%s", name, strings.Join(args, " "), err, strings.TrimSpace(text))
	}
	command := func(id int, name string, args ...string) string {
		text, err := runCommand(name, args...)
		rows[id-1].require(err)
		return text
	}
	head, err := run("git", "rev-parse", "HEAD")
	head = strings.TrimSpace(head)
	if err != nil || !commitPattern.MatchString(head) {
		for i := range rows {
			rows[i].require(errors.New("cannot resolve candidate HEAD"))
		}
		return rows
	}
	dirty, err := run("git", "status", "--porcelain", "--untracked-files=normal")
	if err != nil || strings.TrimSpace(dirty) != "" {
		for i := range rows {
			rows[i].require(errors.New("candidate worktree is dirty or cannot be checked; commit it before collecting release evidence"))
		}
	}
	read := func(path string) (string, error) { return readFile(c.root, path) }
	// The beta profile (docs/release/beta.md) changes criterion 1 only and
	// adds the parity-list link of criterion 9; every other row is the rc's.
	profile, _ := releaseProfile(c.version)
	beta := profile == profileBeta
	if beta {
		gapNotes, err := checkParityBeta(c.root)
		rows[0].require(err)
		rows[0].notes = append(rows[0].notes, gapNotes...)
	} else {
		rows[0].require(checkParity(c.root))
	}
	_, staticAttackErr := runCommand("go", "run", "./tools/attackcheck")
	rows[1].require(staticAttackErr)
	rows[1].require(checkWalkthrough(c.root, false))
	checklist, checklistErr := read(private(c.root, checklistPath))
	approve := func(id string) error {
		if checklistErr != nil {
			return checklistErr
		}
		if !sameReportTree(metadata(checklist, "Candidate commit"), head, run) {
			return fmt.Errorf("%s: awaiting Jonas; checklist must name the candidate source commit, with only release-record changes afterwards", id)
		}
		return approval(checklist, id)
	}
	// Every Jonas sign-off row of the checklist gates its criterion: the
	// rows are derived from the checklist sections, with a fixed floor, so a
	// new decision row cannot be forgotten (TASK-0318). The RC result binds
	// only a stable release.
	stable := !strings.Contains(c.version, "-")
	for _, s := range checklistSignoffs(checklist) {
		if s.stableOnly && !stable {
			continue
		}
		rows[s.criterion-1].require(approve(s.id))
	}
	// The residuals and the RC checks are batched under one signature each
	// (V1-RESIDUALS, RC-RESULT; ADR-0049). Every residual a walk-through
	// newly marks "needs Jonas" must be one of the listed residual items,
	// even when it has not yet been copied to the single sign-off document.
	var newResiduals []string
	files, _ := filepath.Glob(filepath.Join(c.root, "docs/security/walkthrough/*.md"))
	for _, path := range files {
		text, e := readFile("", path)
		if e != nil {
			rows[1].require(e)
			continue
		}
		for _, row := range tableRows(text) {
			if len(row) > 1 && strings.Contains(strings.ToLower(strings.Join(row[1:], " ")), "needs jonas") && (strings.HasPrefix(row[0], "T-") || strings.HasPrefix(row[0], "PRIV-")) {
				newResiduals = append(newResiduals, row[0])
			}
		}
	}
	if checklistErr == nil {
		for id, problems := range batchProblems(checklist, map[string][]string{"V1-RESIDUALS": newResiduals}, stable) {
			rows[id-1].require(problemsError(problems))
		}
	}
	rows[2].require(staticAttackErr)
	perf, err := read("docs/release/perf.md")
	rows[3].require(err)
	if err == nil {
		rows[3].require(checkPerf(perf, head, run))
	}
	ciErr := checkCI(c.root, c.results, head)
	// Check CI proofs before release:repro writes its new evidence files:
	// attackcheck deliberately requires a clean candidate worktree.
	rows[16].require(ciErr)
	if ciErr == nil {
		command(17, "go", "run", "./tools/attackcheck", "-release", "-results", c.results)
	}
	rows[4].require(ciErr)
	if checklistErr != nil {
		rows[4].require(checklistErr)
	} else {
		rows[4].require(manualDecisions(checklist))
	}
	if ciErr == nil {
		out := command(5, "go", "run", "./tools/accheck", "-results", c.results, "-commit", head, "-v")
		rows[4].require(checkACReport(out))
	} else {
		// Static mode still lists the manual rows when CI artifacts are absent.
		out := command(5, "go", "run", "./tools/accheck", "-v")
		for _, line := range strings.Split(out, "\n") {
			if strings.HasPrefix(line, "awaiting Jonas") || strings.HasPrefix(line, "missing") {
				rows[4].require(errors.New(line))
			}
		}
	}
	freshNotes, freshErr := checkFreshVM(c.root, c.freshVM, head)
	rows[5].require(freshErr)
	rows[5].notes = append(rows[5].notes, freshNotes...)
	upgradeNotes, upgradeErr := checkUpgrade(c.root, head, stable, run)
	rows[6].require(upgradeErr)
	rows[6].notes = append(rows[6].notes, upgradeNotes...)
	command(8, "task", "docs:check")
	// Criterion 9 also covers what publishing needs (TASK-0516): release
	// notes for this version, and no published channel index that has
	// expired (a warning within ten days of expiry).
	rows[8].require(checkReleaseNotes(c.root, c.version))
	if beta {
		rows[8].require(checkBetaNotes(c.root, c.version))
	}
	if c.fetch == nil || c.now == nil {
		rows[8].require(errors.New("published channel index: no fetcher or clock configured"))
	} else {
		info, err := checkChannelExpiry(context.Background(), c.fetch, c.keys, c.now())
		rows[8].require(err)
		rows[8].notes = append(rows[8].notes, info...)
	}
	// Attempt unsigned artifacts even when other criteria fail. No release
	// sign/verify/publish/upload command is reachable from this program.
	command(9, "task", "release:build", "VERSION="+c.version)
	rows[10].require(checkWalkthrough(c.root, true))
	rows[10].require(ciErr)
	if ciErr == nil {
		rows[10].require(checkParityProofs(c.root, c.results))
	}
	command(12, "task", "license:audit")
	command(13, "task", "vuln")
	command(14, "task", "release:sbom")
	command(14, "task", "release:repro")
	// No private key may ship in an artifact of the unsigned build (every
	// profile; criterion 14).
	sources, err := readPinnedArchives(c.root, c.version, sourceArchives)
	rows[13].require(err)
	rows[13].require(scanArtifacts(filepath.Join(c.root, "dist", "releases", c.version), c.timeout, sources))
	command(15, "task", "a11y")
	command(16, "task", "i18n:check")
	command(16, "task", "gen:check")
	return rows
}

// checklistPath is the one sign-off document (internal notes).
const checklistPath = "docs/release/jonas-release-checklist.md"

// private resolves a private path at the root or under the internal notes;
// a path found in neither place stays as given, so the read fails naming it.
func private(root, rel string) string {
	if p, ok := notes.Resolve(root, rel); ok {
		return p
	}
	return rel
}

func readFile(root, path string) (string, error) {
	b, err := os.ReadFile(rootPath(root, path)) // paths are explicit local evidence inputs, never credentials
	if err != nil {
		return "", fmt.Errorf("%s: %w", path, err)
	}
	return string(b), nil
}

func rootPath(root, path string) string {
	if filepath.IsAbs(path) {
		return path
	}
	return filepath.Join(root, path)
}

// The v1 release bar for performance (report D C4, ADR-0049, amending
// ADR-0033): one absolute smoke run of halvod-default with 40 bots on the
// release test host, D70 load validity, memory limits equal to L, zero OOM
// kills and MSPT p99 within one tick (50 ms). The Wings head-to-head is
// v1.x work and no longer a release gate. The checker re-derives the
// verdict from the recorded values instead of trusting the PASS line.
const perfMaxP99 = 50.0

func checkPerf(perf, head string, run runner) error {
	var problems []string
	if !strings.Contains(perf, "**Release gate: PASS (absolute smoke).**") {
		problems = append(problems, "docs/release/perf.md has no passing absolute smoke for the candidate")
	}
	// Values are read from the generated results section only, never from
	// the prose above it.
	_, results, ok := strings.Cut(perf, "<!-- gate-results -->")
	if !ok {
		return errors.New("docs/release/perf.md has no generated results section")
	}
	if !sameReportTree(metadata(results, "Measured commit"), head, run) {
		problems = append(problems, "perf report does not name the candidate commit")
	}
	for key, want := range map[string]string{"Variant": "halvod-default", "Bots": "40", "D70 load valid": "true", "Memory limit matches L": "true", "OOM kills": "0"} {
		if got := metadata(results, key); got != want {
			problems = append(problems, fmt.Sprintf("perf %s: got %q, want %q", key, got, want))
		}
	}
	p99, unit, _ := strings.Cut(metadata(results, "MSPT p99"), " ")
	value, err := strconv.ParseFloat(p99, 64)
	if err != nil || unit != "ms" || value <= 0 || value > perfMaxP99 {
		problems = append(problems, fmt.Sprintf("perf MSPT p99 %q: want a measured value of at most %g ms", metadata(results, "MSPT p99"), perfMaxP99))
	}
	return problemsError(problems)
}

func checkACReport(text string) error {
	for _, line := range strings.Split(text, "\n") {
		if strings.HasPrefix(line, "awaiting Jonas") || strings.HasPrefix(line, "missing") {
			return fmt.Errorf("AC coverage: %s", line)
		}
	}
	m := regexp.MustCompile(`(?m)^accheck \(results\): ([0-9]+) ACs: ([0-9]+) covered, 0 awaiting Jonas, 0 missing .*; 0 errors,`).FindStringSubmatch(text)
	if len(m) != 3 || m[1] == "0" || m[1] != m[2] {
		return errors.New("AC results report is absent, empty, incomplete or has errors")
	}
	return nil
}

// metadata reads only standalone metadata lines, not quoted log output.
func metadata(text, key string) string {
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimPrefix(line, "- ")
		if k, value, ok := strings.Cut(line, ":"); ok && strings.EqualFold(strings.TrimSpace(k), key) {
			return strings.Trim(strings.TrimSpace(value), "` ")
		}
	}
	return ""
}

// parseParityTask reads a task file's front matter with repocheck's
// grammar (taskfrontmatter.go): inline comments and quotes never change a
// value. id and status must be set and security_critical must be true or
// false.
func parseParityTask(text string) (parityTask, error) {
	fm, err := parseFrontMatter(text)
	if err != nil {
		return parityTask{}, err
	}
	t := parityTask{
		id: fm.str("id"), status: fm.str("status"), spec: fm.str("spec"),
		parity: strings.Join(parityID.FindAllString(strings.Join(append(fm.list("parity"), fm.str("parity")), " "), -1), ","),
		title:  fm.str("title"), area: fm.str("area"),
	}
	switch {
	case t.id == "":
		return t, errors.New("no id")
	case t.status == "":
		return t, fmt.Errorf("%s: no status", t.id)
	}
	switch fm.str("security_critical") {
	case "true":
		t.securityCritical = true
	case "false":
	default:
		return t, fmt.Errorf("%s: security_critical must be true or false, got %q", t.id, fm.str("security_critical"))
	}
	return t, nil
}

func tableRows(text string) [][]string {
	var rows [][]string
	for _, line := range strings.Split(text, "\n") {
		if !strings.HasPrefix(line, "|") {
			continue
		}
		var row []string
		var cell strings.Builder
		escaped := false
		for _, r := range strings.TrimPrefix(line, "|") {
			if r == '|' && !escaped {
				row = append(row, strings.Trim(strings.TrimSpace(cell.String()), "`*"))
				cell.Reset()
			} else {
				cell.WriteRune(r)
			}
			if r == '\\' {
				escaped = !escaped
			} else {
				escaped = false
			}
		}
		if cell.Len() > 0 {
			row = append(row, strings.TrimSpace(cell.String()))
		}
		if len(row) > 1 {
			rows = append(rows, row)
		}
	}
	return rows
}

// checkParity is criterion 1 for an rc or a stable release: every
// inventory problem and every known gap fails (D26).
func checkParity(root string) error {
	inv, err := parityInventory(root)
	if err != nil {
		return err
	}
	problems := inv.problems
	for _, g := range inv.gaps {
		problems = append(problems, g.problem)
	}
	return problemsError(problems)
}

// parityTask is one task file's front matter, as criterion 1 reads it.
type parityTask struct {
	id, status, spec, parity, title, area string
	securityCritical                      bool
}

// parityGap is a parity item that is not finished: a claimed row whose
// implementing task is not done (task set), or a row whose coverage status
// is not claimed (task nil). problem is the rc/stable failure text.
type parityGap struct {
	row, status, problem string
	task                 *parityTask
}

// parityResult separates inventory errors, which fail every profile, from
// known gaps, which only the beta profile reports instead of failing.
type parityResult struct {
	problems []string
	gaps     []parityGap
	// tasks are all parsed task files, linked to a parity row or not.
	tasks []parityTask
}

func parityInventory(root string) (parityResult, error) {
	var res parityResult
	coverage, err := readFile(root, private(root, "specs/PARITY-COVERAGE.md"))
	if err != nil {
		return res, err
	}
	baseline, err := readFile(root, "docs/parity/v1-parity-list.md")
	if err != nil {
		return res, err
	}
	tasks, err := filepath.Glob(filepath.Join(root, private(root, "tasks"), "TASK-*.md"))
	if err != nil || len(tasks) == 0 {
		return res, errors.New("no task status evidence")
	}
	var statuses []parityTask
	for _, path := range tasks {
		text, err := readFile("", path)
		if err != nil {
			return res, err
		}
		t, err := parseParityTask(text)
		if err != nil {
			// A task whose metadata cannot be read could hide its status or
			// its security_critical flag, so criterion 1 fails on it.
			res.problems = append(res.problems, fmt.Sprintf("%s: task front matter cannot be parsed: %v", filepath.Base(path), err))
			continue
		}
		statuses = append(statuses, t)
	}
	res.tasks = statuses
	seen := map[string]bool{}
	for _, row := range tableRows(coverage) {
		if !parityID.MatchString(row[0]) {
			continue
		}
		if seen[row[0]] {
			res.problems = append(res.problems, row[0]+": duplicate coverage row")
		}
		seen[row[0]] = true
		if len(row) < 4 {
			res.problems = append(res.problems, row[0]+": malformed coverage row")
			continue
		}
		if row[2] == "not v1" {
			continue
		}
		if !slices.Contains([]string{"claimed", "claimed (combined)", "claimed, narrowed"}, row[2]) {
			res.gaps = append(res.gaps, parityGap{row: row[0], status: row[2], problem: row[0] + ": " + row[2]})
			continue
		}
		specs := specID.FindAllString(row[3], -1)
		found := false
		for i := range statuses {
			t := &statuses[i]
			if t.status == "canceled" {
				continue
			}
			if !strings.Contains(t.parity, row[0]) && !slices.Contains(specs, specID.FindString(t.spec)) {
				continue
			}
			found = true
			if t.status != "done" {
				res.gaps = append(res.gaps, parityGap{row: row[0], status: t.status, task: t, problem: t.id + " is " + t.status + ", requires done for claimed parity (D26)"})
			}
		}
		if !found {
			res.problems = append(res.problems, row[0]+": no implementing task found")
		}
	}
	baseIDs := parityID.FindAllString(baseline, -1)
	if len(baseIDs) == 0 {
		return res, errors.New("empty parity baseline")
	}
	for _, id := range baseIDs {
		if !seen[id] {
			res.problems = append(res.problems, id+": no coverage row")
			seen[id] = true
		}
	}
	if len(seen) == 0 {
		return res, errors.New("empty parity coverage")
	}
	return res, nil
}

func checkWalkthrough(root string, parity bool) error {
	files, err := filepath.Glob(filepath.Join(root, "docs/security/walkthrough/*.md"))
	if err != nil || len(files) != 8 {
		return errors.New("require all eight threat walk-through files")
	}
	var problems []string
	count := 0
	seen := map[string]bool{}
	for _, path := range files {
		text, err := readFile("", path)
		if err != nil {
			return err
		}
		statusColumn := -1
		for _, row := range tableRows(text) {
			if row[0] == "ID" {
				statusColumn = slices.Index(row, "Status")
				continue
			}
			isBug := parityBugID.MatchString(row[0])
			if parity && !isBug || !parity && !strings.HasPrefix(row[0], "T-") && !strings.HasPrefix(row[0], "PRIV-") {
				continue
			}
			count++
			if seen[row[0]] {
				problems = append(problems, row[0]+": duplicate walk-through row")
			}
			seen[row[0]] = true
			if parity {
				group, number, _ := strings.Cut(row[0], "-")
				n, _ := strconv.Atoi(number)
				limit := map[string]int{"D1": 16, "D2": 14, "D3": 3, "E1": 7, "E2": 4, "E3": 27}[group]
				if n < 1 || n > limit {
					problems = append(problems, row[0]+": unknown D/E row")
				}
			}
			if statusColumn < 0 || statusColumn >= len(row) || !slices.Contains([]string{"mitigated", "accepted residual"}, row[statusColumn]) {
				problems = append(problems, row[0]+": gap or invalid status in "+filepath.Base(path))
			}
			if parity && (len(row) < 5 || !specID.MatchString(row[2]) || row[4] == "") {
				problems = append(problems, row[0]+": missing deciding spec/test")
			}
		}
	}
	if count == 0 {
		return errors.New("walk-through contains no matching rows")
	}
	// The parity bullets have stable positional IDs assigned by TASK-0148.
	if parity && count != 71 {
		problems = append(problems, fmt.Sprintf("want all 71 D/E rows, got %d", count))
	}
	return problemsError(problems)
}

func approval(text, id string) error {
	var matches [][]string
	for _, row := range tableRows(text) {
		if row[0] == id {
			matches = append(matches, row)
		}
	}
	if len(matches) != 1 || len(matches[0]) != 6 {
		return fmt.Errorf("%s: require exactly one six-column Jonas sign-off row", id)
	}
	r := matches[0]
	_, err := time.Parse("2006-01-02", r[5])
	if r[2] == "" || r[3] != "yes" || r[4] != "Jonas" || err != nil {
		return fmt.Errorf("%s: awaiting Jonas (evidence, yes, name Jonas and date YYYY-MM-DD required)", id)
	}
	return nil
}

func checkCI(root, dir, head string) error {
	if dir == "" {
		return errors.New("CI results missing: supply RESULTS with commit.txt and ac-results-JOB artifacts for HEAD")
	}
	commit, err := readFile(root, filepath.Join(dir, "commit.txt"))
	if err != nil {
		return err
	}
	if strings.TrimSpace(commit) != head {
		return errors.New("CI results commit differs from HEAD")
	}
	return nil
}

// The generated six-column accheck table retains its stable format: Jonas
// signs Name/Date once per manual AC there, with its evidence. The separate
// yes/no companion table was removed with the batched sign-off (report D
// P8, ADR-0049); accheck itself reports an unsigned row as awaiting Jonas.
func manualDecisions(text string) error {
	const begin = "<!-- accheck:manual:begin -->"
	const end = "<!-- accheck:manual:end -->"
	_, section, ok := strings.Cut(text, begin)
	if !ok {
		return errors.New("manual-AC checklist section missing")
	}
	section, _, ok = strings.Cut(section, end)
	if !ok {
		return errors.New("manual-AC checklist section incomplete")
	}
	var problems []string
	for _, row := range tableRows(section) {
		if !strings.HasPrefix(row[0], "SPEC-") {
			continue
		}
		if len(row) != 6 {
			problems = append(problems, row[0]+": malformed manual AC row")
			continue
		}
		_, dateErr := time.Parse("2006-01-02", row[5])
		if row[4] != "Jonas" || dateErr != nil || row[3] == "" {
			problems = append(problems, row[0]+": awaiting Jonas name/date/evidence")
		}
	}
	return problemsError(problems)
}

// Install budgets (report D C6, ADR-0049): 120 s to a usable panel and
// 300 s to a reachable Paper server are published targets. The gate is a
// clean install from the UI command, with the times and the measurement
// conditions recorded; only a gross regression, more than twice a target
// (240 s / 600 s), blocks. A time above its target prints a note.
var installTargets = []struct {
	name          string
	target, block time.Duration
}{{"panel usable", 2 * time.Minute, 4 * time.Minute}, {"Paper reachable", 5 * time.Minute, 10 * time.Minute}}

func checkFreshVM(root, path, head string) ([]string, error) {
	if path == "" {
		return nil, errors.New("fresh install evidence missing: supply FRESH_VM=.../report.md with sibling commit.txt (TASK-0201 milestones and measurement conditions)")
	}
	if err := checkCI(root, filepath.Dir(path), head); err != nil {
		return nil, err
	}
	text, err := readFile(root, path)
	if err != nil {
		return nil, err
	}
	if !strings.Contains(text, "**Result: passed**") {
		return nil, errors.New("fresh install run did not pass")
	}
	conditions := regexp.MustCompile(`(?m)\| ↳ Measurement conditions: ([^|]*[^|\s][^|]*)\|`).FindStringSubmatch(text)
	if len(conditions) != 2 {
		return nil, errors.New("fresh install evidence lacks its measurement conditions (hardware, link speed, mirror); times without conditions are not comparable")
	}
	var notes, problems []string
	for _, t := range installTargets {
		// TASK-0119's report marks panel installed, which does not prove
		// panel usable. TASK-0201 supplies the stronger milestones.
		m := regexp.MustCompile(`(?m)\| ↳ ` + regexp.QuoteMeta(t.name) + ` \| ([^|]+) \|`).FindStringSubmatch(text)
		if len(m) != 2 {
			problems = append(problems, "fresh install evidence lacks the "+t.name+" milestone (TASK-0201; an installed/running row is insufficient)")
			continue
		}
		d, err := time.ParseDuration(strings.TrimSpace(m[1]))
		switch {
		case err != nil || d <= 0:
			problems = append(problems, t.name+": invalid duration "+strings.TrimSpace(m[1]))
		case d > t.block:
			problems = append(problems, fmt.Sprintf("%s took %s: gross regression, more than twice the %s target", t.name, d, t.target))
		case d > t.target:
			notes = append(notes, fmt.Sprintf("note: %s took %s, above the %s target (not blocking below %s)", t.name, d, t.target, t.block))
		}
	}
	return notes, problemsError(problems)
}

// startPoint is one published release the candidate must upgrade from.
type startPoint struct{ version, commit string }

// startPointLine is "vVERSION SHA": only published versions are start
// points (report D C7, ADR-0049); the dev-build integration merges of the
// private history are not.
func readStartPoints(text string) ([]startPoint, error) {
	var points []startPoint
	seen := map[string]bool{}
	for _, line := range strings.Split(text, "\n") {
		fields := strings.Fields(line)
		if len(fields) == 0 || strings.HasPrefix(fields[0], "#") {
			continue
		}
		if len(fields) != 2 || !strings.HasPrefix(fields[0], "v") || !validVersion(strings.TrimPrefix(fields[0], "v")) || !commitPattern.MatchString(fields[1]) {
			return nil, fmt.Errorf("invalid upgrade start point %q: want a published version vX.Y.Z[-pre] and its full commit SHA", line)
		}
		if seen[fields[0]] || seen[fields[1]] {
			return nil, fmt.Errorf("duplicate upgrade start point %q", line)
		}
		seen[fields[0]], seen[fields[1]] = true, true
		points = append(points, startPoint{fields[0], fields[1]})
	}
	return points, nil
}

func checkUpgrade(root, head string, stable bool, run runner) ([]string, error) {
	starts, err := readFile(root, "test/upgrade/start-points.txt")
	if err != nil {
		return nil, err
	}
	points, err := readStartPoints(starts)
	if err != nil {
		return nil, err
	}
	// A stable release follows the published rc.1 → rc.2 path, so it needs
	// at least one published start point. Before the first published
	// version the gate runs between two locally built candidates and its
	// evidence says that no published start point exists yet.
	if len(points) == 0 && stable {
		return nil, errors.New("a stable release needs a published start point (the RC versions) in test/upgrade/start-points.txt")
	}
	files, err := filepath.Glob(filepath.Join(root, private(root, "docs/release/evidence/upgrade"), "*.md"))
	if err != nil {
		return nil, err
	}
	for _, path := range files {
		text, err := readFile("", path)
		if err != nil {
			return nil, err
		}
		meta, _, _ := strings.Cut(text, "\n## ")
		commit := metadata(meta, "Commit")
		if metadata(meta, "Exit code") != "0" || !sameEvidenceTree(commit, head, run) {
			continue
		}
		data, err := readFile("", strings.TrimSuffix(path, ".md")+".results.tsv")
		if err != nil {
			continue
		}
		results := parseTSV(data)
		ok := results["TestOldDaemonRefusedUntilUpgraded"] && results["CandidateSelfUpdateAndRollback"]
		for _, p := range points {
			ok = ok && results["ExpandOnly/"+p.version] && (results["Published/"+p.version] || results["ReinstallRequired/"+p.version])
		}
		if len(points) == 0 {
			ok = ok && results["NoPublishedStartPoint"]
		}
		if !ok {
			continue
		}
		if len(points) == 0 {
			return []string{"note: no published start point exists yet; upgrade evidence covers the candidate → candidate+1 self-update and both rollbacks between locally built candidates"}, nil
		}
		return nil, nil
	}
	return nil, errors.New("no successful upgrade evidence for this candidate with every published start point, old-daemon refusal, self-update and rollback")
}

func sameEvidenceTree(commit, head string, run runner) bool {
	return sameTree(commit, head, run, false)
}

// A gate writes its report after measuring a source commit. Permitting only
// these release records avoids requiring a commit to contain its own SHA.
// Product, test, tool and other documentation changes always invalidate it.
func sameReportTree(commit, head string, run runner) bool {
	return sameTree(commit, head, run, true)
}

func sameTree(commit, head string, run runner, releaseRecords bool) bool {
	if !commitPattern.MatchString(commit) {
		return false
	}
	if commit == head {
		return true
	}
	if _, err := run("git", "merge-base", "--is-ancestor", commit, head); err != nil {
		return false
	}
	diff, err := run("git", "diff", "--name-only", commit, head, "--")
	if err != nil {
		return false
	}
	for _, path := range strings.Fields(diff) {
		record := releaseRecords && slices.Contains([]string{"docs/release/perf.md", "docs/release/jonas-release-checklist.md", "docs/release/v1-criteria.md"}, path)
		if !strings.HasPrefix(path, "docs/release/evidence/") && !record {
			return false
		}
	}
	return true
}

func parseTSV(text string) map[string]bool {
	passed, blocked := map[string]bool{}, map[string]bool{}
	for _, line := range strings.Split(text, "\n") {
		if strings.HasPrefix(line, "#") || strings.TrimSpace(line) == "" {
			continue
		}
		f := strings.Split(line, "\t")
		if len(f) < 3 {
			continue
		}
		if f[0] != "github.com/halvo/halvo/test/upgrade" {
			continue
		}
		if f[2] == "pass" {
			passed[f[1]] = true
		} else {
			blocked[f[1]] = true
		}
	}
	for name := range blocked {
		delete(passed, name)
	}
	return passed
}

// The D/E proof bundle uses accheck's normalized TSV artifacts, with exact
// file and test identity. A skip/failure wins; an unrelated same-named test
// cannot prove a row. JSON is normalized by `accheck run` before collection.
func checkParityProofs(root, dir string) error {
	text, err := readFile(root, "docs/security/walkthrough/privacy-parity-bugs.md")
	if err != nil {
		return err
	}
	proofs, err := loadProofs(rootPath(root, dir))
	if err != nil {
		return err
	}
	var problems []string
	for _, row := range tableRows(text) {
		if !parityBugID.MatchString(row[0]) || len(row) < 5 {
			continue
		}
		// Proving test references are kept in their original text. Match Go
		// tests by package/name and JS tests by file/declaration line.
		cell := row[4]
		// TASK-0164 preserves the original proving-test cell as review
		// history. A re-checked fix is proved by the current evidence cell.
		if len(row) >= 10 && row[9] != "" {
			cell = row[9]
		}
		found := false
		for proof, pass := range proofs {
			where, name := proof.where, proof.name
			if !pass {
				continue
			}
			jobMatches := strings.Contains(cell, "["+proof.job+"]") || strings.Contains(cell, "CI `"+proof.job+"`") || strings.HasPrefix(proof.job, "e2e") && strings.Contains(cell, "[e2e*]")
			if !jobMatches {
				continue
			}
			if strings.HasSuffix(where, ".ts") || strings.HasSuffix(where, ".tsx") {
				file, line, _ := strings.Cut(name, ":")
				if file == "line" && regexp.MustCompile(regexp.QuoteMeta(where+":"+line)+`\b`).MatchString(cell) {
					found = true
				}
			} else if regexp.MustCompile(`\b` + regexp.QuoteMeta(name) + `\b`).MatchString(cell) {
				for _, path := range regexp.MustCompile(`\b(?:internal|tools|test)/[A-Za-z0-9_./-]+_test\.go`).FindAllString(cell, -1) {
					if filepath.ToSlash(filepath.Dir(path)) == where {
						found = true
					}
				}
			}
		}
		if !found {
			problems = append(problems, row[0]+": no passing normalized CI proof matches its test cell")
		}
	}
	return problemsError(problems)
}

type ciProof struct{ job, where, name string }

func loadProofs(dir string) (map[ciProof]bool, error) {
	proofs, blocked := map[ciProof]bool{}, map[ciProof]bool{}
	failedPackages := map[ciProof]bool{}
	err := filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || !strings.HasSuffix(path, ".tsv") {
			return nil
		}
		rel, err := filepath.Rel(dir, path)
		if err != nil {
			return err
		}
		parts := strings.Split(filepath.ToSlash(rel), "/")
		if len(parts) < 2 || !strings.HasPrefix(parts[0], "ac-results-") {
			return nil
		}
		job, _, _ := strings.Cut(strings.TrimPrefix(parts[0], "ac-results-"), "--")
		// The [go] proof class covers the jobs behind the lint and test gate.
		if job == "go-lint" || job == "go-attack" || strings.HasPrefix(job, "go-tests-") {
			job = "go"
		}
		if !slices.Contains([]string{"go", "web", "daemon-root", "restic-shared", "restic-panel", "restic-daemon-root", "dbhost", "systemd", "install-scripts"}, job) && !strings.HasPrefix(job, "e2e") {
			return nil
		}
		text, err := readFile("", path)
		if err != nil {
			return err
		}
		for _, line := range strings.Split(text, "\n") {
			if strings.HasPrefix(line, "#") || line == "" {
				continue
			}
			f := strings.Split(line, "\t")
			if len(f) < 3 {
				return fmt.Errorf("%s: malformed TSV", path)
			}
			if f[2] == "status" {
				continue
			}
			if !slices.Contains([]string{"pass", "fail", "skip"}, f[2]) {
				return fmt.Errorf("%s: invalid test status", path)
			}
			where := strings.TrimPrefix(f[0], "github.com/halvo/halvo/")
			name := f[1]
			if strings.HasSuffix(where, ".ts") || strings.HasSuffix(where, ".tsx") {
				if len(f) < 4 {
					continue
				}
				n, err := strconv.Atoi(f[3])
				if err != nil || n <= 0 {
					continue
				}
				name = "line:" + f[3]
			}
			key := ciProof{job, where, name}
			if name == "" && f[2] != "pass" {
				failedPackages[ciProof{job, where, ""}] = true
			}
			if f[2] == "pass" {
				proofs[key] = true
			} else {
				blocked[key] = true
			}
		}
		return nil
	})
	for key := range blocked {
		delete(proofs, key)
	}
	for key := range proofs {
		if failedPackages[ciProof{key.job, key.where, ""}] {
			delete(proofs, key)
		}
	}
	return proofs, err
}

func problemsError(problems []string) error {
	if len(problems) == 0 {
		return nil
	}
	slices.Sort(problems)
	return errors.New(strings.Join(slices.Compact(problems), "; "))
}
