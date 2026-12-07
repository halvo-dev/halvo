//go:build linux && halvo_root

package docker

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/idmap"
	"github.com/halvo/halvo/internal/daemon/runtime"
	"github.com/halvo/halvo/internal/daemon/server"
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/client"
)

// T-C06: the fixup container needs CAP_DAC_READ_SEARCH (without it root
// cannot traverse the 0750 volume root or a tenant's 0700 directory and
// chown -R fails), but its seccomp profile refuses open_by_handle_at,
// name_to_handle_at and sockets with EPERM, while it still hands the whole
// tree to the container user. The control container, the same task with
// Docker's default profile, shows what the profile closes: there
// name_to_handle_at works and, without userns-remap, open_by_handle_at opens
// a handle ("shocker").
func TestRootFixupSeccomp(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Fatal("halvo_root tests must run as root")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Minute)
	defer cancel()
	const image = "halvo/test-installer:m2"
	policy, err := runtime.NewPolicy([]string{image}, nil)
	if err != nil {
		t.Fatal(err)
	}
	r, err := New(ctx, Config{UID: 988, GID: 988, Policy: policy, LogMaxSize: "10m", LogMaxFile: 3})
	if err != nil {
		t.Fatal("Docker is required:", err)
	}
	t.Cleanup(func() { _ = r.Close() })
	if err = buildTagged(ctx, r.client, filepath.Join("..", "..", "..", "..", "test", "images", "halvo-test-installer"), image, []string{"Dockerfile", "halvo-fill"}); err != nil {
		t.Fatal(err)
	}
	m, err := idmap.Detect(ctx, r, "/etc/subuid", "/etc/subgid", "dockremap")
	if err != nil {
		t.Fatal(err)
	}
	user, err := m.HostIDs(containerIDs)
	if err != nil {
		t.Fatal(err)
	}
	root, err := m.HostIDs(idmap.IDs{})
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("userns-remap %v: container root is host %d, the container user host %d", m.Remapped, root.UID, user.UID)
	spec := &daemonv1.ServerSpec{ServerId: ids.New(ids.Server), Limits: &daemonv1.ServerLimits{MemoryBytes: 256 << 20, CpuPercent: 100}}
	t.Cleanup(func() { removeLabeled(t, r.client, "halvo.server_id="+spec.GetServerId()) })
	base := hostDir(t)
	vol := filepath.Join(base, "vol")
	// What an installer leaves: files of the container root, also inside a
	// 0700 directory of the container user (a reinstall over tenant data).
	tree := []struct {
		name  string
		dir   bool
		mode  os.FileMode
		owner idmap.IDs
	}{
		{"", true, 0o750, user},
		{"private", true, 0o700, user},
		{"private/installed.txt", false, 0o644, root},
		{"private/deep", true, 0o700, root},
		{"private/deep/secret", false, 0o600, root},
		{"top.txt", false, 0o644, root},
	}
	for _, e := range tree {
		p := filepath.Join(vol, e.name)
		if e.dir {
			err = os.Mkdir(p, e.mode)
		} else {
			err = os.WriteFile(p, []byte("x\n"), e.mode)
		}
		if err == nil {
			err = os.Chmod(p, e.mode)
		}
		if err == nil {
			err = os.Lchown(p, e.owner.UID, e.owner.GID)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	probeDir := filepath.Join(base, "probe")
	// 0755: the remapped container root must reach the probe.
	if err = os.Mkdir(probeDir, 0o755); err != nil { //nolint:gosec // see above
		t.Fatal(err)
	}
	if err = os.Chmod(probeDir, 0o755); err != nil { //nolint:gosec // see above
		t.Fatal(err)
	}
	build := exec.CommandContext(ctx, "go")
	build.Args = append(build.Args, "build", "-o", filepath.Join(probeDir, "handleprobe"), "./testdata/handleprobe")
	build.Env = append(os.Environ(), "CGO_ENABLED=0")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("probe build: %v: %s", err, out)
	}
	fixup := func(attempt int) runtime.TaskRequest {
		return server.FixupRequest(spec, ids.New(ids.Command), attempt, image, vol, containerIDs.UID, containerIDs.GID)
	}
	withProbe := func(req runtime.TaskRequest, argv ...string) runtime.TaskRequest {
		req.Cmd = append([]string{"/mnt/probe/handleprobe"}, argv...)
		req.Mounts = append(req.Mounts, runtime.Mount{Source: probeDir, Target: "/mnt/probe", ReadOnly: true})
		return req
	}

	// Why the capability stays: with CHOWN alone the same fixup fails.
	capless := fixup(1)
	capless.CapAdd = []string{"CHOWN"}
	if code, out, _ := runFixupTask(ctx, t, r, capless); code == 0 {
		t.Fatalf("chown -R without DAC_READ_SEARCH succeeded:\n%s", out)
	}

	// The seccomp profile: handles and sockets fail with EPERM.
	if code, out, _ := runFixupTask(ctx, t, r, withProbe(fixup(2), "blocked")); code != 0 {
		t.Fatalf("fixup probe exit %d (1 name_to_handle_at, 2 open_by_handle_at, 4 socket allowed):\n%s", code, out)
	}

	// The control: Docker's default profile with the same capabilities.
	controlArgv := []string{"control"}
	if !m.Remapped {
		controlArgv = append(controlArgv, "open")
	}
	control := withProbe(fixup(3), controlArgv...)
	host, err := taskHostConfig(control)
	if err != nil {
		t.Fatal(err)
	}
	host.SecurityOpt = []string{"no-new-privileges:true"}
	res, err := r.client.ContainerCreate(ctx, client.ContainerCreateOptions{Name: control.Name + "-control", Config: &container.Config{
		Image: image, Entrypoint: control.Cmd, Cmd: []string{}, User: control.User, WorkingDir: "/mnt/server", Labels: control.Labels,
	}, HostConfig: host})
	if err != nil {
		t.Fatal(err)
	}
	if code, out := waitTask(ctx, t, r, res.ID); code != 0 {
		t.Fatalf("control probe exit %d under Docker's default profile (the probe cannot see the calls):\n%s", code, out)
	}

	// The real fixup with the profile hands every file to the container user.
	code, out, h := runFixupTask(ctx, t, r, fixup(1))
	if code != 0 {
		t.Fatalf("fixup exit %d:\n%s", code, out)
	}
	security := strings.Join(h.SecurityOpt, "\n")
	if !strings.Contains(security, "no-new-privileges:true") || !strings.Contains(security, "seccomp=") || strings.Contains(security, "unconfined") || strings.ReplaceAll(strings.Join(h.CapAdd, ","), "CAP_", "") != "CHOWN,DAC_READ_SEARCH" || string(h.NetworkMode) != "none" {
		t.Fatalf("fixup host config %v %v %s", h.SecurityOpt, h.CapAdd, h.NetworkMode)
	}
	for _, e := range tree {
		var st syscall.Stat_t
		if err = syscall.Lstat(filepath.Join(vol, e.name), &st); err != nil {
			t.Fatal(err)
		}
		if int(st.Uid) != user.UID || int(st.Gid) != user.GID || os.FileMode(st.Mode)&os.ModePerm != e.mode {
			t.Fatalf("%q is %d:%d %o after the fixup", e.name, st.Uid, st.Gid, st.Mode&0o7777)
		}
	}
}

