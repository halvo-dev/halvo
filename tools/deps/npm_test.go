package deps

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"go.yaml.in/yaml/v4"
)

// SPEC-0003 § Setup (S13), TASK-0021 AC-4: the eight direct CodeMirror
// packages of @halvo/app and their complete transitive closure, every one
// released on or before 2026-11-09 (ADR-0039 cooldown).
var (
	codeMirrorDirect = map[string]string{
		"@codemirror/state": "6.7.6", "@codemirror/view": "6.43.15", "@codemirror/commands": "6.11.1",
		"@codemirror/language": "6.13.1", "@codemirror/search": "6.7.2", "@codemirror/lang-json": "6.0.2",
		"@codemirror/lang-yaml": "6.1.3", "@codemirror/legacy-modes": "6.5.5",
	}
	codeMirrorTransitive = map[string]string{
		"@codemirror/autocomplete": "6.20.4", "@codemirror/streamparser": "6.0.0", "@lezer/common": "1.5.5",
		"@lezer/highlight": "1.2.5", "@lezer/lr": "1.4.12", "@lezer/json": "1.0.3", "@lezer/yaml": "1.0.4",
		"@marijn/find-cluster-break": "1.0.4", "crelt": "1.0.7", "style-mod": "4.1.4", "w3c-keyname": "2.2.8",
	}
	wantOverrides = map[string]string{"@lezer/common": "1.5.5", "style-mod": "4.1.4"}
	// An exclusion is one exact package version: no range, wildcard, tag or
	// alternative, so the grandfather list cannot become a bypass.
	exactPackageVersion = regexp.MustCompile(`^(@[a-z0-9][a-z0-9._-]*/)?[a-z0-9][a-z0-9._-]*@(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(-[0-9A-Za-z.-]+)?$`)
)

func closure() map[string]string {
	all := maps.Clone(codeMirrorDirect)
	maps.Copy(all, codeMirrorTransitive)
	return all
}

type workspace struct {
	MinimumReleaseAge        int               `yaml:"minimumReleaseAge"`
	MinimumReleaseAgeExclude []string          `yaml:"minimumReleaseAgeExclude"`
	Overrides                map[string]string `yaml:"overrides"`
}

type lockDocument struct {
	Overrides map[string]string `yaml:"overrides"`
	Importers map[string]struct {
		Dependencies map[string]struct {
			Specifier string `yaml:"specifier"`
			Version   string `yaml:"version"`
		} `yaml:"dependencies"`
	} `yaml:"importers"`
	Packages  map[string]yaml.Node `yaml:"packages"`
	Snapshots map[string]struct {
		Dependencies         map[string]string `yaml:"dependencies"`
		OptionalDependencies map[string]string `yaml:"optionalDependencies"`
	} `yaml:"snapshots"`
}

func readYAML(t *testing.T, name string, out any, opts ...yaml.Option) {
	t.Helper()
	data, err := os.ReadFile("../../" + name) //nolint:gosec // fixed repository paths
	if err != nil {
		t.Fatal(err)
	}
	if err := yaml.Load(data, out, opts...); err != nil {
		t.Fatalf("%s: %v", name, err)
	}
}

func lockfile(t *testing.T) []lockDocument {
	t.Helper()
	var docs []lockDocument
	readYAML(t, "pnpm-lock.yaml", &docs, yaml.WithAllDocuments())
	if len(docs) == 0 {
		t.Fatal("pnpm-lock.yaml has no documents")
	}
	return docs
}

// splitKey splits "name@version(peer…)" into name and bare version.
func splitKey(key string) (string, string) {
	if i := strings.IndexByte(key, '('); i >= 0 {
		key = key[:i]
	}
	i := strings.LastIndexByte(key, '@')
	if i <= 0 {
		return key, ""
	}
	return key[:i], key[i+1:]
}

// TASK-0021 AC-4 (coordinator decision on AC-4): the cooldown is configured,
// the two transitive pins are overrides, and every grandfathered exclusion is
// one exact name@version that pnpm-lock.yaml actually locks.
// AC: SPEC-0003 AC-03
func TestPnpmWorkspacePolicy(t *testing.T) {
	var ws workspace
	readYAML(t, "pnpm-workspace.yaml", &ws)
	if ws.MinimumReleaseAge != 20160 {
		t.Errorf("minimumReleaseAge = %d, want 20160 (14 days in minutes)", ws.MinimumReleaseAge)
	}
	if !maps.Equal(ws.Overrides, wantOverrides) {
		t.Errorf("overrides = %v, want %v", ws.Overrides, wantOverrides)
	}
	for _, problem := range exclusionProblems(ws.MinimumReleaseAgeExclude, lockedVersions(t), frozenGrandfathers(t)) {
		t.Error(problem)
	}
}

