package platform

import (
	"os"
	"path/filepath"
	"testing"
)

// The probe follows symlinks and reads a real file system.
//
// Task: TASK-0580 AC-01
func TestUseOf(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(dir, "alias")
	if err := os.Symlink(dir, alias); err != nil {
		t.Fatal(err)
	}
	use, err := useOf(alias)
	if err != nil || use.path != dir || use.total == 0 || use.used > use.total {
		t.Fatalf("use of %s = %+v, %v", alias, use, err)
	}
	if _, err := useOf(filepath.Join(dir, "missing")); err == nil {
		t.Fatal("a missing directory has a file system")
	}
}
