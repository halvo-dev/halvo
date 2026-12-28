package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// Status of one test in one run.
type Status string

const (
	Pass Status = "pass"
	Fail Status = "fail"
	Skip Status = "skip"
)

// Result is one test outcome of one CI job or D24 evidence run. Go results
// name the package and the top-level test; JS results the file and the
// line of the declaration (Playwright, Vitest, node:test), or the file and
// title; bats results only the title (bats TAP has no location).
type Result struct {
	Job    string
	Source string // the file it was read from
	Pkg    string // Go import path
	File   string // repo-relative where known
	Line   int
	Test   string
	Status Status
	// Bats marks a TAP result without a location from a stream without
	// YAML blocks (bats); only such results match bats tests by title.
	Bats bool
	// Evidence marks a D24 evidence result; a CI result of the same test
	// that is not a pass always wins over it.
	Evidence bool
}

// Results is the set of outcomes of a run.
type Results struct {
	List     []Result
	Warnings []string
}

// ---- go test -json ----------------------------------------------------

type goEvent struct {
	Action  string
	Package string
	Test    string
	Output  string
}

// readGoTestJSON reads `go test -json` output. Only top-level tests count:
// a reference belongs to its test function, which passes only when all its
// subtests pass.
func readGoTestJSON(r io.Reader) ([]Result, error) {
	col := &goCollector{final: map[[2]string]Status{}}
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 64*1024), 64*1024*1024)
	for sc.Scan() {
		line := bytes.TrimSpace(sc.Bytes())
		if len(line) == 0 || line[0] != '{' {
			continue // build output of older toolchains
		}
		var ev goEvent
		if err := json.Unmarshal(line, &ev); err != nil {
			return nil, fmt.Errorf("go test -json: %w", err)
		}
		col.add(ev)
	}
	if err := sc.Err(); err != nil {
		return nil, fmt.Errorf("go test -json: %w", err)
	}
	return col.results(), nil
}

// ---- Playwright JSON reporter --------------------------------------------

type pwReport struct {
	Config struct {
		RootDir string `json:"rootDir"`
	} `json:"config"`
	Suites []pwSuite `json:"suites"`
}

type pwSuite struct {
	File   string    `json:"file"`
	Specs  []pwSpec  `json:"specs"`
	Suites []pwSuite `json:"suites"`
}

type pwSpec struct {
	Title string   `json:"title"`
	File  string   `json:"file"`
	Line  int      `json:"line"`
	Tests []pwTest `json:"tests"`
}

type pwTest struct {
	ExpectedStatus string `json:"expectedStatus"`
	Status         string `json:"status"`
}

// readPlaywrightJSON reads the JSON reporter's output. A spec passes when
// one of its tests (projects) ended "expected" or "flaky" with expected
// status "passed"; fixme and skip are skips (test/e2e/harness/pending.ts).
func readPlaywrightJSON(data []byte, abs func(string) string) ([]Result, error) {
	var rep pwReport
	if err := json.Unmarshal(data, &rep); err != nil {
		return nil, fmt.Errorf("playwright json: %w", err)
	}
	var out []Result
	var walk func(s pwSuite)
	walk = func(s pwSuite) {
		for _, sp := range s.Specs {
			file := sp.File
			if file == "" {
				file = s.File
			}
			st := Skip
			for _, t := range sp.Tests {
				switch {
				case (t.Status == "expected" || t.Status == "flaky") && t.ExpectedStatus == "passed":
					st = Pass
				case t.Status == "unexpected" || (t.Status == "expected" && t.ExpectedStatus == "failed"):
					if st != Pass {
						st = Fail
					}
				}
			}
			out = append(out, Result{File: abs(filepath.Join(rep.Config.RootDir, file)), Line: sp.Line, Test: sp.Title, Status: st})
		}
		for _, c := range s.Suites {
			walk(c)
		}
	}
	for _, s := range rep.Suites {
		walk(s)
	}
	return out, nil
}

// ---- Vitest JSON reporter --------------------------------------------------

type vitestReport struct {
	TestResults []struct {
		Name             string `json:"name"`
		AssertionResults []struct {
			Title    string `json:"title"`
			Status   string `json:"status"`
			Location *struct {
				Line int `json:"line"`
			} `json:"location"`
		} `json:"assertionResults"`
	} `json:"testResults"`
}

