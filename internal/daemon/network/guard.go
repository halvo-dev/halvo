package network

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/halvo/halvo/internal/shared/ids"
)

// Intervals of D14 and D42.
const (
	CheckInterval      = 10 * time.Second
	ResolveInterval    = time.Hour
	DisconnectDeadline = 5 * time.Second
	// CheckTimeout bounds one periodic check, and one repair after it.
	CheckTimeout = 30 * time.Second
)

// NetworkInfo is the observed Docker network.
type NetworkInfo struct {
	ID string
	// Own reports a network that halvod created.
	Own bool
	// Containers is the number of containers connected right now.
	Containers  int
	Driver      string
	BridgeName  string
	IPv4, IPv6  netip.Prefix
	GatewayIPv4 netip.Addr
	// MTU is the MTU option of the network, MTUSetting the setting it was created
	// for; 0 is Docker's default. They differ when Docker itself adds an MTU to
	// networks without one (default-network-opts).
	MTU, MTUSetting    uint32
	IPv6Enabled        bool
	ICC, IPMasquerade  bool
	Internal, Attached bool
}

// Docker is the Docker side of the bridge (implemented in runtime/docker).
type Docker interface {
	// Network returns the network by name, or nil if absent.
	Network(ctx context.Context, name string) (*NetworkInfo, error)
	CreateNetwork(ctx context.Context, name string, c Config) error
	// RemoveNetwork removes the network with this ID. Docker refuses it while a
	// container is connected.
	RemoveNetwork(ctx context.Context, id string) error
	// Subnets lists the subnets of every other Docker network.
	Subnets(ctx context.Context, except string) ([]netip.Prefix, error)
	// LocalNetworks lists the networks that are on this node only: all but those
	// of the drivers macvlan and ipvlan.
	LocalNetworks(ctx context.Context) ([]LocalNetwork, error)
	// Disconnect force-disconnects every container from the network and
	// returns how many were disconnected.
	Disconnect(ctx context.Context, name string) (int, error)
}

// LocalNetwork is a Docker network that is on this node only. Bridge is empty
// for a driver other than bridge.
type LocalNetwork struct {
	Name, Bridge string
	Subnets      []netip.Prefix
}

// NFT applies and lists the table (`nft -f -`, `nft -j list table inet halvo`).
type NFT interface {
	Apply(ctx context.Context, script string) error
	List(ctx context.Context) ([]byte, error)
}

// Locator is an NFT whose table is in a network namespace that Docker replaces
// when it restarts (SPEC-0017 D15).
type Locator interface {
	// Located fails unless the containers that Docker starts now are in the
	// namespace that Apply wrote to last.
	Located(ctx context.Context) error
}

// Quarantiner stops servers (stop method, kill at the stop timeout) and kills
// installers and fixups with network_unavailable (D42).
type Quarantiner interface {
	Quarantine(ctx context.Context)
}

// A verified kernel table with a failed durable checkpoint refuses starts,
// but is not evidence of firewall tampering and must not stop running servers.
var errCheckpoint = errors.New("network: firewall checkpoint failed")

// ErrOtherDocker is a Docker of another kind than the one that NFT writes for.
var ErrOtherDocker = errors.New("network: Docker is of another kind")

// errModeUnknown is a Docker that did not say of which kind it is. That proves
// no change.
var errModeUnknown = errors.New("network: the kind of Docker could not be read")

