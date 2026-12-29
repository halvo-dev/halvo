package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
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
    runs-on: ubuntu-24.04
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
			if tc.result != "" {
				put(t, dir, "ac-results-"+tc.job+"/results.tsv", "example.test/fixture/internal/guard\t"+tc.result+"\n")
			}
			seal(t, root, dir, commit)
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
		{"go-tests-1", "./internal/shared/tokens"},
		{"restic-shared", "./internal/shared/restic"},
		{"restic-panel", "./internal/panel/backups"},
		{"restic-daemon-root", "./internal/daemon/backup"},
		{"daemon-root", "./internal/daemon/fs"},
		{"dbhost", "./internal/panel/databases"},
		{"dbhost", "./internal/shared/acmecert"},
		{"go-tests-3", "./internal/panel/httpapi"},
		{"go-release", "./tools/release"},
	} {
		runs := m.ciRuns(target{tc.pkg, "TestProof"})
		if !slices.ContainsFunc(runs, func(r ciRun) bool { return r.job == tc.job }) {
			t.Errorf("job %s lost its build context for %s", tc.job, tc.pkg)
		}
	}
	if m.allows("restic-shared", target{"./internal/panel/backups", "TestProof"}) {
		t.Error("restic shared job widened into panel packages")
	}
	// The quarantined-proof fixture in TestD35GoProofMapping checks exclusion.
	if !m.mapped(target{"./internal/panel/servers", "TestHelloLargePayload"}) {
		t.Error("large Hello test missing from blocking evidence")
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
		// goProofRun.variants models -race for an untagged selector run.
		if kind == "go" && !slices.Contains(args, "-race") {
			t.Fatalf("untagged go runner no longer adds -race; update goProofRun.variants: %q", args)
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
		{"${{ " + forkGuard + " && (fromJSON(needs.changes.outputs.jobs)['e2e']) }}", true},
		// TASK-0627: only the job's own plan entry, never another job's.
		{forkGuard + " && (fromJSON(needs.changes.outputs.jobs)['go-lint'])", false},
		{forkGuard + " && (fromJSON(needs.changes.outputs.jobs)[''])", false},
		{forkGuard + " && (!fromJSON(needs.changes.outputs.jobs)['e2e'])", false},
		{forkGuard + " && (needs.changes.outputs.full == 'true')", false},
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
			if got := proofCondition(tc.condition, "e2e", true); got != tc.want {
				t.Fatalf("got %t, want %t", got, tc.want)
			}
			if strings.Contains(tc.condition, "fromJSON") && proofCondition(tc.condition, "", true) {
				t.Fatal("a step has no plan entry")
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

// fakeCIListing lists TestRootProof only in Linux builds with the
// halvo_root tag, like T-C11's root suites (linux && halvo_root && halvo_restic).
func fakeCIListing(ctx context.Context, root, pkg string, bc buildContext) (map[string]bool, error) {
	m, err := fakeListing(ctx, root, pkg, buildContext{})
	if err == nil && pkg == "./internal/guard" && bc.GOOS == "linux" && bc.Tags == "halvo_root" {
		m["TestRootProof"] = true
	}
	return m, err
}

// Task: TASK-0474 AC-02
// Task: TASK-0474 AC-03
func TestD28ProofListedInCIBuildContext(t *testing.T) {
	const rootJob = `jobs:
  go:
    steps:
      - run: task test
  daemon-root:
    runs-on: ${{ fromJSON(vars.HALVO_ROOT_RUNNER || '"ubuntu-24.04"') }}
    steps:
      - run: go run ./tools/ci/testselect go -tags halvo_root -- ./internal/guard/...
`
	const prior = "    steps:\n      - run: go run"
	const writeEnv = `echo 'LOG=1' >> "$GITHUB_ENV"`
	for _, tc := range []struct {
		name, from, to, result, want string
		globals, tasks               string
	}{
		{name: "root-job-context"},
		{name: "release-passed", result: "ac-results-daemon-root/results.tsv"},
		{name: "release-unknown-job", result: "ac-results-manual/results.tsv", want: "no passing CI"},
		{name: "release-other-job", result: "ac-results-go/results.tsv", want: "no passing CI"},
		{name: "other-tags", from: "-tags halvo_root", to: "-tags halvo_restic", want: "no executable proving test"},
		{name: "non-linux-runner", from: "${{ fromJSON(vars.HALVO_ROOT_RUNNER || '\"ubuntu-24.04\"') }}", to: "macos-15", want: "no executable proving test"},
		{name: "non-blocking", from: "    steps:\n      - run: go run", to: "    continue-on-error: true\n    steps:\n      - run: go run", want: "no executable proving test"},
		{name: "run-filter", from: "-tags halvo_root", to: "-tags halvo_root -run '^TestOther$'", want: "no executable proving test"},
		{name: "other-package", from: "./internal/guard/...", to: "./internal/other/...", want: "no executable proving test"},
		{name: "unmodeled-env", from: "    steps:\n      - run: go run", to: "    env:\n      GOEXPERIMENT: jsonv2\n    steps:\n      - run: go run", want: "no executable proving test"},
		{name: "expression-cgo", from: "    steps:\n      - run: go run", to: "    env:\n      CGO_ENABLED: ${{ vars.CGO }}\n    steps:\n      - run: go run", want: "no executable proving test"},
		{name: "goflags-tags", from: "    steps:\n      - run: go run", to: "    env:\n      GOFLAGS: -tags=halvo_root\n    steps:\n      - run: go run", want: "no executable proving test"},
		{name: "goflags-parallelism", from: "    steps:\n      - run: go run", to: "    env:\n      GOFLAGS: -p=2\n    steps:\n      - run: go run"},
		{name: "prior-github-env", from: "    steps:\n      - run: go run", to: "    steps:\n      - run: echo 'LOG=1' >> \"$GITHUB_ENV\"\n      - run: go run", want: "no executable proving test"},
		{name: "prior-non-blocking-github-path", from: "    steps:\n      - run: go run", to: "    steps:\n      - run: echo /opt/go/bin >> \"$GITHUB_PATH\"\n        continue-on-error: true\n      - run: go run", want: "no executable proving test"},
		{name: "later-github-env", from: "-- ./internal/guard/...\n", to: "-- ./internal/guard/...\n      - run: echo 'LOG=1' >> \"$GITHUB_ENV\"\n"},
		// TASK-0474 review of 90ab984b: env file writes in every Taskfile
		// command form, and run text in a block scalar.
		{name: "block-run-proof", from: "      - run: go run ./tools/ci/testselect go -tags halvo_root -- ./internal/guard/...\n", to: "      - run: |\n          go run ./tools/ci/testselect go -tags halvo_root -- ./internal/guard/...\n"},
		{name: "prior-task-scalar", from: prior, to: "    steps:\n      - run: task configure\n      - run: go run", tasks: "    cmds:\n      - " + writeEnv + "\n", want: "no executable proving test"},
		{name: "prior-task-mapping-cmd", from: prior, to: "    steps:\n      - run: task configure\n      - run: go run", tasks: "    cmds:\n      - cmd: " + writeEnv + "\n", want: "no executable proving test"},
		{name: "prior-task-block-run", from: prior, to: "    steps:\n      - run: |\n          task configure\n      - run: go run", tasks: "    cmds:\n      - " + writeEnv + "\n", want: "no executable proving test"},
		{name: "prior-task-in-script", from: prior, to: "    steps:\n      - run: |\n          echo start\n          task --silent lint configure\n      - run: go run", tasks: "    cmds:\n      - " + writeEnv + "\n", want: "no executable proving test"},
		{name: "prior-task-defer", from: prior, to: "    steps:\n      - run: task configure\n      - run: go run", tasks: "    cmds:\n      - defer: " + writeEnv + "\n", want: "no executable proving test"},
		{name: "prior-task-for", from: prior, to: "    steps:\n      - run: task configure\n      - run: go run", tasks: "    cmds:\n      - for: [a]\n        cmd: " + writeEnv + "\n", want: "no executable proving test"},
		{name: "prior-task-sh-var", from: prior, to: "    steps:\n      - run: task configure\n      - run: go run", tasks: "    vars:\n      X:\n        sh: " + writeEnv + "\n    cmds:\n      - echo {{.X}}\n", want: "no executable proving test"},
		{name: "prior-task-calls-task", from: prior, to: "    steps:\n      - run: task configure\n      - run: go run", tasks: "    cmds:\n      - task: helper\n  helper:\n    cmds:\n      - " + writeEnv + "\n", want: "no executable proving test"},
		{name: "prior-task-runs-task", from: prior, to: "    steps:\n      - run: task configure\n      - run: go run", tasks: "    cmds:\n      - task helper\n  helper:\n    cmds:\n      - " + writeEnv + "\n", want: "no executable proving test"},
		{name: "prior-task-deps", from: prior, to: "    steps:\n      - run: task configure\n      - run: go run", tasks: "    deps: [helper]\n    cmds:\n      - echo ok\n  helper:\n    cmds:\n      - " + writeEnv + "\n", want: "no executable proving test"},
		{name: "prior-task-global-sh", from: prior, to: "    steps:\n      - run: task configure\n      - run: go run", globals: "vars:\n  X:\n    sh: " + writeEnv + "\n", tasks: "    cmds:\n      - echo ok\n", want: "no executable proving test"},
		{name: "prior-undefined-task", from: prior, to: "    steps:\n      - run: task demo:seed\n      - run: go run", want: "no executable proving test"},
		{name: "prior-unreadable-task-call", from: prior, to: "    steps:\n      - run: task --dir other configure\n      - run: go run", tasks: "    cmds:\n      - echo ok\n", want: "no executable proving test"},
		{name: "prior-task-clean", from: prior, to: "    steps:\n      - run: |\n          # a task here: none\n          task configure LOG=\"1\" -- extra\n      - run: go run", tasks: "    desc: task demo:seed writes no GITHUB_ENV\n    cmds:\n      - cmd: echo ok\n      - task: helper\n  helper:\n    cmds:\n      - task configure\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := fixture(t)
			put(t, root, "internal/guard/root_linux_test.go", "//go:build linux && halvo_root\n\npackage guard\nimport \"testing\"\nfunc TestRootProof(t *testing.T) {}\n")
			edit(t, root, "docs/security/walkthrough/g1.md", "TestProof `internal/guard/guard_test.go:3` (job go)", "TestRootProof `internal/guard/root_linux_test.go:5` (job daemon-root)")
			ci := rootJob
			if tc.from != "" {
				if !strings.Contains(ci, tc.from) {
					t.Fatalf("ci.yml lacks %q", tc.from)
				}
				ci = strings.Replace(ci, tc.from, tc.to, 1)
			}
			put(t, root, ".github/workflows/ci.yml", ci)
			if tc.globals != "" || tc.tasks != "" {
				data, err := read(root, "Taskfile.yml")
				if err != nil {
					t.Fatal(err)
				}
				taskfile := strings.Replace(string(data), "tasks:\n", tc.globals+"tasks:\n", 1)
				if tc.tasks != "" {
					taskfile += "  configure:\n" + tc.tasks
				}
				put(t, root, "Taskfile.yml", taskfile)
			}
			results, release := "", tc.result != ""
			if release {
				commit := gitFixture(t, root)
				results = t.TempDir()
				put(t, results, tc.result, "example.test/fixture/internal/guard\tTestRootProof\tpass\n")
				seal(t, root, results, commit)
			}
			got, err := check(t.Context(), root, results, release, fakeCIListing)
			if err != nil {
				t.Fatal(err)
			}
			joined := strings.Join(got, "\n")
			if tc.want == "" && joined != "" || tc.want != "" && !strings.Contains(joined, "T-B01: "+tc.want) {
				t.Fatalf("want %q, got %v", tc.want, got)
			}
		})
	}
}

// Task: TASK-0474 AC-03
func TestD28CIRunVariants(t *testing.T) {
	m, err := loadProofMapping("../..")
	if err != nil {
		t.Fatal(err)
	}
	contexts := func(job string, tg target) []buildContext {
		for _, run := range m.ciRuns(tg) {
			if run.job == job {
				return run.variants
			}
		}
		return nil
	}
	seccomp := target{"./internal/daemon/backup", "TestSandboxFilterNamespaceAndIOUring"}
	if got, want := contexts("go-tests-1", seccomp), []buildContext{
		{GOOS: "linux", GOARCH: "amd64", CGO: true, Race: true},
		{GOOS: "linux", GOARCH: "arm64", CGO: true, Race: true},
	}; !slices.Equal(got, want) {
		t.Errorf("untagged Go shard: got %+v, want %+v", got, want)
	}
	// sudo resets the environment, so the root jobs set cgo themselves. It has
	// to be off: the archive helper is the test binary in a root that has no
	// loader (TASK-0577).
	for _, c := range []struct {
		job, tags string
		test      target
	}{
		{"restic-daemon-root", "halvo_root,halvo_restic", target{"./internal/daemon/backup", "TestRootRealResticBackupSandboxAndReceipt"}},
		{"daemon-root", "halvo_root", target{"./internal/daemon/archive", "TestRootSevenZipAndRar"}},
	} {
		if got, want := contexts(c.job, c.test), []buildContext{
			{GOOS: "linux", GOARCH: "amd64", Tags: c.tags}, {GOOS: "linux", GOARCH: "arm64", Tags: c.tags},
		}; !slices.Equal(got, want) {
			t.Errorf("%s: got %+v, want %+v", c.job, got, want)
		}
	}
}

// Task: TASK-0474 AC-03
func TestGoListingCIBuild(t *testing.T) {
	root := fixture(t)
	put(t, root, "internal/guard/root_linux_test.go", "//go:build linux && halvo_root\n\npackage guard\nimport \"testing\"\nfunc TestRootProof(t *testing.T) { Testlower() }\n\nfunc Testlower() {}\n")
	put(t, root, "internal/guard/external_linux_test.go", "//go:build linux && halvo_root\n\npackage guard_test\nimport \"testing\"\nfunc TestRootExternal(t *testing.T) {}\n")
	rootBuild := buildContext{GOOS: "linux", GOARCH: "amd64", Tags: "halvo_root"}
	for _, tc := range []struct {
		bc   buildContext
		want map[string]bool
	}{
		{rootBuild, map[string]bool{"TestProof": true, "FuzzOne": true, "TestRootProof": true, "TestRootExternal": true}},
		{buildContext{GOOS: "linux", GOARCH: "arm64", CGO: true, Race: true}, map[string]bool{"TestProof": true, "FuzzOne": true}},
	} {
		got, err := goListing(t.Context(), root, "./internal/guard", tc.bc)
		if err != nil {
			t.Fatal(err)
		}
		if !maps.Equal(got, tc.want) {
			t.Errorf("%+v: got %v, want %v", tc.bc, got, tc.want)
		}
	}
	if _, err := goListing(t.Context(), root, "./internal/guard", buildContext{GOOS: "windows", GOARCH: "amd64", Tags: "halvo_root"}); err == nil {
		t.Error("listed a non-Linux CI build")
	}
	put(t, root, "internal/guard/bad_linux_test.go", "//go:build linux && halvo_root\n\npackage guard\nimport \"testing\"\nfunc TestBadSignature(t *testing.T, n int) {}\n")
	if got, err := goListing(t.Context(), root, "./internal/guard", rootBuild); err == nil {
		t.Errorf("listed a test go test refuses to build: %v", got)
	}
}

// The fixtures below come from the Codex review of the first TASK-0474
// change (P1-P3). Each ran against the ELF-symbol listing and failed.

func ciProofFixture(t *testing.T, tests, runner, flags, stepEnv string) string {
	t.Helper()
	root := fixture(t)
	put(t, root, "internal/guard/candidate_linux_test.go", tests)
	edit(t, root, "docs/security/walkthrough/g1.md", "TestProof `internal/guard/guard_test.go:3` (job go)", "TestCandidate `internal/guard/candidate_linux_test.go:7`")
	put(t, root, ".github/workflows/ci.yml", fmt.Sprintf("jobs:\n  go:\n    runs-on: %s\n    steps:\n      - run: go run ./tools/ci/testselect go%s\n%s", runner, flags, stepEnv))
	return root
}

const ciProofTest = "package guard\n\nimport \"testing\"\n\nfunc TestCandidate(t *testing.T) {}\n"

func ciProofVerdict(t *testing.T, root string, want string) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	code := command([]string{"check", "-root", root}, &stdout, &stderr)
	t.Logf("attackcheck exit=%d, stdout=%q, stderr=%q", code, &stdout, &stderr)
	if want == "" && code != 0 || want != "" && (code == 0 || !strings.Contains(stdout.String()+stderr.String(), want)) {
		t.Errorf("expected %q", want)
	}
}

func ciProofGoList(t *testing.T, root string, env, flags []string, wantFile bool) {
	t.Helper()
	args := append([]string{"list", "-f", "{{.TestGoFiles}}"}, flags...)
	args = append(args, "./internal/guard")
	b, err := envOutput(t.Context(), root, env, "go", args...)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("%v go %v => %s", env, args, b)
	if strings.Contains(string(b), "candidate_linux_test.go") != wantFile {
		t.Fatal("wrong fixture inclusion")
	}
}

func TestD28CIReviewCIBuildContext(t *testing.T) {
	for _, tc := range []struct {
		name, tag, runner, flags, stepEnv string
		env, goFlags                      []string
	}{
		{"race", "linux && !race", "ubuntu-24.04", "", "", []string{"GOOS=linux", "GOARCH=amd64", "CGO_ENABLED=1"}, []string{"-race"}},
		{"architecture", "linux && " + runtime.GOARCH, map[string]string{"arm64": "ubuntu-24.04", "amd64": "ubuntu-24.04-arm"}[runtime.GOARCH], " -tags ci", "", []string{"GOOS=linux", "GOARCH=" + map[string]string{"arm64": "amd64", "amd64": "arm64"}[runtime.GOARCH]}, []string{"-tags=ci"}},
		{"cgo", "linux && !cgo", "ubuntu-24.04", " -tags ci", "        env:\n          CGO_ENABLED: '1'\n", []string{"GOOS=linux", "GOARCH=amd64", "CGO_ENABLED=1"}, []string{"-tags=ci"}},
		{"runner", "linux && ci", "${{ fromJSON('[\"macos-15\",\"ubuntu-24.04\"]')[0] }}", " -tags ci", "", []string{"GOOS=darwin", "GOARCH=arm64"}, []string{"-tags=ci"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if runtime.GOOS != "darwin" {
				t.Skip("requires Darwin for the host listing to miss the test")
			}
			root := ciProofFixture(t, "//go:build "+tc.tag+"\n\n"+ciProofTest, tc.runner, tc.flags, tc.stepEnv)
			ciProofGoList(t, root, tc.env, tc.goFlags, false)
			ciProofVerdict(t, root, "no executable proving test")
		})
	}
}

func TestD28CIReviewELFHelper(t *testing.T) {
	root := ciProofFixture(t, "//go:build linux && ci && unavailable\n\n"+ciProofTest, "ubuntu-24.04", " -tags ci", "")
	put(t, root, "internal/guard/helper_linux.go", "package guard\n\n//go:noinline\nfunc TestCandidate(n int) int { return n+1 }\n")
	put(t, root, "internal/guard/live_linux_test.go", "package guard\n\nimport \"testing\"\n\nfunc TestLive(t *testing.T) { if TestCandidate(1) != 2 { t.Fatal(\"helper\") } }\n")
	ciProofGoList(t, root, []string{"GOOS=linux"}, []string{"-tags=ci"}, false)
	names, err := goListing(t.Context(), root, "./internal/guard", buildContext{GOOS: "linux", GOARCH: "amd64", Tags: "ci"})
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("compiled listing: %v", names)
	ciProofVerdict(t, root, "no executable proving test")
}

func TestD28CIReviewTestName(t *testing.T) {
	root := ciProofFixture(t, "//go:build linux && ci\n\n"+strings.ReplaceAll(ciProofTest, "TestCandidate", "TestFuzzlower"), "ubuntu-24.04", " -tags ci", "")
	edit(t, root, "docs/security/walkthrough/g1.md", "TestCandidate", "TestFuzzlower")
	ciProofGoList(t, root, []string{"GOOS=linux"}, []string{"-tags=ci"}, true)
	ciProofVerdict(t, root, "")
}

func TestD28CIReviewBuildFailures(t *testing.T) {
	t.Run("host-package-absent", func(t *testing.T) {
		root := ciProofFixture(t, "package guard\n", "ubuntu-24.04", " -tags ci", "")
		put(t, root, "internal/onlylinux/only_linux.go", "package onlylinux\n")
		put(t, root, "internal/onlylinux/only_linux_test.go", strings.ReplaceAll(ciProofTest, "package guard", "package onlylinux"))
		edit(t, root, "docs/security/walkthrough/g1.md", "internal/guard/candidate_linux_test.go:7", "internal/onlylinux/only_linux_test.go:5")
		if _, err := envOutput(t.Context(), root, []string{"GOOS=linux"}, "go", "test", "-c", "-tags=ci", "-o", filepath.Join(t.TempDir(), "test.elf"), "./internal/onlylinux"); err != nil {
			t.Fatal(err)
		}
		ciProofVerdict(t, root, "")
	})
	t.Run("stripped-symbols", func(t *testing.T) {
		root := ciProofFixture(t, "//go:build linux && ci\n\n"+ciProofTest, "ubuntu-24.04", " -tags ci", "")
		t.Setenv("GOFLAGS", "-ldflags=-s")
		dir := t.TempDir()
		t.Setenv("TMPDIR", dir)
		ciProofVerdict(t, root, "")
		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		for _, entry := range entries {
			if strings.HasPrefix(entry.Name(), "attackcheck-list-") {
				t.Errorf("temporary directory leaked: %s", entry.Name())
			}
		}
		t.Log("no attackcheck-list-* directory remains on error")
	})
}

func TestD28CIReviewControls(t *testing.T) {
	for _, tc := range []struct{ name, flags, extra, want string }{
		{"other-tags", " -tags different", "", "no executable proving test"},
		{"filtered", " -tags ci -run '^TestOther$'", "", "no executable proving test"},
		{"non-blocking-step", " -tags ci", "        continue-on-error: true\n", "no executable proving test"},
		{"non-blocking-job", " -tags ci", "", "no executable proving test"},
		{"quarantine", " -tags ci", "", "no executable proving test"},
		{"canonical-linux-fallback", " -tags ci", "", ""},
		{"canonical-root-fallback", " -tags ci", "", ""},
		{"external-test", " -tags ci", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			runner := "ubuntu-24.04"
			tests := ciProofTest
			switch tc.name {
			case "canonical-linux-fallback":
				runner = "${{ fromJSON(vars.HALVO_LINUX_RUNNER || '\"ubuntu-24.04\"') }}"
			case "canonical-root-fallback":
				runner = "${{ fromJSON(vars.HALVO_ROOT_RUNNER || '\"ubuntu-24.04\"') }}"
			case "external-test":
				tests = strings.ReplaceAll(ciProofTest, "package guard", "package guard_test")
			}
			root := ciProofFixture(t, "//go:build linux && ci\n\n"+tests, runner, tc.flags, tc.extra)
			if tc.name == "non-blocking-job" {
				edit(t, root, ".github/workflows/ci.yml", "    runs-on:", "    continue-on-error: true\n    runs-on:")
			}
			if tc.name == "quarantine" {
				put(t, root, "tools/ci/quarantine.json", "[{\"kind\":\"go\",\"file\":\"internal/guard/candidate_linux_test.go\",\"test\":\"TestCandidate\"}]")
			}
			ciProofVerdict(t, root, tc.want)
		})
	}
}

