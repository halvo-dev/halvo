package macvlan

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/halvo/halvo/internal/shared/backoff"

	"github.com/halvo/halvo/internal/shared/atomicfile"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/network"
	"github.com/halvo/halvo/internal/shared/ids"
)

// CheckInterval is the verification cadence of D6 (as SPEC-0002 D14).
const CheckInterval = 10 * time.Second

// maxInputFailures consecutive ticks without readable host addresses
// quarantine every macvlan server (review F6).
const maxInputFailures = 3

// addressPoll compares the host addresses while the netlink subscription
// is unavailable (review F7).
const addressPoll = time.Second

// opTimeout bounds one Docker or nft operation of the guard.
const opTimeout = 10 * time.Second

// Labels of the daemon-owned objects.
const (
	labelNetwork = "halvo.network"
	labelKey     = "halvo.macvlan.key"
	labelSandbox = "halvo.netns_for"
	labelDigest  = "halvo.netns_holder.sha256"
	networkValue = "macvlan"
)

// Manager owns halvo-macvlan, the parent filter and every sandbox guard of
// the node. Without Parent (no --macvlan-parent) every macvlan start is
// macvlan_unavailable, whatever the panel sends (D1, T-P04).
type Manager struct {
	Parent string
	Docker Docker
	NS     Namespaces
	NFT    HostNFT
	// HostAddrs lists every address of the host (all interfaces).
	HostAddrs func() ([]netip.Addr, error)
	// Panel returns the panel's addresses and port (the bridge guard's
	// resolution, re-resolved hourly).
	Panel func() ([]netip.Addr, uint16)
	// Holder builds the holder image's root filesystem and its digest.
	Holder    func() ([]byte, string, error)
	HolderRef string
	UID, GID  uint32
	// StateDir persists the verified canonical tables and sandbox
	// identities (macvlan.json) for the next daemon start.
	StateDir string
	// Quarantine stops one server with network_guard_failed (D6, D8). It
	// must not block. Set it before Start or with SetQuarantine.
	Quarantine func(serverID string)
	Logger     *slog.Logger

	mu       sync.Mutex
	pool     *Pool
	poolSet  bool
	parent   parentState
	boxes    map[string]*box
	fenced   bool // the parent filter deviated while the daemon was down
	started  bool // Start ran: the persisted state is loaded
	previous persisted
	wake     chan struct{}
	// pending holds quarantines raised before a Quarantine was set (a
	// reattached sandbox that died before the server manager existed).
	pending []string
	// holderID is the content-addressed ID of the holder image this run
	// imported (review F9); sandboxes are created from it, never by tag.
	holderID string
	// inputFailures counts consecutive ticks whose host addresses could
	// not be read (review F6).
	inputFailures int
}

type parentState struct {
	verified bool
	expected string
	inputs   Inputs
	pool     Pool
}

type box struct {
	serverID, sandboxID string
	pid                 int
	addr                netip.Addr
	ns                  Netns
	expected            string
	inputs              Inputs
	serverPid           int
	pool                Pool // the pool the guard was written for
	failed              bool
	cancel              context.CancelFunc
	// key is Docker's SandboxKey, the nsfs bind mount of the sandbox netns
	// (review F8): an identity that does not depend on the PID.
	key string
}

type persisted struct {
	Parent string               `json:"parent,omitempty"`
	Boxes  map[string]boxRecord `json:"boxes,omitempty"`
}

type boxRecord struct {
	SandboxID string `json:"sandbox_id"`
	Dev       uint64 `json:"dev"`
	Ino       uint64 `json:"ino"`
	Guard     string `json:"guard"`
}

func (m *Manager) logger() *slog.Logger {
	if m.Logger == nil {
		return slog.Default()
	}
	return m.Logger
}

// Pool returns the applied pool (nil: none).
func (m *Manager) Pool() *Pool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.pool == nil {
		return nil
	}
	p := *m.pool
	return &p
}

// Enabled reports --macvlan-parent.
func (m *Manager) Enabled() bool { return m != nil && m.Parent != "" }

// SetPool applies NodeSettings.macvlan (D28): the settings controller calls
// it with every accepted snapshot (it ignores lower revisions itself), from
// Hello before any server start. An invalid pool counts as no pool. After
// Start a changed pool is installed at once: halvo-macvlan is recreated
// when its subnet or gateway changed and no sandbox uses it, and the parent
// filter is rewritten for the new ip_range. Before Start (the stored pool
// at boot) it is only recorded, so Start sees the kernel state first.
func (m *Manager) SetPool(ctx context.Context, p *daemonv1.MacvlanPool) {
	pool, err := ParsePool(p)
	if err != nil {
		m.logger().Error("macvlan pool refused; macvlan starts fail with macvlan_unavailable", "error", err.Error())
		pool = nil
	}
	// A changed pool also needs every guard rewritten (fenced, D8): the
	// next check runs at once.
	defer m.AddressesChanged()
	m.mu.Lock()
	defer m.mu.Unlock()
	same := m.poolSet && ((m.pool == nil && pool == nil) || (m.pool != nil && pool != nil && *m.pool == *pool))
	m.pool, m.poolSet = pool, true
	if same || !m.Enabled() || !m.started {
		return
	}
	if pool == nil {
		m.removeUnusedLocked(ctx)
		return
	}
	in, err := m.inputs()
	if err == nil {
		err = m.ensureLocked(ctx, in)
	}
	if err != nil {
		m.logger().Error("macvlan network or parent filter not installed; macvlan starts are refused until it verifies", "error", err.Error())
	}
}

