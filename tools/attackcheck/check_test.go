package main

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func put(t *testing.T, root, name, value string) {
	t.Helper()
	path := filepath.Join(root, name)
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(value), 0o600); err != nil {
		t.Fatal(err)
	}
}

func fixture(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	put(t, root, "go.mod", "module example.test/fixture\n\ngo 1.27.0\n")
	put(t, root, "internal/guard/guard.go", "package guard\n")
	put(t, root, "internal/guard/guard_test.go", "package guard\nimport \"testing\"\nfunc TestProof(t *testing.T) {}\nfunc FuzzOne(f *testing.F) { f.Add(\"seed\"); f.Fuzz(func(t *testing.T, s string) {}) }\n")
	put(t, root, "tools/gen/gen.go", "package gen\n")
	put(t, root, "tools/gen/gen_test.go", "package gen\nimport \"testing\"\nfunc FuzzCatalogs(f *testing.F) {}\nfunc FuzzWSSchema(f *testing.F) {}\n")
	put(t, root, "Taskfile.yml", `version: "3"
tasks:
  attack:
    vars:
      FUZZ_PACKAGED:
        - ./tools/gen FuzzCatalogs
        - ./tools/gen FuzzWSSchema
      FUZZ_LOCATED:
        - FuzzOne
    cmds:
      - go run ./tools/attackcheck short -jobs {{.ATTACK_JOBS}}
  test:
    cmds:
      - go run ./tools/ci/testselect go
`)
	put(t, root, "tools/ci/quarantine.json", "[]\n")
	put(t, root, "AGENTS.md", "**Security-critical paths**: `internal/guard`, `tools/gen`, `contracts/`, `gen/`.\n")
	var table strings.Builder
	for i := 1; i <= 16; i++ {
		fmt.Fprintf(&table, "| S-%02d | go | ./internal/guard | TestProof | required |\n", i)
	}
	put(t, root, "docs/security/s-rules.md", table.String())
	put(t, root, "specs/SPEC-0015-hardening-release.md", "| D25 | • `g1.md` (TASK-0141): T-B01–T-B02. • `g2.md`: no T-IDs. |\n")
	put(t, root, "docs/architecture/threat-model.md", "| T-B01 | S | threat \\| extra | evidence | countermeasure | residual | h |\n| T-B02 | T | threat | evidence | countermeasure | – | m |\n### T-E1 – decision\n")
	put(t, root, "docs/security/walkthrough/g1.md", "| ID | P | Countermeasure | Implementing file | Proving test / AC | Status | Note |\n| T-B01 | h | rule | implementation | TestProof `internal/guard/guard_test.go:3` (job go) | mitigated | cites T-B02 |\n| T-B02 | m | rule | implementation | TestProof | accepted residual | cites T-B01 |\n")
	put(t, root, ".github/workflows/ci.yml", "jobs:\n  go:\n    runs-on: ubuntu-24.04\n    steps:\n      - run: task test\n")
	return root
}

func fakeListing(_ context.Context, _, pkg string, _ buildContext) (map[string]bool, error) {
	if pkg == "./internal/guard" {
		return map[string]bool{"TestProof": true, "FuzzOne": true}, nil
	}
	if pkg == "./tools/gen" {
		return map[string]bool{"FuzzCatalogs": true, "FuzzWSSchema": true}, nil
	}
	return nil, fmt.Errorf("unexpected package %q", pkg)
}

func edit(t *testing.T, root, name, from, to string) {
	t.Helper()
	b, err := read(root, name)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), from) {
		t.Fatalf("%s lacks %q", name, from)
	}
	put(t, root, name, strings.Replace(string(b), from, to, 1))
}

