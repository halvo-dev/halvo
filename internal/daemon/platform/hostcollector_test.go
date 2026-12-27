package platform

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/netip"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"testing/synctest"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/link"
	"github.com/halvo/halvo/internal/daemon/platform/config"
	"google.golang.org/protobuf/proto"
)

const (
	purposeRoot    = daemonv1.NodeDiskPurpose_NODE_DISK_PURPOSE_ROOT
	purposeData    = daemonv1.NodeDiskPurpose_NODE_DISK_PURPOSE_DATA
	purposeBackups = daemonv1.NodeDiskPurpose_NODE_DISK_PURPOSE_BACKUPS
	purposeLogs    = daemonv1.NodeDiskPurpose_NODE_DISK_PURPOSE_LOGS
	purposeTemp    = daemonv1.NodeDiskPurpose_NODE_DISK_PURPOSE_TEMP
	purposeDocker  = daemonv1.NodeDiskPurpose_NODE_DISK_PURPOSE_DOCKER
)

// fakeHost is a host with a root, a data and an NFS backup file system.
type fakeHost struct {
	*hostCollector
	logs    *strings.Builder
	signals int
	mounts  string
}

func newFakeHost(t *testing.T) *fakeHost {
	t.Helper()
	t.Setenv("TMPDIR", "/tmp")
	f := &fakeHost{logs: &strings.Builder{}, mounts: `21 1 8:1 / / rw - ext4 /dev/sda1 rw
22 21 8:2 / /srv/data rw - xfs /dev/sdb1 rw
23 21 0:40 / /mnt/nfs\040backups rw - nfs4 nas:/halvo rw
24 21 0:41 / /tmp rw - tmpfs tmpfs rw
`}
	c := config.Config{ServersDir: "/srv/data/servers", BackupsDir: "/var/lib/halvo/backups", InstallLogDir: "/var/lib/halvo/install-logs", LogFile: "/srv/data/log/halvod.log"}
	f.hostCollector = newHostCollector(c, "/var/lib/docker", true, func() { f.signals++ }, slog.New(slog.NewTextHandler(f.logs, nil)))
	f.proc = fstest.MapFS{
		"loadavg": {Data: []byte("0.50 1.25 12.00 1/80 11206\n")},
		"meminfo": {Data: []byte("SwapTotal: 2048 kB\nSwapFree: 512 kB\n")},
	}
	f.mountinfo = func() (io.ReadCloser, error) { return io.NopCloser(strings.NewReader(f.mounts)), nil }
	f.interfaces = func() ([]hostInterface, error) { return nil, nil }
	f.use = func(dir string) (directoryUse, error) {
		switch {
		case strings.HasPrefix(dir, "/srv/data"):
			return directoryUse{dir, 2000, 1500}, nil
		case dir == "/var/lib/halvo/backups": // a symlink to the NFS mount
			return directoryUse{"/mnt/nfs backups/node", 9000, 1}, nil
		case dir == "/" || strings.HasPrefix(dir, "/var"):
			return directoryUse{dir, 1000, 400}, nil
		}
		return directoryUse{"/tmp", 50, 0}, nil
	}
	return f
}

func (f *fakeHost) node(t *testing.T) *daemonv1.NodeResources {
	t.Helper()
	n, migrations := f.nodeResources(func(context.Context) (*daemonv1.NodeResources, []*daemonv1.MigrationStatus) {
		return &daemonv1.NodeResources{MemoryTotalBytes: 7}, []*daemonv1.MigrationStatus{{ServerId: "srv_x"}}
	})(t.Context())
	if n.GetMemoryTotalBytes() != 7 || len(migrations) != 1 {
		t.Fatalf("the other fields of the report are lost: %v, %v", n, migrations)
	}
	return n
}

func (f *fakeHost) runtime(t *testing.T) *daemonv1.NodeRuntimeReport {
	t.Helper()
	r := f.nodeRuntime(func(context.Context) *daemonv1.NodeRuntimeReport {
		return &daemonv1.NodeRuntimeReport{IoWeightSupported: true}
	})(t.Context())
	if !r.GetIoWeightSupported() {
		t.Fatalf("the other fields of the report are lost: %v", r)
	}
	return r
}