// removeUnusedLocked drops the parent filter and halvo-macvlan once the
// pool is gone and no sandbox exists.
func (m *Manager) removeUnusedLocked(ctx context.Context) {
	if len(m.boxes) > 0 {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, opTimeout)
	defer cancel()
	_ = m.NFT.Apply(ctx, fmt.Sprintf("table %s %s {}\ndelete table %s %s\n", ParentFamily, ParentTable, ParentFamily, ParentTable))
	m.parent = parentState{}
	if n, err := m.Docker.MacvlanNetwork(ctx); err == nil && n != nil && n.Labels[labelNetwork] == networkValue && n.Containers == 0 {
		_ = m.Docker.RemoveMacvlanNetwork(ctx)
	}
	m.persistLocked()
}

// inputs reads the host addresses and the panel endpoint.
func (m *Manager) inputs() (Inputs, error) {
	if m.HostAddrs == nil {
		return Inputs{}, errors.New("macvlan: no host address source")
	}
	host, err := m.HostAddrs()
	if err != nil {
		return Inputs{}, fmt.Errorf("macvlan: host addresses: %w", err)
	}
	in := Inputs{Host: host}
	if m.Panel != nil {
		in.Panel, in.PanelPort = m.Panel()
	}
	return in.normalize(), nil
}

// ensureLocked creates or verifies halvo-macvlan and installs or verifies
// the parent filter for the current pool and inputs, before any sandbox
// (D2, D23). A deviating network fails closed and is never adopted; only
// a network this daemon created for an earlier pool, with nothing
// attached, is recreated (a pool change, TASK-0120 forward note).
func (m *Manager) ensureLocked(ctx context.Context, in Inputs) error {
	if m.pool == nil {
		return ErrUnavailable
	}
	if !ValidParent(m.Parent) {
		return fmt.Errorf("%w: invalid --macvlan-parent", ErrGuardFailed)
	}
	if _, err := net.InterfaceByName(m.Parent); err != nil {
		return fmt.Errorf("%w: the --macvlan-parent interface is missing", ErrGuardFailed)
	}
	// Review F11: an ip_range holding a host address would match the host's
	// own traffic in the parent filter (and Docker could hand it out).
	for _, a := range in.Host {
		if m.pool.Range.Contains(a) {
			m.logger().Error("macvlan pool refused: its ip_range contains a host address", "address", a.String())
			return fmt.Errorf("%w: the pool's ip_range contains a host address", ErrUnavailable)
		}
	}
	if err := m.ensureNetworkLocked(ctx); err != nil {
		return err
	}
	p := m.parent
	if p.verified && p.pool == *m.pool && p.inputs.Equal(in) {
		if err := m.checkParentLocked(ctx); err == nil {
			return nil
		} else if ctx.Err() == nil {
			// Tampering from the host side: every macvlan server is
			// quarantined before the filter is written again (D23).
			m.logger().Error("macvlan parent filter deviates; quarantining every macvlan server", "error", err.Error())
			m.quarantineAllLocked()
		}
	}
	return m.applyParentLocked(ctx, in)
}

func (m *Manager) wantNetwork() NetworkSpec {
	return NetworkSpec{Parent: m.Parent, Subnet: m.pool.Subnet, Gateway: m.pool.Gateway,
		Labels: map[string]string{labelNetwork: networkValue, labelKey: m.pool.key(m.Parent)}}
}

func matches(n *NetworkInfo, s NetworkSpec) bool {
	return n.Driver == "macvlan" && n.Parent == s.Parent && n.Mode == "private" && n.Subnet == s.Subnet && n.Gateway == s.Gateway && !n.IPv6 && !n.Internal &&
		n.Labels[labelNetwork] == networkValue && n.Labels[labelKey] == s.Labels[labelKey]
}

// ownStale reports a network this daemon created for another pool: its
// own label describes it exactly, so nothing else was changed.
func ownStale(n *NetworkInfo) bool {
	if n.Labels[labelNetwork] != networkValue {
		return false
	}
	own := NetworkSpec{Parent: n.Parent, Subnet: n.Subnet, Gateway: n.Gateway, Labels: map[string]string{labelKey: (&Pool{Subnet: n.Subnet, Gateway: n.Gateway}).key(n.Parent)}}
	return n.Labels[labelKey] == own.Labels[labelKey] && n.Driver == "macvlan" && n.Mode == "private" && !n.IPv6 && !n.Internal
}

