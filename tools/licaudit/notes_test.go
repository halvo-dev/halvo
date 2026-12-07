package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/halvo/halvo/tools/internal/notes"
)

// release:repro writes its D24 record at the root's release evidence, else
// under the internal notes, and none in public mode.
//
// Task: TASK-0324 AC-01
func TestReproEvidenceDir(t *testing.T) {
	t.Setenv(notes.EnvDir, "")
	root := t.TempDir()
	if _, ok := reproEvidenceDir(root); ok {
		t.Fatal("public mode has an evidence directory")
	}
	if err := os.MkdirAll(filepath.Join(root, notes.DefaultDir), 0o750); err != nil {
		t.Fatal(err)
	}
	if dir, ok := reproEvidenceDir(root); !ok || dir != filepath.Join(notes.DefaultDir, "docs", "release", "evidence", "repro") {
		t.Fatalf("internal notes: %q, %v", dir, ok)
	}
	if err := os.MkdirAll(filepath.Join(root, "docs/release/evidence"), 0o750); err != nil {
		t.Fatal(err)
	}
	if dir, ok := reproEvidenceDir(root); !ok || dir != filepath.Join("docs", "release", "evidence", "repro") {
		t.Fatalf("root: %q, %v", dir, ok)
	}
}
