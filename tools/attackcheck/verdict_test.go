package main

import (
	"bytes"
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"go.yaml.in/yaml/v4"
)

// seal turns dir into the downloaded results of a green full run on commit,
// the way docs/release/beta.md assembles them.
func seal(t *testing.T, root, dir, commit string, change ...func(*ciVerdict)) {
	t.Helper()
	m, err := loadProofMapping(root)
	if err != nil {
		t.Fatal(err)
	}
	v := ciVerdict{Commit: commit, Event: "push", Ref: "refs/heads/main", RunID: 7, Attempt: 1, Full: true, Plan: map[string]bool{}, Jobs: map[string]string{"changes": "success"}}
	for job := range m.jobs {
		v.Plan[job], v.Jobs[job] = true, "success"
	}
	if len(v.Plan) == 0 {
		v.Plan["go-lint"] = true
	}
	if v.Files, err = resultDigests(dir, func(job string) bool { _, ok := v.Jobs[job]; return ok }); err != nil {
		t.Fatal(err)
	}
	for _, f := range change {
		f(&v)
	}
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	put(t, dir, "commit.txt", commit)
	put(t, dir, "ci-verdict/verdict.json", string(data))
}

const passingProof = "example.test/fixture/internal/guard\tTestProof\tpass\n"

// Task: TASK-0627 AC-06
func TestReducedRunIsNoReleaseEvidence(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*ciVerdict)
		after  func(t *testing.T, dir string)
		want   string
	}{
		{name: "full run on main"},
		// The attack of the task: a pull request run was green because the
		// plan left jobs out, and its head commit is tagged later.
		{name: "reduced pull request run", want: "no release evidence", change: func(v *ciVerdict) {
			v.Event, v.Ref, v.Full = "pull_request", "refs/pull/1/merge", false
			v.Plan["e2e"] = false
			v.Jobs["e2e"] = "skipped"
		}},
		{name: "reduced run under another event", want: "reduced CI run", change: func(v *ciVerdict) { v.Full = false }},
		{name: "full pull request run", want: "tests a merge commit", change: func(v *ciVerdict) { v.Event = "pull_request" }},
		{name: "no event", want: "no event", change: func(v *ciVerdict) { v.Event = "" }},
		{name: "full flag with a reduced plan", want: "left out e2e", change: func(v *ciVerdict) { v.Plan["e2e"] = false }},
		{name: "full flag without a plan", want: "no plan", change: func(v *ciVerdict) { v.Plan = nil }},
		{name: "skipped job", want: `CI job go ended as "skipped"`, change: func(v *ciVerdict) { v.Jobs["go"] = "skipped" }},
		{name: "failed job without results", want: `CI job web ended as "failure"`, change: func(v *ciVerdict) { v.Jobs["web"] = "failure" }},
		{name: "cancelled job", want: `CI job go ended as "cancelled"`, change: func(v *ciVerdict) { v.Jobs["go"] = "cancelled" }},
		{name: "job the run did not have", want: "no successful job go", change: func(v *ciVerdict) { delete(v.Jobs, "go") }},
		{name: "event-only job skipped", change: func(v *ciVerdict) { v.Jobs["bot-licenses"] = "skipped" }},
		{name: "run on the parent commit", want: "tested commit", change: func(v *ciVerdict) { v.Commit = strings.Repeat("a", 40) }},
		{name: "no verdict", want: "no verdict", after: func(t *testing.T, dir string) {
			if err := os.Remove(filepath.Join(dir, "ci-verdict/verdict.json")); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "unreadable verdict", want: "verdict.json", after: func(t *testing.T, dir string) { put(t, dir, "ci-verdict/verdict.json", "full") }},
		// Results of a reduced run next to the verdict of a full one.
		{name: "exchanged results", want: "not the file the CI run", after: func(t *testing.T, dir string) {
			put(t, dir, "ac-results-go/results.tsv", passingProof+"# other run\n")
		}},
		{name: "added results", want: "not the file the CI run", after: func(t *testing.T, dir string) {
			put(t, dir, "ac-results-go--other/results.tsv", passingProof)
		}},
		{name: "missing results", want: "is missing", after: func(t *testing.T, dir string) {
			if err := os.Remove(filepath.Join(dir, "ac-results-go/results.tsv")); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "results of another workflow", after: func(t *testing.T, dir string) {
			put(t, dir, "ac-results-e2e-eggs--off/results.tsv", "x\ty\tpass\n")
		}},
		{name: "maintainer supplement", after: func(t *testing.T, dir string) {
			put(t, dir, "ac-results-go--internal-notes/results.tsv", passingProof)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := fixture(t)
			commit := gitFixture(t, root)
			dir := t.TempDir()
			put(t, dir, "ac-results-go/results.tsv", passingProof)
			change := []func(*ciVerdict){}
			if tc.change != nil {
				change = append(change, tc.change)
			}
			seal(t, root, dir, commit, change...)
			if tc.after != nil {
				tc.after(t, dir)
			}
			var out, stderr bytes.Buffer
			code := command([]string{"-release", "-root", root, "-results", dir}, &out, &stderr)
			if tc.want == "" && code != 0 || tc.want != "" && (code != 2 || !strings.Contains(stderr.String(), tc.want)) {
				t.Fatalf("exit %d, want error %q\nstdout: %s\nstderr: %s", code, tc.want, &out, &stderr)
			}
		})
	}
}

// Task: TASK-0627 AC-06
func TestWriteVerdict(t *testing.T) {
	const fullPlan = `"changes":{"result":"success","outputs":{"full":"true","jobs":"{\"go\":true,\"web\":true}"}}`
	for _, tc := range []struct{ name, needs, event, want string }{
		{"green full run", `{` + fullPlan + `,"go":{"result":"success"},"bot-licenses":{"result":"success"}}`, "push", ""},
		{"event-only job", `{` + fullPlan + `,"go":{"result":"success"},"bot-licenses":{"result":"skipped"}}`, "workflow_dispatch", ""},
		{"failed job", `{` + fullPlan + `,"go":{"result":"success"},"web":{"result":"failure"}}`, "push", `CI job web ended as "failure"`},
		{"skipped job", `{` + fullPlan + `,"go":{"result":"skipped"}}`, "push", `CI job go ended as "skipped"`},
		{"missing job", `{` + fullPlan + `}`, "push", "no successful job go"},
		{"reduced run", `{"changes":{"result":"success","outputs":{"full":"false","jobs":"{\"go\":true,\"web\":false}"}},"go":{"result":"success"}}`, "pull_request", "reduced CI run"},
		{"failed plan", `{"changes":{"result":"failure","outputs":{}},"go":{"result":"success"}}`, "push", "plan of this run"},
		{"no needs", ``, "push", "needs"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := fixture(t)
			commit := gitFixture(t, root)
			dir := t.TempDir()
			put(t, dir, "ac-results-go/results.tsv", passingProof)
			env := map[string]string{"GITHUB_SHA": commit, "GITHUB_EVENT_NAME": tc.event, "GITHUB_REF": "refs/heads/main", "GITHUB_RUN_ID": "12", "GITHUB_RUN_ATTEMPT": "2"}
			out := filepath.Join(dir, "ci-verdict/verdict.json")
			err := writeVerdict(root, tc.needs, dir, out, func(k string) string { return env[k] })
			if tc.want != "" {
				if err == nil || !strings.Contains(err.Error(), tc.want) {
					t.Fatalf("got %v, want %q", err, tc.want)
				}
				if _, err := os.Stat(out); err == nil {
					t.Fatal("wrote a verdict for a run that proves nothing")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			put(t, dir, "commit.txt", commit)
			got, err := check(t.Context(), root, dir, true, fakeListing)
			if err != nil || len(got) != 0 {
				t.Fatalf("release mode refuses the written verdict: %v %v", err, got)
			}
		})
	}
}

// The verdict vouches only for jobs the coverage job waits for, so that job
// must need every job of ci.yml that produces or guards evidence.
func TestVerdictCoversEveryMappedJob(t *testing.T) {
	data, err := read("../..", ".github/workflows/ci.yml")
	if err != nil {
		t.Fatal(err)
	}
	var workflow struct {
		Jobs map[string]struct {
			Needs yaml.Node
		}
	}
	if err := yaml.Load(data, &workflow); err != nil {
		t.Fatal(err)
	}
	needed := map[string]bool{}
	for _, n := range workflow.Jobs["ac-coverage"].Needs.Content {
		needed[n.Value] = true
	}
	// fresh-vm runs for a dispatch and release candidate tags only; its own
	// evidence is a separate record (docs/dev/release-evidence.md). in-repo
	// tests nothing.
	for name := range workflow.Jobs {
		if name != "ac-coverage" && name != "fresh-vm" && name != "in-repo" && !needed[name] {
			t.Errorf("ac-coverage does not wait for the job %s, so a verdict could hide its failure", name)
		}
	}
	m, err := loadProofMapping("../..")
	if err != nil {
		t.Fatal(err)
	}
	for name := range maps.Keys(m.jobs) {
		if !needed[name] {
			t.Errorf("ac-coverage does not need the evidence job %s", name)
		}
	}
	step := regexp.MustCompile(`(?s)- name: Verdict of the full run\n\s+if: needs\.changes\.outputs\.full == 'true'\n.*?go run \./tools/attackcheck verdict -needs-env NEEDS `)
	if !step.Match(data) {
		t.Error("ci.yml writes no verdict, or writes one for a reduced run")
	}
}

func TestProofPatternExclusions(t *testing.T) {
	run, ok := selectorProofRun("go run ./tools/ci/testselect go -- ./internal/panel/... '!./internal/panel/auth/...'")
	if !ok {
		t.Fatal("pattern exclusion not understood")
	}
	for pkg, want := range map[string]bool{
		"./internal/panel":          true,
		"./internal/panel/servers":  true,
		"./internal/panel/auth":     false,
		"./internal/panel/auth/api": false,
		"./internal/panel/authz":    true,
		"./internal/daemon":         false,
	} {
		if got := run.covers(target{pkg, "TestX"}); got != want {
			t.Errorf("%s: covered = %t, want %t", pkg, got, want)
		}
	}
	for _, bad := range []string{"'!internal/panel'", "'!!./internal/panel'", "'!./internal/../x'"} {
		if _, ok := selectorProofRun("go run ./tools/ci/testselect go -- ./... " + bad); ok {
			t.Errorf("accepted the pattern %s", bad)
		}
	}
}
