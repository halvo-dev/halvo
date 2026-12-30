// Package hostnet guards the servers in network mode HOST (SPEC-0017 D3). Such
// a server has no network namespace of its own: only the nftables table
// `inet halvo_host_<server>` keeps it from the ports of the daemon, the panel
// and the other services of the node, from the metadata addresses and from
// other servers (S-15). The table matches the systemd slice of the server. It
// is loaded and read back before the container exists, checked every 10 s, and
// a deviation stops the server. The table `inet halvo_host` is there for all of
// them, before the first one and after the last: it drops what belongs to a slice
// that has no guard.
package hostnet

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/halvo/halvo/internal/daemon/accounts"
	"github.com/halvo/halvo/internal/daemon/network"
	"github.com/halvo/halvo/internal/daemon/runtime"
	"github.com/halvo/halvo/internal/shared/atomicfile"
	"github.com/halvo/halvo/internal/shared/ids"
)

// Code is a catalog error of contracts/errors.yaml.
type Code string

func (c Code) Error() string { return string(c) }
func (c Code) Code() string  { return string(c) }

const (
	// ErrUnavailable refuses the mode: the node does not allow it or cannot
	// guard it.
	ErrUnavailable Code = "network_mode_unavailable"
	// ErrGuardFailed: the guard could not be loaded or verified.
	ErrGuardFailed Code = "network_guard_failed"
)

const (
	// CheckInterval is the verification cadence, as on the bridge.
	CheckInterval = 10 * time.Second
	// opTimeout bounds one call of nft or systemd, and reading the node.
	opTimeout = 10 * time.Second
	// checkBudget bounds the checks of one tick. A server that is not verified by
	// then is stopped like one whose guard deviates.
	checkBudget = 20 * time.Second
	// maxTuples and maxElements bound the rules (S-07): the allocations as
	// addresses of the node, and what is left of them as elements of nft sets.
	maxTuples   = 1 << 16
	maxElements = 4096
	// maxInputFailures checks in a row without the node's addresses or
	// allocations quarantine every server.
	maxInputFailures = 3
	StateFile        = "host-network.json"
	maxState         = 4 << 20
)

// Cgroup identifies a cgroup, also after another one got its name.
type Cgroup struct {
	Dev uint64 `json:"dev"`
	Ino uint64 `json:"ino"`
}

// Host is what the guard needs from systemd and the kernel.
type Host interface {
	// StartSlice creates the slice, StopSlice removes it; both are idempotent.
	StartSlice(ctx context.Context, name string) error
	StopSlice(ctx context.Context, name string) error
	// Cgroup returns the cgroup at a path below the root and whether it holds
	// a process.
	Cgroup(path string) (id Cgroup, populated bool, err error)
	// CgroupOf is the path of the process's cgroup.
	CgroupOf(pid int) (string, error)
	// Bindable tries TCP and UDP on the address and gives it back at once.
	Bindable(ap netip.AddrPort) error
	// Idle reports that no cgroup is left below the one at a path, not even a
	// removed one that a socket still belongs to.
	Idle(path string) (bool, error)
}

// NFT is the nft of the host.
type NFT interface {
	Apply(ctx context.Context, script string) error
	List(ctx context.Context, family, table string) ([]byte, error)
}

// Manager owns the guards of the node. Without Allowed (--allow-host-network)
// it refuses every start.
type Manager struct {
	Allowed bool
	// CgroupDriver is Docker's; only "systemd" puts a container into a slice.
	CgroupDriver string
	Host         Host
	NFT          NFT
	// HostAddrs lists every address of the node.
	HostAddrs func() ([]netip.Addr, error)
	// Panel returns the panel's addresses and port, Access the applied
	// container_access tuples (both from the guard of the bridge).
	Panel  func() ([]netip.Addr, uint16)
	Access func() []netip.AddrPort
	// Allocations are those of all servers of the node; Protected names the
	// tuples that no allocation opens.
	Allocations func(context.Context) ([]netip.AddrPort, error)
	Protected   func(context.Context) (func(netip.AddrPort) bool, error)
	// Networks are the subnets of Docker's bridge networks.
	Networks func(context.Context) ([]netip.Prefix, error)
	// Resolvers are the DNS servers of the containers.
	Resolvers func(context.Context) ([]netip.Addr, error)
	// UID and GID are the host IDs of the container user.
	UID, GID uint32
	StateDir string
	// Quarantine stops one server with network_guard_failed. cutOff is false when
	// the server could not be cut off from the network: then it must be killed at
	// once. It must not block. Set it before Start or with SetQuarantine.
	Quarantine func(serverID string, cutOff bool)
	Logger     *slog.Logger

	mu       sync.Mutex
	started  bool
	node     *nodeGuard
	guards   map[string]*guard
	previous map[string]record
	// pending holds the quarantines raised before Quarantine was set, with cutOff.
	pending       map[string]bool
	networks      []netip.Prefix // the last answer of Docker
	known         bool
	inputFailures int
	overLimit     bool
}

