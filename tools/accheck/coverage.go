package main

import (
	"fmt"
	"sort"
	"strconv"
	"strings"
)

// State of one AC (SPEC-0015 D23).
type State int

const (
	Covered State = iota
	AwaitingJonas
	Missing
)

func (s State) String() string {
	switch s {
	case Covered:
		return "covered"
	case AwaitingJonas:
		return "awaiting Jonas"
	default:
		return "missing"
	}
}

// Verdict is the evaluation of one AC.
type Verdict struct {
	AC    AC
	State State
	Why   []string // for a part that is not covered
}

// Input is everything the evaluation needs. Results nil is static mode.
type Input struct {
	ACs       []AC
	Scan      *Scan
	Manual    map[ACID]*ManualEntry
	Approvals map[ACID]Approval
	Results   []Result
}

// index finds the results of a test declaration.
type index struct {
	goTests map[string][]Result // pkg \x00 test
	jsLine  map[string][]Result // file \x00 line
	jsTitle map[string][]Result // file \x00 title
	bats    map[string][]Result // file \x00 title, file "" for bats TAP
	// batsTitles counts the scanned bats tests per title: a result without
	// a file matches only a title that is unique.
	batsTitles map[string]int
	warned     map[string]bool
	Warnings   []string
}

func newIndex(rs []Result, decls []*TestDecl) *index {
	ix := &index{goTests: map[string][]Result{}, jsLine: map[string][]Result{}, jsTitle: map[string][]Result{}, bats: map[string][]Result{}, batsTitles: map[string]int{}, warned: map[string]bool{}}
	jsFiles := map[string]bool{}
	for _, d := range decls {
		switch d.Kind {
		case "js":
			jsFiles[d.File] = true
		case "bats":
			ix.batsTitles[d.Name]++
		}
	}
	for _, r := range rs {
		switch {
		case r.Pkg != "":
			ix.goTests[r.Pkg+"\x00"+r.Test] = append(ix.goTests[r.Pkg+"\x00"+r.Test], r)
		case strings.HasSuffix(r.File, ".bats") || (r.File == "" && r.Bats):
			k := r.File + "\x00" + r.Test
			ix.bats[k] = append(ix.bats[k], r)
		case r.File == "":
			// No location and not from a bats run: matches nothing.
		default:
			r.File = resolveFile(r.File, jsFiles)
			if r.Line > 0 {
				k := r.File + "\x00" + strconv.Itoa(r.Line)
				ix.jsLine[k] = append(ix.jsLine[k], r)
			}
			if r.Test != "" {
				k := r.File + "\x00" + r.Test
				ix.jsTitle[k] = append(ix.jsTitle[k], r)
			}
		}
	}
	return ix
}

// resolveFile maps a reported path that is not repo-relative (another
// checkout root) to the one test file it ends with.
func resolveFile(p string, files map[string]bool) string {
	if files[p] {
		return p
	}
	var hit string
	for f := range files {
		if strings.HasSuffix(p, "/"+f) {
			if hit != "" {
				return p // ambiguous
			}
			hit = f
		}
	}
	if hit != "" {
		return hit
	}
	return p
}

func (ix *index) of(d *TestDecl) []Result {
	switch d.Kind {
	case "go":
		if d.Dynamic {
			return ix.dynamic(d)
		}
		return ix.goTests[d.Pkg+"\x00"+d.Name]
	case "js":
		if rs := ix.jsLine[d.File+"\x00"+strconv.Itoa(d.Line)]; len(rs) > 0 {
			return rs
		}
		if d.TitleLine != d.Line {
			if rs := ix.jsLine[d.File+"\x00"+strconv.Itoa(d.TitleLine)]; len(rs) > 0 {
				return rs
			}
		}
		if d.Name != "" {
			// Title matches are for results without a line (D24 results.tsv).
			var out []Result
			for _, r := range ix.jsTitle[d.File+"\x00"+d.Name] {
				if r.Line == 0 {
					out = append(out, r)
				}
			}
			return out
		}
	case "bats":
		out := append([]Result{}, ix.bats[d.File+"\x00"+d.Name]...)
		if fileless := ix.bats["\x00"+d.Name]; len(fileless) > 0 {
			if ix.batsTitles[d.Name] == 1 {
				out = append(out, fileless...)
			} else if !ix.warned[d.Name] {
				ix.warned[d.Name] = true
				ix.Warnings = append(ix.Warnings, fmt.Sprintf("bats test %q is in %d files and bats TAP names no file: its results do not count", d.Name, ix.batsTitles[d.Name]))
			}
		}
		return out
	}
	return nil
}

// dynamic is the result of a subtest with a computed name: per job, a pass
// only when the parent's subtests ran and every one passed.
func (ix *index) dynamic(d *TestDecl) []Result {
	base := d.Parent
	for base != nil && base.Dynamic {
		base = base.Parent
	}
	if base == nil {
		return nil
	}
	prefix := d.Pkg + "\x00" + base.Name + "/"
	worst := map[string]Result{}
	for k, rs := range ix.goTests {
		if !strings.HasPrefix(k, prefix) {
			continue
		}
		for _, r := range rs {
			key := r.Job
			if r.Evidence {
				key += "\x00evidence"
			}
			if w, ok := worst[key]; !ok || (w.Status == Pass && r.Status != Pass) {
				worst[key] = r
			}
		}
	}
	out := make([]Result, 0, len(worst))
	for _, r := range worst {
		r.Test = d.Name
		out = append(out, r)
	}
	sortResults(out)
	return out
}

