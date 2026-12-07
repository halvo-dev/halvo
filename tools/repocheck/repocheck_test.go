package main

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestMatchGlob(t *testing.T) {
	cases := []struct {
		pattern, path string
		want          bool
	}{
		{"internal/daemon/server/**", "internal/daemon/server/power.go", true},
		{"internal/daemon/server/**", "internal/daemon/server/sub/x.go", true},
		{"internal/daemon/server/**", "internal/daemon/server", true},
		{"internal/daemon/server/**", "internal/daemon/servers/x.go", false},
		{"**/*.md", "docs/a/b.md", true},
		{"**/*.md", "README.md", true},
		{"contracts/*.yaml", "contracts/errors.yaml", true},
		{"contracts/*.yaml", "contracts/openapi/x.yaml", false},
		{"go.mod", "go.mod", true},
		{"go.mod", "x/go.mod", false},
	}
	for _, c := range cases {
		if got := matchGlob(c.pattern, c.path); got != c.want {
			t.Errorf("matchGlob(%q, %q) = %v, want %v", c.pattern, c.path, got, c.want)
		}
	}
}

func TestParseFrontMatter(t *testing.T) {
	in := "---\nid: TASK-0001\ntitle: \"Build: skeleton\"   # comment\nparity: []\nthreats: [T-D01, T-C03]\nallowed_paths:\n  - cmd/**\n  - \"go.mod\"\nsecurity_critical: false\n---\n# Body\n"
	fm, err := parseFrontMatter(in)
	if err != nil {
		t.Fatal(err)
	}
	if got := fm.str("title"); got != "Build: skeleton" {
		t.Errorf("title = %q", got)
	}
	if got := fm.list("threats"); !reflect.DeepEqual(got, []string{"T-D01", "T-C03"}) {
		t.Errorf("threats = %v", got)
	}
	if got := fm.list("parity"); len(got) != 0 || got == nil {
		t.Errorf("parity = %#v, want empty non-nil list", got)
	}
	if got := fm.list("allowed_paths"); !reflect.DeepEqual(got, []string{"cmd/**", "go.mod"}) {
		t.Errorf("allowed_paths = %v", got)
	}
}

func TestParseFrontMatterErrors(t *testing.T) {
	for _, in := range []string{
		"no front matter",
		"---\nid: x\n",
		"---\n  - orphan\n---\n",
		"---\nid: a\nid: b\n---\n",
		"---\nthreats: [a, b\n---\n",
	} {
		if _, err := parseFrontMatter(in); err == nil {
			t.Errorf("parseFrontMatter(%q): expected error", in)
		}
	}
}

func TestViolation(t *testing.T) {
	const m = "github.com/halvo/halvo"
	cases := []struct {
		file, imp string
		bad       bool
	}{
		{"internal/panel/server/x.go", m + "/internal/daemon/fs", true},
		{"internal/panel/server/x.go", m + "/internal/shared/version", false},
		{"internal/daemon/fs/x.go", m + "/internal/panel", true},
		{"internal/shared/tokens/x.go", m + "/internal/panel/authz", true},
		{"gen/proto/x.go", m + "/internal/shared/version", true},
		{"cmd/halvod/main.go", m + "/internal/panel/http", true},
		{"cmd/halvo/main.go", m + "/internal/panel/http", false},
		{"internal/panel/x.go", "github.com/other/internal/daemon", false},
		{"internal/paneling/x.go", m + "/internal/daemon", false},
	}
	for _, c := range cases {
		if got := violation(c.file, c.imp, m) != ""; got != c.bad {
			t.Errorf("violation(%q, %q) = %v, want %v", c.file, c.imp, got, c.bad)
		}
	}
}

func TestCheckImportsOnTree(t *testing.T) {
	root := t.TempDir()
	write(t, root, "internal/panel/a.go", "package panel\nimport _ \"github.com/halvo/halvo/internal/daemon\"\n")
	write(t, root, "internal/daemon/b.go", "package daemon\nimport _ \"fmt\"\n")
	problems, err := checkImports(root, "github.com/halvo/halvo")
	if err != nil {
		t.Fatal(err)
	}
	if len(problems) != 1 || !strings.Contains(problems[0], "internal/panel must not import") {
		t.Fatalf("problems = %v", problems)
	}
}

