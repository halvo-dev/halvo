//go:build linux && halvo_root && halvo_restic

package backup

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/halvo/halvo/internal/shared/binaries"
	"github.com/halvo/halvo/internal/shared/binaries/binariestest"
)

// TASK-0225: CI fetches the pinned binaries as its runner account and runs
// these suites with sudo. Root refuses the runner's copy; the suites run
// root's own verified copy instead of failing every real-restic test.
func TestRootPinnedCopyOfCallerOwnedFetch(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Fatal("halvo_root requires root")
	}
	fetched := pinnedRestic(t)
	fetchedDir, err := os.OpenRoot(filepath.Dir(fetched))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = fetchedDir.Close() }()
	data, err := fetchedDir.ReadFile(filepath.Base(fetched))
	if err != nil {
		t.Fatal(err)
	}
	// The checkout of an unprivileged caller, as in CI.
	const caller = 65534
	dir := filepath.Join(t.TempDir(), "binaries")
	if err = os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "restic")
	f, err := os.CreateTemp(dir, ".restic-")
	if err != nil {
		t.Fatal(err)
	}
	_, err = f.Write(data)
	if err == nil {
		err = f.Chmod(0o700)
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(f.Name(), path)
	}
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{dir, path} {
		if err = os.Chown(p, caller, caller); err != nil {
			t.Fatal(err)
		}
	}
	if err = binaries.Verify("restic", path); !errors.Is(err, binaries.ErrRequirement) {
		t.Fatalf("root accepted a caller-owned executable: %v", err)
	}

	copied := binariestest.Pinned(t, "restic", path)
	if copied == path {
		t.Fatal("Pinned returned the caller-owned executable")
	}
	if err = binaries.Verify("restic", copied); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{filepath.Dir(copied), copied} {
		info, err := os.Stat(p)
		if err != nil {
			t.Fatal(err)
		}
		if st := info.Sys().(*syscall.Stat_t); st.Uid != 0 || info.Mode().Perm()&0o022 != 0 {
			t.Fatalf("%s: uid %d mode %v", p, st.Uid, info.Mode())
		}
	}
	// The caller-owned original stays refused.
	if err = binaries.Verify("restic", path); !errors.Is(err, binaries.ErrRequirement) {
		t.Fatalf("root accepted a caller-owned executable: %v", err)
	}
}
