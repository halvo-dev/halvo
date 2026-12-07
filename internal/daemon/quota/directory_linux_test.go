//go:build linux

package quota

import (
	"errors"
	"os"
	"strings"
	"testing"
)

// TASK-0421 AC-01: startup validates its pinned descriptor with the same
// diagnostic as the read-only doctor; no quota mount or root is needed.
func TestPlatformRefusesDirectoryMode(t *testing.T) {
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o755); err != nil { //nolint:gosec // regression fixture
		t.Fatal(err)
	}
	f, _, _, err := platform(Config{ServersDir: dir})
	if f != nil {
		_ = f.Close()
		t.Fatal("startup accepted invalid directory")
	}
	if !errors.Is(err, ErrInvalidConfig) || !strings.Contains(err.Error(), "found mode 0755 owner") || !strings.Contains(err.Error(), dir) {
		t.Fatalf("startup diagnostic: %v", err)
	}
	if want := CheckDirectory(dir); err.Error() != want.Error() {
		t.Fatalf("startup %v differs from doctor %v", err, want)
	}
}