func (m *Manager) ensureNetworkLocked(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, opTimeout)
	defer cancel()
	want := m.wantNetwork()
	n, err := m.Docker.MacvlanNetwork(ctx)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrGuardFailed, err)
	}
	if n != nil && !matches(n, want) && ownStale(n) && n.Containers == 0 && len(m.boxes) == 0 {
		m.logger().Info("macvlan pool changed; recreating halvo-macvlan")
		if err = m.Docker.RemoveMacvlanNetwork(ctx); err != nil {
			return fmt.Errorf("%w: %w", ErrGuardFailed, err)
		}
		m.parent.verified = false
		n = nil
	}
	if n == nil {
		if err = m.Docker.CreateMacvlanNetwork(ctx, want); err != nil {
			return fmt.Errorf("%w: creating halvo-macvlan: %w", ErrGuardFailed, err)
		}
		if n, err = m.Docker.MacvlanNetwork(ctx); err != nil || n == nil {
			return fmt.Errorf("%w: created network not found", ErrGuardFailed)
		}
	}
	if !matches(n, want) {
		return fmt.Errorf("%w: an existing Docker network halvo-macvlan has other settings; fix or remove it (halvod never adopts it)", ErrGuardFailed)
	}
	return nil
}

func (m *Manager) listCanonical(ctx context.Context) (string, error) {
	listing, err := m.NFT.List(ctx, ParentFamily, ParentTable)
	if err != nil {
		return "", err
	}
	return network.Canonical(listing)
}

func (m *Manager) checkParentLocked(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, opTimeout)
	defer cancel()
	current, err := m.listCanonical(ctx)
	if err != nil {
		return err
	}
	if current != m.parent.expected {
		return errors.New("macvlan: the netdev halvo_macvlan table deviates from the generated ruleset")
	}
	return nil
}

// applyParentLocked writes and reads back the parent filter.
func (m *Manager) applyParentLocked(ctx context.Context, in Inputs) error {
	ctx, cancel := context.WithTimeout(ctx, opTimeout)
	defer cancel()
	m.parent.verified = false
	script, err := ParentRuleset(m.Parent, *m.pool, in)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrGuardFailed, err)
	}
	if err = m.NFT.Apply(ctx, script); err != nil {
		return fmt.Errorf("%w: applying the parent filter: %w", ErrGuardFailed, err)
	}
	canonical, err := m.listCanonical(ctx)
	if err != nil {
		return fmt.Errorf("%w: reading the parent filter: %w", ErrGuardFailed, err)
	}
	if err = verifyListing(canonical, script, ""); err != nil {
		return fmt.Errorf("%w: %w", ErrGuardFailed, err)
	}
	m.parent = parentState{verified: true, expected: canonical, inputs: in, pool: *m.pool}
	m.persistLocked()
	return nil
}

func sandboxName(serverID string) string { return SandboxPrefix + serverID }

// Prepare is D4, D22 and D27(4) up to the verified guard: the network and
// the parent filter are verified, an earlier sandbox is removed, the
// sandbox is created (RestartPolicy no) and started with the server's
// address, its netns is opened through a pidfd and checked twice, IPv6 is
// verified disabled, and `inet halvo_guard` is applied and read back. It
// returns the sandbox container ID the server container must join. No
// server process exists before it returns.
func (m *Manager) Prepare(ctx context.Context, serverID string, n *daemonv1.ServerNetwork) (string, error) {
	if !ids.Valid(ids.Server, serverID) {
		return "", ErrGuardFailed
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.Enabled() {
		return "", ErrUnavailable
	}
	if !m.started {
		return "", fmt.Errorf("%w: the macvlan manager has not started", ErrGuardFailed)
	}
	addr, err := m.pool.Address(n)
	if err != nil {
		return "", err
	}
	in, err := m.inputs()
	if err != nil {
		return "", fmt.Errorf("%w: %w", ErrGuardFailed, err)
	}
	if err = m.ensureLocked(ctx, in); err != nil {
		return "", err
	}
	m.releaseLocked(serverID)
	b, err := m.createSandboxLocked(ctx, serverID, addr, in)
	if err != nil {
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), opTimeout)
		_ = m.Docker.RemoveSandbox(cleanup, sandboxName(serverID))
		cancel()
		return "", err
	}
	m.registerLocked(b)
	return b.sandboxID, nil
}

func (m *Manager) ensureHolderLocked(ctx context.Context) error {
	if m.Holder == nil || m.HolderRef == "" {
		return errors.New("no holder image source")
	}
	rootfs, digest, err := m.Holder()
	if err != nil {
		return err
	}
	// Review F9: only the image ID this run's import reported is trusted
	// (a label can be copied); sandboxes are created from that ID.
	if m.holderID != "" {
		img, err := m.Docker.HolderImage(ctx, m.holderID)
		if err != nil {
			return err
		}
		if img != nil && img.ID == m.holderID && img.Digest == digest {
			return nil
		}
	}
	id, err := m.Docker.ImportHolderImage(ctx, m.HolderRef, digest, rootfs)
	if err != nil {
		return err
	}
	img, err := m.Docker.HolderImage(ctx, id)
	if err != nil {
		return err
	}
	if img == nil || img.ID != id || img.Digest != digest {
		return errors.New("the imported holder image does not match")
	}
	m.holderID = id
	return nil
}

