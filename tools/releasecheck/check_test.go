package main

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/halvo/halvo/tools/internal/notes"
)

const candidate = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
const cleanACReport = "accheck (results): 481 ACs: 481 covered, 0 awaiting Jonas, 0 missing (0 allowed by test/ac-gaps.yaml); 0 errors, 0 warnings\n"

type fixture struct {
	c        config
	t        *testing.T
	calls    []string
	fail     string
	acReport string
}

func (f *fixture) write(path, text string) {
	f.t.Helper()
	path = rootPath(f.c.root, path)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		f.t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fixture) replace(path, old, new string) {
	f.t.Helper()
	text, err := readFile(f.c.root, path)
	if err != nil {
		f.t.Fatal(err)
	}
	if !strings.Contains(text, old) {
		f.t.Fatalf("fixture missing replacement %q in %s", old, path)
	}
	f.write(path, strings.ReplaceAll(text, old, new))
}

func (f *fixture) run(name string, args ...string) (string, error) {
	call := name + " " + strings.Join(args, " ")
	f.calls = append(f.calls, call)
	if f.fail != "" && strings.Contains(call, f.fail) {
		return "seeded failing gate", errors.New("exit status 7")
	}
	switch call {
	case "git rev-parse HEAD":
		return candidate, nil
	case "git status --porcelain --untracked-files=normal":
		return "", nil
	}
	if strings.HasPrefix(call, "go run ./tools/accheck") {
		return f.acReport, nil
	}
	if strings.HasPrefix(call, "git ") {
		return "", errors.New("unrelated evidence commit")
	}
	return "gate passed", nil
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	f := &fixture{t: t, c: config{root: t.TempDir(), results: "ci", freshVM: "fresh/report.md", version: "1.0.0-rc.1", now: fixedNow, fetch: notPublished}, acReport: cleanACReport}
	f.write("docs/release/notes/1.0.0-rc.1.md", "# Halvo 1.0.0-rc.1\n\nFixture.\n\n## Security\n\nNo external review yet; waiver signed.\n")
	f.write("docs/release/notes/TEMPLATE.md", releaseNotesTemplate(t))
	f.write("specs/PARITY-COVERAGE.md", "| P-BASE-01 | Domain | claimed | SPEC-0001 |\n")
	f.write("docs/parity/v1-parity-list.md", "P-BASE-01\n")
	f.write("tasks/TASK-0001-fixture.md", "---\nid: TASK-0001\nspec: specs/SPEC-0001-fixture.md\nstatus: done\nparity: [P-BASE-01]\n---\n")
	for i := 1; i <= 7; i++ {
		f.write(fmt.Sprintf("docs/security/walkthrough/g%d.md", i), fmt.Sprintf("| ID | Status |\n| T-B%02d | mitigated |\n", i))
	}
	bugs := "| ID | Row | Spec | Implementation | Proving test or AC | Status |\n"
	for _, group := range []struct {
		id    string
		count int
	}{{"D1", 16}, {"D2", 14}, {"D3", 3}, {"E1", 7}, {"E2", 4}, {"E3", 27}} {
		for i := 1; i <= group.count; i++ {
			bugs += fmt.Sprintf("| %s-%02d | bug | SPEC-0001 D1 | impl | TestParity internal/p/proof_test.go:12 [go] | mitigated |\n", group.id, i)
		}
	}
	f.write("docs/security/walkthrough/privacy-parity-bugs.md", bugs)
	checklist := "Candidate commit: " + candidate + "\n\n"
	checklist += "<!-- accheck:manual:begin -->\n| SPEC-0015 AC-09 | reason | steps | evidence | Jonas | 2026-11-28 |\n<!-- accheck:manual:end -->\n| MANUAL SPEC-0015 AC-09 | confirm | evidence | yes |\n"
	for _, section := range []struct {
		heading    string
		criterion  int
		stableOnly bool
	}{{"Residual acceptance (SPEC-0015 D13)", 2, false}, {"Performance: missed M3 gate (D17)", 4, false}, {"External review and pentest decision (D9/D28)", 10, false}, {"Release prerequisites", 9, false}, {"RC plan: v1.0.0-rc.1 before v1.0.0", 9, true}} {
		checklist += "\n## " + section.heading + "\n\n| ID | What Jonas confirms | Evidence | Yes/no | Name | Date |\n|---|---|---|---|---|---|\n"
		for _, s := range minimumSignoffs {
			if s.criterion == section.criterion && s.stableOnly == section.stableOnly {
				checklist += "| " + s.id + " | confirm fixture | fixture evidence | yes | Jonas | 2026-11-28 |\n"
			}
		}
	}
	// FINAL-GO is never set by releasecheck; the ready fixture leaves it open.
	checklist += "\n## Final release go (Jonas only; never set by releasecheck)\n\n| ID | What Jonas confirms | Evidence | Yes/no | Name | Date |\n|---|---|---|---|---|---|\n| FINAL-GO | approve | |  |  |  |\n"
	f.write("docs/release/jonas-release-checklist.md", checklist)
	f.write("docs/release/perf.md", "**Release gate: PASS (dedicated-machine run).**\n- Measured commit: "+candidate+"\nD32: evaluated=true, passed=true; ok\n")
	f.write("ci/commit.txt", candidate+"\n")
	f.write("ci/ac-results-go/results.tsv", "github.com/halvo/halvo/internal/p\tTestParity\tpass\n")
	f.write("fresh/commit.txt", candidate+"\n")
	f.write("fresh/report.md", "**Result: passed**\n| ↳ Paper reachable | 4m59s | |\n| ↳ panel usable | 1m59s | |\n")
	f.write("test/upgrade/start-points.txt", "# fixture\nM1/TASK-0001 "+candidate+"\n")
	f.write("docs/release/evidence/upgrade/2026-11-28-aaaaaaaaaaaa.md", "- Commit: "+candidate+"\n- Exit code: 0\n\n## Results\n")
	f.write("docs/release/evidence/upgrade/2026-11-28-aaaaaaaaaaaa.results.tsv", "github.com/halvo/halvo/test/upgrade\tExpandOnly/M1-TASK-0001\tpass\ngithub.com/halvo/halvo/test/upgrade\tHistorical/M1-TASK-0001\tpass\ngithub.com/halvo/halvo/test/upgrade\tTestOldDaemonRefusedUntilUpgraded\tpass\ngithub.com/halvo/halvo/test/upgrade\tCandidateSelfUpdateAndRollback\tpass\n")
	return f
}