func readVitestJSON(data []byte, abs func(string) string) ([]Result, error) {
	var rep vitestReport
	if err := json.Unmarshal(data, &rep); err != nil {
		return nil, fmt.Errorf("vitest json: %w", err)
	}
	var out []Result
	for _, f := range rep.TestResults {
		for _, a := range f.AssertionResults {
			st := Skip
			switch a.Status {
			case "passed":
				st = Pass
			case "failed":
				st = Fail
			}
			r := Result{File: abs(f.Name), Test: a.Title, Status: st}
			if a.Location != nil {
				r.Line = a.Location.Line
			}
			out = append(out, r)
		}
	}
	return out, nil
}

// ---- TAP (node --test, bats) ---------------------------------------------

var (
	tapLineRe      = regexp.MustCompile(`^(\s*)(not ok|ok)\b\s*\d*\s*(?:-\s+)?(.*)$`)
	tapDirectiveRe = regexp.MustCompile(`(?i)\s+#\s*(skip|todo)\b.*$`)
	tapLeadSkipRe  = regexp.MustCompile(`(?i)^#\s*(skip|todo)\b(\s*\([^)]*\))?\s*`)
	tapLocationRe  = regexp.MustCompile(`^\s*location:\s*'?(.+?)'?\s*$`)
	tapTypeRe      = regexp.MustCompile(`^\s*type:\s*'?(\w+)'?\s*$`)
)