// disks renders the disks as "mount total used purposes".
func disks(n *daemonv1.NodeResources) []string {
	var out []string
	for _, d := range n.GetDisks() {
		out = append(out, fmt.Sprint(d.GetMountPoint(), d.GetTotalBytes(), d.GetUsedBytes(), d.GetPurposes()))
	}
	return out
}

func disk(mount string, total, used uint64, purposes ...daemonv1.NodeDiskPurpose) string {
	return fmt.Sprint(mount, total, used, purposes)
}

// Task: TASK-0580 AC-01
func TestHostLoadSwapAndDisks(t *testing.T) {
	f := newFakeHost(t)
	f.refreshDisks(t.Context())
	n := f.node(t)
	if n.LoadAvg1Permille == nil || n.GetLoadAvg1Permille() != 500 || n.GetLoadAvg5Permille() != 1250 || n.GetLoadAvg15Permille() != 12000 {
		t.Errorf("load %v", n)
	}
	if n.SwapTotalBytes == nil || n.GetSwapTotalBytes() != 2048<<10 || n.GetSwapUsedBytes() != 1536<<10 {
		t.Errorf("swap %v", n)
	}
	want := []string{
		disk("/", 1000, 400, purposeRoot, purposeLogs, purposeDocker),
		disk("/mnt/nfs backups", 9000, 1, purposeBackups),
		disk("/srv/data", 2000, 1500, purposeData, purposeLogs),
		disk("/tmp", 50, 0, purposeTemp),
	}
	if got := disks(n); !slices.Equal(got, want) {
		t.Errorf("disks %q, want %q", got, want)
	}
}

// What the daemon cannot read is absent, never zero; a node without swap
// reports 0.
//
// Task: TASK-0580 AC-01
func TestHostFactsNotReadableAreAbsent(t *testing.T) {
	f := newFakeHost(t)
	f.proc = fstest.MapFS{"loadavg": {Data: []byte("garbage")}}
	f.mountinfo = func() (io.ReadCloser, error) { return nil, errors.New("no mount table") }
	f.refreshDisks(t.Context())
	n := f.node(t)
	if n.LoadAvg1Permille != nil || n.LoadAvg5Permille != nil || n.LoadAvg15Permille != nil || n.SwapTotalBytes != nil || n.SwapUsedBytes != nil || n.Disks != nil {
		t.Errorf("unreadable facts are reported: %v", n)
	}
	f.proc = fstest.MapFS{"meminfo": {Data: []byte("SwapTotal: 0 kB\nSwapFree: 0 kB\n")}}
	if n = f.node(t); n.SwapTotalBytes == nil || n.SwapUsedBytes == nil || n.GetSwapTotalBytes() != 0 {
		t.Errorf("a node without swap: %v", n)
	}
	f = newFakeHost(t)
	f.mounts = "21 1 8:1 / / rw - ext4 /dev/sda1 rw\n22 21 8:2 / /srv/" + strings.Repeat("x", 251) + " rw - xfs /dev/sdb1 rw\n23 21 8:3 / /mnt/\\377 rw - xfs /dev/sdc1 rw\n24 21 8:4 / /mnt/a\\012b rw - xfs /dev/sdd1 rw\n"
	f.use = func(dir string) (directoryUse, error) {
		switch dir {
		case "/":
			return directoryUse{"/", 10, 1}, nil
		case "/srv/data/servers":
			return directoryUse{"/srv/" + strings.Repeat("x", 251), 10, 1}, nil
		case "/var/lib/docker":
			return directoryUse{"/mnt/\xff", 10, 1}, nil
		case "/var/lib/halvo/backups":
			return directoryUse{"/mnt/a\nb", 10, 1}, nil
		}
		return directoryUse{}, errors.New("missing")
	}
	f.refreshDisks(t.Context())
	if got, want := disks(f.node(t)), []string{disk("/", 10, 1, purposeRoot)}; !slices.Equal(got, want) {
		t.Errorf("a long, a non-UTF-8, a two-line and a missing directory: %q, want %q", got, want)
	}
}