func TestLoadTasksAndScope(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "TASK-0042-server-power.md", `---
id: TASK-0042
title: Server power
status: ready
spec: specs/SPEC-0007-server-power.md
area: daemon/server
allowed_paths:
  - internal/daemon/server/**
  - go.mod
forbidden_paths: [contracts/**, gen/**]
new_dependencies: ["github.com/foo/bar v1.2.3 (MIT)"]
depends_on: []
security_critical: false
---
`)
	write(t, dir, "TASK-0043-bad.md", "---\nid: TASK-0099\nstatus: weird\n---\n")
	write(t, dir, "README.md", "not a task")
	tasks, problems, err := loadTasks(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := tasks["TASK-0042"]; !ok || len(tasks) != 1 {
		t.Fatalf("tasks = %v", tasks)
	}
	joined := strings.Join(problems, "\n")
	for _, want := range []string{"does not match file name", "invalid status", `missing key "allowed_paths"`} {
		if !strings.Contains(joined, want) {
			t.Errorf("problems missing %q:\n%s", want, joined)
		}
	}

	tk := tasks["TASK-0042"]
	got := checkScope(tk, []string{
		"internal/daemon/server/power.go",
		"internal/panel/x.go",
		"contracts/openapi/panel.yaml",
		"go.mod",
	})
	if len(got) != 2 ||
		!strings.Contains(got[0], "internal/panel/x.go: not covered") ||
		!strings.Contains(got[1], "contracts/openapi/panel.yaml: listed in forbidden_paths") {
		t.Fatalf("checkScope = %v", got)
	}
}

func TestScopeSecurityCritical(t *testing.T) {
	tk := task{ID: "TASK-0001", AllowedPaths: []string{"internal/**"}}
	got := checkScope(tk, []string{"internal/daemon/fs/root.go"})
	if len(got) != 1 || !strings.Contains(got[0], "security-critical") {
		t.Fatalf("checkScope = %v", got)
	}
	tk.SecurityCritical = true
	if got := checkScope(tk, []string{"internal/daemon/fs/root.go"}); len(got) != 0 {
		t.Fatalf("checkScope with security_critical = %v", got)
	}
}

func TestCheckNewDependencies(t *testing.T) {
	oldMod := "module m\n\nrequire github.com/a/a v1.0.0\n"
	newMod := "module m\n\nrequire (\n\tgithub.com/a/a v1.1.0\n\tgithub.com/foo/bar v1.2.3\n\tgithub.com/evil/x v0.1.0 // indirect\n)\n"
	tk := task{ID: "TASK-0042", NewDependencies: []string{"github.com/foo/bar v1.2.3 (MIT)"}}
	got := checkNewDependencies(tk, "go.mod", oldMod, newMod)
	if len(got) != 1 || !strings.Contains(got[0], "github.com/evil/x") || !strings.HasPrefix(got[0], "go.mod: ") {
		t.Fatalf("checkNewDependencies = %v", got)
	}
}

func TestTaskIDFromTitle(t *testing.T) {
	if id, ok := taskIDFromTitle("TASK-0042: Server power"); !ok || id != "TASK-0042" {
		t.Fatalf("got %q, %v", id, ok)
	}
	for _, bad := range []string{"Server power", "TASK-42: x", "task-0042: x", "TASK-0042 x"} {
		if _, ok := taskIDFromTitle(bad); ok {
			t.Errorf("taskIDFromTitle(%q): expected error", bad)
		}
	}
}