// AC: SPEC-0015 AC-09
func TestEveryFailingCriterion(t *testing.T) {
	cases := []struct {
		id     int
		mutate func(*fixture)
	}{
		{1, func(f *fixture) { f.replace("tasks/TASK-0001-fixture.md", "status: done", "status: review") }},
		{2, func(f *fixture) { f.replace("docs/security/walkthrough/g1.md", "mitigated", "gap") }},
		{3, func(f *fixture) { f.fail = "go run ./tools/attackcheck" }},
		{4, func(f *fixture) { f.replace("docs/release/perf.md", "PASS", "NOT RUN") }},
		{5, func(f *fixture) { f.acReport = "missing SPEC-0001 AC-01\n" + cleanACReport }},
		{6, func(f *fixture) { f.replace("fresh/report.md", "1m59s", "2m1s") }},
		{7, func(f *fixture) {
			f.replace("docs/release/evidence/upgrade/2026-11-28-aaaaaaaaaaaa.md", "Exit code: 0", "Exit code: 1")
		}},
		{8, func(f *fixture) { f.fail = "task docs:check" }},
		{9, func(f *fixture) { f.fail = "task release:build" }},
		{10, func(f *fixture) {
			f.replace("docs/release/jonas-release-checklist.md", "| EXTERNAL-REVIEW | confirm fixture | fixture evidence | yes", "| EXTERNAL-REVIEW | confirm fixture | fixture evidence | no")
		}},
		{11, func(f *fixture) { f.replace("ci/ac-results-go/results.tsv", "\tpass", "\tskip") }},
		{12, func(f *fixture) { f.fail = "task license:audit" }},
		{13, func(f *fixture) { f.fail = "task vuln" }},
		{14, func(f *fixture) { f.fail = "task release:repro" }},
		{15, func(f *fixture) { f.fail = "task a11y" }},
		{16, func(f *fixture) { f.fail = "task gen:check" }},
		{17, func(f *fixture) { f.fail = "go run ./tools/attackcheck -release" }},
	}
	for _, tc := range cases {
		t.Run(fmt.Sprint(tc.id), func(t *testing.T) {
			f := newFixture(t)
			tc.mutate(f)
			rows := evaluate(f.c, f.run)
			if len(rows) != 17 || len(rows[tc.id-1].problems) == 0 {
				t.Fatalf("criterion %d did not reject fixture: %+v", tc.id, rows)
			}
			var b bytes.Buffer
			if code := printReport(&b, rows); code != 1 || strings.Count(b.String(), "Verdict:") != 1 {
				t.Fatalf("bad verdict %d: %s", code, b.String())
			}
		})
	}
}

