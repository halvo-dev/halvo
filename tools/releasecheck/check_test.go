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
const (
	published       = "v1.0.0-beta.1"
	publishedCommit = "cccccccccccccccccccccccccccccccccccccccc"
)

// passingPerf is the generated results block of an absolute smoke run that
// meets the v1 bar (ADR-0049).
const passingPerf = "**Release gate: PASS (absolute smoke).**\n\nThe bar: Variant, Bots, MSPT p99: prose above the results is ignored.\n\n<!-- gate-results -->\n\n- Measured commit: " + candidate + "\n- Variant: halvod-default\n- Bots: 40\n- D70 load valid: true\n- Memory limit matches L: true\n- OOM kills: 0\n- MSPT p99: 31.4 ms\n"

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
	// The fake unsigned build leaves one clean artifact and the source
	// archive for the secret scan of criterion 14.
	if version, ok := strings.CutPrefix(call, "task release:build VERSION="); ok {
		dir := filepath.Join(f.c.root, "dist", "releases", version)
		writeArtifact(f.t, dir, "manifest.json", []byte(`{"version":"`+version+`"}`+"\n"))
		writeArtifact(f.t, dir, "halvod-sources_"+version+".tar", sourceArchive(f.t, "halvod-sources_"+version, sourceMembers()))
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
	f.write("packaging/image-halvod/source-packages.txt", sourceList())
	f.write("specs/PARITY-COVERAGE.md", "| P-BASE-01 | Domain | claimed | SPEC-0001 |\n")
	f.write("docs/parity/v1-parity-list.md", "P-BASE-01\n")
	f.write("tasks/TASK-0001-fixture.md", "---\nid: TASK-0001\nspec: specs/SPEC-0001-fixture.md\nstatus: done\nsecurity_critical: false\nparity: [P-BASE-01]\n---\n")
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
	checklist += "<!-- accheck:manual:begin -->\n| SPEC-0015 AC-06 | reason | steps | evidence | Jonas | 2026-11-28 |\n<!-- accheck:manual:end -->\n"
	for _, section := range []struct {
		heading    string
		criterion  int
		stableOnly bool
	}{{"v1 residual acceptance (batched, SPEC-0015 D13)", 2, false}, {"External review and pentest decision (D9/D28)", 10, false}, {"Release prerequisites", 9, false}, {"RC result: v1.0.0-rc.1 before v1.0.0", 9, true}} {
		checklist += "\n## " + section.heading + "\n\n| ID | What Jonas confirms | Evidence | Yes/no | Name | Date |\n|---|---|---|---|---|---|\n"
		for _, s := range minimumSignoffs {
			if s.criterion == section.criterion && s.stableOnly == section.stableOnly {
				checklist += "| " + s.id + " | confirm fixture | fixture evidence | yes | Jonas | 2026-11-28 |\n"
			}
		}
	}
	for _, b := range batchSections {
		checklist += "\n## " + b.prefix + " (" + b.batch + ")\n\n| ID | What is accepted or checked | Evidence |\n|---|---|---|\n"
		for _, id := range minimumItems[b.batch] {
			checklist += "| " + id + " | item fixture | fixture evidence |\n"
		}
	}
	// FINAL-GO is never set by releasecheck; the ready fixture leaves it open.
	checklist += "\n## Final release go (Jonas only; never set by releasecheck)\n\n| ID | What Jonas confirms | Evidence | Yes/no | Name | Date |\n|---|---|---|---|---|---|\n| FINAL-GO | approve | |  |  |  |\n"
	f.write("docs/release/jonas-release-checklist.md", checklist)
	f.write("docs/release/perf.md", passingPerf)
	f.write("ci/commit.txt", candidate+"\n")
	f.write("ci/ac-results-go/results.tsv", "github.com/halvo/halvo/internal/p\tTestParity\tpass\n")
	f.write("fresh/commit.txt", candidate+"\n")
	f.write("fresh/report.md", "**Result: passed**\n| ↳ Measurement conditions: 4 vCPU, NVMe, 1 Gbit/s | | |\n| ↳ Paper reachable | 4m59s | |\n| ↳ panel usable | 1m59s | |\n")
	f.write("test/upgrade/start-points.txt", "# fixture\n"+published+" "+publishedCommit+"\n")
	f.write("docs/release/evidence/upgrade/2026-11-28-aaaaaaaaaaaa.md", "- Commit: "+candidate+"\n- Exit code: 0\n\n## Results\n")
	f.write("docs/release/evidence/upgrade/2026-11-28-aaaaaaaaaaaa.results.tsv", "github.com/halvo/halvo/test/upgrade\tExpandOnly/"+published+"\tpass\ngithub.com/halvo/halvo/test/upgrade\tPublished/"+published+"\tpass\ngithub.com/halvo/halvo/test/upgrade\tTestOldDaemonRefusedUntilUpgraded\tpass\ngithub.com/halvo/halvo/test/upgrade\tCandidateSelfUpdateAndRollback\tpass\n")
	return f
}