// Guard keeps the bridge and the table verified.
type Guard struct {
	Docker Docker
	NFT    NFT
	// Mode fails with ErrOtherDocker when Docker is not the kind that NFT writes
	// for. A Docker can be replaced behind its socket. Any other error means that
	// Docker did not say.
	Mode   func(ctx context.Context) error
	Config Config
	// ChooseIPv4 and ChooseIPv6: the operator set no subnet, so halvod may take
	// another range than the default for a new network. SaveSubnets keeps it.
	ChooseIPv4, ChooseIPv6 bool
	SaveSubnets            func(ctx context.Context, c SubnetChoice) error
	// Routes lists the host routes for overlap checks, without the ones of the
	// interface except.
	Routes func(except string) ([]netip.Prefix, error)
	// CustomNetworks are the names of the operator's networks that a server can
	// join (SPEC-0017 D4).
	CustomNetworks []string
	// Interface fails unless an interface is in halvod's network namespace, the
	// one that gets the table.
	Interface func(name string) error
	Resolve   func(ctx context.Context) ([]netip.Addr, error)
	Logger    *slog.Logger
	// OnApplied persists the verified snapshot under the table writer lock.
	OnApplied      func(string) error
	OnAccessStatus func(error)
	accessStatus   error
	// OnBridge reports every change of the state of the MTU, and the first one.
	OnBridge func(BridgeStatus)
	// RequireSettings gates starts until authenticated settings are applied.
	RequireSettings bool
	settingsReady   bool
	// Quarantine is set by the server manager.
	Quarantine Quarantiner
	// PanelKnown marks Config.PanelAddrs as a last known-good set (loaded
	// from durable state); without it a failed or empty first resolution
	// fails closed. OnResolved persists every successful resolution.
	PanelKnown bool
	OnResolved func([]netip.Addr)

	// applyMu serializes writing the table with reading it back and with
	// the periodic comparison, so a concurrent egress change never looks
	// like a deviation.
	applyMu sync.Mutex
	mu      sync.Mutex
	egress  map[string]Egress // desired rules by server ID (SPEC-0005 D48)
	access  []netip.AddrPort  // validated INPUT exceptions (SPEC-0007 D41)
	// egressGen counts changes of the desired rules; appliedGen is the
	// generation the last successful apply and read-back installed. They
	// differ while the table may still hold an earlier set (a stale SNAT
	// binding after a failed removal); Tick re-applies until they match.
	egressGen, appliedGen uint64
	// rewriting counts SetEgress/ClearEgress calls between their change of
	// the desired set and the end of their own rewrite; changed is closed
	// (and replaced) whenever verified, appliedGen or rewriting change.
	rewriting int
	changed   chan struct{}
	started   bool   // Start ran; egress changes apply at once
	expected  string // canonical listing after the last apply
	verified  bool
	fenced    bool // no container is on the bridge (quarantined, or the network is gone) and not verified since
	gateway   netip.Addr
	// starts holds container starts back while the network is recreated.
	starts StartGate
	// networkLock is held while the network is created or recreated. It guards
	// replacing (halvod removed the network and has no new one yet) and the
	// choice of the subnets, unsaved while the node does not keep it, and the
	// pairs of ranges that Docker refused.
	networkLock chan struct{}
	networkOnce sync.Once
	replacing   bool
	choice      SubnetChoice
	unsaved     bool
	refused     [][2]netip.Prefix
	subnets     SubnetState
	listed      bool // Docker listed its networks (Config.Networks)
	bridge      BridgeStatus
	bridgeKnown bool
	mtuFailed   mtuFailure
	// tableFault is why the last refresh could not write the table, empty if it did.
	tableFault string
}

func (g *Guard) logger() *slog.Logger {
	if g.Logger == nil {
		return slog.Default()
	}
	return g.Logger
}

// Network is the daemon's bridge and firewall as SPEC-0005 § Package APIs
// names it.
type Network = Guard

// Verified reports a verified table that also holds the current desired
// egress set (no change pending, SPEC-0005 D48).
func (g *Guard) Verified() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.verified && g.egressGen == g.appliedGen
}

// notifyLocked wakes every Require waiting for a state change; g.mu is held.
func (g *Guard) notifyLocked() {
	if g.changed != nil {
		close(g.changed)
	}
	g.changed = make(chan struct{})
}

// Gateway is the bridge's IPv4 gateway (node.gateway_ipv4), valid once
// verified.
func (g *Guard) Gateway() (netip.Addr, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if !g.verified || !g.gateway.IsValid() {
		return netip.Addr{}, ErrUnavailable
	}
	return g.gateway, nil
}

// Panel returns the panel's current addresses and port (the macvlan guard
// of SPEC-0013 D5, D23 uses the same resolution).
func (g *Guard) Panel() ([]netip.Addr, uint16) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.Config.PanelAddrs), g.Config.PanelPort
}

