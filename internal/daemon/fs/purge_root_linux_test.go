//go:build linux && halvo_root

package fs

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
)

func requireRoot(t *testing.T) {
	t.Helper()
	if os.Geteuid() != 0 {
		t.Fatal("halvo_root requires root")
	}
}

// TestPurgeRootAC54 runs the AC-54 tree as root: device nodes, entries and
// mode-000 directories of foreign owners, links to /etc/shadow; /etc/shadow
// is never opened, modified or re-linked.
// AC: SPEC-0005 AC-54
func TestPurgeRootAC54(t *testing.T) {
	requireRoot(t)
	for _, keep := range []bool{false, true} {
		e := newPurgeEnv(t)
		hostileTree(t, e)
		must(t, unix.Mknod(filepath.Join(e.root, "chr"), unix.S_IFCHR|0o600, 0x105)) // /dev/zero
		must(t, unix.Mknod(filepath.Join(e.root, "blk"), unix.S_IFBLK|0o600, 0x7c8)) // a loop device number
		foreign := filepath.Join(e.root, "foreign")
		mkTree(t, foreign, map[string]string{"inner/file": "x"})
		for _, p := range []string{filepath.Join(foreign, "inner", "file"), filepath.Join(foreign, "inner"), foreign} {
			must(t, os.Lchown(p, 101000, 101000))
		}
		must(t, os.Chmod(filepath.Join(foreign, "inner"), 0))
		must(t, os.Chmod(foreign, 0))
		var shadow unix.Stat_t
		must(t, unix.Stat("/etc/shadow", &shadow))
		watch, err := unix.InotifyInit1(unix.IN_CLOEXEC | unix.IN_NONBLOCK)
		must(t, err)
		_, err = unix.InotifyAddWatch(watch, "/etc/shadow", unix.IN_OPEN|unix.IN_MODIFY|unix.IN_ATTRIB)
		must(t, err)
		base, peak := countFDs(t), 0
		purgeSteps(t, e, PurgeCursor{}, PurgeBudget{Entries: 64}, PurgeOptions{KeepRoot: keep, hook: func(string) error { peak = max(peak, countFDs(t)); return nil }})
		mask := inotifyMask(t, watch)
		must(t, unix.Close(watch))
		if mask != 0 {
			t.Fatalf("/etc/shadow touched, inotify mask %#x", mask)
		}
		var again unix.Stat_t
		must(t, unix.Stat("/etc/shadow", &again))
		if again.Ino != shadow.Ino || again.Nlink != shadow.Nlink || again.Size != shadow.Size || again.Mtim != shadow.Mtim || again.Mode != shadow.Mode {
			t.Fatal("/etc/shadow changed")
		}
		if peak-base > purgeMaxDepth+3 {
			t.Fatal("descriptors not bounded:", base, peak)
		}
		e.checkPurged(t, keep)
	}
}

func isMountRoot(t *testing.T, p string) bool {
	t.Helper()
	var stx unix.Statx_t
	must(t, unix.Statx(unix.AT_FDCWD, p, unix.AT_SYMLINK_NOFOLLOW, unix.STATX_BASIC_STATS, &stx))
	if stx.Attributes_mask&unix.STATX_ATTR_MOUNT_ROOT == 0 {
		t.Fatal("kernel does not report STATX_ATTR_MOUNT_ROOT")
	}
	return stx.Attributes&unix.STATX_ATTR_MOUNT_ROOT != 0
}

func mountForTest(t *testing.T, source, target, fstype string, flags uintptr) {
	t.Helper()
	must(t, unix.Mount(source, target, fstype, flags, ""))
	t.Cleanup(func() { _ = unix.Unmount(target, unix.MNT_DETACH) })
}

// TestPurgeKeepRootSelfBindMount (D69): with KeepRoot the root's self bind
// mount and the root stay; without KeepRoot the final rmdir of a mounted
// root fails and nothing is unmounted (quota.Deprovision owns that).
func TestPurgeKeepRootSelfBindMount(t *testing.T) {
	requireRoot(t)
	e := newPurgeEnv(t)
	mountForTest(t, e.root, e.root, "", unix.MS_BIND)
	mkTree(t, e.root, map[string]string{"world/level.dat": "x", ".halvo-tmp/x": "t"})
	must(t, os.Symlink(filepath.Join(e.outside, "target"), filepath.Join(e.root, "link")))
	if !isMountRoot(t, e.root) {
		t.Fatal("self bind mount missing before the purge")
	}
	c, _ := purgeSteps(t, e, PurgeCursor{}, PurgeBudget{Entries: 2}, PurgeOptions{KeepRoot: true})
	e.checkPurged(t, true)
	if !isMountRoot(t, e.root) || !c.contentsDone || c.rootRemoved {
		t.Fatal("KeepRoot removed or unmounted the root", c)
	}
	mkTree(t, e.root, map[string]string{"again": "x"})
	_, _, err := purgeUntilError(e, PurgeOptions{})
	wantError(t, err, ErrIO) // EBUSY: the mounted root is never unmounted
	if !isMountRoot(t, e.root) {
		t.Fatal("purge unmounted the root")
	}
	e.checkPurged(t, true)
}

// TestAttackPurgeForeignMounts: another filesystem mounted at the root or
// inside the tree is refused and its content is never touched.
func TestAttackPurgeForeignMounts(t *testing.T) {
	requireRoot(t)
	t.Run("at root", func(t *testing.T) {
		e := newPurgeEnv(t)
		mountForTest(t, "halvo-purge-test", e.root, "tmpfs", 0)
		mkTree(t, e.root, map[string]string{"tmpfs-file": "keep"})
		for _, keep := range []bool{false, true} {
			_, _, err := Purge(context.Background(), e.parent, purgeRootName, PurgeCursor{}, PurgeBudget{}, PurgeOptions{KeepRoot: keep})
			wantError(t, err, ErrOutsideRoot)
		}
		if b, err := readFixtureFile(filepath.Join(e.root, "tmpfs-file")); err != nil || string(b) != "keep" {
			t.Fatal("foreign mount touched", err)
		}
	})
	t.Run("inside tree", func(t *testing.T) {
		e := newPurgeEnv(t)
		mkTree(t, e.root, map[string]string{"sub/.keep": "", "other": "x"})
		sub := filepath.Join(e.root, "sub")
		mountForTest(t, "halvo-purge-test", sub, "tmpfs", 0)
		mkTree(t, sub, map[string]string{"tmpfs-file": "keep"})
		must(t, os.Chmod(sub, 0)) // a chmod fix must not reach the foreign mount either
		_, _, err := purgeUntilError(e, PurgeOptions{})
		wantError(t, err, ErrOutsideRoot)
		var st unix.Stat_t
		must(t, unix.Stat(sub, &st))
		if st.Mode&0o777 != 0 {
			t.Fatal("chmod reached the foreign mount", st.Mode)
		}
		if b, err := readFixtureFile(filepath.Join(sub, "tmpfs-file")); err != nil || string(b) != "keep" {
			t.Fatal("foreign mount touched", err)
		}
		mounts, err := os.ReadFile("/proc/self/mountinfo")
		must(t, err)
		if !strings.Contains(string(mounts), " "+sub+" ") {
			t.Fatal("purge unmounted the inner mount")
		}
	})
}
