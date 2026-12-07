package main

// SPEC-0015 AC-01 (TASK-0139 review rv0139): ways a reference could count
// without a test of its class that ran and passed.

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func verdicts(t *testing.T, cfg Config) (map[string]Verdict, *Report) {
	t.Helper()
	rep, err := Check(cfg)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]Verdict{}
	for _, v := range rep.Verdicts {
		out[v.AC.ID.ID] = v
	}
	return out, rep
}

func resultsConfig(root string) Config {
	cfg := DefaultConfig(root)
	cfg.Results = filepath.Join(root, "results")
	cfg.Evidence = "docs/release/evidence"
	cfg.Same = func(string) (bool, error) { return true, nil }
	return cfg
}

// F1: an evidence kind is never a CI job, and a CI skip wins over evidence.
//
// AC: SPEC-0015 AC-01
func TestEvidenceNeverStandsInForCI(t *testing.T) {
	root := writeTree(t, map[string]string{
		"go.mod":               "module example.com/f1\n",
		"specs/SPEC-0401-x.md": "## Acceptance criteria\n\n- **AC-01 (U)** a.\n- **AC-02 (P)** b.\n",
		"p/p_test.go": `package p

import "testing"

func TestSkippedInCI(t *testing.T) {
	// AC: SPEC-0401 AC-01
	t.Skip("CI skips it")
}

func TestPerf(t *testing.T) {
	// AC: SPEC-0401 AC-02
	t.Skip("CI skips it")
}
`,
		"results/ac-results-go/go.tsv":                           "example.com/f1/p\tTestSkippedInCI\tskip\nexample.com/f1/p\tTestPerf\tskip\n",
		"docs/release/evidence/go/2026-11-27-abc1234.md":         "commit: abc1234\n```tsv\nexample.com/f1/p\tTestSkippedInCI\tpass\n```\n",
		"docs/release/evidence/perf-smoke/2026-11-27-abc1234.md": "commit: abc1234\n```tsv\nexample.com/f1/p\tTestPerf\tpass\n```\n",
	})
	vs, rep := verdicts(t, resultsConfig(root))
	if vs["AC-01"].State != Missing {
		t.Errorf("AC-01: evidence kind \"go\" counted as the go job: %v", vs["AC-01"].State)
	}
	if vs["AC-02"].State != Missing {
		t.Errorf("AC-02: perf-smoke evidence overrode CI's skip: %v", vs["AC-02"].State)
	}
	if !strings.Contains(strings.Join(rep.Warnings, "\n"), `docs/release/evidence/go: evidence kind "go" is not one of`) {
		t.Errorf("no warning for the evidence kind go: %q", rep.Warnings)
	}
	// Without CI's skip, the perf-smoke evidence counts for P.
	if err := os.WriteFile(filepath.Join(root, "results/ac-results-go/go.tsv"), []byte("example.com/f1/p\tTestSkippedInCI\tskip\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if vs, _ := verdicts(t, resultsConfig(root)); vs["AC-02"].State != Covered {
		t.Errorf("AC-02 with perf-smoke evidence only: %v %q", vs["AC-02"].State, vs["AC-02"].Why)
	}
}

// F2: a reference inside a subtest needs that subtest's result.
//
// AC: SPEC-0015 AC-01
func TestSubtestResults(t *testing.T) {
	root := writeTree(t, map[string]string{
		"go.mod": "module example.com/f2\n",
		"specs/SPEC-0402-x.md": "## Acceptance criteria\n\n- **AC-01 (U)** a.\n- **AC-02 (U)** b.\n- **AC-03 (U)** c.\n" +
			"- **AC-04 (U)** d.\n- **AC-05 (U)** e.\n- **AC-06 (E)** f.\n- **AC-07 (E)** g.\n",
		"p/p_test.go": `package p

import "testing"

func TestLiteral(t *testing.T) {
	t.Run("is skipped", func(t *testing.T) {
		// AC: SPEC-0402 AC-01
		t.Skip("later")
	})
	t.Run("passes", func(t *testing.T) {
		// AC: SPEC-0402 AC-02
	})
	// AC: SPEC-0402 AC-05
}

func TestDynamicOneSkipped(t *testing.T) {
	for _, name := range []string{"a", "b"} {
		t.Run(name, func(t *testing.T) {
			// AC: SPEC-0402 AC-03
		})
	}
}

func TestDynamicAllPass(t *testing.T) {
	for _, name := range []string{"a", "b"} {
		t.Run(name, func(t *testing.T) {
			// AC: SPEC-0402 AC-04
		})
	}
}
`,
		"test/e2e/harness/h.test.ts": `import { test } from "node:test";

test("parent", async (t) => {
  await t.test("skipped child", async (t) => {
    // AC: SPEC-0402 AC-06
    t.skip();
  });
  await t.test("passing child", async () => {
    // AC: SPEC-0402 AC-07
  });
});
`,
		"results/ac-results-go/go.tsv": strings.Join([]string{
			"example.com/f2/p\tTestLiteral\tpass",
			"example.com/f2/p\tTestLiteral/is_skipped\tskip",
			"example.com/f2/p\tTestLiteral/passes\tpass",
			"example.com/f2/p\tTestDynamicOneSkipped\tpass",
			"example.com/f2/p\tTestDynamicOneSkipped/a\tpass",
			"example.com/f2/p\tTestDynamicOneSkipped/b\tskip",
			"example.com/f2/p\tTestDynamicAllPass\tpass",
			"example.com/f2/p\tTestDynamicAllPass/a\tpass",
			"example.com/f2/p\tTestDynamicAllPass/b\tpass",
		}, "\n") + "\n",
		"results/ac-results-e2e/harness.tsv": "test/e2e/harness/h.test.ts\tparent\tpass\t3\n" +
			"test/e2e/harness/h.test.ts\tskipped child\tskip\t4\n" +
			"test/e2e/harness/h.test.ts\tpassing child\tpass\t8\n",
	})
	vs, _ := verdicts(t, resultsConfig(root))
	for id, want := range map[string]State{
		"AC-01": Missing, // the skipped subtest, although its parent passed
		"AC-02": Covered,
		"AC-03": Missing, // a computed name: every subtest must pass
		"AC-04": Covered,
		"AC-05": Covered, // in the parent's own body
		"AC-06": Missing, // a skipped node:test subtest
		"AC-07": Covered,
	} {
		if vs[id].State != want {
			t.Errorf("%s: %v, want %v (%q)", id, vs[id].State, want, vs[id].Why)
		}
	}
}

// F3: for X+M the manual entry covers only M; the X test is still needed.
//
// AC: SPEC-0015 AC-01
func TestManualEntryCoversOnlyManualParts(t *testing.T) {
	root := writeTree(t, map[string]string{
		"specs/SPEC-0403-x.md": "## Acceptance criteria\n\n- **AC-01 (C+M)** a.\n- **AC-02 (U)** b.\n",
		"test/ac-manual.yaml": `entries:
  - ac: SPEC-0403 AC-01
    reason: r1
    steps: [s]
    evidence: e
  - ac: SPEC-0403 AC-02
    reason: r2
    steps: [s]
    evidence: e
`,
	})
	cfg := DefaultConfig(root)
	cfg.WriteChecklist = true
	if _, err := Check(cfg); err != nil {
		t.Fatal(err)
	}
	approve(t, root, cfg.Checklist, "SPEC-0403 AC-01", "SPEC-0403 AC-02")
	cfg.WriteChecklist = false
	vs, _ := verdicts(t, cfg)
	if v := vs["AC-01"]; v.State != Missing || !strings.Contains(strings.Join(v.Why, ";"), "(C) no reference in a test (D21) and no manual entry; the manual entry covers only the M part") {
		t.Errorf("AC-01 (C+M) with an approved entry and no C test: %v %q", v.State, v.Why)
	}
	if v := vs["AC-02"]; v.State != Covered || !strings.Contains(strings.Join(v.Why, ";"), "(U) stood in by the manual entry") {
		t.Errorf("AC-02 (U) on an approved entry: %v %q", v.State, v.Why)
	}
	data, err := os.ReadFile(filepath.Join(root, cfg.Checklist)) //nolint:gosec // a fixture file
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "| SPEC-0403 AC-02 | r2 **Stands in for the (U) test.** |") || strings.Contains(string(data), "r1 **Stands in") {
		t.Errorf("checklist does not show the waiver where Jonas approves:\n%s", data)
	}
}