// State is the canonical table after the last apply, to persist as the
// next Start's previous state (it includes the egress chain, D48).
func (g *Guard) State() string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.expected
}

// SetBridgeMTU sets the desired MTU of the bridge. An existing bridge keeps the
// one it has, and servers go on with it, until Run can recreate the network.
func (g *Guard) SetBridgeMTU(mtu uint32) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.Config.MTU = mtu
}

// Require gates container creation, starts and installs: network_unavailable
// unless the table is verified and holds the current desired egress set. A
// change being written by a verified guard right now (a concurrent
// SetEgress or ClearEgress) is waited for, at most EgressTimeout; a pending
// change nobody is writing (after a failed rewrite) refuses until Tick has
// installed it, so no container starts while a stale SNAT rule may apply.
// The answer of a Locator is never an earlier one: Docker can have restarted
// since the last Tick.
func (g *Guard) Require() error {
	if err := g.requireVerified(); err != nil {
		return err
	}
	l, ok := g.NFT.(Locator)
	if !ok {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), EgressTimeout)
	defer cancel()
	if err := l.Located(ctx); err != nil {
		g.logger().Warn("the halvo firewall is not where Docker starts containers now; starts and installs are refused until it is written there", "error", err.Error())
		return ErrUnavailable
	}
	return nil
}

func (g *Guard) requireVerified() error {
	deadline := time.NewTimer(EgressTimeout)
	defer deadline.Stop()
	for {
		g.mu.Lock()
		if !g.verified || (g.RequireSettings && !g.settingsReady) {
			g.mu.Unlock()
			return ErrUnavailable
		}
		if g.egressGen == g.appliedGen {
			g.mu.Unlock()
			return nil
		}
		if g.rewriting == 0 {
			g.mu.Unlock()
			return ErrUnavailable
		}
		if g.changed == nil {
			g.changed = make(chan struct{})
		}
		wait := g.changed
		g.mu.Unlock()
		select {
		case <-wait:
		case <-deadline.C:
			return ErrUnavailable
		}
	}
}

// ensureNetwork creates the network or verifies an existing one. Any difference
// but the MTU fails closed and is never adopted or recreated (D-DOCK-05).
func (g *Guard) ensureNetwork(ctx context.Context) (*NetworkInfo, error) {
	unlock, err := g.lockNetwork(ctx)
	if err != nil {
		return nil, err
	}
	defer unlock()
	if g.Mode != nil {
		if err = g.Mode(ctx); errors.Is(err, ErrOtherDocker) {
			g.bridgeUnusable(err)
			return nil, err
		} else if err != nil {
			return nil, fmt.Errorf("%w: %w", errModeUnknown, err)
		}
	}
	n, err := g.Docker.Network(ctx, NetworkName)
	if err != nil {
		return nil, err
	}
	config := g.config()
	var passed []string
	if n != nil {
		config = g.adoptSubnets(n)
	} else {
		// The way back to a network that halvod itself removed stays open.
		if !g.replacing {
			config, passed, err = g.chooseSubnets(ctx)
		}
		if err == nil {
			c := config
			c.MTU = g.creationMTU(config.MTU)
			if n, err = g.create(ctx, c, 0); err != nil {
				err = g.creationRefused(config, err)
			}
		}
	}
	if err == nil {
		err = n.verify(config)
	}
	if err == nil {
		if len(passed) > 0 {
			g.logger().Warn("a default subnet of the halvo network is in use, so halvod created it with another one", "ipv4", config.IPv4.String(), "ipv6", config.IPv6.String(), "in_use", strings.Join(passed, "; "))
		}
		g.setSubnets(config)
		g.confirmSubnets(ctx, config)
	}
	// Docker may answer from another network namespace (a rootless Docker, a
	// proxy of its socket). The table would then be in this one and protect
	// nothing (S-15).
	if err == nil && g.Interface != nil {
		err = g.awaitBridge(ctx, config.Bridge)
	}
	if err != nil {
		if ctx.Err() == nil {
			g.bridgeUnusable(err)
		}
		return nil, err
	}
	g.setBridge(n)
	return n, nil
}

