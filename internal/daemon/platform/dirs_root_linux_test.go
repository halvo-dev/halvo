//go:build linux && halvo_root

package platform

import (
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"golang.org/x/sys/unix"

	"github.com/halvo/halvo/internal/daemon/idmap"
	"github.com/halvo/halvo/internal/daemon/quota"
	"github.com/halvo/halvo/internal/daemon/store"
)

// tenantUID is a user that is neither root nor the daemon.
const tenantUID = 1000

// diskMount mounts a tmpfs, the operator's data disk.
func diskMount(t *testing.T, target string) string {
	t.Helper()
	mustMount(t, "tmpfs", target, "tmpfs", unix.MS_NOSUID|unix.MS_NODEV)
	t.Cleanup(func() { _ = unix.Unmount(target, unix.MNT_DETACH) })
	return target
}

// SPEC-0017 D13 with real owners and mounts: a link of root to another disk
// works, the quota probe runs on that disk, and a link that changes while the
// daemon runs counts only for the next start.
// Task: TASK-0583 AC-04
func TestDirLinksAsRoot(t *testing.T) {
	base := linkBase(t)
	disk := diskMount(t, filepath.Join(base, "disk"))
	target := mkdir(t, 0o700, disk, "halvo", "servers")
	link := symlink(t, target, base, "servers")
	c, dirs, err := ResolveDirs(runConfig(t, base))
	if err != nil {
		t.Fatal(err)
	}
	defer dirs.Close()
	if c.ServersDir != target || len(dirs.Links) != 1 {
		t.Fatalf("%s, links %v", c.ServersDir, dirs.Links)
	}
	if err = requireDirs(c, dirs); err != nil {
		t.Fatal(err)
	}

	db, err := store.Open(t.Context(), c.StateDir, 1)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	manager, report, err := quota.Detect(t.Context(), quota.Config{ServersDir: c.ServersDir, Owner: idmap.IDs{UID: tenantUID, GID: tenantUID}, Store: db, MinFreeBytes: 1})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = manager.Close() }()
	var st unix.Stat_t
	if err = unix.Stat(disk, &st); err != nil {
		t.Fatal(err)
	}
	if report.Device != st.Dev || report.Filesystem != "tmpfs" {
		t.Errorf("the quota probe ran on %+v, not on device %d", report, st.Dev)
	}

	other := mkdir(t, 0o700, base, "other")
	replaceLink(t, link, other, 0)
	if err = dirs.Unchanged(); err != nil || c.ServersDir != target {
		t.Errorf("after the link moved: %s, %v", c.ServersDir, err)
	}
	next, nextDirs, err := ResolveDirs(runConfig(t, base))
	if err != nil || next.ServersDir != other {
		t.Fatalf("the next start: %s, %v", next.ServersDir, err)
	}
	nextDirs.Close()
}

// replaceLink exchanges link for one to target of the user uid in one step.
func replaceLink(t *testing.T, link, target string, uid int) {
	t.Helper()
	if err := os.Symlink(target, link+".new"); err != nil {
		t.Fatal(err)
	}
	if err := os.Lchown(link+".new", uid, uid); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(link+".new", link); err != nil {
		t.Fatal(err)
	}
}

// Links that a tenant could have made or could change, and targets that the
// daemon cannot or must not use, fail the start with the path.
// Task: TASK-0583 AC-04, negative case 2
func TestRefusedDirLinksAsRoot(t *testing.T) {
	for name, tc := range map[string]struct {
		prepare func(t *testing.T, base string)
		want    []string
	}{
		"link of another user": {func(t *testing.T, base string) {
			replaceLink(t, filepath.Join(base, "servers"), mkdir(t, 0o700, base, "target"), tenantUID)
		}, []string{"/servers is owned by another user"}},
		"link in a directory of another user": {func(t *testing.T, base string) {
			symlink(t, mkdir(t, 0o700, base, "target"), mkdir(t, 0o755, base, "home"), "hop")
			if err := os.Chown(filepath.Join(base, "home"), tenantUID, tenantUID); err != nil {
				t.Fatal(err)
			}
			symlink(t, filepath.Join(base, "home", "hop"), base, "servers")
		}, []string{"/home/hop is in a directory owned by another user"}},
		"target of another user": {func(t *testing.T, base string) {
			target := mkdir(t, 0o700, base, "target")
			if err := os.Chown(target, tenantUID, tenantUID); err != nil {
				t.Fatal(err)
			}
			symlink(t, target, base, "servers")
		}, []string{"/target"}},
		"below /proc": {func(t *testing.T, base string) {
			symlink(t, "/proc/self/cwd", base, "servers")
		}, []string{"/proc"}},
		"read-only for the service": {func(t *testing.T, base string) {
			disk := diskMount(t, filepath.Join(base, "disk"))
			symlink(t, mkdir(t, 0o700, disk, "servers"), base, "servers")
			if err := unix.Mount("", disk, "", unix.MS_REMOUNT|unix.MS_RDONLY, ""); err != nil {
				t.Fatal(err)
			}
		}, []string{"/disk/servers", "read-only", "ReadWritePaths="}},
	} {
		t.Run(name, func(t *testing.T) {
			base := linkBase(t)
			tc.prepare(t, base)
			c, dirs, err := ResolveDirs(runConfig(t, base))
			if err == nil {
				err = requireDirs(c, dirs)
				dirs.Close()
			}
			if err == nil {
				t.Fatalf("accepted as %s", c.ServersDir)
			}
			for _, want := range append(tc.want, "--servers-dir") {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("%q does not say %q", err, want)
				}
			}
		})
	}
}

// A link that changes all the time is either refused or followed as it was
// checked: its owner and its target come from one descriptor. Without that the
// daemon would sooner or later take the target of a tenant's link.
// Task: TASK-0583 AC-04
func TestNoGapBetweenTheCheckOfALinkAndItsUse(t *testing.T) {
	base := linkBase(t)
	good, evil := mkdir(t, 0o700, base, "good"), mkdir(t, 0o700, base, "evil")
	link := symlink(t, good, base, "link")
	symlink(t, evil, base, "spare")
	if err := os.Lchown(filepath.Join(base, "spare"), tenantUID, tenantUID); err != nil {
		t.Fatal(err)
	}
	var stop atomic.Bool
	done := make(chan error, 1)
	go func() {
		for !stop.Load() {
			if err := unix.Renameat2(unix.AT_FDCWD, link, unix.AT_FDCWD, filepath.Join(base, "spare"), unix.RENAME_EXCHANGE); err != nil {
				done <- err
				return
			}
		}
		done <- nil
	}()
	followed, refused := 0, 0
	for range 20000 {
		r, err := resolveDir(link)
		switch {
		case err != nil:
			refused++
			continue
		case r.path != good:
			t.Errorf("followed the tenant's link to %s", r.path)
		}
		followed++
		_ = r.dir.Close()
	}
	stop.Store(true)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if followed == 0 || refused == 0 {
		t.Errorf("no exchange was seen: %d followed, %d refused", followed, refused)
	}
}
