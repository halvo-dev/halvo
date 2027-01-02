package macvlan

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"strings"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/network"
	"github.com/halvo/halvo/internal/daemon/runtime"
)

// The network mode CUSTOM (SPEC-0017 D4): a server joins a Docker network of
// the operator behind the same sandbox and guard as in the macvlan mode. The
// guard is in the network namespace of the server, so it holds for every
// driver. The daemon uses only networks that its --custom-network list names,
// and never creates, changes or removes one.

// ErrModeUnavailable is network_mode_unavailable: the node does not offer the
// network, or its settings do not fit the server.
const ErrModeUnavailable Code = "network_mode_unavailable"

// MaxCustomNetworks bounds the --custom-network list, as the contract does the
// report (NodeRuntimeReport.custom_networks).
const MaxCustomNetworks = 32

// CustomNetwork is an operator's network that passed checkCustom.
type CustomNetwork struct {
	Name, ID, Driver string
	Subnet           netip.Prefix
	Gateway          netip.Addr
	// Range holds the addresses of servers with the drivers macvlan and
	// ipvlan; without an ip_range it is the subnet.
	Range netip.Prefix
}

// Bridged reports a network in which Docker assigns the address and the sandbox
// publishes the server's ports.
func (c CustomNetwork) Bridged() bool { return c.Driver == "bridge" }

// Address checks the address of a ServerSpec.network against the network. None
// is right for a bridge.
func (c CustomNetwork) Address(n *daemonv1.ServerNetwork, host []netip.Addr) (netip.Addr, error) {
	if c.Bridged() {
		if n.GetAddressV4() != "" || n.GetGateway() != "" {
			return netip.Addr{}, fmt.Errorf("%w: a bridge network assigns the address itself", ErrModeUnavailable)
		}
		return netip.Addr{}, nil
	}
	a, err := netip.ParseAddr(n.GetAddressV4())
	if err != nil || !a.Is4() || a.String() != n.GetAddressV4() || !c.Range.Contains(a) || !hostOf(c.Subnet, a) || a == c.Gateway || n.GetGateway() != c.Gateway.String() {
		return netip.Addr{}, fmt.Errorf("%w: the address or gateway does not fit the network", ErrModeUnavailable)
	}
	if slices.Contains(host, a) {
		return netip.Addr{}, fmt.Errorf("%w: the address belongs to the host", ErrModeUnavailable)
	}
	return a, nil
}

// checkCustom applies the rules for an operator's network to what Docker
// reports for name.
func checkCustom(name string, n *NetworkInfo) (CustomNetwork, error) {
	bad := func(why string) (CustomNetwork, error) {
		return CustomNetwork{}, fmt.Errorf("%w: %s", ErrModeUnavailable, why)
	}
	switch {
	case !network.ValidCustomName(name) || network.ReservedName(name):
		return bad("the name is reserved or invalid")
	case n == nil:
		return bad("Docker has no network of this name")
	case n.Name != name || n.ID == "": // Docker also finds a network by a part of its ID
		return bad("Docker answers with another network")
	case n.Labels[labelNetwork] != "" || n.Bridge == network.BridgeName:
		return bad("the network belongs to Halvo")
	case n.Driver != "bridge" && n.Driver != "macvlan" && n.Driver != "ipvlan":
		return bad("the driver is not bridge, macvlan or ipvlan")
	case n.Scope != "local":
		return bad("the network is not local to this node")
	case !n.Subnet.IsValid() || !n.Subnet.Addr().Is4() || n.Subnet != n.Subnet.Masked() || n.Subnet.Bits() < 8 || n.Subnet.Bits() > 30:
		return bad("the network has no usable IPv4 subnet")
	}
	c := CustomNetwork{Name: name, ID: n.ID, Driver: n.Driver, Subnet: n.Subnet, Gateway: n.Gateway, Range: n.Range}
	if c.Gateway.IsValid() && !hostOf(c.Subnet, c.Gateway) {
		return bad("the gateway is not in the subnet")
	}
	if c.Bridged() {
		c.Range = c.Subnet
		return c, nil
	}
	if !c.Gateway.IsValid() {
		return bad("the network has no IPv4 gateway")
	}
	if !c.Range.IsValid() {
		c.Range = c.Subnet
	}
	if c.Range != c.Range.Masked() || c.Range.Bits() < c.Subnet.Bits() || !c.Subnet.Contains(c.Range.Addr()) {
		return bad("the ip_range is not in the subnet")
	}
	return c, nil
}

// OfferCustom sets the --custom-network list. It is called after Start and
// before the servers are taken over.
func (m *Manager) OfferCustom(ctx context.Context, names []string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	first := !m.active() && len(names) > 0
	m.Custom = slices.Clone(names)
	if !first {
		return nil
	}
	return m.sweepLocked(ctx) // Start had no reason to look for sandboxes
}

// custom looks up an allowed network.
func (m *Manager) custom(ctx context.Context, name string) (CustomNetwork, error) {
	if !slices.Contains(m.Custom, name) {
		return CustomNetwork{}, fmt.Errorf("%w: the network is not in the --custom-network list", ErrModeUnavailable)
	}
	ctx, cancel := context.WithTimeout(ctx, opTimeout)
	defer cancel()
	info, err := m.Docker.CustomNetwork(ctx, name)
	if err != nil {
		return CustomNetwork{}, err
	}
	return checkCustom(name, info)
}