// lockedVersions is every name@version of pnpm-lock.yaml (all documents).
func lockedVersions(t *testing.T) map[string]bool {
	t.Helper()
	locked := map[string]bool{}
	for _, doc := range lockfile(t) {
		for key := range doc.Packages {
			name, version := splitKey(key)
			locked[name+"@"+version] = true
		}
	}
	return locked
}

// The grandfather list frozen on 2026-11-23 (coordinator decision on AC-4):
// testdata/grandfathered.txt, pinned by SHA-256 so that an edit of the
// golden file is a reviewed change of this test too.
const (
	grandfatheredFile   = "testdata/grandfathered.txt"
	grandfatheredSHA256 = "ad6c03c91b58dceb44322e4ea70094dd4c0f878615013ede0dd24d46a23c6b4d"
)

var grandfatherFreeze = time.Date(2026, 11, 23, 0, 0, 0, 0, time.UTC)

// frozenGrandfathers reads the golden list: one exact name@version per line
// with its npm publish time, every one published before the freeze.
func frozenGrandfathers(t *testing.T) map[string]bool {
	t.Helper()
	data, err := os.ReadFile(grandfatheredFile)
	if err != nil {
		t.Fatal(err)
	}
	if sum := sha256.Sum256(data); hex.EncodeToString(sum[:]) != grandfatheredSHA256 {
		t.Fatalf("%s changed; the grandfather list is frozen and may only shrink in pnpm-workspace.yaml", grandfatheredFile)
	}
	frozen := map[string]bool{}
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		if strings.HasPrefix(line, "#") {
			continue
		}
		entry, published, ok := strings.Cut(line, " ")
		at, err := time.Parse(time.RFC3339Nano, published)
		switch {
		case !ok || !exactPackageVersion.MatchString(entry) || err != nil:
			t.Fatalf("%s: malformed line %q", grandfatheredFile, line)
		case !at.Before(grandfatherFreeze):
			t.Fatalf("%s: %s was published at %s, after the freeze", grandfatheredFile, entry, published)
		case frozen[entry]:
			t.Fatalf("%s: %s is listed twice", grandfatheredFile, entry)
		}
		frozen[entry] = true
	}
	return frozen
}

// exclusionProblems checks minimumReleaseAgeExclude entries: each must be one
// exact name@version that pnpm-lock.yaml locks today and that the frozen
// grandfather list contains, so the list can shrink but never grow.
func exclusionProblems(entries []string, locked, frozen map[string]bool) []string {
	var problems []string
	seen := map[string]bool{}
	for _, entry := range entries {
		switch {
		case !exactPackageVersion.MatchString(entry):
			problems = append(problems, fmt.Sprintf("exclusion %q is not one exact name@version", entry))
		case seen[entry]:
			problems = append(problems, fmt.Sprintf("exclusion %q is listed twice", entry))
		case !locked[entry]:
			problems = append(problems, fmt.Sprintf("exclusion %q is not a package of pnpm-lock.yaml", entry))
		case !frozen[entry]:
			problems = append(problems, fmt.Sprintf("exclusion %q is not in the frozen grandfather list %s", entry, grandfatheredFile))
		}
		seen[entry] = true
		name, _ := splitKey(entry)
		if _, ok := closure()[name]; ok {
			problems = append(problems, fmt.Sprintf("exclusion %q exempts a package of the SPEC-0003 closure", entry))
		}
	}
	return problems
}

// TASK-0021 review finding 1: the grandfather list can only shrink. An extra
// exact version that pnpm-lock.yaml locks, or an approved entry replaced by
// another locked version, is rejected; removing an entry is allowed.
func TestGrandfatherListCannotGrow(t *testing.T) {
	var ws workspace
	readYAML(t, "pnpm-workspace.yaml", &ws)
	locked, frozen := lockedVersions(t), frozenGrandfathers(t)
	if len(frozen) != 100 {
		t.Fatalf("the frozen list has %d entries, want the approved 100", len(frozen))
	}
	if !locked["react@19.3.1"] || slices.Contains(ws.MinimumReleaseAgeExclude, "react@19.3.1") {
		t.Fatal("fixture: react@19.3.1 must be locked and not grandfathered")
	}
	if problems := exclusionProblems(ws.MinimumReleaseAgeExclude, locked, frozen); len(problems) != 0 {
		t.Fatalf("the committed list is rejected: %v", problems)
	}
	grown := append(slices.Clone(ws.MinimumReleaseAgeExclude), "react@19.3.1")
	if problems := exclusionProblems(grown, locked, frozen); len(problems) != 1 || !strings.Contains(problems[0], "react@19.3.1") {
		t.Errorf("an extra locked version was accepted: %v", problems)
	}
	replaced := slices.Clone(ws.MinimumReleaseAgeExclude)
	replaced[0] = "react@19.3.1"
	if problems := exclusionProblems(replaced, locked, frozen); len(problems) != 1 {
		t.Errorf("a replaced entry was accepted: %v", problems)
	}
	if problems := exclusionProblems(ws.MinimumReleaseAgeExclude[1:], locked, frozen); len(problems) != 0 {
		t.Errorf("removing an aged-out entry was rejected: %v", problems)
	}
}

