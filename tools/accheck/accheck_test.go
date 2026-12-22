package main

// SPEC-0015 AC-01 (TASK-0139). The fixture repository testdata/repo has one AC per case of SPEC-0015
// AC-01 (the fixture's SPEC-0101 says which); testdata/results holds the
// CI results of a run (one directory per job leg) in every format the
// readers take.

import (
	"bytes"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"

	"github.com/halvo/halvo/tools/internal/notes"
)

// copyTree copies a fixture into a temporary directory the test may change.
func copyTree(t *testing.T, src string) string {
	t.Helper()
	dst := t.TempDir()
	err := filepath.WalkDir(src, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		if d.IsDir() {
			return os.MkdirAll(filepath.Join(dst, rel), 0o750)
		}
		data, err := os.ReadFile(path) //nolint:gosec // a fixture file
		if err != nil {
			return err
		}
		return os.WriteFile(filepath.Join(dst, rel), data, 0o600) //nolint:gosec // a fixture copy under t.TempDir
	})
	if err != nil {
		t.Fatal(err)
	}
	return dst
}

// writeTree writes files (path -> content) into a temporary directory.
func writeTree(t *testing.T, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	for p, c := range files {
		full := filepath.Join(root, p)
		if err := os.MkdirAll(filepath.Dir(full), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(c), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

// fixture copies testdata/repo and lets Jonas approve AC-12 and AC-22 in a
// generated checklist (AC-21 stays unapproved).
func fixture(t *testing.T) string {
	t.Helper()
	root := copyTree(t, "testdata/repo")
	cfg := fixtureConfig(root)
	cfg.WriteChecklist = true
	if _, err := Check(cfg); err != nil {
		t.Fatal(err)
	}
	approve(t, root, cfg.Checklist, "SPEC-0101 AC-12", "SPEC-0101 AC-22")
	return root
}

func approve(t *testing.T, root, path string, ids ...string) {
	t.Helper()
	full := filepath.Join(root, path)
	data, err := os.ReadFile(full) //nolint:gosec // a fixture file
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(string(data), "\n")
	for _, id := range ids {
		found := false
		for i, l := range lines {
			if strings.HasPrefix(l, "| "+id+" |") {
				lines[i] = strings.TrimSuffix(l, "|  |  |") + "| Jonas | 2026-11-27 |"
				found = true
			}
		}
		if !found {
			t.Fatalf("no checklist row for %s", id)
		}
	}
	if err := os.WriteFile(full, []byte(strings.Join(lines, "\n")), 0o600); err != nil { //nolint:gosec // a fixture file under t.TempDir
		t.Fatal(err)
	}
}

func fixtureConfig(root string) Config {
	cfg := DefaultConfig(root)
	cfg.Same = func(commit string) (bool, error) { return strings.HasPrefix("abc1234def5678", commit), nil }
	return cfg
}

func states(rep *Report) map[string][]string {
	out := map[string][]string{}
	for _, v := range rep.Verdicts {
		out[v.State.String()] = append(out[v.State.String()], v.AC.ID.ID)
	}
	return out
}

func ids(s string) []string { return strings.Fields(s) }

// AC: SPEC-0015 AC-01
func TestStaticMode(t *testing.T) {
	root := fixture(t)
	rep, err := Check(fixtureConfig(root))
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Errors) != 0 {
		t.Fatalf("errors: %q", rep.Errors)
	}
	want := map[string][]string{
		"covered":        ids("AC-01 AC-02 AC-04 AC-05 AC-06 AC-07 AC-11 AC-12 AC-13 AC-14 AC-15 AC-16 AC-17 AC-18 AC-19 AC-20 AC-22 AC-23 AC-24 AC-25 AC-26 AC-27 AC-30a"),
		"awaiting Jonas": ids("AC-21"),
		"missing":        ids("AC-03 AC-08 AC-09 AC-10 AC-28"),
	}
	if got := states(rep); !reflect.DeepEqual(got, want) {
		t.Errorf("states:\n got %v\nwant %v", got, want)
	}
	// Outside a test (D21): in a helper, in TestMain, after a blank line and
	// in a file that is not a test file.
	wantWarn := []string{
		"internal/a/a.go:5: SPEC-0101 AC-09 does not count: not in a test file (D21)",
		"internal/a/a_test.go:9: SPEC-0101 AC-08 does not count: not inside a test body or directly above a test declaration (D21)",
		"internal/a/a_test.go:22: SPEC-0101 AC-03 does not count: not inside a test body or directly above a test declaration (D21)",
		"internal/a/a_test.go:40: SPEC-0101 AC-08 does not count: not inside a test body or directly above a test declaration (D21)",
		"web/app/e2e/x.mock.spec.ts: 1 AC references do not count: no CI job runs this file (D15)",
	}
	if !reflect.DeepEqual(rep.Warnings, wantWarn) {
		t.Errorf("warnings:\n got %q\nwant %q", rep.Warnings, wantWarn)
	}
	for _, v := range rep.Verdicts {
		if v.AC.ID.ID == "AC-28" && !strings.Contains(strings.Join(v.Why, ";"), "referenced only in tests no CI job runs (D15): web/app/e2e/x.mock.spec.ts") {
			t.Errorf("AC-28 why: %q", v.Why)
		}
	}
	// The ACs outside "## Acceptance criteria" are not ACs.
	for _, v := range rep.Verdicts {
		if v.AC.ID.ID == "AC-98" || v.AC.ID.ID == "AC-99" {
			t.Errorf("%s read from outside the section", v.AC.ID)
		}
	}
}

// AC: SPEC-0015 AC-01
func TestResultsMode(t *testing.T) {
	root := fixture(t)
	cfg := fixtureConfig(root)
	cfg.Results = "testdata/results"
	rep, err := Check(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Errors) != 0 {
		t.Fatalf("errors: %q", rep.Errors)
	}
	want := map[string][]string{
		// AC-11: U in go and I in a root job; AC-14: a flaky pass counts;
		// AC-17: W in web and E in e2e; AC-19: the perf-smoke evidence of
		// HEAD; AC-23: restic-daemon-root although daemon-root skipped it.
		"covered":        ids("AC-01 AC-02 AC-11 AC-12 AC-14 AC-16 AC-17 AC-18 AC-19 AC-22 AC-23 AC-24 AC-26 AC-27 AC-30a"),
		"awaiting Jonas": ids("AC-21"),
		// AC-04 skipped, AC-05 failed, AC-06 no job runs it, AC-07 and
		// AC-25 passed in a job of another class, AC-13 not in e2e-eggs,
		// AC-15 fixme, AC-20 only evidence of another commit.
		"missing": ids("AC-03 AC-04 AC-05 AC-06 AC-07 AC-08 AC-09 AC-10 AC-13 AC-15 AC-20 AC-25 AC-28"),
	}
	if got := states(rep); !reflect.DeepEqual(got, want) {
		t.Errorf("states:\n got %v\nwant %v", got, want)
	}
	for _, w := range []string{
		"results: stray.json is not inside a job directory; ignored",
		"docs/release/evidence/repro/2026-11-26-0ddba11.md: commit 0ddba11 differs from HEAD; ignored",
	} {
		if !contains(rep.Warnings, w) {
			t.Errorf("missing warning %q in %q", w, rep.Warnings)
		}
	}
	why := map[string]string{}
	for _, v := range rep.Verdicts {
		why[v.AC.ID.ID] = strings.Join(v.Why, "; ")
	}
	for id, sub := range map[string]string{
		"AC-04": "go skip",
		"AC-05": "go fail",
		"AC-06": "TestNotRun (internal/b/b_test.go:5): no result",
		"AC-07": "(W) no passing referencing test in web",
		"AC-13": "(E) no passing referencing test in e2e-eggs",
		"AC-25": "(I) no passing referencing test in systemd",
	} {
		if !strings.Contains(why[id], sub) {
			t.Errorf("%s: why %q does not contain %q", id, why[id], sub)
		}
	}
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

func TestClassCResultsWithInternalNotes(t *testing.T) {
	root := writeTree(t, map[string]string{
		"go.mod":                     "module example.com/fixture\n\ngo 1.27.0\n",
		"specs/SPEC-0101-fixture.md": "## Acceptance criteria\n\n- **AC-01 (C)** Contract fixture.\n",
		"tools/gen/contract_test.go": `package gen
import "testing"
// AC: SPEC-0101 AC-01
func TestContract(t *testing.T) {}
`,
		"results/ac-results-go-tests-3/go.tsv": "example.com/fixture/tools/gen\tTestContract\tskip\n",
	})
	cfg := fixtureConfig(root)
	cfg.Results = filepath.Join(root, "results")
	assertVerdict := func(want State) {
		t.Helper()
		rep, err := Check(cfg)
		if err != nil {
			t.Fatal(err)
		}
		if len(rep.Verdicts) != 1 || rep.Verdicts[0].State != want {
			t.Fatalf("want %s, got %+v", want, rep.Verdicts)
		}
	}
	assertVerdict(Missing)

	dir := filepath.Join(cfg.Results, "ac-results-go-tests-3--internal-notes")
	if err := os.Mkdir(dir, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "spec-contracts.tsv"),
		[]byte("example.com/fixture/tools/gen\tTestContract\tpass\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	assertVerdict(Covered)
}

// AC: SPEC-0015 AC-01
func TestMissingWithoutGapsFails(t *testing.T) {
	root := fixture(t)
	if err := os.Remove(filepath.Join(root, "test/ac-gaps.yaml")); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if code := Main(fixtureConfig(root), &out, &out); code != 1 {
		t.Fatalf("exit %d, want 1:\n%s", code, out.String())
	}
	for _, id := range ids("AC-03 AC-08 AC-09 AC-10 AC-28") {
		if !strings.Contains(out.String(), "SPEC-0101 "+id+" (") {
			t.Errorf("%s not reported:\n%s", id, out.String())
		}
	}
	if strings.Contains(out.String(), "SPEC-0101 AC-21 (") {
		t.Errorf("awaiting Jonas must not fail task lint:\n%s", out.String())
	}
}

// AC: SPEC-0015 AC-01
func TestStaleGapFails(t *testing.T) {
	root := fixture(t)
	gaps := "static:\n  - SPEC-0101 AC-01\n  - SPEC-0101 AC-03\n  - SPEC-0101 AC-08\n  - SPEC-0101 AC-09\n  - SPEC-0101 AC-10\n  - SPEC-0101 AC-28\n  - SPEC-0101 AC-77\nresults: []\n"
	if err := os.WriteFile(filepath.Join(root, "test/ac-gaps.yaml"), []byte(gaps), 0o600); err != nil {
		t.Fatal(err)
	}
	rep, err := Check(fixtureConfig(root))
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"test/ac-gaps.yaml: static: unknown AC SPEC-0101 AC-77",
		"test/ac-gaps.yaml: static gap SPEC-0101 AC-01 is covered now; remove it",
	}
	if !reflect.DeepEqual(rep.Errors, want) {
		t.Errorf("errors:\n got %q\nwant %q", rep.Errors, want)
	}
}

func TestWriteGaps(t *testing.T) {
	root := fixture(t)
	cfg := fixtureConfig(root)
	cfg.WriteGaps = true
	cfg.Results = "testdata/results"
	if _, err := Check(cfg); err != nil {
		t.Fatal(err)
	}
	cfg.WriteGaps, cfg.Results = false, ""
	rep, err := Check(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Errors) != 0 {
		t.Fatalf("errors after -write-gaps: %q", rep.Errors)
	}
	data, err := os.ReadFile(filepath.Join(root, "test/ac-gaps.yaml")) //nolint:gosec // a fixture file
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "results:\n  - SPEC-0101 AC-04\n") {
		t.Errorf("results section not written:\n%s", data)
	}
}

// AC: SPEC-0015 AC-01
func TestUnknownMalformedAndInformal(t *testing.T) {
	root := writeTree(t, map[string]string{
		"go.mod": "module example.com/x\n",
		"specs/SPEC-0201-x.md": "## Acceptance criteria\n\n" +
			"- **AC-01 (U)** one.\n- **AC-02 (Q)** unknown class.\n- **AC-03 (E, offline)** unknown annotation.\n- **AC-01 (U)** again.\n",
		"specs/SPEC-0202-none.md": "## Decisions\n\nNo AC section.\n",
		"x/x_test.go": `package x

import "testing"

func TestX(t *testing.T) {
	// AC: SPEC-0201 AC-01
	// AC: SPEC-0201 AC-09
	// AC: SPEC-0999 AC-01
	// AC: SPEC-201 AC-01
	// AC: SPEC-0201 AC-01, AC-02
	//AC:SPEC-0201 AC-01
	// SPEC-0201 AC-01 informal
	// AC 1
}
`,
		"x/y.spec.ts":  "test(\"y\", () => {\n  // AC: SPEC-0201 AC-01 trailing words are fine\n  // AC: SPEC-0201 AC-01 see also AC-02\n});\n",
		"scripts/s.sh": "#!/bin/sh\n# AC: SPEC-0201 AC-07\n",
	})
	rep, err := Check(DefaultConfig(root))
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		`specs/SPEC-0201-x.md:4: SPEC-0201 AC-02: unknown class "Q"`,
		`specs/SPEC-0201-x.md:5: SPEC-0201 AC-03: unknown annotation "offline" in class "E, offline"`,
		`specs/SPEC-0201-x.md:6: duplicate SPEC-0201 AC-01 (first at line 3)`,
		`specs/SPEC-0202-none.md: no "## Acceptance criteria" section`,
		`x/x_test.go:9: malformed AC reference "AC: SPEC-201 AC-01": the only form is "AC: SPEC-NNNN AC-NN"`,
		`x/x_test.go:10: malformed AC reference "AC: SPEC-0201 AC-01, AC-02": the only form is "AC: SPEC-NNNN AC-NN"`,
		`x/x_test.go:11: malformed AC reference "AC:SPEC-0201 AC-01": the only form is "AC: SPEC-NNNN AC-NN"`,
		`x/y.spec.ts:3: malformed AC reference "AC: SPEC-0201 AC-01 see also AC-02": one reference per comment line`,
		`scripts/s.sh:2: unknown AC SPEC-0201 AC-07`,
		`x/x_test.go:7: unknown AC SPEC-0201 AC-09`,
		`x/x_test.go:8: unknown AC SPEC-0999 AC-01`,
	}
	sort.Strings(want)
	got := append([]string{}, rep.Errors...)
	sort.Strings(got)
	if !reflect.DeepEqual(got, want) {
		t.Errorf("errors:\n got %q\nwant %q", got, want)
	}
	if st := states(rep); !reflect.DeepEqual(st["covered"], ids("AC-01")) {
		t.Errorf("states %v", st)
	}
}

// AC: SPEC-0015 AC-01
func TestParseClass(t *testing.T) {
	type leg struct {
		base string
		job  string
		ok   bool
	}
	cases := []struct {
		class string
		legs  []leg
	}{
		{"U", []leg{{"U", "go", true}, {"U", "restic-shared", false}}},
		{"C", []leg{{"C", "go", true}, {"C", "web", false}}},
		{"F", []leg{{"F", "go", true}}},
		{"I", []leg{{"I", "go", true}, {"I", "restic-shared", true}, {"I", "restic-panel", true}, {"I", "dbhost", true}, {"I", "daemon-root", false}}},
		{"I root", []leg{{"I root", "daemon-root", true}, {"I root", "restic-daemon-root", true}, {"I root", "go", false}}},
		{"W", []leg{{"W", "web", true}, {"W", "e2e", false}}},
		{"E", []leg{{"E", "e2e", true}, {"E", "e2e-tiers", true}, {"E", "e2e-eggs", false}, {"E", "web", false}}},
		{"S", []leg{{"S", "install-scripts", true}, {"S", "go", false}}},
		{"B", []leg{{"B", "repro", true}, {"B", "release-build", true}, {"B", "go", false}}},
		{"P", []leg{{"P", "perf-smoke", true}, {"P", "go", false}}},
		{"M", []leg{{"M", "", false}}},
		{"D", []leg{{"D", "", false}}},
		{"E, online", []leg{{"E", "e2e-eggs", true}, {"E", "e2e", false}}},
		{"I, systemd container", []leg{{"I", "systemd", true}, {"I", "go", false}}},
		{"I, `halvo_root`", []leg{{"I", "daemon-root", true}, {"I", "go", false}}},
		{"U+I, `halvo_root`", []leg{{"U", "go", true}, {"I", "restic-daemon-root", true}, {"I", "go", false}}},
		{"I root, ≥ 4 CPUs", []leg{{"I root", "daemon-root", true}}},
		{"I, TASK-0032", []leg{{"I", "dbhost", true}}},
		{"I, TASK-0032 and TASK-0033", []leg{{"I", "go", true}}},
		{"U+I", []leg{{"U", "go", true}, {"I", "restic-panel", true}}},
		{"C+M", []leg{{"C", "go", true}, {"M", "", false}}},
		{"U+F", []leg{{"U", "go", true}, {"F", "go", true}}},
		{"W+E", []leg{{"W", "web", true}, {"E", "e2e-parity", true}}},
		{"I+E", []leg{{"I", "go", true}, {"E", "e2e", true}}},
		{"C+I", []leg{{"C", "go", true}, {"I", "dbhost", true}}},
		{"I+C", []leg{{"I", "dbhost", true}, {"C", "go", true}}},
		{"U+I root", []leg{{"U", "go", true}, {"I root", "daemon-root", true}}},
	}
	for _, c := range cases {
		parts, err := ParseClass(c.class)
		if err != nil {
			t.Errorf("%q: %v", c.class, err)
			continue
		}
		for _, l := range c.legs {
			var p *Part
			for i := range parts {
				if parts[i].Base == l.base {
					p = &parts[i]
				}
			}
			if p == nil {
				t.Errorf("%q: no %s part", c.class, l.base)
				continue
			}
			if got := !p.Manual() && p.Job(l.job); got != l.ok {
				t.Errorf("%q: %s in job %q = %v, want %v", c.class, l.base, l.job, got, l.ok)
			}
		}
	}
	for _, bad := range []string{"X", "U+", "I root+Q", "E, offline", "U, online", "U,", "W, systemd container"} {
		if _, err := ParseClass(bad); err == nil {
			t.Errorf("%q: no error", bad)
		}
	}
}

// Every AC of the real specs parses (an unknown class would fail task lint).
func TestRepositorySpecs(t *testing.T) {
	acs, problems, err := LoadSpecs("../..", notes.Require(t, "../..", "specs"))
	if err != nil {
		t.Fatal(err)
	}
	if len(problems) != 0 {
		t.Errorf("problems: %q", problems)
	}
	if len(acs) < 400 {
		t.Errorf("only %d ACs", len(acs))
	}
}

// AC: SPEC-0015 AC-01
func TestParagraphForm(t *testing.T) {
	text := "## Acceptance criteria\n\n" +
		"**Login (TASK-0081, security-critical)** — **AC-03 (I)** state machine. **AC-18 (I)** access matrix; see AC-03.\n\n" +
		"**Contracts** — **AC-01 (C)** generation. Not **AC-02** without a class, and not `AC-04 (U)`.\n"
	acs, problems := parseSpec("SPEC-0009", "specs/SPEC-0009-x.md", text)
	if len(problems) != 0 {
		t.Fatalf("problems: %q", problems)
	}
	var got []string
	for _, a := range acs {
		got = append(got, a.ID.ID+" "+a.Class)
	}
	if want := []string{"AC-03 I", "AC-18 I", "AC-01 C"}; !reflect.DeepEqual(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
}