// guard is the verified table of one server.
type guard struct {
	serverID string
	cgroup   Cgroup
	own      []netip.AddrPort
	script   string
	expected string // the hash of its listing
	failed   bool
	leaving  string // released, but this is not gone yet
}

// record is what the next daemon needs to trust a table: its hash, and the
// cgroup that it matches. Without a hash it only names what has to be removed.
type record struct {
	Cgroup Cgroup `json:"cgroup"`
	Guard  string `json:"guard,omitempty"`
}

// state is the content of StateFile.
type state struct {
	Node    *record           `json:"node,omitempty"`
	Servers map[string]record `json:"servers,omitempty"`
}

// facts are the inputs that all guards share.
type facts struct {
	allocations, access []netip.AddrPort
	panel               []netip.Addr
	panelPort           uint16
	networks            []netip.Prefix
}

func (m *Manager) logger() *slog.Logger {
	if m.Logger == nil {
		return slog.Default()
	}
	return m.Logger
}

// Available reports whether the node offers the mode now: the operator allowed
// it, Docker can put a container into a slice, and the panel is not reached
// through an address of this node.
func (m *Manager) Available() error {
	if m == nil || !m.Allowed {
		return ErrUnavailable
	}
	if m.CgroupDriver != "systemd" {
		return fmt.Errorf("%w: Docker does not use the systemd cgroup driver", ErrUnavailable)
	}
	local, err := m.panelIsLocal()
	if err != nil {
		return err
	}
	if local {
		return fmt.Errorf("%w: the panel is reached through an address of this node", ErrUnavailable)
	}
	return nil
}

func (m *Manager) panelIsLocal() (bool, error) {
	if m.Panel == nil || m.HostAddrs == nil {
		return false, ErrUnavailable
	}
	panel, _ := m.Panel()
	if len(panel) == 0 {
		return false, fmt.Errorf("%w: the addresses of the panel are not known", ErrUnavailable)
	}
	host, err := m.HostAddrs()
	if err != nil {
		return false, fmt.Errorf("%w: addresses of the node: %w", ErrUnavailable, err)
	}
	return slices.ContainsFunc(panel, func(a netip.Addr) bool {
		a = a.Unmap()
		return a.IsLoopback() || a.IsUnspecified() || slices.ContainsFunc(host, func(h netip.Addr) bool { return h.Unmap() == a })
	}), nil
}

// facts reads what the guards depend on. Docker's networks may be missing for a
// while: then the last answer counts.
func (m *Manager) facts(ctx context.Context) (facts, error) {
	host, err := m.HostAddrs()
	if err != nil {
		return facts{}, fmt.Errorf("addresses of the node: %w", err)
	}
	protected, err := m.Protected(ctx)
	if err != nil {
		return facts{}, fmt.Errorf("protected ports: %w", err)
	}
	allocations, err := m.Allocations(ctx)
	if err != nil {
		return facts{}, fmt.Errorf("allocations: %w", err)
	}
	networks, err := m.Networks(ctx)
	switch {
	case err == nil:
		m.networks, m.known = networks, true
	case !m.known:
		return facts{}, fmt.Errorf("networks of Docker: %w", err)
	default:
		m.logger().Warn("Docker does not list its networks; the host network guards keep the last known ones", "error", err.Error())
	}
	f := facts{networks: m.networks, access: Expand(m.Access(), host, protected)}
	size := 0
	if len(allocations)*max(len(host), 1) <= maxTuples {
		f.allocations = Expand(allocations, host, protected)
		for _, g := range byAddress(f.allocations) {
			size += g.size
		}
	} else {
		size = maxElements + 1
	}
	if over := size > maxElements; over || m.overLimit {
		if over != m.overLimit {
			m.logger().Warn("host network guards: the limit for the allocations of the node", "exceeded", over, "limit", maxElements)
		}
		if m.overLimit = over; over {
			f.allocations = nil // the servers do not reach each other by the address of the node
		}
	}
	f.panel, f.panelPort = m.Panel()
	return f, nil
}

