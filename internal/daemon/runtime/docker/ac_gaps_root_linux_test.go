//go:build linux && halvo_root

package docker

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/datadir"
	"github.com/halvo/halvo/internal/daemon/quota"
	"github.com/halvo/halvo/internal/daemon/server"
	"github.com/halvo/halvo/internal/daemon/testfs"
	"golang.org/x/sys/unix"
)

func gapStart(t *testing.T, n *eggNode, s *daemonv1.ServerSpec, create bool) {
	t.Helper()
	if create {
		if got := n.wait(n.submit(s, cmd("create", s.GetServerId(), s.GetGeneration(), false)), time.Minute); got.ErrorCode != "" {
			t.Fatal("create", got.ErrorCode)
		}
	}
	if got := n.wait(n.submit(s, cmd("start", s.GetServerId(), s.GetGeneration(), false)), time.Minute); got.ErrorCode != "" {
		t.Fatal("start", got.ErrorCode)
	}
}

func gapStop(t *testing.T, n *eggNode, s *daemonv1.ServerSpec) {
	t.Helper()
	if got := n.wait(n.submit(s, cmd("stop", s.GetServerId(), s.GetGeneration(), false)), time.Minute); got.ErrorCode != "" {
		t.Fatal("stop", got.ErrorCode)
	}
}

func gapRestartManager(t *testing.T, n *eggNode) {
	t.Helper()
	n.m.Close()
	m, err := server.New(t.Context(), n.o)
	if err != nil {
		t.Fatal(err)
	}
	n.m = m
}

func gapOffline(t *testing.T, n *eggNode, id string, want daemonv1.ExitReason) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	tick := time.NewTicker(20 * time.Millisecond)
	defer tick.Stop()
	for {
		events, err := n.db.Events(ctx, 0, 1000)
		if err != nil {
			t.Fatal(err)
		}
		for i := len(events) - 1; i >= 0; i-- {
			if e := events[i]; e.GetServerId() == id {
				if e.GetState() == daemonv1.ServerState_SERVER_STATE_OFFLINE {
					if e.GetExitReason() != want {
						t.Fatalf("exit reason %v, want %v", e.GetExitReason(), want)
					}
					return
				}
				break
			}
		}
		select {
		case <-ctx.Done():
			t.Fatal("server did not go offline", ctx.Err())
		case <-tick.C:
		}
	}
}

// AC: SPEC-0004 AC-15
func TestBridgeAliasSurvivesNewContainer(t *testing.T) {
	n := newEggNode(t)
	a, b := plainSpec(256), plainSpec(256)
	a.StartupArgv = append(a.StartupArgv, "{{server.bridge_host}}")
	gapStart(t, n, a, true)
	gapStart(t, n, b, true)
	alias := strings.ReplaceAll(a.GetServerId(), "_", "-")
	if got := n.console(a.GetServerId(), "argv", "argv: "); !strings.Contains(got, alias) {
		t.Fatal("bridge_host not rendered", got)
	}
	if got := n.console(a.GetServerId(), "listen 25565", "listen "); got != "listen ok 25565" {
		t.Fatal(got)
	}
	if got := n.console(b.GetServerId(), "dial "+alias+":25565", "dial "); got != "dial ok" {
		t.Fatal("bridge DNS/connect", got)
	}
	before, err := n.r.Find(t.Context(), a.GetServerId())
	if err != nil || before == nil {
		t.Fatal(before, err)
	}
	gapStop(t, n, a)
	gapStart(t, n, a, false)
	after, err := n.r.Find(t.Context(), a.GetServerId())
	if err != nil || after == nil || before.ID == after.ID {
		t.Fatal("restart did not replace the container", after, err)
	}
	if got := n.console(a.GetServerId(), "listen 25565", "listen "); got != "listen ok 25565" {
		t.Fatal(got)
	}
	if got := n.console(b.GetServerId(), "dial "+alias+":25565", "dial "); got != "dial ok" {
		t.Fatal("alias did not survive restart", got)
	}
}