func TestD28Waiver(t *testing.T) {
	const header = "| ID | What Jonas confirms | Evidence | Yes/no | Name | Date |\n|---|---|---|---|---|---|\n"
	const batch = "| V1-RESIDUALS | Accept every listed item. | decision reference | yes | Jonas | 2026-12-10 |\n"
	const itemHeading = "## Residual items (V1-RESIDUALS)\n\n"
	const itemHeader = "| ID | What is accepted | Evidence |\n|---|---|---|\n"
	const item = "| D28-T-B01 | Waive D28 for this residual. | item reference |\n"
	const signed = "## v1 residual acceptance (batched, SPEC-0015 D13)\n\n" + header + batch + "\n" + itemHeading + itemHeader + item
	const missing = "T-B01: D28 requires mitigated, found accepted residual (D28-T-B01 waiver missing or unsigned in Jonas's release checklist)"
	replace := func(from, to string) string {
		if strings.Count(signed, from) == 0 {
			t.Fatalf("fixture has no %q", from)
		}
		return strings.Replace(signed, from, to, 1)
	}
	for _, tt := range []struct {
		name, checklist string
		want            []string
	}{
		{"signed", signed, nil},
		{"other sections around", "# Checklist\n\n## Example\n\n" + header + "\n" + signed + "\n## External review\n\n" + header, nil},
		{"absent", "", []string{missing}},
		{"different threat", replace("D28-T-B01", "D28-T-B02"), []string{missing}},
		{"residual without waiver", replace("D28-T-B01", "T-B01"), []string{missing}},
		{"batch unsigned", replace("| yes | Jonas | 2026-12-10 |", "|  |  |  |"), []string{missing}},
		{"batch refused", replace("| yes |", "| no |"), []string{missing}},
		{"batch without evidence", replace("decision reference", ""), []string{missing}},
		{"batch with blank formatted evidence", replace("decision reference", "** **"), []string{missing}},
		{"batch wrong signer", replace("| Jonas |", "| Reviewer |"), []string{missing}},
		{"batch invalid date", replace("2026-12-10", "2026-02-30"), []string{missing}},
		{"batch missing", replace(batch, ""), []string{missing}},
		{"batch duplicate", replace(batch, batch+batch), []string{missing}},
		{"batch duplicate in another section", signed + "\n## Example\n\n" + header + batch, []string{missing}},
		{"batch in another section", replace("## v1 residual acceptance", "## Example"), []string{missing}},
		{"batch section duplicate", signed + "\n## v1 residual acceptance\n", []string{missing}},
		{"item without evidence", replace("item reference", ""), []string{missing}},
		{"item with blank formatted evidence", replace("item reference", "** **"), []string{missing}},
		{"item without text", replace("Waive D28 for this residual.", ""), []string{missing}},
		{"item duplicate", replace(item, item+item), []string{missing}},
		{"item listed three times", replace(item, item+item+item), []string{missing}},
		{"item in another section", replace("## Residual items", "## Example"), []string{missing}},
		{"item section duplicate", signed + "\n" + itemHeading, []string{missing}},
		{"item with sign-off columns", replace(item, "| D28-T-B01 | Waive. | item reference | yes | Jonas | 2026-12-10 |\n"), []string{missing}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			root := fixture(t)
			edit(t, root, "docs/security/walkthrough/g1.md", "| mitigated |", "| accepted residual |")
			if tt.checklist != "" {
				put(t, root, "docs/release/jonas-release-checklist.md", tt.checklist)
			}
			for _, release := range []bool{false, true} {
				got, err := threats(t.Context(), root, "", release, fakeListing)
				if err != nil {
					t.Fatal(err)
				}
				if !slices.Equal(got, tt.want) {
					t.Errorf("release=%t: got %q, want %q", release, got, tt.want)
				}
			}
		})
	}
}

