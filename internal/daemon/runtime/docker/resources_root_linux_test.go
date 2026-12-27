//go:build linux && halvo_root

package docker

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/gen/ws"
	"github.com/halvo/halvo/internal/daemon/idmap"
	"github.com/halvo/halvo/internal/daemon/resources"
	"github.com/halvo/halvo/internal/daemon/server"
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/moby/moby/client"
)

// plainSpec is a test server without installer and config files.
func plainSpec(memoryMiB uint64) *daemonv1.ServerSpec {
	return &daemonv1.ServerSpec{ServerId: ids.New(ids.Server), Generation: 1, Runtime: daemonv1.EggRuntime_EGG_RUNTIME_NONE, Cpu: &daemonv1.CpuPlacement{Mode: daemonv1.CpuMode_CPU_MODE_SHARED}, Image: "halvo/test-server:m1", StartupArgv: []string{"/halvo-test-server"},
		Environment: map[string]string{}, Limits: &daemonv1.ServerLimits{MemoryBytes: memoryMiB << 20, CpuPercent: 200, DiskBytes: 256 << 20, Pids: 512},
		Stop: &daemonv1.StopMethod{Method: &daemonv1.StopMethod_StdinCommand{StdinCommand: "stop"}}, StopTimeoutSeconds: 10, StartupTimeoutSeconds: 60, ContainerPort: 25565,
		Started: &daemonv1.StartedDetection{Substrings: []string{"Halvo test server ready"}}}
}

func (n *eggNode) remapped() bool {
	m, err := idmap.Detect(n.t.Context(), n.r, "/etc/subuid", "/etc/subgid", "dockremap")
	if err != nil {
		n.t.Fatal(err)
	}
	return m.Remapped
}

func (n *eggNode) withResources() {
	n.m.Close()
	n.o.Resources = server.ResourceOptions{Cgroups: resources.HostCgroups{}, Burst: func() bool { return true }, Placement: &server.Placement{Runtime: n.r, Tasks: n.r, Updater: n.r}}
	m, err := server.New(context.Background(), n.o)
	if err != nil {
		n.t.Fatal(err)
	}
	n.m = m
}

func (n *eggNode) cgroup(id string) string {
	n.t.Helper()
	insp, err := n.r.client.ContainerInspect(n.t.Context(), "halvo-"+id, client.ContainerInspectOptions{})
	if err != nil {
		n.t.Fatal(err)
	}
	dir, err := resources.HostCgroups{}.Path(insp.Container.State.Pid, insp.Container.ID)
	if err != nil {
		n.t.Fatal(err)
	}
	return dir
}

func readCgroup(t *testing.T, dir, file string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, file)) //nolint:gosec // validated container cgroup
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(b))
}

