package main

import (
	"regexp"
	"strings"
	"sync"
)

// This file is the one table that maps changed paths to CI jobs (TASK-0627
// AC-01). docs/dev/ci-selection.md explains it. Three sources decide:
//
//   - fullRunRules: these paths need every job.
//   - pathRules: a changed path needs the jobs of every rule that matches.
//   - the Go import graph (graph.go) with goJobs and outsideReads: a changed
//     Go input needs the jobs that test a package it can affect.
//
// A path that none of them knows needs every job.

// globs is a list of path patterns as in a workflow's path filter: "*"
// stops at a slash, "**" does not, "!" excludes and the last match decides.
type globs []string

var globCache sync.Map

func globExpression(glob string) *regexp.Regexp {
	if re, ok := globCache.Load(glob); ok {
		return re.(*regexp.Regexp) //nolint:forcetypeassert // only this function stores
	}
	expr := regexp.QuoteMeta(glob)
	expr = strings.ReplaceAll(expr, `\*\*/`, "(?:.*/)?")
	expr = strings.ReplaceAll(expr, `\*\*`, "(?s:.*)")
	expr = strings.ReplaceAll(expr, `\*`, "[^/]*")
	re := regexp.MustCompile("^" + expr + "$")
	globCache.Store(glob, re)
	return re
}

func (g globs) match(path string) bool {
	matched := false
	for _, pattern := range g {
		glob, exclude := strings.CutPrefix(pattern, "!")
		if matched == exclude && globExpression(glob).MatchString(path) {
			matched = !exclude
		}
	}
	return matched
}

type rule struct {
	Paths globs
	Jobs  []string
	Why   string
}

// fullRunRules select every job. TestFullRunCoversSecurityCriticalPaths
// compares the first entry with AGENTS.md §6.
var fullRunRules = []rule{
	{Why: "security-critical path (AGENTS.md §6)", Paths: globs{
		"internal/daemon/fs/**", "internal/daemon/sftp/**", "internal/daemon/archive/**",
		"internal/daemon/egg/template/**", "internal/panel/auth/**", "internal/panel/authz/**",
		"internal/shared/tokens/**", "internal/shared/safehttp/**", "internal/shared/clientip/**", "internal/shared/release/**",
		"internal/daemon/selfupdate/**", "internal/panel/platform/updates/**",
		"deploy/install/**", "tools/gen/**", "gen/**", "contracts/**",
	}},
	{Why: "database migration or generated store", Paths: globs{
		"**/migrations/**", "**/store/**", "**/sqlc.yaml",
	}},
	{Why: "generated code", Paths: globs{
		"web/api-client/**", "web/ws-types/**", "web/permissions/**", "**/*.gen.go",
	}},
	{Why: "package or installer", Paths: globs{"packaging/**"}},
	{Why: "CI, its plan or its evidence tools", Paths: globs{
		".github/**", "tools/ci/**", "tools/release/ci-plan.sh", "tools/accheck/**",
		"tools/attackcheck/**", "tools/internal/**", "Taskfile.yml", "taskfiles/**", ".golangci.yml",
	}},
	{Why: "dependency, lockfile or version pin", Paths: globs{
		"**/go.mod", "**/go.sum", "**/package.json", "**/pnpm-lock.yaml", "**/pnpm-workspace.yaml",
		"**/.npmrc", ".nvmrc", "tools/gen/toolchain.mod", "tools/binaries/**",
		"internal/shared/binaries/**", "test/perf/artifacts.lock",
	}},
}

// The end-to-end jobs share one set of inputs. They are planned together:
// the job e2e also runs the harness unit tests for the others.
var e2eJobs = []string{
	"e2e", "e2e-backups", "e2e-sched-db", "e2e-activity", "e2e-auth", "e2e-admin",
	"e2e-transfers", "e2e-network", "e2e-parity", "e2e-tiers",
}

func jobs(groups ...any) []string {
	var out []string
	for _, group := range groups {
		switch g := group.(type) {
		case string:
			out = append(out, g)
		case []string:
			out = append(out, g...)
		}
	}
	return out
}