// BridgeWait bounds the wait for the interface of the bridge, bridgePoll is the
// time between two look-ups.
const (
	BridgeWait = 5 * time.Second
	bridgePoll = 100 * time.Millisecond
)

// awaitBridge looks for the interface by its name until it is there: Docker can
// answer for the network before it has made the interface, for example while the
// host starts. Meanwhile the guard is not verified, so nothing starts. A guard
// that has already quarantined does not wait; the next check looks again.
func (g *Guard) awaitBridge(ctx context.Context, name string) error {
	err := g.Interface(name)
	if err == nil {
		return nil
	}
	g.mu.Lock()
	wait := !g.started || !g.fenced
	g.mu.Unlock()
	if wait {
		g.setVerified(false, netip.Addr{})
		deadline, poll := time.NewTimer(BridgeWait), time.NewTicker(bridgePoll)
		defer deadline.Stop()
		defer poll.Stop()
		for wait {
			select {
			case <-ctx.Done():
				return ctx.Err() // proves no deviation
			case <-deadline.C:
				wait = false
			case <-poll.C:
				if err = g.Interface(name); err == nil {
					return nil
				}
			}
		}
	}
	return fmt.Errorf("network: the bridge %s of Docker's network halvo is not in the network namespace of halvod, so the firewall would protect nothing: %w", name, err)
}

// verify compares everything but the MTU with the configuration.
func (n *NetworkInfo) verify(config Config) error {
	if n.Driver != "bridge" || n.BridgeName != config.Bridge || !n.IPv4.IsValid() || !n.IPv6.IsValid() || !n.IPv6Enabled || !n.ICC || !n.IPMasquerade || n.Internal || !n.GatewayIPv4.IsValid() || !n.IPv4.Contains(n.GatewayIPv4) {
		return errors.New("network: an existing Docker network halvo has other settings; fix or remove it (halvod never adopts or recreates it)")
	}
	if n.IPv4 != config.IPv4 || n.IPv6 != config.IPv6 {
		return n.otherSubnets(config)
	}
	return nil
}

// check verifies the network and the table against the expected state.
func (g *Guard) check(ctx context.Context) error {
	if _, err := g.ensureNetwork(ctx); err != nil {
		return err
	}
	return g.checkTable(ctx)
}

// checkTable compares the table with the expected state.
func (g *Guard) checkTable(ctx context.Context) error {
	g.applyMu.Lock()
	defer g.applyMu.Unlock()
	listing, err := g.NFT.List(ctx)
	if err != nil {
		return err
	}
	current, err := Canonical(listing)
	if err != nil {
		return err
	}
	g.mu.Lock()
	expected := g.expected
	g.mu.Unlock()
	if expected == "" || current != expected {
		return errors.New("network: the inet halvo table deviates from the generated ruleset")
	}
	return nil
}

// apply writes the ruleset and records its read-back as the expected state.
func (g *Guard) apply(ctx context.Context) error {
	g.applyMu.Lock()
	defer g.applyMu.Unlock()
	g.mu.Lock()
	kept := g.access[:0]
	for _, ap := range g.access {
		if ap.Port() == g.Config.PanelPort && slices.Contains(g.Config.PanelAddrs, ap.Addr()) {
			continue
		}
		kept = append(kept, ap)
	}
	dropped := len(kept) != len(g.access)
	if dropped {
		g.access = kept
		g.egressGen++
	}
	egress, gen := g.egressSet()
	c := g.Config
	c.PanelAddrs = slices.Clone(c.PanelAddrs)
	c.PanelHere = panelHere(c.PanelAddrs)
	g.Config.PanelHere = c.PanelHere
	access := slices.Clone(g.access)
	// Include settings changes in the same generation as this snapshot.
	g.mu.Unlock()
	if dropped {
		g.ReportAccessStatus(ErrAccessProtected)
	}
	script, err := accessRuleset(c, egress, access)
	if err != nil {
		return err
	}
	if err = g.NFT.Apply(ctx, script); err != nil {
		return err
	}
	listing, err := g.NFT.List(ctx)
	if err != nil {
		return err
	}
	canonical, err := Canonical(listing)
	if err != nil {
		return err
	}
	if err = verifyListing(canonical, script, c); err != nil {
		return err
	}
	if err = verifyAccessListing(canonical, c, access); err != nil {
		return err
	}
	g.mu.Lock()
	g.expected = canonical
	if gen > g.appliedGen {
		g.appliedGen = gen
	}
	g.notifyLocked()
	g.mu.Unlock()
	if g.OnApplied != nil {
		if err = g.OnApplied(canonical); err != nil {
			return fmt.Errorf("%w: %w", errCheckpoint, err)
		}
	}
	return nil
}

