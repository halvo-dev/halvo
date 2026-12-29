package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/halvo/halvo/tools/internal/notes"
)

const fixtureTask = `---
id: TASK-0042
title: X
status: ready
spec: SPEC-0001
area: foundation
allowed_paths:
  - docs/**
forbidden_paths: []
new_dependencies: []
depends_on: []
security_critical: false
---
`

// run executes the command in dir and returns the exit status and output.
func run(t *testing.T, dir, stdin string, args ...string) (int, string, string) {
	t.Helper()
	t.Chdir(dir)
	var stdout, stderr bytes.Buffer
	code := command(args, strings.NewReader(stdin), &stdout, &stderr)
	return code, stdout.String(), stderr.String()
}

// Task: TASK-0723 AC-01, AC-02
func TestTasksSpecFile(t *testing.T) {
	t.Setenv(notes.EnvDir, "")
	withSpec := func(id, spec string) string {
		return strings.NewReplacer("TASK-0042", id, "spec: SPEC-0001", "spec: "+spec).Replace(fixtureTask)
	}
	for _, base := range []string{"", notes.DefaultDir + "/"} {
		dir := t.TempDir()
		write(t, dir, base+"specs/SPEC-0001-x.md", "# X\n")
		write(t, dir, "docs/architecture/01-x.md", "# X\n")
		// A spec file of the notes, a document of the repository, and no file.
		write(t, dir, base+"tasks/TASK-0001-spec.md", withSpec("TASK-0001", "specs/SPEC-0001-x.md # comment"))
		write(t, dir, base+"tasks/TASK-0002-docs.md", withSpec("TASK-0002", "docs/architecture/01-x.md"))
		write(t, dir, base+"tasks/TASK-0003-none.md", withSpec("TASK-0003", "none (post-v1)"))
		write(t, dir, base+"tasks/TASK-0004-empty.md", withSpec("TASK-0004", ""))
		if code, out, errs := run(t, dir, "", "tasks"); code != 0 || out != "" || errs != "" {
			t.Fatalf("%q existing specs: exit %d %q %q", base, code, out, errs)
		}

		write(t, dir, base+"tasks/TASK-0005-gone.md", withSpec("TASK-0005", "specs/SPEC-0001-y.md"))
		write(t, dir, base+"tasks/TASK-0006-ending.md", withSpec("TASK-0006", "specs/SPEC-0001-x"))
		write(t, dir, base+"tasks/TASK-0007-folder.md", withSpec("TASK-0007", "specs/"))
		write(t, dir, base+"tasks/TASK-0008-name.md", withSpec("TASK-0008", "SPEC-0001-x.md"))
		code, _, errs := run(t, dir, "", "tasks")
		want := "TASK-0005-gone.md: spec names a file that does not exist: specs/SPEC-0001-y.md\n" +
			"TASK-0006-ending.md: spec names a file that does not exist: specs/SPEC-0001-x\n" +
			"TASK-0007-folder.md: spec names a file that does not exist: specs/\n" +
			"TASK-0008-name.md: spec names a file that does not exist: SPEC-0001-x.md\n" +
			"repocheck tasks: 4 problem(s)\n"
		if code != 1 || errs != want {
			t.Fatalf("%q missing specs: exit %d\n%s\nwant\n%s", base, code, errs, want)
		}
		// The scope of a pull request does not depend on the spec of any task.
		if code, _, errs := run(t, dir, "docs/a.md\n", "scope", "-title", "TASK-0001: X"); code != 0 {
			t.Fatalf("%q scope: exit %d %q", base, code, errs)
		}
	}
}

// Task: TASK-0324 AC-01
func TestTasksAndScopeInternalNotes(t *testing.T) {
	t.Setenv(notes.EnvDir, "")
	for _, base := range []string{"", notes.DefaultDir + "/"} {
		dir := t.TempDir()
		write(t, dir, base+"tasks/TASK-0042-x.md", fixtureTask)
		if code, out, errs := run(t, dir, "", "tasks"); code != 0 || out != "" {
			t.Fatalf("%q tasks: exit %d %q %q", base, code, out, errs)
		}
		if code, _, errs := run(t, dir, "docs/a.md\n", "scope", "-title", "TASK-0042: X"); code != 0 {
			t.Fatalf("%q scope: exit %d %q", base, code, errs)
		}
		code, _, errs := run(t, dir, "internal/x.go\n", "scope", "-title", "TASK-0042: X")
		if code != 1 || !strings.Contains(errs, "internal/x.go: not covered by allowed_paths") {
			t.Fatalf("%q scope outside: exit %d %q", base, code, errs)
		}
		// A broken task file is still reported from the internal notes.
		write(t, dir, base+"tasks/TASK-0043-y.md", "---\nid: TASK-0043\n---\n")
		if code, _, errs := run(t, dir, "", "tasks"); code != 1 || !strings.Contains(errs, "TASK-0043-y.md: missing key") {
			t.Fatalf("%q broken task: exit %d %q", base, code, errs)
		}
	}
}

