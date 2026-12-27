//go:build linux && halvo_root

package docker

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/client"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/runtime"
	"github.com/halvo/halvo/internal/daemon/runtime/cgroup"
	"github.com/halvo/halvo/internal/daemon/server"
	"github.com/halvo/halvo/internal/shared/ids"
)

const (
	cgroupImage  = "halvo/test-installer:m2"
	cgroupMemory = 256 << 20
	// cgroupFiles prints the files of the cgroup that are not read-only in the
	// container.
	cgroupFiles = `for f in /sys/fs/cgroup/*; do if (true >>"$f") 2>/dev/null; then echo "not read-only: $f"; fi; done`
	// cgroupView prints the limit that a process reads in its container and the
	// mode of the mount it reads it from, and then cgroupFiles.
	cgroupView = `cat /sys/fs/cgroup/memory.max
grep ' /sys/fs/cgroup ' /proc/self/mountinfo | tail -n 1 | cut -d ' ' -f 6 | cut -d , -f 1
` + cgroupFiles
	// cgroupSleep keeps three processes until the container is stopped.
	cgroupSleep = "sleep 600 & sleep 600 & wait"
)

// cgroupNode is a runtime with an image that has a shell.
func cgroupNode(t *testing.T) (*Runtime, *daemonv1.ServerSpec) {
	t.Helper()
	if os.Geteuid() != 0 {
		t.Fatal("halvo_root tests must run as root")
	}
	policy, err := runtime.NewPolicy([]string{cgroupImage}, nil)
	if err != nil {
		t.Fatal(err)
	}
	r, err := New(t.Context(), Config{UID: 988, GID: 988, Policy: policy, LogMaxSize: "10m", LogMaxFile: 3})
	if err != nil {
		t.Fatal("Docker is required:", err)
	}
	t.Cleanup(func() { _ = r.Close() })
	if err = buildTagged(t.Context(), r.client, filepath.Join("..", "..", "..", "..", "test", "images", "halvo-test-installer"), cgroupImage, []string{"Dockerfile", "halvo-fill"}); err != nil {
		t.Fatal(err)
	}
	spec := dockerSpec()
	spec.Limits.MemoryBytes = cgroupMemory
	t.Cleanup(func() { removeLabeled(t, r.client, "halvo.server_id="+spec.GetServerId()) })
	return r, spec
}

// cgroupServer creates a server container as the daemon does, except for the
// program: a shell, which the egg rules refuse.
func cgroupServer(t *testing.T, r *Runtime, spec *daemonv1.ServerSpec, change func(*container.HostConfig)) string {
	t.Helper()
	opt, err := r.createOptions(spec, runtime.Launch{Command: ids.New(ids.Command), Image: cgroupImage, Argv: []string{"/server"}, HeapMiB: 64}, nil)
	if err != nil {
		t.Fatal(err)
	}
	opt.Config.Entrypoint = []string{"sh", "-c", cgroupView + "\n" + cgroupSleep}
	if change != nil {
		change(opt.HostConfig)
	}
	res, err := r.client.ContainerCreate(t.Context(), opt)
	if err != nil {
		t.Fatal(err)
	}
	return res.ID
}

func cgroupInstaller(t *testing.T, r *Runtime, spec *daemonv1.ServerSpec) string {
	t.Helper()
	base := hostDir(t)
	script := filepath.Join(base, "install.sh")
	// 0755: the remapped container root reads both.
	if err := errors.Join(os.WriteFile(script, []byte(cgroupView+"\n"+cgroupSleep), 0o755), os.Mkdir(filepath.Join(base, "vol"), 0o755)); err != nil { //nolint:gosec // see above
		t.Fatal(err)
	}
	spec.Install = &daemonv1.InstallSpec{}
	req := server.InstallerRequest(spec, ids.New(ids.Command), cgroupImage, filepath.Join(base, "vol"), script, cgroupMemory, "UTC")
	req.Cmd[0], req.Network = "/bin/sh", false
	id, err := r.CreateTask(t.Context(), req)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

// hostCgroup is the directory of a container's cgroup, its first process and
// the time since that process began.
func hostCgroup(t *testing.T, r *Runtime, id string) (dir string, pid int, age time.Duration) {
	t.Helper()
	now := time.Now()
	insp, err := r.client.ContainerInspect(t.Context(), id, client.ContainerInspectOptions{})
	if err != nil {
		t.Fatal(err)
	}
	state := insp.Container.State
	b, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(state.Pid), "cgroup"))
	if err != nil {
		t.Fatalf("%v, state %+v", err, state)
	}
	if dir, err = cgroup.Dir(b, insp.Container.ID); err != nil {
		t.Fatalf("%v: %s", err, b)
	}
	started, err := time.Parse(time.RFC3339Nano, state.StartedAt)
	if err != nil {
		t.Fatal(err)
	}
	return dir, state.Pid, now.Sub(started)
}