// AC-09 (XFS part), AC-16, AC-19, D3: from inside a non-root container the
// writes stop at the project quota; chproj succeeds only without
// userns-remap (the kernel refuses project changes outside the initial
// user namespace); cpu.max, cpu.weight and the burst are applied after the
// start; an OOM-killed child is counted without a state change and an
// in-process allocation beyond the limit ends the server as OOM_KILLED.
// AC: SPEC-0004 AC-09
// AC: SPEC-0004 AC-16
func TestRootResourcesInsideContainer(t *testing.T) {
	n := newEggNode(t)
	n.withResources()
	spec := plainSpec(1024)
	// The OOM kill below must end offline: no SPEC-0014 D1 restart here.
	spec.CrashPolicy = &daemonv1.CrashPolicy{}
	id := spec.GetServerId()
	if got := n.wait(n.submit(spec, cmd("create", id, 1, false)), 3*time.Minute); got.ErrorCode != "" {
		t.Fatalf("create %+v", got)
	}
	if got := n.wait(n.submit(spec, cmd("start", id, 1, false)), 2*time.Minute); got.ErrorCode != "" {
		t.Fatalf("start %+v", got)
	}
	if got := n.console(id, "argv", "argv: "); got != `argv: ["/halvo-test-server"]` {
		t.Fatalf("argv %s", got)
	}
	dir := n.cgroup(id)
	if got := readCgroup(t, dir, "cpu.max"); got != "200000 100000" {
		t.Fatalf("cpu.max %q", got)
	}
	if got := readCgroup(t, dir, "cpu.weight"); got != "200" {
		t.Fatalf("cpu.weight %q", got)
	}
	if b, err := os.ReadFile(filepath.Join(dir, "cpu.max.burst")); err == nil && strings.TrimSpace(string(b)) != "200000" { //nolint:gosec // cgroup
		t.Fatalf("cpu.max.burst %q", b)
	}
	if got := readCgroup(t, dir, "memory.max"); got != strconv.Itoa(1024<<20) {
		t.Fatalf("memory.max %q", got)
	}
	// The quota bounds the container (XFS answers ENOSPC for a project);
	// the file never exceeds the quota.
	// D3: project-ID changes from inside.
	chproj := n.console(id, "chproj", "chproj ")
	if n.remapped() {
		if !strings.HasPrefix(chproj, "chproj failed: ") {
			t.Fatalf("chproj with userns-remap: %s", chproj)
		}
	} else if chproj != "chproj ok" {
		t.Fatalf("chproj without userns-remap: %s", chproj)
	}
	// fill syncs every MiB, so the page cache of the loop-backed test
	// filesystem cannot push the container into its memory limit.
	got := n.consoleWait(id, "fill 300", "fill ", 3*time.Minute)
	if !strings.HasPrefix(got, "fill failed: ENOSPC after ") && !strings.HasPrefix(got, "fill failed: EDQUOT after ") {
		t.Fatalf("fill beyond the quota: %s", got)
	}
	if st, err := os.Stat(filepath.Join(n.volumes.Mountpoint(id), "fill.bin")); err != nil || st.Size() > 256<<20 || st.Size() < 250<<20 {
		t.Fatalf("file and quota: %v %v", st, err)
	}
	if got := n.console(id, "fill 1", "fill "); !strings.HasPrefix(got, "fill failed: ") {
		t.Fatalf("fill at the quota: %s", got)
	}
	// AC-19: an OOM-killed child does not end the server.
	if got := n.console(id, "alloc-child 2048", "alloc-child "); !strings.HasPrefix(got, "alloc-child killed") {
		t.Fatalf("alloc-child: %s", got)
	}
	if events := readCgroup(t, dir, "memory.events"); !strings.Contains(events, "oom_kill 1") {
		t.Fatalf("memory.events %q", events)
	}
	// In-process allocation beyond the limit: OOM_KILLED.
	if err := n.m.Input(t.Context(), id, "alloc 2048"); err != nil {
		t.Fatal(err)
	}
	var last *daemonv1.ServerStateChanged
	for deadline := time.Now().Add(time.Minute); time.Now().Before(deadline); time.Sleep(200 * time.Millisecond) { //nolint:forbidigo // waits on the real Docker daemon, kernel or processes (halvo_root VM test)
		events, err := n.db.Events(context.Background(), 0, 1000)
		if err != nil {
			t.Fatal(err)
		}
		if last = events[len(events)-1]; last.GetState() == daemonv1.ServerState_SERVER_STATE_OFFLINE {
			break
		}
	}
	if last.GetState() != daemonv1.ServerState_SERVER_STATE_OFFLINE || last.GetExitReason() != daemonv1.ExitReason_EXIT_REASON_OOM_KILLED {
		t.Fatalf("exit event %v", last)
	}
}

// consoleWait is console with a longer timeout.
func (n *eggNode) consoleWait(id, line, prefix string, timeout time.Duration) string {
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
	deadline := time.After(timeout)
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
		case <-deadline:
			n.t.Fatalf("no %q after %q", prefix, line)
		}
	}
}