// readTAP reads node --test (with YAML location blocks) and bats TAP. A
// `# SKIP` or `# TODO` directive is a skip; node's suites (type 'suite')
// are not tests.
func readTAP(r io.Reader, abs func(string) string) ([]Result, error) {
	var out []Result
	var cur *Result
	suite := false
	flush := func() {
		if cur != nil && !suite {
			out = append(out, *cur)
		}
		cur, suite = nil, false
	}
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 64*1024), 16*1024*1024)
	inYAML, sawYAML := false, false
	for sc.Scan() {
		line := sc.Text()
		trimmed := strings.TrimSpace(line)
		if inYAML {
			switch {
			case trimmed == "...":
				inYAML = false
			case cur != nil:
				if m := tapLocationRe.FindStringSubmatch(line); m != nil {
					cur.File, cur.Line = splitLocation(m[1], abs)
				} else if m := tapTypeRe.FindStringSubmatch(line); m != nil && m[1] == "suite" {
					suite = true
				}
			}
			continue
		}
		if trimmed == "---" && cur != nil {
			inYAML, sawYAML = true, true
			continue
		}
		m := tapLineRe.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		flush()
		desc := m[3]
		st := Pass
		if m[2] == "not ok" {
			st = Fail
		}
		if lead := tapLeadSkipRe.FindString(desc); lead != "" {
			st, desc = Skip, desc[len(lead):]
		} else if loc := tapDirectiveRe.FindStringIndex(desc); loc != nil {
			st, desc = Skip, desc[:loc[0]]
		}
		desc = strings.NewReplacer(`\#`, "#", `\\`, `\`).Replace(strings.TrimSpace(desc))
		cur = &Result{Test: desc, Status: st}
	}
	flush()
	if err := sc.Err(); err != nil {
		return nil, fmt.Errorf("tap: %w", err)
	}
	if !sawYAML {
		for i := range out {
			out[i].Bats = out[i].File == ""
		}
	}
	return out, nil
}

func splitLocation(loc string, abs func(string) string) (string, int) {
	loc = strings.TrimPrefix(loc, "file://")
	// path:line:column
	i := strings.LastIndexByte(loc, ':')
	if i < 0 {
		return abs(loc), 0
	}
	j := strings.LastIndexByte(loc[:i], ':')
	if j < 0 {
		n, _ := strconv.Atoi(loc[i+1:])
		return abs(loc[:i]), n
	}
	n, err := strconv.Atoi(loc[j+1 : i])
	if err != nil {
		return abs(loc), 0
	}
	return abs(loc[:j]), n
}

// ---- results.tsv (D24, and what `accheck run` writes) ----------------------

// readTSV reads "file or package, test, status[, line]" rows. Comment
// lines start with "#"; a header row has "status" in its third column.
func readTSV(r io.Reader) ([]Result, error) {
	var out []Result
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 64*1024), 16*1024*1024)
	for n := 1; sc.Scan(); n++ {
		line := strings.TrimRight(sc.Text(), "\r")
		if strings.TrimSpace(line) == "" || strings.HasPrefix(line, "#") {
			continue
		}
		f := strings.Split(line, "\t")
		if len(f) < 3 {
			return nil, fmt.Errorf("results.tsv line %d: want file or package, test, status[, line]", n)
		}
		if strings.EqualFold(f[2], "status") {
			continue
		}
		st := Status(strings.ToLower(strings.TrimSpace(f[2])))
		switch st {
		case "pass", "passed", "ok":
			st = Pass
		case "fail", "failed":
			st = Fail
		case "skip", "skipped":
			st = Skip
		default:
			return nil, fmt.Errorf("results.tsv line %d: unknown status %q", n, f[2])
		}
		r := Result{Test: f[1], Status: st}
		switch {
		case f[0] == batsTAPFile:
			r.Bats = true
		case isJSFile(f[0]) || strings.HasSuffix(f[0], ".bats") || f[0] == "":
			r.File = f[0]
		default:
			r.Pkg = f[0]
		}
		if len(f) > 3 && strings.TrimSpace(f[3]) != "" {
			l, err := strconv.Atoi(strings.TrimSpace(f[3]))
			if err != nil {
				return nil, fmt.Errorf("results.tsv line %d: bad line %q", n, f[3])
			}
			r.Line = l
		}
		out = append(out, r)
	}
	if err := sc.Err(); err != nil {
		return nil, fmt.Errorf("results.tsv: %w", err)
	}
	return out, nil
}

func isJSFile(p string) bool { return jsTestRe.MatchString(p) }

// batsTAPFile stands in the file column for a bats TAP result, which names
// no file, so the result still matches bats tests by title once it went
// through a results file (`accheck run -format bats-tap`, TASK-0431).
const batsTAPFile = "(bats TAP)"

// writeTSV writes results in the format readTSV reads.
func writeTSV(w io.Writer, rs []Result) error {
	bw := bufio.NewWriter(w)
	_, _ = fmt.Fprintln(bw, "# file or package\ttest\tstatus\tline")
	for _, r := range rs {
		where := r.Pkg
		if where == "" {
			where = r.File
		}
		if where == "" && r.Bats {
			where = batsTAPFile
		}
		line := ""
		if r.Line > 0 {
			line = strconv.Itoa(r.Line)
		}
		_, _ = fmt.Fprintf(bw, "%s\t%s\t%s\t%s\n", where, tsvField(r.Test), r.Status, line)
	}
	if err := bw.Flush(); err != nil {
		return fmt.Errorf("write results: %w", err)
	}
	return nil
}

func tsvField(s string) string {
	return strings.NewReplacer("\t", " ", "\n", " ", "\r", " ").Replace(s)
}

// ---- dispatch ---------------------------------------------------------------

// ReadResultFile reads one results file by its name and content: *.tsv,
// *.tap, or *.json/*.jsonl holding go test -json, Playwright or Vitest JSON.
func ReadResultFile(path string, abs func(string) string) ([]Result, error) {
	data, err := os.ReadFile(path) //nolint:gosec // a report the wrapper wrote
	if err != nil {
		return nil, fmt.Errorf("read results: %w", err)
	}
	switch strings.ToLower(filepath.Ext(path)) {
	case ".tsv":
		return readTSV(bytes.NewReader(data))
	case ".tap":
		return readTAP(bytes.NewReader(data), abs)
	case ".json", ".jsonl":
		return readJSONResults(data, abs)
	}
	return nil, errUnknownFormat
}

var errUnknownFormat = errors.New("not a results file")

func readJSONResults(data []byte, abs func(string) string) ([]Result, error) {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 {
		return nil, nil
	}
	// go test -json is one object per line, each with "Action".
	first, _, _ := bytes.Cut(trimmed, []byte("\n"))
	var probe map[string]json.RawMessage
	if json.Unmarshal(first, &probe) == nil {
		if _, ok := probe["Action"]; ok {
			return readGoTestJSON(bytes.NewReader(trimmed))
		}
	}
	if err := json.Unmarshal(trimmed, &probe); err != nil {
		return nil, fmt.Errorf("json results: %w", err)
	}
	if _, ok := probe["testResults"]; ok {
		return readVitestJSON(trimmed, abs)
	}
	if _, ok := probe["suites"]; ok {
		return readPlaywrightJSON(trimmed, abs)
	}
	return nil, errors.New("json results: neither go test -json, Playwright nor Vitest JSON")
}

// jobName derives the CI job from a results directory entry: the
// artifact "ac-results-<job>" or "ac-results-<job>--<matrix leg>".
func jobName(dir string) string {
	j := strings.TrimPrefix(dir, "ac-results-")
	if i := strings.Index(j, "--"); i >= 0 {
		j = j[:i]
	}
	return j
}

// verdictDir is the artifact with the verdict of the ci.yml run. It sits
// next to the job directories (docs/release/beta.md), holds no test results
// and is read by tools/attackcheck.
const verdictDir = "ci-verdict"

// LoadResultsDir reads every results file below dir. The first path
// element below dir names the job (ci.yml downloads one artifact per job
// leg into its own directory).
func LoadResultsDir(dir string, abs func(string) string) (*Results, error) {
	res := &Results{}
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(dir, path)
		if err != nil {
			return err
		}
		if d.IsDir() {
			if rel == verdictDir {
				return filepath.SkipDir
			}
			return nil
		}
		parts := strings.Split(filepath.ToSlash(rel), "/")
		if len(parts) < 2 {
			res.Warnings = append(res.Warnings, fmt.Sprintf("results: %s is not inside a job directory; ignored", rel))
			return nil
		}
		rs, err := ReadResultFile(path, abs)
		if errors.Is(err, errUnknownFormat) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("%s: %w", rel, err)
		}
		job := jobName(parts[0])
		for i := range rs {
			rs[i].Job, rs[i].Source = job, rel
		}
		res.List = append(res.List, rs...)
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("results %s: %w", dir, err)
	}
	return res, nil
}

// ---- D24 evidence files -----------------------------------------------------

var (
	evidenceNameRe   = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}(?:T[0-9:Z-]+)?-([0-9a-f]{7,40})\.md$`)
	evidenceCommitRe = regexp.MustCompile("(?im)^[\\s>*|-]*\\**commit\\**\\s*[:|]\\s*`?([0-9a-f]{7,40})`?")
	evidenceExitRe   = regexp.MustCompile("(?i)^[-*] \\**exit code\\**[\\t ]*:[\\t ]*`?([0-9]+)`?[\\t ]*$")
	fenceRe          = regexp.MustCompile("(?m)^```+[ \\t]*(\\S*)[ \\t]*$")
)

