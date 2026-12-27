package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"go.yaml.in/yaml/v4"
)

func fixturePackage(name string, imports ...string) Package {
	return Package{ImportPath: "example.test/" + name, Dir: filepath.Join("/repo", name), Imports: imports, TestGoFiles: []string{"unit_test.go"}, Module: &struct{ Main bool }{true}}
}

func clearCIEnvironment(t *testing.T) {
	t.Helper()
	// Keep selector inputs and the quarantine summary local to each test,
	// including when this suite itself runs in a blocking evidence job.
	for _, key := range []string{"HALVO_CI_FULL", "HALVO_EVIDENCE_BLOCKING", "GITHUB_REF_TYPE", "GITHUB_REF", "GITHUB_EVENT_NAME", "GITHUB_EVENT_PATH", "GITHUB_STEP_SUMMARY", "GITHUB_OUTPUT", "GITHUB_ACTIONS"} {
		t.Setenv(key, "")
	}
}

func fixtureInputs(t *testing.T, pkgs []Package) inputs {
	t.Helper()
	graph, err := newGoGraph("/repo", pkgs)
	if err != nil {
		t.Fatal(err)
	}
	return inputs{graph: graph}
}

func selectedNames(pkgs []Package, plan jobPlan) []string {
	var got []string
	for _, p := range selectPackages("/repo", pkgs, plan) {
		got = append(got, strings.TrimPrefix(p.ImportPath, "example.test/"))
	}
	return got
}

// Task: TASK-0351 AC-01
// Task: TASK-0627 AC-01
func TestAffectedPackages(t *testing.T) {
	pkgs := []Package{
		fixturePackage("leaf"), fixturePackage("caller", "example.test/leaf"), fixturePackage("top", "example.test/caller"), fixturePackage("unrelated"),
		{ImportPath: "example.test/unrelated_test [example.test/unrelated.test]", ForTest: "example.test/unrelated", Imports: []string{"example.test/leaf [example.test/leaf.test]"}},
	}
	pkgs[1].TestEmbedFiles = []string{"fixtures/deep/file.txt"}
	pkgs[1].EmbedFiles = []string{"testdata/shipped.txt"}
	in := fixtureInputs(t, pkgs)
	all := []string{"caller", "leaf", "top", "unrelated"}
	for _, tt := range []struct {
		name    string
		changed []string
		want    []string
	}{
		{"transitive and external test imports", []string{"leaf/value.go"}, all},
		// No package can import a _test.go file, a fixture or a test's
		// embedded file, so the importers are out of reach.
		{"test-only change", []string{"caller/value_test.go"}, []string{"caller"}},
		{"testdata", []string{"caller/testdata/deep/fixture.json"}, []string{"caller"}},
		{"testdata Go file", []string{"caller/testdata/deep/main.go"}, []string{"caller"}},
		{"embedded test input", []string{"caller/fixtures/deep/file.txt"}, []string{"caller"}},
		{"embedded input", []string{"caller/testdata/shipped.txt"}, []string{"caller", "top"}},
		{"new file an embed pattern may match", []string{"caller/fixtures/new.txt"}, []string{"caller", "top"}},
		{"docs", []string{"docs/dev/readme.md"}, nil},
		{"prose beside the code", []string{"caller/README.md"}, nil},
		{"no change", nil, all},
		{"deleted package", []string{"deleted/value.go"}, all},
		{"deleted test package", []string{"deleted/value_test.go"}, all},
		{"unknown path", []string{"docs/dev/readme.md", "unknown/runtime.json"}, all},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := selectedNames(pkgs, planChange(tt.changed, false, in)); !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("got %v, want %v", got, tt.want)
			}
		})
	}
	if got := selectedNames(pkgs, everyJob(true, "")); !reflect.DeepEqual(got, all) {
		t.Fatalf("full run selects %v", got)
	}
	for _, f := range []string{"go.mod", "go.sum", "Taskfile.yml", "taskfiles/ci.yml", ".github/workflows/ci.yml", "tools/ci/new.go", "contracts/new.proto", "gen/anything.go", "web/api-client/src/index.ts", "internal/panel/a/store/query.go", "internal/a/file.gen.go", "internal/a/file_gen.go"} {
		t.Run(f, func(t *testing.T) {
			if got := selectedNames(pkgs, planChange([]string{f}, false, in)); len(got) != 4 {
				t.Fatalf("global input %s: %v", f, got)
			}
		})
	}
}