// verifyListing checks the read-back against the generated script: every
// rule names the bridge, and the rule and chain counts match. It guards the
// first apply, which has no earlier expected state.
func verifyListing(canonical, script string, c Config) error {
	wantRules, wantChains := 0, 0
	for _, line := range strings.Split(script, "\n") {
		switch {
		case strings.HasPrefix(line, "\tchain "):
			wantChains++
		case strings.HasPrefix(line, "\t\ttype "):
		case strings.HasPrefix(line, "\t\t"):
			wantRules++
		}
	}
	gotRules, gotChains := 0, 0
	for _, line := range strings.Split(canonical, "\n") {
		switch {
		case strings.HasPrefix(line, "rule "):
			gotRules++
			if !strings.Contains(line, c.Bridge) {
				return errors.New("network: a rule does not match the bridge")
			}
		case strings.HasPrefix(line, "chain "):
			gotChains++
		}
	}
	if gotRules != wantRules || gotChains != wantChains {
		return errors.New("network: rule count differs after apply")
	}
	return nil
}

// egressSet snapshots desired egress rules and their generation with g.mu held.
func (g *Guard) egressSet() ([]Egress, uint64) {
	out := make([]Egress, 0, len(g.egress))
	for _, e := range g.egress {
		out = append(out, e)
	}
	return out, g.egressGen
}

// egressPending reports that the desired egress rules are not known to be
// installed.
func (g *Guard) egressPending() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.egressGen != g.appliedGen
}

// egressFailed fails closed after an egress rewrite that did not complete:
// the table may still hold a rule the plan no longer has (or lack one it
// has), so starts and installs are refused until Tick has applied and
// read back the desired set (SPEC-0005 D48; a stale SNAT must never apply
// to a container that reuses the address).
func (g *Guard) egressFailed(err error) {
	g.setVerified(false, netip.Addr{})
	g.logger().Error("rewriting the halvo egress rules failed; starts refused until the derived set is installed", "error", err.Error())
}

// SetEgress makes the server's container egress leave from egress
// (SPEC-0005 D10, D48): container is the container's bridge address of the
// primary's family, egress the primary's concrete address of the same
// family. The rule replaces an earlier one of the server (a Docker restart
// can change the container address) and becomes part of the derived,
// verified table. Before Start the rule is only recorded and Start applies
// the whole set; afterwards the table is rewritten and read back at once,
// and a guard that is not verified refuses with network_unavailable.
func (g *Guard) SetEgress(serverID string, container, egress netip.Addr) error {
	if !ids.Valid(ids.Server, serverID) {
		return errors.New("network: invalid server ID")
	}
	g.mu.Lock()
	if err := ValidateEgress(g.Config, container, egress); err != nil {
		g.mu.Unlock()
		return err
	}
	for id, e := range g.egress {
		if id != serverID && e.Container == container {
			g.mu.Unlock()
			return errors.New("network: the container address has an egress rule of another server")
		}
	}
	if g.started && !g.verified {
		g.mu.Unlock()
		return ErrUnavailable
	}
	if g.egress == nil {
		g.egress = map[string]Egress{}
	}
	previous, had := g.egress[serverID]
	next := Egress{ServerID: serverID, Container: container, Egress: egress}
	if had && previous == next {
		g.mu.Unlock()
		return nil
	}
	g.egress[serverID] = next
	g.egressGen++
	started := g.started
	if started {
		g.rewriting++
	}
	g.mu.Unlock()
	if !started {
		return nil
	}
	defer g.doneRewriting()
	if err := g.reapply(); err != nil {
		// The start fails: the rule leaves the desired set again, and the
		// table (which may or may not hold it) is reconciled by Tick.
		g.mu.Lock()
		if g.egress[serverID] == next {
			if had {
				g.egress[serverID] = previous
			} else {
				delete(g.egress, serverID)
			}
			g.egressGen++
		}
		g.mu.Unlock()
		g.egressFailed(err)
		return fmt.Errorf("%w: applying the egress rule failed", ErrUnavailable)
	}
	return nil
}