// TreeCheck reports whether a commit's tree is the one under check: the
// commit itself, or an ancestor whose difference touches only the evidence
// directory (an evidence file cannot name the commit that adds it).
type TreeCheck func(commit string) (bool, error)

// LoadEvidence reads <evidence dir>/<kind>/<UTC date>-<commit>.md
// files (D24). The kind is the job. The results come from a sibling
// <name>.results.tsv or <name>/results.tsv, or from a ```tsv fenced block
// in the file. A file whose commit is not the tree under check is ignored
// with a warning.
func LoadEvidence(root, dir string, same TreeCheck) (*Results, error) {
	res := &Results{}
	base := filepath.Join(root, dir)
	kinds, err := os.ReadDir(base)
	if errors.Is(err, fs.ErrNotExist) {
		return res, nil
	}
	if err != nil {
		return nil, fmt.Errorf("evidence: %w", err)
	}
	for _, k := range kinds {
		if !k.IsDir() {
			continue
		}
		if !EvidenceKinds[k.Name()] {
			res.Warnings = append(res.Warnings, fmt.Sprintf("%s/%s: evidence kind %q is not one of %s (D24: evidence only for classes no CI job runs); ignored",
				dir, k.Name(), k.Name(), strings.Join(sortedSet(EvidenceKinds), ", ")))
			continue
		}
		files, err := os.ReadDir(filepath.Join(base, k.Name()))
		if err != nil {
			return nil, fmt.Errorf("evidence: %w", err)
		}
		for _, f := range files {
			if f.IsDir() || filepath.Ext(f.Name()) != ".md" {
				continue
			}
			rel := filepath.ToSlash(filepath.Join(dir, k.Name(), f.Name()))
			rs, warn, err := readEvidence(filepath.Join(base, k.Name()), f.Name(), same)
			if err != nil {
				return nil, fmt.Errorf("%s: %w", rel, err)
			}
			if warn != "" {
				res.Warnings = append(res.Warnings, rel+": "+warn)
				continue
			}
			for i := range rs {
				rs[i].Job, rs[i].Source, rs[i].Evidence = evidenceJob(k.Name()), rel, true
			}
			res.List = append(res.List, rs...)
		}
	}
	return res, nil
}