// Task: TASK-0351 AC-02
func TestExternalState(t *testing.T) {
	pure := fixturePackage("pure", "testing", "os")
	helper := Package{ImportPath: "example.test/helper", Imports: []string{"net/http"}}
	for _, tt := range []struct {
		name string
		p    Package
		tags string
		want bool
	}{
		{"pure", pure, "", false},
		{"network", fixturePackage("net", "net/http"), "", true},
		{"helper network", fixturePackage("viahelper", helper.ImportPath), "", true},
		{"subprocess", fixturePackage("proc", "os/exec"), "", true},
		{"database", fixturePackage("db", "database/sql"), "", true},
		{"root", pure, "halvo_root", true},
		{"testcontainers", fixturePackage("container", "github.com/testcontainers/testcontainers-go"), "", true},
		{"unknown helper", fixturePackage("unknown", "example.test/unknown"), "", true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := externalState(tt.p, []Package{helper}, tt.tags); got != tt.want {
				t.Fatalf("external=%v, want %v", got, tt.want)
			}
		})
	}
	p := pure
	p.XTestImports = []string{"net/http"}
	if !externalState(p, nil, "") {
		t.Fatal("external test dependency was cached")
	}
}

// Task: TASK-0351 AC-02
func TestCacheableAndIntegrationFlags(t *testing.T) {
	for _, tt := range []struct {
		name            string
		external        bool
		tags, run, skip string
		timeout         time.Duration
		want            []string
	}{
		{"pure", false, "", "", "a^", 30 * time.Minute, []string{"-timeout", "30m0s", "-race"}},
		{"external", true, "", "TestOne", "a^", 30 * time.Minute, []string{"-timeout", "30m0s", "-race", "-count=1", "-shuffle=on", "-run", "TestOne"}},
		{"tagged preserves non-race", true, "halvo_restic", "", "^TestFlake$", 25 * time.Minute, []string{"-timeout", "25m0s", "-tags", "halvo_restic", "-count=1", "-shuffle=on", "-skip", "^TestFlake$"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := testFlags(tt.external, false, tt.tags, tt.run, tt.skip, tt.timeout); !slices.Equal(got, tt.want) {
				t.Fatalf("flags %v, want %v", got, tt.want)
			}
		})
	}
}

// Task: TASK-0427 AC-01
func TestFullModeDisablesResultCacheForEveryGroup(t *testing.T) {
	for _, external := range []bool{false, true} {
		for _, tags := range []string{"", "halvo_root"} {
			for _, skip := range []string{"a^", "^TestFlake$"} {
				argv := goTestCommand("group", external, true, tags, "", skip, time.Minute, []string{"./pure", "./security"})
				if !slices.Contains(argv, "-count=1") {
					t.Errorf("full group external=%t tags=%q skip=%q can reuse test results: %v", external, tags, skip, argv)
				}
			}
		}
	}
}