// planJobs are the jobs of ci.yml and release-gates.yml that the plan
// starts or leaves out. go-lint is planned on every run.
var planJobs = jobs(
	"go-lint", "go-tests-1", "go-tests-2", "go-tests-3", "go-release", "go-attack",
	"restic-shared", "restic-panel", "restic-daemon-root", "dbhost", "daemon-root",
	"web", e2eJobs, "install-scripts", "rootless", "release-evidence",
	"release-gates", "a11y",
)

// alwaysJobs run for every change: go-lint holds the checks that read the
// whole repository (links, notes, licenses, generated code, workflows).
var alwaysJobs = []string{"go-lint"}

// pathRules map inputs outside the Go import graph. A path may match
// several rules and then needs the jobs of all of them. A rule without jobs
// says that `go lint` alone checks the path.
var pathRules = []rule{
	{globs{"web/app/**", "!web/app/docs/**", "!web/app/**/*.md", "!web/app/e2e/**", "!web/app/src/**/*.test.ts", "!web/app/src/**/*.test.tsx"},
		jobs("web", "a11y", e2eJobs), "the SPA: its checks, its browser suite (a11y) and the end-to-end tests"},
	{globs{"web/app/src/**/*.test.ts", "web/app/src/**/*.test.tsx"}, jobs("web"), "SPA unit tests"},
	{globs{"web/app/e2e/**"}, jobs("web", "a11y", "release-gates"), "mocked browser tests: linted by web checks, run by a11y, helpers used by the fixtures of release-gates"},
	{globs{"internal/panel/eggs/defaults/**"}, jobs("web"), "SPA tests read the default eggs"},
	{globs{"internal/panel/webui/apidocs/openapi.json"}, jobs("web", "a11y"), "the document of the SPA's API page"},
	{globs{"docs/operator/docker-daemon.md"}, jobs("web"), "an SPA test compares the commands of the update dialog with the page"},

	{globs{"test/e2e/**", "!test/e2e/**/*.md", "!test/e2e/a11y/**", "!test/e2e/**/*.test.ts"}, jobs(e2eJobs, "a11y"), "end-to-end specs and their harness"},
	{globs{"test/e2e/**/*.test.ts"}, jobs("e2e"), "harness unit tests"},
	{globs{"test/e2e/a11y/**"}, jobs("a11y", "release-gates"), "the config of the browser suite, and the fixtures of release-gates"},
	{globs{"test/images/**", "test/eggs/**"}, jobs(e2eJobs, "daemon-root"), "images and eggs of the end-to-end and Docker tests"},
	{globs{"deploy/demo/**", "deploy/dev/**"}, jobs(e2eJobs), "compositions that share the end-to-end build"},

	{globs{"test/install/**", "deploy/compose/**", "!**/*.md"}, jobs("install-scripts"), "shell scripts checked with the installer"},

	// Not the whole import graph of the daemon: four systems for a change of,
	// say, the SFTP server would cost much and find little. main runs them.
	{globs{"internal/daemon/platform/**", "internal/daemon/network/**", "internal/daemon/runtime/**", "internal/daemon/mounts/**", "internal/daemon/idmap/**", "!**/*_test.go", "!**/*.md", "internal/daemon/platform/rootless_*_test.go"},
		jobs("rootless"), "the daemon's side of a rootless Docker"},
	{globs{"test/install/**", "!**/*.md"}, jobs("rootless"), "sets up the rootless Docker"},

	{globs{"tools/release/**"}, jobs("go-release"), "the release tool, a module of its own"},
	{globs{"deploy/compose/**", "!**/*.md", "docs/operator/docker-daemon.md"}, jobs("go-release"), "Compose recipes and the guide that the release tool's tests compare and run"},
	{globs{"docs/release/**", "docs/licenses.md", "deploy/advisories/**", "test/e2e/playwright.config.ts", "test/e2e/a11y/playwright.config.ts"}, jobs("go-release"), "read by the release tool's tests"},
	{globs{"tools/licaudit/**", "tools/i18ncheck/**", "docs/licenses.md", "test/perf/bots/**"}, jobs("release-gates"), "license and text gates"},

	{globs{"**/*_test.go", "**/*.test.ts", "**/*.test.tsx", "**/*.spec.ts", "**/*.bats", "test/ac-*.yaml", "docs/architecture/**", "docs/security/**", "AGENTS.md"},
		jobs("release-evidence"), "tests and documents behind the release evidence"},

	{globs{"test/compat/sequences/*.json"}, jobs("e2e-admin"), "the call sequences that parity-v1-admin-integrations.spec.ts sends to a real panel and daemon"},
	{globs{"test/compat/**"}, nil, "recorded answers of other panels; the Go tests that read them are in outsideReads"},
	{globs{"test/perf/**", "test/upgrade/**"}, nil, "manual measurements; their Go tests follow the import graph"},
	{globs{"docs/**", "**/*.md", "LICENSE", "web/app/docs/**"}, nil, "documentation"},
	{globs{".editorconfig", ".gitignore", ".gitleaks.toml", ".halvo-public", "renovate.json", "scripts/split/**"}, nil, "repository settings"},
}