// AC: SPEC-0004 AC-19
func TestExitReasonsIncludingOOMDuringDaemonDowntime(t *testing.T) {
	n := newEggNode(t)
	n.withResources()
	s := plainSpec(256)
	s.CrashPolicy = &daemonv1.CrashPolicy{}
	id := s.GetServerId()
	gapStart(t, n, s, true)
	mo := n.m.NewMonitor()
	mo.Tick(t.Context())
	if got := n.console(id, "alloc-child 1024", "alloc-child "); !strings.HasPrefix(got, "alloc-child killed") {
		t.Fatal(got)
	}
	mo.Tick(t.Context())
	r := mo.Report(t.Context(), nil, nil)
	if len(r.GetServers()) != 1 || r.GetServers()[0].GetOomKills() == 0 || len(n.m.Running()) != 1 {
		t.Fatal("child OOM changed state or was not counted", r)
	}
	if err := n.m.Input(t.Context(), id, "alloc 1024"); err != nil {
		t.Fatal(err)
	}
	gapOffline(t, n, id, daemonv1.ExitReason_EXIT_REASON_OOM_KILLED)
	gapStart(t, n, s, false)
	// The process keeps running after the daemon's shutdown; only Docker
	// observes the OOM. Restart must recover the exit reason from Docker.
	n.m.Close()
	c, err := n.r.Find(t.Context(), id)
	if err != nil || c == nil {
		t.Fatal(c, err)
	}
	attachment, err := n.r.Attach(t.Context(), c.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err = attachment.Input(t.Context(), "alloc 1024"); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	if code, err := n.r.Wait(ctx, c.ID); err != nil || code != 137 {
		t.Fatal("downtime OOM", code, err)
	}
	_ = attachment.Close()
	gapRestartManager(t, n)
	gapOffline(t, n, id, daemonv1.ExitReason_EXIT_REASON_OOM_KILLED)
	gapStart(t, n, s, false)
	if err := n.m.Input(t.Context(), id, "crash"); err != nil {
		t.Fatal(err)
	}
	gapOffline(t, n, id, daemonv1.ExitReason_EXIT_REASON_EXITED)
	gapStart(t, n, s, false)
	gapStop(t, n, s)
	gapOffline(t, n, id, daemonv1.ExitReason_EXIT_REASON_STOPPED)
	gapStart(t, n, s, false)
	if got := n.console(id, "ignore-stop", "echo: "); got != "echo: ignore-stop" {
		t.Fatal(got)
	}
	gapStop(t, n, s)
	gapOffline(t, n, id, daemonv1.ExitReason_EXIT_REASON_KILLED)
}

// gapFilesystem replaces the fixture's unused data filesystem before any
// servers are created. It keeps the same Docker/runtime and actor wiring.
func gapFilesystem(t *testing.T, n *eggNode, kind string, size int64) {
	t.Helper()
	n.m.Close()
	base := filepath.Join(testfs.Filesystem(t, kind, size), "servers")
	if err := os.Mkdir(base, 0o700); err != nil {
		t.Fatal(err)
	}
	q, report, err := quota.Detect(t.Context(), quota.Config{ServersDir: base, Store: n.db, Owner: n.host, UsernsRemap: true, ProjidPath: filepath.Join(t.TempDir(), "projid"), MinFreeBytes: 64 << 20})
	if err != nil || (kind != testfs.Ext4NoProject && report.ProbeError != "") {
		t.Fatal(report, err)
	}
	t.Cleanup(func() { _ = q.Close() })
	t.Cleanup(func() {
		entries, _ := os.ReadDir(base)
		for _, e := range entries {
			_ = unix.Unmount(filepath.Join(base, e.Name()), unix.MNT_DETACH)
		}
	})
	n.volumes = datadir.New(datadir.Config{Quota: q, Store: n.db, ServersDir: base, Reserve: 64 << 20})
	n.o.Egg.Volumes, n.o.Egg.Storage = n.volumes, n.volumes
	n.o.Resources.RepairPending = n.volumes.RepairPending
	gapRestartManager(t, n)
}

// AC: SPEC-0004 AC-11
func TestMeasuredExt4ContainerFillStopAndRestart(t *testing.T) {
	n := newEggNode(t)
	gapFilesystem(t, n, testfs.Ext4NoProject, 2<<30)
	s := plainSpec(1024)
	s.CrashPolicy = &daemonv1.CrashPolicy{}
	id := s.GetServerId()
	gapStart(t, n, s, true)
	root, err := n.o.Egg.Roots(t.Context(), id, 256<<20)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close(context.Background()) }()
	n.volumes.SetScan(func(ctx context.Context, _ string) (int64, error) { return root.DiskUsage(ctx) })
	if got := n.consoleWait(id, "fill 244", "fill ", time.Minute); !strings.HasPrefix(got, "fill ok") {
		t.Fatal(got)
	}
	if stop := n.volumes.MeasureOnce(t.Context(), id); stop || n.volumes.Disk(t.Context(), id).State != datadir.DiskWarning {
		t.Fatal("95% warning", stop, n.volumes.Disk(t.Context(), id))
	}
	if got := n.consoleWait(id, "fill 300", "fill ", time.Minute); !strings.HasPrefix(got, "fill ok") {
		t.Fatal("container should be able to exceed measured limit", got)
	}
	if !n.volumes.MeasureOnce(t.Context(), id) {
		t.Fatal("measurement did not request stop")
	}
	if err := n.m.InternalStop(t.Context(), id, "internal-stop:disk:"); err != nil {
		t.Fatal(err)
	}
	gapOffline(t, n, id, daemonv1.ExitReason_EXIT_REASON_DISK_QUOTA_EXCEEDED)
	if got := n.wait(n.submit(s, cmd("start", id, 1, false)), time.Minute); got.ErrorCode != "quota_exceeded" {
		t.Fatal("start was not refused", got.ErrorCode)
	}
	if err := root.Remove(t.Context(), "fill.bin"); err != nil {
		t.Fatal(err)
	}
	gapStart(t, n, s, false)
}