// releasecheck requires the batched layout. If it renames a section or the
// batch, the waiver must follow, or no signature can satisfy both tools.
func TestD28WaiverLayoutMatchesReleasecheck(t *testing.T) {
	source, err := os.ReadFile(filepath.Join("..", "releasecheck", "signoff.go"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`{"` + residualSignoff + `", 2, false}`,
		`{"` + residualItems + `", "` + residualBatch + `", 2, false}`,
		`"` + d28WaiverPrefix + `T-L03"`,
	} {
		if !strings.Contains(string(source), want) {
			t.Errorf("tools/releasecheck/signoff.go no longer contains %s", want)
		}
	}
}

// Task: TASK-0478 AC-01
func TestD28WaiverFindingGuidance(t *testing.T) {
	root := fixture(t)
	edit(t, root, "docs/security/walkthrough/g1.md", "| mitigated |", "| accepted residual |")
	var stdout, stderr bytes.Buffer
	if code := command([]string{"check", "-root", root}, &stdout, &stderr); code != 1 {
		t.Fatalf("exit %d, want 1; stdout %s stderr %s", code, &stdout, &stderr)
	}
	if !strings.Contains(stdout.String(), "have Jonas sign V1-RESIDUALS") || strings.Contains(stdout.String(), "TASK-0164") {
		t.Fatalf("waiver finding gives incorrect guidance: %s", &stdout)
	}
}

// AC: SPEC-0015 AC-04
func TestEvidenceFixtures(t *testing.T) {
	cases := []struct{ name, file, from, to, want string }{
		{"complete", "", "", "", ""},
		{"missing-rule", "docs/security/s-rules.md", "| S-16 |", "| S-17 |", "missing S-rule: S-16"},
		{"source-only-test", "docs/security/s-rules.md", "TestProof", "TestGhost", "missing from go test -list"},
		{"skipped-fuzzer", "docs/security/s-rules.md", "| S-01 | go | ./internal/guard | TestProof", "| S-01 | fuzz | ./internal/guard | FuzzUnwired", "skipped by task attack"},
		{"missing-proxy", "Taskfile.yml", "        - ./tools/gen FuzzWSSchema\n", "", "contracts/gen proxy missing"},
		{"missing-package-fuzz", "AGENTS.md", "`internal/guard`", "`internal/no-fuzz`", "no fuzz target in task attack"},
		{"duplicate-owner", "specs/SPEC-0015-hardening-release.md", "no T-IDs", "T-B01", "2 D25 owners"},
		{"unknown-owner", "specs/SPEC-0015-hardening-release.md", "no T-IDs", "T-X99", "unknown D25 threat"},
		{"missing-owner", "specs/SPEC-0015-hardening-release.md", "T-B01–T-B02", "T-B01", "0 D25 owners"},
		{"duplicate-walk-row", "docs/security/walkthrough/g1.md", "cites T-B02 |", "cites T-B02 |\n| T-B01 | h | rule | impl | proof | mitigated |", "2 walk-through rows"},
		{"missing-walk-row", "docs/security/walkthrough/g1.md", "| T-B02 |", "| note |", "0 walk-through rows"},
		{"unknown-walk-row", "docs/security/walkthrough/g1.md", "| T-B02 |", "| T-X99 |", "unknown walk-through threat"},
		{"wrong-owner", "specs/SPEC-0015-hardening-release.md", "`g1.md`", "`g2.md`", "wrong walk-through owner"},
		{"high-gap", "docs/security/walkthrough/g1.md", "| mitigated |", "| gap |", "D28 requires mitigated"},
		{"high-residual", "docs/security/walkthrough/g1.md", "| mitigated |", "| accepted residual |", "D28 requires mitigated"},
		{"manual-proof", "docs/security/walkthrough/g1.md", "TestProof `internal/guard/guard_test.go:3` (job go)", "manual operator check", "no executable proving test"},
		// SPEC-0015 D35 (TASK-0350): the structural checks that replaced the
		// threat-row byte and hash pins. A wording edit passes; a row without
		// a status, countermeasure or valid priority fails.
		{"docs-only-edit", "docs/architecture/threat-model.md", "| T-B02 | T | threat |", "| T-B02 | T | threat, with a typo fixd |", ""},
		{"walk-row-without-status", "docs/security/walkthrough/g1.md", "| accepted residual |", "|  |", "T-B02: walk-through row has no status"},
		{"walk-row-unknown-status", "docs/security/walkthrough/g1.md", "| accepted residual |", "| fixed |", "T-B02: walk-through row has no status"},
		{"threat-row-without-countermeasure", "docs/architecture/threat-model.md", "| countermeasure | – | m |", "|  | – | m |", "T-B02: threat-model row needs"},
		{"threat-row-short", "docs/architecture/threat-model.md", "| countermeasure | – | m |", "| countermeasure | m |", "T-B02: threat-model row needs"},
		{"threat-row-priority", "docs/architecture/threat-model.md", "| – | m |", "| – | done |", `T-B02: threat-model priority "done"`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root := fixture(t)
			if tc.file != "" {
				edit(t, root, tc.file, tc.from, tc.to)
			}
			if tc.name == "missing-package-fuzz" {
				put(t, root, "internal/no-fuzz/guard.go", "package guard\n")
			}
			got, err := check(context.Background(), root, "", false, fakeListing)
			if err != nil {
				t.Fatal(err)
			}
			if tc.want == "" && len(got) != 0 {
				t.Fatalf("unexpected findings: %v", got)
			}
			if tc.want != "" && !strings.Contains(strings.Join(got, "\n"), tc.want) {
				t.Fatalf("want %q, got %v", tc.want, got)
			}
		})
	}
}