// runFixupTask creates, starts and waits for a task and returns its exit
// code, its output and its host config.
func runFixupTask(ctx context.Context, t *testing.T, r *Runtime, req runtime.TaskRequest) (int32, string, *container.HostConfig) {
	t.Helper()
	id, err := r.CreateTask(ctx, req)
	if err != nil {
		t.Fatalf("create %s: %v", req.Name, err)
	}
	insp, err := r.client.ContainerInspect(ctx, id, client.ContainerInspectOptions{})
	if err != nil {
		t.Fatal(err)
	}
	code, out := waitTask(ctx, t, r, id)
	return code, out, insp.Container.HostConfig
}

func waitTask(ctx context.Context, t *testing.T, r *Runtime, id string) (int32, string) {
	t.Helper()
	defer func() { _ = r.RemoveTask(context.Background(), id) }()
	if err := r.StartTask(ctx, id); err != nil {
		t.Fatal(err)
	}
	wait, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	code, err := r.WaitTask(wait, id)
	if err != nil {
		t.Fatal(err)
	}
	var out string
	if logs, err := r.TaskOutput(ctx, id, false); err == nil {
		b, _ := io.ReadAll(logs)
		_ = logs.Close()
		out = string(b)
	} else {
		out = fmt.Sprint("logs: ", err)
	}
	return code, out
}