func TestD28CIReviewWithoutCIResult(t *testing.T) {
	root := ciProofFixture(t, "//go:build linux && ci\n\n"+ciProofTest, "ubuntu-24.04", " -tags ci", "")
	got, err := check(context.Background(), root, "", true, goListing)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("release findings: %v", got)
	if !strings.Contains(strings.Join(got, "\n"), "no passing CI proving test") {
		t.Fatalf("release check accepted missing results: %v", got)
	}
}

func TestD28CIReviewELFSymbolKinds(t *testing.T) {
	source := `//go:build linux && ci

package guard

import (
    "fmt"
    "os"
    "testing"
)

func TestMain(m *testing.M) { os.Exit(m.Run()) }

type example struct{}
//go:noinline
func (example) TestMethod() {}

func TestLive(t *testing.T) {
    t.Run("closure", func(t *testing.T) { example{}.TestMethod() })
    if TestGeneric(1) != 1 { t.Fatal("generic") }
}

func BenchmarkSample(b *testing.B) {}
func Example() {
    fmt.Println("ok")
    // Output: ok
}
`
	root := ciProofFixture(t, source, "ubuntu-24.04", " -tags ci", "")
	put(t, root, "internal/guard/generic_linux.go", "package guard\n\n//go:noinline\nfunc TestGeneric[T any](v T) T { return v }\n")
	edit(t, root, "docs/security/walkthrough/g1.md", "TestCandidate `internal/guard/candidate_linux_test.go:7`", "TestMain `internal/guard/candidate_linux_test.go:11`")
	got, err := goListing(t.Context(), root, "./internal/guard", buildContext{GOOS: "linux", GOARCH: "amd64", Tags: "ci"})
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("compiled listing: %v", got)
	for _, name := range []string{"TestLive.func1", "TestMethod", "TestGeneric", "Example", "BenchmarkSample"} {
		if got[name] {
			t.Errorf("wrongly counted %s", name)
		}
	}
	if !got["TestLive"] {
		t.Errorf("missing ordinary test in %v", got)
	}
	ciProofVerdict(t, root, "no executable proving test")
}

