package network

import (
	"context"
	"errors"
	"net/netip"
	"time"
)

// This file takes the MTU of the node settings to the halvo network
// (TASK-0675). Docker cannot change the MTU of a network, so halvod removes its
// own network and creates it again while no container uses it. That is the only
// difference it may resolve itself (SPEC-0002 D14); any other one still fails
// closed. The rules of the table match the bridge by its name, so they are in
// place before, while and after the bridge is gone (S-15).

// BridgeState says what holds back the MTU of the node settings, or the servers.
type BridgeState string

const (
	// BridgeCurrent: the network has the MTU of the settings.
	BridgeCurrent BridgeState = ""
	// BridgeWaiting: the network is recreated once no container uses it.
	BridgeWaiting BridgeState = "waiting"
	// BridgeForeign: halvod did not create the network and leaves it alone.
	BridgeForeign BridgeState = "foreign"
	// BridgeFailed: the network cannot get this MTU, for the Reason. It keeps the
	// one it has, and halvod tries again after BridgeRetry.
	BridgeFailed BridgeState = "failed"
	// BridgeUnusable: there is no network, or one with other settings, or its
	// table cannot be written, for the Reason. No server starts, and there is no
	// MTU to speak of.
	BridgeUnusable BridgeState = "unusable"
)

// BridgeStatus compares the halvo network with the node settings. An MTU of 0 is
// Docker's default.
type BridgeStatus struct {
	State     BridgeState
	MTU, Want uint32
	Reason    string // of BridgeFailed and BridgeUnusable
}

const (
	// BridgeRetry is the time between two attempts at an MTU that failed.
	BridgeRetry = 10 * time.Minute
	// networkStep bounds each step of a creation or recreation.
	networkStep = 10 * time.Second
)

// mtuFailure is an MTU that the network could not get.
type mtuFailure struct {
	mtu    uint32
	retry  time.Time // when to try it again; zero without a failure
	reason string
}

func (f mtuFailure) of(mtu uint32) bool { return !f.retry.IsZero() && f.mtu == mtu }

// Bridge is the state of the network as of the last check; ok is false before the
// first one.
func (g *Guard) Bridge() (s BridgeStatus, ok bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.bridge, g.bridgeKnown
}

// setBridge records the state for the network n, which servers may use once it
// has its table. The caller holds the network lock.
func (g *Guard) setBridge(n *NetworkInfo) {
	g.replacing = false
	g.mu.Lock()
	if g.tableFault != "" {
		s := BridgeStatus{State: BridgeUnusable, Want: g.Config.MTU, Reason: g.tableFault}
		g.mu.Unlock()
		g.reportBridge(s)
		return
	}
	s := BridgeStatus{MTU: n.MTU, Want: g.Config.MTU}
	switch {
	case n.MTUSetting == s.Want:
		g.mtuFailed = mtuFailure{}
	case !n.Own:
		s.State = BridgeForeign
	case g.mtuFailed.of(s.Want):
		s.State, s.Reason = BridgeFailed, g.mtuFailed.reason
	default:
		s.State = BridgeWaiting
	}
	g.mu.Unlock()
	if g.reportBridge(s) && s.State != BridgeCurrent {
		g.logger().Warn("the halvo network does not have the MTU of the node settings", "state", string(s.State), "mtu", s.MTU, "want", s.Want)
	}
}

// bridgeUnusable records that there is no network for the servers. The next check
// that finds or creates one clears it.
func (g *Guard) bridgeUnusable(err error) {
	reason, fix := reasonOf(err)
	g.mu.Lock()
	g.subnets = SubnetState{Fix: fix}
	g.mu.Unlock()
	g.reportBridge(BridgeStatus{State: BridgeUnusable, Want: g.config().MTU, Reason: reason})
}

// tableResult records whether the table could be written. Without it no server
// starts, whatever the network is like. The check of the network that follows a
// written table clears the state.
func (g *Guard) tableResult(err error) {
	g.mu.Lock()
	g.tableFault = ""
	if err != nil {
		g.tableFault = err.Error()
	}
	g.mu.Unlock()
	if err != nil {
		g.reportBridge(BridgeStatus{State: BridgeUnusable, Want: g.config().MTU, Reason: err.Error()})
	}
}

// reasonOf takes the fix from an error about the subnets.
func reasonOf(err error) (reason, fix string) {
	var subnets *SubnetError
	if errors.As(err, &subnets) {
		return "network: " + subnets.Problem, subnets.Fix
	}
	return err.Error(), ""
}

// reportBridge records s and reports whether it is new.
func (g *Guard) reportBridge(s BridgeStatus) (changed bool) {
	g.mu.Lock()
	changed = s != g.bridge || !g.bridgeKnown
	g.bridge, g.bridgeKnown = s, true
	g.mu.Unlock()
	if changed && g.OnBridge != nil {
		g.OnBridge(s)
	}
	return changed
}