func readEvidence(dir, name string, same TreeCheck) ([]Result, string, error) {
	data, err := os.ReadFile(filepath.Join(dir, name)) //nolint:gosec // an evidence file of the repository
	if err != nil {
		return nil, "", fmt.Errorf("read: %w", err)
	}
	text := string(data)
	if kind := filepath.Base(dir); e2eEvidenceJobs[kind] != "" {
		matches := evidenceExitCodes(text)
		if len(matches) != 1 || matches[0] != "0" {
			return nil, kind + " requires exactly one successful exit code (0); ignored", nil
		}
	}
	var commit string
	if m := evidenceCommitRe.FindStringSubmatch(text); m != nil {
		commit = m[1]
	}
	if m := evidenceNameRe.FindStringSubmatch(name); m != nil {
		switch {
		case commit == "":
			commit = m[1]
		case !strings.HasPrefix(commit, m[1]) && !strings.HasPrefix(m[1], commit):
			return nil, fmt.Sprintf("commit %s differs from the file name's %s; ignored", commit, m[1]), nil
		}
	}
	if commit == "" {
		return nil, "names no commit; ignored", nil
	}
	ok, err := same(commit)
	if err != nil {
		return nil, fmt.Sprintf("commit %s: %v; ignored", commit, err), nil
	}
	if !ok {
		return nil, fmt.Sprintf("commit %s differs from HEAD; ignored", commit), nil
	}
	stem := strings.TrimSuffix(name, ".md")
	for _, side := range []string{stem + ".results.tsv", filepath.Join(stem, "results.tsv")} {
		f, err := os.Open(filepath.Join(dir, side)) //nolint:gosec // an evidence file of the repository
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, "", fmt.Errorf("open: %w", err)
		}
		rs, err := readTSV(f)
		_ = f.Close()
		return rs, "", err
	}
	if block, ok := tsvBlock(text); ok {
		rs, err := readTSV(strings.NewReader(block))
		return rs, "", err
	}
	return nil, "holds no results.tsv; ignored", nil
}

// evidenceExitCodes returns the exit-code metadata fields of an evidence
// file (TASK-0431). The authoritative field is a top-level list item
// "- Exit code: N" in the metadata block before the first ATX heading.
// Quoted text never counts: indented and fenced code blocks (CommonMark: a
// fence closes only with the same character and at least its length) and
// block quotes, where a run's log reports the exit codes of its commands.
// The harness reports open with one document title (a level-1 ATX heading
// with text) on the first non-blank line; that title does not end the
// metadata block, any later heading does.
func evidenceExitCodes(text string) []string {
	var codes []string
	var fence string // the opening fence run while inside a fenced block
	first := true    // no non-blank line seen yet
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSuffix(line, "\r")
		if first && strings.TrimSpace(line) != "" {
			first = false
			if evidenceTitleRe.MatchString(line) {
				continue
			}
		}
		if fence != "" {
			if closesFence(line, fence) {
				fence = ""
			}
			continue
		}
		if f := openingFence(line); f != "" {
			fence = f
			continue
		}
		if atxHeadingRe.MatchString(line) {
			break
		}
		if m := evidenceExitRe.FindStringSubmatch(line); m != nil {
			codes = append(codes, m[1])
		}
	}
	return codes
}

// atxHeadingRe is an ATX heading (CommonMark 0.31.2 § 4.2): up to three
// spaces, one to six #, then a space, a tab or the end of the line.
var atxHeadingRe = regexp.MustCompile(`^ {0,3}#{1,6}(?:[ \t]|$)`)

