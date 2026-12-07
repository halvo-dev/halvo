package legacyvolume

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/halvo/halvo/internal/shared/ids"
)

// fakeMounts is a mutable mountinfo: Unmount drops the last entry at the
// target, like umount(2) of the top mount.
type fakeMounts struct{ lines []string }

func (f *fakeMounts) open() (io.ReadCloser, error) {
	return io.NopCloser(strings.NewReader(strings.Join(f.lines, ""))), nil
}

func (f *fakeMounts) unmount(target string) {
	for i := len(f.lines) - 1; i >= 0; i-- {
		if strings.Fields(f.lines[i])[4] == target {
			f.lines = slices.Delete(f.lines, i, i+1)
			return
		}
	}
}

// fakeLoop adds /dev/loopN with minor N and a backing file to a fake sysfs.
func fakeLoop(t *testing.T, sys string, n, backing string) {
	t.Helper()
	dev := filepath.Join(sys, "block", "loop"+n)
	if err := os.MkdirAll(filepath.Join(dev, "loop"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dev, "loop", "backing_file"), []byte(backing+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(sys, "dev", "block"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../../devices/virtual/block/loop"+n, filepath.Join(sys, "dev", "block", "7:"+n)); err != nil {
		t.Fatal(err)
	}
}

// detachRunner records losetup calls; --detach clears the backing file in
// the fake sysfs like the kernel does once the device is free.
type detachRunner struct {
	sys   string
	calls [][]string
}

func (r *detachRunner) Run(_ context.Context, argv []string) ([]byte, error) {
	r.calls = append(r.calls, argv)
	if len(argv) == 3 && argv[1] == "--detach" {
		_ = os.Remove(filepath.Join(r.sys, "block", filepath.Base(argv[2]), "loop", "backing_file"))
	}
	return nil, nil
}

type detachFixture struct {
	mounts *fakeMounts
	runner *detachRunner
	log    *bytes.Buffer
	h      Host
	// unmounted lists every umount(2) target in order.
	unmounted []string
}

func newDetachFixture(t *testing.T, lines ...string) *detachFixture {
	t.Helper()
	sys := t.TempDir()
	f := &detachFixture{mounts: &fakeMounts{lines: lines}, runner: &detachRunner{sys: sys}, log: &bytes.Buffer{}}
	f.h = Host{Runner: f.runner, SysfsRoot: sys, Mountinfo: f.mounts.open,
		Unmount: func(target string) error {
			f.unmounted = append(f.unmounted, target)
			f.mounts.unmount(target)
			return nil
		},
		Logger: slog.New(slog.NewTextHandler(f.log, nil))}
	return f
}

const servers = "/var/lib/halvo/servers"

// loopFS is the servers filesystem on /dev/loop0.
const loopFS = "40 22 7:0 / /var/lib/halvo rw,nosuid,nodev shared:2 - xfs /dev/loop0 rw,prjquota\n"

// A data root on a loop-backed filesystem (an image mounted as the servers
// filesystem, an LXC rootfs on a raw image, the D37 test filesystems, the
// E2E run root) gives every quota self bind mount on <servers-dir>/<id> the
// loop device as its mountinfo source. That bind exposes a subdirectory of
// the filesystem (root field != "/"); a SPEC-0002 loop volume is the whole
// image filesystem mounted on the data directory (root field "/"). Only the
// latter is a legacy volume (§ Behavior 4 detection b). The device is the
// kernel's device number (review F3), not the mount source string.
func TestDetectLoopVolumes(t *testing.T) {
	id := func() string { return ids.New(ids.Server) }
	bound, legacy, uuid, sdb, deleted, fakeSource, stacked := id(), id(), id(), id(), id(), id(), id()
	at := func(id string) string { return servers + "/" + id }
	mountinfo := "22 1 8:1 / / rw,relatime shared:1 - ext4 /dev/sda1 rw\n" + loopFS +
		"41 40 7:0 /servers/" + bound + " " + at(bound) + " rw,nosuid,nodev shared:2 - xfs /dev/loop0 rw,prjquota\n" +
		"42 40 7:3 / " + at(legacy) + " rw,nosuid,nodev shared:3 - ext4 /dev/loop3 rw\n" +
		// A loop filesystem mounted through a udev symlink is still a loop volume.
		"43 40 7:4 / " + at(uuid) + " rw,nosuid,nodev shared:4 - ext4 /dev/disk/by-uuid/0f3c rw\n" +
		// Root "/" of a non-loop device: no loop volume.
		"44 40 8:16 / " + at(sdb) + " rw,nosuid,nodev shared:5 - ext4 /dev/sdb rw\n" +
		// A bind whose directory was deleted.
		"45 40 7:0 /servers/" + deleted + "//deleted " + at(deleted) + " rw,nosuid,nodev shared:2 - xfs /dev/loop0 rw,prjquota\n" +
		// A /dev/loopN source string on a non-loop device number.
		"46 40 8:32 / " + at(fakeSource) + " rw,nosuid,nodev shared:6 - ext4 /dev/loop9 rw\n" +
		// A legacy volume with a bind of its own root stacked on top.
		"47 40 7:5 / " + at(stacked) + " rw,nosuid,nodev shared:7 - ext4 /dev/loop5 rw\n" +
		"48 47 7:5 / " + at(stacked) + " rw,nosuid,nodev shared:7 - ext4 /dev/loop5 rw\n"
	h := Host{Mountinfo: (&fakeMounts{lines: strings.SplitAfter(mountinfo, "\n")}).open}
	got, err := Detect(context.Background(), h, t.TempDir(), servers, []string{bound, legacy, uuid, sdb, deleted, fakeSource, stacked}, nil)
	if err != nil {
		t.Fatal(err)
	}
	var loop []string
	for _, l := range got {
		if l.LoopMounted {
			loop = append(loop, l.ServerID)
		}
	}
	want := []string{legacy, uuid, stacked}
	slices.Sort(want)
	if !slices.Equal(loop, want) || len(got) != len(want) {
		t.Fatalf("detected %+v, want loop mounted %v", got, want)
	}
}

// DetachFromDataDir must leave a quota self bind on a loop-backed servers
// filesystem alone: unmounting it drops the data directory's nosuid,nodev
// bind, and detaching its device would detach the loop device backing the
// whole servers filesystem.
func TestDetachFromDataDirKeepsSelfBindOnLoopBackedServersDir(t *testing.T) {
	data := servers + "/" + ids.New(ids.Server)
	f := newDetachFixture(t, loopFS, "41 40 7:0 /servers/"+filepath.Base(data)+" "+data+" rw,nosuid,nodev shared:2 - xfs /dev/loop0 rw,prjquota\n")
	fakeLoop(t, f.h.SysfsRoot, "0", "/srv/halvo-data.img")
	if err := DetachFromDataDir(context.Background(), f.h, data, "/var/lib/halvo/volumes/x.img"); err != nil {
		t.Fatal(err)
	}
	if len(f.unmounted) != 0 || len(f.runner.calls) != 0 {
		t.Fatalf("self bind touched: unmounted %v, ran %v", f.unmounted, f.runner.calls)
	}
}

// The server's own image, mounted only on its data directory: unmounted
// and detached.
func TestDetachFromDataDirDetachesTheServersImage(t *testing.T) {
	id := ids.New(ids.Server)
	data, image := servers+"/"+id, "/var/lib/halvo/volumes/"+id+".img"
	f := newDetachFixture(t, loopFS, "42 40 7:3 / "+data+" rw,nosuid,nodev shared:3 - ext4 /dev/loop3 rw\n")
	fakeLoop(t, f.h.SysfsRoot, "3", image)
	if err := DetachFromDataDir(context.Background(), f.h, data, image); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(f.unmounted, []string{data}) || len(f.runner.calls) != 1 || !slices.Equal(f.runner.calls[0], []string{"losetup", "--detach", "/dev/loop3"}) {
		t.Fatalf("unmounted %v, ran %v", f.unmounted, f.runner.calls)
	}
}

// Review F2: a root-"/" loop mount on the data directory whose device is
// not the server's image, or is still mounted elsewhere, is unmounted from
// the data directory but never detached, and the refusal is logged.
func TestDetachFromDataDirRefusesForeignOrSharedLoopDevices(t *testing.T) {
	id := ids.New(ids.Server)
	data, image := servers+"/"+id, "/var/lib/halvo/volumes/"+id+".img"
	for name, tc := range map[string]struct {
		backing string
		extra   string
		reason  string
	}{
		"other image":           {backing: "/var/lib/halvo/volumes/" + ids.New(ids.Server) + ".img", reason: "not the server's legacy image"},
		"operator image":        {backing: "/srv/disk.img", reason: "not the server's legacy image"},
		"deleted image":         {backing: image + " (deleted)", reason: "not the server's legacy image"},
		"servers filesystem":    {backing: "/srv/halvo-data.img", extra: "50 22 7:3 / /mnt/other rw - ext4 /dev/loop3 rw\n", reason: "not the server's legacy image"},
		"own image, mounted 2x": {backing: image, extra: "50 22 7:3 / /mnt/other rw - ext4 /dev/loop3 rw\n", reason: "still mounted at /mnt/other"},
	} {
		t.Run(name, func(t *testing.T) {
			lines := []string{loopFS}
			if tc.extra != "" {
				lines = append(lines, tc.extra)
			}
			f := newDetachFixture(t, append(lines, "42 40 7:3 / "+data+" rw,nosuid,nodev shared:3 - ext4 /dev/loop3 rw\n")...)
			fakeLoop(t, f.h.SysfsRoot, "3", tc.backing)
			if err := DetachFromDataDir(context.Background(), f.h, data, image); err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(f.unmounted, []string{data}) || len(f.runner.calls) != 0 {
				t.Fatalf("unmounted %v, ran %v", f.unmounted, f.runner.calls)
			}
			if !strings.Contains(f.log.String(), "not detached") || !strings.Contains(f.log.String(), tc.reason) {
				t.Fatalf("refusal not logged with %q: %s", tc.reason, f.log.String())
			}
		})
	}
}

// Review N2: a legacy volume with a bind of its own root stacked on the
// data directory: both are unmounted, the device is detached once, after
// its last mount is gone.
func TestDetachFromDataDirStackedBindOfLegacyRoot(t *testing.T) {
	id := ids.New(ids.Server)
	data, image := servers+"/"+id, "/var/lib/halvo/volumes/"+id+".img"
	f := newDetachFixture(t, loopFS,
		"47 40 7:5 / "+data+" rw,nosuid,nodev shared:7 - ext4 /dev/loop5 rw\n",
		"48 47 7:5 / "+data+" rw,nosuid,nodev shared:7 - ext4 /dev/loop5 rw\n")
	fakeLoop(t, f.h.SysfsRoot, "5", image)
	if err := DetachFromDataDir(context.Background(), f.h, data, image); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(f.unmounted, []string{data, data}) || len(f.runner.calls) != 1 || !slices.Equal(f.runner.calls[0], []string{"losetup", "--detach", "/dev/loop5"}) {
		t.Fatalf("unmounted %v, ran %v", f.unmounted, f.runner.calls)
	}
}

// A data directory whose umount never takes effect fails instead of
// spinning.
func TestDetachFromDataDirIsBounded(t *testing.T) {
	id := ids.New(ids.Server)
	data := servers + "/" + id
	f := newDetachFixture(t, "42 40 7:3 / "+data+" rw - ext4 /dev/loop3 rw\n")
	f.h.Unmount = func(string) error { return nil }
	if err := DetachFromDataDir(context.Background(), f.h, data, "/x.img"); err == nil {
		t.Fatal("no error for a mount that never goes away")
	}
}

// Review R1: only ENOENT and ENOTDIR mean "no image". Any other error on
// the image path (here ELOOP from a symlink loop, which fails for root
// too) lists the server as ImageUnknown and is logged, so an existing
// migration row is kept (fail closed).
func TestDetectImageErrors(t *testing.T) {
	dir := t.TempDir()
	missing := filepath.Join(dir, "missing")
	notDir := filepath.Join(dir, "file")
	if err := os.WriteFile(notDir, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	loop := filepath.Join(dir, "loop")
	if err := os.Symlink("loop", loop); err != nil {
		t.Fatal(err)
	}
	id := ids.New(ids.Server)
	for volumeDir, unknown := range map[string]bool{missing: false, notDir: false, loop: true} {
		f := newDetachFixture(t)
		got, err := Detect(context.Background(), f.h, volumeDir, servers, []string{id}, nil)
		if err != nil {
			t.Fatal(volumeDir, err)
		}
		if !unknown {
			if len(got) != 0 || f.log.Len() != 0 {
				t.Fatalf("%s: listed %+v, log %s", volumeDir, got, f.log.String())
			}
			continue
		}
		if len(got) != 1 || !got[0].ImageUnknown || !got[0].Uncertain() || !strings.Contains(f.log.String(), "image state unknown") {
			t.Fatalf("%s: listed %+v, log %s", volumeDir, got, f.log.String())
		}
	}
}

// Review R2: the detach re-reads the binding right before losetup; a
// device that now backs another file is left attached.
func TestUnmountRechecksTheBackingFile(t *testing.T) {
	id := ids.New(ids.Server)
	image := "/var/lib/halvo/volumes/" + id + ".img"
	for backing, detached := range map[string]bool{image: true, "/var/lib/halvo/volumes/" + ids.New(ids.Server) + ".img": false} {
		f := newDetachFixture(t)
		fakeLoop(t, f.h.SysfsRoot, "6", backing)
		if err := (Mounted{h: f.h, Device: "/dev/loop6", image: image}).Unmount(context.Background()); err != nil {
			t.Fatal(err)
		}
		if got := len(f.runner.calls) == 1; got != detached {
			t.Fatalf("backing %s: ran %v", backing, f.runner.calls)
		}
		if !detached && !strings.Contains(f.log.String(), "backing file changed") {
			t.Fatalf("refusal not logged: %s", f.log.String())
		}
	}
}