func TestExactPackageVersionPattern(t *testing.T) {
	for _, ok := range []string{"vite@8.3.8", "@babel/core@8.1.3", "a@0.0.1-rc.1"} {
		if !exactPackageVersion.MatchString(ok) {
			t.Errorf("%q rejected", ok)
		}
	}
	for _, bad := range []string{"vite", "vite@*", "vite@^8.3.8", "vite@8", "@babel/*", "*", "vite@8.3.8 || 8.3.9", "vite@latest", "vite@>=8.0.0", "@babel/core", "vite@08.3.8"} {
		if exactPackageVersion.MatchString(bad) {
			t.Errorf("%q accepted", bad)
		}
	}
}

// TASK-0021 AC-4: the lockfile pins exactly the eight direct packages in
// @halvo/app, records the overrides, and resolves exactly the § Setup
// closure from them.
// AC: SPEC-0003 AC-03
func TestLockfileCodeMirrorClosure(t *testing.T) {
	var main *lockDocument
	docs := lockfile(t)
	for i := range docs {
		if _, ok := docs[i].Importers["web/app"]; ok {
			main = &docs[i]
		}
	}
	if main == nil {
		t.Fatal("pnpm-lock.yaml has no web/app importer")
	}
	if !maps.Equal(main.Overrides, wantOverrides) {
		t.Errorf("lockfile overrides = %v, want %v", main.Overrides, wantOverrides)
	}
	app := main.Importers["web/app"].Dependencies
	for name, version := range codeMirrorDirect {
		dep, ok := app[name]
		if !ok || dep.Specifier != version || dep.Version != version {
			t.Errorf("web/app %s = %+v, want exactly %s", name, dep, version)
		}
	}
	got := map[string]string{}
	var visit func(name, version string)
	visit = func(name, version string) {
		if prev, ok := got[name]; ok {
			if prev != version {
				t.Errorf("%s resolves to %s and %s", name, prev, version)
			}
			return
		}
		got[name] = version
		snapshot, ok := main.Snapshots[name+"@"+version]
		if !ok {
			t.Errorf("no snapshot for %s@%s", name, version)
			return
		}
		for dep, v := range snapshot.Dependencies {
			_, bare := splitKey(dep + "@" + v)
			visit(dep, bare)
		}
		for dep, v := range snapshot.OptionalDependencies {
			_, bare := splitKey(dep + "@" + v)
			visit(dep, bare)
		}
	}
	for name, version := range codeMirrorDirect {
		visit(name, version)
	}
	if !maps.Equal(got, closure()) {
		t.Errorf("CodeMirror closure = %v, want %v", got, closure())
	}
}

type pnpmPackage struct {
	Version      string                 `json:"version"`
	Dependencies map[string]pnpmPackage `json:"dependencies"`
}

// TASK-0021 AC-4: `pnpm list --depth Infinity --json` of @halvo/app (the
// installed tree, after pnpm install --frozen-lockfile) contains exactly the
// § Setup closure below the CodeMirror packages.
// AC: SPEC-0003 AC-03
func TestPnpmListCodeMirrorClosure(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "pnpm", "--filter", "@halvo/app", "list", "--depth", "Infinity", "--json")
	cmd.Dir = "../.."
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("pnpm list (needs pnpm install --frozen-lockfile): %v\n%s", err, stderr.String())
	}
	var projects []struct {
		Name         string                 `json:"name"`
		Dependencies map[string]pnpmPackage `json:"dependencies"`
	}
	if err := json.Unmarshal(out, &projects); err != nil || len(projects) != 1 || projects[0].Name != "@halvo/app" {
		t.Fatalf("pnpm list output: %v (%d projects)", err, len(projects))
	}
	got := map[string]string{}
	var problems []string
	var walk func(name string, p pnpmPackage)
	walk = func(name string, p pnpmPackage) {
		if prev, ok := got[name]; ok && prev != p.Version {
			problems = append(problems, fmt.Sprintf("%s installed as %s and %s", name, prev, p.Version))
		}
		got[name] = p.Version
		for dep, child := range p.Dependencies {
			walk(dep, child)
		}
	}
	for name := range codeMirrorDirect {
		p, ok := projects[0].Dependencies[name]
		if !ok {
			t.Fatalf("@halvo/app has no dependency %s", name)
		}
		walk(name, p)
	}
	slices.Sort(problems)
	for _, problem := range problems {
		t.Error(problem)
	}
	if !maps.Equal(got, closure()) {
		t.Errorf("installed CodeMirror closure = %v, want %v", got, closure())
	}
}