func (f facts) rules(serverID string, own []netip.AddrPort) Rules {
	return Rules{ServerID: serverID, Own: own, Allocations: f.allocations, Access: f.access, Panel: f.panel, PanelPort: f.panelPort, Networks: f.networks}
}

// apply, list, startSlice and stopSlice are bounded: a call that hangs must not
// keep the lock.
func (m *Manager) apply(ctx context.Context, script string) error {
	ctx, cancel := context.WithTimeout(ctx, opTimeout)
	defer cancel()
	return m.NFT.Apply(ctx, script)
}

func (m *Manager) list(ctx context.Context, table string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, opTimeout)
	defer cancel()
	listing, err := m.NFT.List(ctx, tableFamily, table)
	if err != nil {
		return "", err
	}
	return network.Canonical(listing)
}

func (m *Manager) startSlice(ctx context.Context, name string) error {
	ctx, cancel := context.WithTimeout(ctx, opTimeout)
	defer cancel()
	return m.Host.StartSlice(ctx, name)
}

func (m *Manager) stopSlice(ctx context.Context, name string) error {
	ctx, cancel := context.WithTimeout(ctx, opTimeout)
	defer cancel()
	return m.Host.StopSlice(ctx, name)
}

func failed(what string, err error) error {
	if err == nil {
		return fmt.Errorf("%w: %s", ErrGuardFailed, what)
	}
	return fmt.Errorf("%w: %s: %w", ErrGuardFailed, what, err)
}

func tuples(ports []runtime.PortBinding) []netip.AddrPort {
	out := make([]netip.AddrPort, 0, len(ports))
	for _, p := range ports {
		out = append(out, netip.AddrPortFrom(p.HostIP, p.HostPort))
	}
	return sorted(out, netip.AddrPort.Compare)
}

// Prepare loads and verifies the guard of a server that is about to start with
// ports, and returns what its container needs. Its slice is empty then: no
// process of the server exists before Prepare has returned.
func (m *Manager) Prepare(ctx context.Context, serverID string, ports []runtime.PortBinding) (*runtime.HostNetwork, error) {
	if !ids.Valid(ids.Server, serverID) {
		return nil, ErrGuardFailed
	}
	if err := m.Available(); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, 3*opTimeout)
	defer cancel()
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.started {
		return nil, failed("the manager has not started", nil)
	}
	f, err := m.facts(ctx)
	if err != nil {
		return nil, failed("reading the node", err)
	}
	launch, err := m.filesLocked(ctx, f)
	if err != nil {
		return nil, err
	}
	launch.Slice = runtime.HostSlice(serverID)
	own := tuples(ports)
	for _, ap := range own {
		if err = m.Host.Bindable(ap); err != nil {
			return nil, err
		}
	}
	if !m.releaseLocked(ctx, serverID) {
		return nil, failed("the last guard of the server is not removed yet", nil)
	}
	if err = m.ensureNodeLocked(ctx); err != nil {
		return nil, err
	}
	// It is on record before there is anything to remove.
	g := &guard{serverID: serverID, own: own, failed: true}
	m.registerLocked(g)
	if err = m.openLocked(ctx, g, f); err != nil {
		m.releaseLocked(ctx, serverID)
		return nil, err
	}
	g.failed = false
	m.registerLocked(g)
	return launch, nil
}

// openLocked creates the slice and its guard. Only then may the sockets of the
// slice send at all.
func (m *Manager) openLocked(ctx context.Context, g *guard, f facts) error {
	err := m.startSlice(ctx, runtime.HostSlice(g.serverID))
	if err != nil {
		return failed("creating the slice", err)
	}
	var populated bool
	if g.cgroup, populated, err = m.Host.Cgroup(slicePath(g.serverID)); err != nil || populated {
		return failed("the slice is missing or not empty", err)
	}
	if err = m.applyLocked(ctx, g, f); err != nil {
		return err
	}
	live := maps.Clone(m.node.live)
	live[g.serverID] = g.cgroup
	return m.writeNodeLocked(ctx, live)
}