// Task: TASK-0427 AC-01
func TestFullModeExecutesEveryGroupWithoutResultCache(t *testing.T) {
	clearCIEnvironment(t)
	dir := t.TempDir()
	t.Chdir(dir)
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }()
	var listing strings.Builder
	var entries []quarantine
	for _, name := range []string{"pure", "pure-skip", "external", "external-skip"} {
		p := fixturePackage(name)
		p.Dir = filepath.Join(dir, name)
		if strings.HasPrefix(name, "external") {
			p.Imports = []string{"net/http"}
		}
		if err := json.NewEncoder(&listing).Encode(p); err != nil {
			t.Fatal(err)
		}
		if strings.HasSuffix(name, "-skip") {
			entries = append(entries, quarantine{Kind: "go", File: name + "/unit_test.go", Test: "TestFlake"})
		}
	}
	for name, data := range map[string]string{
		"packages": listing.String(),
		"go":       "#!/bin/sh\ncase \"$1\" in\nlist) cat \"$PACKAGE_LIST\";;\nrun) printf '%s\\n' \"$*\" >> \"$GROUP_COMMANDS\";;\n*) exit 92;;\nesac\n",
	} {
		if err := root.WriteFile(name, []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := root.Chmod("go", 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("PACKAGE_LIST", filepath.Join(dir, "packages"))
	t.Setenv("GROUP_COMMANDS", filepath.Join(dir, "commands"))
	// TASK-0627 AC-08: HALVO_EVIDENCE_BLOCKING no longer selects everything.
	// It is also set for a pull request to main, whose run may be reduced;
	// the gates block only when the plan of the run is a full one.
	for _, mode := range []string{"flag", "HALVO_CI_FULL", "GITHUB_REF_TYPE", "GITHUB_REF", "workflow_dispatch"} {
		t.Run(mode, func(t *testing.T) {
			clearCIEnvironment(t)
			args := []string{"-base", "must-not-be-read"}
			switch mode {
			case "flag":
				args = append(args, "-full")
			case "workflow_dispatch":
				t.Setenv("GITHUB_EVENT_NAME", mode)
				args = nil
			default:
				t.Setenv(mode, map[string]string{"HALVO_CI_FULL": "1", "GITHUB_REF_TYPE": "tag", "GITHUB_REF": "refs/tags/v1.0.0-rc.1"}[mode])
			}
			if err := root.WriteFile("commands", nil, 0o600); err != nil {
				t.Fatal(err)
			}
			if err := goTests(args, entries); err != nil {
				t.Fatal(err)
			}
			data, err := root.ReadFile("commands")
			if err != nil {
				t.Fatal(err)
			}
			commands := strings.Split(strings.TrimSpace(string(data)), "\n")
			if len(commands) != 4 {
				t.Fatalf("executed %d groups, want 4: %s", len(commands), data)
			}
			for _, command := range commands {
				if !slices.Contains(strings.Fields(command), "-count=1") {
					t.Errorf("group can reuse test results: %s", command)
				}
			}
		})
	}
}

// TASK-0418 AC-02: root suites need a package budget below the job limit,
// with enough time for all tests, regardless of tag order.
func TestDefaultTestTimeout(t *testing.T) {
	for tags, want := range map[string]time.Duration{
		"":                        30 * time.Minute,
		"halvo_restic":            10 * time.Minute,
		"halvo_root":              25 * time.Minute,
		"halvo_root,halvo_restic": 25 * time.Minute,
		"halvo_restic,halvo_root": 25 * time.Minute,
		"halvo_rootless":          10 * time.Minute,
	} {
		if got := defaultTestTimeout(tags); got != want {
			t.Errorf("tags %q: %s, want %s", tags, got, want)
		}
	}
}

// TASK-0418 AC-02: the package alarm must leave time for its diagnostics
// and AC upload after setup/compilation (6m39s in job 144517397653).
func TestRootJobBudgetAllowsPackageTimeout(t *testing.T) {
	atRepoRoot(t)
	data, err := os.ReadFile(".github/workflows/ci.yml")
	if err != nil {
		t.Fatal(err)
	}
	var workflow struct {
		Jobs map[string]struct {
			TimeoutMinutes int `yaml:"timeout-minutes"`
			Steps          []struct{ Run string }
		}
	}
	if err := yaml.Unmarshal(data, &workflow); err != nil {
		t.Fatal(err)
	}
	const setupAllowance, reportingAllowance = 10 * time.Minute, 5 * time.Minute
	required := setupAllowance + defaultTestTimeout("halvo_root") + reportingAllowance
	rootJobs := 0
	for name, job := range workflow.Jobs {
		for _, step := range job.Steps {
			if !strings.Contains(step.Run, "halvo_root") && !strings.Contains(step.Run, "task test:daemon-root") {
				continue
			}
			rootJobs++
			if budget := time.Duration(job.TimeoutMinutes) * time.Minute; budget < required {
				t.Errorf("job %s: budget %s, need at least %s for setup, root package alarm and reporting", name, budget, required)
			}
			break
		}
	}
	if rootJobs < 2 {
		t.Fatalf("found %d root jobs, want at least 2", rootJobs)
	}
}

// Task: TASK-0351 AC-03
func TestPlaywrightSelection(t *testing.T) {
	for _, tt := range []struct {
		name  string
		files []string
		full  bool
		want  []string
	}{
		{"smoke", []string{"docs/dev/help.md"}, false, []string{"m1-flow.spec.ts"}},
		{"direct spec", []string{"test/e2e/specs/auth-account.spec.ts"}, false, []string{"auth-account.spec.ts", "m1-flow.spec.ts"}},
		{"deduplicate", []string{"test/e2e/specs/m1-flow.spec.ts"}, false, []string{"m1-flow.spec.ts"}},
		{"shared harness", []string{"test/e2e/harness/reporter.ts"}, false, nil},
		{"backend conservative full", []string{"internal/panel/servers/service.go"}, false, nil},
		{"shared frontend conservative full", []string{"web/app/src/main.tsx"}, false, nil},
		{"full trigger", nil, true, nil},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := playwrightSpecs(tt.files, tt.full); !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("got %v, want %v", got, tt.want)
			}
		})
	}
	filter := regexp.MustCompile(playwrightFilters([]string{"name[1].spec.ts"})[0])
	if !filter.MatchString("/repo/specs/name[1].spec.ts") || filter.MatchString("/repo/specs/name1.spec.ts") || filter.MatchString("/repo/specs/othername[1].spec.ts") {
		t.Fatal("Playwright filenames were interpreted as patterns")
	}
}