// A mount that hangs is left out; it stops neither the round nor the
// reports, holds one probe however often it is due, and comes back.
//
// Task: TASK-0580 AC-01
func TestHangingMountDoesNotStopTheReport(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFakeHost(t)
		answers := f.use
		hang := make(chan struct{})
		probes := 0
		f.use = func(dir string) (directoryUse, error) {
			if dir == "/var/lib/halvo/backups" {
				probes++
				<-hang
			}
			return answers(dir)
		}
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan struct{})
		go func() { defer close(done); f.run(ctx) }()
		synctest.Wait()
		// The round still waits: a report is built at once, without disks.
		if n := f.node(t); n.LoadAvg1Permille == nil || len(n.GetDisks()) != 0 {
			t.Errorf("report during the round: %v", n)
		}
		if r := f.runtime(t); r.GetSwapAccounting() != daemonv1.SwapAccounting_SWAP_ACCOUNTING_SUPPORTED {
			t.Errorf("runtime report during the round: %v", r)
		}
		without := []string{
			disk("/", 1000, 400, purposeRoot, purposeLogs, purposeDocker),
			disk("/srv/data", 2000, 1500, purposeData, purposeLogs),
			disk("/tmp", 50, 0, purposeTemp),
		}
		synctest.Sleep(diskProbeWait)
		for round := range 3 {
			if got := disks(f.node(t)); !slices.Equal(got, without) {
				t.Errorf("round %d: %q, want %q", round, got, without)
			}
			synctest.Sleep(link.ReportInterval)
		}
		if warnings := strings.Count(f.logs.String(), "file system does not answer"); probes != 1 || warnings != 1 {
			t.Errorf("%d probes and %d warnings for one hanging mount, want 1 and 1", probes, warnings)
		}
		close(hang)
		synctest.Sleep(link.ReportInterval)
		if got := disks(f.node(t)); len(got) != 4 || probes != 2 {
			t.Errorf("after the mount answers again: %q (%d probes)", got, probes)
		}
		cancel()
		<-done
	})
}

func addrs(list ...string) []netip.Addr {
	var out []netip.Addr
	for _, s := range list {
		out = append(out, netip.MustParseAddr(s))
	}
	return out
}

// Task: TASK-0580 AC-01
func TestInterfaceAddresses(t *testing.T) {
	got := interfaceAddresses([]hostInterface{
		{"lo", addrs("127.0.0.1", "::1", "203.0.113.9")}, // an extra address on lo is the node's own
		{"eth1", addrs("10.0.0.10", "10.0.0.9", "10.0.0.9")},
		{"eth0", addrs("2001:DB8::0:7", "fe80::1%eth0", "fe80::2", "169.254.3.4", "198.51.100.7", "::ffff:192.0.2.1", "224.0.0.1", "0.0.0.0", "::")},
		{"docker0", addrs("172.17.0.1")}, {"docker_gwbridge", addrs("172.18.0.1")}, {"br-0123456789ab", addrs("172.19.0.1")}, {"halvo0", addrs("172.29.0.1")},
		{"br-lan", addrs("192.168.1.2")}, // a bridge of the operator, or a Docker network with a name of its own
		{"", addrs("10.1.0.1")}, {"abcdefghijklmnop", addrs("10.1.0.2")}, {"eth\x1b", addrs("10.1.0.3")}, {"ethü", addrs("10.1.0.4")},
	})
	var lines []string
	for _, a := range got {
		lines = append(lines, a.GetInterface()+" "+a.GetAddress())
	}
	want := []string{"br-lan 192.168.1.2", "eth0 192.0.2.1", "eth0 198.51.100.7", "eth0 2001:db8::7", "eth1 10.0.0.9", "eth1 10.0.0.10", "lo 203.0.113.9"}
	if !slices.Equal(lines, want) {
		t.Errorf("addresses %q, want %q", lines, want)
	}
	many := hostInterface{name: "eth0"}
	for i := range 100 {
		many.addrs = append(many.addrs, netip.AddrFrom4([4]byte{10, 0, 0, byte(i)}))
	}
	if got := interfaceAddresses([]hostInterface{many}); len(got) != 64 || got[63].GetAddress() != "10.0.0.63" {
		t.Errorf("%d addresses, want the first 64", len(got))
	}
}

