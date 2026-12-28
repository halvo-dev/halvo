//go:build linux && halvo_root

package docker

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/runtime"
	"github.com/halvo/halvo/internal/daemon/server"
	"github.com/halvo/halvo/internal/daemon/store"
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/mount"
	"github.com/moby/moby/client"
)

// configuredImage declares everything that an image could decide for its
// container; labeledImage has a label of Halvo as well.
const (
	configuredImage = "halvo/test-configured:task-0651"
	labeledImage    = "halvo/test-labeled:task-0651"
)

// The directories on the volume paths belong to root, as in most images.
const configuredDockerfile = `FROM halvo/test-installer:m2
RUN mkdir -p /data /srv/cache
COPY report /usr/local/bin/report
VOLUME ["/data", "/srv/cache/", "/new/path", "/home", "/home/container", "/mnt", "/mnt/server"]
USER 1234:1234
WORKDIR /opt
HEALTHCHECK --interval=1s CMD touch /data/health
ENTRYPOINT ["/bin/ash", "-c", "exec /bin/ash -c \"$STARTUP\""]
`

// reportScript answers each line with who runs where, with the tmpfs mounts
// and with whether a program on the volume path /data runs.
const reportScript = `#!/bin/ash
echo "Halvo test server ready"
while read -r line; do
  [ "$line" = stop ] && exit 0
  echo "process $(id -u):$(id -g) in $(pwd)"
  id -u > "report-$(id -u)"
  while read -r _ target type options _; do [ "$type" = tmpfs ] && echo "tmpfs $target $options"; done < /proc/self/mounts
  printf '#!/bin/ash\necho it runs\n' > /data/program && chmod 0755 /data/program && ls /data
  /data/program 2>&1
  echo "end of report"
done
`

func (n *eggNode) buildConfiguredImages() {
	n.t.Helper()
	for tag, file := range map[string]string{configuredImage: configuredDockerfile, labeledImage: configuredDockerfile + "LABEL halvo.task=true\n"} {
		dir := n.t.TempDir()
		for name, content := range map[string]string{"Dockerfile": file, "report": reportScript} {
			if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o755); err != nil { //nolint:gosec // a program on purpose
				n.t.Fatal(err)
			}
		}
		if err := buildTagged(n.t.Context(), n.r.client, dir, tag, []string{"Dockerfile", "report"}); err != nil {
			n.t.Fatal(err)
		}
		image, err := n.r.client.ImageInspect(n.t.Context(), tag)
		if err != nil || len(image.Config.Volumes) != 7 || image.Config.Healthcheck == nil {
			n.t.Fatalf("the image does not have its configuration: %+v, %v", image.Config, err)
		}
	}
}

// dockerVolumes are the names of all volumes of this Docker.
func (n *eggNode) dockerVolumes() []string {
	n.t.Helper()
	list, err := n.r.client.VolumeList(n.t.Context(), client.VolumeListOptions{})
	if err != nil {
		n.t.Fatal(err)
	}
	names := make([]string, 0, len(list.Items))
	for _, v := range list.Items {
		names = append(names, v.Name)
	}
	slices.Sort(names)
	return names
}

// checkReport compares a report with the user, the directory and the volume
// path that has a mount of Halvo; the other ones have a tmpfs.
func checkReport(t *testing.T, kind, report, process, covered string) {
	t.Helper()
	if !strings.Contains(report, "process "+process+"\n") {
		t.Errorf("%s: not %q:\n%s", kind, process, report)
	}
	for _, path := range []string{"/data", "/srv/cache", "/new/path", "/home", "/home/container", "/mnt", "/mnt/server"} {
		_, options, found := strings.Cut(report, "tmpfs "+path+" ")
		if found == (path == covered) {
			t.Errorf("%s: tmpfs on %s: %v\n%s", kind, path, found, report)
		}
		options, _, _ = strings.Cut(options, "\n")
		for _, want := range []string{"noexec", "nosuid", "nodev", "size=65536k"} {
			if found && !slices.Contains(strings.Split(options, ","), want) {
				t.Errorf("%s: the tmpfs on %s has no %s: %s", kind, path, want, options)
			}
		}
	}
	// Without a file there, the program would not be found instead of refused.
	if strings.Contains(report, "it runs") || !strings.Contains(report, "\nprogram\n") || !strings.Contains(report, "/data/program: Permission denied") {
		t.Errorf("%s: a program on /data:\n%s", kind, report)
	}
	if strings.Contains(report, "\nhealth\n") {
		t.Errorf("%s: the health check of the image ran:\n%s", kind, report)
	}
}