func atRepoRoot(t *testing.T) { t.Helper(); t.Chdir(filepath.Join("..", "..", "..")) }

// Task: TASK-0351 AC-04
func TestQuarantinePolicy(t *testing.T) {
	atRepoRoot(t)
	entries, err := loadQuarantine()
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if e.Test == "TestHelloLargePayload" {
			t.Fatal("TestHelloLargePayload must run in the blocking suite")
		}
	}
	for _, kind := range []string{"go", "node"} {
		re := regexp.MustCompile(skipPattern(entries, kind))
		for _, e := range entries {
			if re.MatchString(e.Test) != (e.Kind == kind) {
				t.Fatal("wrong quarantine exclusion")
			}
		}
		if re.MatchString("TestHelloBudgetSecurity") {
			t.Fatal("blocking security test excluded")
		}
	}
	fixture := quarantine{
		Kind: "go", File: "internal/panel/servers/holds_test.go", Test: "TestHelloLargePayload",
		Reason: "fixture", Owner: "TASK-0351", ApprovedBy: "coordinator", FollowUpTask: "TASK-0428",
		Date: "2026-12-03", Expires: "9999-12-31",
	}
	if err := validateQuarantine(fixture); err != nil {
		t.Fatalf("invalid Go quarantine fixture: %v", err)
	}
	for _, tt := range []struct {
		name string
		edit func(*quarantine)
	}{
		{"S-07 marker", func(q *quarantine) { q.Test = "TestHelloBudgetSecurity" }},
		{"S-16 path", func(q *quarantine) { q.File = "internal/panel/auth/login_test.go" }},
		{"fuzz", func(q *quarantine) { q.Test = "FuzzHello" }},
		{"unknown test", func(q *quarantine) { q.Test = "TestNonexistent" }},
		{"missing owner", func(q *quarantine) { q.Owner = "" }},
		{"missing approval", func(q *quarantine) { q.ApprovedBy = "" }},
		{"wrong approver", func(q *quarantine) { q.ApprovedBy = "self" }},
		{"missing follow-up", func(q *quarantine) { q.FollowUpTask = "" }},
		{"missing reason", func(q *quarantine) { q.Reason = "" }},
		{"bad date", func(q *quarantine) { q.Date = "tomorrow" }},
		{"missing expiry", func(q *quarantine) { q.Expires = "" }},
		{"bad expiry", func(q *quarantine) { q.Expires = "tomorrow" }},
		{"traversal", func(q *quarantine) { q.File = "../outside.go" }},
		{"unapproved node test", func(q *quarantine) { q.Kind = "node"; q.Test = "security test" }},
	} {
		t.Run(tt.name, func(t *testing.T) {
			q := fixture
			tt.edit(&q)
			if err := validateQuarantine(q); err == nil {
				t.Fatal("invalid/security quarantine accepted")
			}
		})
	}
}

