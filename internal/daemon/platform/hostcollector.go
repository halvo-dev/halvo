package platform

import (
	"cmp"
	"context"
	"fmt"
	"io"
	iofs "io/fs"
	"log/slog"
	"math/bits"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"
	"unicode/utf8"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/link"
	"github.com/halvo/halvo/internal/daemon/network"
	"github.com/halvo/halvo/internal/daemon/platform/config"
	"github.com/halvo/halvo/internal/daemon/resources"
	"google.golang.org/protobuf/proto"
)

// Bounds of the host facts (node_link.proto, S-07).
const (
	maxInterfaceAddresses = 64
	maxInterfaceName      = 15
	maxMountPoint         = 255
	// diskProbeWait is how long one round waits for the file systems. One
	// that does not answer in time (a dead NFS server) is left out.
	diskProbeWait = 2 * time.Second
)

// hostCollector collects the host facts of NodeLink v1.13 (TASK-0580): the
// addresses of the node's interfaces, the swap accounting of Docker, the
// load, the swap and the use of the mounts that hold a directory of Halvo.
// run asks the interfaces and the file systems in its own goroutine; the
// reports only read what it found, because the link builds them between two
// heartbeats.
type hostCollector struct {
	swapAccounting daemonv1.SwapAccounting
	directories    []*hostDirectory
	logger         *slog.Logger
	// changed queues a new NodeRuntimeReport.
	changed func()

	// What the collector reads; tests replace it.
	proc       iofs.FS
	mountinfo  func() (io.ReadCloser, error)
	use        func(dir string) (directoryUse, error)
	interfaces func() ([]hostInterface, error)

	mu        sync.Mutex
	collected bool // the interfaces were listed at least once
	addresses []*daemonv1.InterfaceAddress
	disks     []*daemonv1.NodeDisk
}

// hostDirectory is a directory of Halvo and what it is for.
type hostDirectory struct {
	purpose daemonv1.NodeDiskPurpose
	path    string
	// asking is set while a probe of the directory has not returned. A file
	// system that hangs holds one goroutine per directory, not one per round.
	asking atomic.Bool
}

// directoryUse is the file system below a directory: the directory without
// symlinks, and the size and the blocks in use as df shows them.
type directoryUse struct {
	path        string
	total, used uint64
}

// hostInterface is a network interface with its addresses.
type hostInterface struct {
	name  string
	addrs []netip.Addr
}

func newHostCollector(c config.Config, dockerRoot string, swapAccounting bool, changed func(), logger *slog.Logger) *hostCollector {
	h := &hostCollector{
		swapAccounting: daemonv1.SwapAccounting_SWAP_ACCOUNTING_UNSUPPORTED, directories: hostDirectories(c, dockerRoot), logger: logger, changed: changed,
		proc: os.DirFS("/proc"), mountinfo: hostMountinfo, use: useOf, interfaces: hostInterfaces,
	}
	if swapAccounting {
		h.swapAccounting = daemonv1.SwapAccounting_SWAP_ACCOUNTING_SUPPORTED
	}
	return h
}

// fromContainer makes the collector report the disks of the host from the Docker
// image (SPEC-0017 D14): with the mount table and the root directory of Docker's
// process. The binds of the container are no mount points of the node. Without
// that process, after a restart of Docker, no disk is reported.
func (h *hostCollector) fromContainer(dockerPID int) {
	h.mountinfo = func() (io.ReadCloser, error) { return os.Open(fmt.Sprintf("/proc/%d/mountinfo", dockerPID)) }
	h.use = useOnHost(hostRoot(true, dockerPID))
}

// hostDirectories lists the directories whose mounts are reported. There is
// no directory for archives: the daemon streams them.
func hostDirectories(c config.Config, dockerRoot string) []*hostDirectory {
	dirs := []*hostDirectory{
		{purpose: daemonv1.NodeDiskPurpose_NODE_DISK_PURPOSE_ROOT, path: "/"},
		{purpose: daemonv1.NodeDiskPurpose_NODE_DISK_PURPOSE_DATA, path: c.ServersDir},
		{purpose: daemonv1.NodeDiskPurpose_NODE_DISK_PURPOSE_BACKUPS, path: c.BackupsDir},
		{purpose: daemonv1.NodeDiskPurpose_NODE_DISK_PURPOSE_LOGS, path: c.InstallLogDir},
	}
	if c.LogFile != "" {
		dirs = append(dirs, &hostDirectory{purpose: daemonv1.NodeDiskPurpose_NODE_DISK_PURPOSE_LOGS, path: filepath.Dir(c.LogFile)})
	}
	return append(dirs,
		&hostDirectory{purpose: daemonv1.NodeDiskPurpose_NODE_DISK_PURPOSE_TEMP, path: os.TempDir()},
		&hostDirectory{purpose: daemonv1.NodeDiskPurpose_NODE_DISK_PURPOSE_DOCKER, path: dockerRoot},
	)
}