// failingCriterion seeds one failure of criterion id into a ready fixture.
type failingCriterion struct {
	id     int
	mutate func(*fixture)
}

// failingCriteria are the seeded failures, one per criterion. TASK-0613
// runs them under the beta profile as well.
func failingCriteria() []failingCriterion {
	return []failingCriterion{
		{1, func(f *fixture) { f.replace("tasks/TASK-0001-fixture.md", "status: done", "status: review") }},
		{2, func(f *fixture) { f.replace("docs/security/walkthrough/g1.md", "mitigated", "gap") }},
		{3, func(f *fixture) { f.fail = "go run ./tools/attackcheck" }},
		{4, func(f *fixture) { f.replace("docs/release/perf.md", "PASS (absolute", "NOT RUN (absolute") }},
		{5, func(f *fixture) { f.acReport = "missing SPEC-0001 AC-01\n" + cleanACReport }},
		{6, func(f *fixture) { f.replace("fresh/report.md", "1m59s", "4m1s") }},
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
}

// Task: TASK-0518 AC-02
func TestEveryFailingCriterion(t *testing.T) {
	cases := failingCriteria()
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

// Task: TASK-0518 AC-02
func TestAwaitingJonasAndReadyVerdict(t *testing.T) {
	f := newFixture(t)
	var b bytes.Buffer
	if code := printReport(&b, evaluate(f.c, f.run)); code != 0 {
		t.Fatalf("clean fixture exit %d: %s", code, b.String())
	}
	if !strings.Contains(b.String(), "Verdict: ready for Jonas's decision") {
		t.Fatal(b.String())
	}
	f.acReport = "awaiting Jonas SPEC-0015 AC-06 (D)\n" + cleanACReport
	rows := evaluate(f.c, f.run)
	if len(rows[4].problems) == 0 || !strings.Contains(strings.Join(rows[4].problems, " "), "awaiting Jonas") {
		t.Fatal(rows[4])
	}
}

// Task: TASK-0518 AC-02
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

// Task: TASK-0518 AC-02
func TestFreshInstallTargetsBlockOnlyGrossRegression(t *testing.T) {
	for _, test := range []struct{ old, new string }{
		{"panel usable", "panel installed"}, {"4m59s", "10m1s"}, {"1m59s", "4m1s"}, {"1m59s", "0s"}, {"1m59s", "invalid"},
		{"Result: passed", "Result: failed"},
		{"| ↳ Measurement conditions: 4 vCPU, NVMe, 1 Gbit/s | | |\n", ""},
		{"Measurement conditions: 4 vCPU, NVMe, 1 Gbit/s ", "Measurement conditions:  "},
	} {
		f := newFixture(t)
		f.replace("fresh/report.md", test.old, test.new)
		if _, err := checkFreshVM(f.c.root, f.c.freshVM, candidate); err == nil {
			t.Fatalf("accepted %q -> %q", test.old, test.new)
		}
	}
	// Within the targets: no note. Above a target but at most twice it:
	// passes with a note naming the time (the targets are not blockers).
	f := newFixture(t)
	if notes, err := checkFreshVM(f.c.root, rootPath(f.c.root, f.c.freshVM), candidate); err != nil || len(notes) != 0 {
		t.Fatalf("within targets: %v %v", notes, err)
	}
	f.replace("fresh/report.md", "4m59s", "10m0s")
	f.replace("fresh/report.md", "1m59s", "4m0s")
	notes, err := checkFreshVM(f.c.root, f.c.freshVM, candidate)
	if err != nil || len(notes) != 2 || !strings.Contains(notes[0], "panel usable took 4m0s") || !strings.Contains(notes[1], "Paper reachable took 10m0s") {
		t.Fatalf("at twice the targets: %v %v", notes, err)
	}
	rows := evaluate(f.c, f.run)
	if len(rows[5].problems) != 0 || len(rows[5].notes) != 2 {
		t.Fatalf("criterion 6: %+v", rows[5])
	}
}

// Task: TASK-0518 AC-02
func TestPerfAbsoluteBar(t *testing.T) {
	run := (&fixture{}).run
	if err := checkPerf(passingPerf, candidate, run); err != nil {
		t.Fatal(err)
	}
	if err := checkPerf(strings.Replace(passingPerf, "31.4 ms", "50 ms", 1), candidate, run); err != nil {
		t.Fatalf("p99 of exactly one tick rejected: %v", err)
	}
	for _, test := range []struct{ old, new string }{
		{"PASS (absolute smoke)", "NOT RUN (absolute smoke)"},
		{"PASS (absolute smoke)", "PASS (dedicated-machine run)"},
		{"<!-- gate-results -->", ""},
		{candidate, strings.Repeat("b", 40)},
		{"halvod-default", "wings-default"},
		{"Bots: 40", "Bots: 2"},
		{"D70 load valid: true", "D70 load valid: false"},
		{"Memory limit matches L: true", "Memory limit matches L: false"},
		{"OOM kills: 0", "OOM kills: 1"},
		{"31.4 ms", "50.1 ms"},
		{"31.4 ms", "31.4"},
		{"31.4 ms", "0 ms"},
		{"- MSPT p99: 31.4 ms\n", ""},
	} {
		if err := checkPerf(strings.Replace(passingPerf, test.old, test.new, 1), candidate, run); err == nil {
			t.Errorf("accepted %q -> %q", test.old, test.new)
		}
	}
}

// Task: TASK-0518 AC-01, AC-02
func TestUpgradeStartPointsArePublishedVersions(t *testing.T) {
	for _, bad := range []string{
		"M1/TASK-0011 96256de2835b593e4b3474a4e46f70183c886ced\n", // a dev-build integration merge
		"1.0.0-beta.1 " + publishedCommit + "\n",
		"v1.0 " + publishedCommit + "\n",
		"v1.0.0-beta.1 abc1234\n",
		"v1.0.0-beta.1 " + publishedCommit + "\nv1.0.0-beta.1 " + strings.Repeat("d", 40) + "\n",
		"v1.0.0-beta.1 " + publishedCommit + "\nv1.0.0-beta.2 " + publishedCommit + "\n",
	} {
		f := newFixture(t)
		f.write("test/upgrade/start-points.txt", bad)
		if _, err := checkUpgrade(f.c.root, candidate, false, f.run); err == nil {
			t.Errorf("accepted start points %q", bad)
		}
	}
	// A published start point needs both its expand-only and its upgrade result.
	for _, name := range []string{"ExpandOnly/", "Published/"} {
		f := newFixture(t)
		f.replace("docs/release/evidence/upgrade/2026-11-28-aaaaaaaaaaaa.results.tsv", name+published+"\tpass", name+published+"\tfail")
		if _, err := checkUpgrade(f.c.root, candidate, false, f.run); err == nil {
			t.Errorf("accepted missing %s%s", name, published)
		}
	}
	// Before the first published version: a pre-release passes on the
	// local candidate → candidate+1 run, with a note; a stable release
	// cannot, and the evidence must record that no start point exists.
	f := newFixture(t)
	f.write("test/upgrade/start-points.txt", "# No published version yet.\n")
	if _, err := checkUpgrade(f.c.root, candidate, false, f.run); err == nil {
		t.Fatal("accepted evidence that does not record the missing published start point")
	}
	f.write("docs/release/evidence/upgrade/2026-11-28-aaaaaaaaaaaa.results.tsv", "github.com/halvo/halvo/test/upgrade\tNoPublishedStartPoint\tpass\ngithub.com/halvo/halvo/test/upgrade\tTestOldDaemonRefusedUntilUpgraded\tpass\ngithub.com/halvo/halvo/test/upgrade\tCandidateSelfUpdateAndRollback\tpass\n")
	notes, err := checkUpgrade(f.c.root, candidate, false, f.run)
	if err != nil || len(notes) != 1 || !strings.Contains(notes[0], "no published start point exists yet") {
		t.Fatalf("pre-release without published start point: %v %v", notes, err)
	}
	if _, err := checkUpgrade(f.c.root, candidate, true, f.run); err == nil {
		t.Fatal("stable release accepted without a published start point")
	}
	for _, name := range []string{"TestOldDaemonRefusedUntilUpgraded", "CandidateSelfUpdateAndRollback"} {
		f.replace("docs/release/evidence/upgrade/2026-11-28-aaaaaaaaaaaa.results.tsv", name+"\tpass", name+"\tskip")
		if _, err := checkUpgrade(f.c.root, candidate, false, f.run); err == nil {
			t.Errorf("accepted upgrade evidence without %s", name)
		}
		f.replace("docs/release/evidence/upgrade/2026-11-28-aaaaaaaaaaaa.results.tsv", name+"\tskip", name+"\tpass")
	}
}

// Task: TASK-0518 AC-02
func TestChecklistValidationAndStableRCResult(t *testing.T) {
	fm := newFixture(t)
	fm.replace("docs/release/jonas-release-checklist.md", "| SPEC-0015 AC-06 | reason | steps | evidence | Jonas | 2026-11-28 |", "| SPEC-0015 AC-06 | reason | steps | evidence |  |  |")
	if len(evaluate(fm.c, fm.run)[4].problems) == 0 {
		t.Fatal("unsigned manual AC accepted")
	}
	for _, bad := range []string{"| no | Jonas | 2026-11-28 |", "| yes | Agent | 2026-11-28 |", "| yes | Jonas | 2026-02-30 |", "|  |  |  |"} {
		f := newFixture(t)
		f.replace("docs/release/jonas-release-checklist.md", "| yes | Jonas | 2026-11-28 |", bad)
		if len(evaluate(f.c, f.run)[9].problems) == 0 {
			t.Fatalf("accepted %s", bad)
		}
	}
	// The RC result and its checks bind a stable release only.
	for _, mutate := range []struct{ old, new string }{
		{"| RC-RESULT | confirm fixture | fixture evidence | yes", "| RC-RESULT | confirm fixture | fixture evidence | no"},
		{"| RC-SOAK | item fixture | fixture evidence |", "| RC-SOAK | item fixture |  |"},
		{"| RC-UPDATE | item fixture | fixture evidence |\n", ""},
	} {
		f := newFixture(t)
		f.replace("docs/release/jonas-release-checklist.md", mutate.old, mutate.new)
		if rows := evaluate(f.c, f.run); len(rows[8].problems) != 0 {
			t.Fatalf("pre-release required the RC result (%q): %+v", mutate.new, rows[8])
		}
		f.c.version = "1.0.0"
		if len(evaluate(f.c, f.run)[8].problems) == 0 {
			t.Fatalf("stable accepted incomplete RC result: %q", mutate.new)
		}
	}
	if err := approval("| BLOCKERS | x | evidence | yes | Jonas | 2026-11-28 |\n| BLOCKERS | x | evidence | yes | Jonas | 2026-11-28 |", "BLOCKERS"); err == nil {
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
				f.write("tasks/"+id+"-fixture.md", fmt.Sprintf("---\nid: %s\nspec: specs/SPEC-0001-fixture.md\nstatus: %s\nsecurity_critical: false\nparity: []\n---\n", id, status))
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

// Task: TASK-0518 AC-02
func TestBatchedResidualAcceptance(t *testing.T) {
	const checklist = "docs/release/jonas-release-checklist.md"
	signed := "| V1-RESIDUALS | confirm fixture | fixture evidence | yes | Jonas | 2026-11-28 |\n"
	for _, mutation := range []string{"open", "no", "removed"} {
		f := newFixture(t)
		switch mutation {
		case "open":
			f.replace(checklist, signed, "| V1-RESIDUALS | confirm fixture | fixture evidence |  |  |  |\n")
		case "no":
			f.replace(checklist, signed, "| V1-RESIDUALS | confirm fixture | fixture evidence | no | Jonas | 2026-11-28 |\n")
		case "removed":
			f.replace(checklist, signed, "")
		}
		if !strings.Contains(strings.Join(evaluate(f.c, f.run)[1].problems, "\n"), "V1-RESIDUALS:") {
			t.Fatalf("V1-RESIDUALS %s accepted", mutation)
		}
	}
	for _, id := range minimumItems["V1-RESIDUALS"] {
		item := "| " + id + " | item fixture | fixture evidence |\n"
		for _, mutation := range []string{"removed", "no evidence", "duplicate", "signed one by one"} {
			t.Run(id+"/"+mutation, func(t *testing.T) {
				f := newFixture(t)
				switch mutation {
				case "removed":
					f.replace(checklist, item, "")
				case "no evidence":
					f.replace(checklist, item, "| "+id+" | item fixture |  |\n")
				case "duplicate":
					f.replace(checklist, item, item+item)
				case "signed one by one":
					f.replace(checklist, item, "| "+id+" | item fixture | fixture evidence | yes | Jonas | 2026-11-28 |\n")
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
	// A residual a walk-through newly marks "needs Jonas" must be listed.
	f := newFixture(t)
	f.replace("docs/security/walkthrough/g1.md", "| T-B01 | mitigated |", "| T-B01 | accepted residual | needs Jonas sign-off |")
	if !strings.Contains(strings.Join(evaluate(f.c, f.run)[1].problems, "\n"), "T-B01: not listed") {
		t.Fatal("new residual accepted without a listed item")
	}
	f.replace(checklist, "| T-A05 | item fixture |", "| T-B01 | new residual | g1.md |\n| T-A05 | item fixture |")
	if rows := evaluate(f.c, f.run); len(rows[1].problems) != 0 {
		t.Fatalf("listed new residual rejected: %+v", rows[1])
	}
}

// Task: TASK-0318 AC-01
func TestSignoffRowsDerivedFromChecklistSections(t *testing.T) {
	open := " | new decision | evidence |  |  |  |\n"
	for _, test := range []struct {
		name, section, id string
		criterion         int
	}{
		{"new decision in the residual section", "## v1 residual acceptance (batched, SPEC-0015 D13)\n", "T-X99", 2},
		{"retired per-row section fails closed", "## S-16 packet refresh: open decisions\n\n| ID | What Jonas confirms | Evidence | Yes/no | Name | Date |\n|---|---|---|---|---|---|\n", "S16-NEW-ROW", 9},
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
				text = strings.Replace(text, "| V1-RESIDUALS |", "| "+test.id+open+"| V1-RESIDUALS |", 1)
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
	// The RC result binds a stable release only.
	f := newFixture(t)
	f.replace("docs/release/jonas-release-checklist.md", "| RC-RESULT | confirm fixture | fixture evidence | yes", "| RC-RESULT | confirm fixture | fixture evidence | ")
	if rows := evaluate(f.c, f.run); len(rows[8].problems) != 0 {
		t.Fatalf("pre-release required RC row: %+v", rows[8])
	}
	f.c.version = "1.0.0"
	if rows := evaluate(f.c, f.run); !strings.Contains(strings.Join(rows[8].problems, "\n"), "RC-RESULT:") {
		t.Fatalf("stable accepted open RC-RESULT: %+v", rows[8])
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
	// Every floor item of a batch is listed once, with evidence, and no
	// item is a sign-off row of its own (ADR-0049).
	// The RC checks get their evidence only during the RC phase.
	if problems := batchProblems(real, nil, false); len(problems) != 0 {
		t.Errorf("checklist residual items: %v", problems)
	}
	listed := map[string]int{}
	for _, item := range checklistItems(real) {
		if _, ok := derived[item.id]; ok {
			t.Errorf("%s: batch item is also a separate sign-off row", item.id)
		}
		if len(item.row) == 3 {
			listed[item.batch+"/"+item.id]++
		}
	}
	for _, id := range minimumItems["RC-RESULT"] {
		if listed["RC-RESULT/"+id] != 1 {
			t.Errorf("%s: want one three-column RC check row, got %d", id, listed["RC-RESULT/"+id])
		}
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
