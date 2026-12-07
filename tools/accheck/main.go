// Command accheck traces every acceptance criterion (AC) of every spec to
// the tests that prove it (SPEC-0015 D2, D15, D21–D24, AC-01).
//
// ACs are the **AC-NN[a-z]? (class)** tokens inside the "## Acceptance
// criteria" section of each spec (SPEC-*.md in the specs directory). A test proves an AC
// through the comment `AC: SPEC-NNNN AC-NN` (`//` or `#`) inside its body
// or directly above its declaration with only comment lines in between
// (D21); anywhere else, and in any other form, a mention does not count.
// test/ac-manual.yaml lists the ACs checked by hand; only Jonas approves
// them, in the release checklist (D23).
//
// The specs, the release checklist and the release evidence are internal
// notes (TASK-0324): each is read at the repository root, else under
// $HALVO_INTERNAL_DIR (default internal-notes). Missing specs fail the check
// unless the root has the public-export marker .halvo-public; only that
// export skips the check. `accheck run` never needs internal notes.
//
// Static mode (task lint) fails on unknown ACs, malformed references,
// invalid manual entries and ACs with neither a reference nor a manual
// entry, except the first report's list in test/ac-gaps.yaml (static).
//
// Results mode (-results DIR, the CI job ac-coverage) counts a reference
// only when its test passed in a job of the AC's class (D15, D22): DIR
// holds one directory per job leg (ac-results-<job>[--<leg>]) with
// results.tsv files of `accheck run`, go test -json, Playwright or Vitest
// JSON, or TAP of node --test or bats. It also reads the D24 evidence
// files of the release evidence (<kind>/) for the commit under check.
//
// -checklist regenerates the manual-AC table of the Jonas release
// checklist and keeps filled rows. -write-gaps rewrites test/ac-gaps.yaml
// from the current report.
//
// Usage:
//
//	accheck [-root .] [-v] [-report FILE] [-write-gaps] [-checklist]
//	accheck -results DIR [-commit REV] [-v] [-report FILE] [-write-gaps]
//	accheck run -name NAME -format gotest|playwright|vitest|node-tap [-C DIR] [-reporter R] -- COMMAND...
//
// Exit status: 0 clean, 1 findings, 2 usage or read error.
package main

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/halvo/halvo/tools/internal/notes"
)

// Config is the repository layout and the mode.
type Config struct {
	Root      string
	Specs     string
	Manual    string
	Gaps      string
	Checklist string
	Evidence  string

	Results string // results mode when set
	Commit  string // tree under check in results mode; default HEAD

	WriteChecklist bool
	WriteGaps      bool
	Report         string
	Verbose        bool

	// Same overrides the git tree check (tests).
	Same TreeCheck
}

// DefaultConfig is the repository layout.
func DefaultConfig(root string) Config {
	return Config{
		Root:      root,
		Specs:     "specs",
		Manual:    "test/ac-manual.yaml",
		Gaps:      "test/ac-gaps.yaml",
		Checklist: "docs/release/jonas-release-checklist.md",
		Evidence:  "docs/release/evidence",
	}
}

func main() {
	if len(os.Args) > 1 && os.Args[1] == "run" {
		os.Exit(runCommand(os.Args[2:], os.Stdout, os.Stderr))
	}
	cfg := DefaultConfig(".")
	fs := flag.NewFlagSet("accheck", flag.ContinueOnError)
	fs.StringVar(&cfg.Root, "root", cfg.Root, "repository root")
	fs.StringVar(&cfg.Results, "results", "", "results directory (results mode)")
	fs.StringVar(&cfg.Commit, "commit", "", "commit whose tree D24 evidence must name (default HEAD)")
	fs.BoolVar(&cfg.WriteChecklist, "checklist", false, "regenerate "+cfg.Checklist)
	fs.BoolVar(&cfg.WriteGaps, "write-gaps", false, "rewrite "+cfg.Gaps+" from this report")
	fs.StringVar(&cfg.Report, "report", "", "write the full report as Markdown to this file")
	fs.BoolVar(&cfg.Verbose, "v", false, "list every AC that is not covered, also allowed gaps")
	if err := fs.Parse(os.Args[1:]); err != nil {
		os.Exit(2)
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(os.Stderr, "accheck: unexpected argument %q\n", fs.Arg(0))
		os.Exit(2)
	}
	os.Exit(Main(cfg, os.Stdout, os.Stderr))
}

