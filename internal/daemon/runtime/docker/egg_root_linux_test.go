//go:build linux && halvo_root

package docker

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/gen/ws"
	"github.com/halvo/halvo/internal/daemon/datadir"
	"github.com/halvo/halvo/internal/daemon/fs"
	"github.com/halvo/halvo/internal/daemon/idmap"
	"github.com/halvo/halvo/internal/daemon/network"
	"github.com/halvo/halvo/internal/daemon/network/nfttest"
	"github.com/halvo/halvo/internal/daemon/quota"
	"github.com/halvo/halvo/internal/daemon/runtime"
	"github.com/halvo/halvo/internal/daemon/server"
	"github.com/halvo/halvo/internal/daemon/store"
	"github.com/halvo/halvo/internal/daemon/testfs"
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/client"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// hostDir is a directory the Docker daemon resolves to the same path
// (HALVO_TEST_HOST_DIR when the test runs in a container next to the Docker
// host, with shared mount propagation).
func hostDir(t *testing.T) string {
	t.Helper()
	base := os.Getenv("HALVO_TEST_HOST_DIR")
	if base == "" {
		return t.TempDir()
	}
	dir, err := os.MkdirTemp(base, "it-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) }) //nolint:gosec // test directory
	return dir
}

func buildContext(dir string, files []string) (*bytes.Buffer, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer func() { _ = root.Close() }()
	var buf bytes.Buffer
	w := tar.NewWriter(&buf)
	for _, name := range files {
		b, err := root.ReadFile(name)
		if err != nil {
			return nil, err
		}
		if err = w.WriteHeader(&tar.Header{Name: name, Mode: 0755, Size: int64(len(b))}); err != nil {
			return nil, err
		}
		if _, err = w.Write(b); err != nil {
			return nil, err
		}
	}
	return &buf, w.Close()
}

func buildTagged(ctx context.Context, c *client.Client, dir, tag string, files []string) error {
	tarball, err := buildContext(dir, files)
	if err != nil {
		return err
	}
	res, err := c.ImageBuild(ctx, tarball, client.ImageBuildOptions{Version: testBuilder, Tags: []string{tag}, Remove: true, ForceRemove: true})
	if err != nil {
		return err
	}
	defer func() { _ = res.Body.Close() }()
	dec := json.NewDecoder(res.Body)
	for {
		var frame struct {
			Error string `json:"error"`
		}
		if err = dec.Decode(&frame); errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return err
		}
		if frame.Error != "" {
			return fmt.Errorf("image build: %s", frame.Error)
		}
	}
	return nil
}

// eggNode is a real node: Docker, quota-bound data directories on an XFS
// test filesystem (SPEC-0004, replacing the SPEC-0002 loop volumes), the
// bridge guard and the actor manager with every SPEC-0002 dependency.
type eggNode struct {
	t       *testing.T
	r       *Runtime
	m       *server.Manager
	o       server.Options
	db      *store.Store
	guard   *network.Guard
	volumes *datadir.Manager
	host    idmap.IDs // host IDs of the container user
	specs   map[string]*daemonv1.ServerSpec
	mu      sync.Mutex
}

func newEggNode(t *testing.T) *eggNode {
	t.Helper()
	return newEggNodeOf(t, 0, nil)
}