// Task: TASK-0351 AC-04
func TestQuarantineSecurityClasses(t *testing.T) {
	t.Chdir(t.TempDir())
	for _, tt := range []struct {
		name, file, test, source, sibling string
		wantAllowed                       bool
	}{
		{"approved ordinary test", "ordinary/test_test.go", "TestOrdinary", "", "", true},
		{"attack name", "ordinary/test_test.go", "TestAttackHostileSpecs", "", "", false},
		{"function rule", "rule/test_test.go", "TestOrdinary", "// S-07\n", "", false},
		{"file threat", "threat/test_test.go", "TestOrdinary", "", "// T-D05\n", false},
		{"package gap", "gap/test_test.go", "TestOrdinary", "", "// G1-GAP\n", false},
		{"package security", "secure/test_test.go", "TestOrdinary", "", "// Security: boundary\n", false},
		{"package rule", "siblingrule/test_test.go", "TestOrdinary", "", "// S-08\n", false},
		{"tagged test", "tagged/test_test.go", "TestOrdinary", "//go:build optional\n\n", "", false},
		{"httpapi", "internal/panel/httpapi/test_test.go", "TestCrossOriginProtectionOnEveryRoute", "", "", false},
		{"nodelink", "internal/panel/nodelink/test_test.go", "TestUnaryBudgetPerNode", "", "", false},
		{"runtime nested", "internal/daemon/runtime/nested/test_test.go", "TestOrdinary", "", "", false},
		{"servers", "internal/panel/servers/test_test.go", "TestOrdinary", "", "", false},
		{"split transport exception", "internal/panel/servers/holds_test.go", "TestHelloLargePayload", "", "// S-07\n", true},
		{"split exception still rejects function security", "internal/panel/servers/holds_test.go", "TestHelloLargePayload", "// Security: boundary\n", "", false},
		{"split exception still rejects tags", "internal/panel/servers/holds_test.go", "TestHelloLargePayload", "//go:build optional\n\n", "", false},
		{"auth", "internal/panel/auth/test_test.go", "TestOrdinary", "", "", false},
		{"safehttp", "internal/shared/safehttp/test_test.go", "TestOrdinary", "", "", false},
		{"clientip", "internal/shared/clientip/test_test.go", "TestOrdinary", "", "", false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if err := os.MkdirAll(filepath.Dir(tt.file), 0o700); err != nil {
				t.Fatal(err)
			}
			source := "package fixture\n" + tt.source + "func " + tt.test + "() {}\n"
			if strings.HasPrefix(tt.source, "//go:build") {
				source = tt.source + "package fixture\nfunc " + tt.test + "() {}\n"
			}
			if err := os.WriteFile(tt.file, []byte(source), 0o600); err != nil {
				t.Fatal(err)
			}
			if tt.sibling != "" {
				if err := os.WriteFile(filepath.Join(filepath.Dir(tt.file), "doc.go"), []byte(tt.sibling+"package fixture\n"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			q := quarantine{Kind: "go", File: tt.file, Test: tt.test, Reason: "fixture", Owner: "TASK-0351", Date: "2026-12-03", Expires: "9999-12-31", ApprovedBy: "coordinator", FollowUpTask: "TASK-0351"}
			if err := validateQuarantine(q); (err == nil) != tt.wantAllowed {
				t.Fatalf("allowed=%v, error=%v", tt.wantAllowed, err)
			}
		})
	}
}

// Task: TASK-0427 AC-05
func TestQuarantineExpiry(t *testing.T) {
	atRepoRoot(t)
	q := quarantine{Kind: "go", File: "internal/panel/servers/holds_test.go", Test: "TestHelloLargePayload", Reason: "fixture", Owner: "TASK-0351", Date: "2026-12-03", Expires: "2026-12-18", ApprovedBy: "coordinator", FollowUpTask: "TASK-0428"}
	for _, tc := range []struct {
		now  string
		want string
	}{
		{"2026-12-18T23:59:59Z", ""},
		{"2026-12-19T00:00:00Z", "quarantine expired"},
		{"2026-12-18T23:30:00-01:00", "quarantine expired"},
	} {
		t.Run(tc.now, func(t *testing.T) {
			now, err := time.Parse(time.RFC3339, tc.now)
			if err != nil {
				t.Fatal(err)
			}
			err = validateQuarantineAt(q, now)
			if tc.want == "" {
				if err != nil {
					t.Fatal(err)
				}
			} else if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("got %v, want %q", err, tc.want)
			}
		})
	}
	q.Expires = "2026-12-02"
	if err := validateQuarantineAt(q, time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)); err == nil {
		t.Fatal("expiry before quarantine creation accepted")
	}
}