func (m *Manager) createSandboxLocked(ctx context.Context, serverID string, addr netip.Addr, in Inputs) (*box, error) {
	ctx, cancel := context.WithTimeout(ctx, 3*opTimeout)
	defer cancel()
	fail := func(what string, err error) (*box, error) {
		return nil, fmt.Errorf("%w: %s: %w", ErrGuardFailed, what, err)
	}
	name := sandboxName(serverID)
	if err := m.Docker.RemoveSandbox(ctx, name); err != nil {
		return fail("removing the earlier sandbox", err)
	}
	if err := m.ensureHolderLocked(ctx); err != nil {
		return fail("holder image", err)
	}
	id, err := m.Docker.CreateSandbox(ctx, SandboxSpec{Name: name, ServerID: serverID, Image: m.holderID, Address: addr, UID: m.UID, GID: m.GID})
	if err != nil {
		return fail("creating the sandbox", err)
	}
	if err = m.Docker.StartSandbox(ctx, id); err != nil {
		return fail("starting the sandbox", err)
	}
	st, err := m.Docker.InspectSandbox(ctx, id)
	if err != nil || st == nil || st.ID != id || !st.Running || st.Pid <= 1 || st.Address != addr {
		return fail("inspecting the sandbox", errors.Join(err, errors.New("not running with the server's address")))
	}
	ns, err := m.NS.Open(st.Pid, m.owned(ctx, id, st.Pid))
	if err != nil {
		return fail("opening the sandbox netns", err)
	}
	b := &box{serverID: serverID, sandboxID: id, pid: st.Pid, addr: addr, ns: ns, inputs: in, pool: *m.pool, key: st.SandboxKey}
	if err = m.keyMatchesLocked(b); err != nil {
		_ = ns.Close()
		return fail("sandbox netns identity", err)
	}
	if err = ns.IPv6Disabled(); err != nil {
		_ = ns.Close()
		return fail("IPv6 in the sandbox netns", err)
	}
	if b.expected, err = m.applyGuard(ctx, b); err != nil {
		_ = ns.Close()
		return nil, err
	}
	return b, nil
}

// keyMatchesLocked compares the opened netns with Docker's SandboxKey bind
// mount, so a reused PID cannot pass for the sandbox (review F8).
func (m *Manager) keyMatchesLocked(b *box) error {
	if b.key == "" {
		return errors.New("the sandbox has no netns key")
	}
	id, err := m.NS.PathIdentity(b.key)
	if err != nil {
		return err
	}
	if id != b.ns.ID() {
		return errors.New("the opened netns is not the sandbox's")
	}
	return nil
}

// owned checks that pid is still the running sandbox id's process.
func (m *Manager) owned(ctx context.Context, id string, pid int) func() error {
	return func() error {
		st, err := m.Docker.InspectSandbox(ctx, id)
		if err != nil {
			return err
		}
		if st == nil || st.ID != id || !st.Running || st.Pid != pid {
			return errors.New("the PID no longer belongs to the sandbox")
		}
		return nil
	}
}

func (m *Manager) guardCanonical(ctx context.Context, ns Netns) (string, error) {
	listing, err := ns.NFT(ctx, nil, "-j", "list", "table", GuardFamily, GuardTable)
	if err != nil {
		return "", err
	}
	return network.Canonical(listing)
}

// applyGuard writes the guard into the sandbox netns and verifies the
// read-back (D5, D6).
func (m *Manager) applyGuard(ctx context.Context, b *box) (string, error) {
	script, err := GuardRuleset(b.addr, *m.pool, b.inputs)
	if err != nil {
		return "", fmt.Errorf("%w: %w", ErrGuardFailed, err)
	}
	if _, err = b.ns.NFT(ctx, []byte(script), "-f", "-"); err != nil {
		return "", fmt.Errorf("%w: applying the guard: %w", ErrGuardFailed, err)
	}
	canonical, err := m.guardCanonical(ctx, b.ns)
	if err != nil {
		return "", fmt.Errorf("%w: reading the guard: %w", ErrGuardFailed, err)
	}
	if err = verifyListing(canonical, script, ""); err != nil {
		return "", fmt.Errorf("%w: %w", ErrGuardFailed, err)
	}
	return canonical, nil
}

// registerLocked records the verified sandbox and supervises it: if the
// sandbox exits, its server is stopped (D6).
func (m *Manager) registerLocked(b *box) {
	if m.boxes == nil {
		m.boxes = map[string]*box{}
	}
	ctx, cancel := context.WithCancel(context.Background())
	b.cancel = cancel
	m.boxes[b.serverID] = b
	m.persistLocked()
	go m.supervise(ctx, b)
}

// supervise waits for the sandbox to stop. A failed wait (a Docker API
// error) is retried while the sandbox process is provably alive; the 10 s
// check covers the rest. The box is only read under m.mu, so a release
// (which cancels ctx and closes the namespace) is never raced.
func (m *Manager) supervise(ctx context.Context, b *box) {
	for {
		err := m.Docker.WaitSandbox(ctx, b.sandboxID)
		m.mu.Lock()
		if ctx.Err() != nil || m.boxes[b.serverID] != b || b.failed {
			m.mu.Unlock()
			return
		}
		if err != nil && b.ns.Alive() {
			m.mu.Unlock()
			if !backoff.Wait(ctx, time.Second) {
				return
			}
			continue
		}
		m.logger().Error("macvlan sandbox exited; quarantining its server", "server_id", b.serverID)
		m.failLocked(b)
		m.mu.Unlock()
		m.quarantine(b.serverID)
		return
	}
}