func TestD28CIReviewResultVariant(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("fixture comparison on Darwin")
	}
	root := ciProofFixture(t, "//go:build linux && ci\n\n"+ciProofTest, "ubuntu-24.04", " -tags ci", "")
	put(t, root, "internal/guard/portable_darwin_test.go", "//go:build portable\n\n"+ciProofTest)
	edit(t, root, ".github/workflows/ci.yml", "jobs:\n", "jobs:\n  mac:\n    runs-on: macos-15\n    steps:\n      - run: go run ./tools/ci/testselect go -tags portable\n")
	sha := gitFixture(t, root)
	results, err := output(t.Context(), root, "go", "test", "-json", "-tags=portable", "-run", "^TestCandidate$", "./internal/guard")
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("macOS test log: %s", results)
	dir := t.TempDir()
	put(t, dir, "ac-results-mac/results.jsonl", string(results))
	seal(t, root, dir, sha)
	got, err := check(t.Context(), root, dir, true, goListing)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("release findings: %v", got)
	if !strings.Contains(strings.Join(got, "\n"), "no passing CI proving test") {
		t.Fatalf("release check credited a distinct build of the named test: %v", got)
	}
}

func TestD28CIReviewActualTC11Registration(t *testing.T) {
	for _, tc := range []struct {
		tags  string
		names []string
	}{
		{"", []string{"TestSandboxFilterNamespaceAndIOUring"}},
		{"halvo_root,halvo_restic", []string{"TestRootSandboxFDProcfsMountsAndHandshake", "TestRootRealResticBackupSandboxAndReceipt", "TestRootUnreadableContainerFileProducesIncompleteReceipt", "TestRootSandboxDiesWithCreatingDaemon"}},
	} {
		got, err := goListing(t.Context(), "../..", "./internal/daemon/backup", buildContext{GOOS: "linux", GOARCH: "amd64", Tags: tc.tags, CGO: tc.tags == "", Race: tc.tags == ""})
		if err != nil {
			t.Fatal(err)
		}
		for _, name := range tc.names {
			if !got[name] {
				t.Errorf("missing from Linux listing for tags %q: %s", tc.tags, name)
			}
		}
		t.Logf("tags %q: %v listed", tc.tags, tc.names)
	}
}