// harnessReads are files outside test/e2e that the harness unit tests read;
// they run in the job e2e only. TestHarnessReadsAreComplete finds new ones.
//
// Several of them also search all Go tests for the package of a fuzz target
// or a build tag. That is left to tools/attackcheck and tools/ci, whose Go
// tests run on every Go change, except for the files that hold the targets.
var harnessReads = globs{
	"README.md", ".gitignore", "deploy/demo/**", "deploy/dev/**",
	"docs/architecture/**", "docs/security/**", "docs/licenses.md",
	"internal/panel/doc.go", "internal/panel/servers/holds_test.go",
	"internal/panel/databases/engines_test.go", "**/*fuzz*_test.go",
	"test/ac-gaps.yaml", "test/install/fresh-vm.sh",
}

// goJob is a job that runs `testselect go`: it is needed when one of its
// packages is affected. TestGoJobsMatchTheWorkflow compares the patterns
// with ci.yml and Taskfile.yml.
type goJob struct {
	Job      string
	Patterns []string
}

var goJobs = []goJob{
	{"go-lint", []string{"./internal/panel/compat/datapath", "./internal/shared/safehttp", "./internal/panel/app", "./internal/panel/platform/updates/helper", "./internal/daemon/api", "./internal/daemon/platform"}},
	{"go-tests-1", []string{"./cmd/...", "./deploy/...", "./internal/daemon/...", "./internal/panel/auth/...", "./internal/shared/...", "./test/..."}},
	{"go-tests-2", []string{"./internal/panel/...", "!./internal/panel/auth/...", "!./internal/panel/httpapi/..."}},
	{"go-tests-3", []string{"./gen/...", "./tools/...", "./internal/panel/httpapi/..."}},
	{"restic-shared", []string{"./internal/shared/restic"}},
	{"restic-panel", []string{"./internal/panel/backups"}},
	{"restic-daemon-root", []string{"./internal/daemon/archive", "./internal/daemon/backup", "./internal/daemon/transfer"}},
	{"dbhost", []string{"./internal/panel/databases/...", "./internal/shared/acmecert/...", "./internal/panel/tlsacme/...", "./internal/daemon/platform/..."}},
	{"daemon-root", []string{"./internal/daemon/...", "./internal/shared/envfile/...", "./internal/panel/platform/updates/helper", "./internal/daemon/selfupdate"}},
}

// buildJobs build these packages and run the result: they are needed when
// non-test code of one of them, or of a package it imports, changes.
var buildJobs = []struct {
	Jobs     []string
	Packages []string
	Why      string
}{
	{e2eJobs, []string{"cmd/halvo", "cmd/halvod", "test/e2e/tools/**", "test/images/halvo-test-server", "tools/binaries"}, "builds of the end-to-end tests"},
	{jobs("go-release"), []string{"cmd/halvo", "cmd/halvod"}, "the reproducible build test"},
	{jobs("release-gates"), []string{"tools/licaudit", "tools/i18ncheck"}, "license and text gates"},
	{jobs("release-evidence"), []string{"tools/attackcheck"}, "release evidence"},
}

// outsideRead is a Go test that reads files outside its package directory
// (Reads) or builds a command (Builds, repository-relative directories). The
// import graph does not show either.
type outsideRead struct {
	Package string
	Reads   globs
	Builds  []string
	Why     string
	// NoFuzz: no fuzz target of the package reads these files, so they do not
	// start go-attack. Without it every change would, for 12 minutes.
	NoFuzz bool
}