// AC: SPEC-0004 AC-47
func TestUnlimitedDiskReserveStopsOnlyUnlimitedServers(t *testing.T) {
	n := newEggNode(t)
	gapFilesystem(t, n, testfs.Ext4, 1<<30)
	a, b, limited := plainSpec(1024), plainSpec(1024), plainSpec(256)
	for _, s := range []*daemonv1.ServerSpec{a, b} {
		s.Limits.UnlimitedDisk = true
		s.Limits.DiskBytes = 256 << 20
		s.CrashPolicy = &daemonv1.CrashPolicy{}
	}
	for _, s := range []*daemonv1.ServerSpec{a, b, limited} {
		gapStart(t, n, s, true)
	}
	if got := n.consoleWait(a.GetServerId(), "fill 300", "fill ", time.Minute); !strings.HasPrefix(got, "fill ok") {
		t.Fatal("unlimited write beyond disk_mib", got)
	}
	if d := n.volumes.Disk(t.Context(), a.GetServerId()); !d.Known || d.Used <= 256<<20 || d.Quota != datadir.Unlimited {
		t.Fatal("unlimited usage not reported", d)
	}
	// The second server consumes the actual shared filesystem, rather than
	// substituting a fake statfs. The limited server remains running.
	got := n.consoleWait(b.GetServerId(), "fill 680", "fill ", 2*time.Minute)
	if !strings.HasPrefix(got, "fill ok") && !strings.Contains(got, "ENOSPC") {
		t.Fatal(got)
	}
	tripped, err := n.volumes.CheckReserve()
	if err != nil || !tripped {
		t.Fatal("real filesystem did not cross reserve", tripped, err, got)
	}
	started := time.Now()
	for _, id := range n.volumes.Unlimited() {
		if err := n.m.InternalStop(t.Context(), id, "internal-stop:reserve:"); err != nil {
			t.Fatal(err)
		}
	}
	for _, s := range []*daemonv1.ServerSpec{a, b} {
		gapOffline(t, n, s.GetServerId(), daemonv1.ExitReason_EXIT_REASON_DISK_RESERVE_REACHED)
	}
	if time.Since(started) > 10*time.Second+time.Duration(a.GetStopTimeoutSeconds())*time.Second {
		t.Fatal("reserve stop exceeded monitor interval plus stop timeout")
	}
	if c, err := n.r.Find(t.Context(), limited.GetServerId()); err != nil || c == nil || !c.Running {
		t.Fatal("limited server stopped", c, err)
	}
	if got := n.wait(n.submit(a, cmd("start", a.GetServerId(), 1, false)), time.Minute); got.ErrorCode != "disk_reserve_exceeded" {
		t.Fatal("unlimited start was not refused", got.ErrorCode)
	}
	for _, s := range []*daemonv1.ServerSpec{a, b} {
		if err := os.Remove(filepath.Join(n.volumes.Mountpoint(s.GetServerId()), "fill.bin")); err != nil {
			t.Fatal(err)
		}
	}
	if tripped, err := n.volumes.CheckReserve(); err != nil || tripped {
		t.Fatal("freed space did not clear reserve", tripped, err)
	}
	gapStart(t, n, a, false)
}

// Partial repair evidence: running containers survive startup verification.
// TASK-0206 supplies the missing SFTP busy mapping before this AC can close.
func TestRunningServerDefersQuotaRepairUntilNextStart(t *testing.T) {
	n := newEggNode(t)
	n.withResources()
	n.o.Resources.RepairPending = n.volumes.RepairPending
	gapRestartManager(t, n)
	s := plainSpec(256)
	gapStart(t, n, s, true)
	id := s.GetServerId()
	before, err := n.r.Find(t.Context(), id)
	if err != nil || before == nil {
		t.Fatal(before, err)
	}
	root, err := n.o.Egg.Roots(t.Context(), id, 256<<20)
	if err != nil {
		t.Fatal(err)
	}
	if err := root.SetProjectTree(t.Context(), 0); err != nil {
		t.Fatal(err)
	}
	if err := root.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := n.volumes.Remount(t.Context(), id, 256<<20); err != nil {
		t.Fatal(err)
	}
	gapRestartManager(t, n)
	after, err := n.r.Find(t.Context(), id)
	if err != nil || after == nil || !after.Running || after.ID != before.ID {
		t.Fatal("startup stopped/replaced the running server", after, err)
	}
	mo := n.m.NewMonitor()
	mo.Tick(t.Context())
	r := mo.Report(t.Context(), nil, nil)
	if len(r.GetServers()) != 1 || !r.GetServers()[0].GetQuotaRepairPending() {
		t.Fatal("repair pending not reported", r)
	}
	gapStop(t, n, s)
	gapStart(t, n, s, false)
	if n.volumes.RepairPending(id) {
		t.Fatal("next start did not repair")
	}
}
