package main

import (
	"bytes"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
)

// SPEC-0015 AC-01 (TASK-0139): the scanners, readers, manual entries, the
// checklist and the run wrapper.

// AC: SPEC-0015 AC-01
func TestScanJS(t *testing.T) {
	src := `import { test } from "@playwright/test";
const re = /\(/; // a regex with a parenthesis
test.describe("suite", () => {
  test.beforeEach(async () => {});
  // AC: SPEC-0001 AC-01
  // another comment line
  test("first", async ({ page }) => {
    test.skip(process.env.CI === "1", "reason");
    test.fixme(!ready(), pendingReason(["TASK-0001"], "why"));
    const s = ` + "`a ${f(\")\")} b`" + `;
    if (/\)/.test(s)) await test.step("step", async () => {});
  });

  test.only("second " + "concat", async () => {
    // AC: SPEC-0001 AC-02
  });
  test.skip("third", async () => {});
  test.fixme("fourth", { tag: "@x" }, async () => {});
  it.each([1, 2])("each %s", (n) => {});
  function test2() { return x.test("y"); }
});
// AC: SPEC-0001 AC-03

test("after a blank line", () => {});
`
	decls, comments := scanJS("a.spec.ts", src)
	var got []string
	for _, d := range decls {
		got = append(got, d.Name+"@"+itoa(d.Line)+"-"+itoa(d.End))
	}
	want := []string{"first@7-12", "@14-16", "third@17-17", "fourth@18-18", "each %s@19-19", "after a blank line@24-24"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("decls:\n got %q\nwant %q", got, want)
	}
	lines := strings.Split(src, "\n")
	attached := map[string]string{}
	for _, c := range comments {
		if id, ok, err := parseRef(c.Text); ok && err == nil {
			d := attach(decls, c, lines, isSlashComment)
			name := "<none>"
			if d != nil {
				name = d.Name + "@" + itoa(d.Line)
			}
			attached[id.ID] = name
		}
	}
	wantAttach := map[string]string{"AC-01": "first@7", "AC-02": "@14", "AC-03": "<none>"}
	if !reflect.DeepEqual(attached, wantAttach) {
		t.Errorf("attached %v, want %v", attached, wantAttach)
	}
}

// Vitest reports a table over several lines at the line of its title, not
// at the line of `it`.
//
// AC: SPEC-0015 AC-01
func TestJSTableOverSeveralLines(t *testing.T) {
	src := `it.each([
  ["en"],
  ["de"],
] as const)(
  "shows %s",
  (locale) => {},
);
it("next", () => {});
`
	decls, _ := scanJS("a.test.ts", src)
	if len(decls) != 2 || decls[0].Line != 1 || decls[0].TitleLine != 4 || decls[1].Line != 8 || decls[1].TitleLine != 8 {
		t.Fatalf("decls %v", decls)
	}
	table := []Result{
		{File: "a.test.ts", Line: 4, Test: "shows en", Status: Pass},
		{File: "a.test.ts", Line: 4, Test: "shows de", Status: Fail},
	}
	ix := newIndex(append(table, Result{File: "a.test.ts", Line: 2, Test: "other", Status: Pass}), decls)
	if got := ix.of(decls[0]); !reflect.DeepEqual(got, table) {
		t.Errorf("table: got %v, want %v", got, table)
	}
	if got := ix.of(decls[1]); len(got) != 0 {
		t.Errorf("next: got %v, want nothing", got)
	}
}

