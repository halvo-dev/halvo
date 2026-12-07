package main

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"
)

// Task: TASK-0422 AC-01
// Task: TASK-0422 AC-02
func TestD35GoProofMapping(t *testing.T) {
	for _, tc := range []struct{ name, file, from, to string }{
		{"package-not-selected", "Taskfile.yml", "testselect go", "testselect go -- ./tools/..."},
		{"package-prefix-is-not-a-match", "Taskfile.yml", "testselect go", "testselect go -- ./internal/guarded/..."},
		{"test-not-selected", "Taskfile.yml", "testselect go", "testselect go -run '^TestOther$'"},
		{"dry-run", "Taskfile.yml", "testselect go", "testselect go -dry-run"},
		{"echo-is-not-execution", "Taskfile.yml", "- go run ./tools/ci/testselect go", "- echo go run ./tools/ci/testselect go"},
		{"guarded-runner", "Taskfile.yml", "testselect go", "testselect go || true"},
		{"unwired-task", ".github/workflows/ci.yml", "run: task test", "run: echo task test"},
		{"non-blocking-step", ".github/workflows/ci.yml", "run: task test", "run: task test\n        continue-on-error: true"},
		{"conditionally-non-blocking-step", ".github/workflows/ci.yml", "run: task test", "run: task test\n        continue-on-error: ${{ always() }}"},
		{"non-blocking-job", ".github/workflows/ci.yml", "  go:\n", "  go:\n    continue-on-error: true\n"},
		{"disabled-step", ".github/workflows/ci.yml", "run: task test", "run: task test\n        if: false"},
		{"schedule-only-step", ".github/workflows/ci.yml", "run: task test", "run: task test\n        if: github.event_name == 'schedule'"},
		{"main-only-step", ".github/workflows/ci.yml", "run: task test", "run: task test\n        if: github.ref == 'refs/heads/main'"},
		{"ref-only-step", ".github/workflows/ci.yml", "run: task test", "run: task test\n        if: startsWith(github.ref, 'refs/tags/')"},
		{"failure-only-step", ".github/workflows/ci.yml", "run: task test", "run: task test\n        if: failure()"},
		{"schedule-only-job", ".github/workflows/ci.yml", "  go:\n", "  go:\n    if: github.event_name == 'schedule'\n"},
		{"main-only-job", ".github/workflows/ci.yml", "  go:\n", "  go:\n    if: github.ref == 'refs/heads/main'\n"},
		{"ref-only-job", ".github/workflows/ci.yml", "  go:\n", "  go:\n    if: startsWith(github.ref, 'refs/tags/')\n"},
		{"failure-only-job", ".github/workflows/ci.yml", "  go:\n", "  go:\n    if: failure()\n"},
		{"wrong-directory", ".github/workflows/ci.yml", "run: task test", "run: task test\n        working-directory: tools/release"},
		{"workflow-default-directory", ".github/workflows/ci.yml", "jobs:\n", "defaults:\n  run:\n    working-directory: tools/release\njobs:\n"},
		{"job-default-directory", ".github/workflows/ci.yml", "  go:\n", "  go:\n    defaults:\n      run:\n        working-directory: tools/release\n"},
		{"quarantined-proof", "tools/ci/quarantine.json", "[]", `[{"kind":"go","file":"internal/guard/guard_test.go","test":"TestProof"}]`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := fixture(t)
			edit(t, root, tc.file, tc.from, tc.to)
			got, err := check(t.Context(), root, "", false, fakeListing)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(strings.Join(got, "\n"), "no blocking CI job runs proving test") {
				t.Fatalf("unmapped attack proof accepted: %v", got)
			}
		})
	}
}

// Task: TASK-0422 AC-02
func TestD35UnmappedAttackProofExitsNonzero(t *testing.T) {
	root := fixture(t)
	edit(t, root, "Taskfile.yml", "testselect go", "testselect go -- ./tools/...")
	var out, stderr bytes.Buffer
	if code := command([]string{"check", "-root", root}, &out, &stderr); code != 1 {
		t.Fatalf("exit %d, want 1; stdout %s stderr %s", code, &out, &stderr)
	}
	if !strings.Contains(out.String(), "no blocking CI job runs proving test") {
		t.Fatalf("missing unmapped-proof diagnostic: %s", &out)
	}
}