// Task: TASK-0478 AC-01
func TestStaticAttackcheckRunsOnce(t *testing.T) {
	f := newFixture(t)
	const static = "go run ./tools/attackcheck"
	rows := evaluate(f.c, func(name string, args ...string) (string, error) {
		call := name + " " + strings.Join(args, " ")
		if call == static {
			f.calls = append(f.calls, call)
			return "static finding", errors.New("exit status 1")
		}
		return f.run(name, args...)
	})
	var staticCalls, releaseCalls int
	for _, call := range f.calls {
		if call == static {
			staticCalls++
		}
		if strings.HasPrefix(call, static+" -release ") {
			releaseCalls++
		}
	}
	if staticCalls != 1 || releaseCalls != 1 {
		t.Fatalf("static/release attackcheck calls = %d/%d, want 1/1", staticCalls, releaseCalls)
	}
	for _, id := range []int{2, 3} {
		if got := strings.Join(rows[id-1].problems, "\n"); !strings.Contains(got, "static finding") {
			t.Errorf("criterion %d lost the static finding: %q", id, got)
		}
	}
	if len(rows[16].problems) != 0 {
		t.Errorf("release-mode result was replaced with the static failure: %v", rows[16].problems)
	}
}

// AC: SPEC-0015 AC-09
func TestAwaitingJonasAndReadyVerdict(t *testing.T) {
	f := newFixture(t)
	var b bytes.Buffer
	if code := printReport(&b, evaluate(f.c, f.run)); code != 0 {
		t.Fatalf("clean fixture exit %d: %s", code, b.String())
	}
	if !strings.Contains(b.String(), "Verdict: ready for Jonas's decision") {
		t.Fatal(b.String())
	}
	f.acReport = "awaiting Jonas SPEC-0015 AC-09 (D)\n" + cleanACReport
	rows := evaluate(f.c, f.run)
	if len(rows[4].problems) == 0 || !strings.Contains(strings.Join(rows[4].problems, " "), "awaiting Jonas") {
		t.Fatal(rows[4])
	}
}

