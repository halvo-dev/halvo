//go:build linux && halvo_root

package platform

import (
	"errors"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/halvo/halvo/internal/daemon/platform/config"
	"golang.org/x/sys/unix"
)

// The first UID of a Docker with userns-remap: the owner of the image's files
// and root in the containers of the servers.
const remappedRoot = 100000

func replaceContainerRoot(t *testing.T, root string) {
	t.Helper()
	saved := containerRoot
	t.Cleanup(func() { containerRoot = saved })
	containerRoot = root
}

func remountReadOnly(t *testing.T, root string) {
	t.Helper()
	if err := errors.Join(unix.Mount(root, root, "", unix.MS_BIND, ""), unix.Mount("", root, "", unix.MS_BIND|unix.MS_REMOUNT|unix.MS_RDONLY, "")); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = unix.Unmount(root, unix.MNT_DETACH) })
}

type owners map[string][2]uint32

// ownersOf reads the owner of every path without following a symlink.
func ownersOf(t *testing.T, base string, paths ...string) owners {
	t.Helper()
	got := owners{}
	for _, p := range paths {
		var st unix.Stat_t
		if err := unix.Lstat(filepath.Join(base, p), &st); err != nil {
			t.Fatalf("%s: %v", p, err)
		}
		got[p] = [2]uint32{st.Uid, st.Gid}
	}
	return got
}

// shiftedRoot makes the root directory of an image as Docker unpacks it with
// userns-remap, with the data of a server mounted into it. All of it is on one
// file system, so neither the device nor the UID tells them apart.
func shiftedRoot(t *testing.T) (base, root string) {
	t.Helper()
	base = t.TempDir()
	if err := unix.Mount("tmpfs", base, "tmpfs", 0, "mode=0755"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = unix.Unmount(base, unix.MNT_DETACH) })
	root = filepath.Join(base, "root")
	var err error
	for _, dir := range []string{
		"root/etc/halvo", "root/usr/lib/halvo", "root/var/lib/halvod", "root/var/lib/docker", "root/home/nonroot",
		"data/servers/one", "volume/deep",
	} {
		err = errors.Join(err, os.MkdirAll(filepath.Join(base, dir), 0o755)) //nolint:gosec // test directory
	}
	for _, file := range []string{"root/.dockerenv", "root/usr/lib/halvo/restic", "root/usr/lib/halvo/other", "data/servers/one/world", "data/servers/one/restic"} {
		err = errors.Join(err, os.WriteFile(filepath.Join(base, file), nil, 0o600))
	}
	all, openErr := os.OpenRoot(base)
	if openErr != nil {
		t.Fatal(openErr)
	}
	defer func() { _ = all.Close() }()
	err = errors.Join(err, fs.WalkDir(all.FS(), ".", func(path string, _ fs.DirEntry, err error) error {
		if err != nil || path == "." {
			return err
		}
		return all.Lchown(path, remappedRoot, remappedRoot)
	}))
	// Another user of the image, and a directory with another group.
	err = errors.Join(err,
		os.Chown(filepath.Join(root, "home/nonroot"), remappedRoot+65532, remappedRoot+65532),
		os.Chown(filepath.Join(root, "usr/lib"), remappedRoot, remappedRoot+50),
		os.Symlink("../var/lib/halvod/servers", filepath.Join(root, "etc/link")),
		os.Lchown(filepath.Join(root, "etc/link"), remappedRoot, remappedRoot),
		unix.Mount(filepath.Join(base, "data"), filepath.Join(root, "var/lib/halvod"), "", unix.MS_BIND, ""),
		unix.Mount(filepath.Join(base, "volume"), filepath.Join(root, "var/lib/docker"), "", unix.MS_BIND, ""),
	)
	if err != nil {
		t.Fatal(err)
	}
	return base, root
}