// run collects once at the start and then once per report interval.
func (h *hostCollector) run(ctx context.Context) {
	ticker := time.NewTicker(link.ReportInterval)
	defer ticker.Stop()
	for {
		h.refreshInterfaces()
		h.refreshDisks(ctx)
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// nodeRuntime adds the interface addresses and the swap accounting to the
// reports of next. Until the interfaces were listed once neither is set: the
// panel then shows "not reported" instead of a node without addresses.
func (h *hostCollector) nodeRuntime(next func(context.Context) *daemonv1.NodeRuntimeReport) func(context.Context) *daemonv1.NodeRuntimeReport {
	return func(ctx context.Context) *daemonv1.NodeRuntimeReport {
		r := next(ctx)
		h.mu.Lock()
		defer h.mu.Unlock()
		if r != nil && h.collected {
			r.SwapAccounting, r.InterfaceAddresses = h.swapAccounting, slices.Clone(h.addresses)
		}
		return r
	}
}

// nodeResources adds the load, the swap and the disks to the node part of
// next. What cannot be read stays absent.
func (h *hostCollector) nodeResources(next func(context.Context) (*daemonv1.NodeResources, []*daemonv1.MigrationStatus)) func(context.Context) (*daemonv1.NodeResources, []*daemonv1.MigrationStatus) {
	return func(ctx context.Context) (*daemonv1.NodeResources, []*daemonv1.MigrationStatus) {
		n, migrations := next(ctx)
		if n == nil {
			return n, migrations
		}
		if b, err := resources.ReadBounded(h.proc, "loadavg"); err == nil {
			if load, err := resources.ParseLoadavg(b); err == nil {
				n.LoadAvg1Permille, n.LoadAvg5Permille, n.LoadAvg15Permille = &load[0], &load[1], &load[2]
			}
		}
		if b, err := resources.ReadBounded(h.proc, "meminfo"); err == nil {
			if total, used, err := resources.ParseSwap(b); err == nil {
				n.SwapTotalBytes, n.SwapUsedBytes = &total, &used
			}
		}
		h.mu.Lock()
		defer h.mu.Unlock()
		n.Disks = slices.Clone(h.disks)
		return n, migrations
	}
}

// refreshInterfaces lists the addresses; the first list and a changed one are
// a new NodeRuntimeReport. A failed listing keeps the last list, or that
// there is none yet.
func (h *hostCollector) refreshInterfaces() {
	list, err := h.interfaces()
	if err != nil {
		h.logger.Warn("addresses of the network interfaces not listed", "error", err.Error())
		return
	}
	addresses := interfaceAddresses(list)
	h.mu.Lock()
	changed := !h.collected || !slices.EqualFunc(addresses, h.addresses, func(a, b *daemonv1.InterfaceAddress) bool { return proto.Equal(a, b) })
	h.collected, h.addresses = true, addresses
	h.mu.Unlock()
	if changed {
		h.changed()
	}
}

// dockerBridge matches the bridge Docker creates for a network without an
// interface name of its own.
var dockerBridge = regexp.MustCompile(`^br-[0-9a-f]{12}$`)

// interfaceAddresses are the addresses the node reports: sorted by interface
// and address, without loopback, link-local and multicast addresses and
// without the bridges of Halvo and of Docker under the names Docker gives
// them. A Docker network with an interface name of its own
// (com.docker.network.bridge.name) looks like a bridge of the operator and
// is reported: only Docker knows the difference, and the daemon does not ask
// it for every network. The list only suggests addresses for allocations.
func interfaceAddresses(list []hostInterface) []*daemonv1.InterfaceAddress {
	type entry struct {
		name string
		addr netip.Addr
	}
	var found []entry
	for _, i := range list {
		if !reportedInterface(i.name) {
			continue
		}
		for _, a := range i.addrs {
			a = a.Unmap()
			if !a.IsValid() || a.Zone() != "" || a.IsUnspecified() || a.IsLoopback() || a.IsLinkLocalUnicast() || a.IsMulticast() {
				continue
			}
			found = append(found, entry{i.name, a})
		}
	}
	slices.SortFunc(found, func(a, b entry) int {
		return cmp.Or(cmp.Compare(a.name, b.name), a.addr.Compare(b.addr))
	})
	found = slices.Compact(found)
	found = found[:min(len(found), maxInterfaceAddresses)]
	out := make([]*daemonv1.InterfaceAddress, 0, len(found))
	for _, e := range found {
		out = append(out, &daemonv1.InterfaceAddress{Interface: e.name, Address: e.addr.String()})
	}
	return out
}

func reportedInterface(name string) bool {
	if name == "" || len(name) > maxInterfaceName || name == "docker0" || name == "docker_gwbridge" || name == network.BridgeName || dockerBridge.MatchString(name) {
		return false
	}
	for i := range len(name) {
		if name[i] <= ' ' || name[i] > '~' {
			return false
		}
	}
	return true
}

// hostInterfaces lists the interfaces of this host.
func hostInterfaces() ([]hostInterface, error) {
	list, err := net.Interfaces()
	if err != nil {
		return nil, err
	}
	out := make([]hostInterface, 0, len(list))
	for _, i := range list {
		addrs, err := i.Addrs()
		if err != nil {
			return nil, err
		}
		found := hostInterface{name: i.Name}
		for _, a := range addrs {
			if ip, ok := a.(*net.IPNet); ok {
				if addr, ok := netip.AddrFromSlice(ip.IP); ok {
					found.addrs = append(found.addrs, addr)
				}
			}
		}
		out = append(out, found)
	}
	return out, nil
}

// refreshDisks asks the file system of every directory, all at the same
// time, and keeps those that answered within diskProbeWait.
func (h *hostCollector) refreshDisks(ctx context.Context) {
	type answer struct {
		dir *hostDirectory
		use directoryUse
		err error
	}
	answers := make(chan answer, len(h.directories))
	var asked []*hostDirectory
	for _, d := range h.directories {
		if !d.asking.CompareAndSwap(false, true) {
			continue // still hangs since an earlier round
		}
		asked = append(asked, d)
		go func() {
			use, err := h.use(d.path)
			d.asking.Store(false)
			answers <- answer{d, use, err}
		}()
	}
	deadline := time.NewTimer(diskProbeWait)
	defer deadline.Stop()
	found := map[*hostDirectory]directoryUse{}
	for late := false; len(asked) > 0 && !late; {
		select {
		case a := <-answers:
			asked = slices.DeleteFunc(asked, func(d *hostDirectory) bool { return d == a.dir })
			if a.err == nil {
				found[a.dir] = a.use
			}
		case <-deadline.C:
			late = true
		case <-ctx.Done():
			return
		}
	}
	for _, d := range asked {
		h.logger.Warn("file system does not answer; its disk usage is not reported", "directory", d.path)
	}
	disks := h.nodeDisks(found)
	h.mu.Lock()
	h.disks = disks
	h.mu.Unlock()
}

// nodeDisks groups the directories by the mount that holds them.
func (h *hostCollector) nodeDisks(found map[*hostDirectory]directoryUse) []*daemonv1.NodeDisk {
	f, err := h.mountinfo()
	if err != nil {
		return nil
	}
	defer func() { _ = f.Close() }()
	mounts, err := resources.ParseMountinfo(f)
	if err != nil {
		return nil
	}
	var out []*daemonv1.NodeDisk
	for _, d := range h.directories {
		use, ok := found[d]
		if !ok {
			continue
		}
		m, ok := resources.MountOf(mounts, use.path)
		if !ok || !reportedMount(m.MountPoint) {
			continue
		}
		i := slices.IndexFunc(out, func(n *daemonv1.NodeDisk) bool { return n.GetMountPoint() == m.MountPoint })
		if i < 0 {
			i = len(out)
			out = append(out, &daemonv1.NodeDisk{MountPoint: m.MountPoint, TotalBytes: use.total, UsedBytes: use.used})
		}
		if !slices.Contains(out[i].Purposes, d.purpose) {
			out[i].Purposes = append(out[i].Purposes, d.purpose)
		}
	}
	slices.SortFunc(out, func(a, b *daemonv1.NodeDisk) int { return cmp.Compare(a.GetMountPoint(), b.GetMountPoint()) })
	return out
}

// reportedMount leaves out a mount point that is too long for the report or
// is no plain text; the panel would refuse the whole report for it.
func reportedMount(path string) bool {
	return len(path) <= maxMountPoint && utf8.ValidString(path) && strings.IndexFunc(path, unicode.IsControl) < 0
}

// blockUse turns the block counts of a file system into bytes. It refuses a
// file system without blocks (df hides those too) and counts that contradict
// each other or do not fit an int64.
func blockUse(blocks, free, size uint64) (total, used uint64, ok bool) {
	hi, total := bits.Mul64(blocks, size)
	if hi != 0 || total == 0 || total > 1<<62 || free > blocks {
		return 0, 0, false
	}
	return total, total - free*size, true
}