// F4: bats TAP names no file, so a title in two files matches neither.
//
// AC: SPEC-0015 AC-01
func TestBatsTitlesPerFile(t *testing.T) {
	files := map[string]string{
		"specs/SPEC-0404-x.md":                        "## Acceptance criteria\n\n- **AC-01 (S)** a.\n- **AC-02 (S)** b.\n- **AC-03 (S)** c.\n",
		"deploy/install/test/a.bats":                  "# AC: SPEC-0404 AC-01\n@test \"installs\" {\n  true\n}\n\n# AC: SPEC-0404 AC-03\n@test \"unique\" {\n  true\n}\n",
		"deploy/install/test/b.bats":                  "# AC: SPEC-0404 AC-02\n@test \"installs\" {\n  skip\n}\n",
		"results/ac-results-install-scripts/bats.tap": "1..3\nok 1 installs\nok 2 installs # skip\nok 3 unique\n",
		// A TAP result without a location from a node run (YAML blocks) is
		// no bats result.
		"results/ac-results-install-scripts/node.tap": "TAP version 13\nok 1 - installs\n  ---\n  type: 'test'\n  ...\n",
	}
	root := writeTree(t, files)
	vs, rep := verdicts(t, resultsConfig(root))
	if vs["AC-01"].State != Missing || vs["AC-02"].State != Missing || vs["AC-03"].State != Covered {
		t.Errorf("states: AC-01 %v, AC-02 %v, AC-03 %v", vs["AC-01"].State, vs["AC-02"].State, vs["AC-03"].State)
	}
	if !strings.Contains(strings.Join(rep.Warnings, "\n"), `bats test "installs" is in 2 files and bats TAP names no file`) {
		t.Errorf("no ambiguity warning: %q", rep.Warnings)
	}
	// Results that name the file match it.
	files["results/ac-results-install-scripts/bats.tap"] = ""
	files["results/ac-results-install-scripts/x.tsv"] = "deploy/install/test/a.bats\tinstalls\tpass\ndeploy/install/test/b.bats\tinstalls\tskip\n"
	root = writeTree(t, files)
	if vs, _ := verdicts(t, resultsConfig(root)); vs["AC-01"].State != Covered || vs["AC-02"].State != Missing {
		t.Errorf("with files: AC-01 %v, AC-02 %v", vs["AC-01"].State, vs["AC-02"].State)
	}
}

