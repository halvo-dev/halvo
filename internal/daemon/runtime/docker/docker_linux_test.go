//go:build linux

package docker

import (
	"archive/tar"
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/idmap"
	"github.com/halvo/halvo/internal/daemon/runtime"
	"github.com/halvo/halvo/internal/daemon/server"
	"github.com/halvo/halvo/internal/daemon/store"
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/moby/moby/api/types/build"
	"github.com/moby/moby/client"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// testBuilder builds the test images with BuildKit, as `task test:image` and
// the docker CLI do. TASK-0226: Docker 29.10.1's deprecated legacy builder
// fails `COPY --from` with userns-remap on graph drivers that use the naive
// diff ("container ID 100000 cannot be mapped to a host ID"; vfs, and
// overlay2 without native diff as on the hosted ubuntu-24.04 runner);
// Docker 28.0.4 did not.
const testBuilder = build.BuilderBuildKit

var imageOnce sync.Once
var imageError error

func testDocker(t *testing.T) *Runtime {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
	defer cancel()
	r, err := New(ctx, Config{UID: 988, GID: 988, Policy: testPolicy("halvo/test-server:m1"), LogMaxSize: "10m", LogMaxFile: 3})
	if err != nil {
		t.Fatal("Docker (cgroup v2) is required, not optional:", err)
	}
	t.Cleanup(func() { _ = r.Close() })
	imageOnce.Do(func() { imageError = buildImage(ctx, r.client) })
	if imageError != nil {
		t.Fatal("build required test image:", imageError)
	}
	return r
}

// containerIDs is the container user of the Linux runtime tests.
var containerIDs = idmap.IDs{UID: 988, GID: 988}

// hostIDs maps the container user to host IDs the way halvod does at start
// (idmap.Detect with the default remap user, ADR-0028): the identity on a
// native Docker, the dockremap range with userns-remap.
func hostIDs(t *testing.T, r *Runtime) idmap.IDs {
	t.Helper()
	m, err := idmap.Detect(t.Context(), r, "/etc/subuid", "/etc/subgid", "dockremap")
	if err != nil {
		t.Fatal(err)
	}
	host, err := m.HostIDs(containerIDs)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("userns-remap %v: container %d:%d is host %d:%d", m.Remapped, containerIDs.UID, containerIDs.GID, host.UID, host.GID)
	return host
}

func buildImage(ctx context.Context, c *client.Client) error {
	root, err := os.OpenRoot(filepath.Join("..", "..", "..", "..", "test", "images", "halvo-test-server"))
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	var contextTar bytes.Buffer
	writer := tar.NewWriter(&contextTar)
	for _, name := range []string{"Dockerfile", "main.go", "project_linux.go", "project_other.go"} {
		b, e := root.ReadFile(name)
		if e != nil {
			return e
		}
		if e = writer.WriteHeader(&tar.Header{Name: name, Mode: 0600, Size: int64(len(b))}); e != nil {
			return e
		}
		if _, e = writer.Write(b); e != nil {
			return e
		}
	}
	if err = writer.Close(); err != nil {
		return err
	}
	res, err := c.ImageBuild(ctx, &contextTar, client.ImageBuildOptions{Version: testBuilder, Tags: []string{"halvo/test-server:m1"}, Remove: true, ForceRemove: true})
	if err != nil {
		return err
	}
	defer func() { _ = res.Body.Close() }()
	decoder := json.NewDecoder(res.Body)
	for {
		var frame struct {
			Error string `json:"error"`
		}
		if err = decoder.Decode(&frame); errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return err
		}
		if frame.Error != "" {
			return fmt.Errorf("image build: %s", frame.Error)
		}
	}
	_, err = c.ImageInspect(ctx, "halvo/test-server:m1")
	return err
}

func managed(t *testing.T, r *Runtime, s *daemonv1.ServerSpec) (*runtime.Container, runtime.Attachment) {
	t.Helper()
	ctx := t.Context()
	c, err := r.Create(ctx, s, runtime.Launch{Command: ids.New(ids.Command), Image: s.GetImage(), Argv: s.GetStartupArgv()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { removeContainer(t, r.client, c.ID) })
	a, err := r.Attach(ctx, c.ID)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = a.Close() })
	if err = r.Start(ctx, c.ID); err != nil {
		t.Fatal(err)
	}
	return c, a
}

