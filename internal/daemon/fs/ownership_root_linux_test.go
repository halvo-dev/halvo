//go:build linux && halvo_root

package fs

import (
	"context"
	iofs "io/fs"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"
)

// The container user's host IDs and another UID that created files in the
// root (an installer running as a different user, an image change).
var (
	repairOwner = Owner{UID: 4242, GID: 4243}
	otherUID    = 1234
	otherGID    = 1235
)

// ownerState is the lstat view of every entry below dir, keyed by path.
type ownerState struct {
	UID, GID, Mode uint32
	Ctime          unix.Timespec
}

func ownersOf(t testing.TB, dir string) map[string]ownerState {
	t.Helper()
	out := map[string]ownerState{}
	must(t, filepath.WalkDir(dir, func(name string, _ os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		var st unix.Stat_t
		if err = unix.Lstat(name, &st); err != nil {
			return err
		}
		out[name] = ownerState{UID: st.Uid, GID: st.Gid, Mode: st.Mode, Ctime: st.Ctim}
		return nil
	}))
	return out
}

func assertSameOwners(t testing.TB, before, after map[string]ownerState) {
	t.Helper()
	for name, b := range before {
		if a, ok := after[name]; !ok || a != b {
			t.Errorf("%s changed: %+v -> %+v", name, b, a)
		}
	}
}

// Task: TASK-0621 AC-01
// Files and directories another UID created inside the root, a private
// directory, an unreadable file, a setuid file and a setgid file without
// group execute among them, all end up owned by the container user's host
// IDs; a second pass changes nothing. No mode is set: the kernel's chown
// rule clears setuid, and setgid only together with group execute, so the
// mode-02600 file keeps its setgid bit.
func TestRootRepairOwnership(t *testing.T) {
	requireRoot(t)
	r, dir := fixture(t, Config{Options: Options{Owner: repairOwner}})
	writeTree(t, dir, "server.jar", "world/level.dat", "world/region/r.0.0.mca", "plugins/a/config.yml")
	must(t, os.Mkdir(filepath.Join(dir, "private"), 0700))
	must(t, os.WriteFile(filepath.Join(dir, "private", "unreadable"), []byte("x"), 0))
	must(t, os.WriteFile(filepath.Join(dir, "setuid"), []byte("x"), 0600))
	must(t, os.Chmod(filepath.Join(dir, "setuid"), 0755|os.ModeSetuid|os.ModeSetgid))
	must(t, os.WriteFile(filepath.Join(dir, "setgid-locking"), []byte("x"), 0600))
	must(t, os.Chmod(filepath.Join(dir, "setgid-locking"), 0600|os.ModeSetgid))
	must(t, os.Chmod(filepath.Join(dir, "private", "unreadable"), 0))
	chownTree(t, dir, otherUID, otherGID)
	report, err := r.RepairOwnership(context.Background(), OwnershipLimits{})
	must(t, err)
	for name, st := range ownersOf(t, dir) {
		if int(st.UID) != repairOwner.UID || int(st.GID) != repairOwner.GID {
			t.Errorf("%s owned by %d:%d", name, st.UID, st.GID)
		}
	}
	if report.Changed != 13 || report.Entries != 12 || report.Untouched() != 0 {
		t.Fatalf("report %+v", report)
	}
	var st unix.Stat_t
	must(t, unix.Lstat(filepath.Join(dir, "setuid"), &st))
	if st.Mode&(unix.S_ISUID|unix.S_ISGID) != 0 {
		t.Fatalf("setuid/setgid of a group-executable file kept after the owner change: %o", st.Mode)
	}
	must(t, unix.Lstat(filepath.Join(dir, "setgid-locking"), &st))
	if st.Mode&07777 != 02600 {
		t.Fatalf("setgid file without group execute: mode %o, want 2600 (the kernel keeps it)", st.Mode&07777)
	}
	before := ownersOf(t, dir)
	again, err := r.RepairOwnership(context.Background(), OwnershipLimits{})
	must(t, err)
	if again.Changed != 0 {
		t.Fatalf("second pass changed %d entries", again.Changed)
	}
	assertSameOwners(t, before, ownersOf(t, dir))
}

