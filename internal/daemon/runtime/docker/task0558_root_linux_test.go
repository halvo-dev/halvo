//go:build linux && halvo_root

package docker

import (
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/idmap"
	"github.com/halvo/halvo/internal/daemon/mounts"
	"github.com/halvo/halvo/internal/daemon/runtime"
	"github.com/halvo/halvo/internal/daemon/testfs"
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/client"
	"golang.org/x/sys/unix"
	"google.golang.org/protobuf/proto"
)

// SPEC-0017 D1: on cgroup v2 the OOM killer cannot be switched off; Docker
// drops the setting. The daemon never asks for it, and a server that exceeds
// its memory limit is killed, which is a crash.
//
// Task: TASK-0558 AC-01
func TestRootOOMKillerStaysOn(t *testing.T) {
	if _, err := os.Stat("/sys/fs/cgroup/cgroup.controllers"); err != nil {
		t.Fatal("cgroup v2 is required:", err)
	}
	n := newEggNode(t)
	asked, err := n.r.client.ContainerCreate(t.Context(), client.ContainerCreateOptions{Config: &container.Config{Image: "halvo/test-server:m1"}, HostConfig: &container.HostConfig{NetworkMode: "none", Resources: container.Resources{Memory: 64 << 20, OomKillDisable: new(true)}}})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		_, _ = n.r.client.ContainerRemove(t.Context(), asked.ID, client.ContainerRemoveOptions{Force: true})
	}()
	if insp, err := n.r.client.ContainerInspect(t.Context(), asked.ID, client.ContainerInspectOptions{}); err != nil || killerIsOff(insp.Container) {
		t.Fatalf("Docker switched the OOM killer off: %v, warnings %q", err, asked.Warnings)
	}

	spec := plainSpec(128)
	spec.CrashPolicy = &daemonv1.CrashPolicy{} // no restart after the kill
	id := spec.GetServerId()
	n.succeed(spec, "create")
	n.succeed(spec, "start")
	if killerIsOff(n.inspect(id)) {
		t.Fatal("the server runs without the OOM killer")
	}
	if err := n.m.Input(t.Context(), id, "alloc 256"); err != nil {
		t.Fatal(err)
	}
	gapOffline(t, n, id, daemonv1.ExitReason_EXIT_REASON_OOM_KILLED)
}

func killerIsOff(c container.InspectResponse) bool {
	return c.HostConfig.OomKillDisable != nil && *c.HostConfig.OomKillDisable
}

// succeed runs an action of the server to its end.
func (n *eggNode) succeed(spec *daemonv1.ServerSpec, action string) *daemonv1.StartOutcome {
	n.t.Helper()
	got := n.wait(n.submit(spec, cmd(action, spec.GetServerId(), spec.GetGeneration(), false)), 3*time.Minute)
	if got.ErrorCode != "" {
		n.t.Fatalf("%s: %+v", action, got)
	}
	var outcome daemonv1.StartOutcome
	if err := proto.Unmarshal(got.StartOutcome, &outcome); err != nil {
		n.t.Fatal(err)
	}
	return &outcome
}

// SPEC-0017 D6, T-C12: with the operator's consent a mount appears among the
// server's own files. Its mount point is created for the server's user and
// stays an empty directory outside the container. A symlink that a user of the
// server planted at the target or on the way to it gets no mount, neither there
// nor where it points.
//
// Task: TASK-0558 AC-02
func TestRootDataDirectoryMounts(t *testing.T) {
	n := newEggNode(t)
	mapping, err := idmap.Detect(t.Context(), n.r, "/etc/subuid", "/etc/subgid", "dockremap")
	if err != nil {
		t.Fatal(err)
	}
	base, root := hostDir(t), testfs.Filesystem(t, testfs.Tmpfs, 0)
	mountDir(t, root, 0o755, 0, 0)
	mountDir(t, filepath.Join(root, "maps"), 0o750, n.host.UID, n.host.GID)
	if err = os.WriteFile(filepath.Join(root, "maps", "world.txt"), []byte("map"), 0o644); err != nil { //nolint:gosec // test: the server reads it
		t.Fatal(err)
	}
	staging := filepath.Join(base, "state", "mounts")
	stager, err := mounts.New(mounts.Config{Roots: []string{root}, StagingDir: staging, SharedFS: []string{base}, Container: mounts.ContainerIdentity(containerIDs, mapping), DataTargets: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = unix.Unmount(staging, unix.MNT_DETACH) })
	n.withMounts(stager)

	spec := plainSpec(256)
	id := spec.GetServerId()
	targets := []string{"/home/container/maps/shared", "/home/container/link", "/home/container/dir/deep"}
	for _, target := range targets {
		spec.Mounts = append(spec.Mounts, &daemonv1.Mount{MountId: ids.New(ids.Mount), SourcePath: filepath.Join(root, "maps"), TargetPath: target})
	}
	n.succeed(spec, "create")
	data := n.volumes.Mountpoint(id)
	for link, to := range map[string]string{"link": "/etc", "dir": "/opt"} {
		if err = os.Symlink(to, filepath.Join(data, link)); err != nil {
			t.Fatal(err)
		}
	}
	for round := range 2 {
		outcome := n.succeed(spec, "start")
		var skipped []string
		for _, s := range outcome.GetSkippedMounts() {
			if s.GetReason() != mounts.ReasonInvalid {
				t.Errorf("reason %s", s.GetReason())
			}
			skipped = append(skipped, s.GetMountId())
		}
		if !slices.Equal(skipped, []string{spec.GetMounts()[1].GetMountId(), spec.GetMounts()[2].GetMountId()}) {
			t.Fatalf("round %d: skipped %v", round, outcome.GetSkippedMounts())
		}
		pid := n.inspect(id).State.Pid
		wantOptions(t, pid, targets[0], []string{"rw", "nosuid", "nodev", "noexec"}, nil)
		for _, point := range []string{"/home/container/link", "/etc", "/home/container/dir/deep", "/opt/deep", "/opt"} {
			if len(containerMounts(t, pid, point)) != 0 {
				t.Fatalf("a mount at %s", point)
			}
		}
		if got := n.console(id, "cat maps/shared/world.txt", "map"); got != "map" {
			t.Fatalf("the server reads %q", got)
		}
		// Outside the container the mount point is an empty directory of the
		// server's user.
		point := filepath.Join(data, "maps", "shared")
		entries, err := os.ReadDir(point)
		info, statErr := os.Stat(point)
		if err != nil || statErr != nil || len(entries) != 0 {
			t.Fatalf("mount point outside the container: %v %v %v", entries, err, statErr)
		}
		if st := info.Sys().(*syscall.Stat_t); int(st.Uid) != n.host.UID || int(st.Gid) != n.host.GID {
			t.Fatalf("mount point owned by %d:%d", st.Uid, st.Gid)
		}
		if round == 1 {
			// A user who deletes it takes the mount away from the running
			// server; the files of the mount stay.
			if err = os.Remove(point); err != nil {
				t.Fatal(err)
			}
			if len(containerMounts(t, pid, targets[0])) != 0 {
				t.Error("the mount outlived its mount point")
			}
			if b, err := os.ReadFile(filepath.Join(root, "maps", "world.txt")); err != nil || string(b) != "map" { //nolint:gosec // test: its own file
				t.Errorf("the source after that: %q %v", b, err)
			}
		}
		n.succeed(spec, "stop")
	}
}