// AC: SPEC-0015 AC-09
func TestPlanContinuesAndCannotPublish(t *testing.T) {
	f := newFixture(t)
	f.fail = "task license:audit"
	_ = evaluate(f.c, f.run)
	calls := strings.Join(f.calls, "\n")
	if strings.Index(calls, "go run ./tools/attackcheck -release") > strings.Index(calls, "task release:repro") {
		t.Fatal("CI proof check ran after repro dirtied the evidence tree")
	}
	for _, required := range []string{"task release:build VERSION=1.0.0-rc.1", "task vuln", "task release:sbom", "task release:repro", "task a11y", "task i18n:check", "task gen:check", "go run ./tools/attackcheck -release"} {
		if !strings.Contains(calls, required) {
			t.Fatalf("missing %s", required)
		}
	}
	for _, forbidden := range []string{"release:sign", "release:verify", "publish", "upload", "git tag", "git push", "gh ", "minisign ", "perf:gate", "test:fresh-vm", "task test"} {
		if strings.Contains(calls, forbidden) {
			t.Fatalf("forbidden command %s: %s", forbidden, calls)
		}
	}
}

func TestCandidateBindingAndMissingInputs(t *testing.T) {
	for _, kind := range []string{"ci", "fresh", "performance", "upgrade", "checklist", "dirty", "unknown-residual"} {
		t.Run(kind, func(t *testing.T) {
			f := newFixture(t)
			id := 0
			switch kind {
			case "ci":
				f.replace("ci/commit.txt", candidate, strings.Repeat("b", 40))
				id = 5
			case "fresh":
				f.replace("fresh/commit.txt", candidate, strings.Repeat("b", 40))
				id = 6
			case "performance":
				f.replace("docs/release/perf.md", candidate, strings.Repeat("b", 40))
				id = 4
			case "upgrade":
				f.replace("docs/release/evidence/upgrade/2026-11-28-aaaaaaaaaaaa.md", candidate, strings.Repeat("b", 40))
				id = 7
			case "checklist":
				f.replace("docs/release/jonas-release-checklist.md", candidate, strings.Repeat("b", 40))
				id = 2
			case "dirty":
				f.fail = "git status"
				id = 1
			case "unknown-residual":
				f.replace("docs/security/walkthrough/g1.md", "| T-B01 | mitigated |", "| T-B01 | accepted residual | needs Jonas sign-off |")
				id = 2
			}
			if len(evaluate(f.c, f.run)[id-1].problems) == 0 {
				t.Fatalf("%s evidence accepted", kind)
			}
		})
	}
	f := newFixture(t)
	f.c.results = ""
	f.c.freshVM = ""
	rows := evaluate(f.c, f.run)
	for _, id := range []int{5, 6, 11, 17} {
		if len(rows[id-1].problems) == 0 {
			t.Fatalf("missing input accepted for %d", id)
		}
	}
}

func TestFreshBudgetsAndOldReport(t *testing.T) {
	for _, test := range []struct{ old, new string }{{"panel usable", "panel installed"}, {"4m59s", "5m1s"}, {"1m59s", "0s"}, {"1m59s", "invalid"}, {"Result: passed", "Result: failed"}} {
		f := newFixture(t)
		f.replace("fresh/report.md", test.old, test.new)
		if err := checkFreshVM(f.c.root, f.c.freshVM, candidate); err == nil {
			t.Fatalf("accepted %s", test.new)
		}
	}
	f := newFixture(t)
	f.replace("fresh/report.md", "4m59s", "5m0s")
	f.replace("fresh/report.md", "1m59s", "2m0s")
	if err := checkFreshVM(f.c.root, rootPath(f.c.root, f.c.freshVM), candidate); err != nil {
		t.Fatal(err)
	}
}