// Task: TASK-0621 AC-02
// Nothing outside the root changes: symlinks to host paths, a hard link to a
// file outside the root, a directory and a file bind-mounted from the same
// filesystem and a tmpfs mounted inside the root are left untouched, and so
// is everything they lead to.
func TestRootAttackOwnershipLinksAndMounts(t *testing.T) {
	requireRoot(t)
	r, dir := fixture(t, Config{Options: Options{Owner: repairOwner}})
	outside := t.TempDir()
	writeTree(t, outside, "secret", "sub/keep", "mounted-file")
	chownTree(t, outside, otherUID, otherGID)
	writeTree(t, dir, "inside")
	must(t, os.Symlink(filepath.Join(outside, "secret"), filepath.Join(dir, "file-link")))
	must(t, os.Symlink("/etc", filepath.Join(dir, "etc")))
	must(t, os.Link(filepath.Join(outside, "secret"), filepath.Join(dir, "hardlink")))
	for _, m := range []struct{ source, target string }{{filepath.Join(outside, "sub"), "bind-dir"}, {filepath.Join(outside, "mounted-file"), "bind-file"}} {
		target := filepath.Join(dir, m.target)
		if m.target == "bind-file" {
			must(t, os.WriteFile(target, nil, 0600))
		} else {
			must(t, os.Mkdir(target, 0700))
		}
		must(t, unix.Mount(m.source, target, "", unix.MS_BIND, ""))
		t.Cleanup(func() { _ = unix.Unmount(target, unix.MNT_DETACH) })
	}
	tmpfs := filepath.Join(dir, "tmpfs")
	must(t, os.Mkdir(tmpfs, 0700))
	must(t, unix.Mount("tmpfs", tmpfs, "tmpfs", 0, "size=1m,mode=0700"))
	t.Cleanup(func() { _ = unix.Unmount(tmpfs, unix.MNT_DETACH) })
	must(t, os.WriteFile(filepath.Join(tmpfs, "keep"), nil, 0600))
	chownTree(t, tmpfs, otherUID, otherGID)
	outsideBefore, tmpfsBefore := ownersOf(t, outside), ownersOf(t, tmpfs)
	var etcBefore unix.Stat_t
	must(t, unix.Lstat("/etc", &etcBefore))
	report, err := r.RepairOwnership(context.Background(), OwnershipLimits{})
	must(t, err)
	assertSameOwners(t, outsideBefore, ownersOf(t, outside))
	assertSameOwners(t, tmpfsBefore, ownersOf(t, tmpfs))
	var etcAfter unix.Stat_t
	must(t, unix.Lstat("/etc", &etcAfter))
	if etcAfter.Uid != etcBefore.Uid || etcAfter.Gid != etcBefore.Gid || etcAfter.Ctim != etcBefore.Ctim {
		t.Fatal("/etc changed through a symlink")
	}
	var inside unix.Stat_t
	must(t, unix.Lstat(filepath.Join(dir, "inside"), &inside))
	if int(inside.Uid) != repairOwner.UID {
		t.Fatal("the in-root file was not repaired")
	}
	want := OwnershipReport{Entries: 7, Changed: 2, Symlinks: 2, Hardlinks: 1, Mounts: 3}
	if report != want {
		t.Fatalf("report %+v, want %+v", report, want)
	}
}

