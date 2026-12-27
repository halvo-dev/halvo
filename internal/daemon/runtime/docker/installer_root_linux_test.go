//go:build linux && halvo_root

package docker

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/install"
	"github.com/halvo/halvo/internal/daemon/runtime"
	"github.com/halvo/halvo/internal/daemon/server"
	"github.com/halvo/halvo/internal/daemon/store"
	"github.com/halvo/halvo/internal/daemon/testfs"
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/client"
	"golang.org/x/sys/unix"
	"google.golang.org/protobuf/proto"
)

// The distribution images whose package managers the tests run, by digest.
const (
	debianImage = "debian@sha256:a72b4433de1cf7d6bae0c4cee74d0547f58601a643b3375f070c51600d63b6b2"
	alpineImage = "alpine@sha256:deacde40308b959536d03736c06b3d40e090189155a25fe244ec5c606cf9dc2e"
)

// scratch gives the node a measured budget of limit bytes on a disk with free
// bytes, and restarts the manager as the daemon does.
func (n *eggNode) scratch(limit uint64, free func(context.Context) (uint64, error)) {
	n.t.Helper()
	space := func(ctx context.Context) (server.ScratchSpace, error) {
		bytes, err := free(ctx)
		return server.ScratchSpace{Bytes: bytes}, err
	}
	storage := server.ScratchStorage{Disks: []server.ScratchDisk{{Admission: runtime.NewAdmission(free, 1<<30, 0), Free: space}}}
	s := &server.Scratch{Limit: limit, Reserve: 1 << 30, LayerBytes: n.r.LayerBytes, Storage: func(context.Context) (server.ScratchStorage, error) { return storage, nil }}
	if err := s.Restore(n.t.Context(), n.r); err != nil {
		n.t.Fatal(err)
	}
	n.o.Egg.Scratch = s
	gapRestartManager(n.t, n)
}

func plenty(context.Context) (uint64, error) { return 1 << 40, nil }

func installerSpec(image string, rootfs daemonv1.InstallRootfs, shell daemonv1.InstallShell, script string) *daemonv1.ServerSpec {
	s := eggServerSpec(script, nil)
	s.ConfigFiles = nil
	s.Install.Image, s.Install.Rootfs, s.Install.Shell, s.Install.TimeoutSeconds = image, rootfs, shell, 600
	return s
}

const writable = daemonv1.InstallRootfs_INSTALL_ROOTFS_WRITABLE

// status are the lines of /proc/self/status that show an installer's rights:
// CHOWN, DAC_OVERRIDE, FOWNER, SETGID and SETUID are 0xcb.
var status = []string{"CapPrm:\t00000000000000cb", "CapEff:\t00000000000000cb", "CapBnd:\t00000000000000cb", "NoNewPrivs:\t1", "Seccomp:\t2"}