func (m *Manager) quarantine(serverID string) {
	m.mu.Lock()
	q := m.Quarantine
	if q == nil {
		m.pending = append(m.pending, serverID)
	}
	m.mu.Unlock()
	if q != nil {
		q(serverID)
	}
}

// SetQuarantine installs the quarantine callback (the server manager exists
// only after the resume that reattaches) and delivers every quarantine
// raised before it.
func (m *Manager) SetQuarantine(q func(serverID string)) {
	m.mu.Lock()
	m.Quarantine = q
	pending := m.pending
	m.pending = nil
	m.mu.Unlock()
	for _, id := range pending {
		q(id)
	}
}

func (m *Manager) lookup(serverID string) (*box, error) {
	b := m.boxes[serverID]
	if b == nil || b.failed {
		return nil, fmt.Errorf("%w: no verified sandbox", ErrGuardFailed)
	}
	return b, nil
}

// sandboxIntactLocked checks that the sandbox still runs as the process
// the guard was installed through and that its netns is the guarded one
// (a replaced netns or a restarted sandbox, D22).
func (m *Manager) sandboxIntactLocked(ctx context.Context, b *box) error {
	if !b.ns.Alive() {
		return errors.New("the sandbox process exited")
	}
	st, err := m.Docker.InspectSandbox(ctx, b.sandboxID)
	if err != nil {
		return err
	}
	if st == nil || !st.Running || st.Pid != b.pid || st.Address != b.addr || st.SandboxKey != b.key {
		return errors.New("the sandbox was stopped, restarted or replaced")
	}
	id, err := m.NS.Identity(b.pid)
	if err != nil {
		return err
	}
	if id != b.ns.ID() {
		return errors.New("the sandbox netns was replaced")
	}
	return m.keyMatchesLocked(b)
}

// Created is D22 after the server container's create: it must reference
// the guarded sandbox ID, and the sandbox's netns must be unchanged, before
// the server is started.
func (m *Manager) Created(ctx context.Context, serverID, networkContainer string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	b, err := m.lookup(serverID)
	if err != nil {
		return err
	}
	if networkContainer != b.sandboxID {
		return fmt.Errorf("%w: the server container does not join the guarded sandbox", ErrGuardFailed)
	}
	ctx, cancel := context.WithTimeout(ctx, opTimeout)
	defer cancel()
	if err = m.sandboxIntactLocked(ctx, b); err != nil {
		return fmt.Errorf("%w: %w", ErrGuardFailed, err)
	}
	return nil
}

// Confirm is D22 after the server start: the server process's netns must be
// the guarded one; otherwise the caller kills the server.
func (m *Manager) Confirm(ctx context.Context, serverID string, pid int) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	b, err := m.lookup(serverID)
	if err != nil {
		return err
	}
	id, err := m.NS.Identity(pid)
	if err != nil {
		return err
	}
	if id != b.ns.ID() {
		return fmt.Errorf("%w: the server process is not in the guarded netns", ErrGuardFailed)
	}
	b.serverPid = pid
	return nil
}

// Release removes the server's sandbox after its server container stopped
// or was removed (D7: server, then sandbox).
func (m *Manager) Release(serverID string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.releaseLocked(serverID) {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), opTimeout)
	defer cancel()
	if err := m.Docker.RemoveSandbox(ctx, sandboxName(serverID)); err != nil {
		m.logger().Warn("removing a macvlan sandbox failed; it is removed at the next start", "server_id", serverID, "error", err.Error())
	}
}

// releaseLocked forgets the server's sandbox; it reports whether one was
// known (or persisted from an earlier run).
func (m *Manager) releaseLocked(serverID string) bool {
	b := m.boxes[serverID]
	_, had := m.previous.Boxes[serverID]
	if b == nil && !had {
		return false
	}
	if b != nil {
		b.cancel()
		_ = b.ns.Close()
		delete(m.boxes, serverID)
	}
	delete(m.previous.Boxes, serverID)
	m.persistLocked()
	return true
}

