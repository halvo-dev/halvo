//go:build linux && halvo_root

package fs

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func TestCopyTreeNumericRemappedOwners(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Fatal("halvo_root requires root")
	}
	src, dir := fixture(t, Config{})
	dst, dest := copyFixture(t, Config{})
	name := filepath.Join(dir, "file")
	must(t, os.WriteFile(name, []byte("content"), 0600))
	must(t, os.Chown(name, 101000, 102000))
	must(t, os.Chmod(name, os.ModeSetuid|os.ModeSetgid|os.ModeSticky|0640))
	stamp := time.Unix(1700000000, 123456789)
	must(t, os.Chtimes(name, stamp, stamp))
	stats, err := CopyTree(context.Background(), src, dst, CopyOptions{})
	must(t, err)
	var st unix.Stat_t
	must(t, unix.Stat(filepath.Join(dest, "file"), &st))
	if stats.Files != 1 || st.Uid != 101000 || st.Gid != 102000 || st.Mode&07777 != 0640 || !modificationTime(st).Equal(stamp) {
		t.Fatal(stats, st)
	}
}

// Minor 9 of the TASK-0031 review: CopyTree keeps numeric owners but never
// root; UID or GID 0 becomes the destination's container owner.
func TestCopyTreeMapsRootOwnerToContainerUser(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Fatal("halvo_root requires root")
	}
	owner := Owner{UID: 101000, GID: 101000}
	src, dir := fixture(t, Config{})
	dst, dest := copyFixture(t, Config{Options: Options{Owner: owner}})
	must(t, os.Mkdir(filepath.Join(dir, "rootdir"), 0750))
	must(t, os.WriteFile(filepath.Join(dir, "rootdir", "root-file"), []byte("x"), 0600))
	must(t, os.WriteFile(filepath.Join(dir, "mixed"), []byte("y"), 0600))
	must(t, os.Symlink("root-file", filepath.Join(dir, "rootdir", "link")))
	must(t, os.Chown(filepath.Join(dir, "rootdir"), 0, 0))
	must(t, os.Chown(filepath.Join(dir, "rootdir", "root-file"), 0, 0))
	must(t, os.Lchown(filepath.Join(dir, "rootdir", "link"), 0, 0))
	must(t, os.Chown(filepath.Join(dir, "mixed"), 0, 102000))
	_, err := CopyTree(context.Background(), src, dst, CopyOptions{})
	must(t, err)
	for name, want := range map[string][2]uint32{"rootdir": {101000, 101000}, "rootdir/root-file": {101000, 101000}, "rootdir/link": {101000, 101000}, "mixed": {101000, 102000}} {
		var st unix.Stat_t
		must(t, unix.Lstat(filepath.Join(dest, name), &st))
		if st.Uid != want[0] || st.Gid != want[1] {
			t.Fatal(name, st.Uid, st.Gid)
		}
	}
}