// newEggNodeOf is newEggNode for a halvod with a mount namespace of its own
// (quota.Config.DockerPID). prepare changes the mount of the servers' disk.
func newEggNodeOf(t *testing.T, dockerPID int, prepare func(disk string)) *eggNode {
	t.Helper()
	if os.Geteuid() != 0 {
		t.Fatal("halvo_root tests must run as root")
	}
	nfttest.LockHostTable(t)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Minute)
	defer cancel()
	policy, err := runtime.NewPolicy([]string{"halvo/test-server:m1", "halvo/test-installer:m2"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	r, err := New(ctx, Config{UID: 988, GID: 988, Policy: policy, LogMaxSize: "10m", LogMaxFile: 3})
	if err != nil {
		t.Fatal("Docker is required:", err)
	}
	t.Cleanup(func() { _ = r.Close() })
	images := filepath.Join("..", "..", "..", "..", "test", "images")
	if err = buildTagged(ctx, r.client, filepath.Join(images, "halvo-test-server"), "halvo/test-server:m1", []string{"Dockerfile", "main.go", "project_linux.go", "project_other.go"}); err != nil {
		t.Fatal(err)
	}
	if err = buildTagged(ctx, r.client, filepath.Join(images, "halvo-test-installer"), "halvo/test-installer:m2", []string{"Dockerfile", "halvo-fill"}); err != nil {
		t.Fatal(err)
	}
	base := hostDir(t)
	n := &eggNode{t: t, r: r, specs: map[string]*daemonv1.ServerSpec{}, host: hostIDs(t, r)}
	disk := testfs.Filesystem(t, testfs.XFS, 3<<30)
	if prepare != nil {
		prepare(disk)
	}
	serversDir := filepath.Join(disk, "servers")
	if err = os.MkdirAll(serversDir, 0o700); err != nil {
		t.Fatal(err)
	}
	quotaDB, err := store.Open(context.Background(), t.TempDir(), 1)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = quotaDB.Close() })
	q, report, err := quota.Detect(ctx, quota.Config{ServersDir: serversDir, FirstID: 1000000, LastID: 1000999, Owner: n.host, UsernsRemap: true, Store: quotaDB, ProjidPath: filepath.Join(t.TempDir(), "projid"), DockerPID: dockerPID})
	if err != nil || report.ProbeError != "" {
		t.Fatal("quota", err, report)
	}
	t.Cleanup(func() { _ = q.Close() })
	// Data directories and fs roots belong to the host IDs, as in platform.Run.
	n.volumes = datadir.New(datadir.Config{Quota: q, ServersDir: serversDir, Reserve: 1 << 20, Store: quotaDB})
	t.Cleanup(func() {
		entries, _ := os.ReadDir(serversDir)
		for _, e := range entries {
			_ = syscall.Unmount(filepath.Join(serversDir, e.Name()), syscall.MNT_DETACH)
		}
	})
	n.guard = &network.Guard{Docker: r, NFT: network.ExecNFT{}, Config: network.Config{Bridge: network.BridgeName, IPv4: netip.MustParsePrefix(network.DefaultIPv4), IPv6: netip.MustParsePrefix(network.DefaultIPv6), PanelPort: 9}}
	t.Cleanup(func() {
		cleanup, stop := context.WithTimeout(context.Background(), time.Minute)
		defer stop()
		removeLabeled(t, r.client, "halvo.server_id")
		_, _ = r.client.NetworkRemove(cleanup, "halvo", client.NetworkRemoveOptions{})
		_ = exec.CommandContext(context.Background(), "nft", "delete", "table", "inet", "halvo").Run()
	})
	if _, _, err = n.guard.Start(ctx, ""); err != nil {
		t.Fatal(err)
	}
	n.db, err = store.Open(context.Background(), t.TempDir(), 1)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = n.db.Close() })
	owner := fs.Owner{UID: n.host.UID, GID: n.host.GID}
	n.o = server.Options{Store: n.db, Runtime: r, Policy: policy, Admission: runtime.NewAdmission(func(context.Context) (uint64, error) { return 1 << 50, nil }, 1<<30, 30<<20),
		GetSpec: func(_ context.Context, id string) (*daemonv1.ServerSpec, error) {
			n.mu.Lock()
			defer n.mu.Unlock()
			return proto.Clone(n.specs[id]).(*daemonv1.ServerSpec), nil
		},
		Egg: server.EggOptions{Volumes: n.volumes, Storage: n.volumes, Network: n.guard, Tasks: r, StateDir: base, InstallLogDir: filepath.Join(base, "install-logs"), ContainerIDs: containerIDs, Installer: func() (uint64, string) { return 1 << 30, "" },
			Roots: func(ctx context.Context, id string, limit int64) (*fs.Root, error) {
				identity := n.volumes.Identity(id, limit)
				return fs.New(ctx, n.volumes.Mountpoint(id), fs.Config{Policy: identity.Policy, Gate: identity.Gate, Options: fs.Options{Owner: owner}})
			},
			Gate: func(id string, limit int64) *fs.RepairGate { return n.volumes.Identity(id, limit).Gate }}}
	n.m, err = server.New(context.Background(), n.o)
	if err != nil {
		t.Fatal(err)
	}
	n.guard.Quarantine = n.m
	t.Cleanup(func() { n.m.Close() })
	return n
}