// rootsCgroup checks the cgroup from the host: everything in it belongs to
// root, and it has no cgroups below it and a limit of 0 for them.
func rootsCgroup(t *testing.T, dir string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) == 0 {
		t.Fatal(len(entries), err)
	}
	for _, name := range append([]string{"."}, entryNames(entries)...) {
		info, err := os.Lstat(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		if st, ok := info.Sys().(*syscall.Stat_t); !ok || st.Uid != 0 || st.Gid != 0 {
			t.Errorf("%s belongs to %d:%d", name, st.Uid, st.Gid)
		}
		if info.IsDir() && name != "." {
			t.Errorf("there is a cgroup %s below the container's", name)
		}
	}
	if got := readCgroup(t, dir, "cgroup.max.descendants"); got != "0" {
		t.Errorf("cgroup.max.descendants %q", got)
	}
	if err := os.Mkdir(filepath.Join(dir, "child"), 0o755); !errors.Is(err, syscall.EAGAIN) { //nolint:gosec // a cgroup
		t.Errorf("mkdir as root: %v", err)
	}
}

func entryNames(entries []os.DirEntry) []string {
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		names = append(names, e.Name())
	}
	return names
}

// containerExec is docker exec.
func containerExec(t *testing.T, r *Runtime, id, script string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	res, err := r.client.ExecCreate(ctx, id, client.ExecCreateOptions{Cmd: []string{"sh", "-c", script}, TTY: true, AttachStdout: true, AttachStderr: true})
	if err != nil {
		t.Fatal("exec:", err)
	}
	conn, err := r.client.ExecAttach(ctx, res.ID, client.ExecAttachOptions{TTY: true})
	if err != nil {
		t.Fatal("exec:", err)
	}
	defer conn.Close()
	b, err := io.ReadAll(conn.Reader)
	if err != nil {
		t.Fatal("exec:", err)
	}
	return strings.TrimSpace(strings.ReplaceAll(string(b), "\r", ""))
}

// systemdReload makes systemd apply the properties of its units again, where
// it manages the cgroups.
func systemdReload(t *testing.T, dir string) {
	t.Helper()
	if !strings.HasSuffix(dir, ".scope") {
		t.Log("cgroupfs driver: no systemd to reload")
		return
	}
	if out, err := exec.CommandContext(t.Context(), "systemctl", "daemon-reload").CombinedOutput(); err != nil {
		t.Fatalf("systemctl daemon-reload: %v: %s", err, out)
	}
}