// CustomNetworks are the networks of the --custom-network list that a server
// can join, by name. One that is missing or refused is logged once for each
// reason. If Docker does not answer, the last answer stays.
func (m *Manager) CustomNetworks(ctx context.Context) []CustomNetwork {
	m.reportMu.Lock()
	defer m.reportMu.Unlock()
	if m.refused == nil {
		m.refused = map[string]string{}
	}
	names := slices.Clone(m.Custom)
	slices.Sort(names)
	var out []CustomNetwork
	for _, name := range slices.Compact(names) {
		c, err := m.custom(ctx, name)
		if err != nil && !errors.Is(err, ErrModeUnavailable) {
			m.logger().Warn("custom networks not listed", "error", err.Error())
			return slices.Clone(m.reported)
		}
		why := ""
		if err != nil {
			why = err.Error()
		} else {
			out = append(out, c)
		}
		if why != m.refused[name] && why != "" {
			m.logger().Warn("a network of --custom-network is not offered", "network", name, "error", why)
		}
		m.refused[name] = why
	}
	m.reported = out
	return slices.Clone(out)
}

// prepareCustomLocked is Prepare for the mode CUSTOM. ports are the server's
// allocations, which the sandbox publishes on a bridge.
func (m *Manager) prepareCustomLocked(ctx context.Context, serverID string, n *daemonv1.ServerNetwork, ports []runtime.PortBinding) (string, error) {
	c, err := m.custom(ctx, n.GetNetworkName())
	if err != nil {
		return "", wrapGuard(err)
	}
	if !c.Bridged() && len(ports) > 0 || slices.ContainsFunc(ports, func(p runtime.PortBinding) bool { return !p.HostIP.Is4() }) {
		return "", fmt.Errorf("%w: the network does not publish these ports", ErrModeUnavailable)
	}
	in, err := m.inputs()
	if err != nil {
		return "", wrapGuard(err)
	}
	addr, err := c.Address(n, in.Host)
	if err != nil {
		return "", err
	}
	return m.sandboxLocked(ctx, &box{serverID: serverID, addr: addr, inputs: in, custom: &c}, ports)
}

// reattachCustomLocked is Reattach for the mode CUSTOM. The network must still
// be allowed and be the one the guard was written for. An address of a macvlan
// or ipvlan network is the server's allocation, so it must still be in its
// spec; a bridge has nothing there to compare, and a changed mode applies at
// the next start.
func (m *Manager) reattachCustomLocked(ctx context.Context, serverID string, n *daemonv1.ServerNetwork, networkContainer string, pid int) error {
	fail := func(what string) error { return fmt.Errorf("%w: reattach: %s", ErrGuardFailed, what) }
	if !m.started {
		return fail("the manager has not started")
	}
	in, err := m.inputs()
	if err != nil {
		return wrapGuard(err)
	}
	ctx, cancel := context.WithTimeout(ctx, 3*opTimeout)
	defer cancel()
	record, st, err := m.recordedLocked(ctx, serverID, networkContainer)
	if err != nil {
		return err
	}
	c, err := m.custom(ctx, st.Network)
	if err != nil {
		return wrapGuard(err)
	}
	b := &box{serverID: serverID, addr: st.Address, inputs: in, custom: &c}
	if record.Network != c.ID || !b.at(st) {
		return fail("the sandbox is not on its network")
	}
	if !c.Bridged() {
		addr, err := c.Address(n, in.Host)
		if err != nil || n.GetMode() != daemonv1.NetworkMode_NETWORK_MODE_CUSTOM || n.GetNetworkName() != c.Name || addr != st.Address {
			return fail("the sandbox address is not the server's current address")
		}
	}
	return m.readoptLocked(ctx, b, record, st, pid)
}

// wrapGuard gives an error without a code of its own the code
// network_guard_failed.
func wrapGuard(err error) error {
	if errors.Is(err, ErrModeUnavailable) || errors.Is(err, ErrGuardFailed) {
		return err
	}
	return fmt.Errorf("%w: %w", ErrGuardFailed, err)
}

// CustomRuleset is the guard of a sandbox on an operator's network: like
// GuardRuleset, with two differences. The other addresses of the network stay
// reachable, which is what the mode is for; its gateway does not. On a bridge,
// answers to connections that came in from the host are accepted: that is how
// a published port reaches the server for the host itself and for the other
// servers of the node, and the server still opens no connection to the host.
func CustomRuleset(addr netip.Addr, c CustomNetwork, in Inputs) (string, error) {
	if !addr.IsValid() || !addr.Is4() || !c.Subnet.Contains(addr) || addr == c.Gateway {
		return "", errors.New("macvlan: invalid server address")
	}
	in = in.normalize()
	host := in.Host
	if c.Gateway.IsValid() && !slices.Contains(host, c.Gateway) {
		host = append(slices.Clone(host), c.Gateway)
	}
	var b strings.Builder
	guardHead(&b, addr, c.Subnet)
	guardServices(&b)
	guardPanel(&b, in)
	if c.Bridged() {
		b.WriteString("\t\tct state established ct direction reply accept\n")
	}
	guardHost(&b, host)
	guardEnd(&b)
	return b.String(), nil
}