func eggServerSpec(script string, env map[string]string) *daemonv1.ServerSpec {
	if env == nil {
		env = map[string]string{}
	}
	env["TOKEN"] = "hunter2-secret"
	return &daemonv1.ServerSpec{ServerId: ids.New(ids.Server), Generation: 1, Runtime: daemonv1.EggRuntime_EGG_RUNTIME_NONE, Cpu: &daemonv1.CpuPlacement{Mode: daemonv1.CpuMode_CPU_MODE_SHARED}, Image: "halvo/test-server:m1", StartupArgv: []string{"/halvo-test-server", "{{server.id}}", "a b {{var.TOKEN}}"},
		Environment: env, RedactedVariables: []string{"TOKEN"}, Limits: &daemonv1.ServerLimits{MemoryBytes: 256 << 20, CpuPercent: 100, DiskBytes: 256 << 20, Pids: 512},
		Stop: &daemonv1.StopMethod{Method: &daemonv1.StopMethod_StdinCommand{StdinCommand: "stop"}}, StopTimeoutSeconds: 10, StartupTimeoutSeconds: 60, ContainerPort: 25565,
		Started:     &daemonv1.StartedDetection{Substrings: []string{"Halvo test server ready"}},
		ConfigFiles: []*daemonv1.ConfigFile{{Path: "server.properties", Parser: daemonv1.ConfigParser_CONFIG_PARSER_PROPERTIES, Create: true, Edits: []*daemonv1.ConfigEdit{{Key: "server-port", Value: "{{server.container_port}}", Type: daemonv1.ConfigValueType_CONFIG_VALUE_TYPE_AUTO}}}},
		Install:     &daemonv1.InstallSpec{Image: "halvo/test-installer:m2", Shell: daemonv1.InstallShell_INSTALL_SHELL_ASH, Script: script, TimeoutSeconds: 120}}
}

func (n *eggNode) submit(spec *daemonv1.ServerSpec, c *daemonv1.Command) *daemonv1.Command {
	n.t.Helper()
	n.mu.Lock()
	n.specs[spec.GetServerId()] = proto.Clone(spec).(*daemonv1.ServerSpec)
	n.mu.Unlock()
	if _, err := n.m.Submit(n.t.Context(), c); err != nil {
		n.t.Fatal(err)
	}
	return c
}

func cmd(action string, id string, generation uint64, reinstall bool) *daemonv1.Command {
	c := &daemonv1.Command{CommandId: ids.New(ids.Command), ExpiresAt: timestamppb.New(time.Now().Add(time.Hour))}
	switch action {
	case "create":
		c.Action = &daemonv1.Command_CreateServer{CreateServer: &daemonv1.CreateServer{ServerId: id, Generation: generation}}
	case "start":
		c.Action = &daemonv1.Command_StartServer{StartServer: &daemonv1.StartServer{ServerId: id, Generation: generation}}
	case "stop":
		c.Action = &daemonv1.Command_StopServer{StopServer: &daemonv1.StopServer{ServerId: id}}
	case "install":
		c.Action = &daemonv1.Command_InstallServer{InstallServer: &daemonv1.InstallServer{ServerId: id, Generation: generation, Reinstall: reinstall}}
	}
	return c
}

func (n *eggNode) wait(c *daemonv1.Command, timeout time.Duration) *store.Command {
	n.t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		got, err := n.db.Command(context.Background(), c.GetCommandId())
		if err != nil {
			n.t.Fatal(err)
		}
		if got != nil && got.Phase == "done" {
			return got
		}
		time.Sleep(200 * time.Millisecond) //nolint:forbidigo // waits on the real Docker daemon, kernel or processes (halvo_root VM test)
	}
	got, _ := n.db.Command(context.Background(), c.GetCommandId())
	n.t.Fatalf("command %s not done: %+v", c.GetCommandId(), got)
	return nil
}

// console sends a line and waits for an output line with the prefix.
func (n *eggNode) console(id, line, prefix string) string {
	n.t.Helper()
	p, ok := n.m.Pipeline(id)
	if !ok {
		n.t.Fatal("no pipeline")
	}
	_, _, queue, unsubscribe := p.Subscribe()
	defer unsubscribe()
	if err := n.m.Input(n.t.Context(), id, line); err != nil {
		n.t.Fatal(err)
	}
	timeout := time.After(30 * time.Second)
	for {
		select {
		case msg := <-queue:
			if out, ok := msg.(ws.ServerOutput); ok {
				for _, l := range out.Lines {
					if strings.HasPrefix(l, prefix) {
						return l
					}
				}
			}
		case <-timeout:
			n.t.Fatalf("no %q after %q", prefix, line)
		}
	}
}

