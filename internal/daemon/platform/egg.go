package platform

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"

	"github.com/halvo/halvo/internal/shared/atomicfile"

	"github.com/halvo/halvo/internal/daemon/datadir"
	"github.com/halvo/halvo/internal/daemon/fs"
	"github.com/halvo/halvo/internal/daemon/idmap"
	"github.com/halvo/halvo/internal/daemon/layout"
	"github.com/halvo/halvo/internal/daemon/network"
	"github.com/halvo/halvo/internal/daemon/runtime"
)

// device is the filesystem identity of a path.
func device(path string) (uint64, bool) {
	var st syscall.Stat_t
	if syscall.Stat(path, &st) != nil {
		return 0, false
	}
	return uint64(st.Dev), true //nolint:gosec,unconvert,nolintlint // Dev is int32 on darwin, uint64 on linux
}

// diskAdmissions hands out one Admission per filesystem (by device), so
// every reservation on one filesystem is summed in one budget, all under the
// daemon-wide lock (review S2).
type diskAdmissions struct {
	base    *runtime.Admission
	reserve uint64
	mu      sync.Mutex
	byDev   map[uint64]*runtime.Admission
	// ledger puts every further filesystem's admission on the shared
	// fs.Ledger (SPEC-0003 S1); nil keeps free-space admissions (tests).
	ledger *fs.Ledger
}

func newDiskAdmissions(base *runtime.Admission, basePath string, reserve uint64) *diskAdmissions {
	d := &diskAdmissions{base: base, reserve: reserve, byDev: map[uint64]*runtime.Admission{}}
	if dev, ok := device(basePath); ok {
		d.byDev[dev] = base
	}
	return d
}

// For returns the Admission of path's filesystem. A path whose device
// cannot be read gets its own Admission (it is probed when it reserves).
func (d *diskAdmissions) For(path string) *runtime.Admission {
	dev, ok := device(path)
	d.mu.Lock()
	defer d.mu.Unlock()
	if ok {
		if a := d.byDev[dev]; a != nil {
			return a
		}
	}
	var a *runtime.Admission
	if d.ledger != nil {
		a = runtime.NewLedgerAdmission(d.base.Lock(), d.ledger, path, d.reserve, 0)
	} else {
		a = runtime.NewSharedAdmission(d.base.Lock(), func(context.Context) (uint64, error) { return FreeSpace(path) }, d.reserve, 0)
	}
	if ok {
		d.byDev[dev] = a
	}
	return a
}

// panelEndpoint returns the panel's host and port from its authority.
func panelEndpoint(authority string) (string, uint16, error) {
	u, err := url.Parse(authority)
	if err != nil || u.Hostname() == "" {
		return "", 0, errors.New("halvod: invalid panel authority")
	}
	port := u.Port()
	if port == "" {
		port = "443"
		if u.Scheme == "http" {
			port = "80"
		}
	}
	p, err := strconv.ParseUint(port, 10, 16)
	if err != nil || p == 0 {
		return "", 0, errors.New("halvod: invalid panel port")
	}
	return u.Hostname(), uint16(p), nil
}

// resolvePanel resolves the panel host (re-resolved hourly by the guard).
func resolvePanel(host string) func(context.Context) ([]netip.Addr, error) {
	return func(ctx context.Context) ([]netip.Addr, error) {
		if a, err := netip.ParseAddr(host); err == nil {
			return []netip.Addr{a.Unmap()}, nil
		}
		addrs, err := net.DefaultResolver.LookupNetIP(ctx, "ip", host)
		if err != nil {
			return nil, err
		}
		for i := range addrs {
			addrs[i] = addrs[i].Unmap()
		}
		return addrs, nil
	}
}

// stateFile is a small file of the last run in the state directory.
func stateFile(stateDir, name string) string { return filepath.Join(stateDir, name) }

// readFirewallState is the canonical table of the last verified run, so a
// deviation made while the daemon was down is found at the next start.
func readFirewallState(stateDir string) string { return readStateFile(stateDir, "firewall.state") }

