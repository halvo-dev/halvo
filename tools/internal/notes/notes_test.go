package notes

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

func touch(t *testing.T, path string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
}

// Task: TASK-0324 AC-01
func TestResolveRootFirst(t *testing.T) {
	t.Setenv(EnvDir, "")
	root := t.TempDir()
	touch(t, filepath.Join(root, "specs/SPEC-0001-x.md"))
	touch(t, filepath.Join(root, DefaultDir, "specs/SPEC-0001-x.md"))
	p, ok := Resolve(root, "specs/SPEC-0001-x.md")
	if !ok || p != filepath.FromSlash("specs/SPEC-0001-x.md") {
		t.Fatalf("Resolve = %q, %v; want the root path", p, ok)
	}
	if p, ok := WriteDir(root, "specs"); !ok || p != "specs" {
		t.Fatalf("WriteDir = %q, %v", p, ok)
	}
}

// Task: TASK-0324 AC-01
func TestResolveInternalNotes(t *testing.T) {
	t.Setenv(EnvDir, "")
	root := t.TempDir()
	touch(t, filepath.Join(root, DefaultDir, "tasks/TASK-0001-x.md"))
	p, ok := Resolve(root, "tasks/TASK-0001-x.md")
	if !ok || p != filepath.Join(DefaultDir, "tasks", "TASK-0001-x.md") {
		t.Fatalf("Resolve = %q, %v", p, ok)
	}
	if _, err := os.Stat(filepath.Join(root, p)); err != nil {
		t.Fatalf("resolved path is not usable with root: %v", err)
	}
	if !Present(root) {
		t.Fatal("Present = false")
	}
	// A directory that does not exist yet is created inside the notes.
	if p, ok := WriteDir(root, "docs/release/evidence/repro"); !ok || p != filepath.Join(DefaultDir, "docs", "release", "evidence", "repro") {
		t.Fatalf("WriteDir = %q, %v", p, ok)
	}
}

// Task: TASK-0324 AC-01
func TestResolveEnvAbsoluteAndRelative(t *testing.T) {
	root := t.TempDir()
	elsewhere := t.TempDir()
	touch(t, filepath.Join(elsewhere, "specs/SPEC-0002-y.md"))
	t.Setenv(EnvDir, elsewhere)
	p, ok := Resolve(root, "specs/SPEC-0002-y.md")
	if !ok {
		t.Fatal("absolute HALVO_INTERNAL_DIR not used")
	}
	if _, err := os.Stat(filepath.Join(root, p)); err != nil {
		t.Fatalf("join(root, %q): %v", p, err)
	}
	touch(t, filepath.Join(root, "notes2/specs/SPEC-0003-z.md"))
	t.Setenv(EnvDir, "notes2")
	if p, ok := Resolve(root, "specs/SPEC-0003-z.md"); !ok || p != filepath.Join("notes2", "specs", "SPEC-0003-z.md") {
		t.Fatalf("relative HALVO_INTERNAL_DIR: %q, %v", p, ok)
	}
}

// Task: TASK-0324 AC-01
func TestPublicMode(t *testing.T) {
	t.Setenv(EnvDir, "")
	root := t.TempDir()
	if p, ok := Resolve(root, "specs"); ok {
		t.Fatalf("Resolve in public mode = %q", p)
	}
	if _, ok := WriteDir(root, "docs/release/evidence"); ok {
		t.Fatal("WriteDir in public mode")
	}
	if Present(root) {
		t.Fatal("Present in public mode")
	}
	var b bytes.Buffer
	Skipped(&b, "accheck")
	if got, want := b.String(), "internal notes not present: accheck skipped\n"; got != want {
		t.Fatalf("Skipped = %q, want %q", got, want)
	}
}

// Task: TASK-0324 AC-01
func TestRequire(t *testing.T) {
	t.Setenv(EnvDir, "")
	root := t.TempDir()
	touch(t, filepath.Join(root, DefaultDir, "specs/SPEC-0001-x.md"))
	if p := Require(t, root, "specs/SPEC-0001-x.md"); p != filepath.Join(DefaultDir, "specs", "SPEC-0001-x.md") {
		t.Fatalf("Require = %q", p)
	}
	t.Run("public mode skips", func(t *testing.T) {
		Require(t, t.TempDir(), "specs")
		t.Fatal("not skipped")
	})
}

// Without the notes a check fails unless the tree is the public export; a
// marker that is a directory or a symbolic link does not count.
//
// Task: TASK-0335 AC-01
func TestMissingFailsClosed(t *testing.T) {
	root := t.TempDir()
	var out, errs bytes.Buffer
	if code := Missing(&out, &errs, root, "repocheck tasks"); code != 1 || out.Len() != 0 ||
		!bytes.Contains(errs.Bytes(), []byte("no .halvo-public): repocheck tasks cannot run")) {
		t.Fatalf("private tree: exit %d %q %q", code, out.String(), errs.String())
	}
	if err := os.Mkdir(filepath.Join(root, PublicMarker), 0o750); err != nil {
		t.Fatal(err)
	}
	if Public(root) {
		t.Fatal("a marker directory counts as the public export")
	}
	if err := os.Remove(filepath.Join(root, PublicMarker)); err != nil {
		t.Fatal(err)
	}
	touch(t, filepath.Join(root, "elsewhere"))
	if err := os.Symlink(filepath.Join(root, "elsewhere"), filepath.Join(root, PublicMarker)); err != nil {
		t.Fatal(err)
	}
	if Public(root) {
		t.Fatal("a marker symlink counts as the public export")
	}
	if err := os.Remove(filepath.Join(root, PublicMarker)); err != nil {
		t.Fatal(err)
	}
	touch(t, filepath.Join(root, PublicMarker))
	out.Reset()
	errs.Reset()
	if code := Missing(&out, &errs, root, "repocheck tasks"); code != 0 || out.String() != "internal notes not present: repocheck tasks skipped\n" || errs.Len() != 0 {
		t.Fatalf("public export: exit %d %q %q", code, out.String(), errs.String())
	}
}