// The fixtures below come from the Codex re-review of 9762cc27 (TASK-0474).

func TestD28CIRereviewDistinctLinuxDeclaration(t *testing.T) {
	root := ciProofFixture(t, "//go:build linux && ci\n\n"+ciProofTest, "ubuntu-24.04", " -tags ci -run '^TestOther$'", "")
	put(t, root, "internal/guard/portable_test.go", "//go:build portable\n\n"+ciProofTest)
	edit(t, root, ".github/workflows/ci.yml", "jobs:\n", "jobs:\n  alternate:\n    runs-on: ubuntu-24.04\n    steps:\n      - run: go run ./tools/ci/testselect go -tags portable\n")
	ciProofGoList(t, root, []string{"GOOS=linux", "GOARCH=amd64", "CGO_ENABLED=1"}, []string{"-tags=ci"}, true)
	ciProofGoList(t, root, []string{"GOOS=linux", "GOARCH=amd64", "CGO_ENABLED=1"}, []string{"-tags=portable"}, false)
	sha := gitFixture(t, root)
	results, err := output(t.Context(), root, "go", "test", "-json", "-tags=portable", "-run", "^TestCandidate$", "./internal/guard")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	put(t, dir, "ac-results-alternate/results.jsonl", string(results))
	seal(t, root, dir, sha)
	got, err := check(t.Context(), root, dir, true, goListing)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("release findings: %v", got)
	if !strings.Contains(strings.Join(got, "\n"), "T-B01:") {
		t.Fatal("credited the alternate declaration although the only job building the cited test filters it out")
	}
}

