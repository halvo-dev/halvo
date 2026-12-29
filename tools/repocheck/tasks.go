package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/halvo/halvo/tools/internal/notes"
)

// securityCriticalPaths must match AGENTS.md §6 and .github/CODEOWNERS.
var securityCriticalPaths = []string{
	"internal/daemon/fs/**",
	"internal/daemon/sftp/**",
	"internal/daemon/archive/**",
	"internal/daemon/egg/template/**",
	"internal/panel/auth/**",
	"internal/panel/authz/**",
	"internal/shared/tokens/**",
	"internal/shared/safehttp/**",
	"internal/shared/clientip/**",
	"internal/shared/release/**",
	// Audit GA-01: the updaters running as root, the installer, and the
	// generator and generated tables that decide Authenticated per route
	// and the data-path scopes.
	"internal/daemon/selfupdate/**",
	"internal/panel/platform/updates/**",
	"deploy/install/**",
	"tools/gen/**",
	"gen/**",
	"contracts/**",
}

var (
	taskIDPattern   = regexp.MustCompile(`^TASK-[0-9]{4}$`)
	taskFilePattern = regexp.MustCompile(`^(TASK-[0-9]{4})-[a-z0-9-]+\.md$`)
	titlePattern    = regexp.MustCompile(`^(TASK-[0-9]{4}): \S`)
	validStatus     = map[string]bool{"draft": true, "ready": true, "in_progress": true, "review": true, "done": true, "canceled": true}
	requiredKeys    = []string{"id", "title", "status", "spec", "area", "allowed_paths", "forbidden_paths", "new_dependencies", "depends_on", "security_critical"}
)

// task is a parsed task file.
type task struct {
	ID               string
	File             string
	Status           string
	Spec             string
	AllowedPaths     []string
	ForbiddenPaths   []string
	NewDependencies  []string
	SecurityCritical bool
}

// loadTasks reads and validates every TASK-*.md file in dir.
func loadTasks(dir string) (map[string]task, []string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, nil, err
	}
	tasks := map[string]task{}
	var problems []string
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasPrefix(name, "TASK-") {
			continue
		}
		t, errs := loadTask(filepath.Join(dir, name))
		for _, msg := range errs {
			problems = append(problems, fmt.Sprintf("%s: %s", name, msg))
		}
		if len(errs) > 0 {
			continue
		}
		if other, dup := tasks[t.ID]; dup {
			problems = append(problems, fmt.Sprintf("%s: id %s already used by %s", name, t.ID, filepath.Base(other.File)))
			continue
		}
		tasks[t.ID] = t
	}
	sort.Strings(problems)
	return tasks, problems, nil
}

func loadTask(path string) (task, []string) {
	data, err := os.ReadFile(path) //nolint:gosec // path comes from listing the task directory
	if err != nil {
		return task{}, []string{err.Error()}
	}
	fm, err := parseFrontMatter(string(data))
	if err != nil {
		return task{}, []string{err.Error()}
	}
	var problems []string
	for _, k := range requiredKeys {
		if _, ok := fm[k]; !ok {
			problems = append(problems, fmt.Sprintf("missing key %q", k))
		}
	}
	t := task{
		ID:              fm.str("id"),
		File:            path,
		Status:          fm.str("status"),
		Spec:            fm.str("spec"),
		AllowedPaths:    fm.list("allowed_paths"),
		ForbiddenPaths:  fm.list("forbidden_paths"),
		NewDependencies: fm.list("new_dependencies"),
	}
	m := taskFilePattern.FindStringSubmatch(filepath.Base(path))
	switch {
	case m == nil:
		problems = append(problems, "file name must look like TASK-0000-short-name.md")
	case !taskIDPattern.MatchString(t.ID):
		problems = append(problems, fmt.Sprintf("id %q must look like TASK-0000", t.ID))
	case m[1] != t.ID:
		problems = append(problems, fmt.Sprintf("id %s does not match file name", t.ID))
	}
	if !validStatus[t.Status] {
		problems = append(problems, fmt.Sprintf("invalid status %q", t.Status))
	}
	if _, ok := fm["allowed_paths"]; ok && len(t.AllowedPaths) == 0 {
		problems = append(problems, "allowed_paths must not be empty")
	}
	switch fm.str("security_critical") {
	case "true":
		t.SecurityCritical = true
	case "false":
	default:
		problems = append(problems, "security_critical must be true or false")
	}
	return t, problems
}

