//go:build linux && halvo_root

package docker

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/idmap"
	"github.com/halvo/halvo/internal/daemon/mounts"
	"github.com/halvo/halvo/internal/daemon/runtime"
	"github.com/halvo/halvo/internal/daemon/server"
	"github.com/halvo/halvo/internal/daemon/testfs"
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/moby/moby/client"
	"golang.org/x/sys/unix"
)

const linksImage = "halvo/test-links:task-0558"

// linksDockerfile is an image whose symlinks lead to the data directory, to
// the directory above it and to other places. /home/container does not exist
// in it, so some of them dangle.
const linksDockerfile = `FROM halvo/test-installer:m2
RUN ln -s /home/container /data && ln -s /home /up && ln -s /proc /p \
 && ln -s c2 /c1 && ln -s /c3 /c2 && ln -s /home/container /c3 \
 && ln -s /loop2 /loop && ln -s loop /loop2 \
 && mkdir -p /srv/deep && ln -s ../../home/container /srv/deep/rel \
 && ln -s /nowhere/deep /dang && touch /srv/file
COPY report /usr/local/bin/report
`

// Docker and runc follow the symlinks that the image has on the way to the
// target of a mount. The daemon finds out where they lead before the container
// exists: a mount ends up in the data directory only with the operator's
// consent and only at a plain directory, no directory of root appears among
// the server's files, and a target that cannot be mounted does not keep the
// server from starting.
//
// Task: TASK-0558 AC-02
// Threat: T-C12
func TestRootAttackMountTargetsBehindImageLinks(t *testing.T) {
	n := newEggNode(t)
	mapping, err := idmap.Detect(t.Context(), n.r, "/etc/subuid", "/etc/subgid", "dockremap")
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("userns-remap: %v", mapping.Remapped)
	dir := t.TempDir()
	for name, content := range map[string]string{"Dockerfile": linksDockerfile, "report": zoneReport} {
		if err = os.WriteFile(filepath.Join(dir, name), []byte(content), 0o755); err != nil { //nolint:gosec // a program on purpose
			t.Fatal(err)
		}
	}
	if err = buildTagged(t.Context(), n.r.client, dir, linksImage, []string{"Dockerfile", "report"}); err != nil {
		t.Fatal(err)
	}
	n.allow(linksImage)
	base, root := hostDir(t), testfs.Filesystem(t, testfs.Tmpfs, 0)
	mountDir(t, root, 0o755, 0, 0)
	mountDir(t, filepath.Join(root, "maps"), 0o750, n.host.UID, n.host.GID)

	const notAllowed, invalid = mounts.ReasonNotAllowed, mounts.ReasonInvalid
	targets := []struct {
		target, place string // place: where the mount goes with the consent, "" for nowhere
		reason        string // without the consent, "" when it is mounted then as well
	}{
		{"/data/a/b", "/home/container/a/b", notAllowed},
		{"/data/planted/apk", "", notAllowed}, // through a symlink of the server's users
		{"/up/container/above", "/home/container/above", notAllowed},
		{"/c1/chain", "/home/container/chain", notAllowed},
		{"/srv/deep/rel/relative", "/home/container/relative", notAllowed},
		{"/dang/dangling", "/nowhere/deep/dangling", ""},
		{"/p/sys/kernel", "", invalid},
		{"/loop/x", "", invalid},
		{"/srv/file/x", "", invalid},
		{"/opt/plain", "/opt/plain", ""},
	}
	for _, consent := range []bool{false, true} {
		t.Run(map[bool]string{false: "without consent", true: "with consent"}[consent], func(t *testing.T) {
			staging := filepath.Join(base, "state", map[bool]string{false: "no", true: "yes"}[consent])
			stager, err := mounts.New(mounts.Config{Roots: []string{root}, StagingDir: staging, SharedFS: []string{base}, Container: mounts.ContainerIdentity(containerIDs, mapping), DataTargets: consent})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = unix.Unmount(staging, unix.MNT_DETACH) })
			n.withMounts(stager)
			spec := plainSpec(256)
			spec.Image, spec.StartupArgv = linksImage, []string{"/usr/local/bin/report"}
			id := spec.GetServerId()
			want := map[string]string{}
			for _, c := range targets {
				m := &daemonv1.Mount{MountId: ids.New(ids.Mount), SourcePath: filepath.Join(root, "maps"), TargetPath: c.target}
				spec.Mounts = append(spec.Mounts, m)
				if reason := c.reason; !consent && reason != "" {
					want[m.GetMountId()] = reason
				} else if c.place == "" {
					want[m.GetMountId()] = invalid
				}
			}
			n.succeed(spec, "create")
			data := n.volumes.Mountpoint(id)
			if err = os.Symlink("/etc", filepath.Join(data, "planted")); err != nil {
				t.Fatal(err)
			}
			before := names(t, data)
			outcome := n.succeed(spec, "start")
			got := map[string]string{}
			for _, s := range outcome.GetSkippedMounts() {
				got[s.GetMountId()] = s.GetReason()
			}
			for i, c := range targets {
				if id := spec.GetMounts()[i].GetMountId(); got[id] != want[id] {
					t.Errorf("%s: skipped with %q, want %q", c.target, got[id], want[id])
				}
			}
			pid := n.inspect(id).State.Pid
			for _, c := range targets {
				mounted := c.place != "" && (consent || c.reason == "")
				if c.place != "" && (len(containerMounts(t, pid, c.place)) == 1) != mounted {
					t.Errorf("%s: mounts at %s: %v", c.target, c.place, containerMounts(t, pid, c.place))
				}
			}
			for _, point := range []string{"/etc", "/etc/apk", "/proc/sys/kernel"} {
				if len(containerMounts(t, pid, point)) != 0 {
					t.Errorf("a mount at %s", point)
				}
			}
			if !consent && !slices.Equal(names(t, data), before) {
				t.Errorf("the server's files changed without the consent: %v → %v", before, names(t, data))
			}
			// Whatever appeared among them belongs to the server's user.
			for _, name := range []string{"a", "a/b", "above", "chain", "relative"} {
				info, err := os.Lstat(filepath.Join(data, name))
				if !consent {
					if err == nil {
						t.Errorf("%s exists without the consent", name)
					}
					continue
				}
				if err != nil {
					t.Error(err)
				} else if st := info.Sys().(*syscall.Stat_t); int(st.Uid) != n.host.UID || int(st.Gid) != n.host.GID || !info.IsDir() {
					t.Errorf("%s: %v of %d:%d", name, info.Mode(), st.Uid, st.Gid)
				}
			}
			noLook(t, n.r)
			n.succeed(spec, "stop")
		})
	}
}