// Task: TASK-0351 AC-04
func TestQuarantineNoMatchingTestsFails(t *testing.T) {
	dir := t.TempDir()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }()
	if err := root.WriteFile("go", []byte("#!/bin/sh\necho 'ok fixture [no tests to run]'\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := root.Chmod("go", 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	if err := executeQuarantine([]string{"go", "test"}); err == nil {
		t.Fatal("a quarantine attempt without matching tests passed")
	}
}

// Task: TASK-0351 AC-01
func TestRepositoryScanningInputs(t *testing.T) {
	pkgs := []Package{fixturePackage("leaf"), fixturePackage("internal/panel/auth"), fixturePackage("unrelated")}
	in := fixtureInputs(t, pkgs)
	for _, f := range []string{"leaf/value.go", "leaf/query.sql"} {
		names := selectedNames(pkgs, planChange([]string{f}, false, in))
		if !slices.Contains(names, "internal/panel/auth") || slices.Contains(names, "unrelated") {
			t.Fatalf("writer scan selection %s: %v", f, names)
		}
	}
	for _, f := range []string{"deploy/install/install.sh", "tools/gen/main.go", "packaging/panel.service", "unknown/runtime.json"} {
		if got := selectedNames(pkgs, planChange([]string{f}, false, in)); len(got) != len(pkgs) {
			t.Fatalf("input %s did not select all: %v", f, got)
		}
		if got := playwrightSpecs([]string{f}, false); got != nil {
			t.Fatalf("input %s narrowed Playwright: %v", f, got)
		}
	}
}

