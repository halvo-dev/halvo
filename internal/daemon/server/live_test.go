package server

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/gen/ws"
	"github.com/halvo/halvo/internal/daemon/console"
	"github.com/halvo/halvo/internal/daemon/resources"
	"github.com/halvo/halvo/internal/daemon/runtime"
)

// liveNode is a node with one server: a container Docker knows (nil: none),
// its cgroup files and a clock.
type liveNode struct {
	runtime.Runtime
	*fakeCgroups
	container *runtime.Container
	finds     int
	now       time.Time
	proc      fstest.MapFS
	mo        *Monitor
	source    console.LiveSource
}

func (n *liveNode) Find(ctx context.Context, _ string) (*runtime.Container, error) {
	n.finds++
	if _, bounded := ctx.Deadline(); !bounded {
		panic("Docker call without a deadline")
	}
	return n.container, nil
}

func (n *liveNode) List(context.Context) ([]runtime.Container, error) {
	if n.container == nil {
		return nil, nil
	}
	return []runtime.Container{*n.container}, nil
}

// Path knows only the process of the current container, like /proc.
func (n *liveNode) Path(pid int, id string) (string, error) {
	if n.container == nil || !n.container.Running || n.container.Pid != pid || n.container.ID != id {
		return "", resources.ErrCgroupPath
	}
	return "/sys/fs/cgroup/" + id, nil
}

func (n *liveNode) set(file, value string) { n.files[file] = value }

func newLiveNode() *liveNode {
	n := &liveNode{fakeCgroups: newFakeCgroups(), now: time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC), proc: fstest.MapFS{}}
	m := &Manager{updating: map[string]bool{}, options: Options{Runtime: n, Resources: ResourceOptions{Cgroups: n}}}
	n.source = m.liveSource("srv_live")
	if _, ok := n.source(context.Background()); ok || n.finds != 0 {
		panic("a sample without a monitor")
	}
	n.mo = m.NewMonitor()
	n.mo.Now, n.mo.Proc = func() time.Time { return n.now }, n.proc
	return n
}

// run makes id with pid the running container; it received rx bytes and sent
// twice as many.
func (n *liveNode) run(id string, pid int, rx uint64) {
	n.container = &runtime.Container{ID: id, ServerID: "srv_live", Running: true, Pid: pid}
	n.proc[strconv.Itoa(pid)+"/net/dev"] = &fstest.MapFile{Data: []byte(netDevFile(rx, 2*rx))}
}

// tick is one round of the 10 s sampler; only its samples count here.
func (n *liveNode) tick() {
	s, ok := readSample(n, "/sys/fs/cgroup/x", n.now)
	if !ok {
		panic("no sample")
	}
	n.mo.samples[n.container.ID] = append(n.mo.samples[n.container.ID], s)
}

func (n *liveNode) sample(t *testing.T) ws.ServerStats {
	t.Helper()
	s, ok := n.source(t.Context())
	if !ok {
		t.Fatal("no sample")
	}
	if err := s.Validate(); err != nil {
		t.Fatal(err)
	}
	return s
}

// The live stats carry every field of the contract. The CPU usage is that of
// the last second; the first sample counts from the 10 s sampler. A known
// container is read without Docker.
// Task: TASK-0561 AC-01, AC-03
func TestLiveSourceFields(t *testing.T) {
	n := newLiveNode()
	n.run("c1", 42, 42)
	used := uint64(4096)
	n.mo.Disk = func(context.Context, string) (*uint64, uint64, daemonv1.DiskState, daemonv1.DiskSource, time.Time) {
		return &used, 1 << 30, daemonv1.DiskState_DISK_STATE_WARNING, daemonv1.DiskSource_DISK_SOURCE_SCAN, n.now
	}
	n.set("memory.current", "1048576")
	n.set("memory.max", "134217728")
	n.set("io.stat", "8:0 rbytes=100 wbytes=20 rios=1 wios=1 dbytes=0 dios=0\n7:0 rbytes=1 wbytes=2 rios=1 wios=1 dbytes=0 dios=0")
	n.tick()
	n.now = n.now.Add(5 * time.Second)
	n.set("cpu.stat", "usage_usec 2500000")
	want := ws.ServerStats{SampledAt: "2026-12-27T12:00:05Z", CpuUsagePermille: 500, MemoryCurrentBytes: 1 << 20, MemoryMaxBytes: 128 << 20,
		NetworkRxBytes: 42, NetworkTxBytes: 84, DiskUsedBytes: 4096, DiskState: ws.ServerStatsDiskStateWarning}
	io := ws.ServerStatsBlockIo{ReadBytes: 101, WriteBytes: 22}
	got := n.sample(t)
	if got.BlockIo == nil || *got.BlockIo != io {
		t.Fatalf("block_io %+v", got.BlockIo)
	}
	if got.BlockIo = nil; got != want {
		t.Fatalf("stats %+v\nwant  %+v", got, want)
	}
	// One second later: two cores were busy.
	n.now = n.now.Add(time.Second)
	n.set("cpu.stat", "usage_usec 4500000")
	n.set("io.stat", "8:0 rbytes=100 wbytes=5000 rios=1 wios=1 dbytes=0 dios=0")
	if got = n.sample(t); got.CpuUsagePermille != 2000 || got.BlockIo == nil || got.BlockIo.WriteBytes != 5000 {
		t.Fatalf("stats %+v %+v", got, got.BlockIo)
	}
	for range 10 {
		n.now = n.now.Add(time.Second)
		if got = n.sample(t); got.CpuUsagePermille != 0 {
			t.Fatalf("idle server uses %d", got.CpuUsagePermille)
		}
	}
	if n.finds != 1 {
		t.Fatalf("Docker asked %d times for one container", n.finds)
	}
	// Nobody watched for a while: the first new sample counts from the 10 s
	// sampler, not from the last live one.
	n.now = n.now.Add(time.Hour)
	n.set("cpu.stat", "usage_usec 100000000")
	n.tick()
	n.now = n.now.Add(2 * time.Second)
	n.set("cpu.stat", "usage_usec 101000000")
	if got = n.sample(t); got.CpuUsagePermille != 500 {
		t.Fatalf("CPU after a pause %d, want 500", got.CpuUsagePermille)
	}
}