// Only the public export (marker .halvo-public) skips without the notes.
//
// Task: TASK-0324 AC-01
// Task: TASK-0335 AC-01
func TestTasksAndScopePublicMode(t *testing.T) {
	t.Setenv(notes.EnvDir, "")
	dir := t.TempDir()
	write(t, dir, notes.PublicMarker, "")
	for _, sub := range []string{"tasks", "scope"} {
		code, out, errs := run(t, dir, "internal/x.go\n", sub, "-title", "TASK-0042: X")
		if code != 0 || out != "internal notes not present: repocheck "+sub+" skipped\n" || errs != "" {
			t.Fatalf("%s: exit %d %q %q", sub, code, out, errs)
		}
	}
}

// The S-16 group D review's case: a scratch tree (or a pull request) without
// the task directory made tasks and scope exit 0. Without the public marker
// both fail now, the scope check even for a change to an S-16 path.
//
// Task: TASK-0335 AC-01
func TestTasksAndScopeFailClosed(t *testing.T) {
	t.Setenv(notes.EnvDir, "")
	dir := t.TempDir()
	write(t, dir, "tasks/TASK-0042-x.md", fixtureTask)
	if code, _, errs := run(t, dir, "", "tasks"); code != 0 {
		t.Fatalf("with tasks/: exit %d %q", code, errs)
	}
	if err := os.RemoveAll(filepath.Join(dir, "tasks")); err != nil {
		t.Fatal(err)
	}
	for _, sub := range []string{"tasks", "scope"} {
		code, out, errs := run(t, dir, "internal/panel/auth/x.go\n", sub, "-title", "TASK-0042: X")
		if code != 1 || out != "" || !strings.Contains(errs, "no .halvo-public): repocheck "+sub+" cannot run") {
			t.Fatalf("%s without tasks/: exit %d %q %q", sub, code, out, errs)
		}
	}
	// Adding the marker in the same pull request does not help: scope
	// refuses a change to the marker itself, with or without the notes.
	write(t, dir, notes.PublicMarker, "")
	code, _, errs := run(t, dir, ".halvo-public\ninternal/x.go\n", "scope", "-title", "TASK-0042: X")
	if code != 1 || !strings.Contains(errs, ".halvo-public: a pull request must not add, change or delete the public-export marker") {
		t.Fatalf("marker added without notes: exit %d %q", code, errs)
	}
	write(t, dir, "tasks/TASK-0042-x.md", fixtureTask)
	code, _, errs = run(t, dir, ".halvo-public\ndocs/a.md\n", "scope", "-title", "TASK-0042: X")
	if code != 1 || !strings.Contains(errs, ".halvo-public: a pull request must not add") {
		t.Fatalf("marker added with notes: exit %d %q", code, errs)
	}
	if err := os.Remove(filepath.Join(dir, notes.PublicMarker)); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(filepath.Join(dir, "tasks")); err != nil {
		t.Fatal(err)
	}
	// A configured internal-notes directory that does not exist is no excuse.
	t.Setenv(notes.EnvDir, filepath.Join(dir, "missing-notes"))
	if code, _, _ := run(t, dir, "", "tasks"); code != 1 {
		t.Fatalf("missing HALVO_INTERNAL_DIR: exit %d", code)
	}
}

// The marker in the private repository (task files at the root) is itself a
// problem: it would turn a later deletion of the task directory into a skip.
//
// Task: TASK-0335 AC-01
func TestPublicMarkerRefusedInPrivateRepo(t *testing.T) {
	t.Setenv(notes.EnvDir, "")
	dir := t.TempDir()
	write(t, dir, "tasks/TASK-0042-x.md", fixtureTask)
	write(t, dir, notes.PublicMarker, "")
	code, _, errs := run(t, dir, "", "tasks")
	if code != 1 || !strings.Contains(errs, ".halvo-public: the public-export marker must not be in the private repository") {
		t.Fatalf("marker in private repo: exit %d %q", code, errs)
	}
	// The public export with the notes cloned into internal-notes/ is fine.
	pub := t.TempDir()
	write(t, pub, notes.DefaultDir+"/tasks/TASK-0042-x.md", fixtureTask)
	write(t, pub, notes.PublicMarker, "")
	if code, out, errs := run(t, pub, "", "tasks"); code != 0 || out != "" {
		t.Fatalf("public export with notes: exit %d %q %q", code, out, errs)
	}
}