// Task: TASK-0621
// Review finding: a regular file bind-mounted from the same filesystem whose
// source already has the container user's IDs is still a mount point: the
// pass counts it as one and changes nothing, neither the source nor anything
// else. Only the checked open (RESOLVE_NO_XDEV) tells it from a plain file,
// since the device is the root's.
func TestReviewOwnershipCountsAlreadyOwnedBindMount(t *testing.T) {
	requireRoot(t)
	r, dir := fixture(t, Config{Options: Options{Owner: repairOwner}})
	outside := t.TempDir()
	writeTree(t, outside, "owned")
	chownTree(t, outside, repairOwner.UID, repairOwner.GID)
	target := filepath.Join(dir, "bind-owned")
	must(t, os.WriteFile(target, nil, 0600))
	must(t, unix.Mount(filepath.Join(outside, "owned"), target, "", unix.MS_BIND, ""))
	t.Cleanup(func() { _ = unix.Unmount(target, unix.MNT_DETACH) })
	must(t, os.Lchown(dir, repairOwner.UID, repairOwner.GID))
	var rootSt, bound unix.Stat_t
	must(t, unix.Lstat(dir, &rootSt))
	must(t, unix.Lstat(target, &bound))
	if bound.Dev != rootSt.Dev || bound.Nlink != 1 || int(bound.Uid) != repairOwner.UID || int(bound.Gid) != repairOwner.GID {
		t.Fatalf("precondition: a singly linked, already owned bind mount on the root's device, got %+v (root dev %d)", bound, rootSt.Dev)
	}
	outsideBefore, rootBefore := ownersOf(t, outside), ownersOf(t, dir)
	report, err := r.RepairOwnership(context.Background(), OwnershipLimits{})
	must(t, err)
	assertSameOwners(t, outsideBefore, ownersOf(t, outside))
	assertSameOwners(t, rootBefore, ownersOf(t, dir))
	if want := (OwnershipReport{Entries: 1, Mounts: 1}); report != want {
		t.Fatalf("report %+v, want %+v", report, want)
	}
}

// Task: TASK-0621 AC-02
// The TOCTOU case with real ownership changes: a goroutine keeps exchanging
// an in-root directory and an in-root file with symlinks to an outside tree
// while passes run and the in-root entries are handed back to another UID
// between passes; no outside entry ever takes the container user's IDs.
func TestRootAttackOwnershipRacingSwap(t *testing.T) {
	requireRoot(t)
	r, dir := fixture(t, Config{Options: Options{Owner: repairOwner}})
	outside := t.TempDir()
	writeTree(t, outside, "marker", "sub/keep")
	chownTree(t, outside, otherUID, otherGID)
	writeTree(t, dir, "live/marker", "live/sub/keep", "file")
	must(t, os.Symlink(outside, filepath.Join(dir, "park")))
	must(t, os.Symlink(filepath.Join(outside, "marker"), filepath.Join(dir, "park-file")))
	stop, done := make(chan struct{}), make(chan error, 1)
	go func() {
		for {
			select {
			case <-stop:
				done <- nil
				return
			default:
			}
			for _, pair := range [][2]string{{"live", "park"}, {"file", "park-file"}} {
				if err := exchangeEntries(filepath.Join(dir, pair[0]), filepath.Join(dir, pair[1])); err != nil {
					done <- err
					return
				}
			}
		}
	}()
	var changed int64
	for range 300 {
		// Hand the in-root entries back to the other UID; os.Root refuses
		// a raced name that leads outside, and the swaps make some of
		// these calls fail.
		if root, err := os.OpenRoot(dir); err == nil {
			_ = iofs.WalkDir(root.FS(), ".", func(name string, _ iofs.DirEntry, err error) error {
				if err == nil {
					_ = root.Lchown(name, otherUID, otherGID)
				}
				return nil
			})
			_ = root.Close()
		}
		report, err := r.RepairOwnership(context.Background(), OwnershipLimits{})
		if err != nil {
			close(stop)
			t.Fatal(err, <-done)
		}
		changed += report.Changed
	}
	close(stop)
	must(t, <-done)
	for name, st := range ownersOf(t, outside) {
		if int(st.UID) != otherUID || int(st.GID) != otherGID {
			t.Fatalf("%s outside the root took %d:%d", name, st.UID, st.GID)
		}
	}
	if changed == 0 {
		t.Fatal("no pass repaired anything")
	}
}
