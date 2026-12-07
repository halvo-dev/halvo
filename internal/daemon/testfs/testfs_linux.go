//go:build linux && halvo_root

// Package testfs creates the loop-backed test filesystems of SPEC-0004 D37
// for root tests (build tag halvo_root only; never part of halvod): XFS with
// prjquota, ext4 with project,quota and prjquota, ext4 without project, and
// tmpfs. Loop devices exist only in tests.
package testfs

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// Kinds of test filesystems.
const (
	XFS           = "xfs"
	XFSSmall      = "xfs-small"
	Ext4          = "ext4"
	Ext4NoProject = "ext4-no-project"
	Tmpfs         = "tmpfs"
)

func run(t *testing.T, name string, args ...string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.WithoutCancel(t.Context()), 60*time.Second)
	defer cancel()
	var command *exec.Cmd
	switch name {
	case "mkfs.xfs":
		command = exec.CommandContext(ctx, "mkfs.xfs", args...) // #nosec G204 -- root test only, constant executable, task-owned image after --.
	case "mkfs.ext4":
		command = exec.CommandContext(ctx, "mkfs.ext4", args...) // #nosec G204 -- root test only, constant executable, task-owned image after --.
	case "losetup":
		command = exec.CommandContext(ctx, "losetup", args...) // #nosec G204 -- root test only, task-owned image or loop device.
	case "dmsetup":
		command = exec.CommandContext(ctx, "dmsetup", args...) // #nosec G204 -- root test only, task-owned device-mapper device over a task-owned loop device.
	default:
		t.Fatalf("unexpected test executable: %s", name)
	}
	out, err := command.CombinedOutput()
	if err != nil {
		t.Fatalf("%s %v: %v: %s", name, args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// Filesystem mounts a fresh filesystem of kind (2 GiB, 512 MiB for
// xfs-small, or size when > 0) nosuid,nodev and returns its mount point;
// cleanup unmounts and detaches it. It fails, never skips, without root.
func Filesystem(t *testing.T, kind string, size int64) string {
	t.Helper()
	if os.Geteuid() != 0 {
		t.Fatal("halvo_root requires root")
	}
	dir := t.TempDir()
	mount := filepath.Join(dir, "mount")
	if err := os.Mkdir(mount, 0o700); err != nil {
		t.Fatal(err)
	}
	if kind == Tmpfs {
		if err := unix.Mount("tmpfs", mount, "tmpfs", unix.MS_NOSUID|unix.MS_NODEV, "size=256m,mode=0700"); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = unix.Unmount(mount, unix.MNT_DETACH) })
		return mount
	}
	image, err := os.CreateTemp(dir, "disk-") //nolint:forbidigo // a new loop-device image, not a replacement of an existing file
	if err != nil {
		t.Fatal(err)
	}
	if size <= 0 {
		size = 2 << 30
		if kind == XFSSmall {
			size = 512 << 20
		}
	}
	if err = image.Truncate(size); err != nil {
		t.Fatal(err)
	}
	if err = image.Close(); err != nil {
		t.Fatal(err)
	}
	fsType, opts := "ext4", "prjquota"
	switch kind {
	case XFS, XFSSmall:
		fsType = "xfs"
		run(t, "mkfs.xfs", "-f", "--", image.Name())
	case Ext4:
		run(t, "mkfs.ext4", "-F", "-q", "-O", "project,quota", "--", image.Name())
	case Ext4NoProject:
		run(t, "mkfs.ext4", "-F", "-q", "-O", "^project", "--", image.Name())
		opts = ""
	default:
		t.Fatal(kind)
	}
	loop := run(t, "losetup", "--find", "--show", "--", image.Name())
	t.Cleanup(func() { run(t, "losetup", "--detach", loop) })
	if err = unix.Mount(loop, mount, fsType, unix.MS_NOSUID|unix.MS_NODEV, opts); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		// Data directories carry their own self bind mounts.
		_ = unix.Unmount(mount, unix.MNT_DETACH)
	})
	return mount
}

