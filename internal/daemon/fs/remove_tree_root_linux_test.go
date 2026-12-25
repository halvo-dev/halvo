//go:build linux && halvo_root

package fs

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"golang.org/x/sys/unix"
)

// A mount inside the server root is another file system or another tree of the
// host: nothing below it goes, with and without KeepDenied.
//
// Task: TASK-0622 AC-02
func TestRootAttackRemoveTreeMounts(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Fatal("halvo_root requires root")
	}
	for _, kind := range []string{"bind", "tmpfs", "bind file"} {
		for _, keep := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s, keep %v", kind, keep), func(t *testing.T) {
				outside := outsideTree(t)
				before := snapshot(t, outside)
				r, dir := fixture(t, Config{})
				putFiles(t, dir, "top/a/one", "top/m/x", "top/z/two", "top/zz", "top/f")
				target := filepath.Join(dir, "top", "m")
				switch kind {
				case "bind":
					must(t, unix.Mount(outside, target, "", unix.MS_BIND, ""))
				case "tmpfs":
					must(t, unix.Mount("tmpfs", target, "tmpfs", 0, "size=1m,mode=0700"))
				case "bind file":
					target = filepath.Join(dir, "top", "f")
					must(t, unix.Mount(filepath.Join(outside, "marker"), target, "", unix.MS_BIND, ""))
				}
				t.Cleanup(func() { must(t, unix.Unmount(target, unix.MNT_DETACH)) })
				if kind == "tmpfs" {
					putFiles(t, dir, "top/m/inside")
				}
				mounted := treeNames(t, target)
				for _, p := range []string{"top", "top/m", "top/m/marker", "top/m/inside", "top/f"} {
					n, err := r.RemoveTree(t.Context(), p, RemoveOptions{KeepDenied: keep})
					t.Logf("%s: %+v %v", p, n, err)
				}
				if left := treeNames(t, target); !slices.Equal(left, mounted) {
					t.Errorf("below the mount: %q, want %q", left, mounted)
				}
				assertSnapshot(t, outside, before)
			})
		}
	}
}