// AC-60: an installer in package mode is the installer of every egg except for
// its rootfs and two capabilities. apt and apk install packages in it, apt
// needs each of the two, and it reaches no more of the network than others.
//
// Task: TASK-0555 AC-04
// AC: SPEC-0002 AC-60
func TestRootWritableInstaller(t *testing.T) {
	n := newEggNode(t)
	n.allow(debianImage, alpineImage)
	n.pull(debianImage, alpineImage)
	port, closeListener := hostListener(t)
	defer closeListener()
	var mu sync.Mutex
	containers := map[string]container.InspectResponse{}
	n.o.Hook = func(point string, c *store.Command) error {
		if point != "after:start_installer" {
			return nil
		}
		insp, err := n.r.client.ContainerInspect(context.Background(), server.InstallerName(c.ServerID, c.ID), client.ContainerInspectOptions{})
		mu.Lock()
		defer mu.Unlock()
		containers[c.ServerID] = insp.Container
		return err
	}
	n.scratch(2<<30, plenty)
	const bash, ash = daemonv1.InstallShell_INSTALL_SHELL_BASH, daemonv1.InstallShell_INSTALL_SHELL_ASH
	apt := installerSpec(debianImage, writable, bash, `set -e
for target in 172.29.0.1/$HALVO_PORT 169.254.169.254/80; do
  if timeout 3 bash -c "</dev/tcp/$target" 2>/dev/null; then echo "$target reachable"; else echo "$target blocked"; fi
done
grep -E '^(Cap(Prm|Eff|Bnd)|NoNewPrivs|Seccomp):' /proc/self/status
apt-get update
apt-get install -y --no-install-recommends ed
ed --version | head -n 1 > /mnt/server/version.txt
`)
	apk := installerSpec(alpineImage, writable, ash, `set -e
for target in 172.29.0.1:$HALVO_PORT 169.254.169.254:80; do
  if wget -T 3 -q -O /dev/null "http://$target/"; then echo "$target reachable"; else echo "$target blocked"; fi
done
grep -E '^(Cap(Prm|Eff|Bnd)|NoNewPrivs|Seccomp):' /proc/self/status
apk add --no-cache ed
ed --version | head -n 1 > /mnt/server/version.txt
`)
	readOnly := installerSpec(debianImage, daemonv1.InstallRootfs_INSTALL_ROOTFS_READ_ONLY, bash, "if touch /probe; then echo writable; else echo read-only; fi\n")
	commands := map[*daemonv1.ServerSpec]*daemonv1.Command{}
	specs := []*daemonv1.ServerSpec{apt, apk, readOnly}
	for _, s := range specs {
		s.Environment["HALVO_PORT"] = port
		if got := n.wait(n.submit(s, cmd("create", s.GetServerId(), 1, false)), time.Minute); got.ErrorCode != "" {
			t.Fatalf("create %+v", got)
		}
	}
	for _, s := range specs {
		commands[s] = n.submit(s, cmd("install", s.GetServerId(), 1, false))
	}
	for name, s := range map[string]*daemonv1.ServerSpec{"apt": apt, "apk": apk} {
		got := n.wait(commands[s], 8*time.Minute)
		log := strings.Join(got.Install.LogTail, "\n")
		if got.ErrorCode != "" {
			t.Errorf("%s: %+v\n%s", name, got, log)
			continue
		}
		version, err := os.ReadFile(filepath.Join(n.volumes.Mountpoint(s.GetServerId()), "version.txt"))
		if err != nil || !strings.Contains(strings.ToLower(string(version)), "ed") {
			t.Errorf("%s: the package does not run: %q, %v", name, version, err)
		}
		full := n.installLog(s, commands[s])
		if strings.Contains(full, " reachable\n") || strings.Count(full, " blocked\n") != 2 {
			t.Errorf("%s: network of the installer:\n%s", name, full)
		}
		for _, want := range status {
			if !strings.Contains(full, want+"\n") {
				t.Errorf("%s: no %q in\n%s", name, want, full)
			}
		}
	}
	if got := n.wait(commands[readOnly], 3*time.Minute); got.ErrorCode != "" || !slices.Contains(got.Install.LogTail, "read-only") {
		t.Errorf("read-only installer: %+v", got)
	}
	mu.Lock()
	defer mu.Unlock()
	h, base := containers[apt.GetServerId()].HostConfig, containers[readOnly.GetServerId()].HostConfig
	if h == nil || base == nil {
		t.Fatal("an installer was not inspected")
	}
	if h.ReadonlyRootfs || !base.ReadonlyRootfs || h.Privileged {
		t.Errorf("read-only rootfs %v and %v, privileged %v", h.ReadonlyRootfs, base.ReadonlyRootfs, h.Privileged)
	}
	capabilities := func(h *container.HostConfig) string {
		return strings.ReplaceAll(strings.Join(slices.Sorted(slices.Values(h.CapAdd)), ","), "CAP_", "")
	}
	if got, want := capabilities(h), "CHOWN,DAC_OVERRIDE,FOWNER,SETGID,SETUID"; got != want || capabilities(base) != "CHOWN,DAC_OVERRIDE,FOWNER" {
		t.Errorf("capabilities %q and %q", got, capabilities(base))
	}
	h.ReadonlyRootfs, h.CapAdd = base.ReadonlyRootfs, base.CapAdd
	for i := range h.Mounts {
		h.Mounts[i].Source = strings.NewReplacer(apt.GetServerId(), "", commands[apt].GetCommandId(), "").Replace(h.Mounts[i].Source)
		base.Mounts[i].Source = strings.NewReplacer(readOnly.GetServerId(), "", commands[readOnly].GetCommandId(), "").Replace(base.Mounts[i].Source)
	}
	if !reflect.DeepEqual(h, base) {
		t.Errorf("the installers differ in more:\nwritable  %+v\nread-only %+v", h, base)
	}
	if a, b := containers[apt.GetServerId()].AppArmorProfile, containers[readOnly.GetServerId()].AppArmorProfile; a != b {
		t.Errorf("AppArmor profiles %q and %q", a, b)
	}
	t.Run("each capability is needed", func(t *testing.T) {
		dir := hostDir(t)
		script := filepath.Join(dir, "install.sh")
		if err := os.WriteFile(script, []byte("apt-get update\n"), 0o644); err != nil { //nolint:gosec // read inside the container
			t.Fatal(err)
		}
		for _, missing := range []string{"SETUID", "SETGID"} {
			req := server.InstallerRequest(apt, ids.New(ids.Command), debianImage, dir, script, 1<<30, "")
			req.CapAdd = slices.DeleteFunc(req.CapAdd, func(c string) bool { return c == missing })
			if code, out, _ := runFixupTask(t.Context(), t, n.r, req); code == 0 || !strings.Contains(out, "Operation not permitted") {
				t.Errorf("without %s: exit %d\n%s", missing, code, out)
			}
		}
	})
}