// docs/release/beta.md puts the verdict of the CI run next to the job
// directories; it is no results file.
//
// AC: SPEC-0015 AC-01
func TestLoadResultsDirSkipsTheVerdict(t *testing.T) {
	dir := t.TempDir()
	put := func(rel, body string) {
		t.Helper()
		p := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	put("ci-verdict/verdict.json", `{"commit":"abc","complete":true}`)
	put("ac-results-go/go.json", `{"Action":"pass","Package":"p","Test":"TestA"}`+"\n")
	res, err := LoadResultsDir(dir, func(p string) string { return p })
	if err != nil {
		t.Fatal(err)
	}
	if len(res.List) != 1 || res.List[0].Job != "go" || len(res.Warnings) != 0 {
		t.Fatalf("results %+v, warnings %q", res.List, res.Warnings)
	}
	// Only that name at the top level is special.
	put("ac-results-go/ci-verdict/verdict.json", `{"commit":"abc"}`)
	if _, err := LoadResultsDir(dir, func(p string) string { return p }); err == nil {
		t.Fatal("an unknown JSON file in a job directory was accepted")
	}
}

// AC: SPEC-0015 AC-01
func TestScanBats(t *testing.T) {
	src := "#!/usr/bin/env bats\n\nsetup() {\n  # AC: SPEC-0001 AC-01\n  true\n}\n\n# AC: SPEC-0001 AC-02\n@test \"one\" {\n  # AC: SPEC-0001 AC-03\n  run true\n}\n\n@test 'two' {\n  skip\n}\n"
	decls, comments := scanBats("x.bats", src)
	if len(decls) != 2 || decls[0].Name != "one" || decls[0].Line != 9 || decls[0].End != 12 || decls[1].Name != "two" {
		t.Fatalf("decls %+v %+v", *decls[0], *decls[1])
	}
	lines := strings.Split(src, "\n")
	var got []string
	for _, c := range comments {
		if id, ok, _ := parseRef(c.Text); ok {
			d := attach(decls, c, lines, isHashComment)
			if d == nil {
				got = append(got, id.ID+"=none")
			} else {
				got = append(got, id.ID+"="+d.Name)
			}
		}
	}
	if want := []string{"AC-01=none", "AC-02=one", "AC-03=one"}; !reflect.DeepEqual(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
}

func itoa(n int) string { return strconv.Itoa(n) }

// AC: SPEC-0015 AC-01
func TestReaders(t *testing.T) {
	abs := func(p string) string { return strings.TrimPrefix(p, "/repo/") }
	t.Run("node tap", func(t *testing.T) {
		tap := "TAP version 13\n# Subtest: s\n    ok 1 - passes\n      ---\n      type: 'test'\n      location: 'file:///repo/h.test.ts:3:5'\n      ...\n    not ok 2 - fails \\# hash\n      ---\n      location: '/repo/h.test.ts:4:5'\n      ...\n    ok 3 - skipped # SKIP\n    ok 4 - todo # TODO later\n    1..4\nok 1 - s\n  ---\n  type: 'suite'\n  location: '/repo/h.test.ts:2:1'\n  ...\n"
		rs, err := readTAP(strings.NewReader(tap), abs)
		if err != nil {
			t.Fatal(err)
		}
		want := []Result{
			{File: "h.test.ts", Line: 3, Test: "passes", Status: Pass},
			{File: "h.test.ts", Line: 4, Test: "fails # hash", Status: Fail},
			{Test: "skipped", Status: Skip},
			{Test: "todo", Status: Skip},
		}
		if !reflect.DeepEqual(rs, want) {
			t.Errorf("got %+v\nwant %+v", rs, want)
		}
	})
	t.Run("bats tap", func(t *testing.T) {
		tap := "1..4\nok 1 one\nnot ok 2 two\n# (in test file x.bats, line 9)\nok 3 three # skip (no reason)\nok 4 # skip (why) four\n"
		rs, err := readTAP(strings.NewReader(tap), abs)
		if err != nil {
			t.Fatal(err)
		}
		want := []Result{{Test: "one", Status: Pass, Bats: true}, {Test: "two", Status: Fail, Bats: true}, {Test: "three", Status: Skip, Bats: true}, {Test: "four", Status: Skip, Bats: true}}
		if !reflect.DeepEqual(rs, want) {
			t.Errorf("got %+v\nwant %+v", rs, want)
		}
	})
	t.Run("go test -json", func(t *testing.T) {
		j := `{"Action":"pass","Package":"p","Test":"TestA/sub"}
{"Action":"pass","Package":"p","Test":"TestA"}
{"Action":"pass","Package":"p","Test":"TestB"}
{"Action":"fail","Package":"p","Test":"TestB"}
{"Action":"skip","Package":"p","Test":"TestC"}
{"Action":"pass","Package":"p"}
`
		rs, err := readJSONResults([]byte(j), abs)
		if err != nil {
			t.Fatal(err)
		}
		want := []Result{{Pkg: "p", Test: "TestA/sub", Status: Pass}, {Pkg: "p", Test: "TestA", Status: Pass}, {Pkg: "p", Test: "TestB", Status: Fail}, {Pkg: "p", Test: "TestC", Status: Skip}}
		if !reflect.DeepEqual(rs, want) {
			t.Errorf("got %+v\nwant %+v", rs, want)
		}
	})
	t.Run("vitest without locations", func(t *testing.T) {
		j := `{"testResults":[{"name":"/repo/w.test.ts","assertionResults":[{"title":"a","status":"passed"},{"title":"b","status":"pending"},{"title":"c","status":"todo"},{"title":"d","status":"failed"}]}]}`
		rs, err := readJSONResults([]byte(j), abs)
		if err != nil {
			t.Fatal(err)
		}
		want := []Result{{File: "w.test.ts", Test: "a", Status: Pass}, {File: "w.test.ts", Test: "b", Status: Skip}, {File: "w.test.ts", Test: "c", Status: Skip}, {File: "w.test.ts", Test: "d", Status: Fail}}
		if !reflect.DeepEqual(rs, want) {
			t.Errorf("got %+v\nwant %+v", rs, want)
		}
	})
	t.Run("playwright test.fail", func(t *testing.T) {
		j := `{"config":{"rootDir":"/repo/e2e"},"suites":[{"file":"a.spec.ts","specs":[{"title":"t","line":3,"tests":[{"expectedStatus":"failed","status":"expected"}]}]}]}`
		rs, err := readJSONResults([]byte(j), abs)
		if err != nil {
			t.Fatal(err)
		}
		if want := []Result{{File: "e2e/a.spec.ts", Line: 3, Test: "t", Status: Fail}}; !reflect.DeepEqual(rs, want) {
			t.Errorf("got %+v, want %+v", rs, want)
		}
	})
	t.Run("tsv", func(t *testing.T) {
		in := "# comment\nfile or package\ttest\tstatus\nexample.com/p\tTestA\tpassed\ntest/e2e/a.spec.ts\tt\tskipped\t7\nx.bats\tone\tfail\n"
		rs, err := readTSV(strings.NewReader(in))
		if err != nil {
			t.Fatal(err)
		}
		want := []Result{{Pkg: "example.com/p", Test: "TestA", Status: Pass}, {File: "test/e2e/a.spec.ts", Line: 7, Test: "t", Status: Skip}, {File: "x.bats", Test: "one", Status: Fail}}
		if !reflect.DeepEqual(rs, want) {
			t.Errorf("got %+v\nwant %+v", rs, want)
		}
		if _, err := readTSV(strings.NewReader("p\tT\tmaybe\n")); err == nil {
			t.Error("unknown status accepted")
		}
	})
}

// AC: SPEC-0015 AC-01
func TestEvidence(t *testing.T) {
	root := writeTree(t, map[string]string{
		"ev/repro/2026-11-27-abc1234.md":          "- commit: abc1234\n",
		"ev/repro/2026-11-27-abc1234.results.tsv": "p\tTestA\tpass\n",
		"ev/repro/2026-11-27-abc1235.md":          "| commit | `abc1235` |\n\n```tsv\np\tTestB\tpass\n```\n",
		"ev/repro/2026-11-27-abc1236.md":          "commit: abc9999\n```tsv\np\tTestC\tpass\n```\n",
		"ev/repro/2026-11-27-def0000.md":          "commit: def0000\n```tsv\np\tTestD\tpass\n```\n",
		"ev/repro/2026-11-27-abc1237.md":          "commit: abc1237\nno results\n",
		"ev/systemd/notes.md":                     "no commit here\n",
	})
	same := func(c string) (bool, error) { return strings.HasPrefix(c, "abc"), nil }
	res, err := LoadEvidence(root, "ev", same)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, r := range res.List {
		got = append(got, r.Job+" "+r.Test)
	}
	if want := []string{"repro TestA", "repro TestB"}; !reflect.DeepEqual(got, want) {
		t.Errorf("results %q, want %q", got, want)
	}
	wantWarn := []string{
		"ev/repro/2026-11-27-abc1236.md: commit abc9999 differs from the file name's abc1236; ignored",
		"ev/repro/2026-11-27-abc1237.md: holds no results.tsv; ignored",
		"ev/repro/2026-11-27-def0000.md: commit def0000 differs from HEAD; ignored",
		"ev/systemd/notes.md: names no commit; ignored",
	}
	if !reflect.DeepEqual(res.Warnings, wantWarn) {
		t.Errorf("warnings:\n got %q\nwant %q", res.Warnings, wantWarn)
	}
}

// AC: SPEC-0015 AC-01
func TestManualEntries(t *testing.T) {
	root := writeTree(t, map[string]string{
		"specs/SPEC-0301-x.md": "## Acceptance criteria\n\n- **AC-01 (M)** a.\n- **AC-02 (D)** b.\n- **AC-03 (D)** c.\n- **AC-04 (U)** d.\n",
		"docs/exists.md":       "x\n",
		"test/ac-manual.yaml": `entries:
  - ac: SPEC-0301 AC-01
    reason: r
    steps: [s]
  - ac: SPEC-0301 AC-02
    reason: r
    steps: [s]
    evidence: e
  - ac: SPEC-0301 AC-03
    reason: r
    steps: [s]
    evidence: e
    document: docs/missing.md
  - ac: SPEC-0301 AC-09
    reason: r
    steps: [s]
    evidence: e
  - ac: AC-04
  - ac: SPEC-0301 AC-04
    reason: r
    steps: [s]
    evidence: e
  - ac: SPEC-0301 AC-04
    reason: r
    steps: [s]
    evidence: e
`,
	})
	rep, err := Check(DefaultConfig(root))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"test/ac-manual.yaml (SPEC-0301 AC-01): incomplete entry, missing evidence",
		"test/ac-manual.yaml (SPEC-0301 AC-02): incomplete entry, missing document",
		"test/ac-manual.yaml (SPEC-0301 AC-03): document docs/missing.md does not exist",
		"test/ac-manual.yaml (SPEC-0301 AC-09): unknown AC",
		`test/ac-manual.yaml: entry 5: ac "AC-04" is not "SPEC-NNNN AC-NN"`,
		"test/ac-manual.yaml (SPEC-0301 AC-04): duplicate entry",
	} {
		if !contains(rep.Errors, want) {
			t.Errorf("missing error %q in %q", want, rep.Errors)
		}
	}
	// A manual entry also stands in for a test class; without Jonas's row
	// it is awaiting Jonas, which task lint lets through.
	if st := states(rep); !reflect.DeepEqual(st["awaiting Jonas"], ids("AC-04")) {
		t.Errorf("states %v", st)
	}

	// An unknown key is refused.
	if err := os.WriteFile(filepath.Join(root, "test/ac-manual.yaml"), []byte("entries:\n  - ac: SPEC-0301 AC-01\n    approved_by: Someone\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Check(DefaultConfig(root)); err == nil || !strings.Contains(err.Error(), "approved_by") {
		t.Errorf("approved_by accepted: %v", err)
	}
}

// AC: SPEC-0015 AC-01
func TestChecklistKeepsFilledRows(t *testing.T) {
	root := fixture(t)
	cfg := fixtureConfig(root)
	path := filepath.Join(root, cfg.Checklist)
	data, err := os.ReadFile(path) //nolint:gosec // a fixture file
	if err != nil {
		t.Fatal(err)
	}
	// TASK-0160's sign-off sections follow the table and must survive.
	extra := "\n## Residuals (D13)\n\n| Row | Residual | Name | Date |\n|---|---|---|---|\n| T-X01 | text | | |\n"
	if err := os.WriteFile(path, append(data, extra...), 0o600); err != nil { //nolint:gosec // a fixture file under t.TempDir
		t.Fatal(err)
	}
	// The entry of approved AC-22 changes: the row stays as Jonas signed it,
	// but no longer counts.
	manual := filepath.Join(root, cfg.Manual)
	m, err := os.ReadFile(manual) //nolint:gosec // a fixture file
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(manual, bytes.Replace(m, []byte("Read docs/guide.md."), []byte("Read docs/guide.md twice."), 1), 0o600); err != nil { //nolint:gosec // a fixture file under t.TempDir
		t.Fatal(err)
	}
	cfg.WriteChecklist = true
	rep, err := Check(cfg)
	if err != nil {
		t.Fatal(err)
	}
	after, err := os.ReadFile(path) //nolint:gosec // a fixture file
	if err != nil {
		t.Fatal(err)
	}
	text := string(after)
	for _, want := range []string{
		"| SPEC-0101 AC-12 | The manual part compares the generated catalog by eye. | 1. Run the generator.<br>2. Compare the catalog with the table. | docs/release/evidence/manual/ac-12.md | Jonas | 2026-11-27 |",
		"| SPEC-0101 AC-21 | Needs a person at a real keyboard. | 1. Open the panel. | https://example.invalid/runs/21 |  |  |",
		"| SPEC-0101 AC-22 | A document, reviewed by reading. | 1. Read docs/guide.md. | docs/guide.md | Jonas | 2026-11-27 |",
		extra,
	} {
		if !strings.Contains(text, want) {
			t.Errorf("checklist lacks %q:\n%s", want, text)
		}
	}
	st := states(rep)
	if !reflect.DeepEqual(st["awaiting Jonas"], ids("AC-21 AC-22")) {
		t.Errorf("states %v", st)
	}

	// Only Jonas approves, with a date.
	approveAs := strings.Replace(text, "| https://example.invalid/runs/21 |  |  |", "| https://example.invalid/runs/21 | A Reviewer | 2026-11-27 |", 1)
	if err := os.WriteFile(path, []byte(approveAs), 0o600); err != nil { //nolint:gosec // a fixture file under t.TempDir
		t.Fatal(err)
	}
	cfg.WriteChecklist = false
	rep, err = Check(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if want := "docs/release/jonas-release-checklist.md: SPEC-0101 AC-21: a row is approved by Jonas with a YYYY-MM-DD date only (D23)"; !contains(rep.Errors, want) {
		t.Errorf("errors %q lack %q", rep.Errors, want)
	}
}

// TASK-0225: an OOM-killed test binary printed only "FAIL <package>": test2json
// attributes "signal: killed" to the running test, which never reports a result.
func TestRunGoTestShowsWhyABinaryDied(t *testing.T) {
	mod := writeTree(t, map[string]string{
		"go.mod": "module example.com/run\n\ngo 1.22\n",
		"p/p_test.go": `package p

import (
	"syscall"
	"testing"
)

func TestPass(t *testing.T) { t.Log("quiet") }

func TestKilled(t *testing.T) {
	t.Log("progress before the kill")
	_ = syscall.Kill(syscall.Getpid(), syscall.SIGKILL)
	select {}
}
`,
	})
	t.Setenv(ResultsDirEnv, t.TempDir())
	var stdout, stderr bytes.Buffer
	code := runCommand([]string{"-name", "go", "-format", "gotest", "-C", mod, "--", "go", "test", "-count=1", "./..."}, &stdout, &stderr)
	if code != 1 {
		t.Fatalf("exit %d, want 1\nstdout:\n%s\nstderr:\n%s", code, stdout.String(), stderr.String())
	}
	s := stdout.String()
	for _, want := range []string{"=== RUN   TestKilled", "progress before the kill", "signal: killed", "FAIL\texample.com/run/p"} {
		if !strings.Contains(s, want) {
			t.Errorf("condensed output lacks %q:\n%s", want, s)
		}
	}
	if strings.Contains(s, "quiet") {
		t.Errorf("condensed output shows a passing test:\n%s", s)
	}
}

// TASK-0227: CI run 46220875951 again showed only "FAIL <package>" and the
// === RUN lines for an OOM-killed binary. test2json attributes "signal:
// killed" to the test whose "--- PASS" line came last (a parallel test that
// finished just before the kill) and emits that test's pass event only after
// it, so the line was dropped with the passing test's buffer. The events are
// go test -json's for such a run (a parallel TestQuick passing between the
// kill of TestKill/s2 and the binary's end), trimmed to the fields used.
func TestCondenseGoTestShowsWhyABinaryDiedAfterAPass(t *testing.T) {
	events := []string{
		`{"Action":"start","Package":"p"}`,
		`{"Action":"run","Package":"p","Test":"TestKill"}`,
		`{"Action":"output","Package":"p","Test":"TestKill","Output":"=== RUN   TestKill\n","OutputType":"frame"}`,
		`{"Action":"run","Package":"p","Test":"TestQuick"}`,
		`{"Action":"output","Package":"p","Test":"TestQuick","Output":"=== RUN   TestQuick\n","OutputType":"frame"}`,
		`{"Action":"output","Package":"p","Test":"TestQuick","Output":"    p_test.go:9: quiet\n"}`,
		`{"Action":"run","Package":"p","Test":"TestKill/s2"}`,
		`{"Action":"output","Package":"p","Test":"TestKill/s2","Output":"=== RUN   TestKill/s2\n","OutputType":"frame"}`,
		`{"Action":"output","Package":"p","Test":"TestQuick","Output":"--- PASS: TestQuick (0.10s)\n","OutputType":"frame"}`,
		`{"Action":"output","Package":"p","Test":"TestQuick","Output":"signal: killed\n"}`,
		`{"Action":"pass","Package":"p","Test":"TestQuick","Elapsed":0.1}`,
		`{"Action":"output","Package":"p","Output":"FAIL\tp\t0.476s\n","OutputType":"frame"}`,
		`{"Action":"fail","Package":"p","Elapsed":0.477}`,
	}
	var out bytes.Buffer
	col := &goCollector{final: map[[2]string]Status{}}
	if err := condenseGoTest(strings.NewReader(strings.Join(events, "\n")+"\n"), &out, col); err != nil {
		t.Fatal(err)
	}
	want := "signal: killed\n" +
		"FAIL\tp\t0.476s\n" +
		"=== RUN   TestKill\n" +
		"=== RUN   TestKill/s2\n" +
		"accheck run: p: the test binary ended with 2 tests still running (TestKill, TestKill/s2); the line go test printed for it (\"signal: killed\", \"exit status N\") or the panic is above\n"
	if got := out.String(); got != want {
		t.Errorf("condensed output:\n%s\nwant:\n%s", got, want)
	}
	if got := col.results(); !reflect.DeepEqual(got, []Result{{Pkg: "p", Test: "TestQuick", Status: Pass}}) {
		t.Errorf("results %+v", got)
	}
}

// AC: SPEC-0015 AC-01
func TestRunGoTest(t *testing.T) {
	mod := writeTree(t, map[string]string{
		"go.mod": "module example.com/run\n\ngo 1.22\n",
		"p/p_test.go": `package p

import "testing"

func TestPass(t *testing.T) { t.Run("sub", func(t *testing.T) { t.Log("quiet") }) }

func TestFail(t *testing.T) { t.Log("loud"); t.Fatal("boom") }

func TestSkip(t *testing.T) { t.Skip("later") }
`,
	})
	out := t.TempDir()
	t.Setenv(ResultsDirEnv, out)
	var stdout, stderr bytes.Buffer
	code := runCommand([]string{"-name", "go", "-format", "gotest", "-C", mod, "--", "go", "test", "-count=1", "./..."}, &stdout, &stderr)
	if code != 1 {
		t.Fatalf("exit %d, want 1 (the failing test)\nstdout:\n%s\nstderr:\n%s", code, stdout.String(), stderr.String())
	}
	if s := stdout.String(); !strings.Contains(s, "boom") || !strings.Contains(s, "loud") || strings.Contains(s, "quiet") || !strings.Contains(s, "FAIL\texample.com/run/p") {
		t.Errorf("condensed output:\n%s", s)
	}
	rs, err := ReadResultFile(filepath.Join(out, "go.tsv"), func(s string) string { return s })
	if err != nil {
		t.Fatal(err)
	}
	sortResults(rs)
	want := []Result{
		{Pkg: "example.com/run/p", Test: "TestFail", Status: Fail},
		{Pkg: "example.com/run/p", Test: "TestPass", Status: Pass},
		{Pkg: "example.com/run/p", Test: "TestPass/sub", Status: Pass},
		{Pkg: "example.com/run/p", Test: "TestSkip", Status: Skip},
	}
	if !reflect.DeepEqual(rs, want) {
		t.Errorf("results %+v, want %+v", rs, want)
	}
	// A second run of the same name in one job does not overwrite the first.
	if code := runCommand([]string{"-name", "go", "-format", "gotest", "-C", mod, "--", "go", "test", "-count=1", "-run", "TestPass", "./..."}, &stdout, &stderr); code != 0 {
		t.Fatalf("exit %d", code)
	}
	if _, err := os.Stat(filepath.Join(out, "go-2.tsv")); err != nil {
		t.Error(err)
	}

	// Without AC_RESULTS_DIR the command runs unchanged (no -json).
	t.Setenv(ResultsDirEnv, "")
	stdout.Reset()
	if code := runCommand([]string{"-name", "go", "-format", "gotest", "-C", mod, "--", "go", "test", "-count=1", "-run", "TestPass", "./..."}, &stdout, &stderr); code != 0 {
		t.Fatalf("exit %d: %s", code, stderr.String())
	}
	if strings.Contains(stdout.String(), `"Action"`) {
		t.Errorf("JSON without AC_RESULTS_DIR:\n%s", stdout.String())
	}
}

// AC: SPEC-0015 AC-01
func TestRunArguments(t *testing.T) {
	got, err := insertAfter([]string{"sudo", "env", "PATH=/x", "go", "test", "-count=1", "./..."}, isGoTestVerb, "-json")
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"sudo", "env", "PATH=/x", "go", "test", "-json", "-count=1", "./..."}; !reflect.DeepEqual(got, want) {
		t.Errorf("got %q", got)
	}
	if _, err := insertAfter([]string{"pnpm", "test"}, isGoTestVerb, "-json"); err == nil {
		t.Error("a command without go test accepted")
	}
	got, err = insertAfter([]string{"node", "--test", "a/*.test.ts"}, func(a []string, i int) bool { return a[i] == "--test" }, "--test-reporter=tap")
	if err != nil || !reflect.DeepEqual(got, []string{"node", "--test", "--test-reporter=tap", "a/*.test.ts"}) {
		t.Errorf("got %q, %v", got, err)
	}
	var stderr bytes.Buffer
	if code := runCommand([]string{"-name", "x", "-format", "junit", "--", "true"}, &stderr, &stderr); code != 2 {
		t.Errorf("unknown format: exit %d", code)
	}
}

// AC: SPEC-0015 AC-01
func TestRunByCI(t *testing.T) {
	for _, c := range []struct {
		kind, file string
		want       bool
	}{
		{"go", "internal/x/x_test.go", true},
		{"js", "web/app/src/features/a.test.tsx", true},
		{"js", "test/e2e/specs/a.spec.ts", true},
		{"js", "test/e2e/harness/a.test.ts", true},
		{"js", "web/app/e2e/a.mock.spec.ts", false},
		{"js", "tools/gen/bot-license-policy.test.mjs", false},
		{"bats", "deploy/install/test/install.bats", true},
		{"bats", "other/x.bats", false},
	} {
		if got := RunByCI(&TestDecl{Kind: c.kind, File: c.file}); got != c.want {
			t.Errorf("%s %s: %v, want %v", c.kind, c.file, got, c.want)
		}
	}
}