// checkContainer checks what Docker made of the image: the one that was
// checked, no volume and no health check.
func checkContainer(t *testing.T, kind string, c container.InspectResponse, image string) {
	t.Helper()
	if c.State == nil || c.Config == nil {
		t.Errorf("%s: no container", kind)
		return
	}
	if c.Image != image || c.Config.Image != image {
		t.Errorf("%s: image %q by the reference %q, want %q", kind, c.Image, c.Config.Image, image)
	}
	if slices.ContainsFunc(c.Mounts, func(m container.MountPoint) bool { return m.Type == mount.TypeVolume }) {
		t.Errorf("%s: mounts %+v", kind, c.Mounts)
	}
	if c.State.Health != nil && c.State.Health.Status != container.NoHealthcheck {
		t.Errorf("%s: health %+v", kind, c.State.Health)
	}
}

// AC-62, D71: volumes, user, working directory and health check of an image
// have no effect on a server in either start mode, on an installer and on a
// fixup, and no Docker volume exists while they run or after their removal.
//
// Task: TASK-0651 AC-01, AC-03
// AC: SPEC-0002 AC-62
func TestRootImageConfiguration(t *testing.T) {
	n := newEggNode(t)
	n.buildConfiguredImages()
	var mu sync.Mutex
	tasks := map[string]container.InspectResponse{}
	n.o.Hook = func(point string, c *store.Command) error {
		name := map[string]string{"after:start_installer": server.InstallerName(c.ServerID, c.ID), "after:create_fixup": server.FixupName(c.ServerID, c.ID, 1)}[point]
		if name == "" {
			return nil
		}
		insp, err := n.r.client.ContainerInspect(context.Background(), name, client.ContainerInspectOptions{})
		mu.Lock()
		defer mu.Unlock()
		tasks[point] = insp.Container
		return err
	}
	n.allow(configuredImage)
	image, err := n.r.client.ImageInspect(t.Context(), configuredImage)
	if err != nil {
		t.Fatal(err)
	}
	before := n.dockerVolumes()

	argv := plainSpec(256)
	argv.Image, argv.StartupArgv, argv.CrashPolicy = configuredImage, []string{"/usr/local/bin/report"}, &daemonv1.CrashPolicy{}
	argv.Install = &daemonv1.InstallSpec{Image: configuredImage, Shell: daemonv1.InstallShell_INSTALL_SHELL_ASH, Script: "echo report | /usr/local/bin/report\n", TimeoutSeconds: 120}
	for kind, s := range map[string]*daemonv1.ServerSpec{"argv": argv, "shell": shellSpec(configuredImage, "/usr/local/bin/report", 256)} {
		id := s.GetServerId()
		if got := n.wait(n.submit(s, cmd("create", id, 1, false)), time.Minute); got.ErrorCode != "" {
			t.Fatalf("%s: create %+v", kind, got)
		}
		if s.GetInstall() != nil {
			c := n.submit(s, cmd("install", id, 1, false))
			if got := n.wait(c, 2*time.Minute); got.ErrorCode != "" {
				t.Fatalf("install %+v\n%s", got, n.installLog(s, c))
			}
			checkReport(t, "installer", n.installLog(s, c), "0:0 in /mnt/server", "/mnt/server")
			if _, err := os.Stat(filepath.Join(n.volumes.Mountpoint(id), "report-0")); err != nil {
				t.Errorf("installer: written outside the server's volume: %v", err)
			}
			n.installerGone(id, c.GetCommandId())
		}
		if got := n.wait(n.submit(s, cmd("start", id, 1, false)), time.Minute); got.ErrorCode != "" {
			t.Fatalf("%s: start %+v", kind, got)
		}
		checkReport(t, kind, strings.Join(n.collect(id, "report", "end of report", time.Minute), "\n")+"\n", "988:988 in /home/container", "/home/container")
		checkContainer(t, kind, n.inspect(id), image.ID)
		// A tmpfs on a parent directory is below the server's volume.
		if _, err := os.Stat(filepath.Join(n.volumes.Mountpoint(id), "report-988")); err != nil {
			t.Errorf("%s: written outside the server's volume: %v", kind, err)
		}
		if now := n.dockerVolumes(); !slices.Equal(now, before) {
			t.Errorf("%s: volumes %q, before %q", kind, now, before)
		}
		if got := n.wait(n.submit(s, cmd("stop", id, 1, false)), time.Minute); got.ErrorCode != "" {
			t.Fatalf("%s: stop %+v", kind, got)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	for _, point := range []string{"after:start_installer", "after:create_fixup"} {
		checkContainer(t, point, tasks[point], image.ID)
	}
	removeLabeled(t, n.r.client, "halvo.server_id")
	if now := n.dockerVolumes(); !slices.Equal(now, before) {
		t.Errorf("after the removal: volumes %q, before %q", now, before)
	}
}

// AC-62, D71: an image with a label of Halvo is refused as a server's image
// and as an installer's. A server that an earlier version created from one is
// a server and no task.
//
// Task: TASK-0651 AC-02
// AC: SPEC-0002 AC-62
func TestRootImageLabels(t *testing.T) {
	n := newEggNode(t)
	n.buildConfiguredImages()
	n.allow(configuredImage, labeledImage)

	refused, installs := shellSpec(labeledImage, "/usr/local/bin/report", 256), shellSpec(configuredImage, "/usr/local/bin/report", 256)
	if got := n.wait(n.submit(refused, cmd("create", refused.GetServerId(), 1, false)), time.Minute); got.ErrorCode != "image_not_allowed" {
		t.Errorf("server: %+v", got)
	}
	installs.Install = &daemonv1.InstallSpec{Image: labeledImage, Shell: daemonv1.InstallShell_INSTALL_SHELL_ASH, Script: "true\n", TimeoutSeconds: 120}
	if got := n.wait(n.submit(installs, cmd("create", installs.GetServerId(), 1, false)), time.Minute); got.ErrorCode != "" {
		t.Fatalf("create: %+v", got)
	}
	if got := n.wait(n.submit(installs, cmd("install", installs.GetServerId(), 1, false)), time.Minute); got.ErrorCode != "image_not_allowed" {
		t.Errorf("installer: %+v", got)
	}

	id := ids.New(ids.Server)
	if _, err := n.r.client.ContainerCreate(t.Context(), client.ContainerCreateOptions{Name: "halvo-" + id, Config: &container.Config{Image: labeledImage, Labels: map[string]string{"halvo.server_id": id, "halvo.generation": "1"}}}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := n.r.client.ContainerRemove(context.Background(), "halvo-"+id, client.ContainerRemoveOptions{Force: true, RemoveVolumes: true}); err != nil {
			t.Error(err)
		}
	})
	list, err := n.r.List(t.Context())
	if err != nil || !slices.ContainsFunc(list, func(c runtime.Container) bool { return c.ServerID == id }) {
		t.Errorf("servers %+v, %v", list, err)
	}
	if tasks, err := n.r.ListTasks(t.Context()); err != nil || len(tasks) != 0 {
		t.Errorf("tasks %+v, %v", tasks, err)
	}
}

const volumesImage = "halvo/test-volumes:task-0651"

// fillScript writes 4 MiB to one volume path after the other.
const fillScript = `#!/bin/ash
for dir in /volumes/*; do
  head -c 4194304 /dev/zero > "$dir/fill" && echo "filled $dir"
done
`

// The memory of the tmpfs mounts is the container's: an image with as many
// volume paths as allowed, 64 MiB each, gets no more than the server's limit.
//
// Task: TASK-0651 AC-01
// AC: SPEC-0002 AC-62
func TestRootImageVolumesStayWithinTheMemoryLimit(t *testing.T) {
	const limitMiB, writtenMiB = 128, 4
	n := newEggNode(t)
	paths := make([]string, maxImageVolumes)
	for i := range paths {
		paths[i] = fmt.Sprintf(`"/volumes/%02d"`, i)
	}
	dir := t.TempDir()
	for name, content := range map[string]string{"Dockerfile": "FROM halvo/test-installer:m2\nCOPY fill /usr/local/bin/fill\nVOLUME [" + strings.Join(paths, ",") + "]\n", "fill": fillScript} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o755); err != nil { //nolint:gosec // a program on purpose
			t.Fatal(err)
		}
	}
	if err := buildTagged(t.Context(), n.r.client, dir, volumesImage, []string{"Dockerfile", "fill"}); err != nil {
		t.Fatal(err)
	}
	n.allow(volumesImage)
	before := n.dockerVolumes()

	s := plainSpec(limitMiB)
	s.Image = volumesImage
	c, err := n.r.Create(t.Context(), s, runtime.Launch{Command: ids.New(ids.Command), Argv: []string{"/usr/local/bin/fill"}})
	if err != nil {
		t.Fatal(err)
	}
	if err := n.r.Start(t.Context(), c.ID); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	code, err := n.r.Wait(ctx, c.ID)
	if err != nil {
		t.Fatal(err)
	}
	logs, err := n.r.TaskOutput(ctx, c.ID, false)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = logs.Close() }()
	output, err := io.ReadAll(logs)
	if err != nil {
		t.Fatal(err)
	}
	// The kernel ends the writers, or the whole server, at the limit.
	if filled := strings.Count(string(output), "filled /volumes/"); filled == 0 || filled*writtenMiB >= limitMiB {
		t.Errorf("%d paths with %d MiB each, limit %d MiB (exit code %d):\n%s", filled, writtenMiB, limitMiB, code, output)
	}
	if mounted := len(n.inspect(s.GetServerId()).HostConfig.Tmpfs); mounted != maxImageVolumes+1 {
		t.Errorf("%d tmpfs mounts", mounted)
	}
	if now := n.dockerVolumes(); !slices.Equal(now, before) {
		t.Errorf("volumes %q, before %q", now, before)
	}
}