// installLog is the whole install log of a command.
func (n *eggNode) installLog(s *daemonv1.ServerSpec, c *daemonv1.Command) string {
	n.t.Helper()
	path, err := install.LogPath(n.o.Egg.InstallLogDir, s.GetServerId(), c.GetCommandId())
	if err != nil {
		n.t.Fatal(err)
	}
	b, err := os.ReadFile(path) //nolint:gosec // test file
	if err != nil {
		n.t.Fatal(err)
	}
	return string(b)
}

// installerGone waits until the installer of a finished install is removed:
// the daemon first journals the outcome and then cleans up.
func (n *eggNode) installerGone(serverID, commandID string) {
	n.t.Helper()
	for deadline := time.Now().Add(30 * time.Second); ; time.Sleep(50 * time.Millisecond) { //nolint:forbidigo // waits on the real Docker daemon (halvo_root VM test)
		st, err := n.r.InspectTask(n.t.Context(), server.InstallerName(serverID, commandID))
		if err == nil && st == nil {
			return
		}
		if time.Now().After(deadline) {
			n.t.Fatalf("the installer is left: %+v, %v", st, err)
		}
	}
}

// AC-61, D70: nothing that an installer leaves behind outside the volume
// reaches the server, another server with the same image or the host, and what
// it leaves in the volume carries no rights.
//
// Task: TASK-0555 AC-04
// AC: SPEC-0002 AC-61
func TestRootInstallerHandOff(t *testing.T) {
	n := newEggNode(t)
	n.buildShellImage()
	n.scratch(1<<30, plenty)
	before, err := n.r.client.ImageInspect(t.Context(), shellImage)
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join("..", "..", "..", "..", "test", "images", "halvo-test-installer", "halvo-fill"))
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(b)
	original := hex.EncodeToString(sum[:]) + "  /usr/local/bin/halvo-fill"
	const ash = daemonv1.InstallShell_INSTALL_SHELL_ASH
	const marker = "986543" // the argument of a sleep that nothing else runs
	hostile := installerSpec(shellImage, writable, ash, `set -e
echo '#!/bin/ash' > /usr/local/bin/halvo-fill
cp /bin/busybox /usr/local/bin/planted
chmod 6755 /usr/local/bin/planted
shellprobe installer
cp /usr/local/bin/shellprobe /mnt/server/setid
mkdir -p /mnt/server/deep/down
cp /usr/local/bin/shellprobe /mnt/server/deep/down/setid
chmod 6755 /mnt/server/setid /mnt/server/deep/down/setid
setsid sleep `+marker+` > /dev/null 2>&1 &
echo planted
`)
	innocent := installerSpec(shellImage, writable, ash, `set -e
sha256sum /usr/local/bin/halvo-fill
if [ -e /usr/local/bin/planted ]; then echo "planted file"; fi
ps
`)
	for _, s := range []*daemonv1.ServerSpec{hostile, innocent} {
		if got := n.wait(n.submit(s, cmd("create", s.GetServerId(), 1, false)), time.Minute); got.ErrorCode != "" {
			t.Fatalf("create %+v", got)
		}
	}
	c := n.submit(hostile, cmd("install", hostile.GetServerId(), 1, false))
	if got := n.wait(c, 3*time.Minute); got.ErrorCode != "" {
		t.Fatalf("install %+v", got)
	}
	log := n.installLog(hostile, c)
	for _, want := range []string{"file capability: EPERM", "mknod /mnt/server/disk: EPERM", "mknod /disk: EPERM", "mount: EPERM", "chroot: EPERM", "CapBnd: 00000000000000cb", "NoNewPrivs: 1", "Seccomp: 2"} {
		if !strings.Contains(log, "probe "+want+"\n") {
			t.Errorf("no %q in\n%s", want, log)
		}
	}
	// Gone: the container with its layer, and its processes.
	n.installerGone(hostile.GetServerId(), c.GetCommandId())
	if pid := findProcess(t, "sleep\x00"+marker); pid != "" {
		t.Errorf("process %s of the installer is still running", pid)
	}
	volume := n.volumes.Mountpoint(hostile.GetServerId())
	err = filepath.Walk(volume, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		st, ok := info.Sys().(*syscall.Stat_t)
		if !ok || int(st.Uid) != n.host.UID || int(st.Gid) != n.host.GID || info.Mode().IsRegular() && st.Mode&(unix.S_ISUID|unix.S_ISGID) != 0 || info.Mode()&(os.ModeDevice|os.ModeSocket) != 0 {
			return fmt.Errorf("%s: %v, owner %+v", path, info.Mode(), st)
		}
		if _, err := unix.Lgetxattr(path, "security.capability", nil); !errors.Is(err, unix.ENODATA) {
			return fmt.Errorf("%s: file capability, %w", path, err)
		}
		return nil
	})
	if err != nil {
		t.Error(err)
	}
	// The server starts from the image, not from what the installer made of it.
	run := proto.CloneOf(hostile)
	run.Image, run.StartupMode, run.Generation = shellImage, daemonv1.StartupMode_STARTUP_MODE_SHELL, 2
	run.StartupArgv = []string{`echo "Halvo test server ready"; while read -r c; do case "$c" in ` +
		`look) sha256sum /usr/local/bin/halvo-fill; [ -e /usr/local/bin/planted ] && echo "planted file"; ./setid euid; ./deep/down/setid euid; ps; echo looked;; stop) exit 0;; esac; done`}
	if got := n.wait(n.submit(run, cmd("start", run.GetServerId(), 2, false)), 2*time.Minute); got.ErrorCode != "" {
		t.Fatalf("start %+v", got)
	}
	seen := strings.Join(n.collect(run.GetServerId(), "look", "looked", time.Minute), "\n")
	if !strings.Contains(seen, original) || strings.Contains(seen, "\nplanted file\n") || strings.Count(seen, "euid 988 egid 988") != 2 || strings.Contains(seen, "sleep") {
		t.Errorf("the server sees:\n%s", seen)
	}
	after, err := n.r.client.ImageInspect(t.Context(), shellImage)
	if err != nil || after.ID != before.ID {
		t.Errorf("the image changed from %s to %s, %v", before.ID, after.ID, err)
	}
	if got := n.inspect(run.GetServerId()).Image; got != before.ID {
		t.Errorf("the server runs image %s, want %s", got, before.ID)
	}
	// Another server with the same installer image.
	c = n.submit(innocent, cmd("install", innocent.GetServerId(), 1, false))
	if got := n.wait(c, 3*time.Minute); got.ErrorCode != "" {
		t.Fatalf("second server: %+v", got)
	}
	if log := n.installLog(innocent, c); !strings.Contains(log, original+"\n") || strings.Contains(log, "planted file") || strings.Contains(log, "sleep") {
		t.Errorf("the second installer sees:\n%s", log)
	}
	n.installerGone(innocent.GetServerId(), c.GetCommandId())
}

