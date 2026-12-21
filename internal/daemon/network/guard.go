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
)

// NetworkInfo is the observed Docker network.
type NetworkInfo struct {
	Driver             string
	BridgeName         string
	IPv4, IPv6         netip.Prefix
	GatewayIPv4        netip.Addr
	MTU                uint32
	IPv6Enabled        bool
	ICC, IPMasquerade  bool
	Internal, Attached bool
}

// Docker is the Docker side of the bridge (implemented in runtime/docker).
type Docker interface {
	// Network returns the network by name, or nil if absent.
	Network(ctx context.Context, name string) (*NetworkInfo, error)
	CreateNetwork(ctx context.Context, name string, c Config) error
	// Subnets lists the subnets of every other Docker network.
	Subnets(ctx context.Context, except string) ([]netip.Prefix, error)
	// Disconnect force-disconnects every container from the network and
	// returns how many were disconnected.
	Disconnect(ctx context.Context, name string) (int, error)
}

// NFT applies and lists the table (`nft -f -`, `nft -j list table inet halvo`).
type NFT interface {
	Apply(ctx context.Context, script string) error
	List(ctx context.Context) ([]byte, error)
}

// Quarantiner stops servers (stop method, kill at the stop timeout) and kills
// installers and fixups with network_unavailable (D42).
type Quarantiner interface {
	Quarantine(ctx context.Context)
}

// A verified kernel table with a failed durable checkpoint refuses starts,
// but is not evidence of firewall tampering and must not stop running servers.
var errCheckpoint = errors.New("network: firewall checkpoint failed")

// Guard keeps the bridge and the table verified.
type Guard struct {
	Docker  Docker
	NFT     NFT
	Config  Config
	Routes  func() ([]netip.Prefix, error) // host routes, for overlap checks
	Resolve func(ctx context.Context) ([]netip.Addr, error)
	Logger  *slog.Logger
	// OnApplied persists the verified snapshot under the table writer lock.
	OnApplied      func(string) error
	OnAccessStatus func(error)
	accessStatus   error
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
	fenced    bool // containers were quarantined and not verified since
	gateway   netip.Addr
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

// SetBridgeMTU supplies the desired MTU for a missing bridge. An existing
// bridge is checked at settings acknowledgement and is never replaced here.
func (g *Guard) SetBridgeMTU(mtu uint32) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.Config.MTU != mtu {
		g.Config.MTU = mtu
		g.settingsReady = false
		g.notifyLocked()
	}
}

// Require gates container creation, starts and installs: network_unavailable
// unless the table is verified and holds the current desired egress set. A
// change being written by a verified guard right now (a concurrent
// SetEgress or ClearEgress) is waited for, at most EgressTimeout; a pending
// change nobody is writing (after a failed rewrite) refuses until Tick has
// installed it, so no container starts while a stale SNAT rule may apply.
func (g *Guard) Require() error {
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

func overlaps(a, b netip.Prefix) bool { return a.Overlaps(b) }

// ensureNetwork creates the network or verifies an existing one; any
// difference fails closed and is never adopted or recreated (D-DOCK-05).
func (g *Guard) ensureNetwork(ctx context.Context) (*NetworkInfo, error) {
	g.mu.Lock()
	config := g.Config
	config.PanelAddrs = slices.Clone(config.PanelAddrs)
	g.mu.Unlock()
	n, err := g.Docker.Network(ctx, NetworkName)
	if err != nil {
		return nil, err
	}
	if n == nil {
		others, err := g.Docker.Subnets(ctx, NetworkName)
		if err != nil {
			return nil, err
		}
		if g.Routes != nil {
			routes, err := g.Routes()
			if err != nil {
				return nil, err
			}
			others = append(others, routes...)
		}
		for _, o := range others {
			if overlaps(o, config.IPv4) || overlaps(o, config.IPv6) {
				return nil, errors.New("network: the halvo subnets overlap a host route or another Docker network")
			}
		}
		if err = g.Docker.CreateNetwork(ctx, NetworkName, config); err != nil {
			return nil, err
		}
		if n, err = g.Docker.Network(ctx, NetworkName); err != nil || n == nil {
			return nil, errors.New("network: created network not found")
		}
	}
	if n.Driver != "bridge" || n.BridgeName != config.Bridge || n.IPv4 != config.IPv4 || n.IPv6 != config.IPv6 || !n.IPv6Enabled || !n.ICC || !n.IPMasquerade || n.Internal || !n.GatewayIPv4.IsValid() || !config.IPv4.Contains(n.GatewayIPv4) {
		return nil, errors.New("network: an existing Docker network halvo has other settings; fix or remove it (halvod never adopts or recreates it)")
	}
	return n, nil
}

// check verifies the network and the table against the expected state.
func (g *Guard) check(ctx context.Context) error {
	if _, err := g.ensureNetwork(ctx); err != nil {
		return err
	}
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
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.expected, quarantined, nil
}

func (g *Guard) refresh(ctx context.Context) error {
	if err := g.resolve(ctx); err != nil {
		return err
	}
	n, err := g.ensureNetwork(ctx)
	if err != nil {
		return err
	}
	// The desired egress set may change while the table is written (a
	// concurrent ClearEgress of an unverified guard records only): the
	// guard becomes verified only when the generation it installed is still
	// the desired one, otherwise it writes again (review X1).
	for range refreshAttempts {
		if err = g.apply(ctx); err != nil {
			return err
		}
		if err = g.check(ctx); err != nil {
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
	err := g.check(ctx)
	if err == nil && resolve && g.Resolve != nil {
		g.mu.Lock()
		old := slices.Clone(g.Config.PanelAddrs)
		g.mu.Unlock()
		rerr := g.resolve(ctx)
		g.mu.Lock()
		changed := !slices.Equal(old, g.Config.PanelAddrs)
		g.mu.Unlock()
		if rerr == nil && changed {
			// A changed panel address is a configuration change, not a
			// deviation: apply and verify.
			err = g.refresh(ctx)
		}
	}
	if err == nil {
		if !g.Verified() || g.egressPending() {
			if err = g.refresh(ctx); err == nil {
				g.logger().Info("halvo bridge and firewall verified again")
			}
		}
		if err == nil {
			return
		}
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
	if rerr := g.refresh(ctx); rerr != nil {
		g.logger().Error("re-applying the halvo firewall failed; starts and installs stay refused", "error", rerr.Error())
	}
}

func interrupted(err error) bool {
	var timeout interface{ Timeout() bool }
	return errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &timeout) && timeout.Timeout())
}

// Run ticks every CheckInterval and re-resolves the panel hourly.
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
		}
	}
}
