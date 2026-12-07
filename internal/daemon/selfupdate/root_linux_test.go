//go:build linux && halvo_root

package selfupdate

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

// SPEC-0012 D29, D39 as root (test:daemon-root, no package install): the
// update directory and its subdirectories are root 0700, a directory of
// another owner is refused, and the copied updater is a root-only executable.
func TestRootUpdateDirOwnership(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Fatal("halvo_root tests run as root")
	}
	base := t.TempDir()
	path := filepath.Join(base, "halvod")
	d, err := OpenDir(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{path, filepath.Join(path, stagingName), filepath.Join(path, cacheName)} {
		fi, err := os.Lstat(p)
		if err != nil {
			t.Fatal(err)
		}
		st := fi.Sys().(*syscall.Stat_t)
		if st.Uid != 0 || fi.Mode().Perm() != 0o700 || !fi.IsDir() {
			t.Fatalf("%s: uid %d mode %v", p, st.Uid, fi.Mode())
		}
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if _, err = copyUpdater(self, d.staging, "halvod-updater-test"); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Lstat(d.StagingPath("halvod-updater-test"))
	if err != nil || fi.Mode().Perm() != 0o700 || fi.Sys().(*syscall.Stat_t).Uid != 0 {
		t.Fatalf("updater %v %v", fi, err)
	}
	d.Close()

	// A directory the daemon does not own is refused, never chmod-ed.
	foreign := filepath.Join(base, "foreign")
	if err = os.Mkdir(foreign, 0o700); err != nil {
		t.Fatal(err)
	}
	if err = os.Chown(foreign, 65534, 65534); err != nil {
		t.Fatal(err)
	}
	if d, err := OpenDir(foreign); err == nil {
		d.Close()
		t.Fatal("OpenDir accepted a directory owned by another user")
	}
	// The same for a foreign staging directory inside an own one.
	own := filepath.Join(base, "own")
	if err = os.Mkdir(own, 0o700); err != nil {
		t.Fatal(err)
	}
	if err = os.Mkdir(filepath.Join(own, stagingName), 0o777); err != nil { //nolint:gosec // deliberately foreign and open
		t.Fatal(err)
	}
	if err = os.Chown(filepath.Join(own, stagingName), 65534, 65534); err != nil {
		t.Fatal(err)
	}
	if d, err := OpenDir(own); err == nil {
		d.Close()
		t.Fatal("OpenDir accepted a foreign staging directory")
	}
}