// AC: SPEC-0015 AC-04
// AC: SPEC-0015 AC-04
func TestReleaseRefusesGapRows(t *testing.T) {
	root := fixture(t)
	edit(t, root, "docs/security/walkthrough/g1.md", "| accepted residual |", "| gap |")
	got, err := check(context.Background(), root, "", false, fakeListing)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(strings.Join(got, "\n"), "blocks a release") {
		t.Fatalf("a gap row must not fail the static check: %v", got)
	}
	got, err = check(context.Background(), root, "", true, fakeListing)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.Join(got, "\n"), "T-B02: gap row blocks a release candidate (D12)") {
		t.Fatalf("release mode accepted a gap row: %v", got)
	}
}

func TestActualGoListingRejectsUnbuiltTarget(t *testing.T) {
	root := fixture(t)
	put(t, root, "internal/guard/unbuilt_test.go", "//go:build halvo_not_enabled\n\npackage guard\nimport \"testing\"\nfunc TestProof(t *testing.T) {}\nfunc FuzzUnbuilt(f *testing.F) {}\n")
	declared, err := declarations(root)
	if err != nil || len(declared["FuzzUnbuilt"]) != 1 {
		t.Fatal("platform alternative hid later declaration", declared, err)
	}
	listed, err := goListing(context.Background(), root, "./internal/guard", buildContext{})
	if err != nil {
		t.Fatal(err)
	}
	if !listed["TestProof"] || !listed["FuzzOne"] || listed["FuzzUnbuilt"] {
		t.Fatalf("unexpected list %v", listed)
	}
	if err := validateTargets(context.Background(), root, []target{{"./internal/guard", "FuzzUnbuilt"}}, goListing); err == nil {
		t.Fatal("accepted source-only target")
	}
}

// AC: SPEC-0015 AC-04
func TestStrictRunnerRejectsGuardAndMissingTarget(t *testing.T) {
	root := fixture(t)
	edit(t, root, "Taskfile.yml", "go run ./tools/attackcheck short", "true # go run ./tools/attackcheck short")
	if _, err := loadTargets(root); err == nil {
		t.Fatal("accepted a skipped attack runner")
	}
	root = fixture(t)
	edit(t, root, "Taskfile.yml", "FuzzOne", "FuzzMissing")
	if _, err := loadTargets(root); err == nil {
		t.Fatal("accepted missing target")
	}
}