// evidenceTitleRe is a level-1 ATX heading with text, the document title of
// a harness report ("# Upgrade evidence").
var evidenceTitleRe = regexp.MustCompile(`^ {0,3}#[ \t]+\S`)

// openingFence returns the backtick or tilde run that opens a fenced code
// block on this line (at most three spaces of indentation), or "".
func openingFence(line string) string {
	rest := strings.TrimLeft(line, " ")
	if len(line)-len(rest) > 3 || rest == "" || (rest[0] != '`' && rest[0] != '~') {
		return ""
	}
	n := len(rest) - len(strings.TrimLeft(rest, rest[:1]))
	if n < 3 || (rest[0] == '`' && strings.Contains(rest[n:], "`")) {
		return ""
	}
	return rest[:n]
}

// closesFence reports whether the line closes a block opened by fence: the
// same character, at least as many, nothing but spaces after.
func closesFence(line, fence string) bool {
	rest := strings.TrimLeft(line, " ")
	if len(line)-len(rest) > 3 {
		return false
	}
	run := strings.TrimLeft(rest, fence[:1])
	return len(rest)-len(run) >= len(fence) && strings.TrimSpace(run) == ""
}

// tsvBlock returns the content of the first ```tsv (or ```results.tsv)
// fenced block.
func tsvBlock(text string) (string, bool) {
	locs := fenceRe.FindAllStringSubmatchIndex(text, -1)
	for i := 0; i+1 < len(locs); i++ {
		info := text[locs[i][2]:locs[i][3]]
		if info != "tsv" && info != "results.tsv" {
			continue
		}
		return text[locs[i][1]:locs[i+1][0]], true
	}
	return "", false
}

// pathMapper makes reported paths repo-relative: absolute paths below the
// root lose the root; others stay and are matched by suffix later.
func pathMapper(root string) func(string) string {
	absRoot, err := filepath.Abs(root)
	if err != nil {
		absRoot = root
	}
	if r, err := filepath.EvalSymlinks(absRoot); err == nil {
		absRoot = r
	}
	return func(p string) string {
		if p == "" {
			return ""
		}
		if filepath.IsAbs(p) {
			cand := []string{p}
			if r, err := filepath.EvalSymlinks(p); err == nil {
				cand = append(cand, r)
			}
			for _, c := range cand {
				if rel, err := filepath.Rel(absRoot, c); err == nil && !strings.HasPrefix(rel, "..") {
					return filepath.ToSlash(rel)
				}
			}
		}
		return filepath.ToSlash(p)
	}
}

// sortResults orders results for stable output.
func sortResults(rs []Result) {
	sort.SliceStable(rs, func(i, j int) bool {
		a, b := rs[i], rs[j]
		if a.Pkg+a.File != b.Pkg+b.File {
			return a.Pkg+a.File < b.Pkg+b.File
		}
		if a.Line != b.Line {
			return a.Line < b.Line
		}
		return a.Test < b.Test
	})
}

// EvidenceKinds are the D24 evidence kinds accheck reads: the heavy runs
// and the classes no ci.yml job runs (SPEC-0015 D22, D24). TASK-0214 also
// permits the expensive fresh-vm job outside CI; other CI jobs cannot be
// replaced by evidence. CI failures/skips still take precedence.
// install-scripts left this list when TASK-0119 added the CI job of that name.
// TASK-0431: upgrade is `task test:upgrade`, which D24 runs outside CI and
// SPEC-0015 AC-07 (E) names as its evidence.
var EvidenceKinds = map[string]bool{
	"repro": true, "release-build": true, "perf-smoke": true,
	"systemd": true, "e2e-eggs": true,
	"fresh-vm": true, "upgrade": true,
}

// e2eEvidenceJobs are the evidence kinds that stand for an E job of their
// own (an e2e* job of the class table). Their file must record exactly one
// exit code, 0: a run that failed proves nothing, whatever its rows say.
var e2eEvidenceJobs = map[string]string{
	"fresh-vm": "e2e-fresh-vm",
	"upgrade":  "e2e-upgrade",
}

// evidenceJob is the job an evidence kind stands for in the class table.
func evidenceJob(kind string) string {
	if job := e2eEvidenceJobs[kind]; job != "" {
		return job
	}
	return kind
}

func sortedSet(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