// ResolveInternal locates the internal notes of the layout: the specs
// directory, the release checklist and the evidence directory, each at the
// repository root first, then under the internal-notes directory. ok is
// false without the specs (public mode). A checklist or evidence directory
// found in neither place keeps its configured path.
func ResolveInternal(cfg Config) (Config, bool) {
	specs, ok := notes.Resolve(cfg.Root, cfg.Specs)
	if !ok {
		return cfg, false
	}
	cfg.Specs = specs
	if p, ok := notes.Resolve(cfg.Root, cfg.Checklist); ok {
		cfg.Checklist = p
	}
	if p, ok := notes.Resolve(cfg.Root, cfg.Evidence); ok {
		cfg.Evidence = p
	}
	return cfg, true
}

// Report is the outcome of a check.
type Report struct {
	Verdicts []Verdict
	Errors   []string
	Warnings []string
	Allowed  map[ACID]bool // missing ACs listed in the gaps file
}

// Main runs the check and prints the report; it returns the exit status.
func Main(cfg Config, stdout, stderr io.Writer) int {
	cfg, ok := ResolveInternal(cfg)
	if !ok {
		if code := notes.Missing(stdout, stderr, cfg.Root, "accheck"); code != 0 {
			return code
		}
		if cfg.Report != "" {
			if err := os.WriteFile(cfg.Report, []byte("internal notes not present: accheck skipped\n"), 0o644); err != nil { //nolint:gosec // report file, not a secret
				_, _ = fmt.Fprintf(stderr, "accheck: write report: %v\n", err)
				return 2
			}
		}
		return 0
	}
	rep, err := Check(cfg)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "accheck: %v\n", err)
		return 2
	}
	if cfg.WriteChecklist {
		// Written by Check; nothing to print beyond the report.
		_, _ = fmt.Fprintf(stdout, "accheck: wrote %s\n", cfg.Checklist)
	}
	if cfg.WriteGaps {
		_, _ = fmt.Fprintf(stdout, "accheck: wrote %s\n", cfg.Gaps)
	}
	printReport(stdout, rep, cfg)
	if cfg.Report != "" {
		if err := os.WriteFile(cfg.Report, []byte(markdownReport(rep, cfg)), 0o644); err != nil { //nolint:gosec // report file, not a secret
			_, _ = fmt.Fprintf(stderr, "accheck: write report: %v\n", err)
			return 2
		}
	}
	if len(rep.Errors) > 0 {
		return 1
	}
	return 0
}