// The directories of the image and the file halvod names go back to root. The data of the servers keeps
// its owner, whether a mount or a symlink leads to it, and so does everything
// that is not a directory of the image's root user.
//
// Task: TASK-0699 AC-02, AC-03
// SPEC-0017 D14
func TestRootAttackReclaimRoot(t *testing.T) {
	base, root := shiftedRoot(t)
	if err := reclaimRoot(root, imageRestic, "var/lib/halvod/servers/one/restic", "etc/link"); err != nil {
		t.Fatal(err)
	}
	const r = remappedRoot
	want := owners{
		"root": {}, "root/etc": {}, "root/etc/halvo": {}, "root/usr": {}, "root/usr/lib/halvo": {}, "root/var": {}, "root/var/lib": {}, "root/home": {},
		"root/usr/lib":              {0, r + 50},
		"root/home/nonroot":         {r + 65532, r + 65532},
		"root/usr/lib/halvo/restic": {},
		"root/usr/lib/halvo/other":  {r, r},
		// Named, but mounted or a symlink.
		"data/servers/one/restic": {r, r},
		"root/etc/link":           {r, r},
		// Mounted into the root directory, and as the host sees them.
		"root/var/lib/halvod": {r, r}, "root/var/lib/halvod/servers/one": {r, r}, "root/var/lib/docker": {r, r}, "root/var/lib/docker/deep": {r, r},
		"data": {r, r}, "data/servers": {r, r}, "data/servers/one": {r, r}, "data/servers/one/world": {r, r}, "volume": {r, r}, "volume/deep": {r, r},
	}
	var paths []string
	for p := range want {
		paths = append(paths, p)
	}
	if got := ownersOf(t, base, paths...); !maps.Equal(got, want) {
		t.Errorf("owners\n%v, want\n%v", got, want)
	}
}

// Without userns-remap the root directory is root's, and nothing below it
// changes, not even a directory of another user.
//
// Task: TASK-0699 AC-03
// SPEC-0017 D14
func TestRootReclaimRootLeavesRootAlone(t *testing.T) {
	base, root := shiftedRoot(t)
	if err := os.Chown(root, 0, 0); err != nil {
		t.Fatal(err)
	}
	// On a read-only file system every write fails, also one to the same owner.
	remountReadOnly(t, root)
	if err := reclaimRoot(root); err != nil {
		t.Fatal(err)
	}
	if got := ownersOf(t, base, "root/etc"); got["root/etc"] != [2]uint32{remappedRoot, remappedRoot} {
		t.Errorf("etc: %v", got)
	}
}

// A read-only root file system ends the start with the option to remove, and
// the next start tries again.
//
// Task: TASK-0699 AC-04
// SPEC-0017 D14
func TestRootReclaimRootReadOnly(t *testing.T) {
	base, root := shiftedRoot(t)
	remountReadOnly(t, root)
	replaceContainerRoot(t, root)
	t.Setenv(config.DeploymentKey, config.DeploymentImage)
	err := PrepareImageRoot()
	if err == nil || !strings.Contains(err.Error(), "remove read_only: true (docker run --read-only)") || !strings.Contains(err.Error(), "userns-remap") {
		t.Fatalf("read-only: %v", err)
	}
	if got := ownersOf(t, base, "root"); got["root"][0] != remappedRoot {
		t.Errorf("the root directory changed: %v", got)
	}
}

// Only the image changes its root directory: not the service of a host, not a
// container without the switch, and not a host with the switch.
//
// Task: TASK-0699 AC-03
// SPEC-0017 D14
func TestRootPrepareImageRoot(t *testing.T) {
	for _, tc := range []struct {
		name, deployment string
		container        bool
		want             uint32
	}{
		{"image", config.DeploymentImage, true, 0},
		{"service", "", true, remappedRoot},
		{"test host", config.DeploymentTestHost, true, remappedRoot},
		{"image without a container", config.DeploymentImage, false, remappedRoot},
	} {
		t.Run(tc.name, func(t *testing.T) {
			base, root := shiftedRoot(t)
			if !tc.container {
				if err := os.Remove(filepath.Join(root, ".dockerenv")); err != nil {
					t.Fatal(err)
				}
			}
			replaceContainerRoot(t, root)
			t.Setenv(config.DeploymentKey, tc.deployment)
			if err := PrepareImageRoot(); err != nil {
				t.Fatal(err)
			}
			for p, o := range ownersOf(t, base, "root", "root/etc", "root/usr/lib/halvo/restic") {
				if o[0] != tc.want {
					t.Errorf("%s belongs to %d, want %d", p, o[0], tc.want)
				}
			}
		})
	}
}