// Task: TASK-0422 AC-01
// Task: TASK-0422 AC-02
func TestD35TaggedCIProof(t *testing.T) {
	for _, tc := range []struct{ job, result, want string }{
		{"restic-shared--leg-one", "TestProof\tpass", ""},
		{"go", "TestProof\tpass", "no passing CI"},
		{"restic-panel", "TestProof\tpass", "no passing CI"},
		{"quarantine", "TestProof\tpass", "no passing CI"},
		{"restic-shared", "TestProof\tskip", "no passing CI"},
		{"restic-shared", "TestProof\tfail", "no passing CI"},
		{"restic-shared", "TestOther\tpass", "no passing CI"},
		{"restic-shared", "", "no passing CI"},
	} {
		t.Run(tc.job+tc.result, func(t *testing.T) {
			root := fixture(t)
			edit(t, root, "Taskfile.yml", "testselect go", "testselect go -- ./tools/...")
			put(t, root, ".github/workflows/ci.yml", `jobs:
  go:
    steps:
      - run: task test
  restic-shared:
    steps:
      - run: go run ./tools/ci/testselect go -tags halvo_restic -- ./internal/guard/...
  restic-panel:
    steps:
      - run: go run ./tools/ci/testselect go -tags halvo_restic -- ./internal/panel/...
  quarantine:
    steps:
      - run: go run ./tools/ci/testselect go
        continue-on-error: true
`)
			commit := gitFixture(t, root)
			dir := t.TempDir()
			put(t, dir, "commit.txt", commit)
			if tc.result != "" {
				put(t, dir, "ac-results-"+tc.job+"/results.tsv", "example.test/fixture/internal/guard\t"+tc.result+"\n")
			}
			got, err := check(t.Context(), root, dir, true, fakeListing)
			if err != nil {
				t.Fatal(err)
			}
			if tc.want == "" && len(got) != 0 || tc.want != "" && !strings.Contains(strings.Join(got, "\n"), tc.want) {
				t.Fatalf("want %q, got %v", tc.want, got)
			}
		})
	}
}

// Task: TASK-0422 AC-01
func TestD35RealRunnerWiring(t *testing.T) {
	root := "../.."
	m, err := loadProofMapping(root)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ job, pkg string }{
		{"go", "./internal/shared/tokens"},
		{"restic-shared", "./internal/shared/recovery"},
		{"restic-panel", "./internal/panel/backups"},
		{"restic-daemon-root", "./internal/daemon/backup"},
		{"daemon-root", "./internal/daemon/fs"},
		{"dbhost", "./internal/panel/databases"},
		{"dbhost", "./internal/shared/acmecert"},
	} {
		if !m.allows(tc.job, target{tc.pkg, "TestProof"}) {
			t.Errorf("job %s lost package %s", tc.job, tc.pkg)
		}
	}
	if m.allows("restic-shared", target{"./internal/panel/backups", "TestProof"}) {
		t.Error("restic shared job widened into panel packages")
	}
	if m.mapped(target{"./internal/panel/servers", "TestHelloLargePayload"}) {
		t.Error("quarantine counted as blocking evidence")
	}
	for _, name := range []string{"e2e", "e2e-auth", "e2e-tiers"} {
		if !m.allows(name, target{"test/e2e/specs/flow.spec.ts:1", "proof"}) {
			t.Errorf("job %s lost Playwright evidence", name)
		}
	}
	// Follow the execution builder as well as the Taskfile invocation. This
	// checks the recording contract rather than copying its cache policy.
	b, err := output(context.Background(), root, "go", "run", "./tools/ci/testselect", "wiring")
	if err != nil {
		t.Fatal(err)
	}
	var wiring map[string]json.RawMessage
	if err := json.Unmarshal(b, &wiring); err != nil {
		t.Fatal(err)
	}
	for _, kind := range []string{"go", "playwright"} {
		var args []string
		if err := json.Unmarshal(wiring[kind], &args); err != nil {
			t.Fatal(err)
		}
		if !strings.HasPrefix(strings.Join(args, " "), "go run ./tools/accheck run -name ") || !strings.Contains(strings.Join(args, " "), " -format ") {
			t.Fatalf("%s runner no longer records proof: %q", kind, args)
		}
	}
}

