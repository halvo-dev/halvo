package main

import (
	"bytes"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/halvo/halvo/tools/internal/notes"
)

// moveInto moves the repository-relative paths of root into dir (relative to
// root), keeping their paths: the layout of a cloned internal-notes
// repository (TASK-0324).
func moveInto(t *testing.T, root, dir string, paths ...string) {
	t.Helper()
	for _, p := range paths {
		dst := filepath.Join(root, dir, p)
		if err := os.MkdirAll(filepath.Dir(dst), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(filepath.Join(root, p), dst); err != nil {
			t.Fatal(err)
		}
	}
}

// The specs, the checklist and the evidence under internal-notes give the
// same report as at the root.
//
// Task: TASK-0324 AC-01
func TestInternalNotesDirectory(t *testing.T) {
	t.Setenv(notes.EnvDir, "")
	want, err := Check(fixtureConfig(fixture(t)))
	if err != nil {
		t.Fatal(err)
	}

	root := fixture(t)
	moveInto(t, root, notes.DefaultDir, "specs", "docs/release/jonas-release-checklist.md", "docs/release/evidence")
	cfg, ok := ResolveInternal(fixtureConfig(root))
	if !ok {
		t.Fatal("internal notes not found")
	}
	if cfg.Specs != filepath.Join(notes.DefaultDir, "specs") || cfg.Checklist != filepath.Join(notes.DefaultDir, "docs/release/jonas-release-checklist.md") {
		t.Fatalf("resolved layout %+v", cfg)
	}
	got, err := Check(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(states(got), states(want)) {
		t.Errorf("states %v, want %v", states(got), states(want))
	}
	if len(got.Errors) != len(want.Errors) {
		t.Errorf("errors %q, want %q", got.Errors, want.Errors)
	}

	// $HALVO_INTERNAL_DIR names another directory.
	if err := os.Rename(filepath.Join(root, notes.DefaultDir), filepath.Join(root, "notes")); err != nil {
		t.Fatal(err)
	}
	t.Setenv(notes.EnvDir, "notes")
	if cfg, ok := ResolveInternal(fixtureConfig(root)); !ok || cfg.Specs != filepath.Join("notes", "specs") {
		t.Fatalf("HALVO_INTERNAL_DIR: %+v, %v", cfg, ok)
	}
}

// Only the marked public export may skip missing specs.
//
// Task: TASK-0324 AC-01
func TestPublicModeSkips(t *testing.T) {
	t.Setenv(notes.EnvDir, "")
	root := fixture(t)
	for _, p := range []string{"specs", "docs/release"} {
		if err := os.RemoveAll(filepath.Join(root, p)); err != nil {
			t.Fatal(err)
		}
	}
	cfg := fixtureConfig(root)
	cfg.Report = filepath.Join(t.TempDir(), "report.md")
	var stdout, stderr bytes.Buffer
	if code := Main(cfg, &stdout, &stderr); code != 1 || !strings.Contains(stderr.String(), "no .halvo-public") {
		t.Fatalf("private tree did not fail closed: exit %d, stdout %q, stderr %q", code, stdout.String(), stderr.String())
	}
	if _, err := os.Stat(cfg.Report); !os.IsNotExist(err) {
		t.Fatalf("private failure wrote a skip report: %v", err)
	}
	if err := os.WriteFile(filepath.Join(root, notes.PublicMarker), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	stdout.Reset()
	stderr.Reset()
	if code := Main(cfg, &stdout, &stderr); code != 0 {
		t.Fatalf("exit %d\n%s%s", code, stdout.String(), stderr.String())
	}
	if got := stdout.String(); got != "internal notes not present: accheck skipped\n" {
		t.Errorf("stdout %q", got)
	}
	report, err := os.ReadFile(cfg.Report)
	if err != nil || !strings.Contains(string(report), "accheck skipped") {
		t.Errorf("report %q, %v", report, err)
	}
}

// `accheck run` needs no internal notes: it runs and records the command.
//
// Task: TASK-0324 AC-01
func TestRunRecordsWithoutInternalNotes(t *testing.T) {
	t.Setenv(notes.EnvDir, "")
	mod := writeTree(t, map[string]string{
		"go.mod":      "module example.com/public\n\ngo 1.22\n",
		"p/p_test.go": "package p\n\nimport \"testing\"\n\nfunc TestPass(t *testing.T) {}\n",
	})
	out := t.TempDir()
	t.Setenv(ResultsDirEnv, out)
	var stdout, stderr bytes.Buffer
	if code := runCommand([]string{"-name", "go", "-format", "gotest", "-C", mod, "--", "go", "test", "-count=1", "./..."}, &stdout, &stderr); code != 0 {
		t.Fatalf("exit %d\n%s%s", code, stdout.String(), stderr.String())
	}
	data, err := os.ReadFile(filepath.Join(out, "go.tsv")) //nolint:gosec // the results file under t.TempDir
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "TestPass") {
		t.Errorf("results %q", data)
	}
}