// checkSpecFiles reports every task whose spec names a file that exists
// neither in the repository at root nor in its internal notes (TASK-0723). A
// spec that is no path ("none (post-v1)", "SPEC-0001") names no file.
func checkSpecFiles(root string, tasks map[string]task) []string {
	var problems []string
	for _, t := range tasks {
		if !strings.Contains(t.Spec, "/") && !strings.HasSuffix(t.Spec, ".md") {
			continue
		}
		if path, ok := notes.Resolve(root, t.Spec); ok {
			if info, err := os.Stat(filepath.Join(root, path)); err == nil && info.Mode().IsRegular() {
				continue
			}
		}
		problems = append(problems, fmt.Sprintf("%s: spec names a file that does not exist: %s", filepath.Base(t.File), t.Spec))
	}
	sort.Strings(problems)
	return problems
}

// taskIDFromTitle extracts the task ID from a PR title like "TASK-0042: Do X".
// ok is false if the title does not start with a task ID.
func taskIDFromTitle(title string) (id string, ok bool) {
	m := titlePattern.FindStringSubmatch(title)
	if m == nil {
		return "", false
	}
	return m[1], true
}

// checkScope returns one message per changed file that the task does not allow.
func checkScope(t task, changed []string) []string {
	var problems []string
	for _, f := range changed {
		switch {
		case matchAny(t.ForbiddenPaths, f):
			problems = append(problems, fmt.Sprintf("%s: listed in forbidden_paths of %s", f, t.ID))
		case !matchAny(t.AllowedPaths, f):
			problems = append(problems, fmt.Sprintf("%s: not covered by allowed_paths of %s", f, t.ID))
		case !t.SecurityCritical && matchAny(securityCriticalPaths, f):
			problems = append(problems, fmt.Sprintf("%s: security-critical path, but %s has security_critical: false", f, t.ID))
		}
	}
	return problems
}

// checkNewDependencies compares two versions of a Go module file (go.mod or
// tools/gen/toolchain.mod, named by file) and reports every new required
// module and every new replacement target that the task does not list in
// new_dependencies. Both versions are parsed by the go command itself
// (go mod edit -json), so every spelling Go accepts is understood; a file
// that does not parse is a problem (fail closed).
func checkNewDependencies(t task, file, oldGoMod, newGoMod string) []string {
	before, err := parseModFile(oldGoMod)
	if err != nil {
		return []string{fmt.Sprintf("%s: cannot parse the base version: %v", file, err)}
	}
	after, err := parseModFile(newGoMod)
	if err != nil {
		return []string{fmt.Sprintf("%s: cannot parse: %v", file, err)}
	}
	had := map[string]bool{}
	for _, r := range before.Require {
		had[r.Path] = true
	}
	hadReplace := map[modReplace]bool{}
	for _, r := range before.Replace {
		hadReplace[r] = true
	}
	var problems []string
	for _, r := range after.Require {
		if !had[r.Path] && !t.lists(r.Path) {
			problems = append(problems, fmt.Sprintf("%s: new dependency %s is not listed in new_dependencies of %s", file, r.Path, t.ID))
		}
	}
	for _, r := range after.Replace {
		switch {
		case hadReplace[r]:
		case r.New.Version == "":
			problems = append(problems, fmt.Sprintf("%s: replace %s => %s points to a local directory", file, r.Old.Path, r.New.Path))
		case !t.lists(r.New.Path):
			problems = append(problems, fmt.Sprintf("%s: replacement %s (for %s) is not listed in new_dependencies of %s", file, r.New.Path, r.Old.Path, t.ID))
		}
	}
	sort.Strings(problems)
	return problems
}

// lists reports whether new_dependencies names module mod.
func (t task) lists(mod string) bool {
	for _, d := range t.NewDependencies {
		if d == mod || strings.HasPrefix(d, mod+" ") {
			return true
		}
	}
	return false
}

type modVersion struct{ Path, Version string }

type modReplace struct{ Old, New modVersion }

// modFile is the part of `go mod edit -json` output the scope check needs.
type modFile struct {
	Require []modVersion
	Replace []modReplace
}

// parseModFile parses Go module file content with the go command.
func parseModFile(content string) (modFile, error) {
	dir, err := os.MkdirTemp("", "repocheck-mod-")
	if err != nil {
		return modFile{}, err
	}
	defer func() { _ = os.RemoveAll(dir) }()
	root, err := os.OpenRoot(dir)
	if err != nil {
		return modFile{}, err
	}
	defer func() { _ = root.Close() }()
	if err := root.WriteFile("go.mod", []byte(content), 0o600); err != nil {
		return modFile{}, err
	}
	path := filepath.Join(dir, "go.mod")
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "go", "mod", "edit", "-json", path) //nolint:gosec // path is our own temp file
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GOFLAGS=", "GOWORK=off")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return modFile{}, fmt.Errorf("%w: %s", err, strings.TrimSpace(stderr.String()))
	}
	var mf modFile
	if err := json.Unmarshal(out, &mf); err != nil {
		return modFile{}, err
	}
	return mf, nil
}