// Check evaluates the tree. Findings go into the report; err is for input
// that could not be read at all.
func Check(cfg Config) (*Report, error) {
	rep := &Report{Allowed: map[ACID]bool{}}
	acs, problems, err := LoadSpecs(cfg.Root, cfg.Specs)
	if err != nil {
		return nil, err
	}
	rep.Errors = append(rep.Errors, problems...)
	known := map[ACID]AC{}
	for _, ac := range acs {
		known[ac.ID] = ac
	}

	scan, err := ScanTree(cfg.Root)
	if err != nil {
		return nil, err
	}
	rep.Errors = append(rep.Errors, scan.Problems...)
	for _, m := range scan.Malformed {
		rep.Errors = append(rep.Errors, m.String())
	}
	unrunFiles := map[string]int{}
	for _, r := range scan.Refs {
		where := fmt.Sprintf("%s:%d", r.File, r.Line)
		if _, ok := known[r.AC]; !ok {
			rep.Errors = append(rep.Errors, fmt.Sprintf("%s: unknown AC %s", where, r.AC))
			continue
		}
		switch {
		case !r.TestFile:
			rep.Warnings = append(rep.Warnings, fmt.Sprintf("%s: %s does not count: not in a test file (D21)", where, r.AC))
		case r.Test == nil:
			rep.Warnings = append(rep.Warnings, fmt.Sprintf("%s: %s does not count: not inside a test body or directly above a test declaration (D21)", where, r.AC))
		case !RunByCI(r.Test):
			unrunFiles[r.File]++
		}
	}
	// One warning per file: its references do not count (D15).
	for _, f := range sortedKeys(unrunFiles) {
		rep.Warnings = append(rep.Warnings, fmt.Sprintf("%s: %d AC references do not count: no CI job runs this file (D15)", f, unrunFiles[f]))
	}

	manual, problems, err := LoadManual(cfg.Root, cfg.Manual, known)
	if err != nil {
		return nil, err
	}
	rep.Errors = append(rep.Errors, problems...)
	approvals, problems, err := LoadApprovals(cfg.Root, cfg.Checklist, manual)
	if err != nil {
		return nil, err
	}
	rep.Errors = append(rep.Errors, problems...)
	gaps, problems, err := LoadGaps(cfg.Root, cfg.Gaps, known)
	if err != nil {
		return nil, err
	}
	rep.Errors = append(rep.Errors, problems...)

	in := Input{ACs: acs, Scan: scan, Manual: manual, Approvals: approvals}
	resultsMode := cfg.Results != ""
	if resultsMode {
		abs := pathMapper(cfg.Root)
		res, err := LoadResultsDir(cfg.Results, abs)
		if err != nil {
			return nil, err
		}
		rep.Warnings = append(rep.Warnings, res.Warnings...)
		same := cfg.Same
		if same == nil {
			same = gitTreeCheck(cfg.Root, cfg.Commit, cfg.Evidence)
		}
		ev, err := LoadEvidence(cfg.Root, cfg.Evidence, same)
		if err != nil {
			return nil, err
		}
		rep.Warnings = append(rep.Warnings, ev.Warnings...)
		in.Results = append(res.List, ev.List...)
	}
	var warnings []string
	rep.Verdicts, warnings = Evaluate(in, resultsMode)
	rep.Warnings = append(rep.Warnings, warnings...)

	var missing, newResults []ACID
	state := map[ACID]State{}
	for _, v := range rep.Verdicts {
		state[v.AC.ID] = v.State
		if v.State != Missing {
			continue
		}
		missing = append(missing, v.AC.ID)
		switch {
		case gaps.Static[v.AC.ID] || (resultsMode && gaps.Results[v.AC.ID]):
			rep.Allowed[v.AC.ID] = true
		default:
			rep.Errors = append(rep.Errors, fmt.Sprintf("%s:%d: %s (%s) is missing: %s", v.AC.File, v.AC.Line, v.AC.ID, v.AC.Class, strings.Join(v.Why, "; ")))
		}
		if resultsMode && !gaps.Static[v.AC.ID] {
			newResults = append(newResults, v.AC.ID)
		}
	}
	for _, ac := range acs {
		if gaps.Static[ac.ID] && state[ac.ID] != Missing {
			msg := fmt.Sprintf("%s: static gap %s is %s now; remove it", cfg.Gaps, ac.ID, state[ac.ID])
			if resultsMode {
				rep.Warnings = append(rep.Warnings, msg)
			} else {
				rep.Errors = append(rep.Errors, msg)
			}
		}
		if resultsMode && gaps.Results[ac.ID] && state[ac.ID] != Missing {
			rep.Warnings = append(rep.Warnings, fmt.Sprintf("%s: results gap %s is %s now; remove it", cfg.Gaps, ac.ID, state[ac.ID]))
		}
	}

	if cfg.WriteGaps {
		static, results := missing, sortedIDs(gaps.Results)
		if resultsMode {
			static, results = sortedIDs(gaps.Static), newResults
		}
		if err := WriteGaps(cfg.Root, cfg.Gaps, static, results); err != nil {
			return nil, err
		}
	}
	if cfg.WriteChecklist {
		if err := WriteChecklist(cfg.Root, cfg.Checklist, acs, manual); err != nil {
			return nil, err
		}
	}
	return rep, nil
}

func sortedKeys(m map[string]int) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func sortedIDs(set map[ACID]bool) []ACID {
	var ids []ACID
	for id := range set {
		ids = append(ids, id)
	}
	sortACIDs(ids)
	return ids
}

func sortACIDs(ids []ACID) {
	for i := 1; i < len(ids); i++ {
		for j := i; j > 0 && acLess(ids[j], ids[j-1]); j-- {
			ids[j], ids[j-1] = ids[j-1], ids[j]
		}
	}
}

func counts(vs []Verdict) (covered, awaiting, missing int) {
	for _, v := range vs {
		switch v.State {
		case Covered:
			covered++
		case AwaitingJonas:
			awaiting++
		default:
			missing++
		}
	}
	return
}