// The cgroup of a server and of an installer belongs to root as soon as the
// start returns, and it is read-only in the container, which finds its limits
// there. That holds after a live resource change and a reload of systemd, and
// exec, kill and wait work.
// Task: TASK-0649 AC-01, AC-04
func TestRootContainerCgroup(t *testing.T) {
	const want = "268435456\nro"
	for _, kind := range []string{"server", "installer"} {
		t.Run(kind, func(t *testing.T) {
			r, spec := cgroupNode(t)
			var id string
			if kind == "server" {
				id = cgroupServer(t, r, spec, nil)
			} else {
				id = cgroupInstaller(t, r, spec)
			}
			if err := r.Start(t.Context(), id); err != nil {
				t.Fatal(err)
			}
			dir, pid, age := hostCgroup(t, r, id)
			t.Logf("%s: root's at most %v after the first process began", dir, age)
			rootsCgroup(t, dir)
			if got := containerExec(t, r, id, cgroupView); got != want {
				t.Errorf("exec sees:\n%s", got)
			}

			if err := r.Update(t.Context(), id, runtime.Resources{NanoCPUs: 5e8, MemoryBytes: 2 * cgroupMemory, MemorySwap: 2 * cgroupMemory}, false); err != nil {
				t.Fatal(err)
			}
			systemdReload(t, dir)
			rootsCgroup(t, dir)
			if got := readCgroup(t, dir, "memory.max") + " " + readCgroup(t, dir, "cpu.max"); got != "536870912 50000 100000" {
				t.Errorf("limits after the change: %s", got)
			}
			if got := containerExec(t, r, id, cgroupView); got != "536870912\nro" {
				t.Errorf("exec sees after the change:\n%s", got)
			}
			if n, err := r.Unsealed(t.Context()); err != nil || n != 0 {
				t.Errorf("Unsealed = %d, %v", n, err)
			}

			// What the first process saw, from its first instruction on.
			logs, err := r.TaskOutput(t.Context(), id, false)
			if err != nil {
				t.Fatal(err)
			}
			out, err := io.ReadAll(logs)
			_ = logs.Close()
			if err != nil || strings.TrimSpace(string(out)) != want {
				t.Errorf("the container sees: %v\n%s", err, out)
			}

			if err := r.Kill(t.Context(), id); err != nil {
				t.Fatal(err)
			}
			if code, err := r.Wait(t.Context(), id); err != nil || code != 137 {
				t.Errorf("wait: %d, %v", code, err)
			}
			if err := cgroup.Seal(t.Context(), pid, strings.Repeat("0", 64)); err != nil && !errors.Is(err, cgroup.ErrPath) {
				t.Errorf("a container that has ended: %v", err)
			}
			if err := r.SealRunning(t.Context()); err != nil {
				t.Errorf("SealRunning without the container: %v", err)
			}
		})
	}
}

// The read-only paths of the daemon are the ones Docker uses by default and
// the cgroup; the masked paths stay Docker's.
// Task: TASK-0649 AC-01
func TestRootContainerDefaultPaths(t *testing.T) {
	r, spec := cgroupNode(t)
	inspect := func(change func(*container.HostConfig)) *container.HostConfig {
		id := cgroupServer(t, r, spec, change)
		insp, err := r.client.ContainerInspect(t.Context(), id, client.ContainerInspectOptions{})
		if err != nil {
			t.Fatal(err)
		}
		removeContainer(t, r.client, id)
		return insp.Container.HostConfig
	}
	ours := inspect(nil)
	docker := inspect(func(h *container.HostConfig) { h.ReadonlyPaths = nil })
	want := append(slices.Clone(docker.ReadonlyPaths), cgroup.Root)
	slices.Sort(want)
	got := slices.Clone(ours.ReadonlyPaths)
	slices.Sort(got)
	if len(docker.ReadonlyPaths) == 0 || !slices.Equal(got, want) {
		t.Errorf("read-only paths %v, want %v", got, want)
	}
	if len(docker.MaskedPaths) == 0 || !slices.Equal(ours.MaskedPaths, docker.MaskedPaths) {
		t.Errorf("masked paths %v, want %v", ours.MaskedPaths, docker.MaskedPaths)
	}
}

// arrangeCgroups gives every step of SealRunning something to do: another
// owner, cgroups of each type, and a process in some of them.
func arrangeCgroups(t *testing.T, dir, id string, procs []string, uid int) {
	t.Helper()
	do := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	write := func(file, value string) {
		t.Helper()
		do(os.WriteFile(filepath.Join(dir, file), []byte(value), 0))
	}
	same := "docker-" + id + ".scope"
	for _, name := range []string{"a", "a/" + same, "b", "b/c", "b/c/e", "d", "d/t", "empty"} {
		do(os.Mkdir(filepath.Join(dir, name), 0o755)) //nolint:gosec // a cgroup
	}
	for i, name := range []string{"a/" + same, "b/c/e", "d"} {
		write(name+"/cgroup.procs", procs[i])
	}
	for _, name := range []string{".", "b", "b/c"} {
		write(name+"/cgroup.subtree_control", "+memory +pids")
	}
	write("d/t/cgroup.type", "threaded")
	write("d/t/cgroup.threads", procs[2])
	for _, name := range []string{".", "cgroup.procs", "cgroup.threads", "cgroup.subtree_control", "a", "b", "b/cgroup.procs"} {
		do(os.Chown(filepath.Join(dir, name), uid, 0))
	}
}

