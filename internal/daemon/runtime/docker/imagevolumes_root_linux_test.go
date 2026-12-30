//go:build linux && halvo_root

package docker

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"syscall"
	"testing"
	"time"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/accounts"
	"github.com/halvo/halvo/internal/daemon/idmap"
	"github.com/halvo/halvo/internal/daemon/mounts"
	"github.com/halvo/halvo/internal/daemon/testfs"
	"github.com/halvo/halvo/internal/shared/ids"
	"golang.org/x/sys/unix"
)

// linkedVolumesDockerfile is an image whose volume paths go through its
// symlinks. Some of them lead through a place where Halvo has a mount and end
// outside of it. The tests add the VOLUME line.
const linkedVolumesDockerfile = `FROM halvo/test-installer:m2
RUN ln -sfn /run /var/run && ln -s /opt/maps /v && ln -s /home/container /data && ln -s /mnt/server /inst \
 && mkdir -p /srv/x /home/container /opt/maps /mnt/server \
 && ln -s /srv/x /home/container/esc && ln -s ../../srv/x /opt/maps/esc && ln -s /srv/x /mnt/server/esc \
 && ln -s home/container/esc /dataesc && ln -s /opt/maps/esc /mapsesc && ln -s /mnt/server/esc /instesc
COPY keep /usr/local/bin/keep
`

// keepScript writes a file into the directory of its argument.
const keepScript = `#!/bin/ash
echo kept > "$1/file" && echo "Halvo test server ready"
while read -r line; do [ "$line" = stop ] && exit 0; done
`

// volumeImages builds an image for each volume path and allows them.
func (n *eggNode) volumeImages(volumes ...string) map[string]string {
	n.t.Helper()
	images, tags := map[string]string{}, []string{}
	for i, volume := range volumes {
		dir, tag := n.t.TempDir(), fmt.Sprintf("halvo/test-linked-volume:task-0558-%d", i)
		for name, content := range map[string]string{"Dockerfile": linkedVolumesDockerfile + "VOLUME " + volume + "\n", "keep": keepScript} {
			if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o755); err != nil { //nolint:gosec // a program on purpose
				n.t.Fatal(err)
			}
		}
		if err := buildTagged(n.t.Context(), n.r.client, dir, tag, []string{"Dockerfile", "keep"}); err != nil {
			n.t.Fatal(err)
		}
		images[volume], tags = tag, append(tags, tag)
	}
	n.allow(tags...)
	return images
}

// kept checks the file that keepScript wrote on the host.
func kept(t *testing.T, path string, uid int) {
	t.Helper()
	b, err := os.ReadFile(path) //nolint:gosec // test file
	if err != nil || string(b) != "kept\n" {
		t.Errorf("%s: %q %v", path, b, err)
		return
	}
	info, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := int(info.Sys().(*syscall.Stat_t).Uid); got != uid {
		t.Errorf("%s belongs to %d, want %d", path, got, uid)
	}
}

