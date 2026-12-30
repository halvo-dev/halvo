//go:build linux && halvo_root

package docker

import (
	"context"
	"errors"
	"os"
	"os/exec"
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
	"github.com/halvo/halvo/internal/daemon/server"
	"github.com/halvo/halvo/internal/daemon/testfs"
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/moby/moby/client"
	"golang.org/x/sys/unix"
	"google.golang.org/protobuf/proto"
)

func (n *eggNode) withMounts(m server.Mounter) {
	n.m.Close()
	n.o.Mounts = m
	manager, err := server.New(context.Background(), n.o)
	if err != nil {
		n.t.Fatal(err)
	}
	n.m = manager
}

func mountDir(t *testing.T, path string, mode os.FileMode, uid, gid int) {
	t.Helper()
	if err := os.MkdirAll(path, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
	if err := os.Chown(path, uid, gid); err != nil {
		t.Fatal(err)
	}
}

// containerMounts returns the per-mount options of every mount at point in
// the container's mount namespace (its /proc/self/mountinfo).
func containerMounts(t *testing.T, pid int, point string) [][]string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "mountinfo"))
	if err != nil {
		t.Fatal(err)
	}
	var out [][]string
	for line := range strings.SplitSeq(strings.TrimSpace(string(b)), "\n") {
		fields := strings.Fields(line)
		if len(fields) > 5 && fields[4] == point {
			out = append(out, strings.Split(fields[5], ","))
		}
	}
	return out
}

func wantOptions(t *testing.T, pid int, point string, want, absent []string) {
	t.Helper()
	got := containerMounts(t, pid, point)
	if len(got) != 1 {
		t.Fatalf("%s: %d mounts in the container", point, len(got))
	}
	for _, o := range want {
		if !slices.Contains(got[0], o) {
			t.Fatalf("%s: options %v lack %s", point, got[0], o)
		}
	}
	for _, o := range absent {
		if slices.Contains(got[0], o) {
			t.Fatalf("%s: options %v contain %s", point, got[0], o)
		}
	}
}