// ClearEgress removes the server's egress rule (its container stopped or
// was removed). After Start a verified guard rewrites the table at once.
// The rule always leaves the desired set: when the rewrite fails, or the
// guard is not verified, the guard stays (or becomes) unverified and Tick
// re-applies until the table no longer holds it. A repeated call while a
// removal is pending retries it; with nothing pending it is a no-op.
func (g *Guard) ClearEgress(serverID string) error {
	g.mu.Lock()
	_, had := g.egress[serverID]
	if had {
		delete(g.egress, serverID)
		g.egressGen++
	}
	pending := g.egressGen != g.appliedGen
	apply := pending && g.started && g.verified
	if apply {
		g.rewriting++
	}
	g.mu.Unlock()
	if !apply {
		return nil
	}
	defer g.doneRewriting()
	if err := g.reapply(); err != nil {
		g.egressFailed(err)
		return fmt.Errorf("%w: removing the egress rule failed", ErrUnavailable)
	}
	return nil
}

func (g *Guard) doneRewriting() {
	g.mu.Lock()
	g.rewriting--
	g.notifyLocked()
	g.mu.Unlock()
}

// EgressTimeout bounds one egress rewrite (check, apply, read-back).
const EgressTimeout = 10 * time.Second

// reapply rewrites the table for an egress change. The table is checked
// first: a deviation is never healed by an egress change (it stays for the
// periodic check to quarantine, SPEC-0002 D42).
func (g *Guard) reapply() error {
	ctx, cancel := context.WithTimeout(context.Background(), EgressTimeout)
	defer cancel()
	if err := g.check(ctx); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return err
	}
	err := g.apply(ctx)
	if err != nil && ctx.Err() != nil {
		return ctx.Err()
	}
	return err
}

// Start runs the startup sequence before any container is reattached: the
// existing table is compared with the persisted expectation of the last run
// (previous); a missing table, a deviation or a failure quarantines (a
// deviation made while the daemon was down is handled here). Then the
// network is ensured, the ruleset applied and verified. It returns the
// canonical state to persist for the next start.
//
// quarantined reports that containers were disconnected at start; the caller
// then stops servers and kills installers once the actors run (D42).
func (g *Guard) Start(ctx context.Context, previous string) (state string, quarantined bool, err error) {
	defer func() {
		g.mu.Lock()
		g.started = true
		g.mu.Unlock()
	}()
	if previous != "" {
		listing, lerr := g.NFT.List(ctx)
		current, cerr := Canonical(listing)
		if lerr != nil || cerr != nil || current != previous {
			g.logger().Error("halvo firewall deviated while the daemon was down; quarantining before reattach")
			g.quarantine(ctx)
			quarantined = true
		}
	}
	if err = g.refresh(ctx); err != nil {
		if errors.Is(err, errCheckpoint) {
			g.egressFailed(err)
			return "", quarantined, err
		}
		// Any failed start check — a deviating network, a table that cannot
		// be applied or verified, an unknown panel address — fails closed
		// before reattach: running containers are disconnected and stopped.
		g.logger().Error("halvo bridge or firewall not verified at start; quarantining", "error", err.Error())
		if !quarantined {
			g.quarantine(ctx)
			quarantined = true
		}
		return "", quarantined, err
	}
	// Before the servers of a node that just booted take the network.
	g.followMTU(ctx)
	g.mu.Lock()
	defer g.mu.Unlock()
	if !g.verified {
		return "", quarantined, ErrUnavailable
	}
	return g.expected, quarantined, nil
}