// A volume path of an image that leads to the target of an admin mount through
// a symlink does not hide the mount: what the server writes is on the host
// after the stop. One that leads into a mount is refused, and no directory of
// root appears on the host.
//
// Task: TASK-0558 AC-02
// Threat: T-C12
func TestRootAttackImageVolumeAtAnAdminMount(t *testing.T) {
	n := newEggNode(t)
	mapping, err := idmap.Detect(t.Context(), n.r, "/etc/subuid", "/etc/subgid", "dockremap")
	if err != nil {
		t.Fatal(err)
	}
	images := n.volumeImages("/var/run/app", "/v/x/y", "/mapsesc/a/b")
	base, root := hostDir(t), testfs.Filesystem(t, testfs.Tmpfs, 0)
	mountDir(t, root, 0o755, 0, 0)
	staging := filepath.Join(base, "state")
	stager, err := mounts.New(mounts.Config{Roots: []string{root}, StagingDir: staging, SharedFS: []string{base}, Container: mounts.ContainerIdentity(containerIDs, mapping)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = unix.Unmount(staging, unix.MNT_DETACH) })
	n.withMounts(stager)
	before := n.dockerVolumes()
	server := func(image, target string) (*daemonv1.ServerSpec, string) {
		spec, source := plainSpec(256), filepath.Join(root, ids.New(ids.Mount))
		mountDir(t, source, 0o750, n.host.UID, n.host.GID)
		spec.Image, spec.StartupArgv, spec.CrashPolicy = image, []string{"/usr/local/bin/keep", target}, &daemonv1.CrashPolicy{}
		spec.Mounts = []*daemonv1.Mount{{MountId: ids.New(ids.Mount), SourcePath: source, TargetPath: target}}
		n.succeed(spec, "create")
		return spec, source
	}

	spec, source := server(images["/var/run/app"], "/var/run/app")
	if skipped := n.succeed(spec, "start").GetSkippedMounts(); len(skipped) != 0 {
		t.Errorf("skipped %v", skipped)
	}
	if now := n.dockerVolumes(); !slices.Equal(now, before) {
		t.Errorf("volumes %q, before %q", now, before)
	}
	pid := n.inspect(spec.GetServerId()).State.Pid
	for _, options := range containerMounts(t, pid, "/run/app") {
		for _, want := range []string{"nosuid", "nodev", "noexec"} {
			if !slices.Contains(options, want) {
				t.Errorf("a mount at /run/app without %s: %v", want, options)
			}
		}
	}
	n.succeed(spec, "stop")
	kept(t, filepath.Join(source, "file"), n.host.UID)

	for _, volume := range []string{"/v/x/y", "/mapsesc/a/b"} {
		spec, source = server(images[volume], "/opt/maps")
		if got := n.wait(n.submit(spec, cmd("start", spec.GetServerId(), 1, false)), time.Minute); got.ErrorCode != "image_not_allowed" {
			t.Errorf("start with the volume path %s inside the mount: %+v", volume, got)
		}
		if found := names(t, source); len(found) != 0 {
			t.Errorf("%s: on the host: %q", volume, found)
		}
	}
	noLook(t, n.r)
}

// The same for the server's own files, which need no admin mount: neither the
// start nor an installer lets the image create a directory of root among them
// or follow a symlink of the server's users.
//
// Task: TASK-0558 AC-02
// Threat: T-C12
func TestRootAttackImageVolumeInTheDataDirectory(t *testing.T) {
	n := newEggNode(t)
	images := n.volumeImages("/data", "/data/b/c", "/data/a/apk", "/dataesc/a/b", "/inst", "/inst/b/c", "/instesc/a/b")
	before := n.dockerVolumes()

	spec := plainSpec(256)
	id := spec.GetServerId()
	spec.Image, spec.StartupArgv, spec.CrashPolicy = images["/data"], []string{"/usr/local/bin/keep", "/data"}, &daemonv1.CrashPolicy{}
	n.succeed(spec, "create")
	data := n.volumes.Mountpoint(id)
	link := filepath.Join(data, "a")
	if err := errors.Join(os.Symlink("/etc", link), os.Lchown(link, n.host.UID, n.host.GID)); err != nil {
		t.Fatal(err)
	}
	n.succeed(spec, "start")
	n.succeed(spec, "stop")
	kept(t, filepath.Join(data, "file"), n.host.UID)
	files := names(t, data)
	for _, volume := range []string{"/data/b/c", "/data/a/apk", "/dataesc/a/b"} {
		spec.Generation++
		spec.Image = images[volume]
		if got := n.wait(n.submit(spec, cmd("start", id, spec.GetGeneration(), false)), time.Minute); got.ErrorCode != "image_not_allowed" {
			t.Errorf("%s: start %+v", volume, got)
		}
		if now := names(t, data); !slices.Equal(now, files) {
			t.Errorf("%s: files %q → %q", volume, files, now)
		}
	}

	spec.Image = images["/data"]
	for _, volume := range []string{"/inst", "/inst/b/c", "/instesc/a/b"} {
		spec.Install = &daemonv1.InstallSpec{Image: images[volume], Shell: daemonv1.InstallShell_INSTALL_SHELL_ASH, Script: "echo kept > /inst/installed\n", TimeoutSeconds: 120}
		spec.Generation++
		want := map[string]string{"/inst/b/c": "image_not_allowed", "/instesc/a/b": "image_not_allowed"}[volume]
		if got := n.wait(n.submit(spec, cmd("install", id, spec.GetGeneration(), true)), 2*time.Minute); got.ErrorCode != want {
			t.Errorf("%s: install %+v, want %q", volume, got, want)
		}
		if volume == "/inst" {
			// The fixup gave the file to the server's user.
			kept(t, filepath.Join(data, "installed"), n.host.UID)
			files = names(t, data)
		} else if now := names(t, data); !slices.Equal(now, files) {
			t.Errorf("%s: files %q → %q", volume, files, now)
		}
	}
	if now := n.dockerVolumes(); !slices.Equal(now, before) {
		t.Errorf("volumes %q, before %q", now, before)
	}
	noLook(t, n.r)
}