func TestD28CIRereviewCgoCompile(t *testing.T) {
	root := ciProofFixture(t, "//go:build linux && ci && cgo\n\n"+strings.ReplaceAll(ciProofTest, "(t *testing.T) {}", "(t *testing.T) { undefinedProofHelper() }"), "ubuntu-24.04", " -tags ci", "        env:\n          CGO_ENABLED: '1'\n")
	env := []string{"GOOS=linux", "GOARCH=amd64", "CGO_ENABLED=1"}
	ciProofGoList(t, root, env, []string{"-tags=ci"}, true)
	if _, err := envOutput(t.Context(), root, env, "go", "test", "-c", "-o", os.DevNull, "-tags=ci", "./internal/guard"); err == nil || !strings.Contains(err.Error(), "undefined: undefinedProofHelper") {
		t.Fatalf("expected the CI build to fail on the selected source: %v", err)
	} else {
		t.Log(err)
	}
	// The static check selects files and does not compile them (README); the
	// crediting job's release-mode pass is what proves the test executable.
	ciProofVerdict(t, root, "")
	got, err := check(t.Context(), root, "", true, goListing)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.Join(got, "\n"), "T-B01: no passing CI proving test") {
		t.Fatalf("release mode accepted an uncompiled proof without a CI pass: %v", got)
	}
}

