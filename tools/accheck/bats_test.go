package main

import (
	"bytes"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// TASK-0431: run 47435134130 had no install-scripts results, so SPEC-0012
// AC-07 (S) was missing although every bats test passed. `accheck run
// -format bats-tap` records the bats TAP of the job.

const batsTAP = `1..4
ok 1 installs the panel
not ok 2 refuses a bad option
# (in test file deploy/install/test/x.bats, line 9)
#   ` + "`[ \"$status\" -eq 2 ]' failed" + `
ok 3 skipped one # skip later
ok 4 main "$@" is the last line
`

// AC: SPEC-0015 AC-01
func TestRunBatsTAP(t *testing.T) {
	out := t.TempDir()
	t.Setenv(ResultsDirEnv, out)
	tap := filepath.Join(t.TempDir(), "bats.tap")
	if err := os.WriteFile(tap, []byte(batsTAP), 0o600); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	code := runCommand([]string{"-name", "bats", "-format", "bats-tap", "--", "sh", "-c", `cat "$1"; exit 1`, "sh", tap}, &stdout, &stderr)
	if code != 1 {
		t.Fatalf("exit %d, want the command's 1\nstderr:\n%s", code, stderr.String())
	}
	if stdout.String() != batsTAP {
		t.Errorf("the log lost the TAP stream:\n%s", stdout.String())
	}
	data, err := os.ReadFile(filepath.Join(out, "bats.tsv")) //nolint:gosec // the test's own results file
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "failed") {
		t.Errorf("test output reached the results file:\n%s", data)
	}
	rs, err := readTSV(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	want := []Result{
		{Test: "installs the panel", Status: Pass, Bats: true},
		{Test: `main "$@" is the last line`, Status: Pass, Bats: true},
		{Test: "refuses a bad option", Status: Fail, Bats: true},
		{Test: "skipped one", Status: Skip, Bats: true},
	}
	if !reflect.DeepEqual(rs, want) {
		t.Errorf("results %+v\nwant %+v", rs, want)
	}
}

// The recorded results count for an S part in the install-scripts job and
// in no other job.
//
// AC: SPEC-0015 AC-01
func TestBatsResultsCoverS(t *testing.T) {
	for _, tc := range []struct {
		job  string
		row  string
		want State
	}{
		{"ac-results-install-scripts--ubuntu-24.04", batsTAPFile + "\tinstalls the panel\tpass\t\n", Covered},
		{"ac-results-install-scripts--ubuntu-24.04", batsTAPFile + "\tinstalls the panel\tskip\t\n", Missing},
		{"ac-results-go", batsTAPFile + "\tinstalls the panel\tpass\t\n", Missing},
		// An empty file column is not a bats result.
		{"ac-results-install-scripts--ubuntu-24.04", "\tinstalls the panel\tpass\t\n", Missing},
	} {
		root := writeTree(t, map[string]string{
			"go.mod":                          "module example.com/bats\n",
			"specs/SPEC-0406-x.md":            "## Acceptance criteria\n\n- **AC-01 (S)** installer.\n",
			"deploy/install/test/x.bats":      "#!/usr/bin/env bats\n\n# AC: SPEC-0406 AC-01\n@test \"installs the panel\" {\n  true\n}\n",
			"results/" + tc.job + "/bats.tsv": "# file or package\ttest\tstatus\tline\n" + tc.row,
		})
		vs, _ := verdicts(t, resultsConfig(root))
		if v := vs["AC-01"]; v.State != tc.want {
			t.Errorf("%s %q: %v, want %v (%s)", tc.job, tc.row, v.State, tc.want, strings.Join(v.Why, "; "))
		}
	}
}

// bats prints the title the shell made of the quoted @test name, so the
// scanned name must be the same to match a bats TAP result.
//
// AC: SPEC-0015 AC-01
func TestBatsName(t *testing.T) {
	for in, want := range map[string]string{
		`"main \"\$@\" is the last line" {`: `main "$@" is the last line`,
		"\"a \\` b \\\\ c \\n\" {":          "a ` b \\ c \\n",
		`'single \"$x\"' {`:                 `single \"$x\"`,
		`plain words {`:                     `plain words`,
	} {
		if got := batsName(in); got != want {
			t.Errorf("batsName(%q) = %q, want %q", in, got, want)
		}
	}
}