// filesLocked writes the files that replace those of the image: a resolv.conf
// without the resolver of the node, which the guard blocks, and account files
// with the host IDs. A container that runs keeps the file it was created with.
func (m *Manager) filesLocked(ctx context.Context, f facts) (*runtime.HostNetwork, error) {
	resolvers, err := m.Resolvers(ctx)
	if err != nil {
		return nil, fmt.Errorf("%w: DNS servers: %w", ErrUnavailable, err)
	}
	var conf strings.Builder
	for _, a := range resolvers {
		if !slices.ContainsFunc(f.networks, func(p netip.Prefix) bool { return p.Contains(a) }) {
			conf.WriteString("nameserver " + a.String() + "\n")
		}
	}
	if conf.Len() == 0 {
		return nil, fmt.Errorf("%w: no DNS server outside this node is known; set DNS servers in the settings of the node", ErrUnavailable)
	}
	dir := filepath.Join(m.StateDir, "etc", "host-network")
	if err = os.MkdirAll(dir, 0o755); err != nil { //nolint:gosec // world-readable on purpose: the files are mounted read-only into containers
		return nil, failed("writing the files of the container", err)
	}
	out := &runtime.HostNetwork{UID: int(m.UID), GID: int(m.GID), Resolver: filepath.Join(dir, "resolv.conf"), Passwd: filepath.Join(dir, "passwd"), Group: filepath.Join(dir, "group")}
	passwd, group := accounts.Content(m.UID, m.GID)
	for path, content := range map[string][]byte{out.Resolver: []byte(conf.String()), out.Passwd: passwd, out.Group: group} {
		if old, e := os.ReadFile(path); e == nil && bytes.Equal(old, content) { //nolint:gosec // daemon state
			continue
		}
		if err = atomicfile.WriteFile(path, content, atomicfile.Options{Perm: 0o644}); err != nil {
			return nil, failed("writing the files of the container", err)
		}
	}
	return out, nil
}

// applyLocked writes the guard for the facts and reads it back.
func (m *Manager) applyLocked(ctx context.Context, g *guard, f facts) error {
	script, err := Ruleset(f.rules(g.serverID, g.own))
	if err != nil {
		return failed("generating the rules", err)
	}
	if err = m.apply(ctx, script); err != nil {
		return failed("applying the rules", err)
	}
	listing, err := m.list(ctx, tableName(g.serverID))
	if err != nil {
		return failed("reading the rules", err)
	}
	if err = verifyListing(listing, script, slicePath(g.serverID)); err != nil {
		return failed("verifying the rules", err)
	}
	// The rules hold the ID of the cgroup. It must be the one that is there.
	if id, _, err := m.Host.Cgroup(slicePath(g.serverID)); err != nil || id != g.cgroup {
		return failed("the slice was replaced", err)
	}
	g.script, g.expected = script, hash(listing)
	return nil
}

func hash(listing string) string {
	sum := sha256.Sum256([]byte(listing))
	return hex.EncodeToString(sum[:])
}

// checkLocked verifies that the guard is in the kernel as it was written, for
// the slice it was written for, and that the table of the node knows the server.
func (m *Manager) checkLocked(ctx context.Context, g *guard) error {
	if id, _, err := m.Host.Cgroup(slicePath(g.serverID)); err != nil || id != g.cgroup {
		return failed("the slice was replaced", err)
	}
	if m.node == nil || m.node.live[g.serverID] != g.cgroup {
		return failed("the server is not in the table of the node", nil)
	}
	listing, err := m.list(ctx, tableName(g.serverID))
	if err != nil {
		return failed("reading the rules", err)
	}
	if hash(listing) != g.expected {
		return failed("the table deviates from the generated rules", nil)
	}
	return nil
}

func (m *Manager) registerLocked(g *guard) {
	if m.guards == nil {
		m.guards = map[string]*guard{}
	}
	m.guards[g.serverID] = g
	m.persistLocked()
}

func (m *Manager) lookupLocked(serverID string) (*guard, error) {
	g := m.guards[serverID]
	if g == nil || g.failed {
		return nil, failed("no verified guard", nil)
	}
	return g, nil
}