func TestChecklistValidationAndStableSoak(t *testing.T) {
	fm := newFixture(t)
	fm.replace("docs/release/jonas-release-checklist.md", "| MANUAL SPEC-0015 AC-09 | confirm | evidence | yes |", "| MANUAL SPEC-0015 AC-09 | confirm | evidence | no |")
	if len(evaluate(fm.c, fm.run)[4].problems) == 0 {
		t.Fatal("manual no decision accepted")
	}
	for _, bad := range []string{"| no | Jonas | 2026-11-28 |", "| yes | Agent | 2026-11-28 |", "| yes | Jonas | 2026-02-30 |", "|  |  |  |"} {
		f := newFixture(t)
		f.replace("docs/release/jonas-release-checklist.md", "| yes | Jonas | 2026-11-28 |", bad)
		if len(evaluate(f.c, f.run)[9].problems) == 0 {
			t.Fatalf("accepted %s", bad)
		}
	}
	f := newFixture(t)
	f.c.version = "1.0.0"
	f.replace("docs/release/jonas-release-checklist.md", "| RC-INSTALL | confirm fixture | fixture evidence | yes", "| RC-INSTALL | confirm fixture | fixture evidence | no")
	if len(evaluate(f.c, f.run)[8].problems) == 0 {
		t.Fatal("stable accepted incomplete RC plan")
	}
	if err := approval("| M3-GATE | x | evidence | yes | Jonas | 2026-11-28 |\n| M3-GATE | x | evidence | yes | Jonas | 2026-11-28 |", "M3-GATE"); err == nil {
		t.Fatal("duplicate approvals accepted")
	}
}

func TestEvidenceOnlyAncestry(t *testing.T) {
	old := strings.Repeat("b", 40)
	for _, test := range []struct {
		diff string
		want bool
	}{{"docs/release/evidence/upgrade/x.md\n", true}, {"internal/panel/auth/x.go\n", false}, {"docs/release/perf.md\n", false}, {"docs/release/evidence-other/x.md\n", false}} {
		run := func(name string, args ...string) (string, error) {
			if args[0] == "diff" {
				return test.diff, nil
			}
			return "", nil
		}
		if got := sameEvidenceTree(old, candidate, run); got != test.want {
			t.Fatalf("diff %q: %t", test.diff, got)
		}
	}
}

func TestReleaseRecordAncestryAvoidsSelfReferentialCommit(t *testing.T) {
	old := strings.Repeat("b", 40)
	for _, test := range []struct {
		diff string
		want bool
	}{{"docs/release/perf.md\ndocs/release/jonas-release-checklist.md\n", true}, {"tools/releasecheck/check.go\n", false}, {"docs/operator/install.md\n", false}} {
		run := func(_ string, args ...string) (string, error) {
			if args[0] == "diff" {
				return test.diff, nil
			}
			return "", nil
		}
		if got := sameReportTree(old, candidate, run); got != test.want {
			t.Fatalf("diff %q accepted=%t", test.diff, got)
		}
	}
}

func TestParityRejectsMissingUnknownAndNotDone(t *testing.T) {
	for _, state := range []string{"uncovered", "implemented, unclaimed", "claimed, remainder uncovered"} {
		f := newFixture(t)
		f.replace("specs/PARITY-COVERAGE.md", "claimed", state)
		if err := checkParity(f.c.root); err == nil {
			t.Fatal(state)
		}
	}
	f := newFixture(t)
	f.write("docs/parity/v1-parity-list.md", "P-BASE-01\nP-BASE-02\n")
	if err := checkParity(f.c.root); err == nil {
		t.Fatal("missing parity item accepted")
	}
	f = newFixture(t)
	f.replace("specs/PARITY-COVERAGE.md", "claimed", "not v1")
	f.replace("tasks/TASK-0001-fixture.md", "status: done", "status: draft")
	if err := checkParity(f.c.root); err != nil {
		t.Fatal(err)
	}
}