var outsideReads = []outsideRead{
	{Package: "internal/panel/auth", Reads: globs{"**/*.go", "**/*.sql", "!**/*_test.go", "!web/**", "!docs/**"}, Why: "TestSessionWriters scans every Go and SQL file"},
	{Package: "internal/shared/release", Reads: globs{"**"}, Why: "searches every tracked file for minisign secret keys", NoFuzz: true},
	{Package: "internal/shared/safehttp", Reads: globs{"**/*.go", "!**/*_test.go", "!**/testdata/**"}, Why: "the test helper is imported by tests only"},
	{Package: "internal/panel/httpapi", Reads: globs{"internal/panel/**/*.go"}, Why: "scans the panel's handlers"},
	{Package: "internal/panel/admin", Reads: globs{"internal/panel/**/*.go"}, Why: "scans the panel's handlers"},
	{Package: "internal/panel/i18n", Reads: globs{"web/app/src/locales/**"}, Why: "compares the languages of the panel with those of the SPA"},
	{Package: "internal/panel/webui/apidocs/gen", Reads: globs{"contracts/openapi/panel.yaml", "contracts/access.yaml", "internal/panel/**/*.go", "!**/*_test.go", "internal/panel/webui/apidocs/openapi.json"}, Why: "builds the API page's document from the contract and the panel's handlers"},
	{Package: "internal/panel/activity", Reads: globs{"internal/**/*.go", "cmd/**/*.go"}, Why: "TestCatalogCoverage scans the tests of both programs"},
	{Package: "internal/daemon/platform", Reads: globs{"internal/daemon/**/*.go", "internal/shared/**/*.go", "cmd/halvod/**", "test/install/vps-purge.py"}, Why: "scans the daemon's sources and the shared packages it logs from, and compares its purge with the check of a real node"},
	{Package: "test/compat/record", Reads: globs{"test/compat/testdata/**"}, Why: "checks the recorded answers against the inventory", NoFuzz: true},
	{Package: "test/compat/redact", Reads: globs{"test/compat/testdata/**"}, Why: "searches the recorded answers for private values", NoFuzz: true},
	{Package: "test/compat/replay", Reads: globs{"test/compat/testdata/**", "test/compat/sequences/**", "test/compat/record/normalization.json"}, Why: "sends the recorded requests to a panel and compares the answers", NoFuzz: true},
	{Package: "internal/panel/compat/core", Reads: globs{"test/compat/testdata/**"}, Why: "compares the answers of the compatible API with the recorded ones", NoFuzz: true},
	{Package: "internal/panel/compat/application", Reads: globs{"test/compat/testdata/**", "test/compat/vectors/**"}, Why: "compares the answers of the compatible API with the recorded ones", NoFuzz: true},
	{Package: "internal/panel/compat/client", Reads: globs{"test/compat/testdata/**"}, Why: "compares the answers of the compatible API with the recorded ones", NoFuzz: true},
	{Package: "internal/panel/auth/http", Reads: globs{"web/app/src/assets/fonts/**"}, Why: "serves the shipped fonts"},
	{Package: "internal/panel/profile", Reads: globs{"web/app/src/assets/fonts/**"}, Why: "serves the shipped fonts"},
	{Package: "internal/panel/backups", Reads: globs{"internal/panel/eggs/importer/testdata/corpus/**"}, Why: "imports the egg corpus"},
	{Package: "internal/panel/eggs", Reads: globs{"internal/panel/eggs/importer/testdata/corpus/**"}, Why: "imports two eggs of the corpus"},
	{Package: "internal/panel/eggs/defaults", Reads: globs{"internal/panel/eggs/defaults/upstream/SOURCES.md"}, Why: "compares the page with the bundled eggs"},
	{Package: "internal/panel/eggs/export", Reads: globs{"internal/panel/eggs/importer/testdata/corpus/**"}, Why: "exports the egg corpus"},
	{Package: "internal/panel/eggs/importer", Reads: globs{"internal/panel/eggs/format/testdata/**", "web/app/src/features/eggs/egg-model.ts"}, Why: "shares the format's fixtures, and compares its limit with the one of the egg editor"},
	{Package: "internal/daemon/egg/configfile", Reads: globs{"internal/panel/eggs/format/testdata/**"}, Why: "shares the format's fixtures"},
	{Package: "internal/daemon/runtime/docker", Reads: globs{"test/images/**"}, Why: "builds the test images"},
	{Package: "internal/shared/recovery", Reads: globs{"docs/licenses.md"}, Why: "the word list's license entry"},
	{Package: "test/perf/harness", Reads: globs{"docs/licenses.md", "test/perf/**"}, Why: "the fixtures' license inventory"},
	{Package: "test/install/freshvm", Reads: globs{"test/install/**", "web/app/src/features/nodes/install-command.ts"}, Why: "runs the scripts and the install command of the SPA"},
	{Package: "test/upgrade", Reads: globs{"test/upgrade/**"}, Why: "runs the upgrade scripts"},

	{Package: "deploy/compose", Reads: globs{"deploy/compose/**", "packaging/image/**", "LICENSE"}, Builds: []string{"cmd/halvo"}, Why: "starts the Compose recipe with a built panel image"},
	{Package: "internal/panel/platform/updates/helper", Builds: []string{"cmd/halvo"}, Why: "installs a built panel"},
	{Package: "internal/daemon/selfupdate", Builds: []string{"cmd/halvod"}, Why: "installs a built daemon"},
	{Package: "internal/panel/backups/gatewayctl", Builds: []string{"cmd/halvo"}, Why: "runs a built gateway"},
	{Package: "internal/panel/paneltest", Builds: []string{"cmd/halvo", "cmd/halvod"}, Why: "lists the dependencies of both programs"},

	{Package: "tools/accheck", Reads: globs{"docs/release/**", "test/**"}, Why: "checks the evidence of the repository's own tests"},
	{Package: "tools/attackcheck", Reads: globs{"**/*.go", "test/e2e/**/*.ts", "web/app/**/*.test.ts", "web/app/**/*.test.tsx", "docs/architecture/**", "docs/security/**", "docs/release/**", "test/ac-*.yaml", "AGENTS.md"}, Why: "maps tests to threats and CI jobs"},
	{Package: "tools/ci", Reads: globs{"**/*.go", "test/e2e/**"}, Why: "finds build tags and lists the shards' packages"},
	{Package: "tools/ci/testselect", Reads: globs{"**/*.go", "test/e2e/**/*.ts", "web/app/**/*.ts", "web/app/**/*.tsx", "web/app/scripts/**", "AGENTS.md", "**/*.sh"}, Why: "checks this table against the tests, and the build tags against the scripts"},
	{Package: "tools/deps", Reads: globs{"renovate.json"}, Why: "checks the update policy"},
	{Package: "tools/docsref", Reads: globs{"docs/**", "internal/daemon/platform/config/config.go"}, Why: "checks the operator guide against the code"},
	{Package: "tools/eggcatalog", Reads: globs{"tools/release/**", "docs/release/**", "internal/panel/eggs/importer/testdata/corpus/**"}, Why: "checks the catalog's release steps"},
	{Package: "tools/gen", Reads: globs{"docs/architecture/threat-model.md", "docs/security/walkthrough/**", "deploy/dev/backups.compose.yaml"}, Why: "checks threats against the generated tables"},
	{Package: "tools/gen", Reads: globs{"test/compat/testdata/**", "test/compat/vectors/**"}, Why: "compares the contract of the compatible API with the recorded answers and the vectors", NoFuzz: true},
	{Package: "tools/i18ncheck", Reads: globs{"web/app/src/**", "internal/**", "cmd/**"}, Why: "checks the texts of the repository"},
	{Package: "tools/licaudit", Reads: globs{"docs/licenses.md", "docs/release/**", "tools/release/**"}, Why: "checks the license policy"},
	{Package: "tools/releasecheck", Reads: globs{"docs/**", "tools/release/**", "tools/repocheck/**", "test/upgrade/**"}, Why: "checks the release checklist"},
	{Package: "tools/repocheck", Reads: globs{"**"}, Why: "checks the whole tree"},
}

func matchPackages(patterns []string, dir string) bool {
	matched := false
	for _, pattern := range patterns {
		pattern, exclude := strings.CutPrefix(pattern, "!")
		base, subtree := strings.CutSuffix(strings.TrimPrefix(pattern, "./"), "/...")
		if pattern == "./..." || dir == base || subtree && strings.HasPrefix(dir, base+"/") {
			matched = !exclude
		}
	}
	return matched
}

func fullRunReason(path string) string {
	for _, r := range fullRunRules {
		if r.Paths.match(path) {
			return r.Why
		}
	}
	return ""
}