// Docker starts a server with the fewest log files that the settings allow, and
// its log can be read.
//
// Task: TASK-0728 AC-01
func TestLinuxDockerStartsWithFewLogFiles(t *testing.T) {
	r := testDocker(t)
	for _, files := range []int{1, 2} {
		t.Run(strconv.Itoa(files), func(t *testing.T) {
			r.config.LogMaxFile = files
			c, a := managed(t, r, dockerSpec())
			ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
			defer cancel()
			first, err := bufio.NewReader(a).ReadString('\n')
			if err != nil {
				t.Fatal(err)
			}
			if err = a.Input(ctx, "stop"); err != nil {
				t.Fatal(err)
			}
			if _, err = r.Wait(ctx, c.ID); err != nil {
				t.Fatal(err)
			}
			logs, err := r.Logs(ctx, c.ID, time.Time{}, time.Now().Add(time.Minute))
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = logs.Close() }()
			if text, err := io.ReadAll(logs); err != nil || !strings.Contains(string(text), strings.TrimSpace(first)) {
				t.Errorf("the log has no %q: %q, %v", first, text, err)
			}
		})
	}
}

// AC: SPEC-0001 AC-26
// AC: SPEC-0001 AC-27
// AC: SPEC-0002 AC-33
func TestLinuxDockerHardeningAndNetworkIsolation(t *testing.T) {
	r := testDocker(t)
	spec := dockerSpec()
	c, a := managed(t, r, spec)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	res, err := r.client.ContainerInspect(ctx, c.ID, client.ContainerInspectOptions{})
	if err != nil {
		t.Fatal(err)
	}
	actual := res.Container
	h := actual.HostConfig
	if actual.Config.User != "988:988" || actual.Config.Tty || !actual.Config.OpenStdin || actual.Config.Labels["halvo.server_id"] != spec.GetServerId() || actual.Config.Labels["halvo.generation"] != "1" || actual.Config.Labels["halvo.command_id"] == "" {
		t.Fatal("identity/process mismatch")
	}
	if h.Privileged || !h.ReadonlyRootfs || len(h.CapAdd) > 0 || len(h.CapDrop) != 1 || h.CapDrop[0] != "ALL" || h.ShmSize != 64<<20 || h.NetworkMode != "none" || h.Tmpfs["/tmp"] != "noexec,nosuid,nodev,size=100m" || len(h.Binds) != 0 || len(h.Mounts) != 0 || len(actual.Mounts) != 0 || h.Memory != 128<<20 || h.MemorySwap != h.Memory || h.NanoCPUs != 1000000000 || h.PidsLimit == nil || *h.PidsLimit != 512 || h.LogConfig.Type != "local" || h.LogConfig.Config["max-size"] != "10m" || h.LogConfig.Config["max-file"] != "3" {
		t.Fatal("hardening/limits mismatch", h)
	}
	if !strings.Contains(strings.Join(h.SecurityOpt, ","), "no-new-privileges") || strings.Contains(strings.Join(h.SecurityOpt, ","), "unconfined") || actual.AppArmorProfile == "unconfined" {
		t.Fatal("security profiles disabled")
	}
	assertProcessSecurity(t, actual.State.Pid, hostIDs(t, r))
	lines := make(chan string, 32)
	go func() {
		scanner := bufio.NewScanner(a)
		for scanner.Scan() {
			select {
			case lines <- scanner.Text():
			case <-ctx.Done():
				return
			}
		}
	}()
	defer func() { _ = a.Close() }()
	await := func(prefix string) {
		t.Helper()
		for {
			select {
			case line := <-lines:
				if strings.HasPrefix(line, prefix) {
					return
				}
			case <-ctx.Done():
				t.Fatal("console output deadline", prefix)
			}
		}
	}
	await("Halvo test server ready")
	bridge, err := r.client.NetworkInspect(ctx, "bridge", client.NetworkInspectOptions{})
	if err != nil {
		t.Fatal(err)
	}
	gateway := ""
	for _, subnet := range bridge.Network.IPAM.Config {
		if subnet.Gateway.IsValid() {
			gateway = subnet.Gateway.String()
			break
		}
	}
	if gateway == "" {
		t.Fatal("missing Docker host gateway")
	}
	var serviceAddresses []string
	for _, service := range []string{"panel", "daemon"} {
		listener, err := (&net.ListenConfig{}).Listen(ctx, "tcp4", net.JoinHostPort(gateway, "0"))
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = listener.Close() }()
		_, port, err := net.SplitHostPort(listener.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		address := net.JoinHostPort(gateway, port)
		// Prove the host service exists before asserting tenant isolation. A
		// containerized test runner must share the Docker host network.
		dialer := net.Dialer{Timeout: time.Second}
		baseline, err := dialer.DialContext(ctx, "tcp", address)
		if err != nil {
			t.Fatalf("%s fixture must be reachable from host (%s): %v", service, address, err)
		}
		_ = baseline.Close()
		serviceAddresses = append(serviceAddresses, address)
	}
	for _, address := range append(serviceAddresses, net.JoinHostPort(gateway, "80"), "169.254.169.254:80", "1.1.1.1:80") {
		if err = a.Input(ctx, "dial "+address); err != nil {
			t.Fatal(err)
		}
		await("dial failed")
	}
	if err = a.Input(ctx, "stop"); err != nil {
		t.Fatal(err)
	}
	code, err := r.Wait(ctx, c.ID)
	if err != nil || code != 0 {
		t.Fatal(code, err)
	}
}

