//go:build linux && halvo_root

package docker

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/activity"
	"github.com/halvo/halvo/internal/daemon/resources"
	"github.com/halvo/halvo/internal/daemon/server"
	"github.com/halvo/halvo/internal/daemon/store"
	"github.com/halvo/halvo/internal/daemon/testfs"
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/client"
	"golang.org/x/sys/unix"
)

// rootCommand runs one of the fixed test executables (root test only).
func rootCommand(t *testing.T, name string, args ...string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.WithoutCancel(t.Context()), time.Minute)
	defer cancel()
	var command *exec.Cmd
	switch name {
	case "modprobe":
		command = exec.CommandContext(ctx, "modprobe", args...) // #nosec G204 -- root test only, constant executable and module name.
	case "rmmod":
		command = exec.CommandContext(ctx, "rmmod", args...) // #nosec G204 -- root test only, constant executable and module name.
	default:
		t.Fatalf("unexpected test executable %s", name)
	}
	if out, err := command.CombinedOutput(); err != nil {
		t.Fatalf("%s %v: %v: %s", name, args, err, out)
	}
}

func deviceOf(t *testing.T, path string) (major, minor uint32) {
	t.Helper()
	var st unix.Stat_t
	if err := unix.Stat(path, &st); err != nil {
		t.Fatal(err)
	}
	return unix.Major(st.Dev), unix.Minor(st.Dev)
}

// SPEC-0014 AC-05, D23, D49, negative case 3: the IO weight probe reports
// unsupported on halvo-test's default disk (mq-deadline, iocost not
// enabled) and supported on the test's own loop device after modprobe bfq
// and switching it to bfq; a server container created there with io_weight
// gets it as its BFQ weight. The module is unloaded again if the test
// loaded it; a missing module fails the test.
// AC: SPEC-0014 AC-05
func TestRootIOWeightProbeAndBFQ(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Fatal("halvo_root requires root")
	}
	major, minor := deviceOf(t, "/var/lib")
	if p := resources.ProbeIOWeight("/sys", "/sys/fs/cgroup", major, minor); p.Supported {
		t.Fatalf("the default disk of halvo-test reports IO weight support (%+v); D49 expects mq-deadline without iocost", p)
	} else if p.Detail == "" {
		t.Fatal("unsupported without a reason")
	}
	_, statErr := os.Stat("/sys/module/bfq")
	loaded := statErr == nil
	rootCommand(t, "modprobe", "bfq")
	if !loaded {
		t.Cleanup(func() { rootCommand(t, "rmmod", "bfq") })
	}
	mount := testfs.Filesystem(t, testfs.Ext4NoProject, 64<<20)
	major, minor = deviceOf(t, mount)
	if major == 0 {
		t.Fatal("the test filesystem has no block device")
	}
	block, err := filepath.EvalSymlinks(filepath.Join("/sys/dev/block", strconv.FormatUint(uint64(major), 10)+":"+strconv.FormatUint(uint64(minor), 10)))
	if err != nil {
		t.Fatal(err)
	}
	scheduler := filepath.Join(block, "queue", "scheduler")
	before, err := os.ReadFile(scheduler)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(before), "[bfq]") {
		t.Fatal("the fresh loop device already uses bfq", string(before))
	}
	if p := resources.ProbeIOWeight("/sys", "/sys/fs/cgroup", major, minor); p.Supported {
		t.Fatalf("loop device before bfq: %+v", p)
	}
	previous := ""
	for _, f := range strings.Fields(string(before)) {
		if strings.HasPrefix(f, "[") {
			previous = strings.Trim(f, "[]")
		}
	}
	if previous == "" {
		t.Fatalf("no active scheduler in %q", before)
	}
	if err = os.WriteFile(scheduler, []byte("bfq"), 0o600); err != nil {
		t.Fatal("switching the loop device to bfq:", err)
	}
	// Cleanups run last-in first-out: the scheduler is restored before the
	// device is detached (an unbound loop device keeps its queue), so the
	// module can be unloaded afterwards.
	t.Cleanup(func() {
		if err := os.WriteFile(scheduler, []byte(previous), 0o600); err != nil { //nolint:gosec // sysfs scheduler of the test's own loop device
			t.Errorf("restoring the scheduler %s: %v", previous, err)
		}
	})
	p := resources.ProbeIOWeight("/sys", "/sys/fs/cgroup", major, minor)
	if !p.Supported || p.Mode != resources.IOWeightBFQ {
		t.Fatalf("loop device with bfq: %+v", p)
	}

	// The weight reaches the container's cgroup (Docker BlkioWeight →
	// io.bfq.weight while bfq is loaded).
	n := newEggNode(t)
	n.withResources()
	n.m.Close()
	n.o.Resources.IOWeight = func() bool { return true }
	if n.m, err = server.New(context.Background(), n.o); err != nil {
		t.Fatal(err)
	}
	spec := plainSpec(256)
	spec.IoWeight = 300
	id := spec.GetServerId()
	if got := n.wait(n.submit(spec, cmd("create", id, 1, false)), 3*time.Minute); got.ErrorCode != "" {
		t.Fatalf("create %+v", got)
	}
	if got := n.wait(n.submit(spec, cmd("start", id, 1, false)), 2*time.Minute); got.ErrorCode != "" {
		t.Fatalf("start %+v", got)
	}
	dir := n.cgroup(id)
	if got := readCgroup(t, dir, "io.bfq.weight"); got != "default 300" {
		t.Fatalf("io.bfq.weight %q", got)
	}
	if r := n.m.ServerRuntime(true); len(r) != 1 || r[0].GetIoWeightState() != daemonv1.IoWeightState_IO_WEIGHT_STATE_APPLIED {
		t.Fatalf("runtime report %v", r)
	}
	if got := n.wait(n.submit(spec, cmd("stop", id, 1, false)), 2*time.Minute); got.ErrorCode != "" {
		t.Fatalf("stop %+v", got)
	}
}

