package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/halvo/halvo/tools/internal/notes"
)

// SPEC-0015 under internal-notes is checked like at the root; without it the
// threat ownership is skipped only in the public export.
//
// Task: TASK-0324 AC-01
func TestThreatsFromInternalNotes(t *testing.T) {
	t.Setenv(notes.EnvDir, "")
	root := fixture(t)
	spec := "specs/SPEC-0015-hardening-release.md"
	if err := os.MkdirAll(filepath.Join(root, notes.DefaultDir, "specs"), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(filepath.Join(root, spec), filepath.Join(root, notes.DefaultDir, spec)); err != nil {
		t.Fatal(err)
	}
	got, err := check(context.Background(), root, "", false, fakeListing)
	if err != nil || len(got) != 0 {
		t.Fatalf("internal notes: %v, %v", got, err)
	}
	edit(t, root, filepath.Join(notes.DefaultDir, spec), "no T-IDs", "T-X99")
	got, err = check(context.Background(), root, "", false, fakeListing)
	if err != nil || !strings.Contains(strings.Join(got, "\n"), "unknown D25 threat") {
		t.Fatalf("a finding in the internal spec is lost: %v, %v", got, err)
	}

	// A private tree without its spec must fail, including direct check calls.
	if err := os.RemoveAll(filepath.Join(root, notes.DefaultDir)); err != nil {
		t.Fatal(err)
	}
	got, err = check(context.Background(), root, "", false, fakeListing)
	if err == nil || errors.Is(err, errNoNotes) {
		t.Fatalf("private tree did not fail closed: %v, %v", got, err)
	}
	var out, stderr bytes.Buffer
	if code := command([]string{"-root", root}, &out, &stderr); code == 0 || strings.Contains(out.String(), "skipped") || !strings.Contains(stderr.String(), "no .halvo-public") {
		t.Fatalf("private command: exit %d stdout %q stderr %q", code, out.String(), stderr.String())
	}
	put(t, root, notes.PublicMarker, "")
	got, err = check(context.Background(), root, "", false, fakeListing)
	if !errors.Is(err, errNoNotes) || len(got) != 0 {
		t.Fatalf("public mode: %v, %v", got, err)
	}
	// The public checks still report their findings.
	edit(t, root, "AGENTS.md", "`internal/guard`", "`internal/no-fuzz`")
	put(t, root, "internal/no-fuzz/guard.go", "package guard\n")
	got, err = check(context.Background(), root, "", false, fakeListing)
	if !errors.Is(err, errNoNotes) || !strings.Contains(strings.Join(got, "\n"), "no fuzz target in task attack") {
		t.Fatalf("public mode hides S-16 findings: %v, %v", got, err)
	}
}

// The public export skips the threat ownership, but never a release check:
// that would accept results it did not read.
//
// Task: TASK-0629 AC-04
func TestReleaseNeedsInternalNotes(t *testing.T) {
	t.Setenv(notes.EnvDir, "")
	root := fixture(t)
	if err := os.Remove(filepath.Join(root, "specs/SPEC-0015-hardening-release.md")); err != nil {
		t.Fatal(err)
	}
	put(t, root, notes.PublicMarker, "")
	commit := gitFixture(t, root)
	results := t.TempDir()
	put(t, results, "ac-results-go/results.tsv", passingProof)
	seal(t, root, results, commit, func(v *ciVerdict) { v.Event, v.Ref = "pull_request", "refs/pull/1/merge" })
	var out, stderr bytes.Buffer
	if code := command([]string{"-root", root}, &out, &stderr); code != 0 {
		t.Fatalf("static check of the public export: exit %d stdout %q stderr %q", code, out.String(), stderr.String())
	}
	out.Reset()
	if code := command([]string{"-release", "-root", root, "-results", results}, &out, &stderr); code != 2 || out.Len() != 0 || !strings.Contains(stderr.String(), "-release needs the internal notes") {
		t.Fatalf("release check: exit %d stdout %q stderr %q", code, out.String(), stderr.String())
	}
}

// Long-run evidence goes to the internal notes when the root has no release
// evidence; without either it is skipped.
//
// Task: TASK-0324 AC-01
func TestLongEvidenceLocation(t *testing.T) {
	t.Setenv(notes.EnvDir, "")
	all, err := loadTargets(fixture(t))
	if err != nil {
		t.Fatal(err)
	}
	ts := all[:1]
	status := map[target]string{ts[0]: "pass"}
	start := time.Date(2026, 12, 1, 1, 2, 3, 0, time.UTC)

	root := fixture(t)
	if err := os.MkdirAll(filepath.Join(root, notes.DefaultDir), 0o750); err != nil {
		t.Fatal(err)
	}
	put(t, root, ".gitignore", notes.DefaultDir+"/\n")
	gitFixture(t, root)
	if err := writeEvidence(context.Background(), root, start, start.Add(time.Second), time.Second, "1/1", 1, ts, status, nil, nil); err != nil {
		t.Fatal(err)
	}
	if paths, _ := filepath.Glob(filepath.Join(root, notes.DefaultDir, "docs/release/evidence/attack-long/*.md")); len(paths) != 1 {
		t.Fatalf("evidence under internal-notes: %v", paths)
	}

	public := fixture(t)
	gitFixture(t, public)
	err = writeEvidence(context.Background(), public, start, start.Add(time.Second), time.Second, "1/1", 1, ts, status, nil, nil)
	if err == nil || errors.Is(err, errNoNotes) || !strings.Contains(err.Error(), "no .halvo-public") {
		t.Fatalf("private evidence did not fail closed: %v", err)
	}
	put(t, public, notes.PublicMarker, "")
	err = writeEvidence(context.Background(), public, start, start.Add(time.Second), time.Second, "1/1", 1, ts, status, nil, nil)
	if !errors.Is(err, errNoNotes) {
		t.Fatalf("public mode: %v", err)
	}
	if _, err := os.Stat(filepath.Join(public, "docs/release/evidence")); !os.IsNotExist(err) {
		t.Fatalf("public mode created the evidence directory: %v", err)
	}

	// command prints the one skip line for the threat check.
	var out, stderr bytes.Buffer
	_ = os.Remove(filepath.Join(public, "specs/SPEC-0015-hardening-release.md"))
	command([]string{"-root", public}, &out, &stderr)
	if !strings.Contains(out.String(), "internal notes not present: attackcheck threat ownership (SPEC-0015 D25, D28) skipped\n") {
		t.Fatalf("stdout %q stderr %q", out.String(), stderr.String())
	}
}