// Reattach is D7's daemon restart for a running server container that
// joined a sandbox netns: the persisted sandbox identity and guard must
// still hold (a deviation made while the daemon was down fails), the
// sandbox's address must still be a pool address, then the guard is
// applied again with the current inputs and verified, and the server
// process must be in the guarded netns. A failure is network_guard_failed
// (macvlan_unavailable without the flag or the pool); the caller kills the
// server before reporting it running.
func (m *Manager) Reattach(ctx context.Context, serverID string, n *daemonv1.ServerNetwork, networkContainer string, pid int) error {
	if !ids.Valid(ids.Server, serverID) {
		return ErrGuardFailed
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.Enabled() || m.pool == nil {
		return ErrUnavailable
	}
	if !m.started || m.fenced {
		return fmt.Errorf("%w: the parent filter deviated while the daemon was down", ErrGuardFailed)
	}
	in, err := m.inputs()
	if err != nil {
		return fmt.Errorf("%w: %w", ErrGuardFailed, err)
	}
	if err = m.ensureLocked(ctx, in); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 3*opTimeout)
	defer cancel()
	fail := func(what string) error { return fmt.Errorf("%w: reattach: %s", ErrGuardFailed, what) }
	record, ok := m.previous.Boxes[serverID]
	if b := m.boxes[serverID]; b != nil {
		// Already reattached in this run (a resumed start): verify again.
		record, ok = boxRecord{SandboxID: b.sandboxID, Dev: b.ns.ID().Dev, Ino: b.ns.ID().Ino, Guard: b.expected}, true
		b.cancel()
		_ = b.ns.Close()
		delete(m.boxes, serverID)
	}
	if !ok {
		return fail("no persisted sandbox")
	}
	st, err := m.Docker.InspectSandbox(ctx, sandboxName(serverID))
	if err != nil || st == nil || !st.Running || st.ID != record.SandboxID || st.ID != networkContainer || st.ServerID != serverID {
		return fail("the sandbox is missing, stopped or replaced")
	}
	addr, err := m.pool.Address(&daemonv1.ServerNetwork{AddressV4: st.Address.String(), Gateway: m.pool.Gateway.String()})
	if err != nil {
		return fail("the sandbox address is not in the pool")
	}
	// Review F10: the address the panel holds for the server must still be
	// the sandbox's (an allocation moved while the daemon was down fails).
	if n.GetMode() != daemonv1.NetworkMode_NETWORK_MODE_MACVLAN || n.GetAddressV4() != addr.String() {
		return fail("the sandbox address is not the server's current address")
	}
	ns, err := m.NS.Open(st.Pid, m.owned(ctx, st.ID, st.Pid))
	if err != nil {
		return fail("opening the sandbox netns")
	}
	b := &box{serverID: serverID, sandboxID: st.ID, pid: st.Pid, addr: addr, ns: ns, inputs: in, pool: *m.pool, key: st.SandboxKey}
	closeFail := func(what string) error { _ = ns.Close(); return fail(what) }
	if ns.ID() != (NSID{Dev: record.Dev, Ino: record.Ino}) {
		return closeFail("the sandbox netns was replaced")
	}
	if m.keyMatchesLocked(b) != nil {
		return closeFail("the opened netns is not the sandbox's")
	}
	if err = ns.IPv6Disabled(); err != nil {
		return closeFail("IPv6 is enabled in the sandbox netns")
	}
	current, err := m.guardCanonical(ctx, ns)
	if err != nil || current != record.Guard {
		return closeFail("the guard deviated while the daemon was down")
	}
	if b.expected, err = m.applyGuard(ctx, b); err != nil {
		_ = ns.Close()
		return err
	}
	// A fence left by a daemon that stopped during a D8 rewrite goes once
	// the guard verified again.
	if err = m.unfenceLocked(ctx, b); err != nil {
		_ = ns.Close()
		return fmt.Errorf("%w: %w", ErrGuardFailed, err)
	}
	id, err := m.NS.Identity(pid)
	if err != nil || id != ns.ID() {
		return closeFail("the server process is not in the guarded netns")
	}
	b.serverPid = pid
	m.registerLocked(b)
	return nil
}

// Start runs before the server manager resumes: the persisted parent
// filter is compared with the kernel (a deviation made while the daemon was
// down fails every reattach), the network and filter are installed for the
// stored pool, and sandboxes whose server container does not run in them
// are removed.
func (m *Manager) Start(ctx context.Context) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.started {
		return errors.New("macvlan: started twice")
	}
	m.previous = m.loadLocked()
	m.started = true
	if !m.Enabled() {
		return nil
	}
	if m.previous.Parent != "" {
		lctx, cancel := context.WithTimeout(ctx, opTimeout)
		current, err := m.listCanonical(lctx)
		cancel()
		if err != nil || current != m.previous.Parent {
			m.logger().Error("macvlan parent filter deviated while the daemon was down; running macvlan servers are quarantined")
			m.fenced = true
		}
	}
	var startErr error
	if m.pool != nil {
		in, err := m.inputs()
		if err == nil {
			err = m.ensureLocked(ctx, in)
		}
		if err != nil {
			startErr = err
			m.logger().Error("macvlan network or parent filter not verified at start", "error", err.Error())
		}
	}
	lctx, cancel := context.WithTimeout(ctx, opTimeout)
	defer cancel()
	boxes, err := m.Docker.ListSandboxes(lctx)
	if err != nil {
		return errors.Join(startErr, err)
	}
	for _, s := range boxes {
		srv, err := m.Docker.ServerContainer(lctx, s.ServerID)
		if err == nil && srv != nil && srv.Running && srv.NetworkContainer == s.ID {
			continue
		}
		_ = m.Docker.RemoveSandbox(lctx, s.ID)
		delete(m.previous.Boxes, s.ServerID)
	}
	return startErr
}