// Created checks the created container, right before it starts: it is in the
// slice of the server, whose guard still holds.
func (m *Manager) Created(ctx context.Context, serverID, slice string) error {
	ctx, cancel := context.WithTimeout(ctx, 2*opTimeout)
	defer cancel()
	m.mu.Lock()
	defer m.mu.Unlock()
	g, err := m.lookupLocked(serverID)
	if err != nil {
		return err
	}
	if slice != runtime.HostSlice(serverID) {
		return failed("the container is in another slice", nil)
	}
	if err = m.checkNodeLocked(ctx); err != nil {
		return err
	}
	return m.checkLocked(ctx, g)
}

// Confirm checks the started process: it must be in the guarded slice.
func (m *Manager) Confirm(_ context.Context, serverID string, pid int) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	g, err := m.lookupLocked(serverID)
	if err != nil {
		return err
	}
	return m.insideLocked(g, pid)
}

func (m *Manager) insideLocked(g *guard, pid int) error {
	path, err := m.Host.CgroupOf(pid)
	if err != nil {
		return failed("the cgroup of the server", err)
	}
	if !strings.HasPrefix(path, slicePath(g.serverID)+"/") {
		return failed("the server is not in its slice", nil)
	}
	if id, _, err := m.Host.Cgroup(slicePath(g.serverID)); err != nil || id != g.cgroup {
		return failed("the slice was replaced", err)
	}
	return nil
}

// Reattach takes over a server that runs since an earlier daemon, with the
// ports it was started with. The guard must be the recorded one; then it is
// written again for the current facts. A failure is network_guard_failed, or
// network_mode_unavailable when the operator has withdrawn the mode: the server
// is cut off, and the caller kills it.
func (m *Manager) Reattach(ctx context.Context, serverID string, ports []runtime.PortBinding, slice string, pid int) error {
	if !ids.Valid(ids.Server, serverID) {
		return ErrGuardFailed
	}
	ctx, cancel := context.WithTimeout(ctx, 3*opTimeout)
	defer cancel()
	m.mu.Lock()
	defer m.mu.Unlock()
	old, ok := m.previous[serverID]
	if g := m.guards[serverID]; g != nil && !g.failed {
		old, ok = record{g.cgroup, g.expected}, true
	}
	delete(m.previous, serverID)
	g := &guard{serverID: serverID, own: tuples(ports), cgroup: old.Cgroup, expected: old.Guard}
	err := func() error {
		if !m.Allowed {
			return ErrUnavailable
		}
		if !ok || old.Guard == "" || !m.started || slice != runtime.HostSlice(serverID) {
			return failed("no guard is on record", nil)
		}
		if err := m.checkNodeLocked(ctx); err != nil {
			return err
		}
		if err := m.checkLocked(ctx, g); err != nil {
			return err
		}
		if err := m.insideLocked(g, pid); err != nil {
			return err
		}
		f, err := m.facts(ctx)
		if err != nil {
			return failed("reading the node", err)
		}
		return m.applyLocked(ctx, g, f)
	}()
	if err != nil {
		g.failed = true                   // Release removes what is left of it
		_ = m.cutOffLocked(ctx, serverID) // else the next check does it
	}
	m.registerLocked(g)
	return err
}

// Release removes the guard once the container is gone.
func (m *Manager) Release(serverID string) {
	if m == nil || !ids.Valid(ids.Server, serverID) {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*opTimeout)
	defer cancel()
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, known := m.previous[serverID]; known || m.guards[serverID] != nil {
		m.releaseLocked(ctx, serverID)
		m.dropNodeLocked(ctx)
	}
}

// releaseLocked removes what is left of a server: first its place in the table of
// the node, because a socket of it can outlive its slice, then the slice, then
// the rules. While a process is left in the slice, all of it stays. What fails
// stays on record, and the next check tries again.
func (m *Manager) releaseLocked(ctx context.Context, serverID string) bool {
	keep := func(what string, err error) bool {
		g := m.guards[serverID]
		if g == nil {
			g = &guard{serverID: serverID, cgroup: m.previous[serverID].Cgroup, failed: true}
		}
		if g.leaving != what {
			m.logger().Warn("a host network server is not removed completely yet", "server_id", serverID, "left", what, "error", err)
		}
		g.leaving = what
		delete(m.previous, serverID)
		m.registerLocked(g)
		return false
	}
	if _, populated, err := m.Host.Cgroup(slicePath(serverID)); populated || err != nil && !errors.Is(err, os.ErrNotExist) {
		return keep("a process in its slice", err)
	}
	g := m.guards[serverID]
	if g != nil {
		g.failed = true // it is over, whatever comes now
	}
	if m.node != nil {
		if _, listed := m.node.live[serverID]; listed || m.node.unsure {
			if err := m.cutOffLocked(ctx, serverID); err != nil {
				return keep("its rule in the table of the node", err)
			}
		}
	}
	if err := m.stopSlice(ctx, runtime.HostSlice(serverID)); err != nil {
		// systemd does not know a slice that is gone.
		if _, _, gone := m.Host.Cgroup(slicePath(serverID)); !errors.Is(gone, os.ErrNotExist) {
			return keep("its slice", err)
		}
	}
	if err := m.apply(ctx, RemoveRuleset(tableName(serverID))); err != nil {
		return keep("its table", err)
	}
	delete(m.guards, serverID)
	delete(m.previous, serverID)
	m.persistLocked()
	return true
}