// Task: TASK-0351 AC-04
func TestQuarantineReportsEachAttemptAndPreservesFailure(t *testing.T) {
	clearCIEnvironment(t)
	dir := t.TempDir()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }()
	log := filepath.Join(dir, "attempts")
	t.Setenv("ATTEMPTS", log)
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	for _, name := range []string{"go", "node"} {
		code := "0"
		if name == "go" {
			code = "1"
		}
		script := "#!/bin/sh\nprintf '%s\\n' '" + name + "' >> \"$ATTEMPTS\"\nexit " + code + "\n"
		if err := root.WriteFile(name, []byte(script), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := root.Chmod(name, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	summary := filepath.Join(dir, "summary")
	if err := os.WriteFile(summary, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GITHUB_STEP_SUMMARY", summary)
	entries := []quarantine{{Kind: "go", File: "internal/panel/servers/holds_test.go", Test: "TestBroken", Reason: "fixture", Owner: "TASK-0351", Date: "2026-12-03"}, {Kind: "node", File: "clock.test.ts", Test: "passing fixture", Reason: "fixture", Owner: "TASK-0351", Date: "2026-12-03"}}
	if err := runQuarantine(entries); err == nil {
		t.Fatal("quarantine failure was turned into success")
	}
	attempts, err := root.ReadFile("attempts")
	if err != nil {
		t.Fatal(err)
	}
	if string(attempts) != "go\nnode\n" {
		t.Fatalf("unexpected retries or missing attempt: %q", attempts)
	}
	report, err := root.ReadFile("summary")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"FAIL `TestBroken`", "PASS `passing fixture`", "one attempt, non-blocking"} {
		if !strings.Contains(string(report), want) {
			t.Fatalf("summary lacks %q: %s", want, report)
		}
	}
	// A shard outside panel can report Node without retrying the Go test.
	if err := quarantineTests([]string{"-node", "--", "./internal/daemon/..."}, entries); err != nil {
		t.Fatal(err)
	}
	// The panel shard reports its Go failure without rerunning Node.
	if err := quarantineTests([]string{"--", "./internal/panel/..."}, entries); err == nil {
		t.Fatal("panel shard did not report its quarantined test")
	}
	attempts, err = root.ReadFile("attempts")
	if err != nil {
		t.Fatal(err)
	}
	if string(attempts) != "go\nnode\nnode\ngo\n" {
		t.Fatalf("quarantine reports did not honor shard boundaries: %q", attempts)
	}
}

// Task: TASK-0351 AC-01
// Task: TASK-0429 AC-01
func TestEventTriggersAndFailures(t *testing.T) {
	clearCIEnvironment(t)
	file := filepath.Join(t.TempDir(), "event.json")
	t.Setenv("GITHUB_EVENT_PATH", file)
	for _, event := range []string{"push", "schedule", "workflow_dispatch", ""} {
		t.Setenv("GITHUB_EVENT_NAME", event)
		if _, full, err := changes("", false); err != nil || !full {
			t.Fatalf("%s: full=%v, %v", event, full, err)
		}
	}
	t.Setenv("GITHUB_EVENT_NAME", "pull_request")
	for _, payload := range []string{`{}`, `not json`, `{"pull_request":{"draft":true,"base":{"sha":"bad"}}}`, `{"pull_request":{"draft":false}}`, `{"pull_request":{"base":{"sha":"` + strings.Repeat("a", 40) + `"}}}`,
		`{"pull_request":{"draft":true,"base":{"sha":"` + strings.Repeat("a", 40) + `"}}}`, `{"pull_request":{"draft":false,"base":{"sha":"` + strings.Repeat("a", 40) + `"}}}`} {
		if err := os.WriteFile(file, []byte(payload), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, _, err := changes("", false); err == nil {
			t.Fatalf("bad base/event silently selected no tests: %s", payload)
		}
	}
	t.Setenv("HALVO_CI_FULL", "1")
	if _, full, err := changes("invalid", false); err != nil || !full {
		t.Fatal("full override ignored")
	}
}

// Task: TASK-0351 AC-01
// Task: TASK-0429 AC-01
func TestMergeBaseAndNULFilenames(t *testing.T) {
	clearCIEnvironment(t)
	t.Chdir(t.TempDir())
	git := func(args ...string) string {
		t.Helper()
		out, err := output("git", args...)
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(string(out))
	}
	git("init", "-q")
	git("config", "user.name", "CI test")
	git("config", "user.email", "ci@example.invalid")
	write := func(name string) {
		t.Helper()
		if err := os.WriteFile(name, []byte("fixture"), 0o600); err != nil {
			t.Fatal(err)
		}
		git("add", "--", name)
		git("commit", "-qm", "fixture")
	}
	write("base")
	base := git("rev-parse", "HEAD")
	git("checkout", "-qb", "feature")
	name := "space and\nnewline.go"
	write(name)
	feature := git("rev-parse", "HEAD")
	git("checkout", "-q", "--detach", base)
	write("base-only.go")
	advancedBase := git("rev-parse", "HEAD")
	git("checkout", "-q", "--detach", feature)
	changed, full, err := changes(advancedBase, false)
	if err != nil || full || !slices.Equal(changed, []string{name}) {
		t.Fatalf("merge-base diff: %q, full=%v, err=%v", changed, full, err)
	}

	// TASK-0627: main contained a change and reverted it, and the pull request
	// brings it again. The event names the main from before the revert; the
	// tested merge commit has the newer one as its first parent.
	git("checkout", "-q", "--detach", base)
	write("again.go")
	staleBase := git("rev-parse", "HEAD")
	git("rm", "-q", "again.go")
	git("commit", "-qm", "revert")
	git("checkout", "-q", "--detach", base)
	write("other.go")
	write("again.go")
	head := git("rev-parse", "HEAD")
	event := filepath.Join(t.TempDir(), "event.json")
	payload := `{"pull_request":{"draft":false,"base":{"sha":"` + staleBase + `"},"head":{"sha":"` + head + `"}}}`
	if err := os.WriteFile(event, []byte(payload), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GITHUB_EVENT_NAME", "pull_request")
	t.Setenv("GITHUB_EVENT_PATH", event)
	// A checkout of the head has no such parent and keeps the event's base.
	if changed, _, err := changes("", false); err != nil || !slices.Equal(changed, []string{"again.go", "other.go"}) {
		t.Fatalf("diff of the head: %q, %v", changed, err)
	}
	git("checkout", "-q", "--detach", staleBase)
	git("rm", "-q", "again.go")
	git("commit", "-qm", "revert")
	git("merge", "-q", "--no-edit", head)
	if changed, _, err := changes("", false); err != nil || !slices.Equal(changed, []string{"again.go", "other.go"}) {
		t.Fatalf("diff of the merge commit: %q, %v", changed, err)
	}

	// TASK-0629: the head itself is a merge commit after "Update branch". Its
	// first parent is the pull request before the update, so a checkout of the
	// head must not compare with it.
	git("checkout", "-q", "--detach", base)
	write("main.go")
	mainTip := git("rev-parse", "HEAD")
	git("checkout", "-q", "--detach", base)
	write("pull-request.go")
	git("merge", "-q", "--no-edit", mainTip)
	payload = `{"pull_request":{"draft":false,"base":{"sha":"` + mainTip + `"},"head":{"sha":"` + git("rev-parse", "HEAD") + `"}}}`
	if err := os.WriteFile(event, []byte(payload), 0o600); err != nil {
		t.Fatal(err)
	}
	if changed, _, err := changes("", false); err != nil || !slices.Equal(changed, []string{"pull-request.go"}) {
		t.Fatalf("diff of an updated head: %q, %v", changed, err)
	}
}

// Task: TASK-0351 AC-06
func TestDecodeGoList(t *testing.T) {
	if _, err := decodePackages(strings.NewReader(`{"ImportPath":"broken","Error":{"Err":"bad package"}}`)); err == nil {
		t.Fatal("go list error ignored")
	}
	if _, err := decodePackages(strings.NewReader(`{"ImportPath":`)); err == nil {
		t.Fatal("truncated go list ignored")
	}
	var data strings.Builder
	for _, p := range []Package{fixturePackage("first"), fixturePackage("second")} {
		if err := json.NewEncoder(&data).Encode(p); err != nil {
			t.Fatal(err)
		}
	}
	pkgs, err := decodePackages(strings.NewReader(data.String()))
	if err != nil || len(pkgs) != 2 {
		t.Fatalf("stream decode: %v, %v", pkgs, err)
	}
}

// Task: TASK-0626 AC-06
func TestHarnessRunsInTheNamedJobOnly(t *testing.T) {
	for _, tt := range []struct{ named, job, want string }{
		{"", "", ""},               // a developer machine
		{"", "e2e-eggs", ""},       // a workflow without the setting
		{"e2e", "e2e", ""},         // the named job
		{"e2e", "e2e-auth", "e2e"}, // another job of the same run
		{"none", "e2e-eggs", "none"},
	} {
		env := map[string]string{"HALVO_CI_HARNESS_JOB": tt.named, "GITHUB_JOB": tt.job}
		if got := harnessJob(func(key string) string { return env[key] }); got != tt.want {
			t.Errorf("named %q, in job %q: left to %q, want %q", tt.named, tt.job, got, tt.want)
		}
	}
	workflow := []byte("jobs:\n  e2e:\n    steps: []\n")
	for job, ok := range map[string]bool{"e2e": true, "none": true, "e2e-gone": false, "None": false} {
		if err := checkHarnessJob(job, workflow); (err == nil) != ok {
			t.Errorf("tests left to %q: got error %v, want accepted %v", job, err, ok)
		}
	}
}