// Run verifies every CheckInterval and on host address notifications.
func (m *Manager) Run(ctx context.Context) {
	if !m.Enabled() {
		return
	}
	m.mu.Lock()
	if m.wake == nil {
		m.wake = make(chan struct{}, 1)
	}
	wake := m.wake
	m.mu.Unlock()
	var poll <-chan time.Time
	if err := WatchAddresses(ctx, m.AddressesChanged); err != nil {
		// Review F7: without notifications the host addresses are compared
		// every second, so a new address is blocked as fast as possible.
		m.logger().Error("host address notifications unavailable; comparing the host addresses every second", "error", err.Error())
		p := time.NewTicker(addressPoll)
		defer p.Stop()
		poll = p.C
	}
	ticker := time.NewTicker(CheckInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		case <-wake:
		case <-poll:
			if !m.addressesChanged() {
				continue
			}
		}
		m.Tick(ctx)
	}
}

// addressesChanged reports host addresses that differ from the ones the
// parent filter was last written with.
func (m *Manager) addressesChanged() bool {
	in, err := m.inputs()
	m.mu.Lock()
	defer m.mu.Unlock()
	return err != nil || !in.Equal(m.parent.inputs)
}

// AddressesChanged schedules an immediate check (netlink, D8).
func (m *Manager) AddressesChanged() {
	m.mu.Lock()
	if m.wake == nil {
		m.wake = make(chan struct{}, 1)
	}
	wake := m.wake
	m.mu.Unlock()
	select {
	case wake <- struct{}{}:
	default:
	}
}

// Tick is one verification (D6, D8, D22, D23): the network, the parent
// filter and every sandbox (process, netns identity, the server's netns,
// the guard listing). Changed host or panel addresses rewrite the parent
// filter and every guard first; a failed rewrite or any deviation
// quarantines (the parent layer: every macvlan server).
func (m *Manager) Tick(ctx context.Context) {
	var stop []string
	m.mu.Lock()
	func() {
		if !m.Enabled() || !m.started || (m.pool == nil && len(m.boxes) == 0) {
			return
		}
		in, err := m.inputs()
		if err != nil {
			// Review F6: the checks still run against the last verified
			// inputs; persistently unreadable addresses quarantine.
			m.inputFailures++
			m.logger().Warn("macvlan host addresses unreadable; checking against the last verified ones", "error", err.Error(), "failures", m.inputFailures)
			if m.inputFailures >= maxInputFailures {
				stop = m.failAllLocked()
				return
			}
			in = m.parent.inputs
		} else {
			m.inputFailures = 0
		}
		if m.pool == nil {
			// The pool went away while servers use it.
			stop = m.failAllLocked()
			return
		}
		changed := !m.parent.inputs.Equal(in) || m.parent.pool != *m.pool
		// D8: when the host (or panel) addresses or the pool changed, every
		// affected macvlan server is fenced first; the parent filter and its
		// guard are rewritten and verified, and only then is its fence
		// lifted.
		stale := map[*box]bool{}
		for _, b := range m.boxes {
			if !b.failed && (changed || !b.inputs.Equal(in) || b.pool != *m.pool) {
				stale[b] = true
			}
		}
		stop = append(stop, m.fenceLocked(ctx, stale)...)
		if err = m.ensureLocked(ctx, in); err != nil {
			if ctx.Err() != nil {
				return
			}
			m.logger().Error("macvlan network or parent filter not verified; quarantining every macvlan server", "error", err.Error())
			stop = m.failAllLocked()
			return
		}
		for _, b := range m.boxes {
			if b.failed {
				continue
			}
			if err = m.checkBoxLocked(ctx, b, in, stale[b]); err == nil && stale[b] {
				err = m.unfenceLocked(ctx, b)
			}
			if err != nil {
				if ctx.Err() != nil && !stale[b] {
					return
				}
				// A fenced server whose guard did not verify stays fenced
				// and is stopped (D6, D8).
				m.logger().Error("macvlan guard not verified; quarantining the server", "server_id", b.serverID, "error", err.Error())
				m.failLocked(b)
				stop = append(stop, b.serverID)
			}
		}
	}()
	m.mu.Unlock()
	for _, id := range stop {
		m.quarantine(id)
	}
}

func (m *Manager) checkBoxLocked(ctx context.Context, b *box, in Inputs, changed bool) error {
	ctx, cancel := context.WithTimeout(ctx, opTimeout)
	defer cancel()
	if _, err := m.pool.Address(&daemonv1.ServerNetwork{AddressV4: b.addr.String(), Gateway: m.pool.Gateway.String()}); err != nil {
		return errors.New("the server address left the pool")
	}
	if err := m.sandboxIntactLocked(ctx, b); err != nil {
		return err
	}
	if err := b.ns.IPv6Disabled(); err != nil {
		return err
	}
	srv, err := m.Docker.ServerContainer(ctx, b.serverID)
	if err != nil {
		return err
	}
	if srv != nil && srv.Running {
		if srv.NetworkContainer != b.sandboxID {
			return errors.New("the server container left the guarded sandbox")
		}
		id, err := m.NS.Identity(srv.Pid)
		if err != nil {
			return err
		}
		if id != b.ns.ID() {
			return errors.New("the server process is not in the guarded netns")
		}
	}
	current, err := m.guardCanonical(ctx, b.ns)
	if err != nil {
		return err
	}
	if current != b.expected {
		return errors.New("the inet halvo_guard table deviates from the generated ruleset")
	}
	if changed {
		// D8: the host addresses or the pool changed; the fenced guard is
		// rewritten and verified (a failure keeps the fence and stops).
		b.inputs, b.pool = in, *m.pool
		if b.expected, err = m.applyGuard(ctx, b); err != nil {
			return err
		}
		m.persistLocked()
	}
	return nil
}