// serverRecord polls the journaled record until ok accepts it.
func (n *eggNode) serverRecord(id string, timeout time.Duration, ok func(*store.Server) bool) *store.Server {
	n.t.Helper()
	var last *store.Server
	for deadline := time.Now().Add(timeout); time.Now().Before(deadline); time.Sleep(200 * time.Millisecond) { //nolint:forbidigo // waits on the real Docker daemon, kernel or processes (halvo_root VM test)
		servers, err := n.db.Servers(context.Background())
		if err != nil {
			n.t.Fatal(err)
		}
		for _, s := range servers {
			if s.ID == id {
				last = s
				if ok(s) {
					return s
				}
			}
		}
	}
	n.t.Fatalf("server %s: %+v", id, last)
	return nil
}

// SPEC-0014 AC-05, D1, D22, D57 as root with Docker: a real server's
// network counters are read from its namespace through /proc/<pid>/net/dev
// into ServerResources; a crash restarts it through the start path, a
// second crash within 60 s leaves it offline and crash-locked, and the lock
// survives a daemon restart.
// AC: SPEC-0014 AC-05
func TestRootNetworkCountersAndCrashLock(t *testing.T) {
	n := newEggNode(t)
	n.withResources()
	spec := plainSpec(256)
	id := spec.GetServerId()
	if got := n.wait(n.submit(spec, cmd("create", id, 1, false)), 3*time.Minute); got.ErrorCode != "" {
		t.Fatalf("create %+v", got)
	}
	if got := n.wait(n.submit(spec, cmd("start", id, 1, false)), 2*time.Minute); got.ErrorCode != "" {
		t.Fatalf("start %+v", got)
	}
	mo := n.m.NewMonitor()
	mo.Tick(t.Context())
	// Traffic out of the namespace (a TEST-NET address; the SYN leaves
	// eth0 whether or not it is answered).
	n.console(id, "dial 192.0.2.1:9", "dial ")
	time.Sleep(time.Second) //nolint:forbidigo // waits on the real Docker daemon, kernel or processes (halvo_root VM test)
	mo.Tick(t.Context())
	report := mo.Report(t.Context(), nil, nil)
	if len(report.GetServers()) != 1 || report.GetServers()[0].GetNetworkTxBytes() == 0 {
		t.Fatalf("no network counters: %v", report.GetServers())
	}
	// D1: crash → restarted.
	starts := func(s *store.Server) bool { return s.State == daemonv1.ServerState_SERVER_STATE_RUNNING }
	if err := n.m.Input(t.Context(), id, "crash"); err != nil {
		t.Fatal(err)
	}
	rec := n.serverRecord(id, 2*time.Minute, func(s *store.Server) bool { return s.Crash != nil && starts(s) })
	if rec.Crash.Decision != activity.DecisionRestarted || rec.Crash.ExitCode != 3 || rec.Crash.Locked {
		t.Fatalf("first crash %+v", rec.Crash)
	}
	// A daemon restart between the crashes; then a crash within 60 s.
	n.m.Close()
	var err error
	if n.m, err = server.New(context.Background(), n.o); err != nil {
		t.Fatal(err)
	}
	n.console(id, "argv", "argv: ")
	if err = n.m.Input(t.Context(), id, "crash"); err != nil {
		t.Fatal(err)
	}
	rec = n.serverRecord(id, time.Minute, func(s *store.Server) bool {
		return s.Crash != nil && s.Crash.Locked && s.State == daemonv1.ServerState_SERVER_STATE_OFFLINE
	})
	if rec.Crash.Decision != activity.DecisionCrashLocked {
		t.Fatalf("second crash %+v", rec.Crash)
	}
	n.m.Close()
	if n.m, err = server.New(context.Background(), n.o); err != nil {
		t.Fatal(err)
	}
	time.Sleep(3 * time.Second) //nolint:forbidigo // waits on the real Docker daemon, kernel or processes (halvo_root VM test)
	rec = n.serverRecord(id, time.Second, func(*store.Server) bool { return true })
	if !rec.Crash.Locked || rec.State != daemonv1.ServerState_SERVER_STATE_OFFLINE {
		t.Fatalf("lock after a daemon restart %+v %v", rec.Crash, rec.State)
	}
	if r := n.m.ServerRuntime(true); len(r) != 1 || !r[0].GetCrashLocked() || r[0].GetRestartDecision() != daemonv1.RestartDecision_RESTART_DECISION_CRASH_LOCKED {
		t.Fatalf("runtime report %v", r)
	}
	// A manual start clears the lock.
	if got := n.wait(n.submit(spec, cmd("start", id, 1, false)), 2*time.Minute); got.ErrorCode != "" {
		t.Fatalf("manual start %+v", got)
	}
	if rec = n.serverRecord(id, time.Minute, starts); rec.Crash.Locked {
		t.Fatal("manual start kept the lock")
	}
	if got := n.wait(n.submit(spec, cmd("stop", id, 1, false)), 2*time.Minute); got.ErrorCode != "" {
		t.Fatalf("stop %+v", got)
	}
}