// The addresses and the swap accounting are "not reported" until the first
// listing worked, never an empty list; only a change queues a new report, and
// a failed listing keeps the last addresses.
//
// Task: TASK-0580 AC-01
func TestInterfaceChangesAreReported(t *testing.T) {
	f := newFakeHost(t)
	list := []hostInterface{{"eth0", addrs("198.51.100.7")}}
	failure := errors.New("netlink")
	f.interfaces = func() ([]hostInterface, error) { return list, failure }
	notReported := func(when string) {
		t.Helper()
		if r := f.runtime(t); !proto.Equal(r, &daemonv1.NodeRuntimeReport{IoWeightSupported: true}) || f.signals != 0 {
			t.Fatalf("%s: %v with %d signals", when, r, f.signals)
		}
	}
	notReported("before the first round")
	f.refreshInterfaces()
	notReported("the first listing failed")
	failure = nil
	expect := func(when string, signals int, addresses ...string) {
		t.Helper()
		f.refreshInterfaces()
		want := &daemonv1.NodeRuntimeReport{IoWeightSupported: true, SwapAccounting: daemonv1.SwapAccounting_SWAP_ACCOUNTING_SUPPORTED}
		for _, a := range addresses {
			want.InterfaceAddresses = append(want.InterfaceAddresses, &daemonv1.InterfaceAddress{Interface: "eth0", Address: a})
		}
		if r := f.runtime(t); !proto.Equal(r, want) || f.signals != signals {
			t.Errorf("%s: %v with %d signals, want %v with %d", when, r, f.signals, want, signals)
		}
	}
	expect("first listing", 1, "198.51.100.7")
	expect("unchanged", 1, "198.51.100.7")
	list = []hostInterface{{"eth0", addrs("198.51.100.8")}}
	expect("changed", 2, "198.51.100.8")
	failure = errors.New("netlink")
	expect("failed", 2, "198.51.100.8")
	list, failure = nil, nil
	expect("no address left", 3)
	c := newHostCollector(config.Config{}, "", false, func() {}, slog.New(slog.DiscardHandler))
	if c.swapAccounting != daemonv1.SwapAccounting_SWAP_ACCOUNTING_UNSUPPORTED {
		t.Errorf("a Docker without swap accounting is %v", c.swapAccounting)
	}
}

// The listing of this host works on every system the daemon is built for.
//
// Task: TASK-0580 AC-01
func TestHostInterfaces(t *testing.T) {
	list, err := hostInterfaces()
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(list, func(i hostInterface) bool {
		return slices.ContainsFunc(i.addrs, func(a netip.Addr) bool { return a.Unmap().IsLoopback() })
	}) {
		t.Fatalf("no loopback address in %v", list)
	}
}

// Task: TASK-0580 AC-01
func TestBlockUse(t *testing.T) {
	for _, tc := range []struct {
		blocks, free, size, total, used uint64
		ok                              bool
	}{
		{1000, 400, 4096, 4096000, 2457600, true},
		{10, 0, 512, 5120, 5120, true},
		{0, 0, 4096, 0, 0, false},
		{10, 5, 0, 0, 0, false},
		{10, 11, 4096, 0, 0, false},
		{1 << 60, 0, 4096, 0, 0, false},
		{1 << 52, 0, 4096, 0, 0, false},
	} {
		if total, used, ok := blockUse(tc.blocks, tc.free, tc.size); total != tc.total || used != tc.used || ok != tc.ok {
			t.Errorf("%+v = %d, %d, %t", tc, total, used, ok)
		}
	}
}