const fixturePrivate = `# comment
CLAUDE.md
AGENTS.md
tasks/
specs/
docs/analyses/
docs/release/evidence/
docs/release/jonas-release-checklist.md
scripts/split/internal-hosts.txt
`

func publicFixture(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	write(t, dir, "scripts/split/private-paths.txt", fixturePrivate)
	write(t, dir, "scripts/split/public/AGENTS.md", "# AGENTS.md\n")
	for p, c := range files {
		write(t, dir, p, c)
	}
	return dir
}

// Task: TASK-0324 AC-04
func TestPublicCheck(t *testing.T) {
	t.Setenv(notes.EnvDir, "")
	dir := publicFixture(t, map[string]string{
		"scripts/split/internal-hosts.txt": "# hosts\n198.51.100.7\nvm.example.internal\nmd:test-vm\n",
		"specs/SPEC-0001-x.md":             "private\n",
		"tasks/TASK-0001-x.md":             "private, may name 198.51.100.7\n",
		"docs/release/evidence/go/a.md":    "private\n",
		"docs/ok.md": "See [AGENTS.md](../AGENTS.md), [the guide](operator/x.md), SPEC-0001 D2 and TASK-0001.\n" +
			"The prose word tasks/authority stays.\n" +
			"An ordinary halvo-test-server image.\n",
		"docs/operator/x.md":             "# x\n",
		"test/e2e/README.md":             "`specs/m1-flow.spec.ts` runs first.\n",
		"test/e2e/specs/m1-flow.spec.ts": "// see specs/m1-flow.spec.ts\n",
		"internal/p/p.go":                "package p\n\n// The user agent test-vm/1 is fine in code.\nvar ua = \"test-vm/1\"\n\n// Reads \"specs\" only as a word.\nvar s = \"specs/SPEC-0001-x.md\" // a functional string, not a comment\n",
		"docs/bad.md": "[spec](../specs/SPEC-0001-x.md)\n" +
			"Results in `tasks/TASK-0001-x.md`.\n" +
			"Under docs/release/evidence/<kind>/.\n" +
			"Run it on test-vm under the lock.\n" +
			"[checklist]: release/../release/jonas-release-checklist.md\n" +
			"[ok anchor](#x) [web](https://example.com/specs/a.md)\n",
		"internal/p/q.go":  "package p\n\n// See tasks/TASK-0001-x.md for the decision.\nvar _ = 1 // host vm.example.internal\n",
		"test/p_test.ts":   "const re = /198\\.51\\.100\\.7/; // escaped\n",
		"docs/binary.bin":  "\x00specs/SPEC-0001-x.md",
		"docs/CLAUDE-x.md": "See CLAUDE.md for the agent file.\n",
		"tools/x/testdata/docs/release/evidence/a.md": "fixture: docs/release/evidence/ and tasks/TASK-0001-x.md\n",
	})
	code, _, errs := run(t, dir, "", "public")
	if code != 1 {
		t.Fatalf("exit %d, want 1\n%s", code, errs)
	}
	want := []string{
		"docs/CLAUDE-x.md:1: reference to private path CLAUDE.md (CLAUDE.md)",
		"docs/bad.md:1: link to private path ../specs/SPEC-0001-x.md (specs/)",
		"docs/bad.md:2: reference to private path tasks/TASK-0001-x.md (tasks/)",
		"docs/bad.md:3: reference to private path docs/release/evidence/ (docs/release/evidence/)",
		`docs/bad.md:4: internal host or path "test-vm" in a public file`,
		"docs/bad.md:5: link to private path release/../release/jonas-release-checklist.md (docs/release/jonas-release-checklist.md)",
		"internal/p/q.go:3: reference to private path tasks/TASK-0001-x.md (tasks/)",
		`internal/p/q.go:4: internal host or path "vm.example.internal" in a public file`,
		`test/p_test.ts:1: internal host or path "198.51.100.7" in a public file`,
		"repocheck public: 9 problem(s)",
	}
	got := strings.Split(strings.TrimSpace(errs), "\n")
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("problems:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// No file sends anyone to the repository under the owner of the module path;
// the module path itself passes. The addresses are put together here, so this
// file passes its own check.
//
// Task: TASK-0707 AC-01
func TestPublicCheckRepositoryOwner(t *testing.T) {
	const gh, module = "github.com", "github.com" + "/halvo/halvo"
	refused := map[string]string{
		"link":              `const URL = "https://` + module + `";`,
		"page":              `href="https://` + module + `/blob/main/docs/operator/nodes.md#x"`,
		"www, http":         "see http://www." + module + "/issues",
		"owner page":        "[us](https://" + gh + "/halvo)",
		"other repository":  "https://" + gh + "/halvo/website",
		"clone address":     "git clone git@" + gh + ":halvo/halvo.git",
		"ssh address":       "ssh://git@" + module + ".git",
		"raw file":          "curl raw.githubusercontent.com" + "/halvo/halvo/main/install.sh",
		"API":               "https://api." + gh + "/repos/halvo/halvo/releases",
		"page, no scheme":   "open " + module + "/issues in the browser",
		"user agent, URL":   `curl -H "User-Agent: halvo-egg (https://` + module + `)"`,
		"user agent, plain": `curl -H "User-Agent: halvo-egg (` + module + `)"`,
	}
	files, want := map[string]string{}, 0
	for name, line := range refused {
		for _, file := range []string{"docs/" + name + ".md", "web/" + name + ".ts", "internal/x/testdata/eggs/" + name + ".json"} {
			files[file] = "ok\n" + line + "\n"
			want++
		}
	}
	t.Setenv(notes.EnvDir, "")
	code, _, errs := run(t, publicFixture(t, files), "", "public")
	if code != 1 || strings.Count(errs, "is not the repository") != want {
		t.Errorf("exit %d, want %d problems\n%s", code, want, errs)
	}
	for file := range files {
		if !strings.Contains(errs, file+":2: ") {
			t.Errorf("%s: %q passes", file, files[file])
		}
	}
	passes := []string{
		"module " + module,
		`import "` + module + `/internal/panel/eggs"`,
		`path: ` + module + `/gen/errors`,
		`option go_package = "` + module + `/gen/proto/halvo/daemon/v1;daemonv1";`,
		"-X " + module + "/internal/shared/version.Version=v1",
		"https://" + gh + "/halvo-dev/halvo/issues",
		"https://" + gh + "/halvo-dev",
		`"User-Agent: halvo-egg (https://` + gh + `/halvo-dev/halvo)"`,
		"https://api." + gh + "/repos/owner/halvo/releases",
	}
	dir := publicFixture(t, map[string]string{"docs/a.md": strings.Join(passes, "\n") + "\n"})
	if code, _, errs := run(t, dir, "", "public"); code != 0 {
		t.Errorf("exit %d\n%s", code, errs)
	}
}

// Without the private host list (the public tree) the host check is skipped
// with one line; links are still checked against private-paths.txt.
//
// Task: TASK-0324 AC-04
func TestPublicCheckWithoutHostList(t *testing.T) {
	t.Setenv(notes.EnvDir, "")
	dir := publicFixture(t, map[string]string{"docs/ok.md": "Plain text, 198.51.100.7.\n"})
	code, out, errs := run(t, dir, "", "public")
	if code != 0 || out != "internal notes not present: repocheck public host check skipped\n" {
		t.Fatalf("exit %d %q %q", code, out, errs)
	}
	write(t, dir, "docs/bad.md", "[a](../specs/SPEC-0009-x.md)\n")
	if code, _, errs := run(t, dir, "", "public"); code != 1 || !strings.Contains(errs, "docs/bad.md:1: link to private path") {
		t.Fatalf("exit %d %q", code, errs)
	}
	// The host list under internal-notes is used.
	write(t, dir, notes.DefaultDir+"/scripts/split/internal-hosts.txt", "198.51.100.7\n")
	if code, _, errs := run(t, dir, "", "public"); code != 1 || !strings.Contains(errs, `docs/ok.md:1: internal host or path "198.51.100.7"`) {
		t.Fatalf("exit %d %q", code, errs)
	}
}

// The export verification must not skip the host check: with
// -require-hosts a missing host list is an error, and the list from a notes
// directory outside the tree is used.
//
// Task: TASK-0324 AC-04
func TestPublicCheckRequireHosts(t *testing.T) {
	t.Setenv(notes.EnvDir, "")
	dir := publicFixture(t, map[string]string{"docs/ok.md": "Deploy to vm.example.internal.\n"})
	if code, out, errs := run(t, dir, "", "public", "-require-hosts"); code != 2 || out != "" || !strings.Contains(errs, "-require-hosts: scripts/split/internal-hosts.txt not found") {
		t.Fatalf("missing list: exit %d %q %q", code, out, errs)
	}
	notesDir := t.TempDir()
	write(t, notesDir, "scripts/split/internal-hosts.txt", "vm.example.internal\n")
	t.Setenv(notes.EnvDir, notesDir)
	if code, _, errs := run(t, dir, "", "public", "-require-hosts"); code != 1 || !strings.Contains(errs, `docs/ok.md:1: internal host or path "vm.example.internal"`) {
		t.Fatalf("planted host: exit %d %q", code, errs)
	}
}

// The repository itself is clean (AC-04).
//
// Task: TASK-0324 AC-04
func TestRepositoryPublicFiles(t *testing.T) {
	if code, out, errs := run(t, "../..", "", "public"); code != 0 {
		t.Fatalf("exit %d\n%s%s", code, out, errs)
	}
}