func TestD28CIRereviewCgoSettingsAndSudo(t *testing.T) {
	for _, tc := range []struct {
		name, prefix, env, want string
	}{
		{"unset", "", "", "no executable proving test"},
		{"cgo-off", "", "        env:\n          CGO_ENABLED: '0'\n", "no executable proving test"},
		{"cgo-on", "", "        env:\n          CGO_ENABLED: '1'\n", ""},
		{"sudo-drops-cgo", "sudo --preserve-env=PATH env \"PATH=$PATH\" ", "        env:\n          CGO_ENABLED: '1'\n", "no executable proving test"},
		{"sudo-preserves-cgo", "sudo --preserve-env=PATH,CGO_ENABLED env \"PATH=$PATH\" ", "        env:\n          CGO_ENABLED: '1'\n", ""},
		{"sudo-sets-cgo", "sudo --preserve-env=PATH env \"PATH=$PATH\" \"CGO_ENABLED=1\" ", "", ""},
		{"reject-step-goflags", "", "        env:\n          CGO_ENABLED: '1'\n          GOFLAGS: '-tags=unknown'\n", "no executable proving test"},
		{"reject-preserved-goflags", "sudo --preserve-env=PATH,GOFLAGS env \"PATH=$PATH\" \"CGO_ENABLED=1\" ", "        env:\n          GOFLAGS: '-tags=unknown'\n", "no executable proving test"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := ciProofFixture(t, "//go:build linux && ci && cgo\n\n"+ciProofTest, "ubuntu-24.04", " -tags ci", tc.env)
			if tc.prefix != "" {
				edit(t, root, ".github/workflows/ci.yml", "run: go run", "run: "+tc.prefix+"go run")
			}
			var stdout, stderr bytes.Buffer
			code := command([]string{"check", "-root", root}, &stdout, &stderr)
			rejectedProof := strings.Contains(stdout.String(), "T-B01: no executable proving test")
			t.Logf("exit=%d rejectedProof=%t", code, rejectedProof)
			if (tc.want != "") != rejectedProof || code == 2 {
				t.Errorf("wrong proof verdict: %s %s", &stdout, &stderr)
			}
		})
	}
}

func TestD28CIRereviewReusableOnly(t *testing.T) {
	root := ciProofFixture(t, "//go:build linux && ci\n\n"+ciProofTest, "ubuntu-24.04", " -tags ci", "")
	ciPath := ".github/workflows/ci.yml"
	previous, err := read(root, ciPath)
	if err != nil {
		t.Fatal(err)
	}
	put(t, root, ciPath, "jobs:\n  reusable:\n    uses: ./.github/workflows/linux.yml\n")
	put(t, root, ".github/workflows/linux.yml", "on: workflow_call\n"+string(previous))
	mapping, err := loadProofMapping(root)
	if err != nil {
		t.Fatal(err)
	}
	candidate := target{"./internal/guard", "TestCandidate"}
	if mapping.mapped(candidate) || len(mapping.ciRuns(candidate)) != 0 {
		t.Fatal("credited unsupported reusable workflow")
	}
}

func TestD28CIRereviewOnlyCgoPackage(t *testing.T) {
	root := ciProofFixture(t, "package guard\n", "ubuntu-24.04", " -tags ci", "        env:\n          CGO_ENABLED: '1'\n")
	header := "//go:build linux && cgo\n\n"
	put(t, root, "internal/onlycgo/only_linux.go", header+"package onlycgo\n")
	put(t, root, "internal/onlycgo/only_linux_test.go", header+strings.ReplaceAll(ciProofTest, "package guard", "package onlycgo"))
	edit(t, root, "docs/security/walkthrough/g1.md", "internal/guard/candidate_linux_test.go:7", "internal/onlycgo/only_linux_test.go:7")
	if _, err := envOutput(t.Context(), root, []string{"GOOS=linux", "GOARCH=amd64", "CGO_ENABLED=1"}, "go", "test", "-c", "-o", os.DevNull, "-tags=ci", "./internal/onlycgo"); err != nil {
		t.Fatalf("valid cgo-enabled build: %v", err)
	}
	ciProofVerdict(t, root, "")
}