// SPEC-0014 AC-05, D2, negative case 2 with Docker: a running container
// without the Halvo labels is neither reported nor touched; a running
// container with the labels of a server the daemon does not know is
// reported as an orphan and never stopped or removed, across a daemon start.
// AC: SPEC-0014 AC-05
func TestRootOrphansAndUnmanagedUntouched(t *testing.T) {
	n := newEggNode(t)
	ctx := t.Context()
	unknown := ids.New(ids.Server)
	create := func(name string, labels map[string]string) string {
		t.Helper()
		res, err := n.r.client.ContainerCreate(ctx, client.ContainerCreateOptions{Name: name, Config: &container.Config{Image: "halvo/test-server:m1", Entrypoint: []string{"/halvo-test-server"}, OpenStdin: true, Labels: labels}, HostConfig: &container.HostConfig{NetworkMode: "none"}})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { removeContainer(t, n.r.client, res.ID) })
		if _, err = n.r.client.ContainerStart(ctx, res.ID, client.ContainerStartOptions{}); err != nil {
			t.Fatal(err)
		}
		return res.ID
	}
	plain := create("halvo-test-unmanaged-"+strings.ToLower(unknown[4:12]), nil)
	// A realistic leftover (review N2): the name and the labels of a Halvo
	// server container, so the actor that Manager.New creates for it
	// observes it through Find.
	orphan := create("halvo-"+unknown, map[string]string{"halvo.server_id": unknown, "halvo.generation": "1", "halvo.command_id": ids.New(ids.Command), "halvo.cpu_mode": "shared"})
	n.m.Close()
	var err error
	if n.m, err = server.New(context.Background(), n.o); err != nil {
		t.Fatal(err)
	}
	// The actor observed the container and failed to load its spec (its
	// record says so), and the orphan is reported; polled, no fixed sleep.
	n.serverRecord(unknown, time.Minute, func(s *store.Server) bool { return s.ObservationFailed })
	// Only this test's orphan is asserted: the shared Docker host may hold
	// other labeled containers, which are orphans too (TASK-0236).
	var orphans []*daemonv1.OrphanContainer
	var own []*daemonv1.OrphanContainer
	for deadline := time.Now().Add(time.Minute); time.Now().Before(deadline) && len(own) == 0; time.Sleep(100 * time.Millisecond) { //nolint:forbidigo // waits on the real Docker daemon, kernel or processes (halvo_root VM test)
		if orphans, err = n.m.Orphans(ctx); err != nil {
			t.Fatal(err)
		}
		own = own[:0]
		for _, o := range orphans {
			if o.GetServerId() == unknown || o.GetContainerId() == orphan || o.GetContainerId() == plain {
				own = append(own, o)
			}
		}
	}
	if len(own) != 1 || own[0].GetContainerId() != orphan || own[0].GetServerId() != unknown || own[0].GetName() != "halvo-"+unknown {
		t.Fatalf("orphans %v", orphans)
	}
	for _, id := range []string{plain, orphan} {
		insp, err := n.r.client.ContainerInspect(ctx, id, client.ContainerInspectOptions{})
		if err != nil || insp.Container.State == nil || !insp.Container.State.Running {
			t.Fatalf("container %s touched: %v %v", id, insp.Container.State, err)
		}
	}
	if r := n.m.ServerRuntime(true); len(r) != 0 {
		t.Fatalf("runtime report for an orphan %v", r)
	}
}