// AC-06 (SPEC-0011 D16, D31–D35): a server started with admin mounts sees
// the valid ones, below /mnt/ and elsewhere, with nosuid,nodev and ro
// (read-only) or noexec (writable) in its own /proc/self/mountinfo,
// non-recursively; read-only is enforced; every refused entry (symlinked
// source, source outside the roots, a forbidden target, a target in the data
// directory without the operator's consent, a container-writable parent, a
// writable mount on a Halvo filesystem) is absent from the container and
// reported in StartOutcome.skipped_mounts; the staging points are gone
// after the stop. Runs with and without userns-remap (the PR states which).
//
// Task: TASK-0558 AC-02
// AC: SPEC-0011 AC-06
func TestRootContainerMounts(t *testing.T) {
	n := newEggNode(t)
	mapping, err := idmap.Detect(t.Context(), n.r, "/etc/subuid", "/etc/subgid", "dockremap")
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("userns-remap: %v", mapping.Remapped)
	base := hostDir(t)
	roRoot := filepath.Join(base, "ro-root")
	mountDir(t, filepath.Join(roRoot, "maps", "sub"), 0o755, 0, 0)
	if err = os.WriteFile(filepath.Join(roRoot, "maps", "world.txt"), []byte("map"), 0o600); err != nil {
		t.Fatal(err)
	}
	// A submount inside the source must not reach the container (D31:
	// open_tree without AT_RECURSIVE, Docker NonRecursive).
	sub := testfs.Filesystem(t, testfs.Tmpfs, 0)
	if err = os.WriteFile(filepath.Join(sub, "hidden"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err = unix.Mount(sub, filepath.Join(roRoot, "maps", "sub"), "", unix.MS_BIND, ""); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = unix.Unmount(filepath.Join(roRoot, "maps", "sub"), unix.MNT_DETACH) })
	mountDir(t, filepath.Join(roRoot, "real", "x"), 0o755, 0, 0)
	if err = os.Symlink("real", filepath.Join(roRoot, "link")); err != nil {
		t.Fatal(err)
	}
	mountDir(t, filepath.Join(roRoot, "open", "src"), 0o755, 0, 0)
	mountDir(t, filepath.Join(roRoot, "open"), 0o777, 0, 0)
	mountDir(t, filepath.Join(roRoot, "same-fs"), 0o755, 0, 0)
	rwRoot := testfs.Filesystem(t, testfs.Tmpfs, 0)
	mountDir(t, rwRoot, 0o755, 0, 0)
	host, err := mapping.HostIDs(containerIDs)
	if err != nil {
		t.Fatal(err)
	}
	mountDir(t, filepath.Join(rwRoot, "data"), 0o750, host.UID, host.GID)
	staging := filepath.Join(base, "state", "mounts")
	stager, err := mounts.New(mounts.Config{Roots: []string{roRoot, rwRoot}, StagingDir: staging, SharedFS: []string{base}, Container: mounts.ContainerIdentity(containerIDs, mapping)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = unix.Unmount(staging, unix.MNT_DETACH) })
	n.withMounts(stager)

	m := func(source, target string, readOnly bool) *daemonv1.Mount {
		return &daemonv1.Mount{MountId: ids.New(ids.Mount), SourcePath: source, TargetPath: target, ReadOnly: readOnly}
	}
	ro := m(filepath.Join(roRoot, "maps"), "/mnt/maps", true)
	rw := m(filepath.Join(rwRoot, "data"), "/mnt/data", false)
	elsewhere := m(filepath.Join(roRoot, "real"), "/opt/shared/maps", true)
	skipped := map[string]*daemonv1.Mount{
		mounts.ReasonInvalid + ":symlink":  m(filepath.Join(roRoot, "link", "x"), "/mnt/link", true),
		mounts.ReasonInvalid + ":outside":  m(t.TempDir(), "/mnt/outside", true),
		mounts.ReasonNotAllowed + ":data":  m(filepath.Join(roRoot, "real"), "/home/container/real", true),
		mounts.ReasonInvalid + ":home":     m(filepath.Join(roRoot, "real"), "/home/container", true),
		mounts.ReasonInvalid + ":etc":      m(filepath.Join(roRoot, "real"), "/etc/passwd", true),
		mounts.ReasonInvalid + ":proc":     m(filepath.Join(roRoot, "real"), "/proc/sys", true),
		mounts.ReasonInvalid + ":parent":   m(filepath.Join(roRoot, "open", "src"), "/mnt/open", true),
		mounts.ReasonInvalid + ":dotdot":   m(roRoot+"/../../etc", "/mnt/etc", true),
		mounts.ReasonSharesFS + ":same-fs": m(filepath.Join(roRoot, "same-fs"), "/mnt/same", false),
	}
	spec := plainSpec(256)
	spec.Mounts = []*daemonv1.Mount{ro, rw, elsewhere}
	for _, s := range skipped {
		spec.Mounts = append(spec.Mounts, s)
	}
	id := spec.GetServerId()
	if got := n.wait(n.submit(spec, cmd("create", id, 1, false)), 3*time.Minute); got.ErrorCode != "" {
		t.Fatalf("create %+v", got)
	}
	got := n.wait(n.submit(spec, cmd("start", id, 1, false)), 2*time.Minute)
	if got.ErrorCode != "" {
		t.Fatalf("start %+v", got)
	}
	var outcome daemonv1.StartOutcome
	if err = proto.Unmarshal(got.StartOutcome, &outcome); err != nil {
		t.Fatal(err)
	}
	reported := map[string]string{}
	for _, s := range outcome.GetSkippedMounts() {
		reported[s.GetMountId()] = s.GetReason()
	}
	if len(reported) != len(skipped) {
		t.Fatalf("skipped_mounts %v", outcome.GetSkippedMounts())
	}
	for key, s := range skipped {
		if want, _, _ := strings.Cut(key, ":"); reported[s.GetMountId()] != want {
			t.Errorf("%s: reported %q", key, reported[s.GetMountId()])
		}
	}
	insp, err := n.r.client.ContainerInspect(t.Context(), "halvo-"+id, client.ContainerInspectOptions{})
	if err != nil {
		t.Fatal(err)
	}
	pid := insp.Container.State.Pid
	wantOptions(t, pid, "/mnt/maps", []string{"ro", "nosuid", "nodev"}, nil)
	wantOptions(t, pid, "/mnt/data", []string{"rw", "nosuid", "nodev", "noexec"}, nil)
	wantOptions(t, pid, "/opt/shared/maps", []string{"ro", "nosuid", "nodev"}, nil)
	if subs := containerMounts(t, pid, "/mnt/maps/sub"); len(subs) != 0 {
		t.Fatalf("submount reached the container: %v", subs)
	}
	for _, point := range []string{"/mnt/link", "/mnt/outside", "/home/container/real", "/etc/passwd", "/mnt/open", "/mnt/etc", "/mnt/same"} {
		if len(containerMounts(t, pid, point)) != 0 {
			t.Fatalf("skipped mount %s is in the container", point)
		}
	}
	inside := filepath.Join("/proc", strconv.Itoa(pid), "root")
	if b, err := os.ReadFile(filepath.Join(inside, "mnt", "maps", "world.txt")); err != nil || string(b) != "map" { //nolint:gosec // test: the container root
		t.Fatalf("read-only mount content: %q %v", b, err)
	}
	if err = os.WriteFile(filepath.Join(inside, "mnt", "maps", "new"), nil, 0o600); !errors.Is(err, syscall.EROFS) {
		t.Fatalf("write to the read-only mount: %v", err)
	}
	script := filepath.Join(inside, "mnt", "data", "run")
	if err = os.WriteFile(script, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil { //nolint:gosec // test: executable on purpose
		t.Fatalf("write to the writable mount: %v", err)
	}
	if err = exec.CommandContext(t.Context(), script).Run(); !errors.Is(err, syscall.EACCES) { //nolint:gosec // test: noexec check
		t.Fatalf("exec on the writable mount: %v", err)
	}
	if got = n.wait(n.submit(spec, cmd("stop", id, 1, false)), 2*time.Minute); got.ErrorCode != "" {
		t.Fatalf("stop %+v", got)
	}
	// The actor releases the staging right after journaling the stop.
	deadline := time.Now().Add(10 * time.Second)
	for _, err = os.Stat(filepath.Join(staging, id)); !os.IsNotExist(err); _, err = os.Stat(filepath.Join(staging, id)) {
		if time.Now().After(deadline) {
			t.Fatalf("staging points left after the stop: %v", err)
		}
		runtimeYield()
	}
	b, err := os.ReadFile("/proc/self/mountinfo")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), filepath.Join(staging, id)) {
		t.Fatal("staging mount left in the host namespace")
	}
}

// runtimeYield waits briefly for the actor goroutine (bounded by the
// caller's deadline).
func runtimeYield() { <-time.After(20 * time.Millisecond) }