// lockNetwork keeps the checks from creating the network while it is recreated.
func (g *Guard) lockNetwork(ctx context.Context) (unlock func(), err error) {
	g.networkOnce.Do(func() { g.networkLock = make(chan struct{}, 1) })
	select {
	case g.networkLock <- struct{}{}:
		return func() { <-g.networkLock }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (g *Guard) config() Config {
	g.mu.Lock()
	defer g.mu.Unlock()
	c := g.Config
	c.PanelAddrs = append([]netip.Addr(nil), c.PanelAddrs...)
	return c
}

// unused reports a verified guard whose table has no rule of a container.
func (g *Guard) unused() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.verified && g.egressGen == g.appliedGen && len(g.egress) == 0
}

// followMTU recreates the halvo network for the MTU of the settings, if that is
// possible right now. Container starts wait meanwhile.
func (g *Guard) followMTU(ctx context.Context) {
	g.mu.Lock()
	state, retry := g.bridge.State, g.mtuFailed.retry
	g.mu.Unlock()
	if state != BridgeWaiting && (state != BridgeFailed || time.Now().Before(retry)) {
		return
	}
	unlock, err := g.lockNetwork(ctx)
	if err != nil {
		return
	}
	defer unlock()
	release, ok := g.starts.Hold()
	if !ok {
		return
	}
	defer release()
	if g.unused() {
		g.recreate(ctx)
	}
}

// recreate replaces the network. The network lock and the starts are held.
//
// Docker binds a container to the ID of its network with the first start, also
// if that fails after the network was connected, and could not start it again. One
// that was never connected finds the new network by its name. The server actor
// therefore creates a container for every start, install and fixup, and starts it
// once. The exception is an installer whose start Docker did not answer in time:
// it is started again if it does not run. If the network was replaced in between,
// Docker can refuse that, and the installation fails and can be repeated.
func (g *Guard) recreate(ctx context.Context) {
	c := g.config()
	n, err := g.Docker.Network(ctx, NetworkName)
	if err != nil || n == nil || n.verify(c) != nil {
		return // for the next check
	}
	if !n.Own || n.Containers > 0 || n.MTUSetting == c.MTU {
		g.setBridge(n)
		return
	}
	if g.checkTable(ctx) != nil {
		return // the next check quarantines
	}
	// halvod finishes what it begins here, also when it is stopping.
	ctx = context.WithoutCancel(ctx)
	// A route of a VPN that came after the network stops no server, but it stops
	// a new network: whatever can refuse that one is checked before this one goes.
	if err = step(ctx, func(ctx context.Context) error { return g.checkSubnets(ctx, c, c.Bridge) }); err != nil {
		g.mtuFails(c.MTU, err)
		g.setBridge(n)
		return
	}
	if err = step(ctx, func(ctx context.Context) error { return g.Docker.RemoveNetwork(ctx, n.ID) }); err != nil {
		// Docker refused, or its answer is lost: what it has now counts.
		left, lerr := g.look(ctx)
		if lerr != nil {
			g.bridgeLost(errors.Join(err, lerr))
			return
		}
		if left != nil {
			if left.Containers == 0 {
				g.mtuFails(c.MTU, err)
			}
			g.setBridge(left)
			return
		}
	}
	g.replacing = true
	left, err := g.create(ctx, c, n.MTUSetting)
	if err == nil {
		err = left.verify(c)
	}
	// As in ensureNetwork: without the interface here the table protects nothing.
	if err == nil && g.Interface != nil {
		err = g.Interface(c.Bridge)
	}
	if err == nil {
		err = step(ctx, g.checkTable)
	}
	if err != nil {
		g.bridgeLost(err)
		return
	}
	g.mu.Lock()
	g.gateway = left.GatewayIPv4
	g.mu.Unlock()
	g.setBridge(left)
	if left.MTUSetting == c.MTU {
		g.logger().Info("recreated the halvo network for the MTU of the node settings", "mtu", left.MTU)
	}
}

func step(ctx context.Context, f func(context.Context) error) error {
	ctx, cancel := context.WithTimeout(ctx, networkStep)
	defer cancel()
	return f(ctx)
}

// look returns the network that Docker has now, nil for none.
func (g *Guard) look(ctx context.Context) (n *NetworkInfo, err error) {
	err = step(ctx, func(ctx context.Context) (err error) {
		n, err = g.Docker.Network(ctx, NetworkName)
		return err
	})
	return n, err
}

// create creates the missing network with the MTU of c or, if that fails, with
// fallback: a working network comes first. Subnets that overlap have nothing to do
// with the MTU. A network that exists counts, also
// when the answer to its creation is lost.
func (g *Guard) create(ctx context.Context, c Config, fallback uint32) (*NetworkInfo, error) {
	for {
		err := step(ctx, func(ctx context.Context) error { return g.Docker.CreateNetwork(ctx, NetworkName, c) })
		n, lerr := g.look(ctx)
		if lerr == nil && n != nil {
			return n, nil
		}
		if err = errors.Join(err, lerr); err == nil {
			err = errors.New("network: created network not found")
		}
		if c.MTU == fallback || ctx.Err() != nil || poolOverlaps(err) {
			return nil, err
		}
		g.mtuFails(c.MTU, err)
		c.MTU = fallback
	}
}

// creationMTU is the MTU for a missing network: Docker's default after a failure
// with the one of the settings.
func (g *Guard) creationMTU(want uint32) uint32 {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.mtuFailed.of(want) {
		return 0
	}
	return want
}

// mtuFails keeps halvod from trying mtu again before BridgeRetry.
func (g *Guard) mtuFails(mtu uint32, err error) {
	reason, _ := reasonOf(err) // the network that is there keeps its subnets
	g.mu.Lock()
	g.mtuFailed = mtuFailure{mtu: mtu, retry: time.Now().Add(BridgeRetry), reason: reason}
	g.mu.Unlock()
	g.logger().Error("the halvo network cannot get the MTU of the node settings", "want", mtu, "error", reason)
}

// bridgeLost refuses starts after a recreation that left no verified network.
// No container was on the bridge, so there is nothing to quarantine, and servers
// in other networks go on. The next check creates the network again.
func (g *Guard) bridgeLost(err error) {
	g.setVerified(false, netip.Addr{})
	g.mu.Lock()
	g.fenced = true
	g.mu.Unlock()
	g.bridgeUnusable(err)
	g.logger().Error("the halvo network is gone after recreating it; starts are refused until a check succeeds", "error", err)
}