func TestD28CIRereviewPriorStepGOFLAGS(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("requires Darwin for the host to miss the proof")
	}
	root := ciProofFixture(t, "//go:build linux && !review_excluded\n\n"+ciProofTest, "ubuntu-24.04", "", "")
	edit(t, root, ".github/workflows/ci.yml", "    steps:\n", "    steps:\n      - run: echo 'GOFLAGS=-tags=review_excluded' >> \"$GITHUB_ENV\"\n")
	ciProofGoList(t, root, []string{"GOOS=linux", "GOARCH=amd64", "CGO_ENABLED=1", "GOFLAGS=-tags=review_excluded"}, []string{"-race"}, false)
	ciProofVerdict(t, root, "no executable proving test")
}

// The fixtures below come from the TASK-0474 review of 90ab984b.

func TestD28CIReview90TaskfileEnvironment(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("requires Darwin for the host to miss the proof")
	}
	for _, tc := range []struct {
		name, taskCmd, stepRun string
	}{
		{"scalar-control", "      - echo 'GOFLAGS=-tags=review_excluded' >> \"$GITHUB_ENV\"\n", "      - run: task configure\n"},
		{"mapping-command", "      - cmd: echo 'GOFLAGS=-tags=review_excluded' >> \"$GITHUB_ENV\"\n", "      - run: task configure\n"},
		{"block-run", "      - echo 'GOFLAGS=-tags=review_excluded' >> \"$GITHUB_ENV\"\n", "      - run: |\n          task configure\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := ciProofFixture(t, "//go:build linux && !review_excluded\n\n"+ciProofTest, "ubuntu-24.04", "", "")
			data, err := read(root, "Taskfile.yml")
			if err != nil {
				t.Fatal(err)
			}
			put(t, root, "Taskfile.yml", string(data)+"  configure:\n    cmds:\n"+tc.taskCmd)
			edit(t, root, ".github/workflows/ci.yml", "    steps:\n", "    steps:\n"+tc.stepRun)
			ciProofGoList(t, root, []string{"GOOS=linux", "GOARCH=amd64", "CGO_ENABLED=1", "GOFLAGS=-tags=review_excluded"}, []string{"-race"}, false)
			ciProofVerdict(t, root, "no executable proving test")
		})
	}
}

func TestD28CIReview90RegistrationFailure(t *testing.T) {
	for _, tc := range []struct {
		name, internal, external, diagnostic string
	}{
		{"benchmark", "func BenchmarkBad(t *testing.T) {}\n", "", "wrong signature for BenchmarkBad"},
		{"generic-testmain", "func TestMain[T any](m *testing.M) {}\n", "", "test functions cannot have type parameters"},
		{"duplicate-testmain", "func TestMain(m *testing.M) {}\n", "func TestMain(m *testing.M) {}\n", "multiple definitions of TestMain"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := ciProofFixture(t, "//go:build linux && ci\n\n"+ciProofTest, "ubuntu-24.04", " -tags ci", "        env:\n          CGO_ENABLED: '0'\n")
			put(t, root, "internal/guard/extra_linux_test.go", "package guard\n\nimport \"testing\"\n\n"+tc.internal)
			if tc.external != "" {
				put(t, root, "internal/guard/external_linux_test.go", "package guard_test\n\nimport \"testing\"\n\n"+tc.external)
			}
			_, err := goListing(t.Context(), root, "./internal/guard", buildContext{GOOS: "linux", GOARCH: "amd64", Tags: "ci"})
			if err == nil || !strings.Contains(err.Error(), tc.diagnostic) {
				t.Fatalf("expected cmd/go registration error %q, got %v", tc.diagnostic, err)
			}
			// On a Linux host the fixture's S-rule rows list the same package
			// in the host build first, and that listing error ends the check.
			want := "no executable proving test"
			if runtime.GOOS == "linux" {
				want = tc.diagnostic
			}
			ciProofVerdict(t, root, want)
		})
	}
}

// Task: TASK-0478 AC-02
func TestRereviewD28HostNonRace(t *testing.T) {
	root := ciProofFixture(t, "package guard\n", "ubuntu-24.04", "", "")
	put(t, root, "internal/guard/local_test.go", "//go:build !race\n\n"+ciProofTest)
	edit(t, root, "docs/security/walkthrough/g1.md", "candidate_linux_test.go:7", "local_test.go:7")
	result, err := envOutput(t.Context(), root, []string{"GOOS=linux", "GOARCH=amd64", "CGO_ENABLED=1", "GOFLAGS="}, "go", "list", "-race", "-f", "{{.TestGoFiles}}", "./internal/guard")
	if err != nil || bytes.Contains(result, []byte("local_test.go")) {
		t.Fatalf("CI file selection = %s; %v", result, err)
	}
	t.Logf("CI files: %s", result)
	ciProofVerdict(t, root, "no executable proving test")
}

// Task: TASK-0478 AC-02
func TestRereviewD28HostGOFLAGS(t *testing.T) {
	root := ciProofFixture(t, "package guard\n", "ubuntu-24.04", " -tags ci", "")
	put(t, root, "internal/guard/local_test.go", "//go:build review_local\n\n"+ciProofTest)
	edit(t, root, "docs/security/walkthrough/g1.md", "candidate_linux_test.go:7", "local_test.go:7")
	t.Setenv("GOENV", "off")
	t.Setenv("GOFLAGS", "")
	ciProofVerdict(t, root, "no executable proving test")
	t.Setenv("GOFLAGS", "-tags=review_local")
	ciProofVerdict(t, root, "no executable proving test")
}