// An image leads a file that the daemon mounts, the machine ID, into the
// directory of an admin mount or into the server's files. runc would create it
// there as root. The mount is skipped, and an image with a volume path, which is
// looked at anyway, is refused.
//
// Task: TASK-0558 AC-02
// Threat: T-C12
func TestRootAttackImageLeadsAFileIntoAMount(t *testing.T) {
	n := newEggNode(t)
	files, err := accounts.Write(t.TempDir(), 988, 988)
	if err != nil {
		t.Fatal(err)
	}
	n.r.config.Identity = files
	mapping, err := idmap.Detect(t.Context(), n.r, "/etc/subuid", "/etc/subgid", "dockremap")
	if err != nil {
		t.Fatal(err)
	}
	image := func(tag, lines string) string {
		dir := t.TempDir()
		for name, content := range map[string]string{"Dockerfile": "FROM halvo/test-installer:m2\nCOPY keep /usr/local/bin/keep\n" + lines, "keep": keepScript} {
			if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o755); err != nil { //nolint:gosec // a program on purpose
				t.Fatal(err)
			}
		}
		if err := buildTagged(t.Context(), n.r.client, dir, tag, []string{"Dockerfile", "keep"}); err != nil {
			t.Fatal(err)
		}
		return tag
	}
	inMaps := image("halvo/test-linked-file:task-0558-0", "RUN mkdir -p /maps /srv && touch /srv/mid && ln -s /srv/mid /maps/mid && ln -sf ../maps/mid /etc/machine-id\n")
	inData := image("halvo/test-linked-file:task-0558-1", "RUN mkdir -p /home/container && ln -sf /home/container/mid /etc/machine-id\nVOLUME /x\n")
	n.allow(inMaps, inData)
	base, root := hostDir(t), testfs.Filesystem(t, testfs.Tmpfs, 0)
	mountDir(t, root, 0o755, 0, 0)
	source, staging := filepath.Join(root, "maps"), filepath.Join(base, "state")
	mountDir(t, source, 0o750, n.host.UID, n.host.GID)
	stager, err := mounts.New(mounts.Config{Roots: []string{root}, StagingDir: staging, SharedFS: []string{base}, Container: mounts.ContainerIdentity(containerIDs, mapping)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = unix.Unmount(staging, unix.MNT_DETACH) })
	n.withMounts(stager)

	spec := plainSpec(256)
	spec.Image, spec.StartupArgv, spec.CrashPolicy = inMaps, []string{"/usr/local/bin/keep", "/home/container"}, &daemonv1.CrashPolicy{}
	spec.Mounts = []*daemonv1.Mount{{MountId: ids.New(ids.Mount), SourcePath: source, TargetPath: "/maps"}}
	n.succeed(spec, "create")
	if skipped := n.succeed(spec, "start").GetSkippedMounts(); len(skipped) != 1 || skipped[0].GetReason() != mounts.ReasonInvalid {
		t.Errorf("skipped %v", skipped)
	}
	n.succeed(spec, "stop")
	if found := names(t, source); len(found) != 0 {
		t.Errorf("on the host: %q", found)
	}

	spec = plainSpec(256)
	spec.Image, spec.StartupArgv, spec.CrashPolicy = inMaps, []string{"/usr/local/bin/keep", "/home/container"}, &daemonv1.CrashPolicy{}
	n.succeed(spec, "create")
	before := names(t, n.volumes.Mountpoint(spec.GetServerId()))
	spec.Generation++
	spec.Image = inData
	if got := n.wait(n.submit(spec, cmd("start", spec.GetServerId(), spec.GetGeneration(), false)), time.Minute); got.ErrorCode != "image_not_allowed" {
		t.Errorf("start with the machine ID in the data directory: %+v", got)
	}
	if now := names(t, n.volumes.Mountpoint(spec.GetServerId())); !slices.Equal(now, before) {
		t.Errorf("files %q → %q", before, now)
	}
	noLook(t, n.r)
}