// Start loads the state of the last daemon and removes the guards of servers
// that no longer run. It is called before the server manager resumes.
func (m *Manager) Start(ctx context.Context) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.started {
		return errors.New("hostnet: started twice")
	}
	m.started = true
	last, err := m.loadLocked()
	if err != nil {
		// Without its record no running server is taken over.
		m.logger().Error("the state of the host network guards is unreadable", "error", err.Error())
		last.Node = &record{}
	}
	m.previous = last.Servers
	m.adoptNodeLocked(ctx, last.Node)
	for _, id := range slices.Sorted(maps.Keys(m.previous)) {
		if _, populated, err := m.Host.Cgroup(slicePath(id)); err != nil || !populated {
			m.releaseLocked(ctx, id)
		}
	}
	m.dropNodeLocked(ctx)
	if last.Node != nil || len(last.Servers) > 0 || m.node != nil {
		m.persistLocked()
	}
	return nil
}

// SetQuarantine installs the callback, which exists only after the servers
// were taken over, and delivers what was raised before.
func (m *Manager) SetQuarantine(q func(serverID string, cutOff bool)) {
	m.mu.Lock()
	m.Quarantine = q
	pending := m.pending
	m.pending = nil
	m.mu.Unlock()
	for _, id := range slices.Sorted(maps.Keys(pending)) {
		q(id, pending[id])
	}
}

// Run verifies every guard each CheckInterval until ctx ends.
func (m *Manager) Run(ctx context.Context) {
	ticker := time.NewTicker(CheckInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			m.Tick(ctx)
		}
	}
}

// Tick is one verification. A guard that is no longer the written one, and one
// that cannot be written for changed facts, cuts its server off and stops it. A
// server is stopped as soon as this is known, before the others are checked. When
// the table of the node deviates, all of them are.
func (m *Manager) Tick(ctx context.Context) {
	m.verify(ctx)
	m.mu.Lock()
	m.retryReleaseLocked(ctx)
	m.mu.Unlock()
}

func (m *Manager) verify(ctx context.Context) {
	checks, cancel := context.WithTimeout(ctx, checkBudget)
	defer cancel()
	m.mu.Lock()
	active := m.activeLocked()
	// Without the mode there is still a table while a server is left. A change to
	// it that did not work, such as a cut-off, is made again.
	if len(active) == 0 && !m.usable() && (m.node == nil || !m.node.unsure) {
		m.mu.Unlock()
		return
	}
	err := m.ensureNodeLocked(checks)
	if err != nil {
		if len(active) == 0 && ctx.Err() == nil {
			m.logger().Error("the table for all servers in host mode is not verified; writing it again", "error", err.Error())
			_ = m.cutOffLocked(ctx)
		}
		m.mu.Unlock()
		m.fail(ctx, active, err)
		return
	}
	if len(active) == 0 {
		m.mu.Unlock()
		return
	}
	fctx, stop := context.WithTimeout(checks, opTimeout)
	f, err := m.facts(fctx)
	stop()
	if err != nil && ctx.Err() == nil {
		// The checks still run against the rules as they were written.
		m.inputFailures++
		m.logger().Warn("host network guards: the node cannot be read; checking against the last known facts", "error", err.Error(), "failures", m.inputFailures)
	} else {
		m.inputFailures = 0
	}
	m.mu.Unlock()
	for i, g := range active {
		if checks.Err() != nil {
			m.fail(ctx, active[i:], failed("the checks take too long", checks.Err()))
			return
		}
		m.mu.Lock()
		var verr error
		if m.guards[g.serverID] == g && !g.failed {
			verr = m.verifyLocked(checks, g, f, err == nil)
		}
		m.mu.Unlock()
		if verr != nil {
			m.fail(ctx, []*guard{g}, verr)
		}
	}
}