func (g *Guard) refresh(ctx context.Context) error {
	if err := g.resolve(ctx); err != nil {
		return err
	}
	if _, err := g.ensureNetwork(ctx); err != nil {
		return err
	}
	if _, err := g.listNetworks(ctx); err != nil {
		return err
	}
	// The desired egress set may change while the table is written (a
	// concurrent ClearEgress of an unverified guard records only): the
	// guard becomes verified only when the generation it installed is still
	// the desired one, otherwise it writes again (review X1).
	for range refreshAttempts {
		err := g.apply(ctx)
		if err == nil || (ctx.Err() == nil && !interrupted(err)) {
			g.tableResult(err)
		}
		if err != nil {
			return err
		}
		// The network may be another one by now, with another gateway.
		n, err := g.ensureNetwork(ctx)
		if err != nil {
			return err
		}
		if err = g.checkTable(ctx); err != nil {
			return err
		}
		if g.commitVerified(n.GatewayIPv4) {
			return nil
		}
	}
	return errors.New("network: the egress set kept changing while the table was written")
}

// refreshAttempts bounds the rewrites of one refresh under concurrent
// egress changes.
const refreshAttempts = 3

// commitVerified marks the guard verified if the installed egress
// generation is the desired one, atomically with that comparison.
func (g *Guard) commitVerified(gateway netip.Addr) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.appliedGen != g.egressGen {
		return false
	}
	g.verified, g.fenced = true, false
	if gateway.IsValid() {
		g.gateway = gateway
	}
	g.notifyLocked()
	return true
}

// listNetworks reads the other networks of Docker and reports whether the rules
// for them change. If Docker does not list them, the last answer counts.
func (g *Guard) listNetworks(ctx context.Context) (changed bool, err error) {
	list, err := g.Docker.LocalNetworks(ctx)
	if err != nil {
		g.mu.Lock()
		listed := g.listed
		g.mu.Unlock()
		if !listed || ctx.Err() != nil {
			return false, fmt.Errorf("network: the networks of Docker: %w", err)
		}
		g.logger().Warn("Docker does not list its networks; the rules for them stay as they are", "error", err.Error())
		return false, nil
	}
	var networks []netip.Prefix
	var bridges []string
	for _, n := range list {
		if n.Name == NetworkName {
			continue
		}
		for _, p := range n.Subnets {
			if p = p.Masked(); validNetwork(p) {
				networks = append(networks, p)
			}
		}
		if slices.Contains(g.CustomNetworks, n.Name) && validBridge(n.Bridge) {
			bridges = append(bridges, n.Bridge)
		}
	}
	slices.SortFunc(networks, netip.Prefix.Compare)
	slices.Sort(bridges)
	g.mu.Lock()
	defer g.mu.Unlock()
	changed = !slices.Equal(networks, g.Config.Networks) || !slices.Equal(bridges, g.Config.Bridges)
	g.Config.Networks, g.Config.Bridges, g.listed = networks, bridges, true
	return changed, nil
}

// resolve re-resolves the panel. A failed or empty answer keeps the last
// known-good addresses; with none known it fails closed (S-15).
func (g *Guard) resolve(ctx context.Context) error {
	if g.Resolve == nil {
		return nil
	}
	addrs, err := g.Resolve(ctx)
	if err == nil && len(addrs) > 0 {
		g.mu.Lock()
		g.Config.PanelAddrs = addrs
		g.PanelKnown = true
		g.mu.Unlock()
		if g.OnResolved != nil {
			g.OnResolved(addrs)
		}
		return nil
	}
	g.mu.Lock()
	known := g.PanelKnown
	g.mu.Unlock()
	if !known {
		return fmt.Errorf("%w: the panel address could not be resolved and no earlier address is known", ErrUnavailable)
	}
	g.logger().Warn("panel address resolution failed; keeping the last known-good addresses")
	return nil
}

func (g *Guard) setVerified(v bool, gateway netip.Addr) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.verified = v
	if v {
		g.fenced = false
	}
	if gateway.IsValid() {
		g.gateway = gateway
	}
	g.notifyLocked()
}