func TestParityTaskStatuses(t *testing.T) {
	cases := []struct {
		name     string
		statuses []string
		want     string
	}{
		{
			name:     "canceled and done",
			statuses: []string{"canceled", "done"},
		},
		{
			name:     "only canceled",
			statuses: []string{"canceled"},
			want:     "P-BASE-01: no implementing task found",
		},
		{
			name:     "review and done",
			statuses: []string{"review", "done"},
			want:     "TASK-0001 is review, requires done for claimed parity (D26)",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := &fixture{t: t, c: config{root: t.TempDir()}}
			f.write("specs/PARITY-COVERAGE.md", "| P-BASE-01 | Domain | claimed | SPEC-0001 |\n")
			f.write("docs/parity/v1-parity-list.md", "P-BASE-01\n")
			for i, status := range tc.statuses {
				id := fmt.Sprintf("TASK-%04d", i+1)
				f.write("tasks/"+id+"-fixture.md", fmt.Sprintf("---\nid: %s\nspec: specs/SPEC-0001-fixture.md\nstatus: %s\nparity: []\n---\n", id, status))
			}
			var got string
			if err := checkParity(f.c.root); err != nil {
				got = err.Error()
			}
			if got != tc.want {
				t.Errorf("checkParity() = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestProofFailuresWinAndIdentityMatters(t *testing.T) {
	f := newFixture(t)
	f.write("ci/ac-results-go/results.tsv", "github.com/halvo/halvo/internal/p\tTestParity\tpass\ngithub.com/halvo/halvo/internal/p\tTestParity\tfail\n")
	if err := checkParityProofs(f.c.root, f.c.results); err == nil {
		t.Fatal("failure lost to pass")
	}
	f.write("ci/ac-results-go/results.tsv", "github.com/halvo/halvo/internal/other\tTestParity\tpass\n")
	if err := checkParityProofs(f.c.root, f.c.results); err == nil {
		t.Fatal("unrelated same-name test accepted")
	}
	f.write("ci/ac-results-go/results.tsv", "github.com/halvo/halvo/internal/p\tTestParity\tpass\ngithub.com/halvo/halvo/internal/p\t\tfail\n")
	if err := checkParityProofs(f.c.root, f.c.results); err == nil {
		t.Fatal("package failure accepted")
	}
	f.write("ci/ac-results-go/results.tsv", "github.com/halvo/halvo/internal/p\tTestParity\tskip\n")
	f.write("ci/ac-results-web/results.tsv", "github.com/halvo/halvo/internal/p\tTestParity\tpass\n")
	if err := checkParityProofs(f.c.root, f.c.results); err == nil {
		t.Fatal("wrong CI job accepted")
	}
}

func TestGoJobFamilyProvesParity(t *testing.T) {
	const resultTSV = "github.com/halvo/halvo/internal/p\tTestParity\tpass\n"
	for _, job := range []string{"go-tests-2", "go-lint", "go-attack"} {
		t.Run(job, func(t *testing.T) {
			f := &fixture{t: t, c: config{root: t.TempDir(), results: "ci"}}
			f.write("docs/security/walkthrough/privacy-parity-bugs.md",
				"| D1-01 | bug | SPEC-0001 D1 | impl | TestParity internal/p/proof_test.go:12 [go] | mitigated |\n")
			f.write("ci/ac-results-web/results.tsv", resultTSV)
			if err := checkParityProofs(f.c.root, f.c.results); err == nil || !strings.Contains(err.Error(), "D1-01: no passing normalized CI proof") {
				t.Fatalf("without a Go artifact, want a missing proof for D1-01, got %v", err)
			}
			f.write("ci/ac-results-"+job+"/results.tsv", resultTSV)
			if err := checkParityProofs(f.c.root, f.c.results); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestJSProofLocation(t *testing.T) {
	f := newFixture(t)
	f.replace("docs/security/walkthrough/privacy-parity-bugs.md", "TestParity internal/p/proof_test.go:12 [go]", "web/app/src/proof.test.tsx:12 [web]")
	f.write("ci/ac-results-web/results.tsv", "web/app/src/proof.test.tsx\ttitle\tpass\t12\n")
	if err := checkParityProofs(f.c.root, f.c.results); err != nil {
		t.Fatal(err)
	}
	f.replace("ci/ac-results-web/results.tsv", "\t12", "\t123")
	if err := checkParityProofs(f.c.root, f.c.results); err == nil {
		t.Fatal("wrong declaration line accepted")
	}
}

func TestRecheckEvidenceSupersedesHistoricalProof(t *testing.T) {
	f := newFixture(t)
	f.replace("docs/security/walkthrough/privacy-parity-bugs.md", "| mitigated |", "| mitigated | old note | fix task | commit | TestFixed internal/fixed/fix_test.go:12 (CI `go`) |")
	if err := checkParityProofs(f.c.root, f.c.results); err == nil {
		t.Fatal("old test accepted instead of current re-check")
	}
	f.write("ci/ac-results-go/results.tsv", "github.com/halvo/halvo/internal/fixed\tTestFixed\tpass\n")
	if err := checkParityProofs(f.c.root, f.c.results); err != nil {
		t.Fatal(err)
	}
}

func TestACSummaryAndUsage(t *testing.T) {
	for _, text := range []string{"", strings.ReplaceAll(cleanACReport, "481 covered", "480 covered"), strings.ReplaceAll(cleanACReport, "0 errors", "1 errors"), strings.ReplaceAll(cleanACReport, "0 awaiting Jonas", "1 awaiting Jonas")} {
		if err := checkACReport(text); err == nil {
			t.Fatal(text)
		}
	}
	for _, args := range [][]string{{"-version", "1.0.0;touch x"}, {"-version", "v1.0.0"}, {"-version", "1.0.0-rc..1"}, {"-version", "1.0.0-rc.01"}, {"-version", "1.0.0+meta"}, {"-timeout", "0s"}, {"-unknown"}, {"extra"}} {
		var out bytes.Buffer
		if code := command(args, &out, &out); code != 2 {
			t.Fatalf("args %q exit %d", args, code)
		}
	}
}

var decisionRows = []string{"T-D10", "S16-UPD-WATCH", "S16-PRESTAGE-NODES", "S16-UPD-STABLE", "S16-PURGE", "S16-RUNNER-ROOT", "S16-QUOTA-PROBE"}

// Task: TASK-0318 AC-01
func TestMissingResidualOrDecisionApprovalFails(t *testing.T) {
	for _, id := range decisionRows {
		for _, mutation := range []string{"open", "no", "removed"} {
			t.Run(id+"/"+mutation, func(t *testing.T) {
				f := newFixture(t)
				row := "| " + id + " | confirm fixture | fixture evidence | yes | Jonas | 2026-11-28 |\n"
				switch mutation {
				case "open":
					f.replace("docs/release/jonas-release-checklist.md", row, "| "+id+" | confirm fixture | fixture evidence |  |  |  |\n")
				case "no":
					f.replace("docs/release/jonas-release-checklist.md", row, "| "+id+" | confirm fixture | fixture evidence | no | Jonas | 2026-11-28 |\n")
				case "removed":
					f.replace("docs/release/jonas-release-checklist.md", row, "")
				}
				rows := evaluate(f.c, f.run)
				if !strings.Contains(strings.Join(rows[1].problems, "\n"), id+":") {
					t.Fatalf("%s %s accepted: %+v", id, mutation, rows[1])
				}
				var b bytes.Buffer
				if code := printReport(&b, rows); code != 1 || !strings.Contains(b.String(), id) {
					t.Fatalf("verdict %d does not name %s: %s", code, id, b.String())
				}
			})
		}
	}
}

// Task: TASK-0318 AC-01
func TestSignoffRowsDerivedFromChecklistSections(t *testing.T) {
	open := " | new decision | evidence |  |  |  |\n"
	for _, test := range []struct {
		name, section, id string
		criterion         int
	}{
		{"new residual row", "## Residual acceptance (SPEC-0015 D13)\n", "T-X99", 2},
		{"new S-16 section row", "## S-16 packet refresh: open decisions\n\n| ID | What Jonas confirms | Evidence | Yes/no | Name | Date |\n|---|---|---|---|---|---|\n", "S16-NEW-ROW", 2},
		{"vulnerability exception", "## Vulnerability-policy exceptions (D14 criterion 13)\n\n| ID | What Jonas confirms | Evidence | Yes/no | Name | Date |\n|---|---|---|---|---|---|\n", "GHSA-xxxx-yyyy-zzzz", 13},
		{"unknown section fails closed", "## A future decision section\n\n| ID | What Jonas confirms | Evidence | Yes/no | Name | Date |\n|---|---|---|---|---|---|\n", "FUTURE-ROW", 9},
	} {
		t.Run(test.name, func(t *testing.T) {
			f := newFixture(t)
			text, err := readFile(f.c.root, "docs/release/jonas-release-checklist.md")
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(text, test.section) {
				text = strings.Replace(text, "| T-A05 |", "| "+test.id+open+"| T-A05 |", 1)
			} else {
				text = strings.Replace(text, "\n## Final release go", "\n"+test.section+"| "+test.id+open+"\n## Final release go", 1)
			}
			f.write("docs/release/jonas-release-checklist.md", text)
			rows := evaluate(f.c, f.run)
			if !strings.Contains(strings.Join(rows[test.criterion-1].problems, "\n"), test.id+": awaiting Jonas") {
				t.Fatalf("criterion %d accepted open %s: %+v", test.criterion, test.id, rows[test.criterion-1])
			}
		})
	}
	// RC rows, including RC-INSTALL-BUDGET, bind a stable release only.
	f := newFixture(t)
	f.replace("docs/release/jonas-release-checklist.md", "| RC-INSTALL-BUDGET | confirm fixture | fixture evidence | yes", "| RC-INSTALL-BUDGET | confirm fixture | fixture evidence | ")
	if rows := evaluate(f.c, f.run); len(rows[8].problems) != 0 {
		t.Fatalf("pre-release required RC row: %+v", rows[8])
	}
	f.c.version = "1.0.0"
	if rows := evaluate(f.c, f.run); !strings.Contains(strings.Join(rows[8].problems, "\n"), "RC-INSTALL-BUDGET:") {
		t.Fatalf("stable accepted open RC-INSTALL-BUDGET: %+v", rows[8])
	}
}

// Task: TASK-0318 AC-02
func TestCurrentChecklistFailsNamingOpenRows(t *testing.T) {
	real, err := readFile("../..", notes.Require(t, "../..", checklistPath))
	if err != nil {
		t.Fatal(err)
	}
	// The floor and the checklist agree: every minimum row is present once,
	// six columns wide, in the section that gates its criterion.
	derived := map[string]signoff{}
	for _, s := range checklistSignoffs(real) {
		derived[s.id] = s
	}
	for _, s := range minimumSignoffs {
		var found int
		for _, row := range tableRows(real) {
			if row[0] == s.id && len(row) == 6 {
				found++
			}
		}
		if found != 1 || derived[s.id] != s {
			t.Errorf("%s: checklist row count %d, derived %+v, want %+v", s.id, found, derived[s.id], s)
		}
	}
	if _, ok := derived["FINAL-GO"]; ok {
		t.Error("FINAL-GO must never be required by releasecheck")
	}
	for _, candidateLine := range []bool{false, true} {
		f := newFixture(t)
		text := real
		if candidateLine {
			text = strings.Replace(text, "Candidate commit:\n", "Candidate commit: "+candidate+"\n", 1)
		}
		f.write("docs/release/jonas-release-checklist.md", text)
		rows := evaluate(f.c, f.run)
		var b bytes.Buffer
		if code := printReport(&b, rows); code != 1 {
			t.Fatalf("current checklist passed the gate: %s", b.String())
		}
		for _, s := range minimumSignoffs {
			if s.stableOnly {
				continue
			}
			if !strings.Contains(strings.Join(rows[s.criterion-1].problems, "\n"), s.id+": awaiting Jonas") {
				t.Errorf("candidate line %v: criterion %d does not name open %s", candidateLine, s.criterion, s.id)
			}
		}
	}
}