func printReport(out io.Writer, rep *Report, cfg Config) {
	var w strings.Builder
	defer func() { _, _ = io.WriteString(out, w.String()) }()
	for _, e := range rep.Errors {
		fmt.Fprintf(&w, "FAIL %s\n", e)
	}
	for _, e := range rep.Warnings {
		fmt.Fprintf(&w, "warn %s\n", e)
	}
	if cfg.Verbose {
		for _, v := range rep.Verdicts {
			if v.State == Covered {
				continue
			}
			mark := v.State.String()
			if rep.Allowed[v.AC.ID] {
				mark += " (gap)"
			}
			fmt.Fprintf(&w, "%-14s %s (%s) %s:%d", mark, v.AC.ID, v.AC.Class, v.AC.File, v.AC.Line)
			if len(v.Why) > 0 {
				fmt.Fprintf(&w, ": %s", strings.Join(v.Why, "; "))
			}
			fmt.Fprintln(&w)
		}
	}
	covered, awaiting, missing := counts(rep.Verdicts)
	mode := "static"
	if cfg.Results != "" {
		mode = "results"
	}
	fmt.Fprintf(&w, "accheck (%s): %d ACs: %d covered, %d awaiting Jonas, %d missing (%d allowed by %s); %d errors, %d warnings\n",
		mode, len(rep.Verdicts), covered, awaiting, missing, len(rep.Allowed), cfg.Gaps, len(rep.Errors), len(rep.Warnings))
}

// markdownReport lists every AC that is not covered as a finding.
func markdownReport(rep *Report, cfg Config) string {
	var b strings.Builder
	covered, awaiting, missing := counts(rep.Verdicts)
	mode := "static"
	if cfg.Results != "" {
		mode = "results"
	}
	fmt.Fprintf(&b, "# accheck report (%s mode)\n\n", mode)
	fmt.Fprintf(&b, "%d ACs: %d covered, %d awaiting Jonas, %d missing (%d allowed by `%s`).\n\n", len(rep.Verdicts), covered, awaiting, missing, len(rep.Allowed), cfg.Gaps)
	spec := ""
	for _, v := range rep.Verdicts {
		if v.State == Covered {
			continue
		}
		if v.AC.ID.Spec != spec {
			spec = v.AC.ID.Spec
			fmt.Fprintf(&b, "\n## %s\n\n| AC | Class | State | Why |\n|---|---|---|---|\n", spec)
		}
		fmt.Fprintf(&b, "| %s | %s | %s | %s |\n", v.AC.ID.ID, cell(v.AC.Class), v.State, cell(strings.Join(v.Why, "; ")))
	}
	if len(rep.Errors) > 0 {
		b.WriteString("\n## Errors\n\n")
		for _, e := range rep.Errors {
			fmt.Fprintf(&b, "- %s\n", e)
		}
	}
	if len(rep.Warnings) > 0 {
		b.WriteString("\n## Warnings\n\n")
		for _, e := range rep.Warnings {
			fmt.Fprintf(&b, "- %s\n", e)
		}
	}
	return b.String()
}

var hexRe = regexp.MustCompile(`^[0-9a-f]{7,40}$`)

// gitTreeCheck accepts an evidence commit that is the commit under check
// or whose diff to it touches only the evidence directory.
func gitTreeCheck(root, against, evidenceDir string) TreeCheck {
	if against == "" {
		against = "HEAD"
	}
	git := func(args ...string) (string, error) {
		cmd := exec.CommandContext(context.Background(), "git", append([]string{"-C", root}, args...)...) //nolint:gosec // fixed git verbs; the commit is checked against hexRe
		var out, errb bytes.Buffer
		cmd.Stdout, cmd.Stderr = &out, &errb
		if err := cmd.Run(); err != nil {
			return "", fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(errb.String()))
		}
		return strings.TrimSpace(out.String()), nil
	}
	return func(commit string) (bool, error) {
		if !hexRe.MatchString(commit) {
			return false, errors.New("not a commit hash")
		}
		head, err := git("rev-parse", "--verify", against+"^{commit}")
		if err != nil {
			return false, err
		}
		full, err := git("rev-parse", "--verify", commit+"^{commit}")
		if err != nil {
			return false, errors.New("unknown commit (shallow clone?)")
		}
		if full == head {
			return true, nil
		}
		// --no-renames: a file moved into the evidence directory is also a
		// change at its old path.
		names, err := git("-c", "core.quotePath=false", "diff", "--no-renames", "--name-only", full, head)
		if err != nil {
			return false, err
		}
		prefix := filepath.ToSlash(evidenceDir) + "/"
		for _, n := range strings.Split(names, "\n") {
			if n != "" && !strings.HasPrefix(n, prefix) {
				return false, nil
			}
		}
		return true, nil
	}
}