// quarantine disconnects every container from the bridge within 5 s, then
// stops servers and kills installers and fixups (D42).
func (g *Guard) quarantine(ctx context.Context) {
	g.setVerified(false, netip.Addr{})
	g.mu.Lock()
	g.fenced = true
	g.mu.Unlock()
	dctx, cancel := context.WithTimeout(ctx, DisconnectDeadline)
	n, err := g.Docker.Disconnect(dctx, NetworkName)
	cancel()
	if err != nil {
		g.logger().Error("quarantine: disconnecting containers from the halvo bridge failed", "error", err.Error())
	} else {
		g.logger().Error("quarantine: containers disconnected from the halvo bridge", "containers", n)
	}
	if g.Quarantine != nil {
		g.Quarantine.Quarantine(ctx)
	}
}

// Tick runs one periodic check: a deviation or a missing nft quarantines and
// re-applies; refuses starts until a check succeeds. Panel addresses are
// re-resolved when resolve is true. Interrupted observations refuse starts and
// retry without quarantining a node whose rules were not proven to deviate.
func (g *Guard) Tick(ctx context.Context, resolve bool) {
	err := bounded(ctx, func(ctx context.Context) error { return g.verify(ctx, resolve) })
	if err == nil {
		return
	}
	if ctx.Err() != nil || interrupted(err) {
		// An incomplete observation proves no deviation. Refuse starts and
		// retry on the next tick; do not stop or disconnect running servers.
		g.egressFailed(err)
		g.ReportAccessStatus(ErrUnavailable)
		return
	}
	if errors.Is(err, errCheckpoint) {
		g.egressFailed(err)
		return
	}
	g.mu.Lock()
	fenced := g.fenced
	g.mu.Unlock()
	if g.Verified() || !fenced {
		g.logger().Error("halvo bridge or firewall deviates; quarantining", "error", err.Error())
		g.quarantine(ctx)
	}
	if rerr := bounded(ctx, g.refresh); rerr != nil {
		g.logger().Error("re-applying the halvo firewall failed; starts and installs stay refused", "error", rerr.Error())
	}
}

// bounded runs f for at most CheckTimeout. A command that the end of the time
// killed counts as interrupted, whatever it reports.
func bounded(ctx context.Context, f func(context.Context) error) error {
	ctx, cancel := context.WithTimeout(ctx, CheckTimeout)
	defer cancel()
	err := f(ctx)
	if err != nil && ctx.Err() != nil {
		return ctx.Err()
	}
	return err
}

// verify is the check of a Tick, with a new resolution of the panel if resolve
// is true, and the way back for a guard that is not verified.
func (g *Guard) verify(ctx context.Context, resolve bool) error {
	if err := g.check(ctx); err != nil {
		return err
	}
	g.mu.Lock()
	old := slices.Clone(g.Config.PanelAddrs)
	g.mu.Unlock()
	if resolve && g.Resolve != nil {
		_ = g.resolve(ctx) // after a failure the addresses are the ones of before
	}
	g.mu.Lock()
	changed := !slices.Equal(old, g.Config.PanelAddrs) || g.Config.PanelHere != panelHere(g.Config.PanelAddrs)
	g.mu.Unlock()
	others, err := g.listNetworks(ctx)
	if err != nil {
		return err
	}
	if changed || others {
		// A changed panel address, or one that came to this node or left it, is
		// a configuration change, not a deviation: apply and verify. So is
		// another Docker network.
		if err := g.refresh(ctx); err != nil {
			return err
		}
	}
	if g.Verified() && !g.egressPending() {
		return nil
	}
	err = g.refresh(ctx)
	if err == nil {
		g.logger().Info("halvo bridge and firewall verified again")
	}
	return err
}

func interrupted(err error) bool {
	var timeout interface{ Timeout() bool }
	return errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, errModeUnknown) || (errors.As(err, &timeout) && timeout.Timeout())
}

// Run ticks every CheckInterval, re-resolves the panel hourly and recreates the
// network for another MTU once no container uses it.
func (g *Guard) Run(ctx context.Context) {
	ticker := time.NewTicker(CheckInterval)
	defer ticker.Stop()
	last := time.Now()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-ticker.C:
			resolve := now.Sub(last) >= ResolveInterval
			if resolve {
				last = now
			}
			g.Tick(ctx, resolve)
			g.followMTU(ctx)
		}
	}
}