// The memory of a server is what it uses without the page cache the kernel
// can drop, in the live stats and in the ResourceReport. Without a usable
// memory.stat it is memory.current. The limit and the OOM kills stay as the
// kernel reports them.
// Task: TASK-0709 AC-01
func TestMemoryIsWithoutThePageCache(t *testing.T) {
	const current = 1 << 30
	for name, c := range map[string]struct {
		stat string
		want uint64
	}{
		"page cache":         {"anon 268435456\nfile 805306368\nactive_file 5242880\ninactive_file 800063488", current - 800063488},
		"no page cache":      {"anon 1073741824\ninactive_file 0", current},
		"more than the use":  {"inactive_file 1073741825", 0},
		"no file":            {"", current},
		"no inactive_file":   {"anon 268435456\nactive_file 5242880", current},
		"malformed value":    {"inactive_file x", current},
		"malformed neighbor": {"inactive_file 800063488\nanon", current},
		"too long":           {"inactive_file 800063488\nx " + strings.Repeat("1", resources.MaxFileBytes), current},
	} {
		t.Run(name, func(t *testing.T) {
			n := newLiveNode()
			n.run("c1", 42, 42)
			n.set("memory.current", strconv.Itoa(current))
			n.set("memory.max", "2147483648")
			n.set("memory.events", "oom_kill 3")
			if c.stat != "" {
				n.set("memory.stat", c.stat)
			}
			n.tick()
			want := fmt.Sprintf("%d of %d", c.want, 2<<30)
			live := n.sample(t)
			if got := fmt.Sprintf("%d of %d", live.MemoryCurrentBytes, live.MemoryMaxBytes); got != want {
				t.Errorf("live stats: memory %s, want %s", got, want)
			}
			servers := n.mo.Report(t.Context(), nil, nil).GetServers()
			if len(servers) != 1 {
				t.Fatalf("report %v", servers)
			}
			s := servers[0]
			if got := fmt.Sprintf("%d of %d", s.GetMemoryCurrentBytes(), s.GetMemoryMaxBytes()); got != want || s.GetOomKills() != 3 {
				t.Errorf("report: memory %s, %d OOM kills, want %s and 3", got, s.GetOomKills(), want)
			}
		})
	}
}

// Without the io controller, or with a file that is not understood, the
// counters are absent in the live stats and in the ResourceReport.
// Task: TASK-0561 AC-01
func TestBlockIOCountersMayBeAbsent(t *testing.T) {
	for name, c := range map[string]struct {
		file string
		want bool
	}{
		"no controller": {"", false},
		"malformed":     {"8:0 rbytes=x", false},
		"too long":      {"8:0 rbytes=1 " + strings.Repeat("x", resources.MaxFileBytes), false},
		"counters":      {"8:0 rbytes=3 wbytes=4 rios=1 wios=1 dbytes=0 dios=0", true},
	} {
		t.Run(name, func(t *testing.T) {
			n := newLiveNode()
			n.run("c1", 42, 42)
			if c.file != "" {
				n.set("io.stat", c.file)
			}
			n.tick()
			if got := n.sample(t); (got.BlockIo != nil) != c.want {
				t.Fatalf("block_io %+v", got.BlockIo)
			}
			r := n.mo.Report(t.Context(), nil, nil)
			if len(r.GetServers()) != 1 {
				t.Fatalf("report %v", r)
			}
			s := r.GetServers()[0]
			if (s.IoReadBytes != nil) != c.want || (s.IoWriteBytes != nil) != c.want || (c.want && (s.GetIoReadBytes() != 3 || s.GetIoWriteBytes() != 4)) {
				t.Fatalf("report %v", s)
			}
		})
	}
}

// A stopped or replaced container is noticed at the next sample; the process
// that got its PID never counts.
// Task: TASK-0561 AC-01
func TestLiveSourceFollowsTheContainer(t *testing.T) {
	n := newLiveNode()
	if _, ok := n.source(t.Context()); ok {
		t.Fatal("a sample without a container")
	}
	n.set("cpu.stat", "usage_usec 9000000")
	n.run("c1", 42, 42)
	if got := n.sample(t); got.NetworkRxBytes != 42 || got.CpuUsagePermille != 0 {
		t.Fatalf("stats %+v", got)
	}
	// The same container starts again; PID 42 is another process now.
	n.now = n.now.Add(time.Second)
	n.run("c1", 43, 43)
	if got := n.sample(t); got.NetworkRxBytes != 43 {
		t.Fatalf("stats of a foreign process %+v", got)
	}
	// Another container: its CPU usage does not count from the old one.
	n.now = n.now.Add(time.Second)
	n.set("cpu.stat", "usage_usec 9500000")
	n.run("c2", 44, 44)
	if got := n.sample(t); got.NetworkRxBytes != 44 || got.CpuUsagePermille != 0 {
		t.Fatalf("stats %+v", got)
	}
	n.container.Running = false
	if _, ok := n.source(t.Context()); ok {
		t.Fatal("a sample of a stopped container")
	}
	n.container = nil
	if _, ok := n.source(t.Context()); ok {
		t.Fatal("a sample of a removed container")
	}
}