// Evaluate decides every AC's state. A test part is covered by a reference
// (D21 position) in static mode, and in results mode only by a referencing
// test that passed in a job of the part's class (D15, D22). A manual part
// (M, D) is covered only by a manual entry; a manual entry also stands in
// for a test part. An entry without Jonas's current checklist row is
// "awaiting Jonas" (D23).
func Evaluate(in Input, results bool) ([]Verdict, []string) {
	byAC := map[ACID][]*TestDecl{}
	unrun := map[ACID][]string{}
	for _, r := range in.Scan.Refs {
		switch {
		case r.Test == nil:
		case !RunByCI(r.Test):
			unrun[r.AC] = append(unrun[r.AC], r.File)
		default:
			byAC[r.AC] = append(byAC[r.AC], r.Test)
		}
	}
	var ix *index
	if results {
		ix = newIndex(in.Results, in.Scan.Tests)
	}
	out := make([]Verdict, 0, len(in.ACs))
	for _, ac := range in.ACs {
		v := Verdict{AC: ac}
		entry := in.Manual[ac.ID]
		approval, approved := in.Approvals[ac.ID]
		approved = approved && approval.Current
		worse := func(s State) {
			if s > v.State {
				v.State = s
			}
		}
		// An AC with a manual part (M, D) needs its test parts proven by
		// tests: the entry covers only the manual parts (D22: one of each
		// class). An AC of test classes only may stand on a manual entry,
		// and the report says which test parts the entry stands in for.
		manualAC := ac.HasPart("M") || ac.HasPart("D")
		for _, p := range ac.Parts {
			if !p.Manual() && testCovered(p, byAC[ac.ID], ix) {
				continue
			}
			switch {
			case entry != nil && (p.Manual() || !manualAC):
				if !p.Manual() {
					v.Why = append(v.Why, fmt.Sprintf("(%s) stood in by the manual entry", p.Base))
				}
				if !approved {
					worse(AwaitingJonas)
				}
			default:
				worse(Missing)
				why := partWhy(p, byAC[ac.ID], unrun[ac.ID], ix)
				if entry != nil {
					why += fmt.Sprintf("; the manual entry covers only the %s part", manualParts(ac))
				}
				v.Why = append(v.Why, why)
			}
		}
		if v.State == AwaitingJonas && entry != nil {
			if _, filled := in.Approvals[ac.ID]; filled && !approval.Current {
				v.Why = append(v.Why, "the manual entry changed after Jonas's approval; he re-approves by clearing and refilling the row")
			}
		}
		out = append(out, v)
	}
	if ix != nil {
		return out, ix.Warnings
	}
	return out, nil
}

func testCovered(p Part, decls []*TestDecl, ix *index) bool {
	if ix == nil {
		return len(decls) > 0
	}
	for _, d := range decls {
		rs := ix.of(d)
		// CI wins over evidence: a test CI skipped or failed is not
		// covered by an evidence file that says it passed.
		ciNotPassed := false
		for _, r := range rs {
			ciNotPassed = ciNotPassed || (!r.Evidence && r.Status != Pass)
		}
		for _, r := range rs {
			if r.Status == Pass && p.Job(r.Job) && (!r.Evidence || !ciNotPassed) {
				return true
			}
		}
	}
	return false
}

func partWhy(p Part, decls []*TestDecl, unrun []string, ix *index) string {
	if p.Manual() {
		return fmt.Sprintf("(%s) needs a test/ac-manual.yaml entry", p.Base)
	}
	if len(decls) == 0 && len(unrun) > 0 {
		sort.Strings(unrun)
		return fmt.Sprintf("(%s) referenced only in tests no CI job runs (D15): %s", p.Base, strings.Join(dedup(unrun), ", "))
	}
	if len(decls) == 0 {
		return fmt.Sprintf("(%s) no reference in a test (D21) and no manual entry", p.Base)
	}
	if ix == nil {
		return ""
	}
	var seen []string
	for _, d := range uniqueDecls(decls) {
		rs := ix.of(d)
		if len(rs) == 0 {
			seen = append(seen, d.String()+": no result")
			continue
		}
		var st []string
		for _, r := range rs {
			st = append(st, r.Job+" "+string(r.Status))
		}
		sort.Strings(st)
		seen = append(seen, d.String()+": "+strings.Join(dedup(st), ", "))
	}
	return fmt.Sprintf("(%s) no passing referencing test in %s; %s", p.Base, p.JobsText, strings.Join(seen, "; "))
}

func uniqueDecls(ds []*TestDecl) []*TestDecl {
	seen := map[*TestDecl]bool{}
	var out []*TestDecl
	for _, d := range ds {
		if !seen[d] {
			seen[d] = true
			out = append(out, d)
		}
	}
	return out
}

func dedup(s []string) []string {
	var out []string
	for i, x := range s {
		if i == 0 || x != s[i-1] {
			out = append(out, x)
		}
	}
	return out
}

func manualParts(ac AC) string {
	var parts []string
	for _, p := range ac.Parts {
		if p.Manual() {
			parts = append(parts, p.Base)
		}
	}
	return strings.Join(parts, "+")
}

// StandsIn lists the test classes a manual entry stands in for: every test
// part of an AC without a manual part (F3); none otherwise.
func StandsIn(ac AC) []string {
	if ac.HasPart("M") || ac.HasPart("D") {
		return nil
	}
	var out []string
	for _, p := range ac.Parts {
		out = append(out, p.Base)
	}
	return out
}