// Task: TASK-0427 AC-01, review R1
func TestShortAttackCorpusNeverUsesCachedResults(t *testing.T) {
	root := fixture(t)
	bin, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = bin.Close() }()
	// Stop after recording the corpus command so no fuzz binaries are built.
	script := "#!/bin/sh\ncase \"$1\" in\ntest) printf '%s\\n' FuzzOne FuzzCatalogs FuzzWSSchema;;\nrun) printf '%s\\n' \"$@\" > \"$ATTACK_ARGS\"; exit 23;;\n*) exit 92;;\nesac\n"
	if err := bin.WriteFile("go", []byte(script), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := bin.Chmod("go", 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin.Name()+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("ATTACK_ARGS", filepath.Join(bin.Name(), "args"))
	// The corpus must run even outside a full/evidence run.
	t.Setenv("HALVO_CI_FULL", "")
	t.Setenv("HALVO_EVIDENCE_BLOCKING", "false")
	var out, stderr bytes.Buffer
	if code := command([]string{"short", "-root", root}, &out, &stderr); code != 1 {
		t.Fatalf("exit %d, want the fixture's corpus failure: %s%s", code, out.String(), stderr.String())
	}
	data, err := bin.ReadFile("args")
	if err != nil {
		t.Fatalf("corpus was not invoked: %v; %s%s", err, out.String(), stderr.String())
	}
	args := strings.Split(strings.TrimSpace(string(data)), "\n")
	separator := slices.Index(args, "--")
	if separator < 0 {
		t.Fatalf("missing command separator: %q", args)
	}
	corpus := args[separator+1:]
	if len(corpus) < 2 || corpus[0] != "go" || corpus[1] != "test" || !slices.Contains(corpus[2:], "-count=1") {
		t.Fatalf("attack corpus must disable test-result caching: %q", corpus)
	}
}

// AC: SPEC-0015 AC-04
func TestStaticEvidenceMustBeExecutableCommand(t *testing.T) {
	root := fixture(t)
	edit(t, root, "docs/security/s-rules.md", "| S-01 | go | ./internal/guard | TestProof |", "| S-01 | static | Taskfile.yml | go run ./tools/repocheck secrets |")
	edit(t, root, "Taskfile.yml", "tasks:\n", "# go run ./tools/repocheck secrets\ntasks:\n  lint:\n    desc: go run ./tools/repocheck secrets\n    cmds:\n      - echo skipped\n")
	got, err := check(context.Background(), root, "", false, fakeListing)
	if err != nil || !strings.Contains(strings.Join(got, "\n"), "static check is not wired") {
		t.Fatal(got, err)
	}
	edit(t, root, "Taskfile.yml", "echo skipped", "go run ./tools/repocheck secrets")
	got, err = check(context.Background(), root, "", false, fakeListing)
	if err != nil || len(got) != 0 {
		t.Fatal(got, err)
	}
}

func gitFixture(t *testing.T, root string) string {
	t.Helper()
	for _, args := range [][]string{{"init", "-q"}, {"add", "."}, {"-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "-qm", "fixture"}} {
		if b, err := output(context.Background(), root, "git", args...); err != nil {
			t.Fatalf("git: %v %s", err, b)
		}
	}
	b, err := output(context.Background(), root, "git", "rev-parse", "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(b))
}

// AC: SPEC-0015 AC-04
func TestD28CIResults(t *testing.T) {
	for _, tc := range []struct{ name, artifact, want string }{
		{"passed", "ac-results-go/results.tsv", ""},
		{"local-does-not-count", "evidence/attack-long/results.tsv", "no passing CI"},
		{"unknown-job", "ac-results-manual/results.tsv", "no passing CI"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := fixture(t)
			commit := gitFixture(t, root)
			dir := t.TempDir()
			put(t, dir, tc.artifact, "example.test/fixture/internal/guard\tTestProof\tpass\n")
			seal(t, root, dir, commit)
			got, err := check(context.Background(), root, dir, true, fakeListing)
			if err != nil {
				t.Fatal(err)
			}
			if tc.want == "" && len(got) != 0 {
				t.Fatal(got)
			}
			if tc.want != "" && !strings.Contains(strings.Join(got, "\n"), tc.want) {
				t.Fatal(got)
			}
		})
	}
	root := fixture(t)
	commit := gitFixture(t, root)
	dir := t.TempDir()
	put(t, dir, "ac-results-go/pass.tsv", "example.test/fixture/internal/guard\tTestProof\tpass\n")
	for _, status := range []string{"skip", "fail"} {
		put(t, dir, "ac-results-go/other.tsv", "example.test/fixture/internal/guard\tTestProof\t"+status+"\n")
		seal(t, root, dir, commit)
		got, err := ciResults(context.Background(), root, dir)
		if err != nil {
			t.Fatal(err)
		}
		if len(got[target{"./internal/guard", "TestProof"}]) > 0 {
			t.Fatalf("%s did not override pass", status)
		}
	}
	put(t, dir, "ac-results-go/other.tsv", "# no override\n")
	put(t, dir, "ac-results-go/failure.json", "{\"Action\":\"fail\",\"Package\":\"example.test/fixture/internal/guard\"}\n")
	seal(t, root, dir, commit)
	got, err := ciResults(context.Background(), root, dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 0 {
		t.Fatal("failed package counted", got)
	}
	put(t, dir, "commit.txt", strings.Repeat("0", 40))
	if _, err := ciResults(context.Background(), root, dir); err == nil {
		t.Fatal("accepted stale commit")
	}
	put(t, dir, "commit.txt", commit)
	edit(t, root, "internal/guard/guard.go", "package guard", "package guard\n// candidate changed")
	if _, err := ciResults(context.Background(), root, dir); err == nil || !strings.Contains(err.Error(), "worktree is dirty") {
		t.Fatal("accepted modified candidate", err)
	}
}

// AC: SPEC-0015 AC-04
func TestD28PlaywrightProof(t *testing.T) {
	root := fixture(t)
	put(t, root, "test/e2e/specs/flow.spec.ts", "test(\"revocation closes the socket\", async () => {});\n")
	edit(t, root, "docs/security/walkthrough/g1.md", "TestProof `internal/guard/guard_test.go:3` (job go)", "`test/e2e/specs/flow.spec.ts:1` (job e2e)")
	edit(t, root, ".github/workflows/ci.yml", "jobs:\n", "jobs:\n  e2e:\n    steps:\n      - run: task e2e\n")
	edit(t, root, "Taskfile.yml", "tasks:\n", "tasks:\n  e2e:\n    cmds:\n      - go run ./tools/ci/testselect playwright\n")
	commit := gitFixture(t, root)
	dir := t.TempDir()
	for _, status := range []string{"expected", "skipped", "unexpected"} {
		put(t, dir, "ac-results-e2e/report.json", fmt.Sprintf(`{"config":{"rootDir":"/runner/work/repo/test/e2e"},"suites":[{"specs":[{"file":"specs/flow.spec.ts","line":1,"title":"revocation closes the socket","tests":[{"expectedStatus":"passed","status":%q}]}]}]}`, status))
		seal(t, root, dir, commit)
		got, err := check(context.Background(), root, dir, true, fakeListing)
		if err != nil {
			t.Fatal(err)
		}
		if status == "expected" && len(got) != 0 {
			t.Fatal(got)
		}
		if status != "expected" && !strings.Contains(strings.Join(got, "\n"), "no passing CI") {
			t.Fatalf("accepted %s: %v", status, got)
		}
	}
	put(t, dir, "ac-results-e2e/report.json", `{ "suites": [] }`)
	put(t, dir, "ac-results-e2e/results.tsv", "test/e2e/specs/flow.spec.ts\trevocation closes the socket\tpass\t1\n")
	seal(t, root, dir, commit)
	got, err := check(context.Background(), root, dir, true, fakeListing)
	if err != nil || len(got) != 0 {
		t.Fatal(got, err)
	}
	edit(t, root, ".github/workflows/ci.yml", "task e2e", "echo task e2e")
	commit = gitFixture(t, root)
	seal(t, root, dir, commit)
	got, err = check(context.Background(), root, dir, true, fakeListing)
	if err != nil || !strings.Contains(strings.Join(got, "\n"), "no passing CI") {
		t.Fatal("accepted unwired job", got, err)
	}
}

// AC: SPEC-0015 AC-04
func TestFuzzJSONStatus(t *testing.T) {
	for _, tc := range []struct{ events, want string }{
		{"{\"Action\":\"pass\",\"Test\":\"FuzzOne\"}\n", "pass"},
		{"{\"Action\":\"skip\",\"Test\":\"FuzzOne\"}\n", "skip"},
		{"{\"Action\":\"pass\",\"Test\":\"FuzzOne\"}\n{\"Action\":\"fail\",\"Test\":\"FuzzOne\"}\n", "fail"},
		{"PASS FuzzOne\n{\"Action\":\"pass\",\"Test\":\"FuzzOther\"}\n", "skip"},
	} {
		if got := fuzzStatus([]byte(tc.events), "FuzzOne"); got != tc.want {
			t.Fatalf("%q: got %s want %s", tc.events, got, tc.want)
		}
	}
}

// AC: SPEC-0015 AC-04
func TestPlaywrightLiteralTitles(t *testing.T) {
	for _, literal := range []string{`"a user's socket"`, `'a "user" socket'`, `"a \"quoted\" socket"`, "`a static socket`"} {
		source := "test(" + literal + ", async () => {});"
		m := jsDeclaration.FindStringSubmatch(source)
		if len(m) != 2 || m[1] != literal {
			t.Fatalf("did not locate full literal %q: %v", literal, m)
		}
		if _, err := literalTitle(literal); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := literalTitle("`dynamic ${name}`"); err == nil {
		t.Fatal("accepted dynamic title")
	}
}

// AC: SPEC-0015 AC-04
func TestShardsAndEvidence(t *testing.T) {
	var all []target
	for i := range 19 {
		all = append(all, target{"./internal/guard", fmt.Sprintf("Fuzz%d", i)})
	}
	seen := map[target]int{}
	for i := 1; i <= 8; i++ {
		ts, err := selectShard(all, fmt.Sprintf("%d/8", i))
		if err != nil {
			t.Fatal(err)
		}
		for _, target := range ts {
			seen[target]++
		}
	}
	if len(seen) != len(all) {
		t.Fatal("incomplete shards")
	}
	for _, count := range seen {
		if count != 1 {
			t.Fatal("overlapping shards")
		}
	}
	for _, bad := range []string{"0/8", "9/8", "a/b", "1", "20/20"} {
		if _, err := selectShard(all, bad); err == nil {
			t.Fatalf("accepted %s", bad)
		}
	}
	root := fixture(t)
	// The release evidence directory exists in the private tree (TASK-0324).
	if err := os.MkdirAll(filepath.Join(root, "docs/release/evidence"), 0o750); err != nil {
		t.Fatal(err)
	}
	gitFixture(t, root)
	ts := all[:1]
	status := map[target]string{ts[0]: "fail"}
	start := time.Date(2026, 11, 27, 1, 2, 3, 0, time.UTC)
	log := []byte(strings.Repeat("line\n", 2002) + "```\n")
	if err := writeEvidence(context.Background(), root, start, start.Add(time.Second), time.Second, "1/8", 2, ts, status, log, fmt.Errorf("fuzz failed")); err != nil {
		t.Fatal(err)
	}
	paths, err := filepath.Glob(filepath.Join(root, "docs/release/evidence/attack-long/*.md"))
	if err != nil || len(paths) != 1 {
		t.Fatal(paths, err)
	}
	b, err := os.ReadFile(paths[0])
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Exit code: 1", "Log SHA-256:", "Start (UTC):", "End (UTC):", "dirty tree: false", "    ```"} {
		if !bytes.Contains(b, []byte(want)) {
			t.Fatalf("missing %s", want)
		}
	}
	if bytes.Count(b, []byte("    line\n")) != 1999 {
		t.Fatal("log tail not capped at 2000 lines")
	}
	results, err := os.ReadFile(strings.TrimSuffix(paths[0], ".md") + ".results.tsv")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(results, []byte("\tfail\n")) {
		t.Fatal("failure not recorded")
	}
}

// AC: SPEC-0015 AC-04
func TestRealTreeWiring(t *testing.T) {
	root := "../.."
	ts, err := loadTargets(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(ts) < 60 {
		t.Fatalf("unexpectedly small real manifest: %d", len(ts))
	}
	b, err := read(root, "test/e2e/harness/pending.ts")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(b, []byte("export const WAITS_FOR = {}")) {
		t.Fatal("revisit strict SPEC-0009 runner activation")
	}
	b, err = read(root, "taskfiles/attack-long.yml")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"default \"10m\"", "default \"1/1\"", "go run ./tools/attackcheck long"} {
		if !bytes.Contains(b, []byte(want)) {
			t.Fatalf("long runner lacks %s", want)
		}
	}
	files, err := filepath.Glob(filepath.Join(root, ".github/workflows/*.yml"))
	if err != nil {
		t.Fatal(err)
	}
	for _, file := range files {
		b, err := read(filepath.Dir(file), filepath.Base(file))
		if err != nil {
			t.Fatal(err)
		}
		for _, line := range strings.Split(string(b), "\n") {
			if !strings.HasPrefix(strings.TrimSpace(line), "#") && strings.Contains(line, "task attack:long") {
				t.Fatalf("D24 forbids long fuzz in CI: %s", file)
			}
		}
	}
}