// Task: TASK-0422 AC-02
func TestD35SelectorScope(t *testing.T) {
	for _, tc := range []struct {
		args string
		want bool
	}{
		{"", true},
		{" -run '^TestProof$' -- ./internal/guard/...", true},
		{" -run '^TestProof$/subtest'", false},
		{" -run '^TestOther$'", false},
		{" -run '^TestProof$|^TestOther$'", true},
		{" -- ./internal/guard", true},
		{" -- ./internal/guard/", true},
		{" -- ./internal/guard/.../", false},
		{" -- ./internal/guarded/...", false},
		{" -- ./internal/guard/../other", false},
		{" -dry-run", false},
		{" -unknown", false},
		{" -run '['", false},
		{" -run 'unterminated", false},
		{" || true", false},
		{"; echo ignored", false},
	} {
		t.Run(tc.args, func(t *testing.T) {
			run, ok := selectorProofRun("go run ./tools/ci/testselect go" + tc.args)
			m := proofMapping{jobs: map[string]proofJob{"go": {goRuns: []goProofRun{run}}}}
			got := ok && m.allows("go", target{"./internal/guard", "TestProof"})
			if got != tc.want {
				t.Fatalf("got %t, want %t", got, tc.want)
			}
		})
	}
}

// Task: TASK-0422 AC-02
func TestD35ProofConditions(t *testing.T) {
	const forkGuard = "(github.event_name != 'pull_request' || github.event.pull_request.head.repo.full_name == github.repository)"
	for _, tc := range []struct {
		condition string
		want      bool
	}{
		{"", true},
		{"${{ !cancelled() }}", true},
		{"\n  " + forkGuard + "\n", true},
		{"${{ " + forkGuard + " && (needs.changes.outputs.e2e == 'true') }}", true},
		{forkGuard + " && (needs.changes.outputs.daemon_root == 'true')", true},
		{forkGuard + " && (needs.changes.outputs.install_scripts == 'true')", true},
		{"matrix.userns == 'off'", true},
		{forkGuard + " && github.ref == 'refs/heads/main'", false},
		{forkGuard + " && github.event_name == 'schedule'", false},
		{forkGuard + " || failure()", false},
		{forkGuard + " && (needs.changes.outputs.unknown == 'true')", false},
		{"matrix.userns == 'off' && failure()", false},
		{"${{ failure() }}", false},
		{"github.base_ref == 'main'", false},
		{"always()", false},
		{"${{ }}", false},
	} {
		t.Run(tc.condition, func(t *testing.T) {
			if got := proofCondition(tc.condition); got != tc.want {
				t.Fatalf("got %t, want %t", got, tc.want)
			}
		})
	}
}

// Task: TASK-0422 AC-02
func TestD35WorkingDirectoryOverrides(t *testing.T) {
	for _, tc := range []struct {
		name, job, step string
	}{
		{"job-override", "    defaults:\n      run:\n        working-directory: .\n", ""},
		{"step-override", "", "        working-directory: .\n"},
		{"step-overrides-job", "    defaults:\n      run:\n        working-directory: another/module\n", "        working-directory: .\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := fixture(t)
			put(t, root, ".github/workflows/ci.yml", "defaults:\n  run:\n    working-directory: tools/release\njobs:\n  go:\n"+tc.job+"    steps:\n      - run: task test\n"+tc.step)
			m, err := loadProofMapping(root)
			if err != nil {
				t.Fatal(err)
			}
			if !m.allows("go", target{"./internal/guard", "TestProof"}) {
				t.Fatal("root working-directory override lost proof")
			}
		})
	}
}
