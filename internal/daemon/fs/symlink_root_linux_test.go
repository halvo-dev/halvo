//go:build linux && halvo_root

package fs

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"
)

// The link belongs to the user of the container, as if its process had made
// it; the target keeps its owner. An entry swapped in for the new link keeps
// its owner too, and so does what a swapped-in link names.
//
// Task: TASK-0575 AC-01, negative case 1
func TestRootSymlinkOwner(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Fatal("halvo_root requires root")
	}
	r, dir := fixture(t, Config{Options: Options{MinFreeBytes: 1, Owner: Owner{UID: 1000, GID: 1001}}})
	ctx := context.Background()
	owner := func(p string) [2]uint32 {
		t.Helper()
		var st unix.Stat_t
		must(t, unix.Lstat(p, &st))
		return [2]uint32{st.Uid, st.Gid}
	}
	file := filepath.Join(dir, "file")
	must(t, os.WriteFile(file, nil, 0o600)) // root's
	must(t, r.Symlink(ctx, "file", "link"))
	if got := owner(filepath.Join(dir, "link")); got != [2]uint32{1000, 1001} {
		t.Fatalf("link of %v", got)
	}
	outside := filepath.Join(t.TempDir(), "outside")
	must(t, os.WriteFile(outside, nil, 0o600))
	must(t, os.Symlink(outside, filepath.Join(dir, "swapped")))
	_, err := ownLink(r.dir, "swapped", r.cfg.Options.Owner)
	must(t, err)
	if _, err = ownLink(r.dir, "file", r.cfg.Options.Owner); err == nil {
		t.Fatal("a file passed as the new link")
	}
	for _, p := range []string{file, outside} {
		if got := owner(p); got != [2]uint32{0, 0} {
			t.Fatalf("%s of %v", p, got)
		}
	}
}