// AC-04: the image of a usual egg that declares a volume still installs and
// starts: its data is in the server's volume, and nothing needs what the tmpfs
// hides.
//
// Task: TASK-0651 AC-04
// AC: SPEC-0002 AC-62
func TestRootImageWithVolumeStarts(t *testing.T) {
	n := newEggNode(t)
	const redis = "ghcr.io/parkervcp/yolks@sha256:65c6ae5bc6c3658d83d3e3bd9d9fc639f028f9c0f4b9b4fcb834533f4a9b5f45" // redis_7
	n.allow(redis)
	n.pull(redis)
	image, err := n.r.client.ImageInspect(t.Context(), redis)
	if err != nil {
		t.Fatal(err)
	}
	if _, declared := image.Config.Volumes["/data"]; !declared {
		t.Fatalf("the image declares no volume: %+v", image.Config)
	}
	before := n.dockerVolumes()
	s := shellSpec(redis, "redis-server --dir /home/container --port {{server.container_port}}", 256)
	s.Started = &daemonv1.StartedDetection{Substrings: []string{"Ready to accept connections"}}
	s.Stop = &daemonv1.StopMethod{Method: &daemonv1.StopMethod_Signal{Signal: daemonv1.StopSignal_STOP_SIGNAL_SIGTERM}}
	s.Install = &daemonv1.InstallSpec{Image: redis, Shell: daemonv1.InstallShell_INSTALL_SHELL_BASH, Script: "redis-server --version > /mnt/server/version.txt\n", TimeoutSeconds: 120}
	id := s.GetServerId()
	for _, action := range []string{"create", "install", "start"} {
		if got := n.wait(n.submit(s, cmd(action, id, 1, false)), 2*time.Minute); got.ErrorCode != "" {
			t.Fatalf("%s %+v", action, got)
		}
	}
	if b, err := os.ReadFile(filepath.Join(n.volumes.Mountpoint(id), "version.txt")); err != nil || !strings.HasPrefix(string(b), "Redis server") {
		t.Errorf("installed %q, %v", b, err)
	}
	if got := n.inspect(id).HostConfig.Tmpfs["/data"]; got != imageVolumeOptions {
		t.Errorf("tmpfs on /data: %q", got)
	}
	if now := n.dockerVolumes(); !slices.Equal(now, before) {
		t.Errorf("volumes %q, before %q", now, before)
	}
	if got := n.wait(n.submit(s, cmd("stop", id, 1, false)), time.Minute); got.ErrorCode != "" {
		t.Errorf("stop %+v", got)
	}
}