// AC: SPEC-0001 AC-34
// AC: SPEC-0002 AC-33
func TestLinuxActorRestartReadinessTimeoutStopAndCrash(t *testing.T) {
	r := testDocker(t)
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
	defer cancel()
	spec := dockerSpec()
	// The starts that must become ready get a budget no loaded host
	// exhausts: readiness is signaled by the server's ready line, not by
	// wall-clock luck. The last case below keeps 1 s; it never signals
	// readiness, so its start ends at the timeout whatever the load.
	spec.StartupTimeoutSeconds = 60
	// The crash below must end offline: no SPEC-0014 D1 restart here (the
	// crash restart has its own root test).
	spec.CrashPolicy = &daemonv1.CrashPolicy{}
	dir := t.TempDir()
	db, err := store.Open(ctx, dir, 1)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	o := server.Options{Store: db, Runtime: r, Policy: testPolicy(spec.GetImage()), Admission: runtime.NewAdmission(func(context.Context) (uint64, error) { return 1 << 50, nil }, 1<<30, 30<<20), GetSpec: func(context.Context, string) (*daemonv1.ServerSpec, error) {
		return proto.Clone(spec).(*daemonv1.ServerSpec), nil
	}}
	m, err := server.New(ctx, o)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { m.Close() }()
	t.Cleanup(func() {
		cleanup, stop := context.WithTimeout(context.Background(), 10*time.Second)
		defer stop()
		c, err := r.Find(cleanup, spec.GetServerId())
		if err != nil {
			t.Errorf("test cleanup: find %s: %v", spec.GetServerId(), err)
		}
		if c != nil {
			removeContainer(t, r.client, c.ID)
		}
	})
	send := func(action string) string {
		t.Helper()
		c := &daemonv1.Command{CommandId: ids.New(ids.Command), ExpiresAt: timestamppb.New(time.Now().Add(time.Minute))}
		switch action {
		case "create":
			c.Action = &daemonv1.Command_CreateServer{CreateServer: &daemonv1.CreateServer{ServerId: spec.GetServerId(), Generation: 1}}
		case "start":
			c.Action = &daemonv1.Command_StartServer{StartServer: &daemonv1.StartServer{ServerId: spec.GetServerId(), Generation: 1}}
		case "stop":
			c.Action = &daemonv1.Command_StopServer{StopServer: &daemonv1.StopServer{ServerId: spec.GetServerId()}}
		}
		if _, e := m.Submit(ctx, c); e != nil {
			t.Fatal(e)
		}
		return c.GetCommandId()
	}
	finish := func(id, code string) {
		t.Helper()
		for {
			record, e := db.Command(ctx, id)
			if e != nil {
				t.Fatal(e)
			}
			if record != nil && record.Phase == "done" {
				if record.ErrorCode != code {
					t.Fatalf("command error %s, want %s", record.ErrorCode, code)
				}
				return
			}
			select {
			case <-db.Wake:
			case e := <-m.Errors:
				t.Fatal(e)
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
		}
	}
	finish(send("create"), "")
	finish(send("start"), "")
	m.Close()
	m, err = server.New(ctx, o)
	if err != nil {
		t.Fatal(err)
	}
	observations, _, err := m.Hello(ctx)
	if err != nil || len(observations) != 1 || observations[0].GetState() != daemonv1.ServerState_SERVER_STATE_RUNNING {
		t.Fatal("did not reattach running container", observations, err)
	}
	p, _ := m.Pipeline(spec.GetServerId())
	_, _, live, unsubscribe := p.Subscribe()
	defer unsubscribe()
	if err = m.Input(ctx, spec.GetServerId(), "hello after restart"); err != nil {
		t.Fatal(err)
	}
	select {
	case <-live:
	case <-ctx.Done():
		t.Fatal("console did not resume")
	}
	if err = m.Input(ctx, spec.GetServerId(), "ignore-stop"); err != nil {
		t.Fatal(err)
	}
	finish(send("stop"), "")
	finish(send("start"), "")
	if err = m.Input(ctx, spec.GetServerId(), "crash"); err != nil {
		t.Fatal(err)
	}
	for {
		// The test's own server by ID: the store also journals any orphan
		// on the shared Docker host (SPEC-0014 D2), and its ID may sort
		// first (TASK-0236).
		record, e := db.Server(ctx, spec.GetServerId())
		if e != nil {
			t.Fatal(e)
		}
		if record != nil && record.State == daemonv1.ServerState_SERVER_STATE_OFFLINE {
			break
		}
		select {
		case <-db.Wake:
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
	m.Close()
	spec.Environment["HALVO_TEST_NO_READY"] = "1"
	spec.StartupTimeoutSeconds = 1
	spec.Generation = 2
	m, err = server.New(ctx, o)
	if err != nil {
		t.Fatal(err)
	}
	c := &daemonv1.Command{CommandId: ids.New(ids.Command), ExpiresAt: timestamppb.New(time.Now().Add(time.Minute)), Action: &daemonv1.Command_StartServer{StartServer: &daemonv1.StartServer{ServerId: spec.GetServerId(), Generation: 2}}}
	if _, err = m.Submit(ctx, c); err != nil {
		t.Fatal(err)
	}
	// A slow server is not stopped: its start succeeds at the timeout and it
	// stays starting (TASK-0556).
	finish(c.GetCommandId(), "")
	record, err := db.Server(ctx, spec.GetServerId())
	if err != nil || record.State != daemonv1.ServerState_SERVER_STATE_STARTING || !record.ReadyAt.IsZero() {
		t.Fatalf("server after its start timeout: %+v, %v", record, err)
	}
	if observed, err := r.Find(ctx, spec.GetServerId()); err != nil || observed == nil || !observed.Running {
		t.Fatalf("container after the start timeout: %+v, %v", observed, err)
	}
	// Assert the local runtime interface, with no Docker types escaping it.
	var _ runtime.Runtime = r
}

// assertProcessSecurity checks the container process as the host kernel sees
// it: the host IDs of the container user, no privileges, seccomp filtering.
func assertProcessSecurity(t *testing.T, pid int, host idmap.IDs) {
	t.Helper()
	path := os.Getenv("HALVO_TEST_HOST_PROC")
	if path == "" {
		path = "/proc"
	}
	root, err := os.OpenRoot(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }()
	b, err := root.ReadFile(strconv.Itoa(pid) + "/status")
	if err != nil {
		t.Fatal("host proc must be available for security assertions", err)
	}
	fields := map[string][]string{}
	for _, line := range strings.Split(string(b), "\n") {
		key, value, ok := strings.Cut(line, ":")
		if ok {
			fields[key] = strings.Fields(value)
		}
	}
	for key, want := range map[string]string{"Uid": strconv.Itoa(host.UID), "Gid": strconv.Itoa(host.GID), "NoNewPrivs": "1", "Seccomp": "2", "CapEff": "0000000000000000", "CapBnd": "0000000000000000", "CapAmb": "0000000000000000"} {
		values := fields[key]
		if len(values) == 0 || values[0] != want {
			t.Fatalf("%s=%v, want %s", key, values, want)
		}
	}
}