// findProcess returns the PID of a process of the host whose command line
// contains text.
func findProcess(t *testing.T, text string) string {
	t.Helper()
	entries, err := os.ReadDir("/proc")
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if b, err := os.ReadFile(filepath.Join("/proc", e.Name(), "cmdline")); err == nil && strings.Contains(string(b), text) {
			return e.Name()
		}
	}
	return ""
}

// AC-61, D69: an installer that Docker does not bound is killed when its layer
// and the files that Docker mounts over /etc cross the budget or the disk its
// reserve, also if that happens while the daemon is away, and is not started
// at all without room for the budget. One that only creates and removes
// directories always has a size.
//
// Task: TASK-0555 AC-04
// AC: SPEC-0002 AC-61
func TestRootInstallerScratchMeasured(t *testing.T) {
	const limit = 64 << 20
	n := newEggNode(t)
	n.buildShellImage()
	var free atomic.Uint64
	free.Store(1 << 40)
	disk := func(context.Context) (uint64, error) { return free.Load(), nil }
	n.scratch(limit, disk)
	s := installerSpec(shellImage, writable, daemonv1.InstallShell_INSTALL_SHELL_ASH, `echo waiting
while [ ! -e /mnt/server/go ]; do sleep 1; done
case $FILE in
busy) while :; do for i in 1 2 3 4 5 6 7 8; do mkdir -p /t/$i/a/b/c /t/$i/d/e; done; rm -r /t/*; done;;
*) halvo-fill $FILE $MIB;;
esac
sleep 600
`)
	id := s.GetServerId()
	if got := n.wait(n.submit(s, cmd("create", id, 1, false)), time.Minute); got.ErrorCode != "" {
		t.Fatalf("create %+v", got)
	}
	volume := n.volumes.Mountpoint(id)
	generation := uint64(1)
	begin := func(file, mib string) *daemonv1.Command {
		t.Helper()
		generation++
		s.Generation, s.Environment["FILE"], s.Environment["MIB"] = generation, file, mib
		c := n.submit(s, cmd("install", id, generation, true))
		waitInstallerRunning(t, n, id, c.GetCommandId())
		return c
	}
	// written waits until the layer holds bytes.
	written := func(c *daemonv1.Command, bytes uint64) {
		t.Helper()
		deadline := time.Now().Add(2 * time.Minute)
		for {
			got, err := n.r.LayerBytes(t.Context(), server.InstallerName(id, c.GetCommandId()))
			if err != nil || got >= bytes { // an error: it is killed already
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("the layer holds %d bytes, %v", got, err)
			}
			time.Sleep(100 * time.Millisecond) //nolint:forbidigo // waits on the real Docker daemon (halvo_root VM test)
		}
	}
	proceed := func() {
		t.Helper()
		if err := os.WriteFile(filepath.Join(volume, "go"), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// One interval, and what Docker takes to measure, kill and report.
	const within = server.ScratchInterval + 20*time.Second
	killed := func(name string, c *daemonv1.Command, since time.Time) {
		t.Helper()
		got := n.wait(c, within)
		if got.ErrorCode != "install_failed" || !slices.Contains(got.Install.LogTail, install.ScratchMarker) {
			t.Errorf("%s: %+v\n%s", name, got, strings.Join(got.Install.LogTail, "\n"))
		}
		n.installerGone(id, c.GetCommandId())
		t.Logf("%s: done %v later", name, time.Since(since).Round(100*time.Millisecond))
		_ = os.Remove(filepath.Join(volume, "go"))
	}

	c := begin("/big", "200")
	proceed()
	written(c, limit+1)
	killed("over the budget", c, time.Now())

	c = begin("/etc/hosts", "200")
	proceed()
	written(c, limit+1)
	killed("over the budget in a file of Docker", c, time.Now())

	c = begin("busy", "")
	proceed()
	n.scratch(limit, disk)
	name := server.InstallerName(id, c.GetCommandId())
	for i := range 60 {
		if size, err := n.r.LayerBytes(t.Context(), name); err != nil || size > limit {
			t.Errorf("busy with directories, measurement %d: %d bytes, %v", i, size, err)
		}
	}
	if err := n.r.KillTask(t.Context(), name); err != nil {
		t.Fatal(err)
	}
	if got := n.wait(c, time.Minute); got.ErrorCode != "install_failed" || slices.Contains(got.Install.LogTail, install.ScratchMarker) {
		t.Errorf("busy with directories: %+v", got)
	}
	n.installerGone(id, c.GetCommandId())
	_ = os.Remove(filepath.Join(volume, "go"))

	c = begin("/big", "1")
	proceed()
	written(c, 1<<20)
	free.Store(1<<30 - 1)
	killed("below the reserve", c, time.Now())
	free.Store(1 << 40)

	c = begin("/big", "200")
	n.m.Close()
	proceed()
	written(c, 200<<20)
	n.scratch(limit, disk)
	killed("while the daemon was away", c, time.Now())

	free.Store(1<<30 + limit - 1)
	generation++
	s.Generation = generation
	refused := n.wait(n.submit(s, cmd("install", id, generation, true)), time.Minute)
	if refused.ErrorCode != "disk_reserve_exceeded" {
		t.Errorf("without room: %+v", refused)
	}
	free.Store(1<<30 + limit)
	c = begin("/big", "1")
	proceed()
	written(c, 1<<20)
	if err := n.r.KillTask(t.Context(), server.InstallerName(id, c.GetCommandId())); err != nil {
		t.Fatal(err)
	}
	if got := n.wait(c, time.Minute); got.ErrorCode != "install_failed" || slices.Contains(got.Install.LogTail, install.ScratchMarker) {
		t.Errorf("within the budget, on the last free byte: %+v", got)
	}
	n.installerGone(id, c.GetCommandId())
}

// AC-61, D69: on overlay2 over xfs with pquota the kernel stops the layer at
// the budget. The files that Docker mounts over /etc are not in that layer, and
// both are measured, also when the layer is full. A Docker daemon of its own on
// such a filesystem shows it, next to the one of the host, whatever that one
// uses.
//
// Task: TASK-0555 AC-04
// AC: SPEC-0002 AC-61
func TestRootInstallerScratchKernel(t *testing.T) {
	n := newEggNode(t)
	support, err := n.r.ProbeScratch(t.Context(), 256<<20)
	if err != nil || support.Quota == (support.Reason != "") || support.Quota && support.Store.Containerd {
		t.Fatalf("the host's Docker: %+v, %v", support, err)
	}
	t.Logf("the host's Docker: %+v", support)
	r := quotaDocker(t, n.r)
	support, err = r.ProbeScratch(t.Context(), 256<<20)
	if err != nil || !support.Quota || support.Store.Containerd || support.Reason != "" {
		t.Fatalf("overlay2 on xfs with pquota: %+v, %v", support, err)
	}
	list, err := r.client.ContainerList(t.Context(), client.ContainerListOptions{All: true})
	if err != nil || len(list.Items) != 0 {
		t.Errorf("the probe left %+v, %v", list.Items, err)
	}
	dir := hostDir(t)
	script := filepath.Join(dir, "install.sh")
	if err := os.WriteFile(script, []byte("halvo-fill /big 200\nhalvo-fill /mnt/server/big 80\nhalvo-fill /etc/hosts 100\n"), 0o644); err != nil { //nolint:gosec // read inside the container
		t.Fatal(err)
	}
	const limit = 64 << 20
	s := installerSpec("halvo/test-installer:m2", writable, daemonv1.InstallShell_INSTALL_SHELL_ASH, "")
	req := server.InstallerRequest(s, ids.New(ids.Command), "halvo/test-installer:m2", dir, script, 1<<30, "")
	req.Network, req.ScratchBytes = false, limit // this Docker has no halvo network
	id, err := r.CreateTask(t.Context(), req)
	if err != nil {
		t.Fatal(err)
	}
	if st, err := r.InspectTask(t.Context(), req.Name); err != nil || st == nil || !st.Writable || st.ScratchBytes != limit {
		t.Errorf("inspect: %+v, %v", st, err)
	}
	if err := r.StartTask(t.Context(), id); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	code, err := r.WaitTask(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	logs, err := r.TaskOutput(ctx, id, false)
	if err != nil {
		t.Fatal(err)
	}
	out, err := io.ReadAll(logs)
	_ = logs.Close()
	if err != nil || code != 0 || !strings.Contains(string(out), "fill failed: No space left on device") || strings.Count(string(out), "fill ok") != 2 {
		t.Errorf("exit %d, %v:\n%s", code, err, out)
	}
	// Where the kernel redirects directories in overlays, Docker has no size for
	// this layer.
	info, err := r.client.Info(t.Context(), client.InfoOptions{})
	if err != nil {
		t.Fatal(err)
	}
	res, err := r.client.ContainerInspect(t.Context(), id, client.ContainerInspectOptions{Size: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("storage driver %v, size of the layer from Docker %d", info.Info.DriverStatus, *res.Container.SizeRw)
	if size, err := r.LayerBytes(t.Context(), id); err != nil || size < limit/2+100<<20 || size > limit+101<<20 {
		t.Errorf("the installer wrote %d bytes, %v", size, err)
	}
	if err := r.RemoveTask(t.Context(), id); err != nil {
		t.Error(err)
	}
}

// quotaDocker starts a second Docker daemon whose data-root is on xfs with
// pquota, with the installer image of the first one in it.
func quotaDocker(t *testing.T, host *Runtime) *Runtime {
	t.Helper()
	dockerd, err := exec.LookPath("dockerd")
	if err != nil {
		t.Fatal("dockerd is required:", err)
	}
	data := testfs.Filesystem(t, testfs.XFS, 3<<30)
	// Docker keeps a device node of the filesystem in its data-root to set
	// quotas; testfs mounts nodev.
	if err := unix.Mount("", data, "", unix.MS_REMOUNT|unix.MS_BIND, ""); err != nil {
		t.Fatal(err)
	}
	run, err := os.MkdirTemp("/run", "halvo-dockerd-") // a short path for its sockets
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(run) })
	config := filepath.Join(run, "daemon.json")
	if err := os.WriteFile(config, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	log, err := os.Create(filepath.Join(run, "log")) //nolint:gosec // test file
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = log.Close() }()
	socket := "unix://" + filepath.Join(run, "docker.sock")
	daemon := exec.CommandContext(t.Context(), dockerd, "--config-file", config, "--host", socket, "--data-root", data, "--exec-root", filepath.Join(run, "exec"), "--pidfile", filepath.Join(run, "pid"), //nolint:gosec // test: fixed arguments
		"--storage-driver", "overlay2", "--feature", "containerd-snapshotter=false", "--containerd-namespace", "halvo-quota-test", "--containerd-plugins-namespace", "halvo-quota-test-plugins",
		"--bridge", "none", "--iptables=false", "--ip6tables=false", "--ip-forward=false", "--ip-masq=false")
	// Its own network namespace: without a bridge dockerd deletes docker0, which
	// belongs to the daemon of the host.
	daemon.SysProcAttr = &syscall.SysProcAttr{Cloneflags: syscall.CLONE_NEWNET}
	daemon.Cancel = func() error { return daemon.Process.Signal(syscall.SIGTERM) }
	daemon.WaitDelay = 30 * time.Second
	daemon.Stdout, daemon.Stderr = log, log
	if err := daemon.Start(); err != nil {
		t.Fatal(err)
	}
	exited := make(chan struct{})
	go func() { _ = daemon.Wait(); close(exited) }()
	t.Cleanup(func() { <-exited }) // the end of the test cancels its context
	c, err := client.New(client.WithHost(socket))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	for deadline := time.Now().Add(time.Minute); ; time.Sleep(200 * time.Millisecond) { //nolint:forbidigo // waits on the real Docker daemon (halvo_root VM test)
		if _, err = c.Ping(t.Context(), client.PingOptions{}); err == nil {
			break
		}
		stopped := false
		select {
		case <-exited:
			stopped = true
		default:
		}
		if stopped || time.Now().After(deadline) {
			b, _ := os.ReadFile(log.Name())
			t.Fatalf("the second dockerd does not answer: %v\n%s", err, b)
		}
	}
	const image = "halvo/test-installer:m2"
	archive, err := host.client.ImageSave(t.Context(), []string{image})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = archive.Close() }()
	loaded, err := c.ImageLoad(t.Context(), archive)
	if err != nil {
		t.Fatal(err)
	}
	b, err := io.ReadAll(loaded)
	_ = loaded.Close()
	if err != nil {
		t.Fatal(err)
	}
	if _, err = c.ImageInspect(t.Context(), image); err != nil {
		t.Fatalf("the image was not loaded: %v\n%s", err, b)
	}
	return &Runtime{client: c, config: host.config, sealCgroup: host.sealCgroup, ownCgroup: host.ownCgroup, sealLeft: make(chan struct{}, 1)}
}