// fenceLocked installs the D8 fence in each given sandbox netns and reads
// it back; a sandbox that cannot be fenced is failed (and so isolated) and
// returned for the quarantine stop.
func (m *Manager) fenceLocked(ctx context.Context, boxes map[*box]bool) []string {
	var out []string
	for b := range boxes {
		if err := m.fenceOneLocked(ctx, b); err != nil {
			m.logger().Error("fencing a macvlan server for a guard rewrite failed; quarantining it", "server_id", b.serverID, "error", err.Error())
			m.failLocked(b)
			out = append(out, b.serverID)
		}
	}
	return out
}

func (m *Manager) fenceOneLocked(ctx context.Context, b *box) error {
	ctx, cancel := context.WithTimeout(ctx, opTimeout)
	defer cancel()
	if _, err := b.ns.NFT(ctx, []byte(FenceRuleset()), "-f", "-"); err != nil {
		return err
	}
	listing, err := b.ns.NFT(ctx, nil, "-j", "list", "table", GuardFamily, FenceTable)
	if err != nil {
		return err
	}
	canonical, err := network.Canonical(listing)
	if err != nil {
		return err
	}
	if !strings.Contains(canonical, `"policy":"drop"`) || verifyListing(canonical, FenceRuleset(), "") != nil {
		return errors.New("the fence does not read back")
	}
	return nil
}

// unfenceLocked lifts the D8 fence after the guard verified.
func (m *Manager) unfenceLocked(ctx context.Context, b *box) error {
	ctx, cancel := context.WithTimeout(ctx, opTimeout)
	defer cancel()
	if _, err := b.ns.NFT(ctx, []byte(UnfenceRuleset()), "-f", "-"); err != nil {
		return fmt.Errorf("lifting the fence: %w", err)
	}
	return nil
}

// failLocked marks a sandbox failed and takes its interfaces down at once
// (D33): the server cannot send anything but loopback while its graceful
// stop runs. Only the held, verified sandbox netns is touched.
func (m *Manager) failLocked(b *box) {
	b.failed = true
	if err := b.ns.Isolate(); err != nil {
		m.logger().Error("taking a quarantined macvlan server's interface down failed", "server_id", b.serverID, "error", err.Error())
	}
}

// failAllLocked marks every sandbox failed and returns their servers.
func (m *Manager) failAllLocked() []string {
	var out []string
	for _, b := range m.boxes {
		if !b.failed {
			m.failLocked(b)
			out = append(out, b.serverID)
		}
	}
	return out
}

// quarantineAllLocked quarantines every macvlan server without blocking.
func (m *Manager) quarantineAllLocked() {
	for _, id := range m.failAllLocked() {
		go m.quarantine(id)
	}
}

func (m *Manager) statePath() string {
	if m.StateDir == "" {
		return ""
	}
	return filepath.Join(m.StateDir, "macvlan.json")
}

func (m *Manager) loadLocked() persisted {
	p := persisted{Boxes: map[string]boxRecord{}}
	path := m.statePath()
	if path == "" {
		return p
	}
	b, err := os.ReadFile(path) //nolint:gosec // the daemon's own state file
	if err != nil || len(b) > 16<<20 {
		return p
	}
	if json.Unmarshal(b, &p) != nil {
		m.logger().Error("macvlan state unreadable; running macvlan servers are quarantined at reattach")
		m.fenced = true
		return persisted{Boxes: map[string]boxRecord{}}
	}
	if p.Boxes == nil {
		p.Boxes = map[string]boxRecord{}
	}
	return p
}

// persistLocked writes the verified state atomically (0600).
func (m *Manager) persistLocked() {
	path := m.statePath()
	if path == "" || !m.started {
		return
	}
	p := persisted{Boxes: map[string]boxRecord{}}
	if m.parent.verified {
		p.Parent = m.parent.expected
	}
	for id, r := range m.previous.Boxes {
		p.Boxes[id] = r
	}
	for id, b := range m.boxes {
		p.Boxes[id] = boxRecord{SandboxID: b.sandboxID, Dev: b.ns.ID().Dev, Ino: b.ns.ID().Ino, Guard: b.expected}
	}
	data, err := json.Marshal(p)
	if err == nil {
		// GA-11 (TASK-0231): fsynced before the rename, directory synced
		// after it; before, a crash could leave an empty state file.
		err = atomicfile.WriteFile(path, data, atomicfile.Options{Perm: 0o600})
	}
	if err != nil {
		m.logger().Warn("persisting the macvlan state failed", "error", err.Error())
	}
}