// Task: TASK-0478 AC-02
func TestRereviewD28MatrixGuard(t *testing.T) {
	root := ciProofFixture(t, "//go:build linux && ci\n\n"+ciProofTest, "ubuntu-24.04", " -tags ci", "        if: matrix.userns == 'off'\n")
	edit(t, root, ".github/workflows/ci.yml", "    steps:\n", "    strategy:\n      matrix:\n        userns: ['on']\n    steps:\n")
	ciProofVerdict(t, root, "no executable proving test")
}

// Task: TASK-0478 AC-01
func TestD28MatrixGuardNeedsLiteralOffLeg(t *testing.T) {
	for _, tc := range []struct {
		name, matrix string
		want         bool
	}{
		{"no matrix", "", false},
		{"off axis", "        userns: ['on', 'off']\n", true},
		{"literal include", "        include: [{userns: 'off'}]\n", true},
		{"excluded off", "        userns: ['on', 'off']\n        exclude: [{userns: 'off'}]\n", false},
		{"dynamic matrix", "        include: ${{ fromJSON(needs.changes.outputs.root_matrix) }}\n", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := ciProofFixture(t, "//go:build linux && ci\n\n"+ciProofTest, "ubuntu-24.04", " -tags ci", "        if: matrix.userns == 'off'\n")
			if tc.matrix != "" {
				edit(t, root, ".github/workflows/ci.yml", "    steps:\n", "    strategy:\n      matrix:\n"+tc.matrix+"    steps:\n")
			}
			m, err := loadProofMapping(root)
			if err != nil {
				t.Fatal(err)
			}
			if got := len(m.ciRuns(target{"./internal/guard", "TestCandidate"})) > 0; got != tc.want {
				t.Errorf("guarded step eligible = %t, want %t", got, tc.want)
			}
		})
	}
}

// Task: TASK-0478 AC-01
func TestD28WorkflowEnvironmentFiles(t *testing.T) {
	for _, tc := range []struct {
		name, step, task, file, body string
	}{
		{"script env", "run: bash tools/ci/ac-results.sh", "", "tools/ci/ac-results.sh", `echo 'GOFLAGS=-tags=excluded' >> "$GITHUB_ENV"`},
		{"direct script path", "run: ./tools/ci/setup.sh", "", "tools/ci/setup.sh", `echo /opt/other-go/bin >> "$GITHUB_PATH"`},
		{"conditional script", "run: if true; then ./tools/ci/setup.sh; fi", "", "tools/ci/setup.sh", `echo /opt/other-go/bin >> "$GITHUB_PATH"`},
		{"task script", "run: task configure", "    cmds:\n      - bash tools/ci/setup.sh\n", "tools/ci/setup.sh", `echo /opt/other-go/bin >> "$GITHUB_PATH"`},
		{"unresolved script", `run: bash "$SCRIPT"`, "", "", ""},
		{"local composite", "uses: ./.github/actions/configure", "", ".github/actions/configure/action.yml", "runs:\n  using: composite\n  steps:\n    - shell: bash\n      run: echo /opt/other-go/bin >> \"$GITHUB_PATH\""},
		{"unknown external action", "uses: actions/setup-go@v7", "", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := ciProofFixture(t, "//go:build linux && !excluded\n\n"+ciProofTest, "ubuntu-24.04", "", "")
			edit(t, root, ".github/workflows/ci.yml", "    steps:\n", "    steps:\n      - "+tc.step+"\n")
			if tc.file != "" {
				put(t, root, tc.file, tc.body)
			}
			if tc.task != "" {
				edit(t, root, "Taskfile.yml", "tasks:\n", "tasks:\n  configure:\n"+tc.task)
			}
			ciProofVerdict(t, root, "no executable proving test")
		})
	}
}

// Task: TASK-0478 AC-01
func TestD28ReleaseModuleEvidence(t *testing.T) {
	for _, tc := range []struct{ name, module, artifact, status, want string }{
		{"static", "example.test/release", "", "", ""},
		{"module root pass", "example.test/release", "go", "pass", ""},
		{"wrong job", "example.test/release", "other", "pass", "no passing CI"},
		{"wrong module path", "example.test/fixture/tools/release", "go", "pass", "no passing CI"},
		{"failed test", "example.test/release", "go", "fail", "no passing CI"},
		{"no nested module runner", "example.test/release", "other", "pass", "no executable proving test"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := fixture(t)
			put(t, root, "tools/release/go.mod", "module example.test/release\n\ngo 1.27.0\n")
			put(t, root, "tools/release/release.go", "package release\n")
			put(t, root, "tools/release/release_test.go", "//go:build linux && race\n\npackage release\nimport \"testing\"\nfunc TestReleaseProof(t *testing.T) {}\n")
			edit(t, root, "docs/security/walkthrough/g1.md", "TestProof `internal/guard/guard_test.go:3` (job go)", "TestReleaseProof `tools/release/release_test.go:5`")
			edit(t, root, ".github/workflows/ci.yml", "jobs:\n", "jobs:\n  other:\n    runs-on: ubuntu-24.04\n    steps:\n      - run: go run ./tools/ci/testselect go\n")
			if tc.name != "no nested module runner" {
				edit(t, root, "Taskfile.yml", "      - go run ./tools/ci/testselect go\n", "      - go run ./tools/ci/testselect go\n      - go run ./tools/accheck run -name go-release -format gotest -C tools/release -- go test -race -shuffle=on -timeout 90m ./...\n")
			}
			dir := ""
			if tc.artifact != "" {
				dir = t.TempDir()
				put(t, dir, "ac-results-"+tc.artifact+"/go-release.tsv", tc.module+"\tTestReleaseProof\t"+tc.status+"\n")
				seal(t, root, dir, gitFixture(t, root))
			}
			got, err := check(t.Context(), root, dir, dir != "", goListing)
			if err != nil {
				t.Fatal(err)
			}
			if tc.want == "" && len(got) != 0 || tc.want != "" && !strings.Contains(strings.Join(got, "\n"), tc.want) {
				t.Fatalf("want %q, got %v", tc.want, got)
			}
		})
	}
}