// Delayed mounts a fresh 2 GiB filesystem of kind (XFS or Ext4) like
// Filesystem, but on a device-mapper delay target over the loop device that
// delays every write and flush by delay. It models a data filesystem whose
// disk is busy with unrelated writeback, where each sync waits (TASK-0274).
// Cleanup unmounts and removes both devices.
func Delayed(t *testing.T, kind string, delay time.Duration) string {
	t.Helper()
	if os.Geteuid() != 0 {
		t.Fatal("halvo_root requires root")
	}
	if delay < time.Millisecond {
		t.Fatalf("delay %v below the dm-delay resolution", delay)
	}
	dir := t.TempDir()
	mount := filepath.Join(dir, "mount")
	if err := os.Mkdir(mount, 0o700); err != nil {
		t.Fatal(err)
	}
	image, err := os.CreateTemp(dir, "disk-") //nolint:forbidigo // a new loop-device image, not a replacement of an existing file
	if err != nil {
		t.Fatal(err)
	}
	const size = 2 << 30
	if err = image.Truncate(size); err != nil {
		t.Fatal(err)
	}
	if err = image.Close(); err != nil {
		t.Fatal(err)
	}
	loop := run(t, "losetup", "--find", "--show", "--", image.Name())
	t.Cleanup(func() { run(t, "losetup", "--detach", loop) })
	name := "halvo-test-" + filepath.Base(dir)
	ms := strconv.FormatInt(delay.Milliseconds(), 10)
	// Reads undelayed; writes and flushes (the write device's table and the
	// flush device's table of dm-delay) delayed.
	table := fmt.Sprintf("0 %d delay %s 0 0 %s 0 %s %s 0 %s", size/512, loop, loop, ms, loop, ms)
	run(t, "dmsetup", "create", name, "--table", table)
	t.Cleanup(func() { run(t, "dmsetup", "remove", "--retry", name) })
	device := "/dev/mapper/" + name
	fsType, opts := "ext4", "prjquota"
	switch kind {
	case XFS:
		fsType = "xfs"
		run(t, "mkfs.xfs", "-f", "-K", "--", device)
	case Ext4:
		run(t, "mkfs.ext4", "-F", "-q", "-E", "nodiscard", "-O", "project,quota", "--", device)
	default:
		t.Fatal(kind)
	}
	if err = unix.Mount(device, mount, fsType, unix.MS_NOSUID|unix.MS_NODEV, opts); err != nil {
		t.Fatal(err)
	}
	// A plain unmount, not a lazy one: the delay device can only be removed
	// once the filesystem has released it.
	t.Cleanup(func() {
		if err := unix.Unmount(mount, 0); err != nil {
			t.Error(err)
		}
	})
	return mount
}

// Image creates an ext4 image of size at path for migration tests (the
// SPEC-0002 loop volume layout) and returns it unmounted.
func Image(t *testing.T, path string, size int64, owner string) {
	t.Helper()
	f, err := os.Create(path) //nolint:gosec // test path
	if err != nil {
		t.Fatal(err)
	}
	if err = f.Truncate(size); err != nil {
		t.Fatal(err)
	}
	_ = f.Close()
	args := []string{"-F", "-q", "-m", "0"}
	if owner != "" {
		args = append(args, "-E", "nodiscard,root_owner="+owner)
	}
	run(t, "mkfs.ext4", append(args, "--", path)...)
}

// Attach attaches an image read-write (test setup of a legacy volume).
// Cleanup detaches the device if it still backs image (a test whose
// migration fails before the detach, such as TestMigrationRefusals, left
// it attached); it runs before the image's temporary directory is removed.
func Attach(t *testing.T, image string) string {
	t.Helper()
	device := run(t, "losetup", "--find", "--show", "--", image)
	t.Cleanup(func() {
		b, err := os.ReadFile(filepath.Join("/sys/block", filepath.Base(device), "loop", "backing_file"))
		if err != nil || strings.TrimSpace(string(b)) != image {
			return
		}
		// A still mounted device is freed at its last unmount (autoclear).
		run(t, "losetup", "--detach", device)
	})
	return device
}

// Detach detaches a loop device.
func Detach(t *testing.T, device string) { t.Helper(); run(t, "losetup", "--detach", device) }
