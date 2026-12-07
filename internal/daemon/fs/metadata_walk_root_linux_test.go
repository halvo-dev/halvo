//go:build linux && halvo_root

package fs

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"
)

// Task: TASK-0453 AC-01
func TestRootMetadataWalkRejectsBindMount(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Fatal("halvo_root requires root")
	}
	r, dir := fixture(t, Config{QuotaBytes: 64 << 20})
	outside := t.TempDir()
	must(t, os.WriteFile(filepath.Join(outside, "never-visit"), nil, 0600))
	target := filepath.Join(dir, "mount")
	must(t, os.Mkdir(target, 0700))
	must(t, unix.Mount(outside, target, "", unix.MS_BIND, ""))
	t.Cleanup(func() { _ = unix.Unmount(target, 0) })
	err := r.WalkMetadata(t.Context(), 100, func(e MetadataEntry) error {
		if e.Name == "mount/never-visit" {
			t.Fatal("metadata walk crossed bind mount")
		}
		return nil
	})
	if !errors.Is(err, ErrOutsideRoot) && !errors.Is(err, unix.EXDEV) {
		t.Fatalf("mount not refused: %v", err)
	}
}