// F5: a file moved into the evidence directory changes the tree outside it.
//
// AC: SPEC-0015 AC-01
func TestEvidenceTreeCheckSeesRenames(t *testing.T) {
	root := writeTree(t, map[string]string{"internal/p/p_test.go": "package p\n", "README": "x\n"})
	git := func(args ...string) string {
		t.Helper()
		cmd := exec.CommandContext(context.Background(), "git", append([]string{"-C", root, "-c", "user.name=t", "-c", "user.email=t@example.invalid", "-c", "commit.gpgsign=false"}, args...)...) //nolint:gosec // fixed git verbs on a test repository
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	git("init", "-q")
	git("add", ".")
	git("commit", "-q", "-m", "one")
	base := git("rev-parse", "HEAD")
	if err := os.MkdirAll(filepath.Join(root, "docs/release/evidence/repro"), 0o750); err != nil {
		t.Fatal(err)
	}
	git("mv", "internal/p/p_test.go", "docs/release/evidence/repro/p_test.go")
	git("commit", "-q", "-m", "move")
	same, err := gitTreeCheck(root, "", "docs/release/evidence")(base)
	if err != nil {
		t.Fatal(err)
	}
	if same {
		t.Error("a rename out of internal/ into the evidence directory passed as the same tree")
	}
	// Only adding evidence keeps the tree.
	mid := git("rev-parse", "HEAD")
	if err := os.WriteFile(filepath.Join(root, "docs/release/evidence/repro/more.md"), []byte("x\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	git("add", ".")
	git("commit", "-q", "-m", "evidence")
	if same, err := gitTreeCheck(root, "", "docs/release/evidence")(mid); err != nil || !same {
		t.Errorf("evidence-only change: same=%v err=%v", same, err)
	}
}

// F6: the test command never sees AC_RESULTS_DIR.
//
// AC: SPEC-0015 AC-01
func TestRunHidesResultsDir(t *testing.T) {
	mod := writeTree(t, map[string]string{
		"go.mod": "module example.com/f6\n\ngo 1.22\n",
		"p/p_test.go": `package p

import (
	"os"
	"testing"
)

func TestEnv(t *testing.T) {
	if d := os.Getenv("AC_RESULTS_DIR"); d != "" {
		t.Fatalf("the test sees AC_RESULTS_DIR=%s", d)
	}
}
`,
	})
	t.Setenv(ResultsDirEnv, t.TempDir())
	var stdout, stderr bytes.Buffer
	if code := runCommand([]string{"-name", "go", "-format", "gotest", "-C", mod, "--", "go", "test", "-count=1", "./..."}, &stdout, &stderr); code != 0 {
		t.Errorf("exit %d:\n%s%s", code, stdout.String(), stderr.String())
	}
}