func names(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range entries {
		out = append(out, e.Name())
	}
	return out
}

func noLook(t *testing.T, r *Runtime) {
	t.Helper()
	tasks, err := r.ListTasks(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for _, task := range tasks {
		if task.Labels["halvo.role"] == runtime.RoleLook {
			t.Errorf("a container of an image lookup is left: %s", task.Name)
		}
	}
}

// A look at an image leaves no volume behind, and the next start of the daemon
// removes the container of a daemon that was killed during a look.
//
// Task: TASK-0558 AC-02
func TestRootImageLookIsRemoved(t *testing.T) {
	n := newEggNode(t)
	dir := t.TempDir()
	const image = "halvo/test-look:task-0558"
	long := "/" + strings.Repeat("long/", 60) + "end" // more than the header of an archive holds
	if err := os.WriteFile(filepath.Join(dir, "Dockerfile"), []byte("FROM halvo/test-installer:m2\nRUN mkdir -p /vol/x && cd /vol/x && ln -s /etc link && ln -s ../x/./link chain && ln -s self self && ln -s "+long+" long\nVOLUME /vol\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := buildTagged(t.Context(), n.r.client, dir, image, []string{"Dockerfile"}); err != nil {
		t.Fatal(err)
	}
	n.allow(image)
	volumes := func() int {
		list, err := n.r.client.VolumeList(t.Context(), client.VolumeListOptions{})
		if err != nil {
			t.Fatal(err)
		}
		return len(list.Items)
	}
	before := volumes()
	view, err := n.r.OpenImage(t.Context(), ids.New(ids.Server), ids.New(ids.Command), image)
	if err != nil {
		t.Fatal(err)
	}
	// What the image has on its volume path is seen as well.
	for path, want := range map[string]runtime.ImageEntry{"/vol": {Dir: true}, "/vol/x": {Dir: true}, "/vol/x/link": {Link: "/etc"}, "/vol/x/chain": {Link: "../x/./link"}, "/vol/x/long": {Link: long}, "/etc/passwd": {}, "/etc": {Dir: true}} {
		if got, err := view.Lstat(t.Context(), path); err != nil || got != want {
			t.Errorf("%s: %+v %v", path, got, err)
		}
	}
	if _, err := view.Lstat(t.Context(), "/vol/x/self"); !errors.Is(err, runtime.ErrImagePath) {
		t.Errorf("a symlink that leads to itself: %v", err)
	}
	tasks, err := n.r.ListTasks(t.Context())
	look := slices.IndexFunc(tasks, func(s runtime.TaskState) bool { return strings.Contains(s.Name, lookInfix) })
	if err != nil || look < 0 {
		t.Fatalf("tasks %+v %v", tasks, err)
	}
	// Why the archive is read: Docker names the end of the chain only.
	if stat, err := n.r.client.ContainerStatPath(t.Context(), tasks[look].ID, client.ContainerStatPathOptions{Path: "/vol/x/chain"}); err != nil || stat.Stat.LinkTarget != "/etc" {
		t.Errorf("Docker says %+v %v", stat, err)
	}
	// The daemon is killed here: nobody closes the view.
	n.m.Close()
	if n.m, err = server.New(t.Context(), n.o); err != nil {
		t.Fatal(err)
	}
	noLook(t, n.r)
	if after := volumes(); after != before {
		t.Errorf("volumes %d → %d", before, after)
	}
}