const installScript = `set -e
echo "installing for port $SERVER_PORT with token $TOKEN"
echo '{{server.id}}' > /mnt/server/literal.txt
mkdir -p /mnt/server/plugins
echo hi > /mnt/server/plugins/a.txt
halvo-fill /fill 1 || true
halvo-fill /usr/fill 1 || true
halvo-fill /tmp/big 300 || true
halvo-fill /mnt/server/big 300 || true
rm -f /mnt/server/big /tmp/big
if wget -T 3 -q -O /dev/null "http://$HALVO_GATEWAY:$HALVO_PORT/"; then echo "gateway reachable"; else echo "gateway blocked"; fi
if wget -T 3 -q -O /dev/null "http://169.254.169.254/"; then echo "metadata reachable"; else echo "metadata blocked"; fi
if wget -T 3 -q -O /dev/null "http://$HALVO_PEER:8080/hostname"; then echo "peer reachable"; else echo "peer blocked"; fi
`

// hostListener serves HTTP on every host address (the daemon/panel stand-in).
func hostListener(t *testing.T) (string, func()) {
	l, err := (&net.ListenConfig{}).Listen(context.Background(), "tcp4", "0.0.0.0:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "ok") }), ReadHeaderTimeout: time.Second}
	go func() { _ = srv.Serve(l) }()
	_, port, _ := net.SplitHostPort(l.Addr().String())
	return port, func() { _ = srv.Close() }
}

// peer runs a web server container on the halvo bridge.
func (n *eggNode) peer() string {
	n.t.Helper()
	ctx := n.t.Context()
	res, err := n.r.client.ContainerCreate(ctx, client.ContainerCreateOptions{Name: "halvo-it-peer-" + ids.New(ids.Server)[4:12], Config: &container.Config{Image: "halvo/test-installer:m2", Entrypoint: []string{"httpd", "-f", "-p", "8080", "-h", "/etc"}, Labels: map[string]string{"halvo.server_id": "it-peer"}},
		HostConfig: &container.HostConfig{NetworkMode: "halvo"}})
	if err != nil {
		n.t.Fatal(err)
	}
	if _, err = n.r.client.ContainerStart(ctx, res.ID, client.ContainerStartOptions{}); err != nil {
		n.t.Fatal(err)
	}
	insp, err := n.r.client.ContainerInspect(ctx, res.ID, client.ContainerInspectOptions{})
	if err != nil {
		n.t.Fatal(err)
	}
	return insp.Container.NetworkSettings.Networks["halvo"].IPAddress.String()
}

// AC-28, AC-26 (installer), AC-29, AC-48 (I), AC-25 (container writes):
// the installer and fixup match § Container, the script is literal, writes
// beyond the volume and the tmpfs get ENOSPC, writes to / and /usr EROFS,
// the bridge blocks the gateway and metadata and reaches a peer, the log is
// redacted, and every installed file is owned by the container user.
// AC: SPEC-0002 AC-25
// AC: SPEC-0002 AC-26
// AC: SPEC-0002 AC-28
// AC: SPEC-0002 AC-48
func TestRootInstallerAndEggStart(t *testing.T) {
	n := newEggNode(t)
	port, closeListener := hostListener(t)
	defer closeListener()
	peer := n.peer()
	spec := eggServerSpec(installScript, map[string]string{"HALVO_GATEWAY": "172.29.0.1", "HALVO_PORT": port, "HALVO_PEER": peer})
	id := spec.GetServerId()
	if got := n.wait(n.submit(spec, cmd("create", id, 1, false)), 3*time.Minute); got.ErrorCode != "" {
		t.Fatalf("create %+v", got)
	}
	inspected := make(chan error, 1)
	n.m.Close()
	n.o.Hook = func(p string, c *store.Command) error {
		if p != "after:start_installer" {
			return nil
		}
		inspected <- checkInstaller(n, id, c.ID)
		return nil
	}
	var err error
	n.m, err = server.New(context.Background(), n.o)
	if err != nil {
		t.Fatal(err)
	}
	n.guard.Quarantine = n.m
	install := n.wait(n.submit(spec, cmd("install", id, 1, false)), 4*time.Minute)
	// The hook runs before the install is done; a hook that never ran is a
	// failure, not a wait.
	select {
	case err = <-inspected:
		if err != nil {
			t.Fatal(err)
		}
	default:
		t.Fatalf("install done without starting the installer: %+v", install)
	}
	tail := strings.Join(install.Install.LogTail, "\n")
	if install.ErrorCode != "" || strings.Contains(tail, "hunter2-secret") || !strings.Contains(tail, "token [redacted]") {
		t.Fatalf("install %+v\n%s", install, tail)
	}
	for _, want := range []string{"fill failed: Read-only file system", "fill failed: No space left on device", "gateway blocked", "metadata blocked", "peer reachable"} {
		if !strings.Contains(tail, want) {
			t.Fatalf("missing %q in\n%s", want, tail)
		}
	}
	if strings.Count(tail, "fill failed: Read-only file system") != 2 || strings.Count(tail, "fill failed: No space left on device") != 2 {
		t.Fatalf("fill results\n%s", tail)
	}
	mount := n.volumes.Mountpoint(id)
	if b, _ := os.ReadFile(filepath.Join(mount, "literal.txt")); string(b) != "{{server.id}}\n" { //nolint:gosec // test file
		t.Fatalf("script was templated: %q", b)
	}
	if err = filepath.Walk(mount, func(p string, info os.FileInfo, err error) error {
		if err != nil || p == filepath.Join(mount, "lost+found") || strings.HasPrefix(p, filepath.Join(mount, "lost+found")+"/") {
			return err
		}
		st := info.Sys().(*syscall.Stat_t)
		if int(st.Uid) != n.host.UID || int(st.Gid) != n.host.GID {
			return fmt.Errorf("%s owned by %d:%d", p, st.Uid, st.Gid)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	// No installer or fixup container survives done (they are removed right
	// after done is journaled).
	for deadline := time.Now().Add(30 * time.Second); ; time.Sleep(200 * time.Millisecond) { //nolint:forbidigo // waits on the real Docker daemon, kernel or processes (halvo_root VM test)
		list, _ := n.r.ListTasks(t.Context())
		if len(list) == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("tasks left: %+v", list)
		}
	}
	// AC-32, AC-33, AC-24: the egg start patches config files, runs the
	// rendered argv without a shell on the bridge with the volume.
	start := n.wait(n.submit(spec, cmd("start", id, 1, false)), 2*time.Minute)
	if start.ErrorCode != "" {
		t.Fatalf("start %+v", start)
	}
	if got := n.console(id, "argv", "argv: "); got != `argv: ["/halvo-test-server","`+id+`","a b hunter2-secret"]` {
		t.Fatalf("argv %s", got)
	}
	if got := n.console(id, "cat server.properties", "server-port"); got != "server-port=25565" {
		t.Fatal(got)
	}
	if got := n.console(id, "env SERVER_PORT", "env "); got != "env SERVER_PORT=25565" {
		t.Fatal(got)
	}
	if got := n.console(id, "write big 300", "write "); got != "write failed: ENOSPC" {
		t.Fatalf("write beyond the volume: %s", got)
	}
	insp, err := n.r.client.ContainerInspect(t.Context(), "halvo-"+id, client.ContainerInspectOptions{})
	if err != nil {
		t.Fatal(err)
	}
	c := insp.Container
	if strings.Join(c.Config.Entrypoint, "|") != "/halvo-test-server|"+id+"|a b hunter2-secret" || len(c.Config.Cmd) != 0 || string(c.HostConfig.NetworkMode) != "halvo" || c.HostConfig.Tmpfs["/tmp"] != "noexec,nosuid,nodev,size=100m" || c.Config.WorkingDir != "/home/container" {
		t.Fatalf("container %+v %+v", c.Config, c.HostConfig)
	}
	if len(c.Mounts) != 1 || c.Mounts[0].Source != mount || c.Mounts[0].Destination != "/home/container" || !c.Mounts[0].RW {
		t.Fatalf("mounts %+v", c.Mounts)
	}
	// AC-26 from the server: gateway, the host listener on another address
	// and metadata fail; the peer and the public internet are reachable.
	for addr, want := range map[string]string{"172.29.0.1:" + port: "dial failed", "169.254.169.254:80": "dial failed", "[fd00:ec2::254]:80": "dial failed", peer + ":8080": "dial ok"} {
		if got := n.console(id, "dial "+addr, "dial "); got != want && (want != "dial failed" || !strings.HasPrefix(got, "dial failed")) {
			t.Fatalf("dial %s: %s", addr, got)
		}
	}
	if os.Getenv("HALVO_TEST_OFFLINE") == "" {
		if got := n.console(id, "dial 1.1.1.1:443", "dial "); got != "dial ok" {
			t.Fatalf("public address: %s", got)
		}
	}
	stop := n.wait(n.submit(spec, cmd("stop", id, 1, false)), time.Minute)
	if stop.ErrorCode != "" {
		t.Fatal(stop)
	}
	// AC-28: exit code 3 → install_failed with the exit code.
	failing := proto.Clone(spec).(*daemonv1.ServerSpec)
	failing.Generation = 2
	failing.Install.Script = "echo failing; exit 3\n"
	failed := n.wait(n.submit(failing, cmd("install", id, 2, true)), 3*time.Minute)
	if failed.ErrorCode != "install_failed" || failed.Install.ExitCode == nil || *failed.Install.ExitCode != 3 {
		t.Fatalf("%+v", failed)
	}
}

func checkInstaller(n *eggNode, serverID, commandID string) error {
	insp, err := n.r.client.ContainerInspect(context.Background(), server.InstallerName(serverID, commandID), client.ContainerInspectOptions{})
	if err != nil {
		return err
	}
	c := insp.Container
	h := c.HostConfig
	switch {
	case c.Config.User != "0:0":
		return fmt.Errorf("user %q", c.Config.User)
	case strings.Join(h.CapDrop, ",") != "ALL" || strings.ReplaceAll(strings.Join(h.CapAdd, ","), "CAP_", "") != "CHOWN,DAC_OVERRIDE,FOWNER":
		return fmt.Errorf("caps %v %v", h.CapDrop, h.CapAdd)
	case !strings.Contains(strings.Join(h.SecurityOpt, ","), "no-new-privileges") || strings.Contains(strings.Join(h.SecurityOpt, ","), "unconfined") || c.AppArmorProfile == "unconfined":
		return fmt.Errorf("security %v", h.SecurityOpt)
	case !h.ReadonlyRootfs || h.Privileged || string(h.NetworkMode) != "halvo":
		return fmt.Errorf("rootfs/network %+v", h)
	case h.Tmpfs["/tmp"] != "size=256m,nosuid,nodev" || h.PidsLimit == nil || *h.PidsLimit != 4096 || h.Memory != 1<<30:
		return fmt.Errorf("limits %+v", h)
	case c.Config.Labels["halvo.role"] != "installer" || c.Config.Labels["halvo.command_id"] != commandID || c.Config.Labels["halvo.server_id"] != serverID:
		return fmt.Errorf("labels %v", c.Config.Labels)
	case strings.Join(c.Config.Entrypoint, " ") != "/bin/ash /mnt/install/install.sh":
		return fmt.Errorf("cmd %v", c.Config.Entrypoint)
	}
	mounts := map[string]bool{}
	for _, m := range c.Mounts {
		mounts[m.Destination] = m.RW
	}
	if len(mounts) != 2 || !mounts["/mnt/server"] || mounts["/mnt/install/install.sh"] {
		return fmt.Errorf("mounts %+v", c.Mounts)
	}
	return nil
}

// AC-51: deleting the table, altering a rule and a missing nft quarantine a
// running server and a running installer; a deviation made while the daemon
// was down is handled at the next start before reattach; starts are refused
// until the table verifies again.
// AC: SPEC-0002 AC-51
func TestRootQuarantine(t *testing.T) {
	n := newEggNode(t)
	running := eggServerSpec("echo ok\n", nil)
	installing := eggServerSpec("echo started; sleep 600\n", nil)
	for _, s := range []*daemonv1.ServerSpec{running, installing} {
		if got := n.wait(n.submit(s, cmd("create", s.GetServerId(), 1, false)), 3*time.Minute); got.ErrorCode != "" {
			t.Fatal(got)
		}
	}
	if got := n.wait(n.submit(running, cmd("start", running.GetServerId(), 1, false)), 2*time.Minute); got.ErrorCode != "" {
		t.Fatal(got)
	}
	install := n.submit(installing, cmd("install", installing.GetServerId(), 1, false))
	waitInstallerRunning(t, n, installing.GetServerId(), install.GetCommandId())
	deviations := []struct {
		name    string
		deviate func()
		repair  func()
	}{
		{"deleted table", func() { _ = exec.CommandContext(context.Background(), "nft", "delete", "table", "inet", "halvo").Run() }, func() {}},
		{"altered rule", func() {
			_ = exec.CommandContext(context.Background(), "nft", "flush", "chain", "inet", "halvo", "forward").Run()
		}, func() {}},
		{"missing nft", func() { n.guard.NFT = network.ExecNFT{Path: "/nonexistent/nft"} }, func() { n.guard.NFT = network.ExecNFT{} }},
	}
	for i, d := range deviations {
		d.deviate()
		detected := time.Now()
		n.guard.Tick(context.Background(), false)
		if time.Since(detected) > 15*time.Second+10*time.Second {
			t.Fatalf("%s: quarantine took %v", d.name, time.Since(detected))
		}
		net, err := n.r.client.NetworkInspect(t.Context(), "halvo", client.NetworkInspectOptions{})
		if err != nil {
			t.Fatal(err)
		}
		for cid := range net.Network.Containers {
			if insp, err := n.r.client.ContainerInspect(t.Context(), cid, client.ContainerInspectOptions{}); err == nil && insp.Container.Config.Labels["halvo.server_id"] != "it-peer" {
				t.Fatalf("%s: %s still on the bridge", d.name, insp.Container.Name)
			}
		}
		if i == 0 {
			if got := n.wait(install, time.Minute); got.ErrorCode != "network_unavailable" {
				t.Fatalf("installer: %+v", got)
			}
		}
		waitOffline(t, n, running.GetServerId(), time.Duration(running.GetStopTimeoutSeconds())*time.Second+15*time.Second)
		if d.name == "missing nft" {
			start := n.wait(n.submit(running, cmd("start", running.GetServerId(), 1, false)), time.Minute)
			if start.ErrorCode != "network_unavailable" {
				t.Fatalf("start while unverified: %+v", start)
			}
		}
		d.repair()
		n.guard.Tick(context.Background(), false)
		if !n.guard.Verified() {
			t.Fatalf("%s: not verified after repair", d.name)
		}
		if got := n.wait(n.submit(running, cmd("start", running.GetServerId(), 1, false)), 2*time.Minute); got.ErrorCode != "" {
			t.Fatalf("%s: restart %+v", d.name, got)
		}
	}
	// A deviation while the daemon is down: found at the next start.
	n.m.Close()
	state, _, err := n.guard.Start(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	_ = exec.CommandContext(context.Background(), "nft", "flush", "chain", "inet", "halvo", "input").Run()
	guard := &network.Guard{Docker: n.r, NFT: network.ExecNFT{}, Config: n.guard.Config}
	_, quarantined, err := guard.Start(context.Background(), state)
	if err != nil || !quarantined {
		t.Fatalf("downtime deviation: %v %v", quarantined, err)
	}
	n.o.Egg.Network = guard
	n.m, err = server.New(context.Background(), n.o)
	if err != nil {
		t.Fatal(err)
	}
	guard.Quarantine = n.m
	n.m.Quarantine(context.Background())
	waitOffline(t, n, running.GetServerId(), time.Duration(running.GetStopTimeoutSeconds())*time.Second+15*time.Second)
}

func waitInstallerRunning(t *testing.T, n *eggNode, serverID, commandID string) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Minute)
	for time.Now().Before(deadline) {
		if st, _ := n.r.InspectTask(t.Context(), server.InstallerName(serverID, commandID)); st != nil && st.Status == runtime.TaskRunning {
			return
		}
		time.Sleep(200 * time.Millisecond) //nolint:forbidigo // waits on the real Docker daemon, kernel or processes (halvo_root VM test)
	}
	t.Fatal("installer did not start")
}

func waitOffline(t *testing.T, n *eggNode, id string, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if c, _ := n.r.Find(t.Context(), id); c == nil || !c.Running {
			return
		}
		time.Sleep(200 * time.Millisecond) //nolint:forbidigo // waits on the real Docker daemon, kernel or processes (halvo_root VM test)
	}
	t.Fatal("server still running after quarantine")
}