const zoneReport = `#!/bin/ash
echo "Halvo test server ready"
while read -r line; do
  [ "$line" = stop ] && exit 0
  echo "zone $TZ offset $(date +%z)"
done
`

// A server runs in its own time zone, another one on the same node in the
// node's. An image without time zone data still starts: the name is in TZ, and
// the C library shows UTC. A zone that the node does not know fails the start.
//
// Task: TASK-0558 AC-03
func TestRootServerTimezone(t *testing.T) {
	n := newEggNode(t)
	zone, err := os.ReadFile("/usr/share/zoneinfo/Asia/Tokyo")
	if err != nil {
		t.Fatal("the host needs its time zone data (tzdata):", err)
	}
	const with, without = "halvo/test-zone:task-0558", "halvo/test-nozone:task-0558"
	const dockerfile = "FROM halvo/test-installer:m2\nCOPY report /usr/local/bin/report\n"
	for tag, file := range map[string]string{with: dockerfile + "COPY zone /usr/share/zoneinfo/Asia/Tokyo\n", without: dockerfile} {
		dir := t.TempDir()
		for name, content := range map[string]string{"Dockerfile": file, "report": zoneReport, "zone": string(zone)} {
			if err = os.WriteFile(filepath.Join(dir, name), []byte(content), 0o755); err != nil { //nolint:gosec // a program on purpose
				t.Fatal(err)
			}
		}
		if err = buildTagged(t.Context(), n.r.client, dir, tag, []string{"Dockerfile", "report", "zone"}); err != nil {
			t.Fatal(err)
		}
	}
	n.r.config.Timezone = "Europe/Berlin"
	n.allow(with, without)
	for _, c := range []struct{ image, zone, want string }{
		{with, "Asia/Tokyo", "zone Asia/Tokyo offset +0900"},
		{without, "Asia/Tokyo", "zone Asia/Tokyo offset +0000"},
		{with, "", "zone Europe/Berlin offset +0000"}, // no data for that one
		{with, "UTC", "zone UTC offset +0000"},
	} {
		spec := plainSpec(128)
		spec.Image, spec.StartupArgv, spec.Timezone = c.image, []string{"/usr/local/bin/report"}, new(c.zone)
		n.succeed(spec, "create")
		n.succeed(spec, "start")
		if got := n.console(spec.GetServerId(), "report", "zone "); got != c.want {
			t.Errorf("%s in %q: %q, want %q", c.image, c.zone, got, c.want)
		}
		environ, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(n.inspect(spec.GetServerId()).State.Pid), "environ"))
		if err != nil || strings.Count("\x00"+string(environ), "\x00TZ=") != 1 {
			t.Errorf("environment %q %v", environ, err)
		}
		n.succeed(spec, "stop")
	}
	if !runtime.KnownZone("Asia/Tokyo") || runtime.KnownZone("Mars/Base") {
		t.Error("the zones of the host")
	}
	spec := plainSpec(128)
	spec.Timezone = new("Mars/Base")
	n.succeed(spec, "create")
	if got := n.wait(n.submit(spec, cmd("start", spec.GetServerId(), 1, false)), time.Minute); got.ErrorCode != "daemon_timezone_unknown" {
		t.Errorf("start in an unknown zone: %+v", got)
	}
}