func readStateFile(stateDir, name string) string {
	b, err := os.ReadFile(stateFile(stateDir, name))
	if err != nil || len(b) > 1<<20 {
		return ""
	}
	return string(b)
}

func persistFirewallState(stateDir, state string) error {
	if state == "" {
		return nil
	}
	return persistStateFile(stateDir, "firewall.state", state)
}

func persistStateFile(stateDir, name, state string) error {
	return atomicfile.WriteFile(stateFile(stateDir, name), []byte(state), atomicfile.Options{Perm: 0o600})
}

// eggRoots opens a server's data directory through fs for SPEC-0002's
// config patching with every root option of SPEC-0003: the D50 layout
// (applied first; config patching runs while no container uses the data
// directory), the shared ledger, the recovery area with the durable manifest
// (D44), and the root identity's live quota policy and repair gate
// (SPEC-0004 D56, D76).
func eggRoots(layouts *layout.Manager, dirs *datadir.Manager, owner idmap.IDs, ledger *fs.Ledger, manifest fs.TempManifest, reserve int64) func(context.Context, string, int64) (*fs.Root, error) {
	return func(ctx context.Context, id string, limit int64) (*fs.Root, error) {
		if err := layouts.Ensure(ctx, id); err != nil {
			return nil, runtime.Failure("storage_failed")
		}
		identity := dirs.Identity(id, limit)
		return fs.New(ctx, layouts.DataPath(id), fs.Config{Policy: identity.Policy, Gate: identity.Gate, HostReserveBytes: reserve, Options: fs.Options{Owner: fs.Owner{UID: owner.UID, GID: owner.GID}},
			Ledger: ledger, RecoveryDir: layouts.RecoveryPath(id), TempManifest: manifest, RootID: id})
	}
}

// guardConfig is the network configuration from daemon flags only.
func guardConfig(ipv4, ipv6 netip.Prefix, port uint16) network.Config {
	return network.Config{Bridge: network.BridgeName, IPv4: ipv4, IPv6: ipv6, SettingIPv4: settingIPv4, SettingIPv6: settingIPv6, PanelPort: port}
}

// panelState persists the last known-good panel addresses, so a failing
// resolver at the next start keeps the panel rules (review S1).
func panelState(stateDir string) string { return filepath.Join(stateDir, "panel-addrs") }

func readPanelAddrs(stateDir string) []netip.Addr {
	b, err := os.ReadFile(panelState(stateDir))
	if err != nil || len(b) > 64<<10 {
		return nil
	}
	var out []netip.Addr
	for _, line := range strings.Split(string(b), "\n") {
		if a, err := netip.ParseAddr(strings.TrimSpace(line)); err == nil {
			out = append(out, a.Unmap())
		}
	}
	return out
}

func writePanelAddrs(stateDir string, addrs []netip.Addr) {
	var b strings.Builder
	for _, a := range addrs {
		b.WriteString(a.String() + "\n")
	}
	// GA-11 (TASK-0231): through atomicfile, so the file is synced before
	// the rename and the rename survives a power loss.
	_ = atomicfile.WriteFile(panelState(stateDir), []byte(b.String()), atomicfile.Options{Perm: 0o600})
}

// containerRuntime is the part of the runtime the D50 migration check needs.
type containerRuntime interface {
	Find(context.Context, string) (*runtime.Container, error)
	ListTasks(context.Context) ([]runtime.TaskState, error)
}

// containersOf reports whether any container of a server exists: its server
// container (running or not) or an installer or fixup task container
// (label halvo.server_id). Any of them may have the volume root mounted, so
// the D50 migration waits (review S2).
func containersOf(rt containerRuntime) func(context.Context, string) (bool, error) {
	return func(ctx context.Context, id string) (bool, error) {
		found, err := rt.Find(ctx, id)
		if err != nil {
			return false, err
		}
		if found != nil {
			return true, nil
		}
		tasks, err := rt.ListTasks(ctx)
		if err != nil {
			return false, err
		}
		for _, task := range tasks {
			if task.Labels["halvo.server_id"] == id {
				return true, nil
			}
		}
		return false, nil
	}
}
