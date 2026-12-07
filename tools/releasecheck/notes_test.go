package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/halvo/halvo/tools/internal/notes"
)

// The private inputs under internal-notes give the clean verdict as at the
// root.
//
// Task: TASK-0324 AC-01
func TestInternalNotesDirectory(t *testing.T) {
	t.Setenv(notes.EnvDir, "")
	f := newFixture(t)
	for _, p := range []string{"specs", "tasks", checklistPath, "docs/release/evidence"} {
		dst := filepath.Join(f.c.root, notes.DefaultDir, p)
		if err := os.MkdirAll(filepath.Dir(dst), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(filepath.Join(f.c.root, p), dst); err != nil {
			t.Fatal(err)
		}
	}
	var b bytes.Buffer
	if code := printReport(&b, evaluate(f.c, f.run)); code != 0 {
		t.Fatalf("internal-notes fixture exit %d: %s", code, b.String())
	}
	// Without the notes the same tree fails on the missing inputs.
	if err := os.RemoveAll(filepath.Join(f.c.root, notes.DefaultDir)); err != nil {
		t.Fatal(err)
	}
	b.Reset()
	if code := printReport(&b, evaluate(f.c, f.run)); code == 0 {
		t.Fatalf("missing notes passed: %s", b.String())
	}
}

// In the public export (marker .halvo-public) without the release checklist
// the command prints one line and exits 0.
//
// Task: TASK-0324 AC-01
// Task: TASK-0335 AC-01
func TestPublicModeSkips(t *testing.T) {
	t.Setenv(notes.EnvDir, "")
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, notes.PublicMarker), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	var out, stderr bytes.Buffer
	if code := command([]string{"-root", root}, &out, &stderr); code != 0 {
		t.Fatalf("exit %d: %s%s", code, out.String(), stderr.String())
	}
	if got := out.String(); got != "internal notes not present: releasecheck skipped\n" {
		t.Fatalf("stdout %q", got)
	}
	if stderr.Len() != 0 {
		t.Fatalf("stderr %q: no command may run in public mode", stderr.String())
	}
}

// Without the checklist and without the public marker the command fails
// before running anything: a scratch tree is no release candidate.
//
// Task: TASK-0335 AC-01
func TestMissingNotesFailClosed(t *testing.T) {
	t.Setenv(notes.EnvDir, "")
	var out, stderr bytes.Buffer
	if code := command([]string{"-root", t.TempDir()}, &out, &stderr); code != 1 {
		t.Fatalf("exit %d: %s%s", code, out.String(), stderr.String())
	}
	if out.Len() != 0 || !strings.Contains(stderr.String(), "no .halvo-public): releasecheck cannot run") ||
		strings.Contains(stderr.String(), "checking:") {
		t.Fatalf("stdout %q stderr %q", out.String(), stderr.String())
	}
}