// retryReleaseLocked goes on with the removals that did not finish.
func (m *Manager) retryReleaseLocked(ctx context.Context) {
	ctx, cancel := context.WithTimeout(ctx, checkBudget)
	defer cancel()
	for _, id := range slices.Sorted(maps.Keys(m.guards)) {
		if m.guards[id].leaving != "" && ctx.Err() == nil {
			m.releaseLocked(ctx, id)
		}
	}
	m.dropNodeLocked(ctx)
}

func (m *Manager) activeLocked() []*guard {
	var out []*guard
	for _, id := range slices.Sorted(maps.Keys(m.guards)) {
		if g := m.guards[id]; !g.failed {
			out = append(out, g)
		}
	}
	return out
}

// fail cuts the servers off and has them stopped.
func (m *Manager) fail(ctx context.Context, guards []*guard, cause error) {
	if ctx.Err() != nil {
		return // the daemon ends
	}
	m.mu.Lock()
	var stop []string
	for _, g := range guards {
		if m.guards[g.serverID] == g && !g.failed {
			g.failed = true
			stop = append(stop, g.serverID)
			m.logger().Error("host network guard not verified; quarantining the server", "server_id", g.serverID, "error", cause.Error())
		}
	}
	if len(stop) == 0 {
		m.mu.Unlock()
		return
	}
	err := m.cutOffLocked(ctx, stop...)
	if err != nil {
		m.logger().Error("the servers could not be cut off; killing them", "server_ids", stop, "error", err.Error())
	}
	m.persistLocked()
	q := m.Quarantine
	if q == nil {
		if m.pending == nil {
			m.pending = map[string]bool{}
		}
		for _, id := range stop {
			m.pending[id] = err == nil
		}
	}
	m.mu.Unlock()
	if q != nil {
		for _, id := range stop {
			q(id, err == nil)
		}
	}
}

func (m *Manager) verifyLocked(ctx context.Context, g *guard, f facts, readable bool) error {
	if m.inputFailures >= maxInputFailures {
		return failed("the node cannot be read", nil)
	}
	if err := m.checkLocked(ctx, g); err != nil {
		return err
	}
	if !readable {
		return nil
	}
	script, err := Ruleset(f.rules(g.serverID, g.own))
	if err != nil {
		return failed("generating the rules", err)
	}
	if script == g.script {
		return nil
	}
	if err = m.applyLocked(ctx, g, f); err != nil {
		return err
	}
	m.persistLocked()
	return nil
}

// persistLocked writes the verified guards for the next daemon. A failed guard has
// no hash: its server is not taken over, only removed.
func (m *Manager) persistLocked() {
	out := state{Servers: map[string]record{}}
	if m.node != nil {
		out.Node = &record{m.node.cgroup, m.node.fixed}
	}
	maps.Copy(out.Servers, m.previous)
	for id, g := range m.guards {
		out.Servers[id] = record{g.cgroup, g.expected}
		if g.failed {
			out.Servers[id] = record{Cgroup: g.cgroup}
		}
	}
	data, err := json.Marshal(out)
	if err == nil {
		err = atomicfile.WriteFile(filepath.Join(m.StateDir, StateFile), data, atomicfile.Options{Perm: 0o600})
	}
	if err != nil {
		m.logger().Error("the state of the host network guards is not saved; a restart of the daemon stops these servers", "error", err.Error())
	}
}

func (m *Manager) loadLocked() (state, error) {
	none := state{Servers: map[string]record{}}
	path := filepath.Join(m.StateDir, StateFile)
	info, err := os.Stat(path)
	if errors.Is(err, os.ErrNotExist) {
		return none, nil
	}
	if err != nil {
		return none, err
	}
	if info.Size() > maxState {
		return none, errors.New("hostnet: state file too large")
	}
	data, err := os.ReadFile(path) //nolint:gosec // daemon state
	if err != nil {
		return none, err
	}
	out := state{}
	if err = json.Unmarshal(data, &out); err != nil {
		return none, err
	}
	if out.Servers == nil {
		out.Servers = map[string]record{}
	}
	for id := range out.Servers {
		if !ids.Valid(ids.Server, id) {
			delete(out.Servers, id)
		}
	}
	return out, nil
}