// A container that runs when the daemon starts gets into the same state
// without a restart: its processes go on and its limits stay.
// Task: TASK-0649 AC-02, AC-03
func TestRootRunningContainerCgroup(t *testing.T) {
	r, spec := cgroupNode(t)
	id := cgroupServer(t, r, spec, func(h *container.HostConfig) { h.ReadonlyPaths = nil })
	if _, err := r.client.ContainerStart(t.Context(), id, client.ContainerStartOptions{}); err != nil {
		t.Fatal(err)
	}
	dir, pid, _ := hostCgroup(t, r, id)
	// The shell and two sleeps. The commands of cgroupView can be three processes
	// as well, and they end at once.
	var procs []string
	for deadline := time.Now().Add(time.Minute); len(procs) != 3 || sleeping(procs) != 2; {
		if time.Now().After(deadline) {
			t.Fatalf("processes %v", procs)
		}
		procs = strings.Fields(readCgroup(t, dir, "cgroup.procs"))
	}
	first := slices.Index(procs, strconv.Itoa(pid))
	if first < 0 {
		t.Fatalf("processes %v without %d", procs, pid)
	}
	procs[0], procs[first] = procs[first], procs[0]
	arrangeCgroups(t, dir, id, procs, hostIDs(t, r).UID)
	if n, err := r.Unsealed(t.Context()); err != nil || n != 1 {
		t.Fatalf("Unsealed before = %d, %v", n, err)
	}

	// Work that is cut short says so.
	ended, cancel := context.WithCancel(t.Context())
	cancel()
	if err := cgroup.Seal(ended, pid, id); !errors.Is(err, cgroup.ErrOccupied) {
		t.Errorf("Seal without time: %v", err)
	}
	// The start of the daemon does the short part.
	if err := r.OwnRunning(t.Context()); !errors.Is(err, cgroup.ErrOccupied) {
		t.Errorf("OwnRunning: %v", err)
	}
	if err := os.Mkdir(filepath.Join(dir, "b/new"), 0o755); !errors.Is(err, syscall.EAGAIN) { //nolint:gosec // a cgroup
		t.Errorf("mkdir after OwnRunning: %v", err)
	}
	// Another process or another container is refused.
	if err := cgroup.Seal(t.Context(), os.Getpid(), id); !errors.Is(err, cgroup.ErrPath) {
		t.Errorf("Seal with a process outside: %v", err)
	}
	if err := cgroup.Seal(t.Context(), pid, strings.Repeat("0", 64)); !errors.Is(err, cgroup.ErrPath) {
		t.Errorf("Seal with another container: %v", err)
	}

	begin := time.Now()
	if err := r.SealRunning(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Logf("SealRunning took %v", time.Since(begin))
	rootsCgroup(t, dir)
	if got := strings.Fields(readCgroup(t, dir, "cgroup.procs")); !sameSet(got, procs) {
		t.Errorf("processes %v, before %v", got, procs)
	}
	if got := readCgroup(t, dir, "cgroup.subtree_control"); got != "" {
		t.Errorf("cgroup.subtree_control %q", got)
	}
	if got := readCgroup(t, dir, "memory.max"); got != strconv.Itoa(cgroupMemory) {
		t.Errorf("memory.max %q", got)
	}
	if n, err := r.Unsealed(t.Context()); err != nil || n != 0 {
		t.Errorf("Unsealed after = %d, %v", n, err)
	}
	if err := errors.Join(r.SealRunning(t.Context()), r.OwnRunning(t.Context())); err != nil {
		t.Errorf("a second round: %v", err)
	}
	systemdReload(t, dir)
	rootsCgroup(t, dir)
	if got := containerExec(t, r, id, "echo alive\n"+cgroupFiles); got != "alive" {
		t.Errorf("exec: %q", got)
	}
	if _, now, _ := hostCgroup(t, r, id); now != pid {
		t.Errorf("the container was restarted: PID %d, before %d", now, pid)
	}
}

// sleeping counts the processes that run the sleep of cgroupSleep.
func sleeping(procs []string) (n int) {
	proc := os.DirFS("/proc")
	for _, pid := range procs {
		// No error: a process that has ended is none of them.
		if line, _ := fs.ReadFile(proc, pid+"/cmdline"); string(line) == "sleep\x00600\x00" {
			n++
		}
	}
	return n
}

func sameSet(a, b []string) bool {
	a, b = slices.Clone(a), slices.Clone(b)
	slices.Sort(a)
	slices.Sort(b)
	return slices.Equal(a, b)
}