func write(t *testing.T, root, rel, content string) {
	t.Helper()
	p := filepath.Join(root, rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

// AC: SPEC-0001 AC-03
func TestCheckSecretsFixtures(t *testing.T) {
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	good, err := checkSecrets(root, []string{"./tools/repocheck/testdata/logfields/good"})
	if err != nil {
		t.Fatal(err)
	}
	if len(good) != 0 {
		t.Fatalf("good fixture reported:\n%s", strings.Join(good, "\n"))
	}

	bad, err := checkSecrets(root, []string{"./tools/repocheck/testdata/logfields/bad"})
	if err != nil {
		t.Fatal(err)
	}
	src, err := os.ReadFile("testdata/logfields/bad/bad.go")
	if err != nil {
		t.Fatal(err)
	}
	want := map[int]bool{}
	for i, line := range strings.Split(string(src), "\n") {
		if strings.HasSuffix(strings.TrimSpace(line), "// want") {
			want[i+1] = true
		}
	}
	got := map[int]int{}
	for _, p := range bad {
		var line int
		if _, err := fmt.Sscanf(p[strings.Index(p, "bad.go:")+len("bad.go:"):], "%d", &line); err != nil {
			t.Fatalf("cannot parse %q", p)
		}
		got[line]++
		if !strings.Contains(p, "S-13") {
			t.Errorf("problem without rule reference: %s", p)
		}
	}
	for line := range want {
		if got[line] != 1 {
			t.Errorf("bad.go:%d: %d problems, want 1", line, got[line])
		}
	}
	for line, n := range got {
		if !want[line] {
			t.Errorf("bad.go:%d: %d unexpected problems", line, n)
		}
	}
	if len(want) < 36 {
		t.Fatalf("fixture has only %d cases", len(want))
	}
}

func TestCheckSecretsRepository(t *testing.T) {
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	problems, err := checkSecrets(root, []string{"./..."})
	if err != nil {
		t.Fatal(err)
	}
	if len(problems) != 0 {
		t.Fatalf("repository has S-13 problems:\n%s", strings.Join(problems, "\n"))
	}
}

// AC: SPEC-0001 AC-04
func TestScopeToolchainMod(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "tasks/TASK-0042-x.md", `---
id: TASK-0042
title: X
status: ready
spec: specs/SPEC-0001-x.md
area: foundation
allowed_paths:
  - tools/gen/toolchain.mod
  - go.mod
forbidden_paths: []
new_dependencies:
  - github.com/listed/tool v1.0.0 (MIT)
depends_on: []
security_critical: true # tools/gen is S-16 (audit GA-01)
---
`)
	base := "module m\n\nrequire (\n\tgithub.com/a/a v1.0.0 // indirect\n)\n"
	write(t, dir, "tools/gen/toolchain.mod", "module m\n\nrequire (\n\tgithub.com/a/a v1.1.0 // indirect\n\tgithub.com/listed/tool v1.0.0 // indirect\n\tgithub.com/sneaky/tool v0.1.0 // indirect\n)\n\ntool github.com/listed/tool\n")
	write(t, dir, "go.mod", base)
	write(t, dir, "base-toolchain.mod", base)
	write(t, dir, "base-go.mod", base)

	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.Chdir(wd) }()

	changed := strings.NewReader("tools/gen/toolchain.mod\n")
	got, err := runScope("tasks", []string{"-title", "TASK-0042: X", "-base-gomod", "base-go.mod", "-base-toolchain-mod", "base-toolchain.mod"}, changed)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || !strings.Contains(got[0], "tools/gen/toolchain.mod: new dependency github.com/sneaky/tool") {
		t.Fatalf("scope = %v", got)
	}

	// Without the flag the toolchain file is not diffed (existing behavior).
	got, err = runScope("tasks", []string{"-title", "TASK-0042: X", "-base-gomod", "base-go.mod"}, strings.NewReader("tools/gen/toolchain.mod\n"))
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 0 {
		t.Fatalf("scope without -base-toolchain-mod = %v", got)
	}

	// A new go.mod module is still reported, with the file name.
	write(t, dir, "go.mod", "module m\n\nrequire github.com/evil/x v0.1.0\n")
	got, err = runScope("tasks", []string{"-title", "TASK-0042: X", "-base-gomod", "base-go.mod", "-base-toolchain-mod", "base-toolchain.mod"}, strings.NewReader("go.mod\n"))
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || !strings.HasPrefix(got[0], "go.mod: new dependency github.com/evil/x") {
		t.Fatalf("scope = %v", got)
	}
}
